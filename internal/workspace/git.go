package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type gitRunResult struct {
	stdout    []byte
	stderr    string
	truncated bool
	exitCode  int
}

type porcelainCounts struct {
	staged    int
	unstaged  int
	untracked []string
}

type limitedWriter struct {
	buf   bytes.Buffer
	limit int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	remaining := w.limit - w.buf.Len()
	if remaining > 0 {
		take := min(remaining, len(p))
		_, _ = w.buf.Write(p[:take])
	}
	return len(p), nil
}

// InspectWorkspace inspects each attached project strictly read-only.
// Failures in a single project are reported in WorkspaceProjectStatus.Error
// without failing the entire inspection unless ctx is canceled.
func (i *Inspector) InspectWorkspace(ctx context.Context, projects []domain.ProjectRef) (domain.WorkspaceView, error) {
	if err := ctx.Err(); err != nil {
		return domain.WorkspaceView{}, err
	}
	if len(projects) <= 1 {
		statuses := make([]domain.WorkspaceProjectStatus, 0, len(projects))
		for _, p := range projects {
			if err := ctx.Err(); err != nil {
				return domain.WorkspaceView{}, err
			}
			statuses = append(statuses, i.inspectSingleProject(ctx, p))
		}
		return domain.WorkspaceView{Projects: statuses}, nil
	}

	const maxConcurrentProjects = 8
	statuses := make([]domain.WorkspaceProjectStatus, len(projects))
	sem := make(chan struct{}, min(len(projects), maxConcurrentProjects))
	var wg sync.WaitGroup
	for idx, p := range projects {
		sem <- struct{}{}
		wg.Add(1)
		go func(pos int, ref domain.ProjectRef) {
			defer wg.Done()
			defer func() { <-sem }()
			statuses[pos] = i.inspectSingleProject(ctx, ref)
		}(idx, p)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return domain.WorkspaceView{}, err
	}
	return domain.WorkspaceView{Projects: statuses}, nil
}

func (i *Inspector) inspectSingleProject(ctx context.Context, p domain.ProjectRef) domain.WorkspaceProjectStatus {
	status := domain.WorkspaceProjectStatus{
		Project:         p,
		AgentKitTaskRef: p.AgentKitTaskRef,
	}

	vp, err := verifyProjectDir(p)
	if err != nil {
		status.Error = err.Error()
		return status
	}
	defer vp.close()

	status.Project.CanonicalPath = vp.canonicalPath
	status.Project.Kind = vp.kind

	if vp.kind == domain.ProjectKindDir {
		if ref := detectAgentKitTaskRef(vp.root, vp.kind, vp.gitDirPath, ""); ref != "" {
			status.AgentKitTaskRef = ref
		}
		return status
	}

	statusArgs := i.appendProtectedExcludePathspec(
		[]string{"status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=dirty"},
		vp.canonicalPath,
	)

	var (
		branchRes gitRunResult
		branchErr error
		shaRes    gitRunResult
		shaErr    error
		statusRes gitRunResult
		statusErr error
		gitWG     sync.WaitGroup
	)
	gitWG.Add(3)
	go func() {
		defer gitWG.Done()
		branchRes, branchErr = i.runGit(ctx, vp, maxGitFileBytes, "symbolic-ref", "--quiet", "--short", "HEAD")
	}()
	go func() {
		defer gitWG.Done()
		shaRes, shaErr = i.runGit(ctx, vp, maxGitFileBytes, "rev-parse", "--verify", "--quiet", "HEAD")
	}()
	go func() {
		defer gitWG.Done()
		statusRes, statusErr = i.runGit(ctx, vp, i.maxDiffBytes, statusArgs...)
	}()
	gitWG.Wait()

	// Branch name (works for both committed and unborn branches; returns exit 1 on detached HEAD).
	if branchErr == nil {
		status.Branch = strings.TrimSpace(string(branchRes.stdout))
	} else if errors.Is(branchErr, domain.ErrForbidden) || (branchRes.exitCode == 0 && ctx.Err() != nil) {
		status.Error = branchErr.Error()
		return status
	}

	// HEAD SHA (returns non-zero on unborn repository with no commits yet).
	if shaErr == nil {
		status.HeadSHA = strings.TrimSpace(string(shaRes.stdout))
	} else if errors.Is(shaErr, domain.ErrForbidden) || (shaRes.exitCode == 0 && ctx.Err() != nil) {
		if errors.Is(shaErr, domain.ErrForbidden) {
			status.Branch = ""
		}
		status.Error = shaErr.Error()
		return status
	}

	// Working tree / index status.
	if statusErr != nil {
		if errors.Is(statusErr, domain.ErrForbidden) {
			status.Branch = ""
			status.HeadSHA = ""
			status.Error = statusErr.Error()
			return status
		}
		status.Error = formatGitError("git status", statusRes, statusErr)
		return status
	}

	counts := parsePorcelainV1ZFiltered(statusRes.stdout, func(entryPath string) bool {
		return i.isProtectedRootRel(vp.canonicalPath, filepath.FromSlash(entryPath))
	})
	status.StagedCount = counts.staged
	status.UnstagedCount = counts.unstaged
	status.UntrackedCount = len(counts.untracked)
	status.Dirty = status.StagedCount > 0 || status.UnstagedCount > 0 || status.UntrackedCount > 0

	if ref := detectAgentKitTaskRef(vp.root, vp.kind, vp.gitDirPath, status.Branch); ref != "" {
		status.AgentKitTaskRef = ref
	}

	return status
}

