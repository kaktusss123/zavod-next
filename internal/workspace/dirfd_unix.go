//go:build unix

package workspace

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// openPinnedDir opens dirPath with O_RDONLY|O_DIRECTORY|O_NOFOLLOW and verifies
// via os.SameFile that the opened descriptor matches expectedInfo.
func openPinnedDir(dirPath string, expectedInfo os.FileInfo) (*os.File, error) {
	if expectedInfo == nil {
		return nil, fmt.Errorf("%w: missing expected directory info", domain.ErrForbidden)
	}
	f, err := os.OpenFile(dirPath, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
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
	if err := verifyOpenDirFilePath(f, dirPath); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// linkAcrossVerifiedDirs hardlinks srcName in srcDirPath to dstName in dstDirPath
// using pinned O_DIRECTORY|O_NOFOLLOW descriptors so no symlink traversal can occur.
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
	defer func() { _ = srcDir.Close() }()

	dstDir, err := openPinnedDir(dstDirPath, dstDirInfo)
	if err != nil {
		return err
	}
	defer func() { _ = dstDir.Close() }()

	if err := unix.Linkat(int(srcDir.Fd()), srcName, int(dstDir.Fd()), dstName, 0); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return os.ErrExist
		}
		return mapRootError(err)
	}
	return nil
}
