package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	httpapi "github.com/kaktusss123/zavod-next/internal/transport/http"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestHTTPFTS5SearchAndVersionedNodeSettings(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()

	st, err := store.Open(ctx, filepath.Join(base, "zavod.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ws := workspace.New(filepath.Join(base, "data"))
	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ws,
		NodeName:  "Stage6Node",
		NodeRole:  domain.NodeRoleLocal,
		DataDir:   filepath.Join(base, "data"),
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	srv, err := httpapi.NewServer(httpapi.ServerConfig{Engine: eng})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	r := chi.NewRouter()
	httpapi.MountOpenAPI(r, srv)
	ts := httptest.NewServer(r)
	t.Cleanup(ts.Close)

	// 1. /api/nodes advertises supportsServerSearch and supportsNodeSettings.
	nodesResp, err := http.Get(ts.URL + "/api/nodes")
	if err != nil {
		t.Fatalf("GET /api/nodes: %v", err)
	}
	defer func() { _ = nodesResp.Body.Close() }()
	var nodesBody api.ListNodesResponse
	if err := json.NewDecoder(nodesResp.Body).Decode(&nodesBody); err != nil {
		t.Fatalf("decode nodes: %v", err)
	}
	if len(nodesBody.Nodes) != 1 ||
		nodesBody.Nodes[0].SupportsServerSearch == nil || !*nodesBody.Nodes[0].SupportsServerSearch ||
		nodesBody.Nodes[0].SupportsNodeSettings == nil || !*nodesBody.Nodes[0].SupportsNodeSettings {
		t.Fatalf("expected SupportsServerSearch & SupportsNodeSettings, got %+v", nodesBody.Nodes)
	}
	localID := nodesBody.LocalNodeId

	// 2. Seed a session + finalized message and search via GET /api/nodes/{id}/search.
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Синхронизация настроек узла",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	msgPayload, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "assistant",
		Text: "Добавили полнотекстовый поиск FTS5 по сообщениям всех сессий.",
	})
	if _, err := st.AppendEvents(ctx, created.Session.ID, []domain.NewStreamEvent{
		{
			StreamID:    created.Session.ID + ":root",
			TurnID:      "turn-1",
			Kind:        domain.StreamEventKindMessage,
			PayloadJSON: msgPayload,
		},
	}); err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}

	searchResp, err := http.Get(ts.URL + "/api/nodes/" + localID + "/search?q=" + url.QueryEscape("полнотекстовый FTS5"))
	if err != nil {
		t.Fatalf("GET search: %v", err)
	}
	defer func() { _ = searchResp.Body.Close() }()
	if searchResp.StatusCode != http.StatusOK {
		t.Fatalf("GET search status = %d", searchResp.StatusCode)
	}
	var searchBody api.SessionSearchResponse
	if err := json.NewDecoder(searchResp.Body).Decode(&searchBody); err != nil {
		t.Fatalf("decode search: %v", err)
	}
	if len(searchBody.Hits) != 1 || searchBody.Hits[0].SessionId != created.Session.ID || searchBody.Hits[0].Role != "assistant" {
		t.Fatalf("unexpected search hits: %+v", searchBody.Hits)
	}

	// 3. Versioned NodeSettings GET -> PUT (v0->v1) -> stale PUT (409) -> invalid PUT (400).
	getResp, err := http.Get(ts.URL + "/api/nodes/" + localID + "/settings")
	if err != nil {
		t.Fatalf("GET settings: %v", err)
	}
	defer func() { _ = getResp.Body.Close() }()
	var stBody api.NodeSettingsResponse
	if err := json.NewDecoder(getResp.Body).Decode(&stBody); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if stBody.Version != 0 {
		t.Fatalf("initial version = %d, want 0", stBody.Version)
	}

	putSettings := func(payload map[string]any) *http.Response {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, ts.URL+"/api/nodes/"+localID+"/settings", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PUT settings: %v", err)
		}
		return resp
	}

	put1 := putSettings(map[string]any{
		"expectedVersion": 0,
		"settings": map[string]any{
			"feedColumnWidth":      "wide",
			"readingFont":          "sans",
			"busySubmitMode":       "queue",
			"actionGroupDefault":   "expanded",
			"notificationsEnabled": true,
			"notificationsSound":   false,
			"permissionRules": map[string]any{
				"codex": map[string]any{
					"allow": []string{"git status*"},
					"deny":  []string{"rm -rf*"},
				},
			},
		},
	})
	defer func() { _ = put1.Body.Close() }()
	if put1.StatusCode != http.StatusOK {
		t.Fatalf("PUT settings v0->v1 status = %d", put1.StatusCode)
	}
	var updated api.NodeSettingsResponse
	if err := json.NewDecoder(put1.Body).Decode(&updated); err != nil {
		t.Fatalf("decode updated settings: %v", err)
	}
	if updated.Version != 1 || updated.Settings.FeedColumnWidth == nil || *updated.Settings.FeedColumnWidth != "wide" {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}

	stale := putSettings(map[string]any{
		"expectedVersion": 0,
		"settings":        map[string]any{"feedColumnWidth": "narrow"},
	})
	_ = stale.Body.Close()
	if stale.StatusCode != http.StatusConflict {
		t.Fatalf("stale PUT status = %d, want 409", stale.StatusCode)
	}

	// Missing required `settings` or `expectedVersion` must return 400 and leave v1 intact.
	missingSettings := putSettings(map[string]any{
		"expectedVersion": 1,
	})
	_ = missingSettings.Body.Close()
	if missingSettings.StatusCode != http.StatusBadRequest {
		t.Fatalf("PUT missing settings status = %d, want 400", missingSettings.StatusCode)
	}
	missingVersion := putSettings(map[string]any{
		"settings": map[string]any{"feedColumnWidth": "narrow"},
	})
	_ = missingVersion.Body.Close()
	if missingVersion.StatusCode != http.StatusBadRequest {
		t.Fatalf("PUT missing expectedVersion status = %d, want 400", missingVersion.StatusCode)
	}
	afterBadGet, err := http.Get(ts.URL + "/api/nodes/" + localID + "/settings")
	if err != nil {
		t.Fatalf("GET settings after 400: %v", err)
	}
	defer func() { _ = afterBadGet.Body.Close() }()
	var afterBad api.NodeSettingsResponse
	if err := json.NewDecoder(afterBadGet.Body).Decode(&afterBad); err != nil {
		t.Fatalf("decode settings after 400: %v", err)
	}
	if afterBad.Version != 1 || afterBad.Settings.PermissionRules == nil || len(afterBad.Settings.PermissionRules["codex"].Allow) != 1 {
		t.Fatalf("bad PUT mutated v1 settings: %+v", afterBad)
	}

	// Verify permission rule evaluation (deny always beats allow).
	rules := domain.HarnessPermissionRules{
		Allow: []string{"git *", "rm *"},
		Deny:  []string{"rm -rf*"},
	}
	if dec, _ := domain.EvaluatePermissionRules(rules, []string{"Bash", "rm -rf /tmp/x"}); dec != "denied" {
		t.Fatalf("expected deny to beat allow, got %q", dec)
	}
	if dec, _ := domain.EvaluatePermissionRules(rules, []string{"Bash", "git status -s"}); dec != "approved" {
		t.Fatalf("expected allow match, got %q", dec)
	}
}
