package workspace

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func cloneGitSnapshotFile(src *os.File, dst string, info os.FileInfo) (bool, error) {
	// Source flags can make a cloned file impossible to remove. A regular
	// byte copy has fresh permissions and file flags.
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Flags != 0 {
		return false, nil
	}
	err := unix.Fclonefileat(int(src.Fd()), unix.AT_FDCWD, dst, unix.CLONE_NOOWNERCOPY)
	if errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.ENOSYS) {
		return false, nil
	}
	return err == nil, err
}

// Darwin's /dev/fd duplicates the file description and shares its offset.
// Keep using private clones or copies for native Git to open independently.
func snapshotObjectFDDir() string { return "" }
