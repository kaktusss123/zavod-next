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
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	maxSnapshotEntries = 250_000
	// Applies to the total Git data that needs a byte copy when cloning is unavailable.
	maxSnapshotCopyBytes   = 1 << 30
	maxSnapshotConfigBytes = 128 << 10
	maxSnapshotObjectFDs   = 32
)

type gitSnapshot struct {
	path           string
	workTree       string
	gitDir         string
	common         string
	workRoot       *os.Root
	workSource     *os.File
	gitSource      *os.File
	commonSource   *os.File
	copier         snapshotCopier
	attributes     map[string]bool
	useIndexStat   bool
	globalAttrs    bool
	autoCRLF       bool
	sha256         bool
	cleanTracked   map[string]bool
	largeTracked   map[string]bool // Binary classification of changed files whose bytes were omitted.
	objectsReady   bool
	trackedReady   bool
	untrackedReady bool
	gitlinks       map[string]bool
	secretDirInfo  os.FileInfo
	workTreePath   string
	isProtected    func(rootDir, relPath string) bool
}

func (s *gitSnapshot) close() {
	for _, file := range s.copier.objectFiles {
		_ = file.Close()
	}
	if s.workRoot != nil {
		_ = s.workRoot.Close()
	}
	_ = os.RemoveAll(s.path)
}

func (i *Inspector) prepareGitCommand(ctx context.Context, vp *verifiedProject, args []string) (*exec.Cmd, error) {
	if vp.snapshot == nil {
		snapshot, err := i.snapshotGitProject(ctx, vp)
		if err != nil {
			return nil, err
		}
		vp.snapshot = snapshot
	}
	if err := vp.snapshot.prepare(ctx, i.gitBin, vp, args); err != nil {
		return nil, err
	}
	return vp.snapshot.command(ctx, i.gitBin, args), nil
}

func (s *gitSnapshot) command(ctx context.Context, gitBin string, args []string) *exec.Cmd {
	fullArgs := []string{
		"--git-dir=" + s.gitDir, "--work-tree=" + s.workTree,
		"-c", "core.quotepath=false",
		"-c", "core.attributesFile=/dev/null",
		"-c", "color.ui=never",
		"-c", "submodule.recurse=false",
	}
	if len(args) > 0 && args[0] != "check-ignore" {
		fullArgs = append(fullArgs, "--literal-pathspecs")
	}
	if len(args) > 0 {
		switch args[0] {
		case "status":
			fullArgs = append(fullArgs, "status", "--ignore-submodules=dirty")
			args = args[1:]
		case "diff":
			fullArgs = append(fullArgs, "diff", "--ignore-submodules=dirty", "--submodule=short")
			args = args[1:]
		}
	}
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, gitBin, fullArgs...)
	cmd.Dir = s.workTree
	cmd.ExtraFiles = s.copier.objectFiles
	cmd.Env = append(sanitizedGitEnv(), "GIT_ATTR_NOSYSTEM=1")
	if s.common != "" {
		cmd.Env = append(cmd.Env, "GIT_COMMON_DIR="+s.common)
	}
	return cmd
}

// snapshotGitProject starts a private snapshot with only Git administrative
// metadata. Commands that need objects or working tree entries populate them
// from the verified directory descriptors. Source symlinks are never traversed.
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
	_, secretDirInfo := i.secretDirIdentity()
	snapshot := &gitSnapshot{
		path: dir, workTree: filepath.Join(dir, "work"), gitDir: filepath.Join(dir, "git"),
		workSource:    vp.workTreeFile,
		gitSource:     vp.gitDirFile,
		commonSource:  vp.commonDirFile,
		copier:        snapshotCopier{ctx: ctx, entriesLeft: maxSnapshotEntries, bytesLeft: maxSnapshotCopyBytes},
		attributes:    make(map[string]bool),
		useIndexStat:  true,
		secretDirInfo: secretDirInfo,
		workTreePath:  vp.canonicalPath,
		isProtected:   i.isProtectedRootRel,
	}
	ok := false
	defer func() {
		if !ok {
			snapshot.close()
		}
	}()

	tempInfo, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	snapshot.copier.dstStat, _ = tempInfo.Sys().(*syscall.Stat_t)

	if err := os.Mkdir(snapshot.workTree, 0o700); err != nil {
		return nil, err
	}
	snapshot.workRoot, err = os.OpenRoot(snapshot.workTree)
	if err != nil {
		return nil, err
	}

	adminPolicy := commonGitEntry
	configDirs := []string{snapshot.gitDir}
	if vp.commonDirFile != nil {
		adminPolicy = worktreeGitEntry
		snapshot.common = filepath.Join(dir, "common")
		configDirs = append(configDirs, snapshot.common)
		if err := snapshot.copier.copyDir(vp.commonDirFile, snapshot.common, ".", commonGitEntry); err != nil {
			return nil, fmt.Errorf("snapshot common Git directory: %w", err)
		}
	}
	snapshot.copier.indexTime = unix.Timespec{}
	if err := snapshot.copier.copyDir(vp.gitDirFile, snapshot.gitDir, ".", adminPolicy); err != nil {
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
		if _, err := os.Lstat(filepath.Join(configDir, "info", "attributes")); !errors.Is(err, os.ErrNotExist) {
			snapshot.globalAttrs = true
		}
		for _, name := range []string{"config", "config.worktree"} {
			if err := i.sanitizeSnapshotConfig(ctx, filepath.Join(configDir, name), snapshot); err != nil {
				return nil, err
			}
		}
	}

	// Git requires this directory to recognize the repository even for ref queries.
	if err := os.Mkdir(filepath.Join(snapshot.objectDir(), "objects"), 0o700); err != nil {
		return nil, err
	}
	if err := vp.verifyUnchanged(); err != nil {
		return nil, err
	}
	ok = true
	return snapshot, nil
}

