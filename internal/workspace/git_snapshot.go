//go:build linux || darwin

package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	maxSnapshotEntries     = 250_000
	maxSnapshotCopyBytes   = 1 << 30
	maxSnapshotConfigBytes = 128 << 10
)

type gitSnapshot struct {
	path     string
	workTree string
	gitDir   string
	common   string
	workRoot *os.Root
}

func (s *gitSnapshot) close() {
	if s.workRoot != nil {
		_ = s.workRoot.Close()
	}
	_ = os.RemoveAll(s.path)
}

func (s *gitSnapshot) command(ctx context.Context, gitBin string, args []string) *exec.Cmd {
	fullArgs := []string{
		"--literal-pathspecs", "--git-dir=" + s.gitDir, "--work-tree=" + s.workTree,
		"-c", "core.quotepath=false",
		"-c", "color.ui=never",
		"-c", "submodule.recurse=false",
		"-c", "diff.ignoreSubmodules=dirty",
	}
	if len(args) > 0 && args[0] == "status" {
		fullArgs = append(fullArgs, "status", "--ignore-submodules=dirty")
		args = args[1:]
	}
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, gitBin, fullArgs...)
	cmd.Dir = s.workTree
	cmd.Env = sanitizedGitEnv()
	if s.common != "" {
		cmd.Env = append(cmd.Env, "GIT_COMMON_DIR="+s.common)
	}
	return cmd
}

// snapshotGitProject gives Git private filesystem paths derived only from
// verified directory descriptors. The snapshot is reused for every command in
// one project inspection or diff. Source symlinks are never traversed.
func (i *Inspector) snapshotGitProject(ctx context.Context, vp *verifiedProject) (*gitSnapshot, error) {
	tempBase, err := filepath.Abs(i.dataDir)
	if err != nil {
		return nil, err
	}
	tempBase, err = filepath.EvalSymlinks(tempBase)
	if err != nil {
		return nil, err
	}
	for _, source := range []*os.File{vp.workTreeFile, vp.gitDirFile, vp.commonDirFile} {
		if source == nil {
			continue
		}
		rel, err := filepath.Rel(source.Name(), tempBase)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("%w: temporary Git snapshot would be inside a source directory", domain.ErrForbidden)
		}
	}
	dir, err := os.MkdirTemp(tempBase, "zavod-git-")
	if err != nil {
		return nil, err
	}
	snapshot := &gitSnapshot{path: dir, workTree: filepath.Join(dir, "work"), gitDir: filepath.Join(dir, "git")}
	ok := false
	defer func() {
		if !ok {
			snapshot.close()
		}
	}()

	copySource := snapshotCopier{ctx: ctx, entriesLeft: maxSnapshotEntries, bytesLeft: maxSnapshotCopyBytes}
	if err := copySource.copyDir(vp.workTreeFile, snapshot.workTree, ".", workTreeEntry); err != nil {
		return nil, fmt.Errorf("snapshot Git work tree: %w", err)
	}

	adminPolicy := commonGitEntry
	configDirs := []string{snapshot.gitDir}
	if vp.commonDirFile != nil {
		adminPolicy = worktreeGitEntry
		snapshot.common = filepath.Join(dir, "common")
		configDirs = append(configDirs, snapshot.common)
		if err := copySource.copyDir(vp.commonDirFile, snapshot.common, ".", commonGitEntry); err != nil {
			return nil, fmt.Errorf("snapshot common Git directory: %w", err)
		}
	}
	if err := copySource.copyDir(vp.gitDirFile, snapshot.gitDir, ".", adminPolicy); err != nil {
		return nil, fmt.Errorf("snapshot Git directory: %w", err)
	}
	if snapshot.common != "" {
		// Git's files ref backend reads commondir even when GIT_COMMON_DIR is set.
		if err := os.WriteFile(filepath.Join(snapshot.gitDir, "commondir"), []byte("../common\n"), 0o600); err != nil {
			return nil, err
		}
	}
	for _, configDir := range configDirs {
		if err := validateSnapshotReftable(configDir); err != nil {
			return nil, err
		}
		for _, name := range []string{"config", "config.worktree"} {
			if err := i.sanitizeSnapshotConfig(ctx, filepath.Join(configDir, name)); err != nil {
				return nil, err
			}
		}
	}

	snapshot.workRoot, err = os.OpenRoot(snapshot.workTree)
	if err != nil {
		return nil, err
	}
	if err := vp.verifyUnchanged(); err != nil {
		return nil, err
	}
	ok = true
	return snapshot, nil
}

type snapshotEntryPolicy struct {
	copy      bool
	copyLinks bool
}

func workTreeEntry(name string) snapshotEntryPolicy {
	return snapshotEntryPolicy{copy: !strings.EqualFold(filepath.Base(name), ".git"), copyLinks: true}
}

func worktreeGitEntry(name string) snapshotEntryPolicy {
	first, _, _ := strings.Cut(name, string(filepath.Separator))
	switch first {
	case "HEAD", "index", "config.worktree", "refs", "reftable", "info":
		return snapshotEntryPolicy{copy: true}
	default:
		return snapshotEntryPolicy{copy: strings.HasPrefix(first, "sharedindex.")}
	}
}

func commonGitEntry(name string) snapshotEntryPolicy {
	switch strings.ToLower(name) {
	case "objects/info/alternates", "objects/info/http-alternates",
		"objects/pack/multi-pack-index", "objects/pack/multi-pack-index.d":
		// Alternate object stores and multi-pack indexes contain paths.
		// Git can inspect the repository using the standalone pack indexes.
		return snapshotEntryPolicy{}
	}
	first, _, _ := strings.Cut(name, string(filepath.Separator))
	switch first {
	case "config", "objects", "packed-refs", "shallow":
		return snapshotEntryPolicy{copy: true}
	default:
		return worktreeGitEntry(name)
	}
}