func (i *Inspector) runGit(ctx context.Context, vp *verifiedProject, maxOutBytes int, args ...string) (gitRunResult, error) {
	return i.runGitWithTimeout(ctx, vp, i.gitTimeout, maxOutBytes, args...)
}

var errUnsafeGitConfig = errors.New("unsafe repository git config")

func isUnsafeGitConfigKey(key string) bool {
	key = strings.ToLower(key)
	return key == "core.worktree" ||
		key == "extensions.worktreeconfig" ||
		key == "core.alternaterefscommand" ||
		strings.HasPrefix(key, "include.") ||
		strings.HasPrefix(key, "includeif.") ||
		strings.HasPrefix(key, "filter.") ||
		strings.HasSuffix(key, ".mergeoptions") ||
		strings.HasSuffix(key, ".driver")
}

func (i *Inspector) ensureSafeGitConfig(ctx context.Context, vp *verifiedProject) (string, error) {
	if vp == nil || vp.kind == domain.ProjectKindDir {
		return "", nil
	}
	vp.configMu.Lock()
	defer vp.configMu.Unlock()
	if vp.configDone {
		return vp.configOutput, vp.configErr
	}

	var configPath string
	switch vp.kind {
	case domain.ProjectKindRepo:
		if info, err := vp.root.Lstat(".git/config"); err != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("%w: repository .git/config must be a regular file", domain.ErrForbidden)
		}
		if _, err := vp.root.Lstat(".git/commondir"); !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: regular repository must not contain .git/commondir", domain.ErrForbidden)
		}
		configPath = filepath.Join(vp.canonicalPath, ".git", "config")
	case domain.ProjectKindWorktree:
		commonDir := commonGitDirPath(vp)
		if commonDir == "" {
			return "", fmt.Errorf("%w: linked worktree missing common git directory", domain.ErrForbidden)
		}
		commonRoot, err := os.OpenRoot(commonDir)
		if err != nil {
			return "", fmt.Errorf("%w: open worktree common git dir: %w", domain.ErrForbidden, err)
		}
		info, statErr := commonRoot.Lstat("config")
		_ = commonRoot.Close()
		if statErr != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("%w: repository git config must be a regular file", domain.ErrForbidden)
		}
		configPath = filepath.Join(commonDir, "config")
	default:
		return "", domain.ErrForbidden
	}

	res, err := i.runGitExec(ctx, vp, i.gitTimeout, 256<<10, false, "config", "--no-includes", "--file", configPath, "--null", "--list")
	if err != nil {
		if ctx.Err() == nil {
			vp.configDone = true
			vp.configErr = err
		}
		return "", err
	}
	if res.truncated {
		err = fmt.Errorf("%w: %w: repository git config exceeds size limit", domain.ErrForbidden, errUnsafeGitConfig)
		vp.configDone = true
		vp.configErr = err
		return "", err
	}
	raw := string(res.stdout)
	for line := range strings.SplitSeq(raw, "\x00") {
		key, _, _ := strings.Cut(line, "\n")
		if isUnsafeGitConfigKey(key) {
			err = fmt.Errorf("%w: %w: disallowed option %q", domain.ErrForbidden, errUnsafeGitConfig, key)
			vp.configDone = true
			vp.configErr = err
			return "", err
		}
	}
	vp.configDone = true
	vp.configOutput = raw
	return raw, nil
}

