//go:build linux

package transport_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
)

func processAlive(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return false
	}
	// On Linux, a zombie awaiting reap by PID 1 may briefly answer kill(0); treat 'Z' state as dead.
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	idx := bytes.LastIndexByte(stat, ')')
	if idx < 0 {
		return false
	}
	fields := strings.Fields(string(stat[idx+1:]))
	if len(fields) == 0 || fields[0] == "Z" {
		return false
	}
	return true
}
