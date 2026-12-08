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

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestVerifiedGitSnapshotRetainsLinkedWorktreeChangesAndIgnoreRules(t *testing.T) {
	for _, refFormat := range []string{"files", "reftable"} {
		t.Run(refFormat, func(t *testing.T) {
			testVerifiedGitSnapshot(t, refFormat)
		})
	}
}

func testVerifiedGitSnapshot(t *testing.T, refFormat string) {
	t.Helper()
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

	initArgs := []string{"init", "-b", "main"}
	if refFormat == "reftable" {
		help, _ := exec.Command(gitBin, "init", "-h").CombinedOutput()
		if !strings.Contains(string(help), "--ref-format") {
			t.Skip("Git does not support reftable")
		}
		initArgs = append(initArgs, "--ref-format=reftable")
	}
	run(workDir, append(initArgs, repo)...)
	write(filepath.Join(repo, "tracked"), "committed\n")
	write(filepath.Join(repo, ".gitignore"), "/ignored-dir/\n")
	if err := os.Mkdir(filepath.Join(repo, "ignored-dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(repo, "ignored-dir", "forced"), "committed\n")
	link := filepath.Join(repo, "link")
	if err := os.Symlink("/before", link); err != nil {
		t.Fatal(err)
	}
	run(repo, "add", "tracked", ".gitignore", "link")
	run(repo, "add", "-f", "ignored-dir/forced")
	run(repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "Initial")
	run(repo, "repack", "-a", "-d")
	run(repo, "multi-pack-index", "write")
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
	write(filepath.Join(wt, "ignored-dir", "forced"), "changed\n")
	if err := os.Remove(filepath.Join(wt, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/after", filepath.Join(wt, "link")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(wt, "untracked"), "untracked\n")
	if err := os.Mkdir(filepath.Join(wt, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(wt, "nested", ".gitignore"), "/omitted/\n/visible/\n!/visible/\n")
	for _, name := range []string{"omitted", "visible"} {
		if err := os.Mkdir(filepath.Join(wt, "nested", name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(wt, "nested", "visible", "file"), "visible\n")
	write(filepath.Join(repo, ".git", "info", "exclude"), "ignored\ntracked\n")
	for _, name := range []string{"ignored", "zz-off-page", "ignored-dir/.gitignore", "nested/omitted/.gitignore"} {
		path := filepath.Join(wt, name)
		write(path, "")
		if err := os.Truncate(path, maxSnapshotCopyBytes+1); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"info/unused", "objects/info/unused", "objects/pack/unused"} {
		path := filepath.Join(repo, ".git", name)
		write(path, "")
		if err := os.Truncate(path, maxSnapshotCopyBytes+1); err != nil {
			t.Fatal(err)
		}
	}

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
	opCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(t.Context(), 5*time.Second)
	}
	snapCtx, cancelSnap := opCtx()
	snapshot, err := i.snapshotGitProject(snapCtx, vp)
	cancelSnap()
	if err != nil {
		t.Fatal(err)
	}
	snapshotDir := snapshot.path
	vp.snapshot = snapshot
	if _, err := os.Stat(filepath.Join(snapshot.common, "objects", "pack", "multi-pack-index")); !os.IsNotExist(err) {
		t.Fatalf("snapshot unexpectedly included the multi-pack index: %v", err)
	}

	check := func(want string, args ...string) {
		t.Helper()
		ctx, cancel := opCtx()
		defer cancel()
		if err := snapshot.prepare(ctx, gitBin, vp, args); err != nil {
			t.Fatal(err)
		}
		out, err := snapshot.command(ctx, gitBin, args).CombinedOutput()
		if err != nil || !strings.Contains(string(out), want) || strings.Contains(string(out), "?? ignored") {
			t.Fatalf("git %v: want %q, got %q (%v)", args, want, out, err)
		}
	}
	check("side", "symbolic-ref", "--short", "HEAD")
	check(snapshot.common, "rev-parse", "--git-common-dir")
	check(strings.TrimSpace(string(commit)), "rev-parse", "--verify", "HEAD")
	assertSnapshotDirEmpty(t, snapshot.workTree)
	assertSnapshotDirEmpty(t, filepath.Join(snapshot.common, "objects"))

	check("+staged", "diff", "--cached", "--", "tracked")
	assertSnapshotDirEmpty(t, snapshot.workTree)
	check("committed", "show", "HEAD:tracked")
	check("160000", "diff", "--cached", "--", "linked")
	check("+unstaged", "diff", "--", "tracked")
	check("+changed", "diff", "--", "ignored-dir/forced")
	check("+/after", "diff", "--", "link")
	assertSnapshotAbsent(t, filepath.Join(snapshot.workTree, "untracked"))
	check(" M ignored-dir/forced\n M link\nA  linked\nMM tracked\n?? nested/.gitignore\n?? nested/visible/file\n?? untracked\n?? zz-off-page",
		"status", "--porcelain=v1", "--untracked-files=all")
	assertSnapshotAbsent(t, filepath.Join(snapshot.workTree, "ignored-dir", ".gitignore"))
	assertSnapshotAbsent(t, filepath.Join(snapshot.workTree, "nested", "omitted"))
	marker, err := os.Stat(filepath.Join(snapshot.workTree, "zz-off-page"))
	if err != nil || marker.Size() != 0 {
		t.Fatalf("want empty marker for out-of-page file, got %v (%v)", marker, err)
	}
	projects := []domain.ProjectRef{ref}
	inspectCtx, cancelInspect := opCtx()
	view, err := i.InspectWorkspace(inspectCtx, projects)
	cancelInspect()
	if err != nil {
		t.Fatal(err)
	}
	if status := view.Projects[0]; status.Error != "" || status.Branch != "side" || status.HeadSHA != strings.TrimSpace(string(commit)) ||
		status.StagedCount != 2 || status.UnstagedCount != 3 || status.UntrackedCount != 4 {
		t.Fatalf("want linked worktree status, got %+v", status)
	}
	diffCtx1, cancelDiff1 := opCtx()
	page, err := i.LocalDiff(diffCtx1, projects, domain.DiffOpts{Cursor: "7", Limit: 1})
	cancelDiff1()
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Files) != 1 || page.Files[0].Path != "untracked" || !strings.Contains(page.Files[0].Patch, "+untracked\n") || page.NextCursor != "8" {
		t.Fatalf("want first page with untracked contents, got %+v", page)
	}
	diffCtx2, cancelDiff2 := opCtx()
	page, err = i.LocalDiff(diffCtx2, projects, domain.DiffOpts{Cursor: page.NextCursor, Limit: 1})
	cancelDiff2()
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Files) != 1 || page.Files[0].Path != "zz-off-page" || !page.Files[0].Binary || page.NextCursor != "" {
		t.Fatalf("want the sparse binary on the next page, got %+v", page)
	}
	snapshot.close()
	vp.snapshot = nil
	assertSnapshotAbsent(t, snapshotDir)
}

func assertSnapshotDirEmpty(t *testing.T, path string) {
	t.Helper()
	entries, err := os.ReadDir(path)
	if err != nil || len(entries) != 0 {
		t.Fatalf("want empty directory %q, got %v (%v)", path, entries, err)
	}
}

func assertSnapshotAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("snapshot unexpectedly included %q: %v", path, err)
	}
}
