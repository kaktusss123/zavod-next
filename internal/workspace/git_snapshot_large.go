//go:build linux || darwin

package workspace

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type largeTrackedConversion uint8

const (
	largeTrackedRaw largeTrackedConversion = iota
	largeTrackedAuto
	largeTrackedNeedsCopy
)

// Only use a raw size or hash if Git's effective attributes cannot change
// blob bytes. Git may buffer the entire file when a conversion is enabled.
func (s *gitSnapshot) largeTrackedAttributes(gitBin, name string) (largeTrackedConversion, string, error) {
	ctx := s.copier.ctx
	cmd := s.command(ctx, gitBin, []string{"check-attr", "--all", "-z", "--stdin"})
	cmd.Stdin = strings.NewReader(name + "\x00")
	out, err := snapshotGitOutput(cmd, false)
	if err != nil {
		return largeTrackedNeedsCopy, "", errors.Join(ctx.Err(), err)
	}
	var text, crlf, diff string
	for len(out) > 0 {
		p, rest, pathOK := bytes.Cut(out, []byte{0})
		attr, rest, attrOK := bytes.Cut(rest, []byte{0})
		value, rest, valueOK := bytes.Cut(rest, []byte{0})
		if !pathOK || !attrOK || !valueOK || string(p) != name {
			return largeTrackedNeedsCopy, "", fmt.Errorf("invalid Git attributes for %q", name)
		}
		out = rest
		switch string(attr) {
		case "text":
			text = string(value)
		case "crlf":
			crlf = string(value)
		case "eol", "ident", "filter", "working-tree-encoding":
			return largeTrackedNeedsCopy, "", nil
		case "diff":
			diff = string(value)
		}
	}
	if text == "auto" {
		return largeTrackedAuto, diff, nil
	}
	if text != "" && text != "unset" {
		return largeTrackedNeedsCopy, diff, nil
	}
	// check-attr prints "unset" for both -text and the literal text=unset.
	// The latter falls through to crlf and core.autocrlf.
	switch crlf {
	case "auto":
		return largeTrackedAuto, diff, nil
	case "", "unset":
		if s.autoCRLF {
			return largeTrackedAuto, diff, nil
		}
		return largeTrackedRaw, diff, nil
	default:
		return largeTrackedNeedsCopy, diff, nil
	}
}

// Git's CRLF conversion considers NUL, bare CR, and the ratio of control
// bytes to printable bytes. Keep CR pairs across read boundaries and count
// the whole file when the decision depends on the ratio.
// https://github.com/git/git/blob/v2.47.3/convert.c
func isGitConversionBinary(ctx context.Context, file *os.File, size int64) (bool, error) {
	reader := io.NewSectionReader(file, 0, size)
	var buf [128 << 10]byte
	var printable, nonprintable int64
	var pendingCR bool
	var last byte
	for left := size; left > 0; {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		chunk := min(left, int64(len(buf)))
		if _, err := io.ReadFull(reader, buf[:chunk]); err != nil {
			return false, err
		}
		for _, c := range buf[:chunk] {
			if c == 0 || (pendingCR && c != '\n') {
				return true, nil
			}
			pendingCR = c == '\r'
			switch {
			case c == '\r' || c == '\n':
			case c == '\b' || c == '\t' || c == '\x1b' || c == '\f':
				printable++
			case c < ' ' || c == '\x7f':
				nonprintable++
			default:
				printable++
			}
		}
		last = buf[chunk-1]
		left -= chunk
	}
	if last == '\x1a' {
		nonprintable--
	}
	return pendingCR || printable>>7 < nonprintable, nil
}

