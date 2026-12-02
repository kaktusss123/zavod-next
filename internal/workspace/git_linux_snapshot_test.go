//go:build linux

package workspace

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestLinuxSnapshotReflink(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	dst := filepath.Join(dir, "clone")
	if err := os.WriteFile(src, []byte("original"), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	cloned, err := cloneGitSnapshotFile(file, dst, info)
	if err != nil {
		t.Fatal(err)
	}
	if !cloned {
		assertSnapshotAbsent(t, dst)
		t.Skip("test filesystem does not support FICLONE")
	}
	if err := os.WriteFile(src, []byte("changed"), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "original" {
		t.Fatalf("want independent clone contents, got %q (%v)", data, err)
	}
	cloneInfo, err := os.Stat(dst)
	if err != nil || cloneInfo.Mode()&0o100 == 0 {
		t.Fatalf("want executable clone, got %v (%v)", cloneInfo, err)
	}
}

func TestLinuxSnapshotCrossVolumeCopy(t *testing.T) {
	dstDir := t.TempDir()
	srcDir := crossVolumeFixture(t, dstDir)
	for _, name := range []string{"fits", "too-large"} {
		if err := os.WriteFile(filepath.Join(srcDir, name), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	source, err := os.Open(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	copier := snapshotCopier{ctx: context.Background(), bytesLeft: 7}
	dst := filepath.Join(dstDir, "copy")
	if err := copier.copyEntry(int(source.Fd()), "fits", dst, "fits", nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "data" || copier.bytesLeft != 3 {
		t.Fatalf("want byte copy charged against budget, got %q (%v), %d bytes left", data, err, copier.bytesLeft)
	}
	skipped := filepath.Join(dstDir, "skipped")
	if err := copier.copyEntry(int(source.Fd()), "too-large", skipped, "too-large", nil); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("want bounded copy to reject file, got %v", err)
	}
	assertSnapshotAbsent(t, skipped)
}

func crossVolumeFixture(t *testing.T, dstDir string) string {
	t.Helper()
	var srcStat, dstStat unix.Stat_t
	if unix.Stat("/dev/shm", &srcStat) != nil || unix.Stat(dstDir, &dstStat) != nil || srcStat.Dev == dstStat.Dev {
		t.Skip("a separate writable filesystem is required")
	}
	srcDir, err := os.MkdirTemp("/dev/shm", "zavod-snapshot-test-")
	if err != nil {
		t.Skipf("cannot create cross-volume fixture: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(srcDir) })
	return srcDir
}

func TestLocalDiffContinuesPastLargeTrackedFile(t *testing.T) {
	dataDir := t.TempDir()
	repo := crossVolumeFixture(t, dataDir)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = sanitizedGitEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	git("init", "-b", "main")
	for _, name := range []string{"a-before", "b large", "c-after", "d-next"} {
		write(name, "initial\n")
	}
	git("add", "--", "a-before", "b large", "c-after", "d-next")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "Initial")
	write("a-before", "before large\n")
	write("c-after", "after large\n")
	write("d-next", "next page\n")

	const budget = 1024
	i := New(dataDir, WithMaxDiffBytes(budget))
	ref, err := i.CanonicalizeProject(repo)
	if err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(repo, ".git", "index")
	index, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	read := func(cursor string, limit int) domain.WorkspaceDiff {
		t.Helper()
		diff, err := i.LocalDiff(t.Context(), []domain.ProjectRef{ref}, domain.DiffOpts{Cursor: cursor, Limit: limit})
		if err != nil {
			t.Fatalf("LocalDiff at cursor %q: %v", cursor, err)
		}
		var patchBytes int
		for _, file := range diff.Files {
			patchBytes += len(file.Patch)
		}
		if patchBytes > budget {
			t.Fatalf("LocalDiff at cursor %q returned %d patch bytes, want at most %d", cursor, patchBytes, budget)
		}
		return diff
	}

	for _, binary := range []bool{false, true} {
		prefix := strings.Repeat("x", binarySniffLimit-1) + "\n"
		if binary {
			prefix = "\x00" + prefix[1:]
		}
		write("b large", prefix)
		if err := os.Truncate(filepath.Join(repo, "b large"), maxSnapshotCopyBytes+1); err != nil {
			t.Fatal(err)
		}
		wantLarge := domain.DiffFile{
			ProjectName: ref.Name, Path: "b large", Status: domain.DiffFileStatusModified, Binary: binary, Truncated: true,
		}
		page := read("", 3)
		if !page.Truncated || page.NextCursor != "3" || len(page.Files) != 3 ||
			page.Files[0].Path != "a-before" || !strings.Contains(page.Files[0].Patch, "+before large\n") ||
			page.Files[1] != wantLarge ||
			page.Files[2].Path != "c-after" || !strings.Contains(page.Files[2].Patch, "+after large\n") {
			t.Fatalf("unexpected page (binary=%t): %+v", binary, page)
		}
		next := read(page.NextCursor, 3)
		if next.Truncated || next.NextCursor != "" || len(next.Files) != 1 ||
			next.Files[0].Path != "d-next" || !strings.Contains(next.Files[0].Patch, "+next page\n") {
			t.Fatalf("unexpected next page: %+v", next)
		}
		single := read("1", 1)
		if !single.Truncated || single.NextCursor != "2" || len(single.Files) != 1 || single.Files[0] != wantLarge {
			t.Fatalf("unexpected single-file page (binary=%t): %+v", binary, single)
		}
	}
	after, err := os.ReadFile(indexPath)
	if err != nil || !bytes.Equal(index, after) {
		t.Fatalf("LocalDiff changed the source Git index (read error %v)", err)
	}
}
