package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	maxCloneURLLength     = 2048
	maxCloneFolderNameLen = 200
	cloneProjectTimeout   = 2 * time.Minute
	maxCloneOutputBytes   = 32 << 10
	maxCloneErrorRunes    = 240
)

var (
	scpCloneURLPattern = regexp.MustCompile(`^([A-Za-z0-9._-]+)@([A-Za-z0-9._-]+):(.+)$`)
	urlCredsPattern    = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)([^/\s]+)@`)
)

var _ domain.ProjectCloner = (*Inspector)(nil)

// CloneProject validates the remote URL and target directory, clones into a
// private sibling staging directory so half-cloned trees are never exposed at
// the final destination, and atomically publishes the completed repository.
func (i *Inspector) CloneProject(ctx context.Context, req domain.CloneProjectRequest) (domain.ProjectCatalogEntry, error) {
	if err := ctx.Err(); err != nil {
		return domain.ProjectCatalogEntry{}, err
	}

	cloneURL, derivedName, err := ValidateCloneURL(req.URL)
	if err != nil {
		return domain.ProjectCatalogEntry{}, err
	}

	folderName := derivedName
	if strings.TrimSpace(req.FolderName) != "" {
		folderName, err = ValidateCloneFolderName(req.FolderName)
		if err != nil {
			return domain.ProjectCatalogEntry{}, err
		}
	}

	targetDir, err := i.resolveCloneTargetDir(req.TargetDir)
	if err != nil {
		return domain.ProjectCatalogEntry{}, err
	}

	destPath := filepath.Join(targetDir, folderName)
	if i.isProtectedSecretPath(destPath) {
		return domain.ProjectCatalogEntry{}, fmt.Errorf("%w: target path is inside protected secret storage", domain.ErrForbidden)
	}

	release, err := i.claimCloneDestination(destPath)
	if err != nil {
		return domain.ProjectCatalogEntry{}, err
	}
	defer release()

	if err := checkDestinationFree(destPath); err != nil {
		return domain.ProjectCatalogEntry{}, err
	}

	stagingDir, err := os.MkdirTemp(targetDir, ".zavod-clone-*")
	if err != nil {
		return domain.ProjectCatalogEntry{}, mapRootError(err)
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(stagingDir)
		}
	}()

	if err := i.runGitClone(ctx, cloneURL, stagingDir); err != nil {
		return domain.ProjectCatalogEntry{}, err
	}

	// Re-check right before rename so an existing empty directory created
	// externally while cloning is never silently replaced by os.Rename.
	if err := checkDestinationFree(destPath); err != nil {
		return domain.ProjectCatalogEntry{}, err
	}
	if err := os.Rename(stagingDir, destPath); err != nil {
		if existingErr := checkDestinationFree(destPath); existingErr != nil {
			return domain.ProjectCatalogEntry{}, existingErr
		}
		return domain.ProjectCatalogEntry{}, mapRootError(err)
	}
	published = true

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

func (i *Inspector) runGitClone(ctx context.Context, cloneURL, destPath string) error {
	cloneCtx, cancel := context.WithTimeout(ctx, cloneProjectTimeout)
	defer cancel()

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
		args = append(args, "-c", "core.sshCommand=ssh -o BatchMode=yes -o ConnectTimeout=15")
	}
	args = append(args, "clone", "--", cloneURL, destPath)

	cmd := exec.CommandContext(cloneCtx, gitBin, args...)
	configureSubprocessGroup(cmd)
	cmd.Env = append(
		os.Environ(),
		"GIT_ALLOW_PROTOCOL=http:https:ssh",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"SSH_ASKPASS=",
		"GCM_INTERACTIVE=never",
	)
	outBuf := &limitedWriter{limit: maxCloneOutputBytes}
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf

	err := cmd.Run()
	if err == nil {
		return nil
	}
	if errors.Is(cloneCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: git clone timed out after %s", domain.ErrBadRequest, cloneProjectTimeout)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	detail := summarizeCloneFailure(outBuf.buf.String())
	if detail == "" {
		detail = err.Error()
	}
	return fmt.Errorf("%w: %s", domain.ErrBadRequest, detail)
}

func redactCloneCredentials(text string) string {
	return urlCredsPattern.ReplaceAllString(text, "${1}***@")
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