func (s *gitSnapshot) classifyLargeTracked(gitBin string, file *os.File, before *unix.Stat_t, dst string, entry snapshotIndexEntry, diffAttr string) error {
	ctx := s.copier.ctx
	oldSize, delta, err := s.indexedBlobInfo(gitBin, entry)
	if err != nil {
		return err
	}
	changed := oldSize != before.Size
	if !changed {
		// Matching stat data predicts a clean file even when conversion makes
		// it insufficient proof. Otherwise, try the digest before inflating a blob.
		verifyWhileComparing := !delta && entry.matches(before, s.copier.indexTime)
		if !verifyWhileComparing {
			changed, err = blobDigestChanged(ctx, file, oldSize, entry.oid)
		}
		if err == nil && !changed {
			if delta {
				changed, err = s.largeTrackedHashChanged(gitBin, file, entry)
			} else {
				changed, err = s.largeTrackedContentChanged(gitBin, file, oldSize, entry.oid, verifyWhileComparing)
			}
		}
		if err != nil {
			return err
		}
	}
	if !changed && entry.executableChanged(before) {
		out, err := snapshotGitOutput(s.command(ctx, gitBin, []string{"config", "--type=bool", "--get", "core.filemode"}), true)
		if err != nil {
			return err
		}
		changed = strings.TrimSpace(string(out)) != "false"
	}
	binary := diffAttr == "unset"
	if changed && diffAttr != "set" && diffAttr != "unset" {
		sample, cut, err := readBoundedWithContext(ctx, io.NewSectionReader(file, 0, before.Size), binarySniffLimit)
		if err != nil {
			return err
		}
		binary = isBinarySample(sample, binarySniffLimit, cut)
	}
	var after unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &after); err != nil {
		return err
	}
	if before.Size != after.Size || before.Mode != after.Mode || before.Ctim != after.Ctim || before.Mtim != after.Mtim {
		return fmt.Errorf("%w: Git worktree file %q changed during inspection", domain.ErrConflict, entry.name)
	}
	if !changed {
		s.cleanTracked[entry.name] = true
		return nil
	}

	// An ordinary stage-zero path with regular files on both sides is an
	// in-place modification, so it cannot affect rename matching. Mark the
	// change with a different-sized file for Git's name/status queries.
	// Never let a patch command read this placeholder as user contents.
	var marker []byte
	if oldSize == 0 {
		marker = []byte{0}
	}
	placeholder, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = placeholder.Write(marker)
	if err := errors.Join(err, placeholder.Close()); err != nil {
		return err
	}
	s.largeTracked[entry.name] = binary
	return nil
}

// Query the delta base along with the size. Git streams loose and packed
// non-delta blobs, but may inflate a delta blob in full before writing it.
func (s *gitSnapshot) indexedBlobInfo(gitBin string, entry snapshotIndexEntry) (int64, bool, error) {
	ctx := s.copier.ctx
	cmd := s.command(ctx, gitBin, []string{"cat-file", "--batch-check=%(objecttype) %(objectsize) %(deltabase)"})
	cmd.Env = append(cmd.Env, "GIT_NO_REPLACE_OBJECTS=1")
	cmd.Stdin = strings.NewReader(entry.oid + "\n")
	out, err := snapshotGitOutput(cmd, false)
	if err != nil {
		return 0, false, errors.Join(ctx.Err(), err)
	}
	fields := strings.Fields(string(out))
	if len(fields) != 3 || fields[0] != "blob" || !gitObjectID(fields[2]) || len(fields[2]) != len(entry.oid) {
		return 0, false, fmt.Errorf("read index blob metadata for %q: invalid blob metadata %q", entry.name, out)
	}
	size, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || size < 0 {
		return 0, false, fmt.Errorf("read index blob metadata for %q: invalid blob size %q", entry.name, fields[1])
	}
	return size, strings.Trim(fields[2], "0") != "", nil
}

func blobDigest(size int64, oid string) (hash.Hash, error) {
	var digest hash.Hash
	switch len(oid) {
	case 2 * sha1.Size:
		digest = sha1.New()
	case 2 * sha256.Size:
		digest = sha256.New()
	default:
		return nil, fmt.Errorf("unsupported Git blob object ID %q", oid)
	}
	if _, err := fmt.Fprintf(digest, "blob %d\x00", size); err != nil {
		return nil, err
	}
	return digest, nil
}

