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
	"syscall"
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
	blobBefore := mustLstat(t, filepath.Join(regDir, testUUIDv7A+".blob"))
	metaBefore := mustLstat(t, filepath.Join(regDir, testUUIDv7A+".meta.json"))

	// Advance clock and replay with traversal filename that normalizes to the same name.
	now = now.Add(5 * time.Minute)
	if replay, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "../nested/report.txt", "text/plain", bytes.NewReader(payload)); err != nil || !equalAttachmentRef(replay, first) {
		t.Fatalf("replay = (%+v, %v), want %+v", replay, err, first)
	}
	if !os.SameFile(blobBefore, mustLstat(t, filepath.Join(regDir, testUUIDv7A+".blob"))) ||
		!os.SameFile(metaBefore, mustLstat(t, filepath.Join(regDir, testUUIDv7A+".meta.json"))) {
		t.Fatalf("idempotent replay replaced private registry files")
	}

	// Removing the public copy of a non-image upload makes GET and replay PUT fail
	// with ErrForbidden without recreating the public file or touching private records.
	publicPath := filepath.Join(sessionDir, filepath.FromSlash(first.RelativePath))
	if err := os.Remove(publicPath); err != nil {
		t.Fatalf("remove public copy: %v", err)
	}
	if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "report.txt", "text/plain", bytes.NewReader(payload)); !errors.Is(err, domain.ErrForbidden) || errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("replay after remove err = %v, want ErrForbidden", err)
	}
	if _, err := ins.GetUpload(ctx, sessionDir, testUUIDv7A); !errors.Is(err, domain.ErrForbidden) || errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetUpload after remove err = %v, want ErrForbidden", err)
	}
	mustNotExist(t, publicPath)
	if !os.SameFile(blobBefore, mustLstat(t, filepath.Join(regDir, testUUIDv7A+".blob"))) ||
		!os.SameFile(metaBefore, mustLstat(t, filepath.Join(regDir, testUUIDv7A+".meta.json"))) {
		t.Fatalf("failed replay altered private registry files")
	}
	if resolvedRef, resolvedBlob, err := ins.ResolveUpload(ctx, sessionDir, testUUIDv7A, nil); err != nil || !equalAttachmentRef(resolvedRef, first) || !bytes.Equal(resolvedBlob, payload) {
		t.Fatalf("ResolveUpload after public removal = (%+v, %q, %v), want original receipt", resolvedRef, resolvedBlob, err)
	}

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

	// Computed MIME equivalence: PNG with empty vs octet-stream client MIME.
	// Images are delivered from private bytes, so removing the public copy does not break GET/PUT.
	pngPayload := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, make([]byte, 16)...)
	pngFirst, err := ins.PutUpload(ctx, sessionDir, testUUIDv7B, "shot.png", "", bytes.NewReader(pngPayload))
	if err != nil {
		t.Fatalf("PutUpload png: %v", err)
	}
	pngPublicPath := filepath.Join(sessionDir, filepath.FromSlash(pngFirst.RelativePath))
	if err := os.Remove(pngPublicPath); err != nil {
		t.Fatalf("remove public png: %v", err)
	}
	if pngReplay, err := ins.PutUpload(ctx, sessionDir, testUUIDv7B, "shot.png", "application/octet-stream", bytes.NewReader(pngPayload)); err != nil || !equalAttachmentRef(pngReplay, pngFirst) {
		t.Fatalf("png replay = (%+v, %v), want %+v", pngReplay, err, pngFirst)
	}
	if pngGot, err := ins.GetUpload(ctx, sessionDir, testUUIDv7B); err != nil || !equalAttachmentRef(pngGot, pngFirst) {
		t.Fatalf("png GetUpload = (%+v, %v), want %+v", pngGot, err, pngFirst)
	}
	mustNotExist(t, pngPublicPath)

	// Size limit and pre-existing foreign file in uploads/ fail cleanly without leaving private blobs.
	if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7C, "huge.bin", "application/octet-stream", bytes.NewReader(bytes.Repeat([]byte("Z"), maxUpload+1))); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("oversized PutUpload err = %v, want ErrPayloadTooLarge", err)
	}
	mustNotExist(t, filepath.Join(regDir, testUUIDv7C+".blob"))

	foreignPath := filepath.Join(sessionDir, "uploads", testUUIDv7C+"-keep.txt")
	mustWriteFile(t, foreignPath, []byte("foreign-data"), 0o600)
	if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7C, "keep.txt", "text/plain", strings.NewReader("new-data")); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("PutUpload over foreign public file err = %v, want ErrConflict", err)
	}
	if got, err := os.ReadFile(foreignPath); err != nil || string(got) != "foreign-data" {
		t.Fatalf("foreign public file modified: %q, %v", got, err)
	}
	mustNotExist(t, filepath.Join(regDir, testUUIDv7C+".blob"))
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

