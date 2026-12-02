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
	for _, scenario := range []string{
		"clean", "mtime change", "same-size edit", "size change", "large loose object",
		"unrelated attributes", "binary attributes", "eol attributes", "auto attributes", "auto text",
		"auto attributes same-size edit", "autocrlf", "nested auto attributes",
		"nested forced text", "auto with encoding", "auto with filter", "auto with ident",
	} {
		t.Run(scenario, func(t *testing.T) { testSnapshotDiffBudget(t, scenario) })
	}
}

func TestLargeTrackedStreamChecksIndexOID(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git unavailable")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), gitBin, args...)
		cmd.Dir = dir
		cmd.Env = sanitizedGitEnv()
		out, err := snapshotGitOutput(cmd, false)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return string(out)
	}
	run("init", "-b", "main")
	const contents = "binary\x00payload"
	name := filepath.Join(dir, "asset")
	if err := os.WriteFile(name, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	oid := strings.TrimSpace(run("hash-object", "-w", "--", "asset"))
	wrongOID := strings.Repeat("a", len(oid))
	gitDir := filepath.Join(dir, ".git")
	objectPath := func(id string) string { return filepath.Join(gitDir, "objects", id[:2], id[2:]) }
	object, err := os.ReadFile(objectPath(oid))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(objectPath(wrongOID)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(objectPath(wrongOID), object, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := run("cat-file", "blob", wrongOID); got != contents {
		t.Fatalf("Git returned %q for the corrupt object", got)
	}
	snapshot := gitSnapshot{gitDir: gitDir, workTree: dir, copier: snapshotCopier{ctx: t.Context()}}
	for _, id := range []string{oid, wrongOID} {
		changed, err := snapshot.largeTrackedContentChanged(gitBin, file, int64(len(contents)), id, true)
		if want := id == wrongOID; err != nil || changed != want {
			t.Errorf("blob %s: changed = %t, want %t (error %v)", id, changed, want, err)
		}
	}
}

func TestGitConversionBinaryMatchesGitEOL(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git unavailable")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), gitBin, args...)
		cmd.Dir = dir
		cmd.Env = sanitizedGitEnv()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	run("init", "-b", "main")
	name := filepath.Join(dir, "file")
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "file")
	for _, scenario := range []struct {
		name, data string
		binary     bool
	}{
		{"empty file", "", false},
		{"CRLF across chunks", strings.Repeat("x", (128<<10)-1) + "\r\n", false},
		{"bare CR across chunks", strings.Repeat("x", (128<<10)-1) + "\rX", true},
		{"trailing CR", "x\r", true},
		{"NUL after first chunk", strings.Repeat("x", 128<<10) + "\x00\r\n", true},
		{"accepted controls and high bytes", "\t\b\f\x1b\xff\r\n", false},
		{"ignored DOS EOF marker", "text\r\n\x1a", false},
		{"control byte at threshold", strings.Repeat("x", 128) + "\x7f\r\n", false},
		{"control byte above threshold", strings.Repeat("x", 127) + "\x7f\r\n", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if err := os.WriteFile(name, []byte(scenario.data), 0o600); err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(name)
			if err != nil {
				t.Fatal(err)
			}
			binary, err := isGitConversionBinary(t.Context(), file, int64(len(scenario.data)))
			if err := errors.Join(err, file.Close()); err != nil {
				t.Fatal(err)
			}
			gotGit := strings.Contains(run("ls-files", "--eol", "file"), "w/-text")
			if binary != scenario.binary || binary != gotGit {
				t.Fatalf("conversion check = %t, Git = %t, want %t", binary, gotGit, scenario.binary)
			}
		})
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
	largeName := "z-large"
	if strings.HasPrefix(scenario, "nested ") {
		if err := os.Mkdir(filepath.Join(repo, "z-nested"), 0o700); err != nil {
			t.Fatal(err)
		}
		largeName = "z-nested/large"
	}
	large := filepath.Join(repo, largeName)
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
		write(largeName, "")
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
	case "auto attributes", "auto attributes same-size edit", "auto with filter", "auto with ident", "auto with encoding":
		write(".gitattributes", "* text=auto\n")
	case "auto text":
		write(".gitattributes", "* text=auto\n")
		write(largeName, strings.Repeat("text\r\n", 1<<18))
	case "autocrlf":
		run(repo, "config", "core.autocrlf", "input")
	case "nested auto attributes":
		write(".gitattributes", "* text\n")
		write("z-nested/.gitattributes", "large text=auto\n")
		run(repo, "add", "z-nested/.gitattributes")
	case "nested forced text":
		write(".gitattributes", "* text=auto\n")
		write("z-nested/.gitattributes", "large text\n")
		run(repo, "add", "z-nested/.gitattributes")
	}
	if _, err := os.Stat(filepath.Join(repo, ".gitattributes")); err == nil {
		run(repo, "add", ".gitattributes")
	}
	run(repo, "add", "a-edited", "b-mode", largeName)
	run(repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "Initial")
	switch scenario {
	case "auto with encoding":
		write(".gitattributes", "* text=auto\nz-large working-tree-encoding=UTF-16LE\n")
	case "auto with filter":
		write(".gitattributes", "* text=auto\nz-large filter=custom\n")
	case "auto with ident":
		write(".gitattributes", "* text=auto\nz-large ident\n")
	case "mtime change":
		mtime := time.Now().Add(-time.Hour)
		if err := os.Chtimes(large, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	case "same-size edit", "binary attributes", "auto attributes same-size edit":
		info, err := os.Stat(large)
		if err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(large, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = file.WriteAt([]byte("changed"), (4<<20)-7)
		if err := errors.Join(err, file.Close()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(large, info.ModTime(), info.ModTime()); err != nil {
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
	if scenario == "auto attributes" || scenario == "autocrlf" {
		write("a-edited", "edited\r\n")
	} else {
		write("a-edited", "edited\n")
	}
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

	largeChanged := scenario == "same-size edit" || scenario == "size change" || scenario == "binary attributes" ||
		scenario == "auto attributes same-size edit"
	wantDiff := "M\x00a-edited\x00M\x00b-mode\x00"
	wantStatus := " M a-edited\x00 M b-mode\x00"
	if largeChanged {
		wantDiff += "M\x00" + largeName + "\x00"
		wantStatus += " M " + largeName + "\x00"
	}
	listed, err := i.runGit(ctx, project, 1<<20, "diff", "--name-status", "-z", "--find-renames")
	if scenario == "eol attributes" || scenario == "nested forced text" || scenario == "auto text" || strings.HasPrefix(scenario, "auto with ") {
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
		largePatch, ok, err := i.fetchSingleFileDiff(ctx, project, report.Name, false, diffNameStatusEntry{status: 'M', path: largeName}, 1<<20)
		want := domain.DiffFile{
			ProjectName: report.Name, Path: largeName, Status: domain.DiffFileStatusModified, Binary: true, Truncated: true,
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
