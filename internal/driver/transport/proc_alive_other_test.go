//go:build !linux

package transport_test

import (
	"errors"
	"os"

	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

func processAlive(pid int) bool {
	_, err := transport.InspectProcessIdentity(pid)
	return !errors.Is(err, os.ErrNotExist)
}
