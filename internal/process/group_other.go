//go:build !linux && !darwin

package process

import "errors"

func groupAlive(_, _ int) (bool, error) {
	return false, errors.New("process-group inspection unavailable")
}

func WaitChildExit(_ int) error {
	return errors.New("child exit observation unavailable")
}
