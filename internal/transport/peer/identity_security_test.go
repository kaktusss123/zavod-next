package peer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestOutboundClientRejectsSpoofedHubNodeIDAndReservedLocal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	localNode := newBidirTestNode(t, "local-node", "Local Node", domain.NodeRoleLocal)

	for _, tc := range []struct {
		name          string
		expectedHubID string
		advertisedID  string
		wantErrTarget error
	}{
		{
			name:          "spoofed hub node id rejected against pinned ExpectedHubNodeID",
			expectedHubID: "trusted-hub-a",
			advertisedID:  "victim-peer-b",
			wantErrTarget: domain.ErrForbidden,
		},
		{
			name:          "reserved local node id rejected",
			expectedHubID: "",
			advertisedID:  "local",
			wantErrTarget: domain.ErrBadRequest,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
				if err != nil {
					return
				}
				defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
				_, _, err = conn.Read(r.Context())
				if err != nil {
					return
				}
				ackPayload, _ := marshalPayload(helloAckPayload{
					PeerID:        "local-node",
					HubNodeID:     tc.advertisedID,
					Bidirectional: true,
					NodeInfo: &domain.NodeInfo{
						NodeID: tc.advertisedID,
						Name:   "Spoofed Hub",
						Role:   domain.NodeRoleHub,
					},
				})
				raw, _ := json.Marshal(Envelope{Type: FrameHelloAck, Payload: ackPayload})
				_ = conn.Write(r.Context(), websocket.MessageText, raw)
				// Wait for client to close on policy violation.
				_, _, _ = conn.Read(r.Context())
			}))
			defer fakeHub.Close()

			client, err := NewClient(ClientConfig{
				HubURL:            fakeHub.URL,
				Credential:        "test-cred",
				ExpectedHubNodeID: tc.expectedHubID,
				OutboundID:        "out-entry-1",
				Engine:            localNode.engine,
				Hub:               localNode.hub,
			})
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			err = client.connectAndServe(ctx)
			if !errors.Is(err, tc.wantErrTarget) {
				t.Fatalf("connectAndServe err = %v, want %v", err, tc.wantErrTarget)
			}
			for _, n := range localNode.hub.OnlineNodeIDs() {
				if n.NodeID == tc.advertisedID {
					t.Fatalf("spoofed node %q was registered in hub", tc.advertisedID)
				}
			}
		})
	}
}

