//go:build linux || darwin

package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// Only use a raw size or hash if Git's effective attributes cannot change
// blob bytes. Git may buffer the entire file when a conversion is enabled.
func (s *gitSnapshot) largeTrackedUsesRawBytes(gitBin, name string) (bool, error) {
	ctx := s.copier.ctx
	cmd := s.command(ctx, gitBin, []string{"check-attr", "--all", "-z", "--stdin"})
	cmd.Stdin = strings.NewReader(name + "\x00")
	out, err := snapshotGitOutput(cmd, false)
	if err != nil {
		return false, errors.Join(ctx.Err(), err)
	}
	for len(out) > 0 {
		p, rest, pathOK := bytes.Cut(out, []byte{0})
		attr, rest, attrOK := bytes.Cut(rest, []byte{0})
		value, rest, valueOK := bytes.Cut(rest, []byte{0})
		if !pathOK || !attrOK || !valueOK || string(p) != name {
			return false, fmt.Errorf("invalid Git attributes for %q", name)
		}
		out = rest
		switch string(attr) {
		case "text", "crlf":
			// -text (including Git's built-in binary macro) leaves the
			// input bytes unchanged. The literal value "unset" also
			// leaves them unchanged when autocrlf is disabled.
			if string(value) != "unset" {
				return false, nil
			}
		case "eol", "ident", "filter", "working-tree-encoding":
			return false, nil
		}
	}
	return true, nil
}

func (s *gitSnapshot) classifyLargeTracked(gitBin string, file *os.File, before *unix.Stat_t, dst string, entry snapshotIndexEntry) error {
	ctx := s.copier.ctx
	sizeCmd := s.command(ctx, gitBin, []string{"cat-file", "-s", entry.oid})
	sizeCmd.Env = append(sizeCmd.Env, "GIT_NO_REPLACE_OBJECTS=1")
	out, err := snapshotGitOutput(sizeCmd, false)
	if err != nil {
		return errors.Join(ctx.Err(), err)
	}
	oldSize, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || oldSize < 0 {
		return fmt.Errorf("read Git blob size for %q: invalid size %q", entry.name, out)
	}
	changed := oldSize != before.Size
	if !changed {
		// Without conversion, Git's raw blob hash is the same
		// comparison used by the private worktree. Only files
		// whose sizes still match need to be read, under the Git deadline.
		hashCmd := s.command(ctx, gitBin, []string{"hash-object", "--no-filters", "--stdin"})
		hashCmd.Stdin = file
		out, err := snapshotGitOutput(hashCmd, false)
		if err != nil {
			return errors.Join(ctx.Err(), err)
		}
		oid := strings.TrimSpace(string(out))
		if !gitObjectID(oid) || len(oid) != len(entry.oid) {
			return fmt.Errorf("read Git blob hash for %q: invalid hash %q", entry.name, out)
		}
		changed = oid != entry.oid
	}
	if !changed && entry.executableChanged(before) {
		out, err := snapshotGitOutput(s.command(ctx, gitBin, []string{"config", "--type=bool", "--get", "core.filemode"}), true)
		if err != nil {
			return err
		}
		changed = strings.TrimSpace(string(out)) != "false"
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
	s.largeTracked[entry.name] = true
	return nil
}
