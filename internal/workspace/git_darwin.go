package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

func (i *Inspector) prepareGitCommand(ctx context.Context, vp *verifiedProject, args []string) (*exec.Cmd, func(), error) {
	if vp.snapshot == nil {
		snapshot, err := i.snapshotGitProject(ctx, vp)
		if err != nil {
			return nil, func() {}, err
		}
		vp.snapshot = snapshot
	}
	return vp.snapshot.command(ctx, i.gitBin, args), func() {}, nil
}

func cloneGitSnapshotFile(src *os.File, dst string) (bool, error) {
	info, err := src.Stat()
	if err != nil {
		return false, err
	}
	// Source flags can make a cloned file impossible to remove. A regular
	// byte copy has fresh permissions and file flags.
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Flags != 0 {
		return false, nil
	}
	err = unix.Fclonefileat(int(src.Fd()), unix.AT_FDCWD, dst, unix.CLONE_NOOWNERCOPY)
	if errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.ENOSYS) {
		return false, nil
	}
	return err == nil, err
}