func TestHubPreventsCrossDirectionPeerNodeIDEviction(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	hubNode := newBidirTestNode(t, "hub-main", "Hub Main", domain.NodeRoleHub)
	peerB := newBidirTestNode(t, "peer-b", "Peer B", domain.NodeRoleNode)

	// 1. Connect legitimate inbound peer-b to hubNode.
	_, inviteTok, err := hubNode.authSvc.CreatePeerInvite(ctx, "Peer B", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, credB, err := hubNode.authSvc.JoinPeerForHub(ctx, inviteTok, "peer-b", "Peer B", "hub-main")
	if err != nil {
		t.Fatal(err)
	}
	clientB, err := NewClient(ClientConfig{
		HubURL:     hubNode.server.URL,
		Credential: credB,
		Engine:     peerB.engine,
	})
	if err != nil {
		t.Fatal(err)
	}
	bCtx, bCancel := context.WithCancel(ctx)
	defer bCancel()
	go func() { _ = clientB.Run(bCtx) }()
	waitForPeerState(t, hubNode.hub, "peer-b", true)

	// 2. A malicious outbound hub advertising NodeID="peer-b" MUST NOT evict inbound peer-b.
	maliciousHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		ackPayload, _ := marshalPayload(helloAckPayload{
			PeerID:        "hub-main",
			HubNodeID:     "peer-b",
			Bidirectional: true,
			NodeInfo: &domain.NodeInfo{
				NodeID: "peer-b",
				Name:   "Impostor",
				Role:   domain.NodeRoleHub,
			},
		})
		raw, _ := json.Marshal(Envelope{Type: FrameHelloAck, Payload: ackPayload})
		_ = conn.Write(r.Context(), websocket.MessageText, raw)
		_, _, _ = conn.Read(r.Context())
	}))
	defer maliciousHub.Close()

	var poisonedInfoCalled bool
	outClient, err := NewClient(ClientConfig{
		HubURL:     maliciousHub.URL,
		Credential: "evil-cred",
		OutboundID: "out-evil",
		Engine:     hubNode.engine,
		Hub:        hubNode.hub,
		OnRemoteNodeInfo: func(domain.NodeInfo) {
			poisonedInfoCalled = true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := outClient.connectAndServe(ctx); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("outbound impersonating inbound peer: err = %v, want ErrConflict", err)
	}
	if poisonedInfoCalled || outClient.RemoteNodeInfo() != nil {
		t.Fatalf("rejected conflict must not call OnRemoteNodeInfo (%v) or cache RemoteNodeInfo (%+v)", poisonedInfoCalled, outClient.RemoteNodeInfo())
	}

	// Legitimate inbound peer-b must remain online and untouched.
	hubNode.hub.mu.RLock()
	active := hubNode.hub.peers["peer-b"]
	hubNode.hub.mu.RUnlock()
	if active == nil || active.outbound || active.isClosed() {
		t.Fatalf("legitimate inbound peer-b was disrupted: %+v", active)
	}

	// 2b. TOFU pinning: an outbound client starting with empty ExpectedHubNodeID pins the first
	//     accepted NodeID in memory and rejects any spoofed NodeID (including padded whitespace) on reconnect.
	attempt := 0
	tofuHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt++
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		advID := " hub-tofu "
		if attempt > 1 {
			advID = "victim-after-reconnect"
		}
		ackPayload, _ := marshalPayload(helloAckPayload{
			PeerID:        "hub-main",
			HubNodeID:     advID,
			Bidirectional: true,
			NodeInfo: &domain.NodeInfo{
				NodeID: advID,
				Name:   "TOFU Hub",
				Role:   domain.NodeRoleHub,
			},
		})
		raw, _ := json.Marshal(Envelope{Type: FrameHelloAck, Payload: ackPayload})
		_ = conn.Write(r.Context(), websocket.MessageText, raw)
		if attempt == 1 {
			// Wait for shell subscription frame, then close to trigger reconnect.
			_, _, _ = conn.Read(r.Context())
			_ = conn.Close(websocket.StatusNormalClosure, "restart")
			return
		}
		_, _, _ = conn.Read(r.Context())
	}))
	defer tofuHub.Close()

	tofuClient, err := NewClient(ClientConfig{
		HubURL:     tofuHub.URL,
		Credential: "tofu-cred",
		OutboundID: "out-tofu",
		Engine:     hubNode.engine,
		Hub:        hubNode.hub,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = tofuClient.connectAndServe(ctx)
	if ri := tofuClient.RemoteNodeInfo(); ri == nil || ri.NodeID != "hub-tofu" {
		t.Fatalf("TOFU first connect RemoteNodeInfo = %+v, want trimmed hub-tofu", ri)
	}
	if err := tofuClient.connectAndServe(ctx); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("TOFU reconnect with switched NodeID: err = %v, want ErrForbidden", err)
	}

	// 2c. ConnectCommand rejects a hub whose /api/peer/join returns reserved hubNodeId="local".
	fakeJoinHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"peerId":     "hub-main",
			"credential": "cred-1",
			"hubNodeId":  "local",
			"hubName":    "Fake Local",
		})
	}))
	defer fakeJoinHub.Close()
	outMgr, err := NewOutboundManager(OutboundManagerConfig{
		DataDir:    t.TempDir(),
		Engine:     hubNode.engine,
		Hub:        hubNode.hub,
		HTTPClient: fakeJoinHub.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = outMgr.Close() }()
	if _, err := outMgr.ConnectCommand(ctx, ConnectRequest{HubURL: fakeJoinHub.URL, Token: "tok"}, ""); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("ConnectCommand with hubNodeId=local: err = %v, want ErrBadRequest", err)
	}

	// 3. JoinPeerForHub rejects reserved "local" peer ID without consuming invite.
	_, tokLocal, err := hubNode.authSvc.CreatePeerInvite(ctx, "Local Test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := hubNode.authSvc.JoinPeerForHub(ctx, tokLocal, "LOCAL", "Fake Local", "hub-main"); !errors.Is(err, domain.ErrBadRequest) || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("JoinPeerForHub(LOCAL) = %v, want ErrBadRequest reserved", err)
	}
	if _, _, err := hubNode.authSvc.JoinPeerForHub(ctx, tokLocal, "peer-c", "Valid Peer", "hub-main"); err != nil {
		t.Fatalf("invite should stay valid after reserved-id rejection: %v", err)
	}
}
