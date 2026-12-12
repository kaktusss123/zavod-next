package transport

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestResolveWorktreeCommonGitDir(t *testing.T) {
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit(repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hi\n"), 0o600); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit(repoDir, "add", "README.md")
	runGit(repoDir, "commit", "-m", "init")

	wtDir := filepath.Join(tmp, "wt")
	runGit(repoDir, "worktree", "add", "-b", "feat/test", wtDir)

	wantCommon, err := filepath.EvalSymlinks(filepath.Join(repoDir, ".git"))
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if got := ResolveWorktreeCommonGitDir(wtDir); got != wantCommon {
		t.Fatalf("ResolveWorktreeCommonGitDir(wt) = %q, want %q", got, wantCommon)
	}
	if got := ResolveWorktreeCommonGitDir(repoDir); got != "" {
		t.Fatalf("ResolveWorktreeCommonGitDir(primary repo) = %q, want empty", got)
	}
	plainDir := filepath.Join(tmp, "plain")
	if err := os.MkdirAll(plainDir, 0o755); err != nil {
		t.Fatalf("mkdir plain: %v", err)
	}
	if got := ResolveWorktreeCommonGitDir(plainDir); got != "" {
		t.Fatalf("ResolveWorktreeCommonGitDir(plain dir) = %q, want empty", got)
	}

	// Forged .git pointer whose commondir escapes the <commondir>/worktrees/<name> layout must be rejected.
	forged := filepath.Join(tmp, "forged")
	fakeAdmin := filepath.Join(tmp, "fake-admin", "worktrees", "x")
	outsideTarget := filepath.Join(tmp, "outside-secret")
	for _, d := range []string{forged, fakeAdmin, outsideTarget} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(fakeAdmin, "commondir"), []byte(outsideTarget+"\n"), 0o600); err != nil {
		t.Fatalf("write commondir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(forged, ".git"), []byte("gitdir: "+fakeAdmin+"\n"), 0o600); err != nil {
		t.Fatalf("write forged .git: %v", err)
	}
	if got := ResolveWorktreeCommonGitDir(forged); got != "" {
		t.Fatalf("ResolveWorktreeCommonGitDir(forged) = %q, want empty", got)
	}

	// Cross-repo forged .git pointer targeting another repo's real worktree admin dir
	// must be rejected because the admin dir's reverse gitdir points to wtDir, not crossForged.
	crossForged := filepath.Join(tmp, "cross-forged")
	if err := os.MkdirAll(crossForged, 0o755); err != nil {
		t.Fatalf("mkdir crossForged: %v", err)
	}
	wtPointerBytes, err := os.ReadFile(filepath.Join(wtDir, ".git"))
	if err != nil {
		t.Fatalf("read wt .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(crossForged, ".git"), wtPointerBytes, 0o600); err != nil {
		t.Fatalf("write crossForged .git: %v", err)
	}
	if got := ResolveWorktreeCommonGitDir(crossForged); got != "" {
		t.Fatalf("ResolveWorktreeCommonGitDir(cross-forged) = %q, want empty", got)
	}

	// Self-referential forgery inside <parent>/worktrees/<name> must be rejected
	// even when the parent directory mimics a real Git directory (HEAD/objects/refs).
	makeFakeGitStructure := func(dir string) {
		t.Helper()
		for _, sub := range []string{"objects", "refs"} {
			if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
				t.Fatalf("mkdir %s/%s: %v", dir, sub, err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
			t.Fatalf("write %s/HEAD: %v", dir, err)
		}
	}
	escapeParent := filepath.Join(tmp, "escape-home")
	selfWorktree := filepath.Join(escapeParent, "worktrees", "repo")
	if err := os.MkdirAll(selfWorktree, 0o755); err != nil {
		t.Fatalf("mkdir selfWorktree: %v", err)
	}
	makeFakeGitStructure(escapeParent)
	if err := os.WriteFile(filepath.Join(selfWorktree, ".git"), []byte("gitdir: .\n"), 0o600); err != nil {
		t.Fatalf("write self .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(selfWorktree, "gitdir"), []byte(".git\n"), 0o600); err != nil {
		t.Fatalf("write self gitdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(selfWorktree, "commondir"), []byte("../..\n"), 0o600); err != nil {
		t.Fatalf("write self commondir: %v", err)
	}
	if got := ResolveWorktreeCommonGitDir(selfWorktree); got != "" {
		t.Fatalf("ResolveWorktreeCommonGitDir(self-referential worktrees/<name>) = %q, want empty", got)
	}

	// Subdirectory forgery inside <parent>/worktrees must also be rejected
	// even when the parent directory mimics a real Git directory.
	escapeRoot := filepath.Join(tmp, "escape-root")
	worktreesRoot := filepath.Join(escapeRoot, "worktrees")
	nestedAdmin := filepath.Join(worktreesRoot, "x")
	if err := os.MkdirAll(nestedAdmin, 0o755); err != nil {
		t.Fatalf("mkdir nestedAdmin: %v", err)
	}
	makeFakeGitStructure(escapeRoot)
	if err := os.WriteFile(filepath.Join(worktreesRoot, ".git"), []byte("gitdir: x\n"), 0o600); err != nil {
		t.Fatalf("write root .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nestedAdmin, "gitdir"), []byte("../.git\n"), 0o600); err != nil {
		t.Fatalf("write nested gitdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nestedAdmin, "commondir"), []byte("../..\n"), 0o600); err != nil {
		t.Fatalf("write nested commondir: %v", err)
	}
	if got := ResolveWorktreeCommonGitDir(worktreesRoot); got != "" {
		t.Fatalf("ResolveWorktreeCommonGitDir(in-root worktrees/x) = %q, want empty", got)
	}

	// Non-Git common directory (even outside projectPath) must be rejected.
	notGitParent := filepath.Join(tmp, "not-a-git-dir")
	notGitAdmin := filepath.Join(notGitParent, "worktrees", "wt1")
	notGitProject := filepath.Join(tmp, "outside-wt")
	for _, d := range []string{notGitAdmin, notGitProject} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(notGitProject, ".git"), []byte("gitdir: "+notGitAdmin+"\n"), 0o600); err != nil {
		t.Fatalf("write notGitProject .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(notGitAdmin, "gitdir"), []byte(filepath.Join(notGitProject, ".git")+"\n"), 0o600); err != nil {
		t.Fatalf("write notGitAdmin gitdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(notGitAdmin, "commondir"), []byte("../..\n"), 0o600); err != nil {
		t.Fatalf("write notGitAdmin commondir: %v", err)
	}
	if got := ResolveWorktreeCommonGitDir(notGitProject); got != "" {
		t.Fatalf("ResolveWorktreeCommonGitDir(non-git common dir) = %q, want empty", got)
	}
}
