//go:build !linux

package transport

import (
	"errors"
	"os/exec"
	"syscall"
)

func useWatchdogByDefault() bool {
	return true
}

func configureDirectProcAttr(cmd *exec.Cmd) (*procWatchdog, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
	return nil, nil
}

func signalProcessGroup(pgid int, sig syscall.Signal) error {
	if pgid <= 0 {
		return nil
	}
	err := syscall.Kill(-pgid, sig)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}
