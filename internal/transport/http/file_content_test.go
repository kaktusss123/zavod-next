package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func newWorkspaceTestRouter(t *testing.T) (*store.Store, *engine.Engine, http.Handler) {
	t.Helper()
	now := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	st, err := store.OpenSeeded(context.Background(), filepath.Join(dataDir, "zavod.db"), store.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ins := workspace.New(dataDir, workspace.WithClock(func() time.Time { return now }))
	eng, err := engine.New(engine.Config{Store: st, Workspace: ins})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	srv, err := NewServer(ServerConfig{Engine: eng})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	router := chi.NewRouter()
	MountOpenAPI(router, srv)
	return st, eng, router
}

func TestHandleGetSessionFileContent(t *testing.T) {
	t.Parallel()

	_, eng, router := newWorkspaceTestRouter(t)

	ctx := context.Background()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "File Content"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sess := created.Session

	hostDir := t.TempDir()
	htmlBytes := []byte("<!doctype html><html><head><style>body{color:#fff}</style></head><body><h1>Отчёт</h1></body></html>")
	htmlPath := filepath.Join(hostDir, "отчёт.html")
	if err := os.WriteFile(htmlPath, htmlBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><rect width="10" height="10"/></svg>`)
	svgPath := filepath.Join(hostDir, "chart.svg")
	if err := os.WriteFile(svgPath, svgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	pngBytes := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
	}
	pngPath := filepath.Join(hostDir, "shot.png")
	if err := os.WriteFile(pngPath, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// File larger than the 2 MiB ReadFile JSON cap must stream completely intact.
	largeBytes := bytes.Repeat([]byte("0123456789abcdef"), (3<<20)/16)
	largePath := filepath.Join(hostDir, "large-report.html")
	if err := os.WriteFile(largePath, largeBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	jsPath := filepath.Join(hostDir, "script.js")
	if err := os.WriteFile(jsPath, []byte("alert(1)"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Create a small Git repo with a file deleted in HEAD to test @ref streaming.
	repoDir := filepath.Join(t.TempDir(), "demo-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, gErr := cmd.CombinedOutput()
		if gErr != nil {
			t.Fatalf("git %v: %v\n%s", args, gErr, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	histBytes := []byte("<html><body>Historical Revision</body></html>")
	if err := os.WriteFile(filepath.Join(repoDir, "old.html"), histBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "old.html")
	runGit("commit", "-m", "add old.html")
	firstSHA := runGit("rev-parse", "HEAD")
	if err := os.Remove(filepath.Join(repoDir, "old.html")); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-m", "delete old.html")

	proj, err := eng.AttachProject(ctx, sess.ID, repoDir)
	if err != nil {
		t.Fatalf("AttachProject: %v", err)
	}

	makeURL := func(filePath, mode, ref string) string {
		q := url.Values{}
		q.Set("path", filePath)
		if mode != "" {
			q.Set("mode", mode)
		}
		if ref != "" {
			q.Set("ref", ref)
		}
		return "/api/nodes/local/sessions/" + sess.ID + "/file/content?" + q.Encode()
	}

	t.Run("HTML preview uses strict sandbox CSP with inline disposition", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, makeURL(htmlPath, "preview", ""), nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Fatalf("Content-Type = %q", got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("nosniff = %q", got)
		}
		if got := rec.Header().Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
			t.Fatalf("CORP = %q", got)
		}
		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "sandbox allow-scripts") || !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'self'") {
			t.Fatalf("unexpected HTML preview CSP = %q", csp)
		}
		if disp := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(disp, "inline") {
			t.Fatalf("Content-Disposition = %q, want inline", disp)
		}
		if !bytes.Equal(rec.Body.Bytes(), htmlBytes) {
			t.Fatalf("HTML body mismatch")
		}
	})

	t.Run("HTML download forces attachment octet-stream and HEAD returns headers only", func(t *testing.T) {
		headRec := httptest.NewRecorder()
		router.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, makeURL(htmlPath, "download", ""), nil))
		if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
			t.Fatalf("HEAD status=%d bodyLen=%d", headRec.Code, headRec.Body.Len())
		}
		if got := headRec.Header().Get("Content-Type"); got != "application/octet-stream" {
			t.Fatalf("HEAD Content-Type = %q", got)
		}
		if disp := headRec.Header().Get("Content-Disposition"); !strings.HasPrefix(disp, "attachment") {
			t.Fatalf("HEAD Content-Disposition = %q, want attachment", disp)
		}

		getRec := httptest.NewRecorder()
		router.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, makeURL(htmlPath, "", ""), nil))
		if getRec.Code != http.StatusOK || !bytes.Equal(getRec.Body.Bytes(), htmlBytes) {
			t.Fatalf("GET download status=%d bodyLen=%d", getRec.Code, getRec.Body.Len())
		}
	})

	t.Run("SVG preview disables scripts in CSP", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, makeURL(svgPath, "preview", ""), nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != "image/svg+xml" {
			t.Fatalf("Content-Type = %q", got)
		}
		csp := rec.Header().Get("Content-Security-Policy")
		if strings.Contains(csp, "allow-scripts") || !strings.Contains(csp, "sandbox;") || !strings.Contains(csp, "default-src 'none'") {
			t.Fatalf("unexpected SVG CSP = %q", csp)
		}
		if !bytes.Equal(rec.Body.Bytes(), svgBytes) {
			t.Fatalf("SVG body mismatch")
		}
	})

	t.Run("raster image preview serves inline safely", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, makeURL(pngPath, "preview", ""), nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || !bytes.Equal(rec.Body.Bytes(), pngBytes) {
			t.Fatalf("PNG preview failed: status=%d type=%q len=%d", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
		}
	})

	t.Run("non-previewable JS file even with mode=preview is forced to attachment", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, makeURL(jsPath, "preview", ""), nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
			t.Fatalf("Content-Type = %q, want application/octet-stream", got)
		}
		if disp := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(disp, "attachment") {
			t.Fatalf("Content-Disposition = %q, want attachment", disp)
		}
	})

	t.Run("streams files larger than 2 MiB untruncated", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, makeURL(largePath, "preview", ""), nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		if sha256.Sum256(rec.Body.Bytes()) != sha256.Sum256(largeBytes) {
			t.Fatalf("large stream mismatch: got %d bytes, want %d", rec.Body.Len(), len(largeBytes))
		}
	})

	t.Run("streams deleted historical file at Git ref", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, makeURL(proj.Name+"/old.html", "preview", firstSHA), nil))
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), histBytes) {
			t.Fatalf("git ref stream failed: status=%d body=%q", rec.Code, rec.Body.String())
		}
	})

	t.Run("rejects traversal, visualization refs, and invalid mode", func(t *testing.T) {
		for _, tc := range []struct {
			u    string
			want int
		}{
			{makeURL("../escape.txt", "download", ""), http.StatusForbidden},
			{makeURL("zavod-viz:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "download", ""), http.StatusForbidden},
			{makeURL(htmlPath, "evil", ""), http.StatusBadRequest},
		} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.u, nil))
			if rec.Code != tc.want {
				t.Fatalf("GET %s = %d, want %d (%s)", tc.u, rec.Code, tc.want, rec.Body.String())
			}
		}
	})
}

type failingStreamEngine struct {
	domain.EngineService
	openFn func(ctx context.Context, sessionID, reqPath, ref string) (domain.FileStream, error)
}

func (f *failingStreamEngine) OpenFileContent(ctx context.Context, sessionID, reqPath, ref string) (domain.FileStream, error) {
	return f.openFn(ctx, sessionID, reqPath, ref)
}

type chunkThenErrorReader struct {
	sent bool
}

func (r *chunkThenErrorReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		n := copy(p, []byte("partial-chunk"))
		return n, nil
	}
	return 0, errors.New("simulated mid-stream read failure")
}

func (r *chunkThenErrorReader) Close() error { return nil }

func TestHandleGetSessionFileContent501AndMidStreamAbort(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	st, err := store.OpenSeeded(context.Background(), filepath.Join(dataDir, "zavod.db"), store.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	ins := workspace.New(dataDir, workspace.WithClock(func() time.Time { return now }))
	baseEng, err := engine.New(engine.Config{Store: st, Workspace: ins})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := baseEng.Start(context.Background()); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = baseEng.Shutdown(context.Background()) }()

	t.Run("maps ErrUnsupportedCapability to HTTP 501 for HEAD and GET", func(t *testing.T) {
		stubEng := &failingStreamEngine{
			EngineService: baseEng,
			openFn: func(context.Context, string, string, string) (domain.FileStream, error) {
				return domain.FileStream{}, domain.ErrUnsupportedCapability
			},
		}
		srv, err := NewServer(ServerConfig{Engine: stubEng})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		router := chi.NewRouter()
		MountOpenAPI(router, srv)

		for _, method := range []string{http.MethodHead, http.MethodGet} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(method, "/api/nodes/local/sessions/s1/file/content?path=report.html&mode=download", nil))
			if rec.Code != http.StatusNotImplemented {
				t.Fatalf("%s status = %d (%s), want 501 Not Implemented", method, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("aborts chunked HTTP response on mid-stream read error instead of clean EOF", func(t *testing.T) {
		stubEng := &failingStreamEngine{
			EngineService: baseEng,
			openFn: func(context.Context, string, string, string) (domain.FileStream, error) {
				return domain.FileStream{
					Name:      "stream.bin",
					Path:      "/tmp/stream.bin",
					MimeType:  "application/octet-stream",
					SizeBytes: -1, // chunked transfer encoding
					Reader:    &chunkThenErrorReader{},
				}, nil
			},
		}
		srv, err := NewServer(ServerConfig{Engine: stubEng})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		router := chi.NewRouter()
		MountOpenAPI(router, srv)
		ts := httptest.NewServer(router)
		defer ts.Close()

		resp, err := ts.Client().Get(ts.URL + "/api/nodes/local/sessions/s1/file/content?path=stream.bin&mode=download")
		if err != nil {
			t.Fatalf("GET failed before headers: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if _, err := io.ReadAll(resp.Body); err == nil {
			t.Fatal("expected read error from aborted chunked stream, got clean EOF")
		}
	})
}
