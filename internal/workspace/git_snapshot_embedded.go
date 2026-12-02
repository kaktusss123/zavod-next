//go:build linux || darwin

package workspace

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Git recognizes an embedded repository from its administrative layout.
// Give it an inert copy of that layout without copying the checkout, index,
// configuration, or objects. Only tracked directory changes need real refs.
func (s *gitSnapshot) markEmbeddedRepository(source *os.File, name, dst string, tracked bool) (bool, error) {
	if err := s.copier.ctx.Err(); err != nil {
		return false, err
	}
	dotGit := filepath.Join(dst, ".git")
	if _, err := os.Lstat(dotGit); !errors.Is(err, os.ErrNotExist) {
		return err == nil, err
	}

	admin, err := s.openEmbeddedGitDir(source, name)
	if err != nil || admin == nil {
		return false, err
	}
	defer func() { _ = admin.Close() }()

	raw, err := readSnapshotMetadata(admin, "HEAD")
	head := strings.TrimSpace(string(raw))
	symbolic := strings.HasPrefix(head, "ref: refs/")
	if err != nil || (!symbolic && !gitObjectID(head)) {
		return false, err
	}
	for _, required := range []string{"objects", "refs"} {
		dir, err := openSnapshotDirAt(admin, required)
		if err != nil {
			if snapshotPathMissing(err) {
				return false, nil
			}
			return false, err
		}
		_ = dir.Close()
	}

	for _, dir := range []string{dst, dotGit, filepath.Join(dotGit, "objects"), filepath.Join(dotGit, "refs")} {
		if err := makeSnapshotDir(dir); err != nil {
			return false, err
		}
	}
	if !tracked {
		return true, os.WriteFile(filepath.Join(dotGit, "HEAD"), []byte("ref: refs/heads/snapshot\n"), 0o600)
	}

	reftable := false
	if symbolic {
		if err := s.copier.copyDir(admin, dotGit, ".", embeddedRefEntry); err != nil {
			return false, err
		}
		if err := validateSnapshotReftable(dotGit); err != nil {
			return false, err
		}
		_, err := os.Stat(filepath.Join(dotGit, "reftable", "tables.list"))
		reftable = err == nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}

	if s.sha256 || reftable {
		config := "[core]\nrepositoryformatversion = 1\n[extensions]\n"
		if s.sha256 {
			config += "objectformat = sha256\n"
		}
		if reftable {
			config += "refstorage = reftable\n"
		}
		if err := os.WriteFile(filepath.Join(dotGit, "config"), []byte(config), 0o600); err != nil {
			return false, err
		}
	}
	return true, os.WriteFile(filepath.Join(dotGit, "HEAD"), []byte(head+"\n"), 0o600)
}

func (s *gitSnapshot) openEmbeddedGitDir(source *os.File, name string) (*os.File, error) {
	dir, err := openSnapshotDirAt(source, ".git")
	if err == nil || !snapshotPathMissing(err) {
		return dir, err
	}

	raw, err := readSnapshotMetadata(source, ".git")
	if err != nil {
		return nil, err
	}
	target, ok := parseGitDirPointer(string(raw), filepath.Join(s.workSource.Name(), name))
	if !ok {
		return nil, nil
	}

	// Absorbed submodules store their Git metadata under modules in the
	// parent's pinned admin directory. A checkout can also use a separate
	// Git directory inside the project. Reject other pointer targets before
	// touching their paths, and resolve every accepted component O_NOFOLLOW.
	for _, root := range []*os.File{s.gitSource, s.commonSource, s.workSource} {
		if root == nil {
			continue
		}
		rel, err := filepath.Rel(root.Name(), target)
		if err != nil || !validSnapshotPath(rel) {
			continue
		}
		if root != s.workSource && !strings.HasPrefix(rel, "modules/") {
			continue
		}
		dir, err := openSnapshotSourceDir(root, rel)
		if !snapshotPathMissing(err) {
			return dir, err
		}
	}
	return nil, nil
}

func readSnapshotMetadata(dir *os.File, name string) ([]byte, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if snapshotPathMissing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(file, maxGitFileBytes+1))
	if len(data) > maxGitFileBytes {
		return nil, nil
	}
	return data, err
}

func embeddedRefEntry(name string) bool {
	first, tail, nested := strings.Cut(name, "/")
	switch first {
	case "refs":
		return true
	case "packed-refs":
		return !nested
	case "reftable":
		return !nested || tail == "tables.list" || snapshotReftableName.MatchString(tail)
	default:
		return false
	}
}
