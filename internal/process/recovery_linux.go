package process

import (
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// BindSignal opens a capability to the process before the caller verifies
// its identity. Group signals address the kernel's saved struct pid even
// if the leader is reaped and the numeric identifier is later recycled.
func BindSignal(pid, pgid int) (func(syscall.Signal) error, func(), error) {
	if pgid > 0 && pid != pgid {
		return nil, nil, fmt.Errorf("PID %d is not the group leader of PGID %d", pid, pgid)
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return nil, nil, err
	}
	flags := 0
	if pgid > 0 {
		flags = unix.PIDFD_SIGNAL_PROCESS_GROUP
	}
	signal := func(sig syscall.Signal) error {
		return unix.PidfdSendSignal(fd, sig, nil, flags)
	}
	return signal, func() { _ = unix.Close(fd) }, nil
}
