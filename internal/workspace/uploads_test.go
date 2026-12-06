package workspace_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

func TestPutUploadIdempotentReplayAndConflict(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	const maxUpload = 1024
	ins := workspace.New(
		dataDir,
		workspace.WithMaxUploadBytes(maxUpload),
		workspace.WithClock(func() time.Time { return now }),
	)

	sessionDir, err := ins.EnsureSessionDir("sess-put-1")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	payload := []byte("deterministic upload payload")
	first, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "report.txt", "text/plain", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("first PutUpload: %v", err)
	}
	if first.ID != testUUIDv7A || first.Name != "report.txt" || first.MimeType != "text/plain" || first.SizeBytes != int64(len(payload)) {
		t.Fatalf("unexpected first AttachmentRef: %+v", first)
	}

	regDir := filepath.Join(dataDir, "upload-registry", "sess-put-1")
	blobStatBefore, err := os.Lstat(filepath.Join(regDir, testUUIDv7A+".blob"))
	if err != nil {
		t.Fatalf("lstat blob: %v", err)
	}
	metaStatBefore, err := os.Lstat(filepath.Join(regDir, testUUIDv7A+".meta.json"))
	if err != nil {
		t.Fatalf("lstat meta: %v", err)
	}

	// Advance clock and replay with raw traversal filename that normalizes to the same name.
	now = now.Add(5 * time.Minute)
	replay, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "../nested/report.txt", "text/plain", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("idempotent replay PutUpload: %v", err)
	}
	if !equalAttachmentRef(replay, first) {
		t.Fatalf("replay ref = %+v, want original %+v", replay, first)
	}

	blobStatAfter, err := os.Lstat(filepath.Join(regDir, testUUIDv7A+".blob"))
	if err != nil {
		t.Fatalf("lstat blob after replay: %v", err)
	}
	metaStatAfter, err := os.Lstat(filepath.Join(regDir, testUUIDv7A+".meta.json"))
	if err != nil {
		t.Fatalf("lstat meta after replay: %v", err)
	}
	if !os.SameFile(blobStatBefore, blobStatAfter) || !os.SameFile(metaStatBefore, metaStatAfter) {
		t.Fatalf("idempotent replay replaced private registry files")
	}

	// Tampering or removing the public copy must not affect idempotent replay or GetUpload.
	publicPath := filepath.Join(sessionDir, filepath.FromSlash(first.RelativePath))
	if err := os.Remove(publicPath); err != nil {
		t.Fatalf("remove public copy: %v", err)
	}
	replayAfterRemove, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "report.txt", "text/plain", bytes.NewReader(payload))
	if err != nil || !equalAttachmentRef(replayAfterRemove, first) {
		t.Fatalf("replay after public remove = %+v, %v; want %+v", replayAfterRemove, err, first)
	}
	if _, err := os.Lstat(publicPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("idempotent replay unexpectedly recreated public file: %v", err)
	}

	// Conflicts: different name, different MIME, different bytes (same len, shorter, longer).
	conflictCases := []struct {
		name     string
		filename string
		mime     string
		body     []byte
	}{
		{"different name", "other.txt", "text/plain", payload},
		{"different mime", "report.txt", "application/json", payload},
		{"different bytes same len", "report.txt", "text/plain", []byte("deterministic upload payloaX")},
		{"shorter body", "report.txt", "text/plain", payload[:5]},
		{"longer body", "report.txt", "text/plain", append(append([]byte(nil), payload...), '!')},
	}
	for _, tc := range conflictCases {
		if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, tc.filename, tc.mime, bytes.NewReader(tc.body)); !errors.Is(err, domain.ErrConflict) {
			t.Errorf("conflict case %q: err = %v, want ErrConflict", tc.name, err)
		}
	}

	// Computed MIME equivalence: real PNG with empty vs octet-stream client MIME.
	pngPayload := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, make([]byte, 16)...)
	pngFirst, err := ins.PutUpload(ctx, sessionDir, testUUIDv7B, "shot.png", "", bytes.NewReader(pngPayload))
	if err != nil {
		t.Fatalf("PutUpload png: %v", err)
	}
	pngReplay, err := ins.PutUpload(ctx, sessionDir, testUUIDv7B, "shot.png", "application/octet-stream", bytes.NewReader(pngPayload))
	if err != nil || !equalAttachmentRef(pngReplay, pngFirst) {
		t.Fatalf("png replay = %+v, %v; want %+v", pngReplay, err, pngFirst)
	}

	// Size limit enforcement on fresh PutUpload leaves no partial files.
	oversized := bytes.Repeat([]byte("Z"), maxUpload+1)
	if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7C, "huge.bin", "application/octet-stream", bytes.NewReader(oversized)); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("oversized PutUpload err = %v, want ErrPayloadTooLarge", err)
	}
	if _, err := os.Lstat(filepath.Join(regDir, testUUIDv7C+".blob")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversized PutUpload left private blob behind: %v", err)
	}

	// Pre-existing foreign file in uploads/ must not be overwritten or deleted on collision.
	foreignPath := filepath.Join(sessionDir, "uploads", testUUIDv7C+"-keep.txt")
	if err := os.WriteFile(foreignPath, []byte("foreign-data"), 0o600); err != nil {
		t.Fatalf("write foreign upload: %v", err)
	}
	if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7C, "keep.txt", "text/plain", bytes.NewReader([]byte("new-data"))); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("PutUpload over foreign public file err = %v, want ErrConflict", err)
	}
	gotForeign, err := os.ReadFile(foreignPath)
	if err != nil || string(gotForeign) != "foreign-data" {
		t.Fatalf("foreign public file was modified or deleted: %q, %v", gotForeign, err)
	}
	if _, err := os.Lstat(filepath.Join(regDir, testUUIDv7C+".blob")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed PutUpload left private blob behind: %v", err)
	}
}

