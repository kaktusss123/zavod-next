package engine_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type uploadDirSpyWorkspace struct {
	*mockWorkspace

	ensuredIDs []string
	saveDirs   []string
	saveNames  []string
	putDirs    []string
	getDirs    []string
}

func (w *uploadDirSpyWorkspace) EnsureSessionDir(sessionID string) (string, error) {
	w.ensuredIDs = append(w.ensuredIDs, sessionID)
	return "/tmp/zavod-ensured/" + sessionID, nil
}

func (w *uploadDirSpyWorkspace) SaveUpload(_ context.Context, sessionDir, filename, mimeType string, content io.Reader) (domain.AttachmentRef, error) {
	w.saveDirs = append(w.saveDirs, sessionDir)
	w.saveNames = append(w.saveNames, filename)
	data, err := io.ReadAll(content)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	return domain.AttachmentRef{
		ID:        "save-1",
		Name:      filename,
		MimeType:  mimeType,
		SizeBytes: int64(len(data)),
	}, nil
}

func (w *uploadDirSpyWorkspace) PutUpload(_ context.Context, sessionDir, attachmentID, filename, mimeType string, content io.Reader) (domain.AttachmentRef, error) {
	w.putDirs = append(w.putDirs, sessionDir)
	data, err := io.ReadAll(content)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	return domain.AttachmentRef{
		ID:        attachmentID,
		Name:      filename,
		MimeType:  mimeType,
		SizeBytes: int64(len(data)),
	}, nil
}

func (w *uploadDirSpyWorkspace) GetUpload(_ context.Context, sessionDir, attachmentID string) (domain.AttachmentRef, error) {
	w.getDirs = append(w.getDirs, sessionDir)
	return domain.AttachmentRef{ID: attachmentID}, nil
}

func TestEngineUploadWorkspaceDirHandling(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node-1", "epoch-1")
	ws := &uploadDirSpyWorkspace{mockWorkspace: &mockWorkspace{}}

	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ws,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	const rawDir = " /tmp/zavod-test/spaced "
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID:    "sess-spaced",
		CommandID:    "cmd-spaced",
		Title:        "Spaced",
		Harness:      "codex",
		WorkspaceDir: rawDir,
	}); err != nil {
		t.Fatalf("CreateSession(spaced): %v", err)
	}
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-empty",
		CommandID: "cmd-empty",
		Title:     "Empty",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession(empty): %v", err)
	}

	const attID = "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f8a9b"

	// Exact WorkspaceDir is passed without TrimSpace, and SaveUpload preserves prior argument acceptance.
	if _, err := eng.SaveUpload(ctx, "sess-spaced", " ", "text/plain", bytes.NewReader([]byte("a"))); err != nil {
		t.Fatalf("SaveUpload(spaced): %v", err)
	}
	if _, err := eng.PutUpload(ctx, "sess-spaced", attID, "doc.txt", "text/plain", bytes.NewReader([]byte("b"))); err != nil {
		t.Fatalf("PutUpload(spaced): %v", err)
	}
	if _, err := eng.GetUpload(ctx, "sess-spaced", attID); err != nil {
		t.Fatalf("GetUpload(spaced): %v", err)
	}
	if len(ws.ensuredIDs) != 0 {
		t.Fatalf("EnsureSessionDir called unexpectedly: %v", ws.ensuredIDs)
	}
	if len(ws.saveDirs) != 1 || ws.saveDirs[0] != rawDir || ws.saveNames[0] != " " {
		t.Fatalf("SaveUpload got dir=%v name=%v, want dir=%q name=%q", ws.saveDirs, ws.saveNames, rawDir, " ")
	}
	if len(ws.putDirs) != 1 || ws.putDirs[0] != rawDir {
		t.Fatalf("PutUpload got dir=%v, want %q", ws.putDirs, rawDir)
	}
	if len(ws.getDirs) != 1 || ws.getDirs[0] != rawDir {
		t.Fatalf("GetUpload got dir=%v, want %q", ws.getDirs, rawDir)
	}

	// Empty WorkspaceDir: PutUpload fails explicitly, GetUpload returns ErrNotFound without writes,
	// while legacy SaveUpload creates the session directory via EnsureSessionDir.
	if _, err := eng.PutUpload(ctx, "sess-empty", attID, "doc.txt", "text/plain", bytes.NewReader([]byte("x"))); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("PutUpload(empty dir) err = %v, want ErrForbidden", err)
	}
	if _, err := eng.GetUpload(ctx, "sess-empty", attID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetUpload(empty dir) err = %v, want ErrNotFound", err)
	}
	if len(ws.ensuredIDs) != 0 || len(ws.putDirs) != 1 || len(ws.getDirs) != 1 {
		t.Fatalf("empty-dir PutUpload/GetUpload caused side effects: ensured=%v put=%v get=%v", ws.ensuredIDs, ws.putDirs, ws.getDirs)
	}

	if _, err := eng.SaveUpload(ctx, "sess-empty", "legacy.txt", "text/plain", bytes.NewReader([]byte("ok"))); err != nil {
		t.Fatalf("SaveUpload(empty dir): %v", err)
	}
	if len(ws.ensuredIDs) != 1 || ws.ensuredIDs[0] != "sess-empty" {
		t.Fatalf("EnsureSessionDir calls = %v, want [sess-empty]", ws.ensuredIDs)
	}
	if len(ws.saveDirs) != 2 || ws.saveDirs[1] != "/tmp/zavod-ensured/sess-empty" {
		t.Fatalf("SaveUpload(empty dir) passed %v, want /tmp/zavod-ensured/sess-empty", ws.saveDirs)
	}

	if _, err := eng.SaveUpload(ctx, "", "a.txt", "text/plain", bytes.NewReader([]byte("x"))); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("SaveUpload(empty sessionID) err = %v, want ErrBadRequest", err)
	}
	if _, err := eng.SaveUpload(ctx, "sess-empty", "", "text/plain", bytes.NewReader([]byte("x"))); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("SaveUpload(empty filename) err = %v, want ErrBadRequest", err)
	}
	if _, err := eng.SaveUpload(ctx, "sess-empty", "a.txt", "text/plain", nil); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("SaveUpload(nil content) err = %v, want ErrBadRequest", err)
	}
}
