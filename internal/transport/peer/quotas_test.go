package peer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	httpapi "github.com/kaktusss123/zavod-next/internal/transport/http"
)

type quotasTestEngine struct {
	domain.EngineService
	nodeID    string
	forceSeen atomic.Int32
	calls     atomic.Int32
}

func (e *quotasTestEngine) NodeInfo(ctx context.Context) (domain.NodeInfo, error) {
	info, err := e.EngineService.NodeInfo(ctx)
	if err != nil {
		return domain.NodeInfo{}, err
	}
	info.SupportsQuotas = true
	return info, nil
}

func (e *quotasTestEngine) GetNodeQuotas(_ context.Context, force bool) (domain.NodeQuotas, error) {
	e.calls.Add(1)
	if force {
		e.forceSeen.Add(1)
	}
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	return domain.NodeQuotas{
		FetchedAt: now,
		Harnesses: []domain.HarnessQuota{
			{
				Harness:   "codex",
				Status:    domain.QuotaStatusOK,
				PlanType:  "pro",
				AccountID: "acc-" + e.nodeID,
				FetchedAt: now,
				Pools: []domain.QuotaPool{{
					ID:        "codex",
					Name:      "Codex",
					IsPrimary: true,
					Windows: []domain.QuotaWindow{{
						Kind:             domain.QuotaWindowKindWeekly,
						RemainingPercent: 76,
						UsedPercent:      24,
						DurationMinutes:  10080,
					}},
				}},
			},
		},
	}, nil
}

func TestNodeQuotasHTTPAndPeerRPC(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	t.Run("routes local and capable remote peer and forwards force flag", func(t *testing.T) {
		a := newBidirTestNode(t, "node-a", "Node A", domain.NodeRoleHub)
		b := newBidirTestNode(t, "node-b", "Node B", domain.NodeRoleNode)
		local := &quotasTestEngine{EngineService: a.engine, nodeID: "node-a"}
		remote := &quotasTestEngine{EngineService: b.engine, nodeID: "node-b"}

		_, token, err := a.authSvc.CreatePeerInvite(ctx, "Node B", 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		_, cred, err := a.authSvc.JoinPeer(ctx, token, "node-b", "Node B")
		if err != nil {
			t.Fatal(err)
		}
		clientCtx, cancelClient := context.WithCancel(ctx)
		client, err := NewClient(ClientConfig{HubURL: a.server.URL, Credential: cred, Engine: remote})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); _ = client.Run(clientCtx) }()
		t.Cleanup(func() { cancelClient(); <-done })
		if err := client.WaitConnected(ctx); err != nil {
			t.Fatal(err)
		}
		waitForPeerState(t, a.hub, "node-b", true)

		peers, err := a.hub.ListPeerNodes(ctx)
		if err != nil || len(peers) != 1 || !peers[0].SupportsQuotas {
			t.Fatalf("ListPeerNodes = (%+v, %v), want SupportsQuotas=true", peers, err)
		}

		srv, err := httpapi.NewServer(httpapi.ServerConfig{Engine: local, Peers: a.hub})
		if err != nil {
			t.Fatal(err)
		}
		router := chi.NewRouter()
		httpapi.MountOpenAPI(router, srv)

		// /api/nodes advertises supportsQuotas on both local and remote nodes.
		nodesRec := httptest.NewRecorder()
		router.ServeHTTP(nodesRec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/nodes", nil))
		if nodesRec.Code != http.StatusOK {
			t.Fatalf("GET /api/nodes = %d: %s", nodesRec.Code, nodesRec.Body.String())
		}
		var nodesResp api.ListNodesResponse
		if err := json.Unmarshal(nodesRec.Body.Bytes(), &nodesResp); err != nil {
			t.Fatalf("decode /api/nodes: %v", err)
		}
		if len(nodesResp.Nodes) != 2 {
			t.Fatalf("nodes len = %d, want 2", len(nodesResp.Nodes))
		}
		for _, n := range nodesResp.Nodes {
			if n.SupportsQuotas == nil || !*n.SupportsQuotas {
				t.Fatalf("node %s supportsQuotas = %v, want true", n.NodeId, n.SupportsQuotas)
			}
		}

		getQuotas := func(path string, wantStatus int) api.NodeQuotasResponse {
			t.Helper()
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
			if rec.Code != wantStatus {
				t.Fatalf("GET %s = %d, want %d: %s", path, rec.Code, wantStatus, rec.Body.String())
			}
			if wantStatus != http.StatusOK {
				return api.NodeQuotasResponse{}
			}
			var out api.NodeQuotasResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode %s: %v", path, err)
			}
			return out
		}

		qLocal := getQuotas("/api/nodes/local/quotas", http.StatusOK)
		if len(qLocal.Harnesses) != 1 || qLocal.Harnesses[0].AccountId == nil || *qLocal.Harnesses[0].AccountId != "acc-node-a" {
			t.Fatalf("local quotas = %+v", qLocal)
		}
		if local.forceSeen.Load() != 0 {
			t.Fatalf("local forceSeen = %d, want 0", local.forceSeen.Load())
		}

		qRemote := getQuotas("/api/nodes/node-b/quotas?force=true", http.StatusOK)
		if len(qRemote.Harnesses) != 1 || qRemote.Harnesses[0].AccountId == nil || *qRemote.Harnesses[0].AccountId != "acc-node-b" {
			t.Fatalf("remote quotas = %+v", qRemote)
		}
		if remote.forceSeen.Load() != 1 {
			t.Fatalf("remote forceSeen = %d, want 1", remote.forceSeen.Load())
		}

		// Offline peer returns 503 NodeOffline.
		getQuotas("/api/nodes/missing-node/quotas", http.StatusServiceUnavailable)
	})

	t.Run("rejects quota RPC on legacy peer without SupportsQuotas", func(t *testing.T) {
		hub, _ := dialRawPeerWithOpts(t, ctx, "legacy-quota-peer", rawPeerOpts{
			nodeInfo: domain.NodeInfo{
				SupportsFirstSendRecovery: true,
				SupportsQuotas:            false,
			},
		})
		if _, err := hub.GetNodeQuotas(ctx, "legacy-quota-peer", false); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("GetNodeQuotas(legacy) err = %v, want ErrUnsupportedCapability", err)
		}

		// Verify HTTP maps ErrUnsupportedCapability to 400 cleanly.
		a := newBidirTestNode(t, "local-hub", "Local Hub", domain.NodeRoleHub)
		srv, err := httpapi.NewServer(httpapi.ServerConfig{Engine: a.engine, Peers: hub})
		if err != nil {
			t.Fatal(err)
		}
		router := chi.NewRouter()
		httpapi.MountOpenAPI(router, srv)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/nodes/legacy-quota-peer/quotas", nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET legacy peer quotas = %d, want 400: %s", rec.Code, rec.Body.String())
		}
	})
}