func TestPutUploadConcurrencySameKey(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)

	sessionDir, err := ins.EnsureSessionDir("sess-concurrent")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	// Different names and payloads racing on the exact same key: exactly one wins,
	// all others fail with ErrConflict, and no duplicate files are created.
	const workers = 8
	start := make(chan struct{})
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		successes []domain.AttachmentRef
		conflicts int
		otherErrs []error
	)
	for n := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			name := fmt.Sprintf("file-%d.txt", idx)
			body := fmt.Sprintf("payload-from-worker-%d", idx)
			ref, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, name, "text/plain", bytes.NewReader([]byte(body)))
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

	if len(otherErrs) != 0 {
		t.Fatalf("unexpected concurrent errors: %v", otherErrs)
	}
	if len(successes) != 1 || conflicts != workers-1 {
		t.Fatalf("successes=%d conflicts=%d, want 1 and %d", len(successes), conflicts, workers-1)
	}

	winner := successes[0]
	uploadEntries, err := os.ReadDir(filepath.Join(sessionDir, "uploads"))
	if err != nil {
		t.Fatalf("readdir uploads: %v", err)
	}
	if len(uploadEntries) != 1 || uploadEntries[0].Name() != winner.ID+"-"+winner.Name {
		t.Fatalf("expected single winner file in uploads, got %d entries", len(uploadEntries))
	}

	gotRef, err := ins.GetUpload(ctx, sessionDir, testUUIDv7A)
	if err != nil {
		t.Fatalf("GetUpload after race: %v", err)
	}
	if !equalAttachmentRef(gotRef, winner) {
		t.Fatalf("GetUpload = %+v, want winner %+v", gotRef, winner)
	}
}

