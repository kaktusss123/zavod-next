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
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	maxSnapshotPathsBytes = 32 << 20
	snapshotIgnoreBatch   = 1024
)

func (s *gitSnapshot) prepare(ctx context.Context, gitBin string, vp *verifiedProject, args []string) error {
	s.copier.ctx = ctx
	if len(args) == 0 || (args[0] != "diff" && args[0] != "status") {
		return nil
	}
	if !s.objectsReady {
		source := vp.commonDirFile
		if source == nil {
			source = vp.gitDirFile
		}
		s.copier.objectFDDir = snapshotObjectFDDir()
		if err := s.copier.copyEntry(int(source.Fd()), "objects", filepath.Join(s.objectDir(), "objects"), "objects", objectGitEntry); err != nil {
			return fmt.Errorf("snapshot Git object store: %w", err)
		}
		s.objectsReady = true
	}
	if len(args) > 1 && args[0] == "diff" && args[1] == "--cached" {
		// Git uses working-tree attributes when generating the staged patch.
		for n, arg := range args {
			if arg == "--" {
				for _, name := range args[n+1:] {
					if err := s.copyTrackedPath(gitBin, vp.workTreeFile, name, nil); err != nil {
						return fmt.Errorf("snapshot Git attributes: %w", err)
					}
				}
				break
			}
		}
		return nil
	}
	if !s.trackedReady {
		if err := s.copyTracked(ctx, gitBin, vp.workTreeFile); err != nil {
			return fmt.Errorf("snapshot tracked Git entries: %w", err)
		}
		s.trackedReady = true
	}
	if args[0] == "diff" && !slices.Contains(args, "--name-status") {
		if err := s.requireMaterializedPatch(args); err != nil {
			return err
		}
	}
	if args[0] == "status" && !s.untrackedReady {
		if err := s.markUntracked(ctx, gitBin, vp.workTreeFile); err != nil {
			return fmt.Errorf("snapshot untracked Git entries: %w", err)
		}
		s.untrackedReady = true
	}
	return nil
}

func (s *gitSnapshot) requireMaterializedPatch(args []string) error {
	if len(s.largeTracked) == 0 {
		return nil
	}
	separator := slices.Index(args, "--")
	if separator < 0 || separator == len(args)-1 {
		return fmt.Errorf("%w: Git patch includes a file exceeding the snapshot copy budget", domain.ErrPayloadTooLarge)
	}
	if names := args[separator+1:]; len(names) == 1 {
		if binary, ok := s.largeTracked[names[0]]; ok {
			return &largeTrackedPatchError{path: names[0], binary: binary}
		}
	}
	for _, name := range args[separator+1:] {
		for large := range s.largeTracked {
			dir := strings.TrimSuffix(name, "/")
			if large == name || dir == "." || strings.HasPrefix(large, dir+"/") {
				return fmt.Errorf("%w: Git patch for %q exceeds the snapshot copy budget", domain.ErrPayloadTooLarge, large)
			}
		}
	}
	return nil
}

func (s *gitSnapshot) copyTracked(ctx context.Context, gitBin string, source *os.File) error {
	entries, err := s.indexEntries(ctx, gitBin)
	if err != nil {
		return err
	}
	// Git can read a tracked .gitattributes from the index if it is absent
	// from the working tree. In that case the stat cache proves nothing
	// about conversion under the snapshot's attributes.
	for _, entry := range entries {
		if strings.EqualFold(path.Base(entry.name), ".gitattributes") {
			s.globalAttrs = true
			break
		}
	}
	s.gitlinks = make(map[string]bool)
	s.cleanTracked = make(map[string]bool)
	s.largeTracked = make(map[string]bool)
	var clean []string
	lastPath := ""
	for _, entry := range entries {
		name := entry.name
		if entry.mode == "160000" {
			s.gitlinks[name] = true
		}
		if name == lastPath {
			continue
		}
		lastPath = name
		if err := s.copier.countEntry(); err != nil {
			return err
		}
		if err := s.copyTrackedPath(gitBin, source, name, &entry); err != nil {
			return err
		}
		if s.cleanTracked[name] {
			clean = append(clean, name)
		}
	}
	return s.skipCleanEntries(ctx, gitBin, clean)
}

