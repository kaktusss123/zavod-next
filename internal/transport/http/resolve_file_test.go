package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

type unsupportedResolveEngine struct {
	domain.EngineService
}

func TestResolveSessionFileHTTP(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	now := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.db"), store.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("store.OpenSeeded: %v", err)
	}
	defer func() { _ = st.Close() }()

	ins := workspace.New(dataDir, workspace.WithClock(func() time.Time { return now }))
	eng, err := engine.New(engine.Config{Store: st, Workspace: ins})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	projRoot := t.TempDir()
	projADir := filepath.Join(projRoot, "trino-instance")
	projBDir := filepath.Join(projRoot, "trino-lib")
	if err := os.MkdirAll(projADir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projBDir, 0o755); err != nil {
		t.Fatal(err)
	}

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:        "Resolve test",
		Harness:      "codex",
		ProjectPaths: []string{projADir, projBDir},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sess := created.Session

	if err := os.WriteFile(filepath.Join(sess.WorkspaceDir, "tfvalidator-531.md"), []byte("# report"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projADir, "README.md"), []byte("projA"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sess.WorkspaceDir, "README.md"), []byte("session"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(ServerConfig{Engine: eng})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	router := chi.NewRouter()
	MountOpenAPI(router, srv)

	callResolve := func(sessionID, relPath string) *httptest.ResponseRecorder {
		q := url.Values{}
		q.Set("path", relPath)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/local/sessions/"+sessionID+"/file/resolve?"+q.Encode(), nil))
		return rec
	}

	t.Run("resolves unique session-only file among multiple projects", func(t *testing.T) {
		rec := callResolve(sess.ID, "tfvalidator-531.md")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		var body api.ResolveSessionFileResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if len(body.Candidates) != 1 || body.Candidates[0].RootKind != api.ResolvedFileRootKindSession {
			t.Fatalf("candidates = %+v, want 1 session candidate", body.Candidates)
		}
	})

	t.Run("returns only existing roots when file exists in multiple places", func(t *testing.T) {
		rec := callResolve(sess.ID, "README.md")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		var body api.ResolveSessionFileResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if len(body.Candidates) != 2 {
			t.Fatalf("candidates = %+v, want 2", body.Candidates)
		}
		if body.Candidates[0].RootKind != api.ResolvedFileRootKindProject ||
			body.Candidates[0].ProjectName == nil || *body.Candidates[0].ProjectName != "trino-instance" ||
			body.Candidates[1].RootKind != api.ResolvedFileRootKindSession {
			t.Fatalf("unexpected candidates: %+v", body.Candidates)
		}
	})

	t.Run("returns empty candidates array when file does not exist in any root", func(t *testing.T) {
		rec := callResolve(sess.ID, "missing.md")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		var body api.ResolveSessionFileResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if len(body.Candidates) != 0 {
			t.Fatalf("candidates = %+v, want empty", body.Candidates)
		}
	})

	t.Run("excludes detached project immediately", func(t *testing.T) {
		if err := eng.DetachProject(ctx, sess.ID, "trino-instance"); err != nil {
			t.Fatalf("DetachProject: %v", err)
		}
		rec := callResolve(sess.ID, "README.md")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		var body api.ResolveSessionFileResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if len(body.Candidates) != 1 || body.Candidates[0].RootKind != api.ResolvedFileRootKindSession {
			t.Fatalf("after detach candidates = %+v, want only session", body.Candidates)
		}
	})

	t.Run("maps invalid paths and unknown session to proper HTTP statuses", func(t *testing.T) {
		if rec := callResolve(sess.ID, "/etc/hosts"); rec.Code != http.StatusBadRequest {
			t.Fatalf("abs path status = %d, want 400", rec.Code)
		}
		if rec := callResolve(sess.ID, "../escape.txt"); rec.Code != http.StatusForbidden {
			t.Fatalf("traversal status = %d, want 403", rec.Code)
		}
		if rec := callResolve("missing-session", "README.md"); rec.Code != http.StatusNotFound {
			t.Fatalf("missing session status = %d, want 404", rec.Code)
		}
	})

	t.Run("maps unsupported capability to HTTP 501", func(t *testing.T) {
		legacySrv, err := NewServer(ServerConfig{Engine: &unsupportedResolveEngine{EngineService: eng}})
		if err != nil {
			t.Fatalf("NewServer(legacy): %v", err)
		}
		legacyRouter := chi.NewRouter()
		MountOpenAPI(legacyRouter, legacySrv)
		rec := httptest.NewRecorder()
		legacyRouter.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/local/sessions/"+sess.ID+"/file/resolve?path=README.md", nil))
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("legacy status = %d (%s), want 501", rec.Code, rec.Body.String())
		}
	})
}