type snapshotCopier struct {
	ctx         context.Context
	entriesLeft int
	bytesLeft   int64
}

func (c *snapshotCopier) copyDir(src *os.File, dst, rel string, policy func(string) snapshotEntryPolicy) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	if err := os.Mkdir(dst, 0o700); err != nil {
		return err
	}
	dirFD := int(src.Fd())
	// A new directory handle also gives each snapshot its own enumeration offset.
	fd, err := unix.Openat(dirFD, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(fd), src.Name())
	defer func() { _ = dir.Close() }()

	for {
		entries, err := dir.ReadDir(256)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := c.ctx.Err(); err != nil {
				return err
			}
			c.entriesLeft--
			if c.entriesLeft < 0 {
				return fmt.Errorf("%w: Git snapshot contains too many entries", domain.ErrPayloadTooLarge)
			}
			entryRel := filepath.Join(rel, entry.Name())
			rule := policy(entryRel)
			if !rule.copy {
				continue
			}
			dest := filepath.Join(dst, entry.Name())
			if entry.Type()&os.ModeSymlink != 0 && rule.copyLinks {
				target := make([]byte, 4096)
				n, err := unix.Readlinkat(dirFD, entry.Name(), target)
				if err != nil {
					return err
				}
				if n == len(target) {
					return fmt.Errorf("%w: Git snapshot symlink target is too long", domain.ErrForbidden)
				}
				// Git records the symlink's text as data. It does not open its target.
				if err := os.Symlink(string(target[:n]), dest); err != nil {
					return err
				}
				continue
			}
			if !entry.Type().IsRegular() && !entry.Type().IsDir() {
				if entry.Type()&os.ModeSymlink != 0 {
					return fmt.Errorf("%w: symbolic link in Git metadata: %s", domain.ErrForbidden, entryRel)
				}
				continue
			}
			if err := c.copyEntry(dirFD, entry.Name(), dest, entryRel, policy); err != nil {
				return err
			}
		}
	}
}

func (c *snapshotCopier) copyEntry(dirFD int, name, dst, rel string, policy func(string) snapshotEntryPolicy) error {
	fd, err := unix.Openat(dirFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return mapRootError(err)
	}
	file := os.NewFile(uintptr(fd), rel)
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.IsDir() {
		return c.copyDir(file, dst, rel, policy)
	}
	if !info.Mode().IsRegular() {
		return nil
	}

	cloned, err := cloneGitSnapshotFile(file, dst)
	if err != nil || cloned {
		return err
	}
	if info.Size() > c.bytesLeft {
		return fmt.Errorf("%w: Git snapshot copy exceeds %d bytes", domain.ErrPayloadTooLarge, maxSnapshotCopyBytes)
	}
	dstFile, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600|info.Mode()&0o111)
	if err != nil {
		return err
	}
	size, _, err := copyBoundedWithContext(c.ctx, dstFile, file, c.bytesLeft)
	closeErr := dstFile.Close()
	c.bytesLeft -= size
	return errors.Join(err, closeErr)
}

var snapshotReftableName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*\.ref$`)

func validateSnapshotReftable(gitDir string) error {
	file, err := os.Open(filepath.Join(gitDir, "reftable", "tables.list"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, maxSnapshotConfigBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxSnapshotConfigBytes {
		return fmt.Errorf("%w: reftable list exceeds snapshot size limit", domain.ErrPayloadTooLarge)
	}
	for name := range bytes.Lines(raw) {
		name = bytes.TrimSpace(name)
		if len(name) > 0 && !snapshotReftableName.Match(name) {
			return fmt.Errorf("%w: invalid Git reftable file name", domain.ErrForbidden)
		}
	}
	return nil
}

var snapshotConfigValue = regexp.MustCompile(`^[a-zA-Z0-9]+$`)

func (i *Inspector) sanitizeSnapshotConfig(ctx context.Context, config string) error {
	info, err := os.Stat(config)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Size() > maxSnapshotConfigBytes {
		return fmt.Errorf("%w: Git config exceeds snapshot size limit", domain.ErrPayloadTooLarge)
	}

	cmd := exec.CommandContext(ctx, i.gitBin, "config", "--file", config, "--no-includes", "--null", "--list")
	cmd.Dir = filepath.Dir(config)
	cmd.Env = sanitizedGitEnv()
	out := &limitedWriter{limit: maxSnapshotConfigBytes + 1}
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("read Git snapshot configuration: %w", err)
	}
	if out.buf.Len() > maxSnapshotConfigBytes {
		return fmt.Errorf("%w: Git config exceeds snapshot size limit", domain.ErrPayloadTooLarge)
	}

	var safe strings.Builder
	for _, record := range bytes.Split(out.buf.Bytes(), []byte{0}) {
		key, value, _ := bytes.Cut(record, []byte{'\n'})
		switch string(key) {
		case "core.repositoryformatversion", "core.filemode", "core.symlinks",
			"core.ignorecase", "core.precomposeunicode", "core.sparsecheckout", "core.sparsecheckoutcone",
			"extensions.objectformat", "extensions.refstorage", "extensions.worktreeconfig":
			if len(value) == 0 {
				value = []byte("true")
			}
			if !snapshotConfigValue.Match(value) {
				return fmt.Errorf("%w: unsupported Git snapshot configuration %q", domain.ErrForbidden, key)
			}
			section, name, _ := strings.Cut(string(key), ".")
			fmt.Fprintf(&safe, "[%s]\n%s = %s\n", section, name, value)
		}
	}
	replacement := config + ".zavod"
	if err := os.WriteFile(replacement, []byte(safe.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(replacement, config)
}
