//go:build linux

package workspace

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	pinnedGitDirArg   = "--git-dir=/proc/self/fd/3"
	pinnedWorkTreeArg = "--work-tree=/proc/self/fd/4"
)

// prepareGitCommand pins git to the already-verified gitdir and work-tree directory
// descriptors via ExtraFiles (child fds 3 and 4) and /proc/self/fd/{3,4}, eliminating
// the string-path TOCTOU window between verifyUnchanged and exec.
func (i *Inspector) prepareGitCommand(
	cmdCtx context.Context,
	vp *verifiedProject,
	args []string,
) (*exec.Cmd, func(), error) {
	if vp == nil || vp.gitDirFile == nil || vp.workTreeFile == nil {
		return nil, func() {}, fmt.Errorf("%w: missing pinned git directory descriptors", domain.ErrForbidden)
	}

	gitFD, err := dupPinnedDirFD(vp.gitDirFile, vp.gitDirInfo, "git-dir")
	if err != nil {
		return nil, func() {}, err
	}
	workFD, err := dupPinnedDirFD(vp.workTreeFile, vp.rootInfo, "work-tree")
	if err != nil {
		_ = gitFD.Close()
		return nil, func() {}, err
	}

	closed := false
	cleanup := func() {
		if !closed {
			closed = true
			_ = gitFD.Close()
			_ = workFD.Close()
		}
	}

	fullArgs := make([]string, 0, len(args)+7)
	fullArgs = append(fullArgs,
		"--literal-pathspecs",
		pinnedGitDirArg,
		pinnedWorkTreeArg,
		"-c", "core.quotepath=false",
		"-c", "color.ui=never",
	)
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(cmdCtx, i.gitBin, fullArgs...)
	// Use a neutral working directory so cmd.Start never traverses vp.canonicalPath by string.
	cmd.Dir = "/"
	cmd.Env = sanitizedGitEnv()
	cmd.ExtraFiles = []*os.File{gitFD, workFD}
	return cmd, cleanup, nil
}

func dupPinnedDirFD(src *os.File, expectedInfo os.FileInfo, name string) (*os.File, error) {
	if src == nil || expectedInfo == nil {
		return nil, fmt.Errorf("%w: unverified pinned directory descriptor", domain.ErrForbidden)
	}

	rawConn, err := src.SyscallConn()
	if err != nil {
		return nil, fmt.Errorf("%w: access pinned descriptor: %w", domain.ErrForbidden, err)
	}

	var (
		dupFD  uintptr
		dupErr error
	)
	if ctrlErr := rawConn.Control(func(fd uintptr) {
		r1, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_DUPFD_CLOEXEC, 0)
		if errno != 0 {
			dupErr = errno
			return
		}
		dupFD = r1
	}); ctrlErr != nil {
		return nil, fmt.Errorf("%w: control pinned descriptor: %w", domain.ErrForbidden, ctrlErr)
	}
	if dupErr != nil {
		return nil, fmt.Errorf("%w: duplicate pinned descriptor: %w", domain.ErrForbidden, dupErr)
	}

	dupFile := os.NewFile(dupFD, name)
	if dupFile == nil {
		_ = syscall.Close(int(dupFD))
		return nil, fmt.Errorf("%w: wrap duplicated descriptor", domain.ErrForbidden)
	}

	info, err := dupFile.Stat()
	if err != nil {
		_ = dupFile.Close()
		return nil, fmt.Errorf("%w: stat duplicated descriptor: %w", domain.ErrForbidden, err)
	}
	if !info.IsDir() || !os.SameFile(info, expectedInfo) {
		_ = dupFile.Close()
		return nil, fmt.Errorf("%w: duplicated descriptor identity mismatch", domain.ErrForbidden)
	}
	return dupFile, nil
}
