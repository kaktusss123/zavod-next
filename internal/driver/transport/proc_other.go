//go:build !linux

package transport

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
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

// InspectProcessIdentity returns a PID-reuse-resistant identity string for pid on
// non-Linux Unix systems derived from `ps -o state=,lstart=,comm= -p <pid>`.
// Returns os.ErrNotExist when the process does not exist or is a zombie ('Z').
// Other ps execution or parse failures are returned as non-ErrNotExist errors.
func InspectProcessIdentity(pid int) (string, error) {
	if pid <= 0 {
		return "", os.ErrNotExist
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, "ps", "-o", "state=,lstart=,comm=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return "", os.ErrNotExist
		}
		return "", fmt.Errorf("inspect process %d via ps: %w", pid, err)
	}

	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return "", os.ErrNotExist
		}
		return "", fmt.Errorf("inspect process %d via ps: empty output", pid)
	}
	if nl := strings.IndexByte(trimmed, '\n'); nl >= 0 {
		trimmed = strings.TrimSpace(trimmed[:nl])
	}
	idx := strings.IndexAny(trimmed, " \t")
	if idx < 0 {
		if strings.HasPrefix(trimmed, "Z") {
			return "", os.ErrNotExist
		}
		return "", fmt.Errorf("inspect process %d via ps: malformed output %q", pid, trimmed)
	}
	state := trimmed[:idx]
	rest := strings.TrimSpace(trimmed[idx+1:])
	if strings.HasPrefix(state, "Z") {
		return "", os.ErrNotExist
	}
	if rest == "" {
		return "", fmt.Errorf("inspect process %d via ps: missing lstart/comm in %q", pid, trimmed)
	}
	return "ps:" + rest, nil
}

// ProcessIdentity returns a PID-reuse-resistant identity string for pid on
// non-Linux Unix systems derived from `ps -o state=,lstart=,comm= -p <pid>`.
func ProcessIdentity(pid int) string {
	id, err := InspectProcessIdentity(pid)
	if err != nil {
		return ""
	}
	return id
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
