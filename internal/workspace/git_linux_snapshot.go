//go:build linux

package workspace

import "os"

func cloneGitSnapshotFile(_ *os.File, _ string) (bool, error) {
	return false, nil
}
