package integration_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestEngineRecoveryQueriesAndUploadsWithRealStoreAndWorkspace(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "zavod.sqlite"), store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	dataDir := t.TempDir()
	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     workspace.New(dataDir),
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

	projectsRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	repoA, repoB := filepath.Join(projectsRoot, "a"), filepath.Join(projectsRoot, "b")
	for _, dir := range []string{repoA, repoB} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-cmd-1", Title: "Recovery", Harness: "codex", ProjectPaths: []string{repoB, repoA},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if gotSID, err := eng.LookupCreateReceipt(ctx, "create-cmd-1"); err != nil || gotSID != created.Session.ID {
		t.Fatalf("LookupCreateReceipt = %q, %v; want %q", gotSID, err, created.Session.ID)
	}

	submitRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: created.Session.ID, CommandID: "input-cmd-1", Mode: domain.InputModeSend, Text: "hello",
	})
	if err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	if receipt, err := eng.LookupInputReceipt(ctx, created.Session.ID, "input-cmd-1"); err != nil ||
		receipt.SessionID != created.Session.ID ||
		receipt.DeliveryAttemptID != submitRes.DeliveryAttemptID ||
		receipt.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("LookupInputReceipt = %+v, %v; want delivered attempt %s", receipt, err, submitRes.DeliveryAttemptID)
	}
	if paths, err := eng.ListProjectPaths(ctx); err != nil || !slices.Equal(paths, []string{repoA, repoB}) {
		t.Fatalf("ListProjectPaths = %v, %v; want [%s %s]", paths, err, repoA, repoB)
	}

	equalRef := func(a, b domain.AttachmentRef) bool {
		return a.ID == b.ID && a.Name == b.Name && a.RelativePath == b.RelativePath &&
			a.MimeType == b.MimeType && a.SizeBytes == b.SizeBytes &&
			a.CreatedAt.Equal(b.CreatedAt) && bytes.Equal(a.Data, b.Data)
	}

	const attID = "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f8a9b"
	for _, sid := range []string{"missing-sess", created.Session.ID} {
		if _, err := eng.GetUpload(ctx, sid, attID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("GetUpload(%q, before put) err = %v, want ErrNotFound", sid, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dataDir, "upload-registry")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("GetUpload created upload-registry dir: %v", err)
	}

	ref, err := eng.PutUpload(ctx, created.Session.ID, attID, "doc.txt", "text/plain", strings.NewReader("hello"))
	if err != nil {
		t.Fatalf("PutUpload: %v", err)
	}
	if replay, err := eng.PutUpload(ctx, created.Session.ID, attID, "doc.txt", "text/plain", strings.NewReader("hello")); err != nil || !equalRef(replay, ref) {
		t.Fatalf("PutUpload replay = %+v, %v; want %+v", replay, err, ref)
	}
	if _, err := eng.PutUpload(ctx, created.Session.ID, attID, "doc.txt", "text/plain", strings.NewReader("other")); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("PutUpload conflict err = %v, want ErrConflict", err)
	}
	if got, err := eng.GetUpload(ctx, created.Session.ID, attID); err != nil || !equalRef(got, ref) {
		t.Fatalf("GetUpload = %+v, %v; want %+v", got, err, ref)
	}

	// Historical empty-WorkspaceDir behavior is covered in internal/engine/workspace_upload_test.go.
}
