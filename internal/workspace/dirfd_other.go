//go:build !unix

package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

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

func linkAcrossVerifiedDirs(
	srcDirPath string,
	srcDirInfo os.FileInfo,
	srcName string,
	dstDirPath string,
	dstDirInfo os.FileInfo,
	dstName string,
) error {
	srcDir, err := openPinnedDir(srcDirPath, srcDirInfo)
	if err != nil {
		return err
	}
	_ = srcDir.Close()
	dstDir, err := openPinnedDir(dstDirPath, dstDirInfo)
	if err != nil {
		return err
	}
	_ = dstDir.Close()
	if err := os.Link(filepath.Join(srcDirPath, srcName), filepath.Join(dstDirPath, dstName)); err != nil {
		if errors.Is(err, os.ErrExist) {
			return os.ErrExist
		}
		return mapRootError(err)
	}
	return nil
}
