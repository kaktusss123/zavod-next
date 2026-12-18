package workspace_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

const (
	testUUIDv7A = "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f8a9b"
	testUUIDv7B = "0195a3b0-7c1e-7001-9abc-def012345678"
	testUUIDv7C = "0195a3b0-7c1f-7002-8123-456789abcdef"
)

func mustEnsureSessionDir(t *testing.T, ins *workspace.Inspector, sessionID string) string {
	t.Helper()
	dir, err := ins.EnsureSessionDir(sessionID)
	if err != nil {
		t.Fatalf("EnsureSessionDir(%s): %v", sessionID, err)
	}
	return dir
}

func mustLstat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat(%q): %v", path, err)
	}
	return info
}

func mustWriteFile(t *testing.T, path string, data []byte, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, perm); err != nil {
		t.Fatalf("WriteFile(%q): %v", path, err)
	}
}

func mustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %q not to exist, got err=%v", path, err)
	}
}

func equalAttachmentRef(a, b domain.AttachmentRef) bool {
	return a.ID == b.ID &&
		a.Name == b.Name &&
		a.RelativePath == b.RelativePath &&
		a.MimeType == b.MimeType &&
		a.SizeBytes == b.SizeBytes &&
		a.CreatedAt.Equal(b.CreatedAt)
}

func TestPutUploadIdempotentReplayAndConflict(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	const maxUpload = 1024
	ins := workspace.New(dataDir, workspace.WithMaxUploadBytes(maxUpload), workspace.WithClock(func() time.Time { return now }))
	sessionDir := mustEnsureSessionDir(t, ins, "sess-put-1")

	payload := []byte("deterministic upload payload")
	first, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "report.txt", "text/plain", bytes.NewReader(payload))
	if err != nil || first.ID != testUUIDv7A || first.Name != "report.txt" || first.MimeType != "text/plain" || first.SizeBytes != int64(len(payload)) {
		t.Fatalf("first PutUpload = (%+v, %v)", first, err)
	}

	regDir := filepath.Join(dataDir, "upload-registry", "sess-put-1")
	uploadPath := filepath.Join(sessionDir, filepath.FromSlash(first.RelativePath))
	fileBefore := mustLstat(t, uploadPath)
	metaBefore := mustLstat(t, filepath.Join(regDir, testUUIDv7A+".meta.json"))

	// Advance clock and replay with traversal filename that normalizes to the same name.
	now = now.Add(5 * time.Minute)
	if replay, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "../nested/report.txt", "text/plain", bytes.NewReader(payload)); err != nil || !equalAttachmentRef(replay, first) {
		t.Fatalf("replay = (%+v, %v), want %+v", replay, err, first)
	}
	if !os.SameFile(fileBefore, mustLstat(t, uploadPath)) ||
		!os.SameFile(metaBefore, mustLstat(t, filepath.Join(regDir, testUUIDv7A+".meta.json"))) {
		t.Fatalf("idempotent replay replaced stored files")
	}

	// Conflicting name, mime, or payload bytes return ErrConflict.
	for _, tc := range []struct {
		name, filename, mime string
		body                 []byte
	}{
		{"different name", "other.txt", "text/plain", payload},
		{"different mime", "report.txt", "application/json", payload},
		{"different bytes same len", "report.txt", "text/plain", []byte("deterministic upload payloaX")},
		{"shorter body", "report.txt", "text/plain", payload[:5]},
		{"longer body", "report.txt", "text/plain", append(append([]byte(nil), payload...), '!')},
	} {
		if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, tc.filename, tc.mime, bytes.NewReader(tc.body)); !errors.Is(err, domain.ErrConflict) {
			t.Errorf("conflict case %q: err = %v, want ErrConflict", tc.name, err)
		}
	}

	// Removing the stored upload file makes GET, replay PUT, and ResolveUpload fail with ErrForbidden.
	if err := os.Remove(uploadPath); err != nil {
		t.Fatalf("remove upload file: %v", err)
	}
	if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "report.txt", "text/plain", bytes.NewReader(payload)); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("replay after remove err = %v, want ErrForbidden", err)
	}
	if _, err := ins.GetUpload(ctx, sessionDir, testUUIDv7A); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("GetUpload after remove err = %v, want ErrForbidden", err)
	}
	if _, _, err := ins.ResolveUpload(ctx, sessionDir, testUUIDv7A, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ResolveUpload after remove err = %v, want ErrForbidden", err)
	}
	mustNotExist(t, uploadPath)

	// Computed MIME equivalence: PNG with empty vs octet-stream client MIME.
	pngPayload := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, make([]byte, 16)...)
	pngFirst, err := ins.PutUpload(ctx, sessionDir, testUUIDv7B, "shot.png", "", bytes.NewReader(pngPayload))
	if err != nil {
		t.Fatalf("PutUpload png: %v", err)
	}
	if pngReplay, err := ins.PutUpload(ctx, sessionDir, testUUIDv7B, "shot.png", "application/octet-stream", bytes.NewReader(pngPayload)); err != nil || !equalAttachmentRef(pngReplay, pngFirst) {
		t.Fatalf("png replay = (%+v, %v), want %+v", pngReplay, err, pngFirst)
	}
	if pngGot, err := ins.GetUpload(ctx, sessionDir, testUUIDv7B); err != nil || !equalAttachmentRef(pngGot, pngFirst) {
		t.Fatalf("png GetUpload = (%+v, %v), want %+v", pngGot, err, pngFirst)
	}

	// Size limit and pre-existing foreign file in uploads/ fail cleanly without leaving metadata.
	if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7C, "huge.bin", "application/octet-stream", bytes.NewReader(bytes.Repeat([]byte("Z"), maxUpload+1))); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("oversized PutUpload err = %v, want ErrPayloadTooLarge", err)
	}
	mustNotExist(t, filepath.Join(regDir, testUUIDv7C+".meta.json"))

	foreignPath := filepath.Join(sessionDir, "uploads", testUUIDv7C+"-keep.txt")
	mustWriteFile(t, foreignPath, []byte("foreign-data"), 0o600)
	if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7C, "keep.txt", "text/plain", strings.NewReader("new-data")); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("PutUpload over foreign file err = %v, want ErrConflict", err)
	}
	if got, err := os.ReadFile(foreignPath); err != nil || string(got) != "foreign-data" {
		t.Fatalf("foreign file modified: %q, %v", got, err)
	}
	mustNotExist(t, filepath.Join(regDir, testUUIDv7C+".meta.json"))
}

