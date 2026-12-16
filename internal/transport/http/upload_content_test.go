package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestHandleGetSessionUploadContent(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	st, err := store.OpenSeeded(context.Background(), filepath.Join(dataDir, "zavod.db"), store.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	ins := workspace.New(dataDir, workspace.WithClock(func() time.Time { return now }))
	eng, err := engine.New(engine.Config{Store: st, Workspace: ins})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	srv, err := NewServer(ServerConfig{Engine: eng})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	router := chi.NewRouter()
	MountOpenAPI(router, srv)

	ctx := context.Background()
	sess, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Upload Preview"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Minimal valid 1x1 PNG header bytes sniffed as image/png by http.DetectContentType.
	pngBytes := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
	}
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)

	pngAtt, err := eng.SaveUpload(ctx, sess.Session.ID, "shot.png", "image/png", bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("SaveUpload png: %v", err)
	}
	svgAtt, err := eng.SaveUpload(ctx, sess.Session.ID, "bad.svg", "image/svg+xml", bytes.NewReader(svgBytes))
	if err != nil {
		t.Fatalf("SaveUpload svg: %v", err)
	}

	t.Run("serves safe raster image inline with nosniff and sandbox csp", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/nodes/local/sessions/"+sess.Session.ID+"/uploads/"+pngAtt.ID+"/content", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != "image/png" {
			t.Fatalf("Content-Type = %q, want image/png", got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != "sandbox" {
			t.Fatalf("CSP = %q, want sandbox", got)
		}
		if !bytes.Equal(rec.Body.Bytes(), pngBytes) {
			t.Fatalf("body mismatch")
		}
	})

	t.Run("forces non-raster SVG to application/octet-stream attachment", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/nodes/local/sessions/"+sess.Session.ID+"/uploads/"+svgAtt.ID+"/content", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
			t.Fatalf("Content-Type = %q, want application/octet-stream", got)
		}
		if !bytes.Equal(rec.Body.Bytes(), svgBytes) {
			t.Fatalf("body mismatch")
		}
	})

	t.Run("returns 404 when upload is missing", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/nodes/local/sessions/"+sess.Session.ID+"/uploads/00000000-0000-4000-8000-000000000000/content", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d (%s), want 404", rec.Code, rec.Body.String())
		}
	})

	t.Run("rejects same-length tampered upload with 403 before sending body", func(t *testing.T) {
		tampered := append([]byte(nil), pngBytes...)
		tampered[len(tampered)-1] ^= 0xff
		uploadPath := filepath.Join(sess.Session.WorkspaceDir, filepath.FromSlash(pngAtt.RelativePath))
		if err := os.WriteFile(uploadPath, tampered, 0o600); err != nil {
			t.Fatalf("overwrite upload file: %v", err)
		}

		req := httptest.NewRequest(http.MethodGet, "/api/nodes/local/sessions/"+sess.Session.ID+"/uploads/"+pngAtt.ID+"/content", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d (%s), want 403 Forbidden for tampered upload", rec.Code, rec.Body.String())
		}
	})
}
