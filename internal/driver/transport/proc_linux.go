//go:build linux

package transport

import (
	"errors"
	"os/exec"
	"syscall"
)

// procWatchdog holds platform-specific parent-death resources.
// On Linux, Pdeathsig provides kernel-enforced SIGKILL on parent death.
type procWatchdog struct{}

func configureProcAttr(cmd *exec.Cmd) (*procWatchdog, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:   true,
		Pdeathsig: syscall.SIGKILL,
	}
	return &procWatchdog{}, nil
}

func (*procWatchdog) afterStart() {}

func (*procWatchdog) closeParent() {}

func resolvePGID(pid int) int {
	if pgid, err := syscall.Getpgid(pid); err == nil && pgid > 0 {
		return pgid
	}
	return pid
}

func signalProcessGroup(pgid int, sig syscall.Signal) error {
	if pgid <= 0 {
		return nil
	}
	err := syscall.Kill(-pgid, sig)
	if err == nil || errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EPERM) {
		return nil
	}
	return err
}