func TestPutUploadConcurrencySameKey(t *testing.T) {
	ctx := context.Background()
	ins := workspace.New(t.TempDir())
	sessionDir := mustEnsureSessionDir(t, ins, "sess-concurrent")

	const workers = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var successes []domain.AttachmentRef
	var conflicts int
	var otherErrs []error
	for n := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			ref, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, fmt.Sprintf("file-%d.txt", idx), "text/plain", strings.NewReader(fmt.Sprintf("payload-%d", idx)))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				successes = append(successes, ref)
			case errors.Is(err, domain.ErrConflict):
				conflicts++
			default:
				otherErrs = append(otherErrs, err)
			}
		}(n)
	}
	close(start)
	wg.Wait()

	if len(otherErrs) != 0 || len(successes) != 1 || conflicts != workers-1 {
		t.Fatalf("successes=%d conflicts=%d otherErrs=%v", len(successes), conflicts, otherErrs)
	}
	winner := successes[0]
	entries, err := os.ReadDir(filepath.Join(sessionDir, "uploads"))
	if err != nil || len(entries) != 1 || entries[0].Name() != winner.ID+"-"+winner.Name {
		t.Fatalf("uploads entries = %d, err = %v; want single winner", len(entries), err)
	}
	if got, err := ins.GetUpload(ctx, sessionDir, testUUIDv7A); err != nil || !equalAttachmentRef(got, winner) {
		t.Fatalf("GetUpload after race = (%+v, %v), want %+v", got, err, winner)
	}
}

