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

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestHTTPProjectCatalogAndDirectoryListing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	base := t.TempDir()
	home := filepath.Join(base, "home")
	repos := filepath.Join(home, "repos")
	recentRepo := filepath.Join(repos, "zavod-next")
	siblingRepo := filepath.Join(repos, "agent-kit")
	secretDir := filepath.Join(base, "secret-files")

	for _, dir := range []string{
		filepath.Join(recentRepo, ".git"),
		filepath.Join(siblingRepo, ".git"),
		secretDir,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	st, err := store.OpenSeeded(ctx, filepath.Join(base, "zavod.db"))
	if err != nil {
		t.Fatalf("store.OpenSeeded: %v", err)
	}
	defer func() { _ = st.Close() }()

	ins := workspace.New(base, workspace.WithHomeDir(home), workspace.WithSecretFilesDir(secretDir))
	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ins,
		NodeName:  "local-mac",
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	if _, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:        "Seed",
		Harness:      "codex",
		ProjectPaths: []string{recentRepo},
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	srv, err := NewServer(ServerConfig{Engine: eng})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	r := chi.NewRouter()
	MountOpenAPI(r, srv)
	ts := httptest.NewServer(r)
	defer ts.Close()

	// 1. /api/nodes advertises supportsProjectDiscovery: true
	resp, err := http.Get(ts.URL + "/api/nodes")
	if err != nil {
		t.Fatalf("GET /api/nodes: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/nodes status = %d", resp.StatusCode)
	}
	var nodesResp api.ListNodesResponse
	if err := json.NewDecoder(resp.Body).Decode(&nodesResp); err != nil {
		t.Fatalf("decode nodes: %v", err)
	}
	if len(nodesResp.Nodes) != 1 || nodesResp.Nodes[0].SupportsProjectDiscovery == nil || !*nodesResp.Nodes[0].SupportsProjectDiscovery {
		t.Fatalf("Nodes = %+v, want SupportsProjectDiscovery=true", nodesResp.Nodes)
	}
	localID := nodesResp.LocalNodeId

	// 2. /api/nodes/{id}/project-catalog returns recent + sibling discovered + roots
	catResp, err := http.Get(ts.URL + "/api/nodes/" + localID + "/project-catalog")
	if err != nil {
		t.Fatalf("GET project-catalog: %v", err)
	}
	defer func() { _ = catResp.Body.Close() }()
	if catResp.StatusCode != http.StatusOK {
		t.Fatalf("GET project-catalog status = %d", catResp.StatusCode)
	}
	var catalog api.ProjectCatalogResponse
	if err := json.NewDecoder(catResp.Body).Decode(&catalog); err != nil {
		t.Fatalf("decode project-catalog: %v", err)
	}
	if len(catalog.Recent) != 1 || catalog.Recent[0].Name != "zavod-next" || catalog.Recent[0].Kind != api.ProjectKindRepo {
		t.Fatalf("catalog.Recent = %+v", catalog.Recent)
	}
	if len(catalog.Discovered) != 1 || catalog.Discovered[0].Name != "agent-kit" {
		t.Fatalf("catalog.Discovered = %+v", catalog.Discovered)
	}

	// 3. /api/nodes/{id}/fs/dirs lists subdirectories and enforces 400/403/404 status codes
	dirResp, err := http.Get(ts.URL + "/api/nodes/" + localID + "/fs/dirs?path=" + url.QueryEscape("~/repos/"))
	if err != nil {
		t.Fatalf("GET fs/dirs: %v", err)
	}
	defer func() { _ = dirResp.Body.Close() }()
	if dirResp.StatusCode != http.StatusOK {
		t.Fatalf("GET fs/dirs status = %d", dirResp.StatusCode)
	}
	var listing api.DirectoryListingResponse
	if err := json.NewDecoder(dirResp.Body).Decode(&listing); err != nil {
		t.Fatalf("decode fs/dirs: %v", err)
	}
	if len(listing.Entries) != 2 || listing.Entries[0].Name != "agent-kit" || listing.Entries[1].Name != "zavod-next" {
		t.Fatalf("listing.Entries = %+v", listing.Entries)
	}

	for _, tc := range []struct {
		rawPath    string
		wantStatus int
	}{
		{"/tmp/../etc", http.StatusBadRequest},
		{secretDir, http.StatusForbidden},
		{filepath.Join(home, "no-such-dir"), http.StatusNotFound},
	} {
		errResp, err := http.Get(ts.URL + "/api/nodes/" + localID + "/fs/dirs?path=" + url.QueryEscape(tc.rawPath))
		if err != nil {
			t.Fatalf("GET fs/dirs(%q): %v", tc.rawPath, err)
		}
		_ = errResp.Body.Close()
		if errResp.StatusCode != tc.wantStatus {
			t.Fatalf("GET fs/dirs(%q) status = %d, want %d", tc.rawPath, errResp.StatusCode, tc.wantStatus)
		}
	}
}
