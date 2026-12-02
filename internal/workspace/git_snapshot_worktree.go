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
					if err := s.copyTrackedPath(vp.workTreeFile, name, true); err != nil {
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
	if args[0] == "status" && !s.untrackedReady {
		if err := s.markUntracked(ctx, gitBin, vp.workTreeFile); err != nil {
			return fmt.Errorf("snapshot untracked Git entries: %w", err)
		}
		s.untrackedReady = true
	}
	return nil
}

func (s *gitSnapshot) copyTracked(ctx context.Context, gitBin string, source *os.File) error {
	raw, err := snapshotGitOutput(s.command(ctx, gitBin, []string{"ls-files", "--stage", "-z"}), false)
	if err != nil {
		return err
	}
	s.gitlinks = make(map[string]bool)
	lastPath := ""
	for record := range bytes.SplitSeq(raw, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		head, value, ok := bytes.Cut(record, []byte{'	'})
		if !ok {
			return fmt.Errorf("%w: invalid Git index entry", domain.ErrForbidden)
		}
		name := string(value)
		if bytes.HasPrefix(head, []byte("160000 ")) {
			s.gitlinks[name] = true
		}
		if name == lastPath {
			continue
		}
		lastPath = name
		if err := s.copier.countEntry(); err != nil {
			return err
		}
		if err := s.copyTrackedPath(source, name, false); err != nil {
			return err
		}
	}
	return nil
}

func (s *gitSnapshot) copyTrackedPath(source *os.File, name string, attributesOnly bool) error {
	if !validSnapshotPath(name) {
		return fmt.Errorf("%w: invalid Git work tree entry", domain.ErrForbidden)
	}
	dir := source
	defer func() {
		if dir != source {
			_ = dir.Close()
		}
	}()
	dst := s.workTree
	if parent := path.Dir(name); parent != "." {
		for component := range strings.SplitSeq(parent, "/") {
			if err := s.copyAttributes(dir, dst); err != nil {
				return err
			}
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
	if err := s.copyAttributes(dir, dst); err != nil {
		return err
	}
	if attributesOnly {
		return nil
	}
	return s.copier.copyWorkFile(dir, path.Base(name), dst, true)
}

func (s *gitSnapshot) copyAttributes(dir *os.File, dst string) error {
	if s.attributes[dst] {
		return nil
	}
	if err := makeSnapshotDir(dst); err != nil {
		return err
	}
	if err := s.copier.copyWorkFile(dir, ".gitattributes", dst, false); err != nil {
		return err
	}
	s.attributes[dst] = true
	return nil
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

	dst := filepath.Join(s.workTree, name)
	if err := makeSnapshotDir(dst); err != nil {
		return err
	}
	if err := s.copier.copyWorkFile(dir, ".gitignore", dst, false); err != nil {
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

func (c *snapshotCopier) copyWorkFile(dir *os.File, name, dstDir string, tracked bool) error {
	if err := c.ctx.Err(); err != nil {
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
		return c.copyEntry(dirFD, name, dst, name, nil)
	case unix.S_IFDIR:
		if tracked {
			return makeSnapshotDir(dst)
		}
	case unix.S_IFLNK:
		if tracked {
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
	fd, err := unix.Openat(int(dir.Fd()), path.Base(name), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}
