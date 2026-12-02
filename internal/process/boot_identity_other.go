//go:build !linux

package process

// BootID returns an empty identifier on platforms without Linux boot IDs.
func BootID() (string, error) { return "", nil }
