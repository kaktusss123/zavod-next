//go:build !linux && !darwin

package process

import (
	"errors"
	"syscall"
)

func groupHasMoreThan(pgid, _, _ int) (bool, error) {
	err := syscall.Kill(-pgid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return false, errors.New("process-group inspection unavailable")
}

func WaitChildExit(_ int) error {
	return errors.New("child exit observation unavailable")
}
