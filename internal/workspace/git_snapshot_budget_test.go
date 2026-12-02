//go:build linux || darwin

package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSnapshotDiffSkipsLargeCleanTrackedFile(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git unavailable")
	}
	repo := filepath.Join(t.TempDir(), "repo")
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gitBin, args...)
		cmd.Dir = dir
		cmd.Env = sanitizedGitEnv()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	run(filepath.Dir(repo), "init", "-b", "main", repo)
	write("a-edited", "before\n")
	write("b-mode", "executable change\n")
	write("z-large", "")
	if err := os.Truncate(filepath.Join(repo, "z-large"), 4<<20); err != nil {
		t.Fatal(err)
	}
	run(repo, "add", "a-edited", "b-mode", "z-large")
	run(repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "Initial")
	indexPath := filepath.Join(repo, ".git", "index")
	originalIndex, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	edited := filepath.Join(repo, "a-edited")
	before, err := os.Stat(edited)
	if err != nil {
		t.Fatal(err)
	}
	write("a-edited", "edited\n")
	if err := os.Chtimes(edited, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(repo, "b-mode"), 0o700); err != nil {
		t.Fatal(err)
	}

	i := New(t.TempDir())
	report, err := i.CanonicalizeProject(repo)
	if err != nil {
		t.Fatal(err)
	}
	project, err := verifyProjectDir(report)
	if err != nil {
		t.Fatal(err)
	}
	defer project.close()
	ctx := context.Background()
	project.snapshot, err = i.snapshotGitProject(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the byte-copy path on filesystems that otherwise support cloning.
	copyDev := *project.snapshot.copier.dstStat
	copyDev.Dev++
	project.snapshot.copier.dstStat = &copyDev
	project.snapshot.copier.bytesLeft = 1 << 20
	if st, ok := before.Sys().(*syscall.Stat_t); ok && st.Dev == copyDev.Dev {
		t.Fatal("test must simulate a different filesystem")
	}

	listed, err := i.runGit(ctx, project, 1<<20, "diff", "--name-status", "-z", "--find-renames")
	if err != nil || string(listed.stdout) != "M\x00a-edited\x00M\x00b-mode\x00" {
		t.Fatalf("want content and mode edits only, got %q (%v)", listed.stdout, err)
	}
	patch, err := i.runGit(ctx, project, 1<<20, "diff", "--", "a-edited")
	if err != nil || !strings.Contains(string(patch.stdout), "+edited\n") {
		t.Fatalf("want the small unstaged patch, got %q (%v)", patch.stdout, err)
	}
	status, err := i.runGit(ctx, project, 1<<20, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil || string(status.stdout) != " M a-edited\x00 M b-mode\x00" {
		t.Fatalf("want content and mode edits in status, got %q (%v)", status.stdout, err)
	}
	currentIndex, err := os.ReadFile(indexPath)
	if err != nil || string(currentIndex) != string(originalIndex) {
		t.Fatalf("inspection changed the source Git index (read error %v)", err)
	}
}
