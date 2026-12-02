//go:build !linux

package engine

func defaultProcessIdentity(_ int) string {
	return ""
}