func (s *gitSnapshot) copyTrackedPath(gitBin string, source *os.File, name string, entry *snapshotIndexEntry) error {
	if !validSnapshotPath(name) {
		return fmt.Errorf("%w: invalid Git work tree entry", domain.ErrForbidden)
	}
	if s.isProtected != nil && s.isProtected(s.workTreePath, filepath.FromSlash(name)) {
		return nil
	}
	dir := source
	defer func() {
		if dir != source {
			_ = dir.Close()
		}
	}()
	dst := s.workTree
	leaf := path.Base(name)
	canClassify := s.useIndexStat && entry != nil && entry.oid != "" &&
		(entry.mode == "100644" || entry.mode == "100755") &&
		!strings.EqualFold(leaf, ".gitignore") && !strings.EqualFold(leaf, ".gitattributes")
	attrsPossible := s.globalAttrs
	if parent := path.Dir(name); parent != "." {
		for component := range strings.SplitSeq(parent, "/") {
			hasAttributes, err := s.copyAttributes(dir, dst)
			if err != nil {
				return err
			}
			attrsPossible = attrsPossible || hasAttributes
			next, err := openSnapshotDirAt(dir, component)
			if snapshotPathMissing(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if dir != source {
				_ = dir.Close()
			}
			dir = next
			dst = filepath.Join(dst, component)
		}
	}
	hasAttributes, err := s.copyAttributes(dir, dst)
	if err != nil || entry == nil {
		return err
	}
	if canClassify {
		if handled, err := s.prepareRegularTracked(gitBin, dir, dst, *entry, attrsPossible || hasAttributes); handled || err != nil {
			return err
		}
	}
	return s.copyWorkFile(dir, leaf, dst, name)
}

func (s *gitSnapshot) prepareRegularTracked(gitBin string, dir *os.File, dst string, entry snapshotIndexEntry, attrsPossible bool) (bool, error) {
	leaf := path.Base(entry.name)
	fd, err := unix.Openat(int(dir.Fd()), leaf, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, nil
	}
	file := os.NewFile(uintptr(fd), leaf)
	defer func() { _ = file.Close() }()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return false, nil
	}
	if !attrsPossible && !s.autoCRLF && entry.matches(&st, s.copier.indexTime) {
		s.cleanTracked[entry.name] = true
		return true, nil
	}
	if st.Size <= s.copier.bytesLeft {
		return false, nil
	}
	conversion := largeTrackedRaw
	if s.autoCRLF {
		conversion = largeTrackedAuto
	}
	var diffAttr string
	if attrsPossible {
		conversion, diffAttr, err = s.largeTrackedAttributes(gitBin, entry.name)
		if err != nil || conversion == largeTrackedNeedsCopy {
			return false, err
		}
	}
	if conversion == largeTrackedAuto {
		binary, err := isGitConversionBinary(s.copier.ctx, file, st.Size)
		if err != nil || !binary {
			return false, err
		}
		// Avoid materializing the file for Git to run its own conversion.
		// Classification also verifies that the descriptor stayed stable
		// across the binary check and comparison.
		return true, s.classifyLargeTracked(gitBin, file, &st, filepath.Join(dst, leaf), entry, diffAttr)
	}
	if entry.matches(&st, s.copier.indexTime) {
		s.cleanTracked[entry.name] = true
		return true, nil
	}
	info, err := file.Stat()
	if err != nil {
		return false, err
	}
	fullPath := filepath.Join(dst, leaf)
	if cloned, err := s.copier.cloneRegular(file, fullPath, info); cloned || err != nil {
		return cloned, err
	}
	return true, s.classifyLargeTracked(gitBin, file, &st, fullPath, entry, diffAttr)
}