func (i *Inspector) runGitWithTimeout(ctx context.Context, vp *verifiedProject, timeout time.Duration, maxOutBytes int, args ...string) (gitRunResult, error) {
	return i.runGitExec(ctx, vp, timeout, maxOutBytes, true, args...)
}

func (i *Inspector) runGitExec(ctx context.Context, vp *verifiedProject, timeout time.Duration, maxOutBytes int, checkConfig bool, args ...string) (gitRunResult, error) {
	if err := ctx.Err(); err != nil {
		return gitRunResult{}, err
	}
	if err := vp.verifyUnchanged(); err != nil {
		return gitRunResult{}, err
	}

	if timeout <= 0 {
		timeout = i.gitTimeout
	}
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var (
		cmd *exec.Cmd
		err error
	)
	if checkConfig {
		cmd, err = i.prepareGitCommand(cmdCtx, vp, args)
	} else {
		cmd, err = i.prepareGitCommandRaw(cmdCtx, vp, args)
	}
	if err != nil {
		return gitRunResult{}, err
	}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return gitRunResult{}, fmt.Errorf("git stdout pipe: %w", err)
	}
	stderrBuf := &limitedWriter{limit: maxGitStderrBytes}
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		return gitRunResult{}, fmt.Errorf("start git: %w", err)
	}

	stdout, truncated, readErr := readBoundedStdout(stdoutPipe, maxOutBytes)
	if truncated {
		_ = stdoutPipe.Close()
		cancel()
	}

	waitErr := cmd.Wait()
	if postErr := vp.verifyUnchanged(); postErr != nil {
		return gitRunResult{}, postErr
	}

	res := gitRunResult{
		stdout:    stdout,
		stderr:    strings.TrimSpace(stderrBuf.buf.String()),
		truncated: truncated,
	}

	if truncated {
		return res, nil
	}
	if readErr != nil {
		return res, readErr
	}
	if waitErr != nil {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if errors.Is(cmdCtx.Err(), context.DeadlineExceeded) {
			return res, fmt.Errorf("git command timed out after %s: %w", timeout, context.DeadlineExceeded)
		}
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.exitCode = exitErr.ExitCode()
		}
		return res, waitErr
	}

	return res, nil
}

func (i *Inspector) prepareGitCommand(ctx context.Context, vp *verifiedProject, args []string) (*exec.Cmd, error) {
	if _, err := i.ensureSafeGitConfig(ctx, vp); err != nil {
		return nil, err
	}
	return i.prepareGitCommandRaw(ctx, vp, args)
}

