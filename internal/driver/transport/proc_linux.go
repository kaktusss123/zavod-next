//go:build linux

package transport

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
)

func configureWatchdogChild(cmd *exec.Cmd) {
	// Linux delivers Pdeathsig when the OS thread that started the child exits.
	// Keep the watchdog goroutine on that thread until the watchdog process exits.
	runtime.LockOSThread()
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

// InspectProcessIdentity returns a PID-reuse-resistant identity string for pid
// on Linux derived from /proc/<pid>/stat ("linux:<starttime>:<comm>").
// Returns os.ErrNotExist when the process does not exist or is a zombie ('Z').
// Other read or parse failures are returned as non-ErrNotExist errors.
func InspectProcessIdentity(pid int) (string, error) {
	if pid <= 0 {
		return "", os.ErrNotExist
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return "", os.ErrNotExist
		}
		return "", fmt.Errorf("read /proc/%d/stat: %w", pid, err)
	}
	return parseLinuxProcStat(data)
}

// ProcessIdentity returns a PID-reuse-resistant identity string for pid on Linux
// derived from /proc/<pid>/stat starttime and comm ("linux:<starttime>:<comm>").
func ProcessIdentity(pid int) string {
	id, err := InspectProcessIdentity(pid)
	if err != nil {
		return ""
	}
	return id
}

func parseLinuxProcStat(data []byte) (string, error) {
	openIdx := bytes.IndexByte(data, '(')
	closeIdx := bytes.LastIndexByte(data, ')')
	if openIdx < 0 || closeIdx <= openIdx {
		return "", fmt.Errorf("malformed /proc stat: missing comm delimiters")
	}
	comm := string(data[openIdx+1 : closeIdx])
	fields := strings.Fields(string(data[closeIdx+1:]))
	// Field 3 of /proc/<pid>/stat (state) is fields[0].
	// Field 22 of /proc/<pid>/stat (starttime) is the 20th field after ')' (index 19).
	if len(fields) <= 19 {
		return "", fmt.Errorf("malformed /proc stat: insufficient fields (%d)", len(fields))
	}
	if fields[0] == "Z" || fields[0] == "X" {
		return "", os.ErrNotExist
	}
	startTime := fields[19]
	if startTime == "" {
		return "", fmt.Errorf("malformed /proc stat: empty starttime")
	}
	return "linux:" + startTime + ":" + comm, nil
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
