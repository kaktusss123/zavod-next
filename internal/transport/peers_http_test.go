package transport_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

type peersAPIResponse struct {
	LocalNode struct {
		NodeID string `json:"nodeId"`
		Name   string `json:"name"`
		Role   string `json:"role"`
	} `json:"localNode"`
	Inbound []struct {
		PeerID     string     `json:"peerId"`
		Name       string     `json:"name"`
		Online     bool       `json:"online"`
		LastSeenAt *time.Time `json:"lastSeenAt,omitempty"`
	} `json:"inbound"`
	Outbound []peer.OutboundPeerStatus `json:"outbound"`
}

func startPeerHTTPNode(t *testing.T, nodeID, name string, role domain.NodeRole, withOutbound bool) (*transport.Server, *httptest.Server, *peer.OutboundManager) {
	t.Helper()
	node := newTestNode(t, nodeID, name, role)
	srv, err := transport.NewServer(transport.Config{
		Engine:           node.engine,
		AuthStore:        node.store,
		PeerPingInterval: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer %s: %v", nodeID, err)
	}

	var mgr *peer.OutboundManager
	if withOutbound {
		mgr, err = peer.NewOutboundManager(peer.OutboundManagerConfig{
			DataDir:     t.TempDir(),
			Engine:      node.engine,
			Hub:         srv.PeerHub,
			BaseBackoff: 20 * time.Millisecond,
			MaxBackoff:  100 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewOutboundManager %s: %v", nodeID, err)
		}
		srv.SetOutboundManager(mgr)
		if err := mgr.Start(context.Background()); err != nil {
			t.Fatalf("mgr.Start %s: %v", nodeID, err)
		}
	}

	httpSrv := httptest.NewServer(srv)
	t.Cleanup(func() {
		if mgr != nil {
			_ = mgr.Close()
		}
		httpSrv.Close()
		_ = srv.Close()
	})
	return srv, httpSrv, mgr
}

func TestPeersHTTPAPIAndBidirectionalConnect(t *testing.T) {
	srvA, httpA, _ := startPeerHTTPNode(t, "node-a", "Home Hub", domain.NodeRoleHub, true)
	srvB, httpB, _ := startPeerHTTPNode(t, "node-b", "Work Laptop", domain.NodeRoleLocal, true)
	_, httpNoOutbound, _ := startPeerHTTPNode(t, "node-c", "No Outbound", domain.NodeRoleLocal, false)

	// 1. Initial GET /api/peers on B returns localNode and empty arrays.
	status, raw := httpJSON(t, http.MethodGet, httpB.URL+"/api/peers", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/peers status=%d body=%s", status, string(raw))
	}
	var initial peersAPIResponse
	if err := json.Unmarshal(raw, &initial); err != nil {
		t.Fatalf("decode initial GET /api/peers: %v", err)
	}
	if initial.LocalNode.NodeID != "node-b" || initial.LocalNode.Name != "Work Laptop" || initial.LocalNode.Role != "local" {
		t.Fatalf("unexpected localNode: %+v", initial.LocalNode)
	}
	if len(initial.Inbound) != 0 || len(initial.Outbound) != 0 {
		t.Fatalf("expected empty inbound/outbound initially, got %+v", initial)
	}

	// 2. POST /api/peers/connect returns 400 when OutboundManager is nil.
	status, _ = httpJSON(t, http.MethodPost, httpNoOutbound.URL+"/api/peers/connect", nil, map[string]string{
		"hubUrl": httpA.URL,
		"token":  "some-token",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("connect without OutboundManager status=%d, want 400", status)
	}

	// 3. POST /api/peers/connect validates invalid hubUrl -> 400.
	status, _ = httpJSON(t, http.MethodPost, httpB.URL+"/api/peers/connect", nil, map[string]string{
		"hubUrl": "ftp://invalid.example",
		"token":  "tok",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("connect invalid URL status=%d, want 400", status)
	}

	// 4. POST /api/peers/connect rejects self-connect -> 400.
	status, invSelfRaw := httpJSON(t, http.MethodPost, httpB.URL+"/api/peer/invites", nil, auth.CreatePeerInviteRequest{
		Name: "Self",
	})
	if status != http.StatusCreated {
		t.Fatalf("create self invite status=%d body=%s", status, string(invSelfRaw))
	}
	var selfInv auth.CreatePeerInviteResponse
	if err := json.Unmarshal(invSelfRaw, &selfInv); err != nil {
		t.Fatal(err)
	}
	status, selfConnRaw := httpJSON(t, http.MethodPost, httpB.URL+"/api/peers/connect", nil, map[string]string{
		"hubUrl": httpB.URL,
		"token":  selfInv.Token,
	})
	if status != http.StatusBadRequest {
		t.Fatalf("self-connect status=%d body=%s, want 400", status, string(selfConnRaw))
	}

	// 5. Create invite on A, then hot-connect B -> A via POST /api/peers/connect.
	status, invARaw := httpJSON(t, http.MethodPost, httpA.URL+"/api/peer/invites", nil, auth.CreatePeerInviteRequest{
		Name: "Work Laptop",
	})
	if status != http.StatusCreated {
		t.Fatalf("create invite on A status=%d body=%s", status, string(invARaw))
	}
	var invA auth.CreatePeerInviteResponse
	if err := json.Unmarshal(invARaw, &invA); err != nil {
		t.Fatal(err)
	}

	status, connRaw := httpJSON(t, http.MethodPost, httpB.URL+"/api/peers/connect", nil, map[string]string{
		"hubUrl": httpA.URL,
		"token":  invA.Token,
	})
	if status != http.StatusCreated {
		t.Fatalf("POST /api/peers/connect status=%d body=%s, want 201", status, string(connRaw))
	}
	var connResp peer.OutboundPeerStatus
	if err := json.Unmarshal(connRaw, &connResp); err != nil {
		t.Fatalf("decode connect response: %v", err)
	}
	if connResp.ID == "" || !connResp.Online || connResp.HubNodeID != "node-a" || connResp.Name != "Home Hub" || connResp.LastError != "" {
		t.Fatalf("unexpected connect response: %+v", connResp)
	}

	waitHubPeerOnline(t, srvA.PeerHub, "node-b")
	waitHubPeerOnline(t, srvB.PeerHub, "node-a")

	// 6. Verify GET /api/peers on both A and B.
	status, peersARaw := httpJSON(t, http.MethodGet, httpA.URL+"/api/peers", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET A /api/peers status=%d", status)
	}
	var peersA peersAPIResponse
	if err := json.Unmarshal(peersARaw, &peersA); err != nil {
		t.Fatal(err)
	}
	if len(peersA.Inbound) != 1 || peersA.Inbound[0].PeerID != "node-b" || !peersA.Inbound[0].Online {
		t.Fatalf("unexpected A inbound peers: %+v", peersA.Inbound)
	}

	status, peersBRaw := httpJSON(t, http.MethodGet, httpB.URL+"/api/peers", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET B /api/peers status=%d", status)
	}
	var peersB peersAPIResponse
	if err := json.Unmarshal(peersBRaw, &peersB); err != nil {
		t.Fatal(err)
	}
	if len(peersB.Outbound) != 1 || peersB.Outbound[0].ID == "" || peersB.Outbound[0].HubNodeID != "node-a" || !peersB.Outbound[0].Online {
		t.Fatalf("unexpected B outbound peers: %+v", peersB.Outbound)
	}

	// 7. Verify B can see A in GET /api/nodes and proxy REST commands to A over the bidirectional tunnel.
	status, nodesBRaw := httpJSON(t, http.MethodGet, httpB.URL+"/api/nodes", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET B /api/nodes status=%d", status)
	}
	var nodesB api.ListNodesResponse
	if err := json.Unmarshal(nodesBRaw, &nodesB); err != nil {
		t.Fatal(err)
	}
	var foundA bool
	for _, n := range nodesB.Nodes {
		if n.NodeId == "node-a" && n.State == api.NodeStateOnline {
			foundA = true
		}
	}
	if !foundA {
		t.Fatalf("expected node-a online in B /api/nodes, got %+v", nodesB.Nodes)
	}

	title := "Created on A via B REST"
	status, sessRaw := httpJSON(t, http.MethodPost, httpB.URL+"/api/nodes/node-a/sessions", map[string]string{
		"Idempotency-Key": "idem-b-to-a-1",
	}, api.CreateSessionRequest{
		Harness: "codex",
		Title:   &title,
	})
	if status != http.StatusCreated {
		t.Fatalf("POST B /api/nodes/node-a/sessions status=%d body=%s", status, string(sessRaw))
	}

	// 8. Invalid direction query returns 400.
	status, _ = httpJSON(t, http.MethodDelete, httpB.URL+"/api/peers/node-a?direction=sideways", nil, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("DELETE invalid direction status=%d, want 400", status)
	}

	// 9. DELETE B /api/peers/node-a?direction=outbound disconnects outbound peer cleanly.
	status, _ = httpJSON(t, http.MethodDelete, httpB.URL+"/api/peers/node-a?direction=outbound", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("DELETE B outbound status=%d, want 200", status)
	}
	status, peersBAfterRaw := httpJSON(t, http.MethodGet, httpB.URL+"/api/peers", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET B /api/peers after disconnect status=%d", status)
	}
	var peersBAfter peersAPIResponse
	if err := json.Unmarshal(peersBAfterRaw, &peersBAfter); err != nil {
		t.Fatal(err)
	}
	if len(peersBAfter.Outbound) != 0 {
		t.Fatalf("expected 0 outbound peers after disconnect, got %+v", peersBAfter.Outbound)
	}

	// 10. DELETE A /api/peers/node-b?direction=inbound revokes inbound peer and filters it from GET /api/peers.
	status, _ = httpJSON(t, http.MethodDelete, httpA.URL+"/api/peers/node-b?direction=inbound", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("DELETE A inbound status=%d, want 200", status)
	}
	status, peersAAfterRaw := httpJSON(t, http.MethodGet, httpA.URL+"/api/peers", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET A /api/peers after revoke status=%d", status)
	}
	var peersAAfter peersAPIResponse
	if err := json.Unmarshal(peersAAfterRaw, &peersAAfter); err != nil {
		t.Fatal(err)
	}
	if len(peersAAfter.Inbound) != 0 {
		t.Fatalf("expected revoked peer to be filtered from A inbound peers, got %+v", peersAAfter.Inbound)
	}

	// 11. Re-connect and test direction="" (omitted) backward compatibility on both outbound and inbound.
	status, invA2Raw := httpJSON(t, http.MethodPost, httpA.URL+"/api/peer/invites", nil, auth.CreatePeerInviteRequest{
		Name: "Work Laptop 2",
	})
	if status != http.StatusCreated {
		t.Fatalf("create second invite status=%d", status)
	}
	var invA2 auth.CreatePeerInviteResponse
	if err := json.Unmarshal(invA2Raw, &invA2); err != nil {
		t.Fatal(err)
	}
	status, _ = httpJSON(t, http.MethodPost, httpB.URL+"/api/peers/connect", nil, map[string]string{
		"hubUrl": httpA.URL,
		"token":  invA2.Token,
	})
	if status != http.StatusCreated {
		t.Fatalf("reconnect status=%d, want 201", status)
	}
	waitHubPeerOnline(t, srvB.PeerHub, "node-a")

	// DELETE without direction query disconnects outbound on B.
	status, _ = httpJSON(t, http.MethodDelete, httpB.URL+"/api/peers/node-a", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("DELETE B without direction status=%d, want 200", status)
	}
	// Second DELETE on B without direction returns 404.
	status, _ = httpJSON(t, http.MethodDelete, httpB.URL+"/api/peers/node-a", nil, nil)
	if status != http.StatusNotFound {
		t.Fatalf("second DELETE B status=%d, want 404", status)
	}
	// DELETE without direction query revokes inbound on A.
	status, _ = httpJSON(t, http.MethodDelete, httpA.URL+"/api/peers/node-b", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("DELETE A without direction status=%d, want 200", status)
	}
}
