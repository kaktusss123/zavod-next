package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

type httpConfigurableDriver struct {
	name          string
	defaultBinary string

	mu   sync.Mutex
	spec domain.HarnessLaunchSpec
}

func (d *httpConfigurableDriver) Name() string          { return d.name }
func (d *httpConfigurableDriver) DefaultBinary() string { return d.defaultBinary }
func (d *httpConfigurableDriver) ApplyLaunchSpec(spec domain.HarnessLaunchSpec) {
	d.mu.Lock()
	d.spec = spec.Clone()
	d.mu.Unlock()
}
func (d *httpConfigurableDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{Harness: d.name}, nil
}
func (d *httpConfigurableDriver) Start(
	context.Context,
	domain.LaunchSpec,
	func(domain.RuntimeLease) error,
	domain.DriverEventSink,
) (domain.DriverSession, error) {
	return nil, domain.ErrBadRequest
}

type mockHarnessLaunchPeerRouter struct {
	PeerRouter

	mu    sync.Mutex
	state map[string]domain.NodeHarnessLaunchState
}

func (m *mockHarnessLaunchPeerRouter) GetHarnessLaunchConfig(_ context.Context, nodeID string) (domain.NodeHarnessLaunchState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.state[nodeID]
	if !ok {
		return domain.NodeHarnessLaunchState{}, domain.ErrNodeOffline
	}
	return st, nil
}

func (m *mockHarnessLaunchPeerRouter) SetHarnessLaunchConfig(
	_ context.Context,
	nodeID string,
	cfg domain.NodeHarnessLaunchConfig,
) (domain.NodeHarnessLaunchState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.state[nodeID]
	if !ok {
		return domain.NodeHarnessLaunchState{}, domain.ErrNodeOffline
	}
	allowed := make(map[string]struct{}, len(cur.Harnesses))
	for _, entry := range cur.Harnesses {
		allowed[entry.Harness] = struct{}{}
	}
	norm, err := domain.ValidateAndNormalizeHarnessLaunchConfig(cfg, allowed)
	if err != nil {
		return domain.NodeHarnessLaunchState{}, err
	}
	updated := make([]domain.HarnessLaunchEntry, len(cur.Harnesses))
	for i, entry := range cur.Harnesses {
		spec := norm.Harnesses[entry.Harness]
		updated[i] = domain.HarnessLaunchEntry{
			Harness:       entry.Harness,
			DefaultBinary: entry.DefaultBinary,
			Command:       spec.Command,
			Env:           spec.Env,
		}
	}
	next := domain.NodeHarnessLaunchState{Harnesses: updated}
	m.state[nodeID] = next
	return next, nil
}

type unsupportedHarnessLaunchPeerRouter struct {
	PeerRouter
}

type unsupportedHarnessLaunchEngine struct {
	domain.EngineService
}

