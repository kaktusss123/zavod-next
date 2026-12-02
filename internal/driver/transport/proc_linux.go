//go:build linux

package transport

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

func useWatchdogByDefault() bool {
	return false
}

func configureDirectProcAttr(cmd *exec.Cmd) (*procWatchdog, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:   true,
		Pdeathsig: syscall.SIGKILL,
	}
	return nil, nil
}

// ProcessIdentity returns a PID-reuse-resistant identity string for pid on Linux
// derived from /proc/<pid>/stat starttime and comm ("linux:<starttime>:<comm>").
func ProcessIdentity(pid int) string {
	if pid <= 0 {
		return ""
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	return parseLinuxProcStat(data)
}

func parseLinuxProcStat(data []byte) string {
	openIdx := bytes.IndexByte(data, '(')
	closeIdx := bytes.LastIndexByte(data, ')')
	if openIdx < 0 || closeIdx <= openIdx {
		return ""
	}
	comm := string(data[openIdx+1 : closeIdx])
	fields := strings.Fields(string(data[closeIdx+1:]))
	// Field 22 of /proc/<pid>/stat (starttime) is the 20th field after ')' (index 19).
	if len(fields) <= 19 {
		return ""
	}
	startTime := fields[19]
	if startTime == "" {
		return ""
	}
	return "linux:" + startTime + ":" + comm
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
