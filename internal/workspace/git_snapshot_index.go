//go:build linux || darwin

package workspace

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type snapshotIndexEntry struct {
	name string
	mode string
	oid  string // Set only for ordinary stage-zero entries.
	stat cachedIndexStat
}

type cachedIndexStat struct {
	ctime, mtime       unix.Timespec
	dev, ino, uid, gid uint32
	size               uint32
}

// Git documents --debug as provisional. Accept exactly the known record
// layout; a different version can still use the ordinary --stage output.
var indexDebugRecord = regexp.MustCompile(`^  ctime: ([0-9]+):([0-9]+)\n  mtime: ([0-9]+):([0-9]+)\n  dev: ([0-9]+)\tino: ([0-9]+)\n  uid: ([0-9]+)\tgid: ([0-9]+)\n  size: ([0-9]+)\tflags: ([0-9a-f]+)\n`)

func (s *gitSnapshot) indexEntries(ctx context.Context, gitBin string) ([]snapshotIndexEntry, error) {
	args := []string{"ls-files", "--stage", "-z"}
	if s.useIndexStat && s.copier.indexTime != (unix.Timespec{}) {
		raw, err := snapshotGitOutput(s.command(ctx, gitBin, append(args, "--debug")), false)
		if err == nil {
			if entries, ok := parseSnapshotIndex(raw, true); ok {
				return entries, nil
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	raw, err := snapshotGitOutput(s.command(ctx, gitBin, args), false)
	if err != nil {
		return nil, err
	}
	entries, ok := parseSnapshotIndex(raw, false)
	if !ok {
		return nil, fmt.Errorf("%w: invalid Git index entry", domain.ErrForbidden)
	}
	return entries, nil
}

func parseSnapshotIndex(raw []byte, debug bool) ([]snapshotIndexEntry, bool) {
	var entries []snapshotIndexEntry
	for len(raw) != 0 {
		record, rest, ok := bytes.Cut(raw, []byte{0})
		if !ok {
			return nil, false
		}
		head, name, ok := bytes.Cut(record, []byte{'\t'})
		if !ok {
			return nil, false
		}
		mode, info, _ := bytes.Cut(head, []byte{' '})
		oid, stage, _ := bytes.Cut(info, []byte{' '})
		entry := snapshotIndexEntry{name: string(name), mode: string(mode)}
		raw = rest
		if debug {
			match := indexDebugRecord.FindSubmatch(raw)
			if match == nil {
				return nil, false
			}
			raw = raw[len(match[0]):]
			// Special entries, including unmerged, assume-unchanged,
			// skip-worktree and intent-to-add, keep their original handling.
			if bytes.Equal(match[10], []byte("0")) && bytes.Equal(stage, []byte("0")) && gitObjectID(string(oid)) {
				entry.oid = string(oid)
				entry.stat = parseCachedIndexStat(match[1:10])
			}
		}
		entries = append(entries, entry)
	}
	return entries, true
}

func parseCachedIndexStat(fields [][]byte) cachedIndexStat {
	var values [9]uint32
	for n, field := range fields {
		value, err := strconv.ParseUint(string(field), 10, 32)
		if err != nil {
			return cachedIndexStat{}
		}
		values[n] = uint32(value)
	}
	return cachedIndexStat{
		ctime: unix.NsecToTimespec(int64(values[0])*1e9 + int64(values[1])),
		mtime: unix.NsecToTimespec(int64(values[2])*1e9 + int64(values[3])),
		dev:   values[4], ino: values[5], uid: values[6], gid: values[7], size: values[8],
	}
}

func (e snapshotIndexEntry) executableChanged(st *unix.Stat_t) bool {
	return (st.Mode&0o100 != 0) != (e.mode == "100755")
}

func (e snapshotIndexEntry) matches(st *unix.Stat_t, indexTime unix.Timespec) bool {
	if e.stat.ino == 0 {
		return false
	}
	// Compare both clocks against the original index, before copying it
	// would give racy entries a misleadingly recent index timestamp.
	return !e.executableChanged(st) &&
		st.Ctim == e.stat.ctime && st.Mtim == e.stat.mtime &&
		st.Ctim.Nano() < indexTime.Nano() && st.Mtim.Nano() < indexTime.Nano() &&
		int64(st.Dev) == int64(e.stat.dev) && st.Ino == uint64(e.stat.ino) &&
		st.Uid == e.stat.uid && st.Gid == e.stat.gid && st.Size == int64(e.stat.size)
}

func (s *gitSnapshot) skipCleanEntries(ctx context.Context, gitBin string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	cmd := s.command(ctx, gitBin, []string{"update-index", "--skip-worktree", "-z", "--stdin"})
	cmd.Stdin = strings.NewReader(strings.Join(paths, "\x00") + "\x00")
	_, err := snapshotGitOutput(cmd, false)
	return err
}