func TestPutUploadAndGetUploadPartialAndCorruptRecords(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)

	sessionDir, err := ins.EnsureSessionDir("sess-partial")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}
	regDir := filepath.Join(dataDir, "upload-registry", "sess-partial")
	if err := os.MkdirAll(regDir, 0o700); err != nil {
		t.Fatalf("mkdir registry: %v", err)
	}

	// 1. Partial crash leftover: .blob exists without .meta.json.
	partialBlobPath := filepath.Join(regDir, testUUIDv7A+".blob")
	if err := os.WriteFile(partialBlobPath, []byte("partial-bytes"), 0o400); err != nil {
		t.Fatalf("write partial blob: %v", err)
	}
	if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "a.txt", "text/plain", bytes.NewReader([]byte("partial-bytes"))); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("PutUpload over partial blob err = %v, want ErrConflict", err)
	}
	if _, err := ins.GetUpload(ctx, sessionDir, testUUIDv7A); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("GetUpload over partial blob err = %v, want ErrForbidden", err)
	}
	if _, _, err := ins.ResolveUpload(ctx, sessionDir, testUUIDv7A, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ResolveUpload over partial blob err = %v, want ErrForbidden", err)
	}
	if data, err := os.ReadFile(partialBlobPath); err != nil || string(data) != "partial-bytes" {
		t.Fatalf("partial blob was modified or removed: %q, %v", data, err)
	}

	// 2. Corrupt orphan .meta.json without .blob (including SizeBytes: 0 must not create a transient zero-byte .blob).
	orphanMetaPath := filepath.Join(regDir, testUUIDv7B+".meta.json")
	orphanMeta, _ := json.Marshal(domain.AttachmentRef{
		ID:           testUUIDv7B,
		Name:         "orphan.txt",
		RelativePath: "uploads/" + testUUIDv7B + "-orphan.txt",
		MimeType:     "text/plain",
		SizeBytes:    0,
	})
	if err := os.WriteFile(orphanMetaPath, orphanMeta, 0o600); err != nil {
		t.Fatalf("write orphan meta: %v", err)
	}
	if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7B, "orphan.txt", "text/plain", bytes.NewReader(nil)); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("PutUpload over orphan meta err = %v, want ErrForbidden", err)
	}
	if _, err := os.Lstat(filepath.Join(regDir, testUUIDv7B+".blob")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("PutUpload over orphan meta created blob: %v", err)
	}
	if _, err := ins.GetUpload(ctx, sessionDir, testUUIDv7B); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("GetUpload over orphan meta err = %v, want ErrForbidden", err)
	}
	if _, err := os.Lstat(orphanMetaPath); err != nil {
		t.Fatalf("orphan meta was removed: %v", err)
	}

	// 3. Corrupt JSON metadata with existing .blob.
	if err := os.WriteFile(filepath.Join(regDir, testUUIDv7C+".blob"), []byte("ok"), 0o400); err != nil {
		t.Fatalf("write blob C: %v", err)
	}
	if err := os.WriteFile(filepath.Join(regDir, testUUIDv7C+".meta.json"), []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("write corrupt meta C: %v", err)
	}
	if _, err := ins.GetUpload(ctx, sessionDir, testUUIDv7C); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("GetUpload over corrupt meta err = %v, want ErrForbidden", err)
	}
}

