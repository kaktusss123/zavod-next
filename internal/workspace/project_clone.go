package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	maxCloneURLLength     = 2048
	maxCloneFolderNameLen = 200
	cloneProjectTimeout   = 2 * time.Minute
	maxCloneOutputBytes   = 32 << 10
	maxCloneErrorRunes    = 240
	maxCloneLineBytes     = 1024
)

var (
	scpCloneURLPattern = regexp.MustCompile(`^([A-Za-z0-9._-]+)@([A-Za-z0-9._-]+):(.+)$`)
	urlCredsPattern    = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)([^/\s]+)@`)
	stagingPathPattern = regexp.MustCompile(`\.zavod-clone-[A-Za-z0-9._-]+`)
	ansiEscapePattern  = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	clonePctCountRe    = regexp.MustCompile(`(\d{1,3})%\s*\((\d+)/(\d+)\)(.*)$`)
	cloneEnumCountRe   = regexp.MustCompile(`:\s*(\d+)\b`)
	cloneTransferRe    = regexp.MustCompile(`(?i)([0-9]+(?:\.[0-9]+)?\s*(?:[KMGT]?i?B|bytes))(?:\s*\|\s*([0-9]+(?:\.[0-9]+)?\s*(?:[KMGT]?i?B|bytes)/s))?`)
)

var (
	_ domain.ProjectCloner          = (*Inspector)(nil)
	_ domain.ProjectCloneJobManager = (*Inspector)(nil)
)

type clonePlan struct {
	cloneURL    string
	redactedURL string
	targetDir   string
	folderName  string
	destPath    string
}

func (i *Inspector) prepareClonePlan(req domain.CloneProjectRequest) (clonePlan, error) {
	cloneURL, derivedName, err := ValidateCloneURL(req.URL)
	if err != nil {
		return clonePlan{}, err
	}

	folderName := derivedName
	if strings.TrimSpace(req.FolderName) != "" {
		folderName, err = ValidateCloneFolderName(req.FolderName)
		if err != nil {
			return clonePlan{}, err
		}
	}

	targetDir, err := i.resolveCloneTargetDir(req.TargetDir)
	if err != nil {
		return clonePlan{}, err
	}

	destPath := filepath.Join(targetDir, folderName)
	if i.isProtectedSecretPath(destPath) {
		return clonePlan{}, fmt.Errorf("%w: target path is inside protected secret storage", domain.ErrForbidden)
	}

	return clonePlan{
		cloneURL:    cloneURL,
		redactedURL: redactCloneCredentials(cloneURL),
		targetDir:   targetDir,
		folderName:  folderName,
		destPath:    destPath,
	}, nil
}

func publishClonedStagingDir(stagingDir, destPath string) (domain.ProjectCatalogEntry, error) {
	// Re-check right before rename so an existing empty directory created
	// externally while cloning is never silently replaced by os.Rename.
	if err := checkDestinationFree(destPath); err != nil {
		return domain.ProjectCatalogEntry{}, err
	}
	if err := os.Rename(stagingDir, destPath); err != nil {
		if existingErr := checkDestinationFree(destPath); existingErr != nil {
			return domain.ProjectCatalogEntry{}, existingErr
		}
		return domain.ProjectCatalogEntry{}, sanitizeCloneError(mapRootError(err), stagingDir, destPath)
	}

	canonicalDest, err := filepath.EvalSymlinks(destPath)
	if err != nil {
		canonicalDest = filepath.Clean(destPath)
	} else {
		canonicalDest = filepath.Clean(canonicalDest)
	}

	kind := classifyDirKind(canonicalDest)
	if kind != domain.ProjectKindRepo && kind != domain.ProjectKindWorktree {
		kind = domain.ProjectKindRepo
	}

	return domain.ProjectCatalogEntry{
		Path:   canonicalDest,
		Name:   displayBaseName(canonicalDest),
		Kind:   kind,
		Exists: true,
	}, nil
}

// CloneProject validates the remote URL and target directory, clones into a
// private sibling staging directory so half-cloned trees are never exposed at
// the final destination, and atomically publishes the completed repository.
func (i *Inspector) CloneProject(ctx context.Context, req domain.CloneProjectRequest) (domain.ProjectCatalogEntry, error) {
	if err := ctx.Err(); err != nil {
		return domain.ProjectCatalogEntry{}, err
	}

	plan, err := i.prepareClonePlan(req)
	if err != nil {
		return domain.ProjectCatalogEntry{}, err
	}

	release, err := i.claimCloneDestination(plan.destPath)
	if err != nil {
		return domain.ProjectCatalogEntry{}, err
	}
	defer release()

	if err := checkDestinationFree(plan.destPath); err != nil {
		return domain.ProjectCatalogEntry{}, err
	}

	stagingDir, err := os.MkdirTemp(plan.targetDir, ".zavod-clone-*")
	if err != nil {
		return domain.ProjectCatalogEntry{}, sanitizeCloneError(mapRootError(err), "", plan.destPath)
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(stagingDir)
		}
	}()

	if err := i.runGitCloneWithProgress(ctx, plan.cloneURL, stagingDir, cloneRunOptions{
		hardTimeout:     cloneProjectTimeout,
		displayDestPath: plan.destPath,
	}); err != nil {
		return domain.ProjectCatalogEntry{}, err
	}

	entry, err := publishClonedStagingDir(stagingDir, plan.destPath)
	if err != nil {
		return domain.ProjectCatalogEntry{}, err
	}
	published = true
	return entry, nil
}

func (i *Inspector) claimCloneDestination(destPath string) (func(), error) {
	i.cloneMu.Lock()
	defer i.cloneMu.Unlock()
	if i.inFlightClones == nil {
		i.inFlightClones = make(map[string]struct{})
	}
	if _, busy := i.inFlightClones[destPath]; busy {
		return nil, fmt.Errorf("%w: clone already in progress for %s", domain.ErrConflict, destPath)
	}
	i.inFlightClones[destPath] = struct{}{}
	return func() {
		i.cloneMu.Lock()
		delete(i.inFlightClones, destPath)
		i.cloneMu.Unlock()
	}, nil
}

func checkDestinationFree(destPath string) error {
	_, lstatErr := os.Lstat(destPath)
	if lstatErr == nil {
		info, statErr := os.Stat(destPath)
		if statErr == nil && info.IsDir() {
			return fmt.Errorf("%w: directory %s already exists", domain.ErrConflict, destPath)
		}
		return fmt.Errorf("%w: path %s already exists and is not a directory", domain.ErrConflict, destPath)
	}
	if !errors.Is(lstatErr, os.ErrNotExist) {
		return mapRootError(lstatErr)
	}
	return nil
}

// ValidateCloneURL enforces an explicit remote protocol allowlist (https, http,
// ssh, or SCP-style user@host:path), blocks flag injection and local/ext
// transports, and returns the trimmed URL plus a validated default folder name.
func ValidateCloneURL(raw string) (string, string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", fmt.Errorf("%w: repository url is required", domain.ErrBadRequest)
	}
	if len(trimmed) > maxCloneURLLength {
		return "", "", fmt.Errorf("%w: repository url is too long", domain.ErrBadRequest)
	}
	if strings.HasPrefix(trimmed, "-") {
		return "", "", fmt.Errorf("%w: repository url must not start with '-'", domain.ErrBadRequest)
	}
	for _, r := range trimmed {
		if r <= 0x20 || r == 0x7f {
			return "", "", fmt.Errorf("%w: repository url must not contain whitespace or control characters", domain.ErrBadRequest)
		}
	}

	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "ext::") || strings.HasPrefix(lower, "file:") || strings.HasPrefix(lower, "fd::") {
		return "", "", fmt.Errorf("%w: only https, http, and ssh repository urls are supported", domain.ErrBadRequest)
	}

	var rawRepoPath string
	if strings.Contains(trimmed, "://") {
		parsed, err := url.Parse(trimmed)
		if err != nil {
			return "", "", fmt.Errorf("%w: invalid repository url", domain.ErrBadRequest)
		}
		scheme := strings.ToLower(parsed.Scheme)
		if scheme != "https" && scheme != "http" && scheme != "ssh" {
			return "", "", fmt.Errorf("%w: only https, http, and ssh repository urls are supported", domain.ErrBadRequest)
		}
		host := strings.TrimSpace(parsed.Hostname())
		if host == "" || strings.HasPrefix(host, "-") {
			return "", "", fmt.Errorf("%w: repository url must include a valid host", domain.ErrBadRequest)
		}
		if parsed.User != nil && strings.HasPrefix(parsed.User.Username(), "-") {
			return "", "", fmt.Errorf("%w: invalid repository username", domain.ErrBadRequest)
		}
		rawRepoPath = parsed.Path
	} else {
		match := scpCloneURLPattern.FindStringSubmatch(trimmed)
		if match == nil {
			return "", "", fmt.Errorf("%w: enter a valid https:// or ssh (git@host:org/repo) url", domain.ErrBadRequest)
		}
		user := match[1]
		if user == "" || strings.HasPrefix(user, "-") {
			return "", "", fmt.Errorf("%w: invalid repository username", domain.ErrBadRequest)
		}
		host := match[2]
		if host == "" || strings.HasPrefix(host, "-") {
			return "", "", fmt.Errorf("%w: invalid repository host", domain.ErrBadRequest)
		}
		scpPath := match[3]
		if strings.Contains(scpPath, "\\") || strings.HasPrefix(scpPath, "-") {
			return "", "", fmt.Errorf("%w: invalid repository path", domain.ErrBadRequest)
		}
		for _, seg := range strings.Split(scpPath, "/") {
			if seg == ".." {
				return "", "", fmt.Errorf("%w: repository path must not contain '..'", domain.ErrBadRequest)
			}
		}
		rawRepoPath = scpPath
	}

	folderName, err := deriveCloneFolderNameFromPath(rawRepoPath)
	if err != nil {
		return "", "", err
	}
	return trimmed, folderName, nil
}

// ValidateCloneFolderName validates a single safe directory name for a cloned repository.
func ValidateCloneFolderName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: folder name is required", domain.ErrBadRequest)
	}
	if len(trimmed) > maxCloneFolderNameLen {
		return "", fmt.Errorf("%w: folder name is too long", domain.ErrBadRequest)
	}
	if trimmed == "." || trimmed == ".." {
		return "", fmt.Errorf("%w: invalid folder name %q", domain.ErrBadRequest, trimmed)
	}
	if strings.HasPrefix(trimmed, "-") {
		return "", fmt.Errorf("%w: folder name must not start with '-'", domain.ErrBadRequest)
	}
	if strings.ContainsAny(trimmed, "/\\") {
		return "", fmt.Errorf("%w: folder name must not contain path separators", domain.ErrBadRequest)
	}
	for _, r := range trimmed {
		if r <= 0x1f || r == 0x7f {
			return "", fmt.Errorf("%w: folder name contains control characters", domain.ErrBadRequest)
		}
	}
	return trimmed, nil
}

func deriveCloneFolderNameFromPath(rawPath string) (string, error) {
	clean := strings.TrimSpace(rawPath)
	if idx := strings.IndexAny(clean, "?#"); idx >= 0 {
		clean = clean[:idx]
	}
	clean = strings.TrimRight(clean, "/")
	if clean == "" {
		return "", fmt.Errorf("%w: repository url must include a repository path", domain.ErrBadRequest)
	}
	lastSlash := strings.LastIndex(clean, "/")
	segment := clean
	if lastSlash >= 0 {
		segment = clean[lastSlash+1:]
	}
	if strings.HasSuffix(strings.ToLower(segment), ".git") {
		segment = segment[:len(segment)-4]
	}
	return ValidateCloneFolderName(segment)
}

func (i *Inspector) resolveCloneTargetDir(rawTarget string) (string, error) {
	homeDir := i.resolveHomeDir()
	trimmed := strings.TrimSpace(rawTarget)
	if trimmed == "" {
		_, configuredCloneDir := i.projectSettings()
		trimmed = strings.TrimSpace(configuredCloneDir)
	}

	if trimmed == "" {
		if homeDir == "" {
			return "", fmt.Errorf("%w: targetDir is required when home directory is unavailable", domain.ErrBadRequest)
		}
		for _, devName := range standardDevRootNames {
			candidate := filepath.Join(homeDir, devName)
			if resolved, ok := i.canonicalExistingDir(candidate); ok && !i.isProtectedSecretPath(resolved) {
				return resolved, nil
			}
		}
		return i.ensureDefaultReposDir(homeDir)
	}

	target, err := normalizeBrowsePath(trimmed, homeDir)
	if err != nil {
		return "", err
	}
	if i.isProtectedSecretPath(target) {
		return "", fmt.Errorf("%w: target directory is inside protected secret storage", domain.ErrForbidden)
	}

	// On a fresh machine where ~/repos has not been created yet, allow selecting
	// the standard default ~/repos path seamlessly without returning 404.
	if homeDir != "" && target == filepath.Join(homeDir, "repos") {
		if _, statErr := os.Lstat(target); errors.Is(statErr, os.ErrNotExist) {
			return i.ensureDefaultReposDir(homeDir)
		}
	}

	canonical, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", mapRootError(err)
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return "", fmt.Errorf("resolve target directory: %w", err)
	}
	canonical = filepath.Clean(canonical)

	if i.isProtectedSecretPath(canonical) {
		return "", fmt.Errorf("%w: target directory is inside protected secret storage", domain.ErrForbidden)
	}

	info, err := os.Stat(canonical)
	if err != nil {
		return "", mapRootError(err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: targetDir is not a directory", domain.ErrBadRequest)
	}
	return canonical, nil
}

func (i *Inspector) ensureDefaultReposDir(homeDir string) (string, error) {
	defaultRepos := filepath.Join(homeDir, "repos")
	if i.isProtectedSecretPath(defaultRepos) {
		return "", fmt.Errorf("%w: target directory is inside protected secret storage", domain.ErrForbidden)
	}
	if err := os.MkdirAll(defaultRepos, 0o755); err != nil {
		return "", mapRootError(err)
	}
	resolved, ok := i.canonicalExistingDir(defaultRepos)
	if !ok {
		return "", fmt.Errorf("%w: failed to prepare default repos directory", domain.ErrBadRequest)
	}
	return resolved, nil
}

type cloneRunOptions struct {
	stallTimeout    time.Duration
	hardTimeout     time.Duration
	displayDestPath string
	onActivity      func()
	onProgress      func(domain.ProjectCloneProgress)
}

func (i *Inspector) runGitCloneWithProgress(ctx context.Context, cloneURL, destPath string, opts cloneRunOptions) error {
	hardTimeout := opts.hardTimeout
	if hardTimeout <= 0 {
		hardTimeout = cloneProjectTimeout
	}
	cloneCtx, cancel := context.WithTimeout(ctx, hardTimeout)
	defer cancel()

	var (
		stalled            atomic.Bool
		lastActivityUnixNs atomic.Int64
	)
	lastActivityUnixNs.Store(time.Now().UnixNano())

	if opts.stallTimeout > 0 && opts.stallTimeout < hardTimeout {
		go func() {
			timer := time.NewTimer(opts.stallTimeout)
			defer timer.Stop()
			for {
				select {
				case <-cloneCtx.Done():
					return
				case <-timer.C:
					last := time.Unix(0, lastActivityUnixNs.Load())
					elapsed := time.Since(last)
					if elapsed >= opts.stallTimeout {
						stalled.Store(true)
						cancel()
						return
					}
					timer.Reset(opts.stallTimeout - elapsed)
				}
			}
		}()
	}

	gitBin := strings.TrimSpace(i.gitBin)
	if gitBin == "" {
		gitBin = "git"
	}

	args := []string{
		"-c", "protocol.allow=never",
		"-c", "protocol.http.allow=always",
		"-c", "protocol.https.allow=always",
		"-c", "protocol.ssh.allow=always",
	}
	if strings.TrimSpace(os.Getenv("GIT_SSH_COMMAND")) == "" {
		args = append(args, "-c", "core.sshCommand=ssh -o BatchMode=yes -o ConnectTimeout=15 -o ServerAliveInterval=15 -o ServerAliveCountMax=3")
	}
	args = append(args, "clone", "--progress", "--", cloneURL, destPath)

	cmd := exec.CommandContext(cloneCtx, gitBin, args...)
	configureSubprocessGroup(cmd)
	cmd.Env = append(
		os.Environ(),
		"LC_ALL=C",
		"LANGUAGE=C",
		"GIT_ALLOW_PROTOCOL=http:https:ssh",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"SSH_ASKPASS=",
		"GCM_INTERACTIVE=never",
	)
	writer := newCloneProgressWriter(maxCloneOutputBytes, func() {
		lastActivityUnixNs.Store(time.Now().UnixNano())
	}, func() {
		if opts.onActivity != nil {
			opts.onActivity()
		}
	}, opts.onProgress)
	cmd.Stdout = writer
	cmd.Stderr = writer

	err := cmd.Run()
	writer.Flush()
	if err == nil {
		return nil
	}
	if stalled.Load() {
		return fmt.Errorf("%w: git clone stalled without progress for %s", domain.ErrBadRequest, opts.stallTimeout)
	}
	if errors.Is(cloneCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: git clone timed out after %s", domain.ErrBadRequest, hardTimeout)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	detail := summarizeCloneFailure(sanitizeCloneStagingPaths(writer.TailOutput(), destPath, opts.displayDestPath))
	if detail == "" {
		detail = sanitizeCloneStagingPaths(err.Error(), destPath, opts.displayDestPath)
	}
	return fmt.Errorf("%w: %s", domain.ErrBadRequest, detail)
}

type cloneProgressWriter struct {
	mu          sync.Mutex
	maxTail     int
	tail        []byte
	lineBuf     []byte
	lineOver    bool
	onTouch     func()
	onRawActive func()
	onProgress  func(domain.ProjectCloneProgress)
}

func newCloneProgressWriter(maxTail int, onTouch func(), onRawActive func(), onProgress func(domain.ProjectCloneProgress)) *cloneProgressWriter {
	if maxTail <= 0 {
		maxTail = maxCloneOutputBytes
	}
	return &cloneProgressWriter{
		maxTail:     maxTail,
		onTouch:     onTouch,
		onRawActive: onRawActive,
		onProgress:  onProgress,
	}
}

func (w *cloneProgressWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	var parsed []domain.ProjectCloneProgress
	w.mu.Lock()
	w.appendTailLocked(p)
	for _, b := range p {
		if b == '\r' || b == '\n' {
			if len(w.lineBuf) > 0 {
				if prog, ok := parseGitCloneProgressLine(string(w.lineBuf)); ok {
					parsed = append(parsed, prog)
				}
				w.lineBuf = w.lineBuf[:0]
			}
			w.lineOver = false
			continue
		}
		if w.lineOver {
			continue
		}
		if len(w.lineBuf) >= maxCloneLineBytes {
			w.lineOver = true
			continue
		}
		w.lineBuf = append(w.lineBuf, b)
	}
	w.mu.Unlock()

	if w.onTouch != nil {
		w.onTouch()
	}
	if len(parsed) > 0 {
		if w.onProgress != nil {
			for _, prog := range parsed {
				w.onProgress(prog)
			}
		}
	} else if w.onRawActive != nil {
		w.onRawActive()
	}
	return len(p), nil
}

func (w *cloneProgressWriter) Flush() {
	var prog domain.ProjectCloneProgress
	var ok bool
	w.mu.Lock()
	if len(w.lineBuf) > 0 {
		prog, ok = parseGitCloneProgressLine(string(w.lineBuf))
		w.lineBuf = w.lineBuf[:0]
		w.lineOver = false
	}
	w.mu.Unlock()
	if ok && w.onProgress != nil {
		w.onProgress(prog)
	}
}

func (w *cloneProgressWriter) appendTailLocked(p []byte) {
	w.tail = append(w.tail, p...)
	if len(w.tail) > w.maxTail*2 {
		// Keep the most recent maxTail bytes so final fatal/error lines survive long progress output.
		copy(w.tail, w.tail[len(w.tail)-w.maxTail:])
		w.tail = w.tail[:w.maxTail]
	}
}

func (w *cloneProgressWriter) TailOutput() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.tail
	if len(out) > w.maxTail {
		out = out[len(out)-w.maxTail:]
	}
	// Normalize carriage returns to newlines so summarizeCloneFailure inspects each logical line.
	return string(bytes.ReplaceAll(out, []byte{'\r'}, []byte{'\n'}))
}

func parseGitCloneProgressLine(raw string) (domain.ProjectCloneProgress, bool) {
	line := ansiEscapePattern.ReplaceAllString(raw, "")
	line = strings.TrimSpace(line)
	if line == "" {
		return domain.ProjectCloneProgress{}, false
	}
	lower := strings.ToLower(line)
	if strings.HasPrefix(lower, "remote:") {
		line = strings.TrimSpace(line[len("remote:"):])
		lower = strings.ToLower(line)
	}

	if strings.HasPrefix(lower, "cloning into ") {
		return domain.ProjectCloneProgress{
			Phase: domain.ProjectClonePhaseConnecting,
		}, true
	}

	var phase domain.ProjectClonePhase
	switch {
	case strings.HasPrefix(lower, "enumerating objects:"):
		phase = domain.ProjectClonePhaseEnumerating
		prog := domain.ProjectCloneProgress{Phase: phase}
		if m := cloneEnumCountRe.FindStringSubmatch(line); m != nil {
			if done, err := strconv.Atoi(m[1]); err == nil && done >= 0 {
				prog.ObjectsDone = &done
			}
		}
		return prog, true
	case strings.HasPrefix(lower, "counting objects:"):
		phase = domain.ProjectClonePhaseCounting
	case strings.HasPrefix(lower, "compressing objects:"):
		phase = domain.ProjectClonePhaseCompressing
	case strings.HasPrefix(lower, "receiving objects:"):
		phase = domain.ProjectClonePhaseReceiving
	case strings.HasPrefix(lower, "resolving deltas:"):
		phase = domain.ProjectClonePhaseResolving
	case strings.HasPrefix(lower, "updating files:") || strings.HasPrefix(lower, "checking out files:"):
		phase = domain.ProjectClonePhaseCheckout
	default:
		return domain.ProjectCloneProgress{}, false
	}

	prog := domain.ProjectCloneProgress{Phase: phase}
	if m := clonePctCountRe.FindStringSubmatch(line); m != nil {
		if pct, err := strconv.Atoi(m[1]); err == nil {
			if pct < 0 {
				pct = 0
			} else if pct > 100 {
				pct = 100
			}
			prog.Percent = &pct
		}
		if done, err := strconv.Atoi(m[2]); err == nil && done >= 0 {
			prog.ObjectsDone = &done
		}
		if total, err := strconv.Atoi(m[3]); err == nil && total >= 0 {
			prog.ObjectsTotal = &total
		}
		rest := strings.TrimSpace(m[4])
		if rest != "" {
			if tm := cloneTransferRe.FindStringSubmatch(rest); tm != nil {
				prog.BytesReceived = normalizeTransferMetric(tm[1])
				if len(tm) > 2 && strings.TrimSpace(tm[2]) != "" {
					prog.TransferRate = normalizeTransferMetric(tm[2])
				}
			}
		}
		return prog, true
	}

	return prog, true
}

func normalizeTransferMetric(raw string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
}

func redactCloneCredentials(text string) string {
	return urlCredsPattern.ReplaceAllString(text, "${1}***@")
}

func sanitizeCloneStagingPaths(text, stagingDir, destPath string) string {
	out := text
	replacement := destPath
	if replacement == "" {
		replacement = "<destination>"
	}
	if stagingDir != "" {
		out = strings.ReplaceAll(out, stagingDir, replacement)
	}
	out = stagingPathPattern.ReplaceAllLiteralString(out, filepath.Base(replacement))
	return redactCloneCredentials(out)
}

func sanitizeCloneError(err error, stagingDir, destPath string) error {
	if err == nil {
		return nil
	}
	raw := err.Error()
	cleaned := sanitizeCloneStagingPaths(raw, stagingDir, destPath)
	if cleaned == raw {
		return err
	}
	for _, sentinel := range []error{
		domain.ErrForbidden,
		domain.ErrNotFound,
		domain.ErrConflict,
		domain.ErrBadRequest,
	} {
		if errors.Is(err, sentinel) {
			trimmed := strings.TrimPrefix(cleaned, sentinel.Error()+": ")
			return fmt.Errorf("%w: %s", sentinel, trimmed)
		}
	}
	return errors.New(cleaned)
}

func summarizeCloneFailure(rawOutput string) string {
	cleaned := redactCloneCredentials(strings.TrimSpace(rawOutput))
	if cleaned == "" {
		return "git clone failed"
	}
	lower := strings.ToLower(cleaned)
	switch {
	case strings.Contains(lower, "permission denied (publickey)"):
		return "git clone: SSH authentication failed (Permission denied / publickey)"
	case strings.Contains(lower, "host key verification failed"):
		return "git clone: SSH host key verification failed"
	case strings.Contains(lower, "authentication failed") ||
		strings.Contains(lower, "could not read username") ||
		strings.Contains(lower, "terminal prompts disabled") ||
		strings.Contains(lower, "invalid username or token") ||
		strings.Contains(lower, "http basic: access denied"):
		return "git clone: authentication required or credentials rejected"
	case strings.Contains(lower, "repository not found") ||
		strings.Contains(lower, "not found") ||
		strings.Contains(lower, "does not appear to be a git repository"):
		return "git clone: repository not found or inaccessible"
	case strings.Contains(lower, "could not resolve host"):
		return "git clone: could not resolve remote host"
	}

	lines := strings.Split(cleaned, "\n")
	picked := ""
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(line), "fatal:") || strings.HasPrefix(strings.ToLower(line), "error:") {
			picked = line
			break
		}
		if picked == "" {
			picked = line
		}
	}
	picked = truncateRunes(picked, maxCloneErrorRunes)
	return "git clone: " + picked
}
