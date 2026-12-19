//go:build !linux

package transport

import (
	"context"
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
		// Darwin can reject signals while the last member is still exiting.
		// Only a confirmed empty group makes the denial harmless.
		ctx, cancel := context.WithTimeout(context.Background(), closeRetryDelay)
		defer cancel()
		if process.WaitGroupExit(ctx, pgid) == nil {
			return nil
		}
	}
	return err
}