func TestHTTPHarnessLaunchConfig_LocalAndRemoteRoundtrip(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.db"))
	if err != nil {
		t.Fatalf("store.OpenSeeded: %v", err)
	}
	defer func() { _ = st.Close() }()

	agyDrv := &httpConfigurableDriver{name: "agy", defaultBinary: "/usr/bin/agy"}
	codexDrv := &httpConfigurableDriver{name: "codex", defaultBinary: "codex"}
	eng, err := engine.New(engine.Config{
		DataDir: dataDir,
		Store:   st,
		Drivers: map[string]domain.HarnessDriver{
			"codex": codexDrv,
			"agy":   agyDrv,
		},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}

	remotePeers := &mockHarnessLaunchPeerRouter{
		state: map[string]domain.NodeHarnessLaunchState{
			"remote-node": {
				Harnesses: []domain.HarnessLaunchEntry{
					{Harness: "agy", DefaultBinary: "agy"},
					{Harness: "codex", DefaultBinary: "codex"},
				},
			},
		},
	}

	srv, err := NewServer(ServerConfig{
		Engine: eng,
		Peers:  remotePeers,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	router := chi.NewRouter()
	MountOpenAPI(router, srv)

	doReq := func(method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		var reader *bytes.Reader
		if body != "" {
			reader = bytes.NewReader([]byte(body))
		} else {
			reader = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, target, reader)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// Local GET must emit non-null arrays and maps in raw JSON.
	getRec := doReq(http.MethodGet, "/api/nodes/"+meta.NodeID+"/harness-launch-config", "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET local status = %d, body = %s", getRec.Code, getRec.Body.String())
	}
	if strings.Contains(getRec.Body.String(), `"command":null`) || strings.Contains(getRec.Body.String(), `"env":null`) {
		t.Fatalf("GET local emitted null command/env: %s", getRec.Body.String())
	}
	var got struct {
		Harnesses []struct {
			Harness       string            `json:"harness"`
			DefaultBinary string            `json:"defaultBinary"`
			Command       []string          `json:"command"`
			Env           map[string]string `json:"env"`
		} `json:"harnesses"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal GET local: %v", err)
	}
	if len(got.Harnesses) != 2 || got.Harnesses[0].Harness != "agy" || got.Harnesses[1].Harness != "codex" {
		t.Fatalf("unexpected local harnesses: %+v", got.Harnesses)
	}
	if got.Harnesses[0].Command == nil || got.Harnesses[0].Env == nil {
		t.Fatalf("expected non-nil empty command/env: %+v", got.Harnesses[0])
	}

	// Local PUT via "local" alias updates config and applies to driver.
	putBody := `{"harnesses":{"agy":{"command":["proxychains4","-q","agy"],"env":{"HTTPS_PROXY":"http://127.0.0.1:8080"}}}}`
	putRec := doReq(http.MethodPut, "/api/nodes/local/harness-launch-config", putBody)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT local status = %d, body = %s", putRec.Code, putRec.Body.String())
	}
	if err := json.Unmarshal(putRec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal PUT local: %v", err)
	}
	if !slices.Equal(got.Harnesses[0].Command, []string{"proxychains4", "-q", "agy"}) ||
		got.Harnesses[0].Env["HTTPS_PROXY"] != "http://127.0.0.1:8080" {
		t.Fatalf("unexpected local PUT response: %+v", got.Harnesses[0])
	}
	if got.Harnesses[1].Command == nil || len(got.Harnesses[1].Command) != 0 || got.Harnesses[1].Env == nil || len(got.Harnesses[1].Env) != 0 {
		t.Fatalf("codex should have non-nil empty command/env: %+v", got.Harnesses[1])
	}

	// Local GET reflects persisted update.
	getRec2 := doReq(http.MethodGet, "/api/nodes/"+meta.NodeID+"/harness-launch-config", "")
	if getRec2.Code != http.StatusOK {
		t.Fatalf("GET local #2 status = %d, body = %s", getRec2.Code, getRec2.Body.String())
	}
	if err := json.Unmarshal(getRec2.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal GET local #2: %v", err)
	}
	if !slices.Equal(got.Harnesses[0].Command, []string{"proxychains4", "-q", "agy"}) {
		t.Fatalf("GET local #2 did not persist update: %+v", got.Harnesses[0])
	}

	// Invalid local payloads return 400.
	invalidBodies := []string{
		`{}`,
		`{"harnesses":null}`,
		`{invalid`,
		`{"harnesses":{"unknown":{"command":["unknown"]}}}`,
		`{"harnesses":{"agy":{"env":{"ZAVOD_WATCHDOG_MODE":"1"}}}}`,
	}
	for _, bad := range invalidBodies {
		rec := doReq(http.MethodPut, "/api/nodes/"+meta.NodeID+"/harness-launch-config", bad)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("PUT invalid %s status = %d, want 400 (body=%s)", bad, rec.Code, rec.Body.String())
		}
	}

	// Remote GET emits non-null arrays/maps even when mock router leaves nil slices/maps.
	remGet := doReq(http.MethodGet, "/api/nodes/remote-node/harness-launch-config", "")
	if remGet.Code != http.StatusOK {
		t.Fatalf("GET remote status = %d, body = %s", remGet.Code, remGet.Body.String())
	}
	if strings.Contains(remGet.Body.String(), `"command":null`) || strings.Contains(remGet.Body.String(), `"env":null`) {
		t.Fatalf("GET remote emitted null command/env: %s", remGet.Body.String())
	}

	// Remote PUT roundtrip.
	remPut := doReq(http.MethodPut, "/api/nodes/remote-node/harness-launch-config", `{"harnesses":{"codex":{"command":["corp-wrap","codex"],"env":{"ALL_PROXY":"socks5://127.0.0.1:1080"}}}}`)
	if remPut.Code != http.StatusOK {
		t.Fatalf("PUT remote status = %d, body = %s", remPut.Code, remPut.Body.String())
	}
	if err := json.Unmarshal(remPut.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal PUT remote: %v", err)
	}
	if !slices.Equal(got.Harnesses[1].Command, []string{"corp-wrap", "codex"}) ||
		got.Harnesses[1].Env["ALL_PROXY"] != "socks5://127.0.0.1:1080" {
		t.Fatalf("unexpected remote PUT response: %+v", got.Harnesses[1])
	}

	// Offline remote node -> 503.
	offlineRec := doReq(http.MethodGet, "/api/nodes/missing-node/harness-launch-config", "")
	if offlineRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET offline remote status = %d, want 503 (body=%s)", offlineRec.Code, offlineRec.Body.String())
	}
}

func TestHTTPHarnessLaunchConfig_UnsupportedEngineAndPeers(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "zavod.db"))
	if err != nil {
		t.Fatalf("store.OpenSeeded: %v", err)
	}
	defer func() { _ = st.Close() }()

	eng, err := engine.New(engine.Config{Store: st})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	t.Run("unsupported local engine returns 400", func(t *testing.T) {
		srv, err := NewServer(ServerConfig{
			Engine: &unsupportedHarnessLaunchEngine{EngineService: eng},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		router := chi.NewRouter()
		MountOpenAPI(router, srv)

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/local/harness-launch-config", nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("nil peers returns 503 and unsupported peer router returns 400", func(t *testing.T) {
		srvNoPeers, err := NewServer(ServerConfig{Engine: eng})
		if err != nil {
			t.Fatalf("NewServer(nil peers): %v", err)
		}
		r1 := chi.NewRouter()
		MountOpenAPI(r1, srvNoPeers)
		rec1 := httptest.NewRecorder()
		r1.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/nodes/other-node/harness-launch-config", nil))
		if rec1.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil peers status = %d, want 503", rec1.Code)
		}

		srvUnsupPeers, err := NewServer(ServerConfig{
			Engine: eng,
			Peers:  &unsupportedHarnessLaunchPeerRouter{},
		})
		if err != nil {
			t.Fatalf("NewServer(unsupported peers): %v", err)
		}
		r2 := chi.NewRouter()
		MountOpenAPI(r2, srvUnsupPeers)
		rec2 := httptest.NewRecorder()
		r2.ServeHTTP(rec2, httptest.NewRequest(http.MethodPut, "/api/nodes/other-node/harness-launch-config", strings.NewReader(`{"harnesses":{}}`)))
		if rec2.Code != http.StatusBadRequest {
			t.Fatalf("unsupported peers status = %d, want 400 (body=%s)", rec2.Code, rec2.Body.String())
		}
	})
}
