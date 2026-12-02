//go:build linux

package workspace

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func cloneGitSnapshotFile(src *os.File, dst string, info os.FileInfo) (bool, error) {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600|info.Mode()&0o111)
	if err != nil {
		return false, err
	}
	cloneErr := unix.IoctlFileClone(int(f.Fd()), int(src.Fd()))
	closeErr := f.Close()
	if cloneErr == nil {
		return true, closeErr
	}
	if err := errors.Join(closeErr, os.Remove(dst)); err != nil {
		return false, errors.Join(cloneErr, err)
	}
	switch {
	case errors.Is(cloneErr, unix.EXDEV), errors.Is(cloneErr, unix.EOPNOTSUPP),
		errors.Is(cloneErr, unix.ENOTTY), errors.Is(cloneErr, unix.ENOSYS), errors.Is(cloneErr, unix.EINVAL):
		return false, nil
	default:
		return false, cloneErr
	}
}

func snapshotObjectFDDir() string {
	const fdDir = "/proc/self/fd"
	var st unix.Statfs_t
	if unix.Statfs(fdDir, &st) == nil && st.Type == unix.PROC_SUPER_MAGIC {
		return fdDir
	}
	return ""
}
