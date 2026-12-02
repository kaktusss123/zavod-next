package process

import (
	"fmt"
	"os"
	"strings"
)

// BootID reads the Linux kernel's per-boot UUID.
func BootID() (string, error) {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", fmt.Errorf("read kernel boot ID: %w", err)
	}
	id := strings.TrimSpace(string(raw))
	if !validBootID(id) {
		return "", fmt.Errorf("invalid kernel boot ID")
	}
	return id, nil
}
