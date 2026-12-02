//go:build linux

package engine

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func defaultInspectProcessIdentity(pid int) (string, error) {
	if pid <= 0 {
		return "", os.ErrNotExist
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return "", os.ErrNotExist
		}
		return "", err
	}
	return parseLinuxProcStatIdentity(data)
}

func parseLinuxProcStatIdentity(data []byte) (string, error) {
	open := bytes.IndexByte(data, '(')
	closeIdx := bytes.LastIndexByte(data, ')')
	if open < 0 || closeIdx <= open || closeIdx+1 >= len(data) {
		return "", fmt.Errorf("malformed /proc/stat: missing comm delimiters")
	}
	comm := string(data[open+1 : closeIdx])
	fields := strings.Fields(string(data[closeIdx+1:]))
	// In /proc/<pid>/stat, field 3 (state) is index 0 after ')', so field 22 (starttime) is index 19.
	if len(fields) <= 19 {
		return "", fmt.Errorf("malformed /proc/stat: expected >19 fields after comm, got %d", len(fields))
	}
	if fields[0] == "Z" {
		return "", os.ErrNotExist
	}
	startTime := fields[19]
	if startTime == "" {
		return "", fmt.Errorf("malformed /proc/stat: empty starttime")
	}
	return "linux:" + startTime + ":" + comm, nil
}
