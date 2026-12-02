//go:build !linux && !darwin

package engine

import "fmt"

func defaultInspectProcessIdentity(_ int) (string, error) {
	return "", fmt.Errorf("process identity inspection unsupported without IdentityFunc")
}