func (s *gitSnapshot) copyAttributes(dir *os.File, dst string) (bool, error) {
	if exists, done := s.attributes[dst]; done {
		return exists, nil
	}
	if err := makeSnapshotDir(dst); err != nil {
		return false, err
	}
	if err := s.copyWorkFile(dir, ".gitattributes", dst, ""); err != nil {
		return false, err
	}
	_, err := os.Lstat(filepath.Join(dst, ".gitattributes"))
	exists := !errors.Is(err, os.ErrNotExist)
	s.attributes[dst] = exists
	return exists, nil
}

func (s *gitSnapshot) markUntracked(ctx context.Context, gitBin string, source *os.File) error {
	level := []string{"."}
	for len(level) > 0 {
		var children []string
		for _, name := range level {
			if err := s.markUntrackedDir(source, name, &children); err != nil {
				return err
			}
		}
		// Ask Git to classify a whole batch after the parents' .gitignore
		// files are available. Ignored directories are never opened.
		level = level[:0]
		for batch := range slices.Chunk(children, snapshotIgnoreBatch) {
			cmd := s.command(ctx, gitBin, []string{"check-ignore", "--no-index", "-z", "--stdin"})
			// check-ignore does not accept --literal-pathspecs. A dot
			// prefix prevents leading colons from introducing pathspec magic.
			cmd.Stdin = strings.NewReader("./" + strings.Join(batch, "\x00./") + "\x00")
			raw, err := snapshotGitOutput(cmd, true)
			if err != nil {
				return err
			}
			ignored := make(map[string]bool)
			for item := range bytes.SplitSeq(raw, []byte{0}) {
				ignored[strings.TrimPrefix(string(item), "./")] = true
			}
			for _, child := range batch {
				if !ignored[child] {
					level = append(level, strings.TrimSuffix(child, "/"))
				}
			}
		}
	}
	return nil
}

func (s *gitSnapshot) markUntrackedDir(source *os.File, name string, children *[]string) error {
	if err := s.copier.ctx.Err(); err != nil {
		return err
	}
	dir, err := openSnapshotSourceDir(source, name)
	if snapshotPathMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()

	if s.secretDirInfo != nil {
		if dirInfo, statErr := dir.Stat(); statErr == nil && os.SameFile(dirInfo, s.secretDirInfo) {
			return nil
		}
	}
	if name != "." && s.isProtected != nil && s.isProtected(s.workTreePath, filepath.FromSlash(name)) {
		return nil
	}

	dst := filepath.Join(s.workTree, name)
	if name != "." {
		embedded, err := s.markEmbeddedRepository(dir, name, dst, false)
		if embedded || err != nil {
			return err
		}
	}
	if err := makeSnapshotDir(dst); err != nil {
		return err
	}
	if err := s.copyWorkFile(dir, ".gitignore", dst, ""); err != nil {
		return err
	}
	for {
		entries, err := dir.ReadDir(256)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := s.copier.countEntry(); err != nil {
				return err
			}
			if strings.EqualFold(entry.Name(), ".git") {
				continue
			}
			if entry.IsDir() {
				child := path.Join(name, entry.Name())
				if !s.gitlinks[child] {
					*children = append(*children, child+"/")
				}
				continue
			}
			if s.cleanTracked[path.Join(name, entry.Name())] {
				continue
			}
			dest := filepath.Join(dst, entry.Name())
			switch {
			case entry.Type()&os.ModeSymlink != 0:
				// Git status needs the entry's type, never its target.
				err = os.Symlink(".", dest)
			case entry.Type().IsRegular():
				f, createErr := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				err = createErr
				if f != nil {
					err = f.Close()
				}
			default:
				continue
			}
			if err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
		}
	}
}

