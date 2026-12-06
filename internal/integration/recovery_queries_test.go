package integration_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestEngineRecoveryQueriesAndUploadsWithRealStoreAndWorkspace(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "zavod.sqlite"), store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	dataDir := t.TempDir()
	ws := workspace.New(dataDir)
	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     ws,
		Drivers:       map[string]domain.HarnessDriver{"codex": newScriptedDriver("codex")},
		ProcessKiller: &recordingKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	if _, err := eng.LookupCreateReceipt(ctx, ""); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("LookupCreateReceipt(empty) err = %v, want ErrBadRequest", err)
	}
	if _, err := eng.LookupInputReceipt(ctx, "s", ""); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("LookupInputReceipt(empty) err = %v, want ErrBadRequest", err)
	}

	projectsRoot := t.TempDir()
	repoA := filepath.Join(projectsRoot, "a")
	repoB := filepath.Join(projectsRoot, "b")
	for _, dir := range []string{repoA, repoB} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	canonA, err := filepath.EvalSymlinks(repoA)
	if err != nil {
		t.Fatalf("EvalSymlinks(a): %v", err)
	}
	canonB, err := filepath.EvalSymlinks(repoB)
	if err != nil {
		t.Fatalf("EvalSymlinks(b): %v", err)
	}

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:    "create-cmd-1",
		Title:        "Recovery",
		Harness:      "codex",
		ProjectPaths: []string{repoB, repoA},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if gotSID, err := eng.LookupCreateReceipt(ctx, "create-cmd-1"); err != nil || gotSID != created.Session.ID {
		t.Fatalf("LookupCreateReceipt = %q, %v; want %q", gotSID, err, created.Session.ID)
	}

	submitRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: created.Session.ID,
		CommandID: "input-cmd-1",
		Mode:      domain.InputModeSend,
		Text:      "hello",
	})
	if err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	receipt, err := eng.LookupInputReceipt(ctx, created.Session.ID, "input-cmd-1")
	if err != nil || receipt.SessionID != created.Session.ID ||
		receipt.DeliveryAttemptID != submitRes.DeliveryAttemptID ||
		receipt.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("LookupInputReceipt = %+v, %v; want delivered attempt %s", receipt, err, submitRes.DeliveryAttemptID)
	}

	wantPaths := []string{canonA, canonB}
	slices.Sort(wantPaths)
	if paths, err := eng.ListProjectPaths(ctx); err != nil || !slices.Equal(paths, wantPaths) {
		t.Fatalf("ListProjectPaths = %v, %v; want %v", paths, err, wantPaths)
	}

	equalRef := func(a, b domain.AttachmentRef) bool {
		return a.ID == b.ID &&
			a.Name == b.Name &&
			a.RelativePath == b.RelativePath &&
			a.MimeType == b.MimeType &&
			a.SizeBytes == b.SizeBytes &&
			a.CreatedAt.Equal(b.CreatedAt) &&
			bytes.Equal(a.Data, b.Data)
	}

	const attID = "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f8a9b"
	if _, err := eng.PutUpload(ctx, "", attID, "a.txt", "text/plain", bytes.NewReader([]byte("x"))); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("PutUpload(empty session) err = %v, want ErrBadRequest", err)
	}
	if _, err := eng.GetUpload(ctx, created.Session.ID, ""); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("GetUpload(empty id) err = %v, want ErrBadRequest", err)
	}
	if _, err := eng.GetUpload(ctx, "missing-sess", attID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetUpload(missing session) err = %v, want ErrNotFound", err)
	}
	if _, err := eng.GetUpload(ctx, created.Session.ID, attID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetUpload(before put) err = %v, want ErrNotFound", err)
	}
	if _, err := os.Lstat(filepath.Join(dataDir, "upload-registry")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("GetUpload created upload-registry dir: %v", err)
	}

	ref, err := eng.PutUpload(ctx, created.Session.ID, attID, "doc.txt", "text/plain", bytes.NewReader([]byte("hello")))
	if err != nil {
		t.Fatalf("PutUpload: %v", err)
	}
	if replay, err := eng.PutUpload(ctx, created.Session.ID, attID, "doc.txt", "text/plain", bytes.NewReader([]byte("hello"))); err != nil || !equalRef(replay, ref) {
		t.Fatalf("PutUpload replay = %+v, %v; want %+v", replay, err, ref)
	}
	if _, err := eng.PutUpload(ctx, created.Session.ID, attID, "doc.txt", "text/plain", bytes.NewReader([]byte("other"))); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("PutUpload conflict err = %v, want ErrConflict", err)
	}
	if got, err := eng.GetUpload(ctx, created.Session.ID, attID); err != nil || !equalRef(got, ref) {
		t.Fatalf("GetUpload = %+v, %v; want %+v", got, err, ref)
	}

	// Historical session without WorkspaceDir: PutUpload fails explicitly and GetUpload returns
	// ErrNotFound without creating directories, while legacy SaveUpload ensures the session dir.
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "legacy-empty-dir",
		Title:     "Legacy",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("store.CreateSession(legacy): %v", err)
	}
	if _, err := eng.PutUpload(ctx, "legacy-empty-dir", attID, "a.txt", "text/plain", bytes.NewReader([]byte("x"))); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("PutUpload(empty WorkspaceDir) err = %v, want ErrForbidden", err)
	}
	if _, err := eng.GetUpload(ctx, "legacy-empty-dir", attID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetUpload(empty WorkspaceDir) err = %v, want ErrNotFound", err)
	}
	legacySessionDir := filepath.Join(dataDir, "sessions", "legacy-empty-dir")
	if _, err := os.Lstat(legacySessionDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("PutUpload/GetUpload unexpectedly created legacy session dir: %v", err)
	}

	saved, err := eng.SaveUpload(ctx, "legacy-empty-dir", "a.txt", "text/plain", bytes.NewReader([]byte("x")))
	if err != nil {
		t.Fatalf("SaveUpload(empty WorkspaceDir): %v", err)
	}
	if saved.Name != "a.txt" || saved.SizeBytes != 1 {
		t.Fatalf("SaveUpload(empty WorkspaceDir) = %+v, want a.txt (1 byte)", saved)
	}
	if _, err := os.Stat(legacySessionDir); err != nil {
		t.Fatalf("SaveUpload(empty WorkspaceDir) did not ensure session dir: %v", err)
	}
}