func TestPutUploadAndGetUploadPartialAndCorruptRecords(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)
	sessionDir := mustEnsureSessionDir(t, ins, "sess-partial")
	regDir := filepath.Join(dataDir, "upload-registry", "sess-partial")
	if err := os.MkdirAll(regDir, 0o700); err != nil {
		t.Fatalf("mkdir registry: %v", err)
	}

	// 1. Partial crash leftover (.blob without .meta.json), 2. orphan .meta.json without .blob, 3. corrupt JSON meta.
	partialBlob := filepath.Join(regDir, testUUIDv7A+".blob")
	mustWriteFile(t, partialBlob, []byte("partial-bytes"), 0o400)
	if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "a.txt", "text/plain", strings.NewReader("partial-bytes")); !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), "uncertainty") || strings.Contains(err.Error(), "upload-registry") {
		t.Fatalf("PutUpload(partial blob) err = %v, want ErrConflict stating retry uncertainty without registry path", err)
	}
	if _, _, err := ins.ResolveUpload(ctx, sessionDir, testUUIDv7A, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ResolveUpload(partial blob) err = %v, want ErrForbidden", err)
	}
	if data, err := os.ReadFile(partialBlob); err != nil || string(data) != "partial-bytes" {
		t.Fatalf("partial blob altered: %q, %v", data, err)
	}

	orphanMetaPath := filepath.Join(regDir, testUUIDv7B+".meta.json")
	orphanMeta, _ := json.Marshal(domain.AttachmentRef{
		ID: testUUIDv7B, Name: "orphan.txt", RelativePath: "uploads/" + testUUIDv7B + "-orphan.txt", MimeType: "text/plain",
	})
	mustWriteFile(t, orphanMetaPath, orphanMeta, 0o600)
	if _, err := ins.PutUpload(ctx, sessionDir, testUUIDv7B, "orphan.txt", "text/plain", bytes.NewReader(nil)); !errors.Is(err, domain.ErrForbidden) || !strings.Contains(err.Error(), "uncertainty") || strings.Contains(err.Error(), "upload-registry") {
		t.Fatalf("PutUpload(orphan meta) err = %v, want ErrForbidden stating retry uncertainty without registry path", err)
	}
	mustNotExist(t, filepath.Join(regDir, testUUIDv7B+".blob"))
	mustLstat(t, orphanMetaPath)

	mustWriteFile(t, filepath.Join(regDir, testUUIDv7C+".blob"), []byte("ok"), 0o400)
	mustWriteFile(t, filepath.Join(regDir, testUUIDv7C+".meta.json"), []byte("{corrupt"), 0o600)

	for _, id := range []string{testUUIDv7A, testUUIDv7B, testUUIDv7C} {
		if _, err := ins.GetUpload(ctx, sessionDir, id); !errors.Is(err, domain.ErrForbidden) || strings.Contains(err.Error(), "upload-registry") {
			t.Fatalf("GetUpload(corrupt/partial %s) err = %v, want ErrForbidden without registry path", id, err)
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
	if err := ins.VerifyPublicUpload(ctx, sessionDirA, testUUIDv7B); !errors.Is(err, domain.ErrForbidden) || errors.Is(err, domain.ErrNotFound) || strings.Contains(err.Error(), dataDir) || strings.Contains(err.Error(), "upload-registry") {
		t.Fatalf("VerifyPublicUpload missing id err = %v, want ErrForbidden without private path", err)
	}
	if err := ins.VerifyPublicUpload(ctx, sessionDirA, "../escape"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("VerifyPublicUpload traversal id err = %v, want ErrForbidden", err)
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := ins.VerifyPublicUpload(canceledCtx, sessionDirA, testUUIDv7A); !errors.Is(err, context.Canceled) {
		t.Fatalf("VerifyPublicUpload canceled err = %v, want context.Canceled", err)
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

func TestPublicUploadVerificationNonImageAndImage(t *testing.T) {
	ctx := context.Background()
	payload := []byte("original-non-image-payload")
	tamperedSameLen := []byte("ORIGINAL-NON-IMAGE-PAYLOAX")
	if len(payload) != len(tamperedSameLen) {
		t.Fatal("test fixture length mismatch")
	}

	cases := []struct {
		name   string
		mutate func(t *testing.T, sessionDir, publicPath string)
		verify func(t *testing.T, publicPath string)
	}{
		{
			name: "same_size_replacement",
			mutate: func(t *testing.T, _, publicPath string) {
				mustWriteFile(t, publicPath, tamperedSameLen, 0o600)
			},
			verify: func(t *testing.T, publicPath string) {
				got, err := os.ReadFile(publicPath)
				if err != nil || !bytes.Equal(got, tamperedSameLen) {
					t.Fatalf("tampered public file was overwritten: got %q, err=%v", got, err)
				}
			},
		},
		{
			name: "deleted",
			mutate: func(t *testing.T, _, publicPath string) {
				if err := os.Remove(publicPath); err != nil {
					t.Fatalf("remove public copy: %v", err)
				}
			},
			verify: func(t *testing.T, publicPath string) {
				mustNotExist(t, publicPath)
			},
		},
		{
			name: "external_symlink",
			mutate: func(t *testing.T, _, publicPath string) {
				outside := filepath.Join(t.TempDir(), "clone.txt")
				mustWriteFile(t, outside, payload, 0o600)
				if err := os.Remove(publicPath); err != nil {
					t.Fatalf("remove public copy: %v", err)
				}
				if err := os.Symlink(outside, publicPath); err != nil {
					t.Fatalf("symlink external: %v", err)
				}
			},
		},
		{
			name: "internal_symlink",
			mutate: func(t *testing.T, sessionDir, publicPath string) {
				sibling := filepath.Join(sessionDir, "uploads", "sibling.txt")
				mustWriteFile(t, sibling, payload, 0o600)
				if err := os.Remove(publicPath); err != nil {
					t.Fatalf("remove public copy: %v", err)
				}
				if err := os.Symlink("sibling.txt", publicPath); err != nil {
					t.Fatalf("symlink internal: %v", err)
				}
			},
		},
		{
			name: "fifo",
			mutate: func(t *testing.T, _, publicPath string) {
				if err := os.Remove(publicPath); err != nil {
					t.Fatalf("remove public copy: %v", err)
				}
				if err := syscall.Mkfifo(publicPath, 0o600); err != nil {
					t.Fatalf("mkfifo: %v", err)
				}
			},
		},
		{
			name: "uploads_dir_symlink",
			mutate: func(t *testing.T, sessionDir, publicPath string) {
				outsideUploads := t.TempDir()
				mustWriteFile(t, filepath.Join(outsideUploads, filepath.Base(publicPath)), payload, 0o600)
				uploadsDir := filepath.Join(sessionDir, "uploads")
				if err := os.RemoveAll(uploadsDir); err != nil {
					t.Fatalf("remove uploads dir: %v", err)
				}
				if err := os.Symlink(outsideUploads, uploadsDir); err != nil {
					t.Fatalf("symlink uploads dir: %v", err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			ins := workspace.New(dataDir)
			sessionDir := mustEnsureSessionDir(t, ins, "sess-"+tc.name)

			saved, err := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "notes.txt", "text/plain", bytes.NewReader(payload))
			if err != nil {
				t.Fatalf("PutUpload: %v", err)
			}
			if err := ins.VerifyPublicUpload(ctx, sessionDir, testUUIDv7A); err != nil {
				t.Fatalf("initial VerifyPublicUpload: %v", err)
			}

			publicPath := filepath.Join(sessionDir, filepath.FromSlash(saved.RelativePath))
			tc.mutate(t, sessionDir, publicPath)

			for op, opErr := range map[string]error{
				"GetUpload": func() error { _, e := ins.GetUpload(ctx, sessionDir, testUUIDv7A); return e }(),
				"PutUpload": func() error {
					_, e := ins.PutUpload(ctx, sessionDir, testUUIDv7A, "notes.txt", "text/plain", bytes.NewReader(payload))
					return e
				}(),
				"VerifyPublicUpload": ins.VerifyPublicUpload(ctx, sessionDir, testUUIDv7A),
			} {
				if !errors.Is(opErr, domain.ErrForbidden) || errors.Is(opErr, domain.ErrNotFound) {
					t.Fatalf("%s err = %v, want ErrForbidden (not ErrNotFound)", op, opErr)
				}
				if strings.Contains(opErr.Error(), dataDir) || strings.Contains(opErr.Error(), "upload-registry") {
					t.Fatalf("%s leaked private registry path: %v", op, opErr)
				}
			}

			if tc.verify != nil {
				tc.verify(t, publicPath)
			}
			// Private ResolveUpload keeps returning the original private bytes.
			if gotRef, gotBlob, err := ins.ResolveUpload(ctx, sessionDir, testUUIDv7A, nil); err != nil || !equalAttachmentRef(gotRef, saved) || !bytes.Equal(gotBlob, payload) {
				t.Fatalf("ResolveUpload = (%+v, %q, %v), want original private record", gotRef, gotBlob, err)
			}
		})
	}

	// Private PNG survives tampering and replacement of its public copy.
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)
	sessionDir := mustEnsureSessionDir(t, ins, "sess-png")
	pngPayload := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("PRIVATE_PNG")...)
	pngSaved, err := ins.PutUpload(ctx, sessionDir, testUUIDv7B, "pic.png", "image/png", bytes.NewReader(pngPayload))
	if err != nil {
		t.Fatalf("PutUpload png: %v", err)
	}
	mustWriteFile(t, filepath.Join(sessionDir, filepath.FromSlash(pngSaved.RelativePath)), []byte("tampered"), 0o600)
	if got, err := ins.GetUpload(ctx, sessionDir, testUUIDv7B); err != nil || !equalAttachmentRef(got, pngSaved) {
		t.Fatalf("GetUpload tampered png = (%+v, %v), want %+v", got, err, pngSaved)
	}
	if err := ins.VerifyPublicUpload(ctx, sessionDir, testUUIDv7B); err != nil {
		t.Fatalf("VerifyPublicUpload tampered png: %v", err)
	}
}

func equalAttachmentRef(a, b domain.AttachmentRef) bool {
	return a.ID == b.ID && a.Name == b.Name && a.RelativePath == b.RelativePath &&
		a.MimeType == b.MimeType && a.SizeBytes == b.SizeBytes &&
		a.CreatedAt.Equal(b.CreatedAt) && bytes.Equal(a.Data, b.Data)
}
