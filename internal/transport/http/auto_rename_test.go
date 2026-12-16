package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
)

type httpOneShotDriver struct {
	name       string
	completeFn func(ctx context.Context, req domain.OneShotRequest) (string, error)
}

func (d *httpOneShotDriver) Name() string { return d.name }
func (d *httpOneShotDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{Harness: d.name, Availability: domain.HarnessReady}, nil
}
func (d *httpOneShotDriver) Start(
	context.Context,
	domain.LaunchSpec,
	func(domain.RuntimeLease) error,
	domain.DriverEventSink,
) (domain.DriverSession, error) {
	return nil, domain.ErrBadRequest
}
func (d *httpOneShotDriver) CompleteOnce(ctx context.Context, req domain.OneShotRequest) (string, error) {
	return d.completeFn(ctx, req)
}

type mockSessionTitlePeerRouter struct {
	PeerRouter

	mu        sync.Mutex
	onRegen   func(ctx context.Context, nodeID, sessionID string) (domain.Session, error)
	regenNode string
	regenSID  string
}

func (m *mockSessionTitlePeerRouter) ListPeerCatalogs(context.Context) ([]domain.NodeInfo, error) {
	return nil, nil
}

func (m *mockSessionTitlePeerRouter) RegenerateSessionTitle(ctx context.Context, nodeID, sessionID string) (domain.Session, error) {
	m.mu.Lock()
	m.regenNode = nodeID
	m.regenSID = sessionID
	fn := m.onRegen
	m.mu.Unlock()
	if fn == nil {
		return domain.Session{}, domain.ErrNodeOffline
	}
	return fn(ctx, nodeID, sessionID)
}

func TestHTTPRegenerateSessionTitleAndSettingsAndTitleManual(t *testing.T) {
	ctx := t.Context()
	st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "zavod.db"), store.WithNodeID("local-node"))
	if err != nil {
		t.Fatalf("store.OpenSeeded: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	var oneShotCalls atomic.Int32
	drv := &httpOneShotDriver{
		name: "codex",
		completeFn: func(_ context.Context, _ domain.OneShotRequest) (string, error) {
			oneShotCalls.Add(1)
			return "Add HTTP regenerate title endpoint", nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:   st,
		Drivers: map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = eng.Shutdown(shutCtx)
	})

	peers := &mockSessionTitlePeerRouter{
		onRegen: func(_ context.Context, nodeID, sessionID string) (domain.Session, error) {
			if nodeID != "remote-node" {
				return domain.Session{}, domain.ErrNodeOffline
			}
			return domain.Session{
				ID:        sessionID,
				Title:     "Remote regenerated title",
				Harness:   "codex",
				Status:    domain.SessionStatusIdle,
				CreatedAt: time.Now().UTC(),
				UpdatedAt: time.Now().UTC(),
			}, nil
		},
	}
	srv, err := NewServer(ServerConfig{Engine: eng, Peers: peers})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	r := chi.NewRouter()
	MountOpenAPI(r, srv)
	doReq := func(method, target string, body string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		var reader *bytes.Buffer
		if body != "" {
			reader = bytes.NewBufferString(body)
		} else {
			reader = &bytes.Buffer{}
		}
		req := httptest.NewRequest(method, target, reader)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// Create session with titleManual=true.
	rec := doReq(http.MethodPost, "/api/nodes/local/sessions",
		`{"title":"Manual HTTP Title","titleManual":true,"harness":"codex"}`,
		map[string]string{"Idempotency-Key": "create-http-manual-1"},
	)
	var created api.CreateSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create session: %v", err)
	}
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	sid := created.Session.Id

	// Before enabling autoRename, regenerate returns 400.
	rec = doReq(http.MethodPost, "/api/nodes/local/sessions/"+sid+"/regenerate-title", "", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("disabled regenerate status = %d, want 400", rec.Code)
	}

	// Enable autoRename via PUT /api/nodes/local/settings.
	rec = doReq(http.MethodPut, "/api/nodes/local/settings",
		`{"expectedVersion":0,"settings":{"autoRename":{"enabled":true,"harness":"codex","modelId":"gpt-5.4","thinkingLevel":"low"}}}`,
		nil,
	)
	var settingsResp api.NodeSettingsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &settingsResp); err != nil {
		t.Fatalf("decode settings response: %v", err)
	}
	if rec.Code != http.StatusOK || settingsResp.Settings.AutoRename == nil || !settingsResp.Settings.AutoRename.Enabled {
		t.Fatalf("PUT settings = (%d, %+v), want 200 enabled", rec.Code, settingsResp)
	}

	// GET /api/nodes reflects autoRenameEnabled=true on local node.
	rec = doReq(http.MethodGet, "/api/nodes", "", nil)
	var nodesResp api.ListNodesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &nodesResp); err != nil {
		t.Fatalf("decode nodes: %v", err)
	}
	if len(nodesResp.Nodes) == 0 || nodesResp.Nodes[0].AutoRenameEnabled == nil || !*nodesResp.Nodes[0].AutoRenameEnabled {
		t.Fatalf("GET /api/nodes local autoRenameEnabled = %+v, want true", nodesResp.Nodes)
	}

	// Append a root user message to the session so regenerate-title has dialogue to summarize.
	rawMsg, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "user",
		Text: "Implement regenerate-title endpoint",
	})
	if _, err := st.AppendEvents(ctx, sid, []domain.NewStreamEvent{{
		StreamID:    "root",
		TurnID:      "t1",
		Kind:        domain.StreamEventKindMessage,
		PayloadJSON: rawMsg,
	}}); err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}

	// Local regenerate-title returns 200 with updated Session.
	rec = doReq(http.MethodPost, "/api/nodes/local/sessions/"+sid+"/regenerate-title", "", nil)
	var updated api.Session
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode regenerated session: %v", err)
	}
	if rec.Code != http.StatusOK || updated.Title != "Add HTTP regenerate title endpoint" {
		t.Fatalf("local regenerate = (%d, %q), want (200, Add HTTP regenerate title endpoint)", rec.Code, updated.Title)
	}
	if oneShotCalls.Load() != 1 {
		t.Fatalf("oneShotCalls = %d, want 1", oneShotCalls.Load())
	}

	// Unknown session returns 404.
	rec = doReq(http.MethodPost, "/api/nodes/local/sessions/missing-id/regenerate-title", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing session regenerate status = %d, want 404", rec.Code)
	}

	// Remote node routes through peers.RegenerateSessionTitle.
	rec = doReq(http.MethodPost, "/api/nodes/remote-node/sessions/sess-remote-1/regenerate-title", "", nil)
	var remoteSess api.Session
	if err := json.Unmarshal(rec.Body.Bytes(), &remoteSess); err != nil {
		t.Fatalf("decode remote regenerated session: %v", err)
	}
	if rec.Code != http.StatusOK || remoteSess.Title != "Remote regenerated title" {
		t.Fatalf("remote regenerate = (%d, %q), want (200, Remote regenerated title)", rec.Code, remoteSess.Title)
	}

	// Offline remote node returns 503.
	rec = doReq(http.MethodPost, "/api/nodes/offline-node/sessions/sess-1/regenerate-title", "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("offline regenerate status = %d, want 503", rec.Code)
	}
}