func (s *gitSnapshot) objectDir() string {
	if s.common != "" {
		return s.common
	}
	return s.gitDir
}

func worktreeGitEntry(name string) bool {
	first, tail, nested := strings.Cut(name, string(filepath.Separator))
	switch first {
	case "HEAD", "index", "config.worktree":
		return !nested
	case "refs", "reftable":
		return true
	case "info":
		return !nested || tail == "exclude" || tail == "attributes" || tail == "sparse-checkout"
	default:
		oid, splitIndex := strings.CutPrefix(first, "sharedindex.")
		return !nested && splitIndex && gitObjectID(oid)
	}
}

func objectGitEntry(name string) bool {
	_, rel, _ := strings.Cut(name, "/")
	dir, tail, nested := strings.Cut(rel, "/")
	if dir == "pack" {
		if !nested {
			return true
		}
		stem, ext, _ := strings.Cut(tail, ".")
		oid, ok := strings.CutPrefix(stem, "pack-")
		return ok && gitObjectID(oid) && (ext == "pack" || ext == "idx" || ext == "rev")
	}
	// Only loose objects and standalone pack data are needed. Object-store
	// auxiliaries such as alternates and multi-pack indexes can specify paths.
	return len(dir) == 2 && gitHex(dir) && (!nested || gitObjectID(dir+tail))
}

func gitObjectID(name string) bool {
	return (len(name) == 40 || len(name) == 64) && gitHex(name)
}

