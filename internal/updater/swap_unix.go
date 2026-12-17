//go:build unix

package updater

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// RestartPlan holds a verified staged binary and cross-process update lock ready
// for atomic swap and in-place syscall.Exec after clean server teardown.
type RestartPlan struct {
	ExecPath      string
	StagedPath    string
	StageDir      string
	BackupPath    string
	TargetRelease domain.UpdateRelease

	mu       sync.Mutex
	lockFile *os.File
}

// Cleanup releases the update lock and removes any leftover staging directory.
// It is safe to call multiple times or after FinalizeSwapAndExec.
func (p *RestartPlan) Cleanup() {
	if p == nil {
		return
	}
	if p.StageDir != "" {
		_ = os.RemoveAll(p.StageDir)
	}
	p.releaseLock()
}

func (p *RestartPlan) releaseLock() {
	p.mu.Lock()
	f := p.lockFile
	p.lockFile = nil
	p.mu.Unlock()
	if f != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
}

func acquireUpdateLock(execPath string) (*os.File, error) {
	lockPath := execPath + ".update.lock"
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open update lock %s: %w", lockPath, err)
	}
	syscall.CloseOnExec(int(f.Fd()))
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("%w: another update is already in progress", domain.ErrConflict)
		}
		return nil, fmt.Errorf("lock %s: %w", lockPath, err)
	}
	return f, nil
}

// FinalizeSwapAndExec backs up the current executable to <execPath>.prev,
// atomically swaps the verified staged binary into <execPath>, removes the staging
// directory, and execs the new binary in place. The O_CLOEXEC flock remains held
// across swap, exec, and any rollback so the kernel releases it atomically on
// successful exec and deferred cleanup releases it if exec and rollback return.
func FinalizeSwapAndExec(plan *RestartPlan, origArgs, origEnv []string) error {
	return finalizeSwapAndExecWith(plan, origArgs, origEnv, syscall.Exec)
}

func finalizeSwapAndExecWith(
	plan *RestartPlan,
	origArgs, origEnv []string,
	execFn func(argv0 string, argv []string, envv []string) error,
) error {
	if plan == nil || plan.ExecPath == "" || plan.StagedPath == "" {
		return fmt.Errorf("invalid restart plan")
	}
	defer plan.releaseLock()
	if execFn == nil {
		execFn = syscall.Exec
	}

	backupPath := plan.BackupPath
	if backupPath == "" {
		backupPath = plan.ExecPath + ".prev"
	}

	if err := checkReplaceableFile(plan.ExecPath, false); err != nil {
		plan.Cleanup()
		return err
	}
	if err := checkReplaceableFile(backupPath, true); err != nil {
		plan.Cleanup()
		return err
	}

	// Stage backup copy inside StageDir before atomically replacing <execPath>.prev.
	tmpBackup := filepath.Join(plan.StageDir, "previous")
	if err := copyRegularFile(plan.ExecPath, tmpBackup); err != nil {
		plan.Cleanup()
		return fmt.Errorf("copy backup binary: %w", err)
	}
	if err := os.Rename(tmpBackup, backupPath); err != nil {
		plan.Cleanup()
		return fmt.Errorf("install backup binary %s: %w", backupPath, err)
	}
	if err := os.Rename(plan.StagedPath, plan.ExecPath); err != nil {
		plan.Cleanup()
		return fmt.Errorf("swap updated binary into %s: %w", plan.ExecPath, err)
	}

	if plan.StageDir != "" {
		_ = os.RemoveAll(plan.StageDir)
	}

	args := origArgs
	if len(args) == 0 {
		args = []string{plan.ExecPath}
	}

	execErr := execFn(plan.ExecPath, args, origEnv)
	if execErr == nil {
		return nil
	}

	// Best-effort rollback: restore backup into execPath while keeping backupPath intact.
	restoreErr := restoreBackupBinary(backupPath, plan.ExecPath)
	if restoreErr != nil {
		return fmt.Errorf("exec updated binary: %w (rollback failed: %w)", execErr, restoreErr)
	}
	retryErr := execFn(plan.ExecPath, args, origEnv)
	if retryErr == nil {
		return nil
	}
	return fmt.Errorf("exec updated binary: %w (rollback exec failed: %w)", execErr, retryErr)
}

func checkReplaceableFile(path string, allowAbsent bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if allowAbsent && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("inspect %s: %w", path, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to replace symlink %s", path)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("expected regular file at %s", path)
	}
	return nil
}

func copyRegularFile(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()

	fi, err := src.Stat()
	if err != nil {
		return err
	}
	mode := fi.Mode().Perm()
	if mode == 0 {
		mode = 0o755
	}

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Chmod(mode); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		return err
	}
	return dst.Close()
}

func restoreBackupBinary(backupPath, execPath string) error {
	tmp, err := os.CreateTemp(filepath.Dir(execPath), ".zavod-restore.*")
	if err == nil {
		tmpPath := tmp.Name()
		_ = tmp.Close()
		if copyErr := copyRegularFile(backupPath, tmpPath); copyErr == nil {
			if renameErr := os.Rename(tmpPath, execPath); renameErr == nil {
				return nil
			}
		}
		_ = os.Remove(tmpPath)
	}
	return os.Rename(backupPath, execPath)
}