func (s *gitSnapshot) copyWorkFile(dir *os.File, name, dstDir, trackedPath string) error {
	if err := s.copier.ctx.Err(); err != nil {
		return err
	}
	dst := filepath.Join(dstDir, name)
	_, err := os.Lstat(dst)
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dirFD := int(dir.Fd())
	var st unix.Stat_t
	if err := unix.Fstatat(dirFD, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		return s.copier.copyEntry(dirFD, name, dst, name, nil)
	case unix.S_IFDIR:
		if trackedPath == "" {
			return nil
		}
		subdir, err := openSnapshotDirAt(dir, name)
		if snapshotPathMissing(err) {
			return nil
		}
		if err != nil {
			return err
		}
		defer func() { _ = subdir.Close() }()
		copied, err := s.markEmbeddedRepository(subdir, trackedPath, dst, true)
		if copied || err != nil {
			return err
		}
		return makeSnapshotDir(dst)
	case unix.S_IFLNK:
		if trackedPath != "" {
			target := make([]byte, 4096)
			n, err := unix.Readlinkat(dirFD, name, target)
			if err != nil {
				return err
			}
			if n == len(target) {
				return fmt.Errorf("%w: Git snapshot symlink target is too long", domain.ErrForbidden)
			}
			return os.Symlink(string(target[:n]), dst)
		}
	}
	return nil
}

func snapshotGitOutput(cmd *exec.Cmd, exitOneOK bool) ([]byte, error) {
	out := &limitedWriter{limit: maxSnapshotPathsBytes + 1}
	stderr := &limitedWriter{limit: maxGitStderrBytes}
	cmd.Stdout = out
	cmd.Stderr = stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if err != nil && (!exitOneOK || !errors.As(err, &exitErr) || exitErr.ExitCode() != 1) {
		return nil, fmt.Errorf("read Git snapshot paths: %w: %s", err, strings.TrimSpace(stderr.buf.String()))
	}
	if out.buf.Len() > maxSnapshotPathsBytes {
		return nil, fmt.Errorf("%w: Git snapshot path list exceeds size limit", domain.ErrPayloadTooLarge)
	}
	return out.buf.Bytes(), nil
}

func makeSnapshotDir(name string) error {
	err := os.Mkdir(name, 0o700)
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(name)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: Git snapshot directory conflicts with another entry", domain.ErrForbidden)
	}
	return nil
}

func openSnapshotDirAt(parent *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func openSnapshotSourceDir(root *os.File, name string) (*os.File, error) {
	dir, err := openSnapshotDirAt(root, ".")
	if err != nil || name == "." {
		return dir, err
	}
	for component := range strings.SplitSeq(name, "/") {
		next, err := openSnapshotDirAt(dir, component)
		_ = dir.Close()
		if err != nil {
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

func snapshotPathMissing(err error) bool {
	return errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP)
}

func validSnapshotPath(name string) bool {
	for component := range strings.SplitSeq(name, "/") {
		if component == "" || component == "." || component == ".." || strings.EqualFold(component, ".git") {
			return false
		}
	}
	return true
}

// Stat identifies regular files using the entry types saved for Git status.
func (s *gitSnapshot) Stat(name string) (os.FileInfo, error) {
	return s.workRoot.Lstat(name)
}

// Open reads only a selected untracked file from the pinned working tree.
func (s *gitSnapshot) Open(name string) (*os.File, error) {
	if !validSnapshotPath(name) {
		return nil, domain.ErrForbidden
	}
	dir, err := openSnapshotSourceDir(s.workSource, path.Dir(name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()

	if s.secretDirInfo != nil {
		if dirInfo, statErr := dir.Stat(); statErr == nil && os.SameFile(dirInfo, s.secretDirInfo) {
			return nil, domain.ErrForbidden
		}
	}
	if name != "." && s.isProtected != nil && s.isProtected(s.workTreePath, filepath.FromSlash(name)) {
		return nil, domain.ErrForbidden
	}
	fd, err := unix.Openat(int(dir.Fd()), path.Base(name), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}
