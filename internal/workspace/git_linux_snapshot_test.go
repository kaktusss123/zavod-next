//go:build linux

package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
	var srcStat, dstStat unix.Stat_t
	if unix.Stat("/dev/shm", &srcStat) != nil || unix.Stat(dstDir, &dstStat) != nil || srcStat.Dev == dstStat.Dev {
		t.Skip("a separate writable filesystem is required")
	}
	srcDir, err := os.MkdirTemp("/dev/shm", "zavod-snapshot-test-")
	if err != nil {
		t.Skipf("cannot create cross-volume fixture: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(srcDir) })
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
