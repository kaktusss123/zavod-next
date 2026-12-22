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
	"sync"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var ticketPattern = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,15}-[0-9]+$`)

type verifiedProject struct {
	sessionGit    bool
	root          *os.Root
	rootInfo      os.FileInfo
	workTreeFile  *os.File
	canonicalPath string
	kind          domain.ProjectKind
	gitDirPath    string
	gitDirInfo    os.FileInfo
	gitDirFile    *os.File
	dotGitInfo    os.FileInfo
	commonDirFile *os.File

	configMu     sync.Mutex
	configDone   bool
	configOutput string
	configErr    error
}

func (v *verifiedProject) close() {
	if v == nil {
		return
	}
	if v.commonDirFile != nil {
		_ = v.commonDirFile.Close()
	}
	if v.gitDirFile != nil {
		_ = v.gitDirFile.Close()
		v.gitDirFile = nil
	}
	if v.workTreeFile != nil {
		_ = v.workTreeFile.Close()
		v.workTreeFile = nil
	}
	if v.root != nil {
		_ = v.root.Close()
		v.root = nil
	}
}

func wrapIdentityChangeErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, domain.ErrForbidden) {
		return err
	}
	return fmt.Errorf("%w: verified project path changed: %w", domain.ErrForbidden, err)
}

// verifyUnchanged re-verifies that the canonical project root, pinned directory descriptors,
// and verified gitdir have not been swapped, deleted, or replaced with symlinks since verifyProjectDir.
func (v *verifiedProject) verifyUnchanged() error {
	if v == nil || v.root == nil || v.rootInfo == nil || v.workTreeFile == nil || v.canonicalPath == "" {
		return fmt.Errorf("%w: unverified project root", domain.ErrForbidden)
	}

	lstatInfo, err := os.Lstat(v.canonicalPath)
	if err != nil {
		return wrapIdentityChangeErr(mapRootError(err))
	}
	if lstatInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: project directory replaced by symlink", domain.ErrForbidden)
	}
	if !os.SameFile(lstatInfo, v.rootInfo) {
		return fmt.Errorf("%w: project directory identity changed", domain.ErrForbidden)
	}

	evalPath, err := filepath.EvalSymlinks(v.canonicalPath)
	if err != nil {
		return wrapIdentityChangeErr(mapRootError(err))
	}
	if filepath.Clean(evalPath) != v.canonicalPath {
		return fmt.Errorf("%w: project directory symlink mismatch", domain.ErrForbidden)
	}

	curDotInfo, err := v.root.Stat(".")
	if err != nil {
		return wrapIdentityChangeErr(mapRootError(err))
	}
	if !os.SameFile(curDotInfo, v.rootInfo) || !os.SameFile(lstatInfo, curDotInfo) {
		return fmt.Errorf("%w: open project root identity mismatch", domain.ErrForbidden)
	}
	workFileInfo, err := v.workTreeFile.Stat()
	if err != nil {
		return wrapIdentityChangeErr(mapRootError(err))
	}
	if !workFileInfo.IsDir() || !os.SameFile(workFileInfo, v.rootInfo) || !os.SameFile(workFileInfo, lstatInfo) {
		return fmt.Errorf("%w: pinned work-tree descriptor mismatch", domain.ErrForbidden)
	}
	if err := verifyOpenRootPath(v.root, v.canonicalPath); err != nil {
		return wrapIdentityChangeErr(err)
	}
	if err := verifyOpenDirFilePath(v.workTreeFile, v.canonicalPath); err != nil {
		return wrapIdentityChangeErr(err)
	}

	if v.kind != domain.ProjectKindDir {
		if v.gitDirPath == "" || v.gitDirInfo == nil || v.gitDirFile == nil {
			return fmt.Errorf("%w: unverified git directory", domain.ErrForbidden)
		}
		gitLstat, err := os.Lstat(v.gitDirPath)
		if err != nil {
			return wrapIdentityChangeErr(mapRootError(err))
		}
		if gitLstat.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: git directory replaced by symlink", domain.ErrForbidden)
		}
		if !os.SameFile(gitLstat, v.gitDirInfo) {
			return fmt.Errorf("%w: git directory identity changed", domain.ErrForbidden)
		}
		evalGitDir, err := filepath.EvalSymlinks(v.gitDirPath)
		if err != nil {
			return wrapIdentityChangeErr(mapRootError(err))
		}
		if filepath.Clean(evalGitDir) != v.gitDirPath {
			return fmt.Errorf("%w: git directory symlink mismatch", domain.ErrForbidden)
		}
		gitFileInfo, err := v.gitDirFile.Stat()
		if err != nil {
			return wrapIdentityChangeErr(mapRootError(err))
		}
		if !gitFileInfo.IsDir() || !os.SameFile(gitFileInfo, v.gitDirInfo) || !os.SameFile(gitFileInfo, gitLstat) {
			return fmt.Errorf("%w: pinned gitdir descriptor mismatch", domain.ErrForbidden)
		}
		if err := verifyOpenDirFilePath(v.gitDirFile, v.gitDirPath); err != nil {
			return wrapIdentityChangeErr(err)
		}
		if v.commonDirFile != nil {
			commonInfo, err := v.commonDirFile.Stat()
			if err != nil {
				return wrapIdentityChangeErr(err)
			}
			current, err := os.Lstat(v.commonDirFile.Name())
			if err != nil {
				return wrapIdentityChangeErr(err)
			}
			if !os.SameFile(commonInfo, current) {
				return fmt.Errorf("%w: common git directory identity changed", domain.ErrForbidden)
			}
			if err := verifyOpenDirFilePath(v.commonDirFile, v.commonDirFile.Name()); err != nil {
				return wrapIdentityChangeErr(err)
			}
		}
		if v.kind == domain.ProjectKindWorktree && v.dotGitInfo != nil {
			dotGitLstat, err := v.root.Lstat(".git")
			if err != nil {
				return wrapIdentityChangeErr(mapRootError(err))
			}
			if dotGitLstat.Mode()&os.ModeSymlink != 0 || !dotGitLstat.Mode().IsRegular() || !os.SameFile(dotGitLstat, v.dotGitInfo) {
				return fmt.Errorf("%w: worktree .git pointer file changed", domain.ErrForbidden)
			}
		}
	}

	return nil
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
	canonical = filepath.Clean(canonical)
	if i.isProtectedSecretPath(canonical) {
		return domain.ProjectRef{}, fmt.Errorf("%w: secret storage directory cannot be attached as a project", domain.ErrForbidden)
	}

	root, rootInfo, err := openVerifiedRootWithInfo(canonical)
	if err != nil {
		return domain.ProjectRef{}, err
	}
	defer func() { _ = root.Close() }()

	kind, gitDirPath, _, gitDirFile, _, commonDirFile, err := detectGitKind(root, rootInfo, canonical)
	if err != nil {
		return domain.ProjectRef{}, err
	}
	if gitDirFile != nil {
		defer func() { _ = gitDirFile.Close() }()
	}

	if commonDirFile != nil {
		defer func() { _ = commonDirFile.Close() }()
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
// (not swapped for a symlink), opens it via os.OpenRoot, verifies root identity,
// and verifies its .git directory or linked worktree reverse binding.
func verifyProjectDir(p domain.ProjectRef) (*verifiedProject, error) {
	if strings.TrimSpace(p.CanonicalPath) == "" || !filepath.IsAbs(p.CanonicalPath) {
		return nil, fmt.Errorf("%w: project canonical path must be absolute", domain.ErrForbidden)
	}

	cleanPath := filepath.Clean(p.CanonicalPath)
	root, rootInfo, err := openVerifiedRootWithInfo(cleanPath)
	if err != nil {
		return nil, err
	}

	workTreeFile, err := openPinnedDir(cleanPath, rootInfo)
	if err != nil {
		_ = root.Close()
		return nil, err
	}

	kind, gitDirPath, gitDirInfo, gitDirFile, dotGitInfo, commonDirFile, err := detectGitKind(root, rootInfo, cleanPath)
	if err != nil {
		_ = workTreeFile.Close()
		_ = root.Close()
		return nil, err
	}

	return &verifiedProject{
		root:          root,
		rootInfo:      rootInfo,
		workTreeFile:  workTreeFile,
		canonicalPath: cleanPath,
		kind:          kind,
		gitDirPath:    gitDirPath,
		gitDirInfo:    gitDirInfo,
		gitDirFile:    gitDirFile,
		dotGitInfo:    dotGitInfo,
		commonDirFile: commonDirFile,
	}, nil
}

// detectGitKind inspects .git inside root without following symlinks on .git itself.
// Worktree: regular .git file with "gitdir: <target>" pointing to a real directory
// that has a valid commondir and a reverse gitdir pointer back to this verified root.
// Repo: real .git directory.
// Dir: no .git entry (or regular .git without gitdir:).
func detectGitKind(
	root *os.Root,
	rootInfo os.FileInfo,
	canonicalPath string,
) (domain.ProjectKind, string, os.FileInfo, *os.File, os.FileInfo, *os.File, error) {
	info, err := root.Lstat(".git")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return domain.ProjectKindDir, "", nil, nil, nil, nil, nil
		}
		return "", "", nil, nil, nil, nil, mapRootError(err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return "", "", nil, nil, nil, nil, fmt.Errorf("%w: .git symlink is not allowed", domain.ErrForbidden)
	}
	if info.IsDir() {
		gitRoot, err := root.OpenRoot(".git")
		if err != nil {
			return "", "", nil, nil, nil, nil, mapRootError(err)
		}
		defer func() { _ = gitRoot.Close() }()

		gitDotInfo, err := gitRoot.Stat(".")
		if err != nil {
			return "", "", nil, nil, nil, nil, mapRootError(err)
		}
		if !os.SameFile(info, gitDotInfo) {
			return "", "", nil, nil, nil, nil, fmt.Errorf("%w: .git directory identity changed", domain.ErrForbidden)
		}
		gitDirPath := filepath.Join(canonicalPath, ".git")
		gitDirFile, err := openPinnedDir(gitDirPath, gitDotInfo)
		if err != nil {
			return "", "", nil, nil, nil, nil, err
		}
		return domain.ProjectKindRepo, gitDirPath, gitDotInfo, gitDirFile, info, nil, nil
	}
	if !info.Mode().IsRegular() {
		return domain.ProjectKindDir, "", nil, nil, nil, nil, nil
	}

	data, err := readBoundedFromRoot(root, ".git", maxGitFileBytes)
	if err != nil {
		return "", "", nil, nil, nil, nil, err
	}
	rawGitDir, ok := parseGitDirPointer(string(data), canonicalPath)
	if !ok {
		return domain.ProjectKindDir, "", nil, nil, nil, nil, nil
	}

	verifiedGitDir, gitDirInfo, gitDirFile, commonDirFile, err := verifyLinkedWorktree(rootInfo, info, rawGitDir)
	if err != nil {
		return "", "", nil, nil, nil, nil, err
	}

	return domain.ProjectKindWorktree, verifiedGitDir, gitDirInfo, gitDirFile, info, commonDirFile, nil
}

// verifyLinkedWorktree validates that rawGitDir is a real directory (not symlink-swapped)
// containing both a valid commondir and a reverse "gitdir" file pointing back to the
// verified project root's .git file.
func verifyLinkedWorktree(rootInfo, dotGitInfo os.FileInfo, rawGitDir string) (string, os.FileInfo, *os.File, *os.File, error) {
	rawLstat, err := os.Lstat(rawGitDir)
	if err != nil {
		return "", nil, nil, nil, fmt.Errorf("%w: verify gitdir target: %w", domain.ErrForbidden, err)
	}
	if rawLstat.Mode()&os.ModeSymlink != 0 {
		return "", nil, nil, nil, fmt.Errorf("%w: gitdir target must not be a symlink", domain.ErrForbidden)
	}
	if !rawLstat.IsDir() {
		return "", nil, nil, nil, fmt.Errorf("%w: gitdir target is not a directory", domain.ErrForbidden)
	}

	evalGitDir, err := filepath.EvalSymlinks(rawGitDir)
	if err != nil {
		return "", nil, nil, nil, fmt.Errorf("%w: resolve gitdir target: %w", domain.ErrForbidden, err)
	}
	evalGitDir = filepath.Clean(evalGitDir)

	gitRoot, gitDotInfo, err := openVerifiedRootWithInfo(evalGitDir)
	if err != nil {
		return "", nil, nil, nil, fmt.Errorf("%w: open gitdir root: %w", domain.ErrForbidden, err)
	}
	defer func() { _ = gitRoot.Close() }()

	if !os.SameFile(rawLstat, gitDotInfo) {
		return "", nil, nil, nil, fmt.Errorf("%w: gitdir target identity mismatch", domain.ErrForbidden)
	}

	// Real linked worktrees must have a regular commondir file pointing to the shared git dir.
	commonInfo, err := gitRoot.Lstat("commondir")
	if err != nil || commonInfo.Mode()&os.ModeSymlink != 0 || !commonInfo.Mode().IsRegular() {
		return "", nil, nil, nil, fmt.Errorf("%w: linked worktree missing valid commondir", domain.ErrForbidden)
	}
	commonData, err := readBoundedFromRoot(gitRoot, "commondir", maxGitFileBytes)
	if err != nil {
		return "", nil, nil, nil, fmt.Errorf("%w: read worktree commondir: %w", domain.ErrForbidden, err)
	}
	commonTarget := strings.TrimSpace(strings.SplitN(string(commonData), "\n", 2)[0])
	if commonTarget == "" {
		return "", nil, nil, nil, fmt.Errorf("%w: linked worktree commondir is empty", domain.ErrForbidden)
	}
	if !filepath.IsAbs(commonTarget) {
		commonTarget = filepath.Join(evalGitDir, commonTarget)
	}
	commonDirStat, err := os.Stat(filepath.Clean(commonTarget))
	if err != nil || !commonDirStat.IsDir() {
		return "", nil, nil, nil, fmt.Errorf("%w: linked worktree commondir target is not a directory", domain.ErrForbidden)
	}
	// Ensure the worktree admin dir actually resides under <commondir>/worktrees/<name>,
	// preventing an attacker from creating a fake admin dir whose commondir points to a foreign repo.
	worktreesParent := filepath.Dir(evalGitDir)
	if filepath.Base(worktreesParent) != "worktrees" {
		return "", nil, nil, nil, fmt.Errorf("%w: linked worktree gitdir must reside under commondir/worktrees", domain.ErrForbidden)
	}
	grandparentInfo, err := os.Stat(filepath.Dir(worktreesParent))
	if err != nil || !os.SameFile(grandparentInfo, commonDirStat) {
		return "", nil, nil, nil, fmt.Errorf("%w: linked worktree commondir does not match gitdir parent", domain.ErrForbidden)
	}

	// Real linked worktrees must have a regular gitdir file pointing back to <worktree>/.git.
	backFileInfo, err := gitRoot.Lstat("gitdir")
	if err != nil || backFileInfo.Mode()&os.ModeSymlink != 0 || !backFileInfo.Mode().IsRegular() {
		return "", nil, nil, nil, fmt.Errorf("%w: linked worktree missing valid reverse gitdir", domain.ErrForbidden)
	}
	backData, err := readBoundedFromRoot(gitRoot, "gitdir", maxGitFileBytes)
	if err != nil {
		return "", nil, nil, nil, fmt.Errorf("%w: read worktree reverse gitdir: %w", domain.ErrForbidden, err)
	}
	backRaw := strings.TrimSpace(strings.SplitN(string(backData), "\n", 2)[0])
	if backRaw == "" {
		return "", nil, nil, nil, fmt.Errorf("%w: linked worktree reverse gitdir is empty", domain.ErrForbidden)
	}
	if !filepath.IsAbs(backRaw) {
		backRaw = filepath.Join(evalGitDir, backRaw)
	}
	backClean := filepath.Clean(backRaw)
	if filepath.Base(backClean) != ".git" {
		return "", nil, nil, nil, fmt.Errorf("%w: linked worktree reverse gitdir must target .git", domain.ErrForbidden)
	}

	backDirInfo, err := os.Stat(filepath.Dir(backClean))
	if err != nil || !os.SameFile(backDirInfo, rootInfo) {
		return "", nil, nil, nil, fmt.Errorf("%w: linked worktree reverse gitdir does not match project root", domain.ErrForbidden)
	}
	backGitInfo, err := os.Stat(backClean)
	if err != nil || !os.SameFile(backGitInfo, dotGitInfo) {
		return "", nil, nil, nil, fmt.Errorf("%w: linked worktree reverse gitdir does not match .git file", domain.ErrForbidden)
	}

	gitDirFile, err := openPinnedDir(evalGitDir, gitDotInfo)
	if err != nil {
		return "", nil, nil, nil, fmt.Errorf("%w: open pinned gitdir: %w", domain.ErrForbidden, err)
	}

	commonDirFile, err := openPinnedDir(filepath.Dir(worktreesParent), commonDirStat)
	if err != nil {
		_ = gitDirFile.Close()
		return "", nil, nil, nil, fmt.Errorf("%w: open pinned common git directory: %w", domain.ErrForbidden, err)
	}
	return evalGitDir, gitDotInfo, gitDirFile, commonDirFile, nil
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
