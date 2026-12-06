package engine_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type uploadDirSpyWorkspace struct {
	*mockWorkspace
	calls []string
}

func (w *uploadDirSpyWorkspace) EnsureSessionDir(sessionID string) (string, error) {
	w.calls = append(w.calls, "ensure:"+sessionID)
	return "/tmp/zavod-ensured/" + sessionID, nil
}

func (w *uploadDirSpyWorkspace) SaveUpload(_ context.Context, sessionDir, filename, _ string, _ io.Reader) (domain.AttachmentRef, error) {
	w.calls = append(w.calls, "save:"+sessionDir+"|"+filename)
	return domain.AttachmentRef{}, nil
}

func (w *uploadDirSpyWorkspace) PutUpload(_ context.Context, sessionDir, _, _, _ string, _ io.Reader) (domain.AttachmentRef, error) {
	w.calls = append(w.calls, "put:"+sessionDir)
	return domain.AttachmentRef{}, nil
}

func (w *uploadDirSpyWorkspace) GetUpload(_ context.Context, sessionDir, _ string) (domain.AttachmentRef, error) {
	w.calls = append(w.calls, "get:"+sessionDir)
	return domain.AttachmentRef{}, nil
}

func TestEngineUploadWorkspaceDirHandling(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node-1", "epoch-1")
	ws := &uploadDirSpyWorkspace{mockWorkspace: &mockWorkspace{}}

	eng, err := engine.New(engine.Config{Store: st, Workspace: ws})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	const rawDir = " /tmp/zavod-test/spaced "
	const attID = "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f8a9b"
	for _, cmd := range []domain.CreateSessionCmd{
		{SessionID: "sess-spaced", CommandID: "cmd-spaced", Title: "Spaced", Harness: "codex", WorkspaceDir: rawDir},
		{SessionID: "sess-empty", CommandID: "cmd-empty", Title: "Empty", Harness: "codex"},
	} {
		if _, err := st.CreateSession(ctx, cmd); err != nil {
			t.Fatalf("CreateSession(%s): %v", cmd.SessionID, err)
		}
	}

	// Exact WorkspaceDir is forwarded verbatim without EnsureSessionDir.
	if _, err := eng.SaveUpload(ctx, "sess-spaced", " ", "text/plain", strings.NewReader("a")); err != nil {
		t.Fatalf("SaveUpload(spaced): %v", err)
	}
	if _, err := eng.PutUpload(ctx, "sess-spaced", attID, "doc.txt", "text/plain", strings.NewReader("b")); err != nil {
		t.Fatalf("PutUpload(spaced): %v", err)
	}
	if _, err := eng.GetUpload(ctx, "sess-spaced", attID); err != nil {
		t.Fatalf("GetUpload(spaced): %v", err)
	}

	// Empty WorkspaceDir: PutUpload fails, GetUpload returns ErrNotFound without writes,
	// and legacy SaveUpload ensures the session directory.
	if _, err := eng.PutUpload(ctx, "sess-empty", attID, "doc.txt", "text/plain", strings.NewReader("x")); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("PutUpload(empty dir) err = %v, want ErrForbidden", err)
	}
	if _, err := eng.GetUpload(ctx, "sess-empty", attID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetUpload(empty dir) err = %v, want ErrNotFound", err)
	}
	if _, err := eng.SaveUpload(ctx, "sess-empty", "legacy.txt", "text/plain", strings.NewReader("ok")); err != nil {
		t.Fatalf("SaveUpload(empty dir): %v", err)
	}

	wantCalls := []string{
		"save:" + rawDir + "| ", "put:" + rawDir, "get:" + rawDir,
		"ensure:sess-empty", "save:/tmp/zavod-ensured/sess-empty|legacy.txt",
	}
	if !slices.Equal(ws.calls, wantCalls) {
		t.Fatalf("workspace calls = %v, want %v", ws.calls, wantCalls)
	}
}