func gitHex(name string) bool {
	for _, c := range name {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func commonGitEntry(name string) bool {
	first, _, nested := strings.Cut(name, string(filepath.Separator))
	switch first {
	case "config", "packed-refs", "shallow":
		return !nested
	default:
		return worktreeGitEntry(name)
	}
}

type snapshotCopier struct {
	ctx         context.Context
	entriesLeft int
	bytesLeft   int64
	dstStat     *syscall.Stat_t
	indexTime   unix.Timespec
	copyBuffer  []byte
	objectFiles []*os.File
	objectFDDir string
}

func (c *snapshotCopier) countEntry() error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	c.entriesLeft--
	if c.entriesLeft < 0 {
		return fmt.Errorf("%w: Git snapshot contains too many entries", domain.ErrPayloadTooLarge)
	}
	return nil
}

func (c *snapshotCopier) copyDir(src *os.File, dst, rel string, policy func(string) bool) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	if err := makeSnapshotDir(dst); err != nil {
		return err
	}
	dirFD := int(src.Fd())
	// A new directory handle also gives each snapshot its own enumeration offset.
	dir, err := openSnapshotDirAt(src, ".")
	if err != nil {
		return err
	}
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
			if err := c.countEntry(); err != nil {
				return err
			}
			entryRel := filepath.Join(rel, entry.Name())
			if !policy(entryRel) {
				continue
			}
			dest := filepath.Join(dst, entry.Name())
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

func (c *snapshotCopier) copyEntry(dirFD int, name, dst, rel string, policy func(string) bool) error {
	fd, err := unix.Openat(dirFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return mapRootError(err)
	}
	file := os.NewFile(uintptr(fd), rel)
	defer func() {
		if file != nil {
			_ = file.Close()
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.IsDir() {
		if policy == nil {
			return nil
		}
		return c.copyDir(file, dst, rel, policy)
	}
	if !info.Mode().IsRegular() {
		return nil
	}

	if c.objectFDDir != "" && len(c.objectFiles) < maxSnapshotObjectFDs && c.useObjectFD(rel, info.Size()) {
		// Git only sees an allowlisted regular file opened O_NOFOLLOW from the
		// verified store. A later source rename cannot redirect this descriptor.
		fdPath := filepath.Join(c.objectFDDir, strconv.Itoa(3+len(c.objectFiles)))
		if err := os.Symlink(fdPath, dst); err != nil {
			return err
		}
		c.objectFiles = append(c.objectFiles, file)
		file = nil
		return nil
	}
	if policy != nil && rel == "index" {
		var before, after unix.Stat_t
		statErr := unix.Fstat(fd, &before)
		if err := c.copyRegular(file, dst, info); err != nil {
			return err
		}
		if statErr == nil && unix.Fstat(fd, &after) == nil && before.Size == after.Size &&
			before.Ctim == after.Ctim && before.Mtim == after.Mtim {
			c.indexTime = after.Mtim
			if after.Ctim.Nano() < c.indexTime.Nano() {
				c.indexTime = after.Ctim
			}
		}
		return nil
	}
	return c.copyRegular(file, dst, info)
}

func (c *snapshotCopier) cloneRegular(file *os.File, dst string, info os.FileInfo) (bool, error) {
	srcStat, _ := info.Sys().(*syscall.Stat_t)
	dstStat := c.dstStat
	if srcStat != nil && dstStat != nil && srcStat.Dev != 0 && dstStat.Dev != 0 && srcStat.Dev != dstStat.Dev {
		return false, nil
	}
	return cloneGitSnapshotFile(file, dst, info)
}

func (c *snapshotCopier) copyRegular(file *os.File, dst string, info os.FileInfo) error {
	if cloned, err := c.cloneRegular(file, dst, info); err != nil || cloned {
		return err
	}
	if info.Size() > c.bytesLeft {
		return fmt.Errorf("%w: Git snapshot copy exceeds %d bytes", domain.ErrPayloadTooLarge, maxSnapshotCopyBytes)
	}
	dstFile, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600|info.Mode()&0o111)
	if err != nil {
		return err
	}
	if c.copyBuffer == nil {
		c.copyBuffer = make([]byte, 32<<10)
	}
	copyErr := c.copyBytes(dstFile, file)
	return errors.Join(copyErr, dstFile.Close())
}

func (c *snapshotCopier) copyBytes(dst, src *os.File) error {
	for {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		n, readErr := src.Read(c.copyBuffer)
		if n > 0 {
			if int64(n) > c.bytesLeft {
				return fmt.Errorf("%w: Git snapshot copy exceeds %d bytes", domain.ErrPayloadTooLarge, maxSnapshotCopyBytes)
			}
			written, err := dst.Write(c.copyBuffer[:n])
			c.bytesLeft -= int64(written)
			if err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

func (c *snapshotCopier) useObjectFD(rel string, size int64) bool {
	name, ok := strings.CutPrefix(rel, "objects/")
	if !ok || !objectGitEntry(rel) {
		return false
	}
	dir, file, _ := strings.Cut(name, "/")
	if dir == "pack" {
		return strings.HasSuffix(file, ".pack") || strings.HasSuffix(file, ".idx")
	}
	return size > c.bytesLeft && gitObjectID(dir+file)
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

func (i *Inspector) sanitizeSnapshotConfig(ctx context.Context, config string, snapshot *gitSnapshot) error {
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
			"core.autocrlf", "core.eol",
			"extensions.objectformat", "extensions.refstorage", "extensions.worktreeconfig":
			if len(value) == 0 {
				value = []byte("true")
			}
			if !snapshotConfigValue.Match(value) {
				return fmt.Errorf("%w: unsupported Git snapshot configuration %q", domain.ErrForbidden, key)
			}
			if !snapshotConfigBoolFalse(string(value)) {
				switch string(key) {
				case "core.autocrlf":
					snapshot.autoCRLF = true
				case "core.sparsecheckout":
					snapshot.useIndexStat = false
				case "extensions.objectformat":
					snapshot.sha256 = strings.EqualFold(string(value), "sha256")
				}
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

func snapshotConfigBoolFalse(value string) bool {
	switch strings.ToLower(value) {
	case "false", "no", "off", "0":
		return true
	default:
		return false
	}
}
