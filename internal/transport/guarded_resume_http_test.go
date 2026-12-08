package transport_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

func TestHTTPAndPeerGuardedResumeEndToEnd(t *testing.T) {
	hubNode, hubDrv := newSteerTestNode(t, "hub-gr", "Hub", domain.NodeRoleHub)
	workNode, workDrv := newSteerTestNode(t, "work-gr", "Work", domain.NodeRoleNode)

	hubSrv, err := transport.NewServer(transport.Config{
		Engine:    hubNode.engine,
		AuthStore: hubNode.store,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hubSrv.Close() })
	hubHTTP := httptest.NewServer(hubSrv)
	t.Cleanup(hubHTTP.Close)

	cred := pairNodeViaHTTP(t, hubHTTP.URL, "work-gr", "Work")
	peerClient, err := peer.NewClient(peer.ClientConfig{
		HubURL: hubHTTP.URL, Credential: cred, Engine: workNode.engine,
		BaseBackoff: 50 * time.Millisecond, MaxBackoff: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	peerCtx, cancelPeer := context.WithCancel(context.Background())
	peerDone := make(chan struct{})
	go func() { defer close(peerDone); _ = peerClient.Run(peerCtx) }()
	t.Cleanup(func() { cancelPeer(); <-peerDone })
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWait()
	if err := peerClient.WaitConnected(waitCtx); err != nil {
		t.Fatal(err)
	}
	waitHubPeerOnline(t, hubSrv.PeerHub, "work-gr")

	// 1. GET /api/nodes advertises supportsGuardedResume=true on both local and remote nodes.
	status, raw := httpJSON(t, http.MethodGet, hubHTTP.URL+"/api/nodes", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/nodes: %d %s", status, raw)
	}
	var nodesResp api.ListNodesResponse
	if err := json.Unmarshal(raw, &nodesResp); err != nil {
		t.Fatal(err)
	}
	for _, n := range nodesResp.Nodes {
		if n.SupportsGuardedResume == nil || !*n.SupportsGuardedResume {
			t.Fatalf("node %s missing supportsGuardedResume=true: %+v", n.NodeId, n)
		}
	}

	// 2. Unauthenticated non-loopback request returns 401 Unauthorized.
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/nodes/local/sessions/s-1/queue/resume-guarded", strings.NewReader(`{"nodeEpoch":"ep-1","seq":1}`))
	unauthReq.RemoteAddr = "203.0.113.10:12345"
	unauthReq.Header.Set("Content-Type", "application/json")
	unauthRec := httptest.NewRecorder()
	hubSrv.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated resume-guarded status=%d body=%s, want 401", unauthRec.Code, unauthRec.Body.String())
	}

	// 3. Offline remote node returns 503 NodeOffline.
	if status, raw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/offline-node/sessions/s-1/queue/resume-guarded", nil, map[string]any{
		"nodeEpoch": "ep-1", "seq": 1,
	}); status != http.StatusServiceUnavailable {
		t.Fatalf("offline resume-guarded status=%d body=%s, want 503", status, raw)
	}

	for _, tc := range []struct {
		nodeID string
		node   *testNode
		drv    *controllableSteerDriver
	}{{"local", hubNode, hubDrv}, {"work-gr", workNode, workDrv}} {
		t.Run(tc.nodeID, func(t *testing.T) {
			status, raw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/"+tc.nodeID+"/sessions", map[string]string{
				"Idempotency-Key": "create-gr-" + tc.nodeID,
			}, map[string]any{"title": "GR " + tc.nodeID, "harness": "codex"})
			if status != http.StatusCreated {
				t.Fatalf("create session: %d %s", status, raw)
			}
			var created api.CreateSessionResponse
			if err := json.Unmarshal(raw, &created); err != nil {
				t.Fatal(err)
			}
			sessID := created.Session.Id
			baseURL := hubHTTP.URL + "/api/nodes/" + tc.nodeID + "/sessions/" + sessID
			guardedURL := baseURL + "/queue/resume-guarded"
			legacyURL := baseURL + "/queue/resume"

			// Pause session and enqueue a message.
			if status, raw := httpJSON(t, http.MethodPost, baseURL+"/stop", nil, nil); status != http.StatusOK {
				t.Fatalf("stop: %d %s", status, raw)
			}
			if status, raw := httpJSON(t, http.MethodPost, baseURL+"/input", map[string]string{
				"Idempotency-Key": "enq-gr-" + tc.nodeID,
			}, map[string]any{"mode": "queue", "text": "guarded queued message"}); status != http.StatusOK {
				t.Fatalf("enqueue: %d %s", status, raw)
			}

			snap1, err := tc.node.store.ReadSessionSnapshot(context.Background(), sessID)
			if err != nil {
				t.Fatal(err)
			}

			// Missing or invalid fields return 400 Bad Request and do not unpause or dispatch.
			for _, badBody := range []map[string]any{
				{},
				{"nodeEpoch": ""},
				{"nodeEpoch": snap1.NodeEpoch},
				{"nodeEpoch": snap1.NodeEpoch, "seq": 0},
				{"seq": snap1.Seq},
			} {
				if status, raw := httpJSON(t, http.MethodPost, guardedURL, nil, badBody); status != http.StatusBadRequest {
					t.Fatalf("bad body %v: status=%d body=%s, want 400", badBody, status, raw)
				}
			}
			if tc.drv.sendCount(sessID) != 0 {
				t.Fatalf("invalid guarded resume dispatched message")
			}

			// Repeated Stop invalidates snap1 cursor -> 409 Conflict, no dispatch.
			if status, raw := httpJSON(t, http.MethodPost, baseURL+"/stop", nil, nil); status != http.StatusOK {
				t.Fatalf("repeat stop: %d %s", status, raw)
			}
			if status, raw := httpJSON(t, http.MethodPost, guardedURL, nil, map[string]any{
				"nodeEpoch": snap1.NodeEpoch, "seq": snap1.Seq,
			}); status != http.StatusConflict {
				t.Fatalf("stale guarded resume status=%d body=%s, want 409", status, raw)
			}
			if tc.drv.sendCount(sessID) != 0 {
				t.Fatalf("stale guarded resume dispatched message")
			}

			// Fresh cursor succeeds (200 {ok: true}) and dispatches once.
			snap2, err := tc.node.store.ReadSessionSnapshot(context.Background(), sessID)
			if err != nil {
				t.Fatal(err)
			}
			if status, raw := httpJSON(t, http.MethodPost, guardedURL, nil, map[string]any{
				"nodeEpoch": snap2.NodeEpoch, "seq": snap2.Seq,
			}); status != http.StatusOK {
				t.Fatalf("fresh guarded resume status=%d body=%s, want 200", status, raw)
			}
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) && tc.drv.sendCount(sessID) < 1 {
				time.Sleep(10 * time.Millisecond)
			}
			if got := tc.drv.sendCount(sessID); got != 1 {
				t.Fatalf("sendCount = %d, want 1", got)
			}

			// Taint the live process -> NeedsRestart pauses queue -> guarded resume returns 409 with details.reason = "restart_required".
			if !tc.drv.markNeedsRestart(sessID) {
				t.Fatal("expected live driver session to mark NeedsRestart")
			}
			tc.drv.completeTurn(sessID)
			deadline = time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				s, err := tc.node.store.GetSession(context.Background(), sessID)
				if err == nil && s.QueuePaused {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			snapTainted, err := tc.node.store.ReadSessionSnapshot(context.Background(), sessID)
			if err != nil {
				t.Fatal(err)
			}
			if !snapTainted.Session.QueuePaused {
				t.Fatal("timed out waiting for queuePaused=true after NeedsRestart")
			}
			status, raw = httpJSON(t, http.MethodPost, guardedURL, nil, map[string]any{
				"nodeEpoch": snapTainted.NodeEpoch, "seq": snapTainted.Seq,
			})
			if status != http.StatusConflict {
				t.Fatalf("tainted guarded resume status=%d body=%s, want 409", status, raw)
			}
			var errResp api.ErrorResponse
			if err := json.Unmarshal(raw, &errResp); err != nil || errResp.Code != api.ErrorCodeConflict ||
				errResp.Details["reason"] != string(domain.ConflictReasonRestartRequired) {
				t.Fatalf("unexpected restart_required error response: %+v (%v)", errResp, err)
			}

			// Legacy POST .../queue/resume remains compatible after RestartSession.
			if status, raw := httpJSON(t, http.MethodPost, baseURL+"/restart", nil, nil); status != http.StatusOK {
				t.Fatalf("restart: %d %s", status, raw)
			}
			if status, raw := httpJSON(t, http.MethodPost, legacyURL, nil, nil); status != http.StatusOK {
				t.Fatalf("legacy resume after restart: %d %s", status, raw)
			}
		})
	}
}
