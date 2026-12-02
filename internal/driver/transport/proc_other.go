//go:build !linux

package transport

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// ParentWatchdogFDEnv exposes the inherited pipe file descriptor number on
// platforms without Linux Pdeathsig. When the parent process dies (including
// via SIGKILL), the read end immediately yields EOF so cooperative children
// or wrappers can terminate cleanly.
const ParentWatchdogFDEnv = "ZAVOD_PARENT_WATCHDOG_FD"

type procWatchdog struct {
	readEnd  *os.File
	writeEnd *os.File
}

func configureProcAttr(cmd *exec.Cmd) (*procWatchdog, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}

	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create parent watchdog pipe: %w", err)
	}

	fdNum := 3 + len(cmd.ExtraFiles)
	cmd.ExtraFiles = append(cmd.ExtraFiles, r)
	cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%d", ParentWatchdogFDEnv, fdNum))

	return &procWatchdog{
		readEnd:  r,
		writeEnd: w,
	}, nil
}

func (w *procWatchdog) afterStart() {
	if w != nil && w.readEnd != nil {
		_ = w.readEnd.Close()
		w.readEnd = nil
	}
}

func (w *procWatchdog) closeParent() {
	if w == nil {
		return
	}
	if w.readEnd != nil {
		_ = w.readEnd.Close()
		w.readEnd = nil
	}
	if w.writeEnd != nil {
		_ = w.writeEnd.Close()
		w.writeEnd = nil
	}
}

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
