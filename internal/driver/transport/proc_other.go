//go:build !linux

package transport

import (
	"errors"
	"os/exec"
	"syscall"

	"github.com/kaktusss123/zavod-next/internal/process"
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
	if errors.Is(err, syscall.EPERM) {
		if live, checkErr := process.GroupAlive(pgid, 0); checkErr == nil && !live {
			return nil
		}
	}
	return err
}