func TestPutUploadAndGetUploadCorruptRecords(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)
	sessionDir := mustEnsureSessionDir(t, ins, "sess-partial")
	regDir := filepath.Join(dataDir, "upload-registry", "sess-partial")
	if err := os.MkdirAll(regDir, 0o700); err != nil {
		t.Fatalf("mkdir registry: %v", err)
	}

	// Orphan .meta.json without stored file, and corrupt JSON meta.
	orphanMetaPath := filepath.Join(regDir, testUUIDv7B+".meta.json")
	orphanMeta, _ := json.Marshal(domain.AttachmentRef{
		ID: testUUIDv7B, Name: "orphan.txt", RelativePath: "uploads/" + testUUIDv7B + "-orphan.txt", MimeType: "text/plain",
	})
	mustWriteFile(t, orphanMetaPath, orphanMeta, 0o600)
	mustWriteFile(t, filepath.Join(regDir, testUUIDv7C+".meta.json"), []byte("{corrupt"), 0o600)

	for _, id := range []string{testUUIDv7B, testUUIDv7C} {
		if _, err := ins.GetUpload(ctx, sessionDir, id); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("GetUpload(corrupt/orphan %s) err = %v, want ErrForbidden", id, err)
		}
		if _, _, err := ins.ResolveUpload(ctx, sessionDir, id, nil); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("ResolveUpload(corrupt/orphan %s) err = %v, want ErrForbidden", id, err)
		}
	}
}

func TestGetUploadReadOnlyAbsenceScopeAndDangerousIDs(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)
	sessionDirA := mustEnsureSessionDir(t, ins, "sess-get-a")
	sessionDirB := mustEnsureSessionDir(t, ins, "sess-get-b")

	// Missing upload before registry exists returns ErrNotFound without creating dirs.
	regBase := filepath.Join(dataDir, "upload-registry")
	if _, err := ins.GetUpload(ctx, sessionDirA, testUUIDv7A); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetUpload(no registry) err = %v, want ErrNotFound", err)
	}
	mustNotExist(t, regBase)

	saved, err := ins.PutUpload(ctx, sessionDirA, testUUIDv7A, "note.txt", "text/plain", strings.NewReader("secret"))
	if err != nil {
		t.Fatalf("PutUpload: %v", err)
	}
	if got, err := ins.GetUpload(ctx, sessionDirA, testUUIDv7A); err != nil || !equalAttachmentRef(got, saved) || got.Data != nil {
		t.Fatalf("GetUpload A = (%+v, %v), want %+v with nil Data", got, err, saved)
	}
	for _, tc := range []struct{ dir, id string }{{sessionDirA, testUUIDv7B}, {sessionDirB, testUUIDv7A}} {
		if _, err := ins.GetUpload(ctx, tc.dir, tc.id); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("GetUpload(%q, %q) err = %v, want ErrNotFound", tc.dir, tc.id, err)
		}
	}
	mustNotExist(t, filepath.Join(regBase, "sess-get-b"))
	if _, _, err := ins.ResolveUpload(ctx, sessionDirA, testUUIDv7B, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ResolveUpload missing id err = %v, want ErrForbidden", err)
	}

	for _, bad := range []string{
		"", " ", "0195A3B0-7C1D-7E2F-8A3B-4C5D6E7F8A9B", "0195a3b07c1d7e2f8a3b4c5d6e7f8a9b",
		"urn:uuid:" + testUUIDv7A, "{" + testUUIDv7A + "}", "..", "../sess-get-a/" + testUUIDv7A,
		"a/b", `a\b`, "bad\x00id", "not-a-uuid",
	} {
		if _, err := ins.PutUpload(ctx, sessionDirA, bad, "x.txt", "text/plain", strings.NewReader("x")); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("PutUpload(id=%q) err = %v, want ErrBadRequest", bad, err)
		}
		if _, err := ins.GetUpload(ctx, sessionDirA, bad); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("GetUpload(id=%q) err = %v, want ErrBadRequest", bad, err)
		}
	}

	// Symlinked registry and outside sessionDir are closed denials, never ErrNotFound.
	if err := os.Symlink(t.TempDir(), filepath.Join(regBase, "sess-get-b")); err != nil {
		t.Fatalf("symlink registry B: %v", err)
	}
	outsideSess := t.TempDir()
	for _, dir := range []string{sessionDirB, outsideSess} {
		if _, err := ins.GetUpload(ctx, dir, testUUIDv7A); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("GetUpload(%q) err = %v, want ErrForbidden", dir, err)
		}
	}
	if _, err := ins.PutUpload(ctx, outsideSess, testUUIDv7A, "x.txt", "text/plain", strings.NewReader("x")); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("PutUpload(outside sessionDir) err = %v, want ErrForbidden", err)
	}
}

