//go:build linux || darwin

package workspace

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSnapshotDiffBudgetsLargeTrackedFiles(t *testing.T) {
	for _, scenario := range []string{"clean", "mtime change", "same-size edit", "size change", "large loose object", "unrelated attributes", "binary attributes", "eol attributes"} {
		t.Run(scenario, func(t *testing.T) { testSnapshotDiffBudget(t, scenario) })
	}
}

func testSnapshotDiffBudget(t *testing.T, scenario string) {
	t.Helper()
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
	large := filepath.Join(repo, "z-large")
	if scenario == "large loose object" {
		if runtime.GOOS != "linux" || snapshotObjectFDDir() == "" {
			t.Skip("requires procfs object file descriptors")
		}
		data := make([]byte, 4<<20)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(large, data, 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		write("z-large", "")
		if err := os.Truncate(large, 4<<20); err != nil {
			t.Fatal(err)
		}
	}
	switch scenario {
	case "unrelated attributes":
		write(".gitattributes", "*.md text eol=lf\n")
	case "binary attributes":
		write(".gitattributes", "z-large binary\n")
		write("z-large", strings.Repeat("x", binarySniffLimit))
		if err := os.Truncate(large, 4<<20); err != nil {
			t.Fatal(err)
		}
	case "eol attributes":
		write(".gitattributes", "z-large text eol=lf\n")
	}
	if strings.HasSuffix(scenario, "attributes") {
		run(repo, "add", ".gitattributes")
	}
	run(repo, "add", "a-edited", "b-mode", "z-large")
	run(repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "Initial")
	switch scenario {
	case "mtime change":
		mtime := time.Now().Add(-time.Hour)
		if err := os.Chtimes(large, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	case "same-size edit", "binary attributes":
		file, err := os.OpenFile(large, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = file.WriteAt([]byte("changed"), (4<<20)-7)
		if err := errors.Join(err, file.Close()); err != nil {
			t.Fatal(err)
		}
	case "size change":
		if err := os.Truncate(large, (4<<20)+1); err != nil {
			t.Fatal(err)
		}
	}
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

	largeChanged := scenario == "same-size edit" || scenario == "size change" || scenario == "binary attributes"
	wantDiff := "M\x00a-edited\x00M\x00b-mode\x00"
	wantStatus := " M a-edited\x00 M b-mode\x00"
	if largeChanged {
		wantDiff += "M\x00z-large\x00"
		wantStatus += " M z-large\x00"
	}
	listed, err := i.runGit(ctx, project, 1<<20, "diff", "--name-status", "-z", "--find-renames")
	if scenario == "eol attributes" {
		if !errors.Is(err, domain.ErrPayloadTooLarge) {
			t.Fatalf("want bounded fallback when Git may convert the worktree content, got %q (%v)", listed.stdout, err)
		}
		return
	}
	if err != nil || string(listed.stdout) != wantDiff {
		t.Fatalf("want ordered unstaged paths, got %q (%v)", listed.stdout, err)
	}
	patch, err := i.runGit(ctx, project, 1<<20, "diff", "--", "a-edited")
	if err != nil || !strings.Contains(string(patch.stdout), "+edited\n") {
		t.Fatalf("want the small unstaged patch, got %q (%v)", patch.stdout, err)
	}
	status, err := i.runGit(ctx, project, 1<<20, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil || string(status.stdout) != wantStatus {
		t.Fatalf("want unstaged paths in status, got %q (%v)", status.stdout, err)
	}
	if largeChanged {
		largePatch, ok, err := i.fetchSingleFileDiff(ctx, project, report.Name, false, diffNameStatusEntry{status: 'M', path: "z-large"}, 1<<20)
		want := domain.DiffFile{
			ProjectName: report.Name, Path: "z-large", Status: domain.DiffFileStatusModified, Binary: true, Truncated: true,
		}
		if err != nil || !ok || largePatch != want {
			t.Fatalf("want truncated binary file %+v, got %+v (ok=%t, err=%v)", want, largePatch, ok, err)
		}
	}
	currentIndex, err := os.ReadFile(indexPath)
	if err != nil || string(currentIndex) != string(originalIndex) {
		t.Fatalf("inspection changed the source Git index (read error %v)", err)
	}
}
