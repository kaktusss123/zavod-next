package transport

import (
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxWorktreePointerBytes = 4096

// ResolveWorktreeCommonGitDir returns the canonical shared Git directory
// (<primary-repo>/.git) when projectPath is a verified linked Git worktree.
// For regular repositories, non-Git directories, or malformed/untrusted
// pointers it returns an empty string.
func ResolveWorktreeCommonGitDir(projectPath string) string {
	trimmed := strings.TrimSpace(projectPath)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return ""
	}
	cleanProject := filepath.Clean(trimmed)
	dotGitPath := filepath.Join(cleanProject, ".git")
	dotGitInfo, err := os.Lstat(dotGitPath)
	if err != nil || dotGitInfo.Mode()&os.ModeSymlink != 0 || !dotGitInfo.Mode().IsRegular() {
		return ""
	}

	rawDotGit, err := readBoundedFile(dotGitPath, maxWorktreePointerBytes)
	if err != nil {
		return ""
	}
	firstLine := strings.TrimSpace(strings.SplitN(string(rawDotGit), "\n", 2)[0])
	if !strings.HasPrefix(firstLine, "gitdir:") {
		return ""
	}
	rawGitDir := strings.TrimSpace(strings.TrimPrefix(firstLine, "gitdir:"))
	if rawGitDir == "" {
		return ""
	}
	if !filepath.IsAbs(rawGitDir) {
		rawGitDir = filepath.Join(cleanProject, rawGitDir)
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

	// A real Git linked worktree admin directory lives under <commondir>/worktrees/<name>.
	worktreesDir := filepath.Dir(evalGitDir)
	if filepath.Base(worktreesDir) != "worktrees" {
		return ""
	}
	expectedCommonDir := filepath.Dir(worktreesDir)

	commonFile := filepath.Join(evalGitDir, "commondir")
	commonFileInfo, err := os.Lstat(commonFile)
	if err != nil || commonFileInfo.Mode()&os.ModeSymlink != 0 || !commonFileInfo.Mode().IsRegular() {
		return ""
	}
	rawCommon, err := readBoundedFile(commonFile, maxWorktreePointerBytes)
	if err != nil {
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

	commonStat, err := os.Stat(commonTarget)
	if err != nil || !commonStat.IsDir() {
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
	return evalCommonDir
}

func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, maxBytes))
}
