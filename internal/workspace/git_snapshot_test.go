//go:build linux || darwin

package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVerifiedGitSnapshotRetainsLinkedWorktreeChangesAndIgnoreRules(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git unavailable")
	}
	workDir := t.TempDir()
	repo := filepath.Join(workDir, "repo")
	wt := filepath.Join(workDir, "worktree")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gitBin, args...)
		cmd.Dir = dir
		cmd.Env = sanitizedGitEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	run(workDir, "init", "-b", "main", repo)
	write(filepath.Join(repo, "tracked"), "committed\n")
	run(repo, "add", "tracked")
	run(repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "Initial")
	run(repo, "worktree", "add", "-b", "side", wt)
	head := exec.Command(gitBin, "rev-parse", "HEAD")
	head.Dir = wt
	head.Env = sanitizedGitEnv()
	commit, err := head.Output()
	if err != nil {
		t.Fatal(err)
	}
	run(wt, "update-index", "--add", "--cacheinfo", "160000,"+strings.TrimSpace(string(commit))+",linked")
	if err := os.Mkdir(filepath.Join(wt, "linked"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(wt, "tracked"), "staged\n")
	run(wt, "add", "tracked")
	write(filepath.Join(wt, "tracked"), "unstaged\n")
	write(filepath.Join(wt, "untracked"), "untracked\n")
	write(filepath.Join(wt, "ignored"), "ignored\n")
	write(filepath.Join(repo, ".git", "info", "exclude"), "ignored\n")

	i := New(t.TempDir())
	ref, err := i.CanonicalizeProject(wt)
	if err != nil {
		t.Fatal(err)
	}
	vp, err := verifyProjectDir(ref)
	if err != nil {
		t.Fatal(err)
	}
	defer vp.close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	snapshot, err := i.snapshotGitProject(ctx, vp)
	if err != nil {
		t.Fatal(err)
	}
	snapshotDir := snapshot.path
	defer snapshot.close()

	check := func(want string, args ...string) {
		t.Helper()
		out, err := snapshot.command(ctx, gitBin, args).CombinedOutput()
		if err != nil || !strings.Contains(string(out), want) || strings.Contains(string(out), "?? ignored") {
			t.Fatalf("git %v: want %q, got %q (%v)", args, want, out, err)
		}
	}
	check("side", "symbolic-ref", "--short", "HEAD")
	check(snapshot.common, "rev-parse", "--git-common-dir")
	check("committed", "show", "HEAD:tracked")
	check("+staged", "diff", "--cached", "--", "tracked")
	check("160000", "diff", "--cached", "--", "linked")
	check("+unstaged", "diff", "--", "tracked")
	check("MM tracked\n?? untracked", "status", "--porcelain=v1", "--untracked-files=all")
	snapshot.close()
	if _, err := os.Stat(snapshotDir); !os.IsNotExist(err) {
		t.Fatalf("snapshot was not removed: %v", err)
	}
}
