//go:build !linux

package process

import (
	"errors"
	"syscall"
)

func BindSignal(_, _ int) (func(syscall.Signal) error, func(), error) {
	return nil, nil, errors.New("safe stale process-group signalling unavailable")
}
