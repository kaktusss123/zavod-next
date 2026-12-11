package transport

import (
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxWorktreePointerBytes = 4096

// ResolveWorktreeCommonGitDir returns the canonical shared Git directory
// (<primary-repo>/.git) when projectPath is a verified linked Git worktree
// with mutual ownership (forward .git -> gitdir, reverse gitdir/gitdir -> .git,
// and gitdir/commondir -> parent of gitdir's worktrees/ directory).
// For regular repositories, non-Git directories, or malformed/untrusted
// pointers it returns an empty string.
func ResolveWorktreeCommonGitDir(projectPath string) string {
	trimmed := strings.TrimSpace(projectPath)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return ""
	}
	cleanProject := filepath.Clean(trimmed)
	evalProject, err := filepath.EvalSymlinks(cleanProject)
	if err != nil {
		return ""
	}
	evalProject = filepath.Clean(evalProject)
	projRoot, err := os.OpenRoot(evalProject)
	if err != nil {
		return ""
	}
	defer func() { _ = projRoot.Close() }()

	dotGitLstat, err := projRoot.Lstat(".git")
	if err != nil || dotGitLstat.Mode()&os.ModeSymlink != 0 || !dotGitLstat.Mode().IsRegular() {
		return ""
	}
	rawDotGit, dotGitInfo, ok := readRegularFileFromRoot(projRoot, ".git", dotGitLstat)
	if !ok {
		return ""
	}

	firstLine := strings.TrimSpace(strings.SplitN(string(rawDotGit), "\n", 2)[0])
	if len(firstLine) < len("gitdir:") || !strings.EqualFold(firstLine[:len("gitdir:")], "gitdir:") {
		return ""
	}
	rawGitDir := strings.TrimSpace(firstLine[len("gitdir:"):])
	if rawGitDir == "" {
		return ""
	}
	if !filepath.IsAbs(rawGitDir) {
		rawGitDir = filepath.Join(evalProject, rawGitDir)
	}
	rawGitDir = filepath.Clean(rawGitDir)

	gitDirLstat, err := os.Lstat(rawGitDir)
	if err != nil || gitDirLstat.Mode()&os.ModeSymlink != 0 || !gitDirLstat.IsDir() {
		return ""
	}
	evalGitDir, err := filepath.EvalSymlinks(rawGitDir)
	if err != nil {
		return ""
	}
	evalGitDir = filepath.Clean(evalGitDir)

	// The linked worktree admin directory must live outside the project root;
	// otherwise a writable project directory could forge .git/gitdir/commondir
	// inside itself and escape to a parent directory (e.g. ~/worktrees/<repo>).
	if isSameOrWithinPath(evalProject, evalGitDir) {
		return ""
	}

	// A real Git linked worktree admin directory lives under <commondir>/worktrees/<name>.
	worktreesDir := filepath.Dir(evalGitDir)
	if filepath.Base(worktreesDir) != "worktrees" {
		return ""
	}
	expectedCommonDir := filepath.Dir(worktreesDir)
	if isSameOrWithinPath(expectedCommonDir, evalProject) {
		return ""
	}

	gitRoot, err := os.OpenRoot(evalGitDir)
	if err != nil {
		return ""
	}
	defer func() { _ = gitRoot.Close() }()

	gitRootStat, err := gitRoot.Stat(".")
	if err != nil || !os.SameFile(gitDirLstat, gitRootStat) {
		return ""
	}

	// Verify mutual ownership: <gitdir>/gitdir must point back to this project's .git file.
	revLstat, err := gitRoot.Lstat("gitdir")
	if err != nil || revLstat.Mode()&os.ModeSymlink != 0 || !revLstat.Mode().IsRegular() {
		return ""
	}
	rawRev, _, ok := readRegularFileFromRoot(gitRoot, "gitdir", revLstat)
	if !ok {
		return ""
	}
	revTarget := strings.TrimSpace(strings.SplitN(string(rawRev), "\n", 2)[0])
	if revTarget == "" {
		return ""
	}
	if !filepath.IsAbs(revTarget) {
		revTarget = filepath.Join(evalGitDir, revTarget)
	}
	revTarget = filepath.Clean(revTarget)
	revTargetLstat, err := os.Lstat(revTarget)
	if err != nil || revTargetLstat.Mode()&os.ModeSymlink != 0 || !revTargetLstat.Mode().IsRegular() {
		return ""
	}
	if !os.SameFile(dotGitInfo, revTargetLstat) {
		return ""
	}

	commonLstat, err := gitRoot.Lstat("commondir")
	if err != nil || commonLstat.Mode()&os.ModeSymlink != 0 || !commonLstat.Mode().IsRegular() {
		return ""
	}
	rawCommon, _, ok := readRegularFileFromRoot(gitRoot, "commondir", commonLstat)
	if !ok {
		return ""
	}
	commonTarget := strings.TrimSpace(strings.SplitN(string(rawCommon), "\n", 2)[0])
	if commonTarget == "" {
		return ""
	}
	if !filepath.IsAbs(commonTarget) {
		commonTarget = filepath.Join(evalGitDir, commonTarget)
	}
	commonTarget = filepath.Clean(commonTarget)

	commonLstatDir, err := os.Lstat(commonTarget)
	if err != nil || commonLstatDir.Mode()&os.ModeSymlink != 0 || !commonLstatDir.IsDir() {
		return ""
	}
	evalCommonDir, err := filepath.EvalSymlinks(commonTarget)
	if err != nil {
		return ""
	}
	evalCommonDir = filepath.Clean(evalCommonDir)
	if evalCommonDir != expectedCommonDir {
		return ""
	}
	if !isVerifiedCommonGitDir(evalCommonDir, commonLstatDir) {
		return ""
	}
	return evalCommonDir
}

func isSameOrWithinPath(parent, target string) bool {
	rel, err := filepath.Rel(parent, target)
	if err != nil {
		return true
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isVerifiedCommonGitDir(commonDir string, expected os.FileInfo) bool {
	root, err := os.OpenRoot(commonDir)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	rootStat, err := root.Stat(".")
	if err != nil || !os.SameFile(expected, rootStat) {
		return false
	}
	headInfo, err := root.Lstat("HEAD")
	if err != nil || headInfo.Mode()&os.ModeSymlink != 0 || !headInfo.Mode().IsRegular() {
		return false
	}
	for _, sub := range []string{"objects", "refs"} {
		info, err := root.Lstat(sub)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return false
		}
	}
	return true
}

func readRegularFileFromRoot(root *os.Root, name string, expected os.FileInfo) ([]byte, os.FileInfo, bool) {
	f, err := root.Open(name)
	if err != nil {
		return nil, nil, false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(expected, info) {
		return nil, nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxWorktreePointerBytes))
	if err != nil {
		return nil, nil, false
	}
	return data, info, true
}