func blobDigestChanged(ctx context.Context, file *os.File, size int64, oid string) (bool, error) {
	digest, err := blobDigest(size, oid)
	if err != nil {
		return false, err
	}
	reader := io.NewSectionReader(file, 0, size)
	var buf [128 << 10]byte
	for left := size; left > 0; {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		chunk := min(left, int64(len(buf)))
		if _, err := io.ReadFull(reader, buf[:chunk]); err != nil {
			return false, err
		}
		if _, err := digest.Write(buf[:chunk]); err != nil {
			return false, err
		}
		left -= chunk
	}
	return hex.EncodeToString(digest.Sum(nil)) != oid, nil
}

func (s *gitSnapshot) largeTrackedHashChanged(gitBin string, file *os.File, entry snapshotIndexEntry) (bool, error) {
	ctx := s.copier.ctx
	cmd := s.command(ctx, gitBin, []string{"-c", "core.bigFileThreshold=1", "hash-object", "--no-filters", "--stdin"})
	cmd.Stdin = file
	out, err := snapshotGitOutput(cmd, false)
	if err != nil {
		return false, errors.Join(ctx.Err(), err)
	}
	oid := strings.TrimSpace(string(out))
	if !gitObjectID(oid) || len(oid) != len(entry.oid) {
		return false, fmt.Errorf("read Git blob hash for %q: invalid hash %q", entry.name, out)
	}
	return oid != entry.oid, nil
}

func (s *gitSnapshot) largeTrackedContentChanged(gitBin string, file *os.File, size int64, oid string, verifyDigest bool) (bool, error) {
	ctx := s.copier.ctx
	var current io.Reader = io.NewSectionReader(file, 0, size)
	var digest hash.Hash
	if verifyDigest {
		var err error
		digest, err = blobDigest(size, oid)
		if err != nil {
			return false, err
		}
		// A corrupt object can contain matching bytes under another OID.
		current = io.TeeReader(current, digest)
	}
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := s.command(cmdCtx, gitBin, []string{"-c", "core.bigFileThreshold=1", "cat-file", "blob", oid})
	cmd.Env = append(cmd.Env, "GIT_NO_REPLACE_OBJECTS=1")
	stderr := &limitedWriter{limit: maxGitStderrBytes}
	cmd.Stderr = stderr
	old, err := cmd.StdoutPipe()
	if err != nil {
		return false, err
	}
	defer func() { _ = old.Close() }()
	if err := cmd.Start(); err != nil {
		return false, err
	}
	changed, err := compareBlobContents(ctx, old, current, size)
	if !changed && err == nil && verifyDigest {
		changed = hex.EncodeToString(digest.Sum(nil)) != oid
	}
	if changed || err != nil {
		cancel()
		_ = old.Close()
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil || (!changed && waitErr != nil) {
		// A changed digest is sufficient even if Git cannot read the old bytes.
		if verifyDigest {
			changed, digestErr := blobDigestChanged(ctx, file, size, oid)
			if changed {
				return true, nil
			}
			err = errors.Join(err, digestErr)
		}
		return false, fmt.Errorf("compare Git blob %s: %w: %s", oid, errors.Join(err, waitErr), strings.TrimSpace(stderr.buf.String()))
	}
	return changed, nil
}

func compareBlobContents(ctx context.Context, old, current io.Reader, left int64) (bool, error) {
	var oldBuf, currentBuf [32 << 10]byte
	for left > 0 {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		chunk := min(left, int64(len(oldBuf)))
		if _, err := io.ReadFull(current, currentBuf[:chunk]); err != nil {
			return false, err
		}
		if _, err := io.ReadFull(old, oldBuf[:chunk]); err != nil {
			return false, err
		}
		if !bytes.Equal(oldBuf[:chunk], currentBuf[:chunk]) {
			return true, nil
		}
		left -= chunk
	}
	if _, err := io.ReadFull(old, oldBuf[:1]); !errors.Is(err, io.EOF) {
		return false, errors.Join(errors.New("unexpected data after Git blob contents"), err)
	}
	return false, nil
}