func (i *Inspector) prepareGitCommandRaw(ctx context.Context, vp *verifiedProject, args []string) (*exec.Cmd, error) {
	fullArgs := make([]string, 0, len(args)+24)
	fullArgs = append(fullArgs,
		"-C", vp.canonicalPath,
		"-c", "core.fsmonitor=false",
		"-c", "diff.external=",
		"-c", "diff.noprefix=false",
		"-c", "diff.mnemonicPrefix=false",
		"-c", "core.pager=cat",
		"-c", "protocol.ext.allow=never",
		"-c", "core.quotepath=false",
		"-c", "submodule.recurse=false",
		"-c", "core.hooksPath=/dev/null",
		"-c", "log.showSignature=false",
		"-c", "gpg.program=/bin/false",
	)
	fullArgs = append(fullArgs, args...)
	cmd := exec.CommandContext(ctx, i.gitBin, fullArgs...)
	cmd.Env = append(sanitizedGitEnv(), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	configureSubprocessGroup(cmd)
	return cmd, nil
}

func (i *Inspector) protectedExcludeRel(repoRoot string) string {
	secretDir, err := i.SecretFilesDir()
	if err != nil || secretDir == "" || repoRoot == "" {
		return ""
	}
	rel, err := filepath.Rel(repoRoot, secretDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(rel)
}

func (i *Inspector) appendProtectedExcludePathspec(args []string, repoRoot string) []string {
	rel := i.protectedExcludeRel(repoRoot)
	if rel == "" {
		return args
	}
	return append(args, "--", ".", ":(exclude,literal)"+rel)
}

func sanitizedGitEnv() []string {
	env := []string{
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_PAGER=cat",
		"LC_ALL=C",
	}
	if pathEnv := os.Getenv("PATH"); pathEnv != "" {
		env = append(env, "PATH="+pathEnv)
	}
	return env
}

func readBoundedStdout(r io.Reader, limit int) ([]byte, bool, error) {
	if limit <= 0 {
		limit = DefaultMaxDiffBytes
	}
	maxRead := limit + 1
	buf := make([]byte, 0, min(maxRead, 64<<10))
	chunk := make([]byte, 32<<10)

	for len(buf) < maxRead {
		remaining := maxRead - len(buf)
		readSlice := chunk
		if len(readSlice) > remaining {
			readSlice = chunk[:remaining]
		}
		n, err := r.Read(readSlice)
		if n > 0 {
			buf = append(buf, readSlice[:n]...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return buf, false, err
		}
	}

	if len(buf) > limit {
		return buf[:limit], true, nil
	}
	return buf, false, nil
}

func parsePorcelainV1ZFiltered(raw []byte, skip func(string) bool) porcelainCounts {
	var counts porcelainCounts
	entries := bytes.Split(raw, []byte{0})
	for idx := 0; idx < len(entries); idx++ {
		rec := entries[idx]
		if len(rec) < 4 || rec[2] != ' ' {
			continue
		}
		x := rec[0]
		y := rec[1]
		entryPath := string(rec[3:])
		oldPath := ""

		// In porcelain v1 -z, rename/copy records are followed by an extra NUL-terminated original path.
		if (x != '?' || y != '?') && (x != '!' || y != '!') && (x == 'R' || x == 'C' || y == 'R' || y == 'C') {
			if idx+1 < len(entries) {
				oldPath = string(entries[idx+1])
			}
			idx++
		}

		if skip != nil && ((entryPath != "" && skip(entryPath)) || (oldPath != "" && skip(oldPath))) {
			continue
		}

		if x == '?' && y == '?' {
			if entryPath != "" {
				counts.untracked = append(counts.untracked, entryPath)
			}
			continue
		}
		if x == '!' && y == '!' {
			continue
		}

		if x != ' ' && x != '?' {
			counts.staged++
		}
		if y != ' ' && y != '?' {
			counts.unstaged++
		}
	}
	return counts
}

func formatGitError(op string, res gitRunResult, err error) string {
	if res.stderr != "" {
		return fmt.Sprintf("%s failed: %s", op, res.stderr)
	}
	return fmt.Sprintf("%s failed: %v", op, err)
}

func wrapGitError(op string, res gitRunResult, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, domain.ErrForbidden) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if res.stderr != "" {
		return fmt.Errorf("%s failed: %s: %w", op, res.stderr, err)
	}
	return fmt.Errorf("%s failed: %w", op, err)
}
