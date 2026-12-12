package process

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

func groupHasMoreThan(pgid, excludePID, limit int) (bool, error) {
	err := syscall.Kill(-pgid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == excludePID {
			continue
		}
		// Avoid opening unrelated process stat files, which can be unreadable.
		group, err := unix.Getpgid(pid)
		if errors.Is(err, unix.ESRCH) || (err == nil && group != pgid) {
			continue
		}
		if err != nil {
			return false, err
		}
		raw, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		// A group member can exit after Getpgid and during the stat read.
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH) {
			continue
		}
		if err != nil {
			return false, err
		}
		idx := bytes.LastIndexByte(raw, ')')
		if idx < 0 || idx+2 >= len(raw) {
			return false, fmt.Errorf("invalid process state for PID %d", pid)
		}
		if state := raw[idx+2]; state != 'Z' && state != 'X' {
			if limit == 0 {
				return true, nil
			}
			limit--
		}
	}
	return false, nil
}

// WaitChildExit observes exit without reaping the child. Keeping the leader's
// PID reserved prevents its process-group ID from being recycled during close.
func WaitChildExit(pid int) error {
	for {
		err := unix.Waitid(unix.P_PID, pid, nil, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