func TestGetUploadReadOnlyAbsenceScopeAndDangerousIDs(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)

	sessionDirA, err := ins.EnsureSessionDir("sess-get-a")
	if err != nil {
		t.Fatalf("EnsureSessionDir A: %v", err)
	}
	sessionDirB, err := ins.EnsureSessionDir("sess-get-b")
	if err != nil {
		t.Fatalf("EnsureSessionDir B: %v", err)
	}

	// Missing upload before any registry dir exists returns ErrNotFound and creates NO dirs.
	regBase := filepath.Join(dataDir, "upload-registry")
	if _, err := ins.GetUpload(ctx, sessionDirA, testUUIDv7A); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetUpload(no registry yet) err = %v, want ErrNotFound", err)
	}
	if _, err := os.Lstat(regBase); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("GetUpload created upload-registry dir: %v", err)
	}

	// Put upload in session A, then verify GetUpload in A succeeds and B returns ErrNotFound without mkdir.
	saved, err := ins.PutUpload(ctx, sessionDirA, testUUIDv7A, "note.txt", "text/plain", bytes.NewReader([]byte("secret")))
	if err != nil {
		t.Fatalf("PutUpload: %v", err)
	}
	got, err := ins.GetUpload(ctx, sessionDirA, testUUIDv7A)
	if err != nil {
		t.Fatalf("GetUpload A: %v", err)
	}
	if !equalAttachmentRef(got, saved) || got.Data != nil {
		t.Fatalf("GetUpload A = %+v (data len=%d), want %+v with nil Data", got, len(got.Data), saved)
	}
	if _, err := ins.GetUpload(ctx, sessionDirA, testUUIDv7B); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetUpload A missing id err = %v, want ErrNotFound", err)
	}
	if _, err := ins.GetUpload(ctx, sessionDirB, testUUIDv7A); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetUpload B cross-session err = %v, want ErrNotFound", err)
	}
	if _, err := os.Lstat(filepath.Join(regBase, "sess-get-b")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("GetUpload B created session registry dir: %v", err)
	}

	// ResolveUpload keeps returning ErrForbidden for missing IDs.
	if _, _, err := ins.ResolveUpload(ctx, sessionDirA, testUUIDv7B, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ResolveUpload missing id err = %v, want ErrForbidden", err)
	}

	// Dangerous and non-canonical IDs are rejected with ErrBadRequest.
	badIDs := []string{
		"",
		" ",
		"0195A3B0-7C1D-7E2F-8A3B-4C5D6E7F8A9B", // uppercase
		"0195a3b07c1d7e2f8a3b4c5d6e7f8a9b",     // missing hyphens
		"urn:uuid:" + testUUIDv7A,
		"{" + testUUIDv7A + "}",
		"..",
		"../sess-get-a/" + testUUIDv7A,
		"a/b",
		`a\b`,
		"bad\x00id",
		"not-a-uuid",
	}
	for _, bad := range badIDs {
		if _, err := ins.PutUpload(ctx, sessionDirA, bad, "x.txt", "text/plain", bytes.NewReader([]byte("x"))); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("PutUpload(id=%q) err = %v, want ErrBadRequest", bad, err)
		}
		if _, err := ins.GetUpload(ctx, sessionDirA, bad); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("GetUpload(id=%q) err = %v, want ErrBadRequest", bad, err)
		}
	}

	// Symlinked session upload registry is a closed denial, never ErrNotFound.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(regBase, "sess-get-b")); err != nil {
		t.Fatalf("symlink registry B: %v", err)
	}
	if _, err := ins.GetUpload(ctx, sessionDirB, testUUIDv7A); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("GetUpload with symlinked registry err = %v, want ErrForbidden", err)
	}

	// Outside sessionDir is rejected with ErrForbidden.
	outsideSess := t.TempDir()
	if _, err := ins.GetUpload(ctx, outsideSess, testUUIDv7A); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("GetUpload outside sessionDir err = %v, want ErrForbidden", err)
	}
	if _, err := ins.PutUpload(ctx, outsideSess, testUUIDv7A, "x.txt", "text/plain", bytes.NewReader([]byte("x"))); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("PutUpload outside sessionDir err = %v, want ErrForbidden", err)
	}
}

func equalAttachmentRef(a, b domain.AttachmentRef) bool {
	return a.ID == b.ID &&
		a.Name == b.Name &&
		a.RelativePath == b.RelativePath &&
		a.MimeType == b.MimeType &&
		a.SizeBytes == b.SizeBytes &&
		a.CreatedAt.Equal(b.CreatedAt) &&
		bytes.Equal(a.Data, b.Data)
}
