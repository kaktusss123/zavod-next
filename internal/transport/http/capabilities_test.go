package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

type stubCapsEngine struct {
	domain.EngineService
	nodeInfoCalls atomic.Int32
	refreshCalls  atomic.Int32
}

func (e *stubCapsEngine) NodeInfo(context.Context) (domain.NodeInfo, error) {
	e.nodeInfoCalls.Add(1)
	return domain.NodeInfo{
		NodeID: "local-1",
		Name:   "Local",
		Role:   domain.NodeRoleHub,
		State:  domain.NodeStateOnline,
		Capabilities: []domain.Capabilities{
			{
				Harness:         "codex",
				Availability:    domain.HarnessReady,
				Models:          []domain.ModelInfo{{ID: "cached-model", DisplayName: "Cached"}},
				PermissionModes: []string{"read-only", "on-request"},
				PermissionModeKinds: map[string]domain.PermissionModeKind{
					"read-only":  domain.PermissionModeKindReadOnly,
					"on-request": domain.PermissionModeKindWorkspaceOnRequest,
				},
			},
		},
	}, nil
}

func (e *stubCapsEngine) RefreshNodeInfo(context.Context) (domain.NodeInfo, error) {
	e.refreshCalls.Add(1)
	return domain.NodeInfo{
		NodeID: "local-1",
		Name:   "Local",
		Role:   domain.NodeRoleHub,
		State:  domain.NodeStateOnline,
		Capabilities: []domain.Capabilities{
			{
				Harness:         "codex",
				Availability:    domain.HarnessReady,
				Models:          []domain.ModelInfo{{ID: "fresh-model", DisplayName: "Fresh"}},
				PermissionModes: []string{"read-only", "on-request", "auto", "never"},
				PermissionModeKinds: map[string]domain.PermissionModeKind{
					"read-only":  domain.PermissionModeKindReadOnly,
					"on-request": domain.PermissionModeKindWorkspaceOnRequest,
					"auto":       domain.PermissionModeKindAutomatic,
					"never":      domain.PermissionModeKindUnrestricted,
				},
			},
		},
	}, nil
}

func (e *stubCapsEngine) SubscribeCapabilities(context.Context) (domain.CapabilitiesSubscription, error) {
	return nil, domain.ErrUnsupportedCapability
}

type stubCapsPeerRouter struct {
	PeerRouter
	listCalls    atomic.Int32
	refreshCalls atomic.Int32
}

func (p *stubCapsPeerRouter) ListPeerCatalogs(context.Context) ([]domain.NodeInfo, error) {
	p.listCalls.Add(1)
	return []domain.NodeInfo{{
		NodeID: "peer-1",
		Name:   "Peer",
		Role:   domain.NodeRoleNode,
		State:  domain.NodeStateOnline,
		Capabilities: []domain.Capabilities{{
			Harness:      "codex",
			Availability: domain.HarnessReady,
			Models:       []domain.ModelInfo{{ID: "peer-cached", DisplayName: "Peer Cached"}},
		}},
	}}, nil
}

func (p *stubCapsPeerRouter) RefreshPeerCatalogs(context.Context) ([]domain.NodeInfo, error) {
	p.refreshCalls.Add(1)
	return []domain.NodeInfo{{
		NodeID: "peer-1",
		Name:   "Peer",
		Role:   domain.NodeRoleNode,
		State:  domain.NodeStateOnline,
		Capabilities: []domain.Capabilities{{
			Harness:      "codex",
			Availability: domain.HarnessReady,
			Models:       []domain.ModelInfo{{ID: "peer-fresh", DisplayName: "Peer Fresh"}},
		}},
	}}, nil
}

func TestHTTPListNodesRefreshQueryParam(t *testing.T) {
	t.Parallel()
	eng := &stubCapsEngine{}
	peers := &stubCapsPeerRouter{}
	srv, err := NewServer(ServerConfig{Engine: eng, Peers: peers})
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	MountOpenAPI(r, srv)

	// 1. Default GET /api/nodes uses normal SWR paths.
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes status = %d, body = %s", rec1.Code, rec1.Body.String())
	}
	var resp1 api.ListNodesResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if eng.nodeInfoCalls.Load() != 1 || eng.refreshCalls.Load() != 0 || peers.listCalls.Load() != 1 || peers.refreshCalls.Load() != 0 {
		t.Fatalf("unexpected call counts for normal GET: local=(%d,%d) peers=(%d,%d)",
			eng.nodeInfoCalls.Load(), eng.refreshCalls.Load(), peers.listCalls.Load(), peers.refreshCalls.Load())
	}
	if len(resp1.Nodes) != 2 || resp1.Nodes[0].Capabilities[0].Models[0].Id != "cached-model" ||
		resp1.Nodes[0].Capabilities[0].PermissionModeKinds["read-only"] != api.PermissionModeKindReadOnly {
		t.Fatalf("unexpected normal response: %+v", resp1)
	}

	// 2. GET /api/nodes?refresh=true invokes RefreshNodeInfo and RefreshPeerCatalogs.
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/nodes?refresh=true", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes?refresh=true status = %d, body = %s", rec2.Code, rec2.Body.String())
	}
	var resp2 api.ListNodesResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if eng.refreshCalls.Load() != 1 || peers.refreshCalls.Load() != 1 {
		t.Fatalf("expected forced refresh calls: local=%d peers=%d", eng.refreshCalls.Load(), peers.refreshCalls.Load())
	}
	if len(resp2.Nodes) != 2 || resp2.Nodes[0].Capabilities[0].Models[0].Id != "fresh-model" ||
		resp2.Nodes[1].Capabilities[0].Models[0].Id != "peer-fresh" {
		t.Fatalf("unexpected refreshed response: %+v", resp2)
	}
}
