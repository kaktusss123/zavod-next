package transport_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestWorkspaceEndpointsSetCacheControlNoStore(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	projDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "hello.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.db"), store.WithNodeID("node-local"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ins := workspace.New(dataDir)
	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ins,
		NodeName:  "local",
		NodeRole:  domain.NodeRoleLocal,
		Drivers:   map[string]domain.HarnessDriver{"codex": &fakeDriver{name: "codex"}},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = eng.Shutdown(shutdownCtx)
	})

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:    "cmd-create-ws-headers",
		Title:        "Workspace headers",
		Harness:      "codex",
		ProjectPaths: []string{projDir},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	srv, err := transport.NewServer(transport.Config{Engine: eng})
	if err != nil {
		t.Fatalf("transport.NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	base := "/api/nodes/node-local/sessions/" + created.Session.ID
	cases := []struct {
		name       string
		target     string
		wantStatus int
	}{
		{name: "workspace ok", target: base + "/workspace", wantStatus: http.StatusOK},
		{name: "diff ok", target: base + "/diff", wantStatus: http.StatusOK},
		{name: "file ok", target: base + "/file?path=" + url.QueryEscape("repo/hello.txt"), wantStatus: http.StatusOK},
		{name: "file forbidden outside root", target: base + "/file?path=" + url.QueryEscape("/etc/hosts"), wantStatus: http.StatusForbidden},
		{name: "diff forbidden missing project", target: base + "/diff?project=missing", wantStatus: http.StatusForbidden},
		{name: "workspace missing session", target: "/api/nodes/node-local/sessions/nonexistent/workspace", wantStatus: http.StatusNotFound},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			req.RemoteAddr = "127.0.0.1:12345"
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("GET %s status = %d, want %d (body=%s)", tc.target, rec.Code, tc.wantStatus, rec.Body.String())
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("GET %s Cache-Control = %q, want no-store", tc.target, got)
			}
		})
	}
}
