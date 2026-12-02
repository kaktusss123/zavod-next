//go:build linux

package engine

import (
	"bytes"
	"os"
	"strconv"
	"strings"
)

func defaultProcessIdentity(pid int) string {
	if pid <= 0 {
		return ""
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	return parseLinuxProcStatIdentity(data)
}

func parseLinuxProcStatIdentity(data []byte) string {
	open := bytes.IndexByte(data, '(')
	closeIdx := bytes.LastIndexByte(data, ')')
	if open < 0 || closeIdx <= open || closeIdx+1 >= len(data) {
		return ""
	}
	comm := string(data[open+1 : closeIdx])
	fields := strings.Fields(string(data[closeIdx+1:]))
	// In /proc/<pid>/stat, field 3 (state) is index 0 after ')', so field 22 (starttime) is index 19.
	if len(fields) <= 19 {
		return ""
	}
	startTime := fields[19]
	if startTime == "" {
		return ""
	}
	return "linux:" + startTime + ":" + comm
}
