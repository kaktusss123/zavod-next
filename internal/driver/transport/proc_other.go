//go:build !linux

package transport

import (
	"errors"
	"os/exec"
	"syscall"
)

func configureWatchdogChild(*exec.Cmd) {}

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
