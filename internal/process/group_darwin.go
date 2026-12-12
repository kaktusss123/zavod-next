package process

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

const zombie = 5 // SZOMB, in XNU's sys/proc.h

func groupHasMoreThan(pgid, excludePID, limit int) (bool, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil {
		return false, err
	}
	for _, proc := range procs {
		if int(proc.Proc.P_pid) != excludePID && proc.Proc.P_stat != zombie {
			if limit == 0 {
				return true, nil
			}
			limit--
		}
	}
	return false, nil
}

// WaitChildExit uses a process notification without reaping the child.
func WaitChildExit(pid int) error {
	queue, err := unix.Kqueue()
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(queue) }()
	change := unix.Kevent_t{Ident: uint64(pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD | unix.EV_ONESHOT, Fflags: unix.NOTE_EXIT}
	events := make([]unix.Kevent_t, 1)
	for {
		n, err := unix.Kevent(queue, []unix.Kevent_t{change}, events, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if errors.Is(err, unix.ESRCH) {
			return confirmUnreapedExit(pid)
		}
		if err != nil {
			return err
		}
		if n == 1 && events[0].Flags&unix.EV_ERROR != 0 {
			if events[0].Data == int64(unix.ESRCH) {
				// Registration can race with the unreaped child becoming a zombie.
				return confirmUnreapedExit(pid)
			}
			return syscall.Errno(events[0].Data)
		}
		return nil
	}
}

func confirmUnreapedExit(pid int) error {
	_, err := InspectLiveIdentity(pid)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return unix.ESRCH
}

func InspectLiveIdentity(pid int) (string, error) {
	if pid <= 0 {
		return "", os.ErrNotExist
	}
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		if errors.Is(unix.Kill(pid, 0), unix.ESRCH) {
			return "", os.ErrNotExist
		}
		return "", err
	}
	if proc.Proc.P_stat == zombie {
		return "", os.ErrNotExist
	}
	return fmt.Sprintf("darwin:%d:%d", proc.Proc.P_starttime.Sec, proc.Proc.P_starttime.Usec), nil
}
