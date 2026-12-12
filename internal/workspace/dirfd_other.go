//go:build !unix

package workspace

import (
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func configureSubprocessGroup(cmd *exec.Cmd) {
	cmd.WaitDelay = 2 * time.Second
}

func openPinnedDir(dirPath string, expectedInfo os.FileInfo) (*os.File, error) {
	if expectedInfo == nil {
		return nil, fmt.Errorf("%w: missing expected directory info", domain.ErrForbidden)
	}
	f, err := os.Open(dirPath)
	if err != nil {
		return nil, mapRootError(err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, mapRootError(err)
	}
	if !info.IsDir() || !os.SameFile(info, expectedInfo) {
		_ = f.Close()
		return nil, fmt.Errorf("%w: pinned directory identity mismatch", domain.ErrForbidden)
	}
	return f, nil
}
