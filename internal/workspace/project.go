package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var ticketPattern = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,15}-[0-9]+$`)

type verifiedProject struct {
	root          *os.Root
	canonicalPath string
	kind          domain.ProjectKind
	gitDirPath    string
}

func (v *verifiedProject) close() {
	if v != nil && v.root != nil {
		_ = v.root.Close()
	}
}

// CanonicalizeProject validates rawPath, resolves symlinks to an absolute directory path,
// classifies the directory as worktree/repo/dir, and extracts a read-only agent-kit task ref if present.
func (i *Inspector) CanonicalizeProject(rawPath string) (domain.ProjectRef, error) {
	if strings.TrimSpace(rawPath) == "" {
		return domain.ProjectRef{}, fmt.Errorf("%w: project path is required", domain.ErrBadRequest)
	}
	if strings.ContainsRune(rawPath, '\x00') {
		return domain.ProjectRef{}, fmt.Errorf("%w: invalid project path", domain.ErrBadRequest)
	}

	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		return domain.ProjectRef{}, fmt.Errorf("%w: resolve path: %w", domain.ErrBadRequest, err)
	}
	canonical, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return domain.ProjectRef{}, mapRootError(err)
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return domain.ProjectRef{}, fmt.Errorf("canonicalize path: %w", err)
	}

	info, err := os.Stat(canonical)
	if err != nil {
		return domain.ProjectRef{}, mapRootError(err)
	}
	if !info.IsDir() {
		return domain.ProjectRef{}, fmt.Errorf("%w: project path is not a directory", domain.ErrBadRequest)
	}

	root, err := os.OpenRoot(canonical)
	if err != nil {
		return domain.ProjectRef{}, mapRootError(err)
	}
	defer func() { _ = root.Close() }()

	kind, gitDirPath, err := detectGitKind(root, canonical)
	if err != nil {
		return domain.ProjectRef{}, err
	}

	name := filepath.Base(canonical)
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "root"
	}

	taskRef := detectAgentKitTaskRef(root, kind, gitDirPath, "")

	return domain.ProjectRef{
		Name:            name,
		CanonicalPath:   canonical,
		Kind:            kind,
		AgentKitTaskRef: taskRef,
		AddedAt:         i.clock(),
	}, nil
}

// verifyProjectDir checks that the project's canonical path is still a real directory
// (not swapped for a symlink), opens it via os.OpenRoot, and verifies its .git link.
func verifyProjectDir(p domain.ProjectRef) (*verifiedProject, error) {
	if strings.TrimSpace(p.CanonicalPath) == "" || !filepath.IsAbs(p.CanonicalPath) {
		return nil, fmt.Errorf("%w: project canonical path must be absolute", domain.ErrForbidden)
	}

	cleanPath := filepath.Clean(p.CanonicalPath)
	evalPath, err := filepath.EvalSymlinks(cleanPath)
	if err != nil {
		return nil, mapRootError(err)
	}
	evalPath = filepath.Clean(evalPath)
	if evalPath != cleanPath {
		return nil, fmt.Errorf("%w: project directory symlink mismatch", domain.ErrForbidden)
	}

	info, err := os.Stat(evalPath)
	if err != nil {
		return nil, mapRootError(err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: project path is not a directory", domain.ErrBadRequest)
	}

	root, err := os.OpenRoot(evalPath)
	if err != nil {
		return nil, mapRootError(err)
	}

	kind, gitDirPath, err := detectGitKind(root, evalPath)
	if err != nil {
		_ = root.Close()
		return nil, err
	}

	return &verifiedProject{
		root:          root,
		canonicalPath: evalPath,
		kind:          kind,
		gitDirPath:    gitDirPath,
	}, nil
}

// detectGitKind inspects .git inside root without following symlinks on .git itself.
// Worktree: regular .git file with "gitdir: <target>" pointing to an existing directory.
// Repo: .git directory.
// Dir: no .git entry (or regular .git without gitdir:).
func detectGitKind(root *os.Root, canonicalPath string) (domain.ProjectKind, string, error) {
	info, err := root.Lstat(".git")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return domain.ProjectKindDir, "", nil
		}
		return "", "", mapRootError(err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return "", "", fmt.Errorf("%w: .git symlink is not allowed", domain.ErrForbidden)
	}
	if info.IsDir() {
		return domain.ProjectKindRepo, filepath.Join(canonicalPath, ".git"), nil
	}
	if !info.Mode().IsRegular() {
		return domain.ProjectKindDir, "", nil
	}

	data, err := readBoundedFromRoot(root, ".git", maxGitFileBytes)
	if err != nil {
		return "", "", err
	}
	gitDir, ok := parseGitDirPointer(string(data), canonicalPath)
	if !ok {
		return domain.ProjectKindDir, "", nil
	}

	gitDirInfo, err := os.Stat(gitDir)
	if err != nil {
		return "", "", fmt.Errorf("verify gitdir target: %w", mapRootError(err))
	}
	if !gitDirInfo.IsDir() {
		return "", "", fmt.Errorf("%w: gitdir target is not a directory", domain.ErrBadRequest)
	}

	return domain.ProjectKindWorktree, gitDir, nil
}

func parseGitDirPointer(content, baseDir string) (string, bool) {
	line := strings.TrimSpace(strings.SplitN(content, "\n", 2)[0])
	if len(line) < len("gitdir:") || !strings.EqualFold(line[:len("gitdir:")], "gitdir:") {
		return "", false
	}
	target := strings.TrimSpace(line[len("gitdir:"):])
	if target == "" {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(baseDir, target)
	}
	return filepath.Clean(target), true
}

// detectAgentKitTaskRef performs strictly read-only inspection for agent-kit task markers.
// Priority:
//  1. Local metadata files inside project root (.agent-kit/task.json, .agent-kit.json, .agent-kit/task).
//  2. Explicit task ref from branch name (passed in or read from worktree HEAD).
//  3. Worktree directory name if it encodes an explicit agent-kit/ticket ref.
func detectAgentKitTaskRef(root *os.Root, kind domain.ProjectKind, gitDirPath, branch string) string {
	if ref := readAgentKitMetadataFromRoot(root); ref != "" {
		return ref
	}

	effectiveBranch := strings.TrimSpace(branch)
	if effectiveBranch == "" && kind == domain.ProjectKindWorktree && gitDirPath != "" {
		effectiveBranch = readBranchFromGitDirHead(gitDirPath)
	}
	if ref := extractTaskRefFromBranch(effectiveBranch); ref != "" {
		return ref
	}

	if kind == domain.ProjectKindWorktree && gitDirPath != "" {
		if filepath.Base(filepath.Dir(gitDirPath)) == "worktrees" {
			if ref := extractTaskRefFromWorktreeName(filepath.Base(gitDirPath)); ref != "" {
				return ref
			}
		}
	}
	return ""
}

func readAgentKitMetadataFromRoot(root *os.Root) string {
	if root == nil {
		return ""
	}
	for _, jsonPath := range []string{".agent-kit/task.json", ".agent-kit.json"} {
		data, err := readBoundedFromRoot(root, jsonPath, maxMetaReadBytes)
		if err != nil || len(data) == 0 {
			continue
		}
		var doc struct {
			TaskRef    string `json:"taskRef"`
			TaskRefSnk string `json:"task_ref"`
			TaskID     string `json:"taskId"`
			TaskIDSnk  string `json:"task_id"`
			Ticket     string `json:"ticket"`
		}
		if json.Unmarshal(data, &doc) != nil {
			continue
		}
		for _, candidate := range []string{doc.TaskRef, doc.TaskRefSnk, doc.TaskID, doc.TaskIDSnk, doc.Ticket} {
			if trimmed := strings.TrimSpace(candidate); trimmed != "" {
				return trimmed
			}
		}
	}

	for _, textPath := range []string{".agent-kit/task", ".agent-kit/TASK"} {
		data, err := readBoundedFromRoot(root, textPath, maxGitFileBytes)
		if err != nil || len(data) == 0 {
			continue
		}
		firstLine := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
		if firstLine != "" {
			return firstLine
		}
	}
	return ""
}

func readBranchFromGitDirHead(gitDirPath string) string {
	gitRoot, err := os.OpenRoot(gitDirPath)
	if err != nil {
		return ""
	}
	defer func() { _ = gitRoot.Close() }()

	data, err := readBoundedFromRoot(gitRoot, "HEAD", maxGitFileBytes)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
	const refPrefix = "ref: refs/heads/"
	if strings.HasPrefix(line, refPrefix) {
		return strings.TrimSpace(strings.TrimPrefix(line, refPrefix))
	}
	return ""
}

func extractTaskRefFromBranch(branch string) string {
	if branch == "" {
		return ""
	}
	for _, prefix := range []string{"agent-kit/", "task/", "tasks/"} {
		if strings.HasPrefix(branch, prefix) {
			rest := strings.TrimPrefix(branch, prefix)
			seg := strings.SplitN(rest, "/", 2)[0]
			if seg != "" {
				return seg
			}
		}
	}
	for _, seg := range strings.Split(branch, "/") {
		if ticket := extractLeadingTicket(seg); ticket != "" {
			return ticket
		}
	}
	return ""
}

func extractTaskRefFromWorktreeName(name string) string {
	for _, prefix := range []string{"agent-kit-", "task-"} {
		if strings.HasPrefix(name, prefix) {
			if rest := strings.TrimPrefix(name, prefix); rest != "" {
				return rest
			}
		}
	}
	return extractLeadingTicket(name)
}

func extractLeadingTicket(segment string) string {
	upper := strings.ToUpper(strings.TrimSpace(segment))
	if ticketPattern.MatchString(upper) {
		return upper
	}
	parts := strings.Split(upper, "-")
	if len(parts) >= 2 {
		candidate := parts[0] + "-" + parts[1]
		if ticketPattern.MatchString(candidate) {
			return candidate
		}
	}
	return ""
}

func readBoundedFromRoot(root *os.Root, relPath string, limit int64) ([]byte, error) {
	f, err := root.Open(relPath)
	if err != nil {
		return nil, mapRootError(err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, mapRootError(err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", domain.ErrForbidden, relPath)
	}
	return io.ReadAll(io.LimitReader(f, limit))
}