func TestUploadAcceptsMetaJSONFilenameAndRejectsTampering(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)
	sessionDir, err := ins.EnsureSessionDir("sess-meta-upload")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	payload := []byte(`{"status":"ok","items":[1,2,3]}`)
	metaRef, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "report.meta.json", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("PutUpload(report.meta.json): %v", err)
	}
	plainRef, err := ins.PutUpload(ctx, sessionDir, testUUIDv7B, "report.json", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("PutUpload(report.json): %v", err)
	}
	if !strings.HasSuffix(metaRef.RelativePath, "-report.meta.json") {
		t.Fatalf("unexpected relativePath for .meta.json upload: %q", metaRef.RelativePath)
	}
	if !domain.IsSafeUploadRelativePath(metaRef.RelativePath) || !domain.IsSafeUploadRelativePath(plainRef.RelativePath) {
		t.Fatalf("expected both relative paths to be valid: %q %q", metaRef.RelativePath, plainRef.RelativePath)
	}

	resolved, _, err := ins.ResolveUpload(ctx, sessionDir, metaRef.ID, func(ref domain.AttachmentRef) (bool, error) {
		return false, nil
	})
	if err != nil || resolved.RelativePath != metaRef.RelativePath {
		t.Fatalf("ResolveUpload(report.meta.json) = (%+v, %v)", resolved, err)
	}

	// Tampering with the public copy must still fail verification.
	publicPath := filepath.Join(sessionDir, filepath.FromSlash(metaRef.RelativePath))
	if err := os.WriteFile(publicPath, []byte(`{"status":"tampered"}`), 0o600); err != nil {
		t.Fatalf("tamper public copy: %v", err)
	}
	if _, _, err := ins.ResolveUpload(ctx, sessionDir, metaRef.ID, func(ref domain.AttachmentRef) (bool, error) {
		return false, nil
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("tampered report.meta.json err = %v, want ErrForbidden", err)
	}

	// Unknown IDs and traversal attempts remain rejected.
	for _, badID := range []string{testUUIDv7C, "../" + metaRef.ID, metaRef.ID + ".meta.json"} {
		if _, _, err := ins.ResolveUpload(ctx, sessionDir, badID, nil); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("ResolveUpload(%q) err = %v, want ErrForbidden", badID, err)
		}
	}
}

func TestPutUploadInlineImageLimit(t *testing.T) {
	ctx := context.Background()
	ins := workspace.New(t.TempDir())
	sessionDir := mustEnsureSessionDir(t, ins, "sess-image-limit")

	makePNG := func(size int) []byte {
		buf := make([]byte, size)
		copy(buf, "\x89PNG\r\n\x1a\n")
		return buf
	}

	// Images above the legacy 3 MB limit (4 MiB) and right at 10 MiB succeed.
	ref4MiB, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "retina.png", "image/png", bytes.NewReader(makePNG(4<<20)))
	if err != nil || ref4MiB.SizeBytes != 4<<20 || ref4MiB.MimeType != "image/png" {
		t.Fatalf("PutUpload 4 MiB PNG = (%+v, %v)", ref4MiB, err)
	}
	ref10MiB, err := ins.PutUpload(ctx, sessionDir, testUUIDv7B, "exact.png", "image/png", bytes.NewReader(makePNG(domain.MaxInlineImageBytes)))
	if err != nil || ref10MiB.SizeBytes != domain.MaxInlineImageBytes {
		t.Fatalf("PutUpload 10 MiB PNG = (%+v, %v)", ref10MiB, err)
	}

	// Single image above 10 MiB fails with ErrPayloadTooLarge.
	if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7C, "huge.png", "image/png", bytes.NewReader(makePNG(domain.MaxInlineImageBytes+1))); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("PutUpload >10 MiB PNG err = %v, want ErrPayloadTooLarge", err)
	}
}
