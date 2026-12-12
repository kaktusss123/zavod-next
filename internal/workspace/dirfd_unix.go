//go:build unix

package workspace

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// configureSubprocessGroup places cmd in its own process group so context
// cancellation terminates the entire process tree (e.g. git + ssh/remote-https)
// and caps WaitDelay so leaked child fds cannot stall cmd.Run indefinitely.
func configureSubprocessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return nil
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second
}

// openPinnedDir opens dirPath with O_RDONLY|O_DIRECTORY|O_NOFOLLOW and verifies
// via os.SameFile that the opened descriptor matches expectedInfo.
func openPinnedDir(dirPath string, expectedInfo os.FileInfo) (*os.File, error) {
	if expectedInfo == nil {
		return nil, fmt.Errorf("%w: missing expected directory info", domain.ErrForbidden)
	}
	f, err := os.OpenFile(dirPath, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, mapRootError(err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, mapRootError(err)
	}
	if !info.IsDir() || !os.SameFile(info, expectedInfo) {
		_ = f.Close()
		return nil, fmt.Errorf("%w: pinned directory identity mismatch", domain.ErrForbidden)
	}
	if err := verifyOpenDirFilePath(f, dirPath); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
