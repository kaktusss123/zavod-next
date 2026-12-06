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

func TestHTTPAndPeerQueuedMessageVersionEndToEnd(t *testing.T) {
	hubNode := newTestNode(t, "hub-qv", "Hub", domain.NodeRoleHub)
	workNode := newTestNode(t, "work-qv", "Work", domain.NodeRoleNode)

	hubSrv, err := transport.NewServer(transport.Config{
		Engine:    hubNode.engine,
		AuthStore: hubNode.store,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = hubSrv.Close() })
	hubHTTP := httptest.NewServer(hubSrv)
	t.Cleanup(hubHTTP.Close)

	cred := pairNodeViaHTTP(t, hubHTTP.URL, "work-qv", "Work")
	peerClient, err := peer.NewClient(peer.ClientConfig{
		HubURL:      hubHTTP.URL,
		Credential:  cred,
		Engine:      workNode.engine,
		BaseBackoff: 50 * time.Millisecond,
		MaxBackoff:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("peer.NewClient: %v", err)
	}
	peerCtx, cancelPeer := context.WithCancel(context.Background())
	peerDone := make(chan struct{})
	go func() {
		defer close(peerDone)
		_ = peerClient.Run(peerCtx)
	}()
	t.Cleanup(func() {
		cancelPeer()
		<-peerDone
	})
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWait()
	if err := peerClient.WaitConnected(waitCtx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}
	waitHubPeerOnline(t, hubSrv.PeerHub, "work-qv")

	// Unauthenticated non-loopback requests to the versioned routes return 401 Unauthorized.
	for _, tc := range []struct {
		method string
		body   string
	}{
		{http.MethodPatch, `{"text":"blocked"}`},
		{http.MethodDelete, ""},
	} {
		req := httptest.NewRequest(tc.method, "/api/nodes/local/sessions/s-1/queue/m-1/versions/1", strings.NewReader(tc.body))
		req.RemoteAddr = "203.0.113.10:12345"
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		hubSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s status=%d body=%s, want 401", tc.method, rec.Code, rec.Body.String())
		}
	}

	// Offline remote node returns 503 NodeOffline.
	if status, raw := httpJSON(t, http.MethodPatch, hubHTTP.URL+"/api/nodes/offline-node/sessions/s-1/queue/m-1/versions/1", nil, map[string]any{"text": "x"}); status != http.StatusServiceUnavailable {
		t.Fatalf("offline patch status=%d body=%s, want 503", status, raw)
	}
	if status, raw := httpJSON(t, http.MethodDelete, hubHTTP.URL+"/api/nodes/offline-node/sessions/s-1/queue/m-1/versions/1", nil, nil); status != http.StatusServiceUnavailable {
		t.Fatalf("offline delete status=%d body=%s, want 503", status, raw)
	}

	for _, nodeID := range []string{"local", "work-qv"} {
		t.Run(nodeID, func(t *testing.T) {
			createSession := func(cmdKey, title string) string {
				t.Helper()
				status, raw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/"+nodeID+"/sessions", map[string]string{
					"Idempotency-Key": cmdKey,
				}, map[string]any{"title": title, "harness": "codex"})
				if status != http.StatusCreated {
					t.Fatalf("create session %s: %d %s", title, status, raw)
				}
				var created api.CreateSessionResponse
				if err := json.Unmarshal(raw, &created); err != nil {
					t.Fatal(err)
				}
				return created.Session.Id
			}

			sessA := createSession("cmd-create-qv-a-"+nodeID, "QV Session A")
			sessB := createSession("cmd-create-qv-b-"+nodeID, "QV Session B")

			// Pause sessA so queued messages stay pending.
			if status, raw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/"+nodeID+"/sessions/"+sessA+"/stop", nil, nil); status != http.StatusOK {
				t.Fatalf("stop sessA: %d %s", status, raw)
			}

			enqueue := func(cmdKey, text string) api.QueuedMessage {
				t.Helper()
				status, raw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/"+nodeID+"/sessions/"+sessA+"/input", map[string]string{
					"Idempotency-Key": cmdKey,
				}, map[string]any{"mode": "queue", "text": text})
				if status != http.StatusOK {
					t.Fatalf("enqueue %s: %d %s", cmdKey, status, raw)
				}
				var resp api.SubmitInputResponse
				if err := json.Unmarshal(raw, &resp); err != nil || resp.QueuedMessage == nil {
					t.Fatalf("decode enqueue response: %+v (%v)", resp, err)
				}
				return *resp.QueuedMessage
			}

			msg1 := enqueue("cmd-q-1-"+nodeID, "initial prompt")
			msg2 := enqueue("cmd-q-2-"+nodeID, "second prompt")
			baseA := hubHTTP.URL + "/api/nodes/" + nodeID + "/sessions/" + sessA + "/queue/" + msg1.Id
			baseB := hubHTTP.URL + "/api/nodes/" + nodeID + "/sessions/" + sessB + "/queue/" + msg1.Id

			// Invalid versions return 400 Bad Request.
			for _, badVer := range []string{"0", "-1", "abc"} {
				if status, raw := httpJSON(t, http.MethodPatch, baseA+"/versions/"+badVer, nil, map[string]any{"text": "bad"}); status != http.StatusBadRequest {
					t.Fatalf("patch version=%s status=%d body=%s, want 400", badVer, status, raw)
				}
				if status, raw := httpJSON(t, http.MethodDelete, baseA+"/versions/"+badVer, nil, nil); status != http.StatusBadRequest {
					t.Fatalf("delete version=%s status=%d body=%s, want 400", badVer, status, raw)
				}
			}

			// Cross-session and missing message return 404 Not Found.
			if status, raw := httpJSON(t, http.MethodPatch, baseB+"/versions/1", nil, map[string]any{"text": "wrong session"}); status != http.StatusNotFound {
				t.Fatalf("cross-session patch status=%d body=%s, want 404", status, raw)
			}
			if status, raw := httpJSON(t, http.MethodDelete, baseB+"/versions/1", nil, nil); status != http.StatusNotFound {
				t.Fatalf("cross-session delete status=%d body=%s, want 404", status, raw)
			}

			// Matching versioned PATCH succeeds (v1 -> v2) and preserves intakeCommandId.
			status, raw := httpJSON(t, http.MethodPatch, baseA+"/versions/1", nil, map[string]any{"text": "edited v2"})
			if status != http.StatusOK {
				t.Fatalf("versioned patch v1: %d %s", status, raw)
			}
			var v2 api.QueuedMessage
			if err := json.Unmarshal(raw, &v2); err != nil {
				t.Fatal(err)
			}
			if v2.Id != msg1.Id || v2.Version != 2 || v2.Text != "edited v2" || v2.IntakeCommandId != msg1.IntakeCommandId {
				t.Fatalf("unexpected v2 response: %+v", v2)
			}

			// Same-text versioned PATCH still bumps version (v2 -> v3).
			status, raw = httpJSON(t, http.MethodPatch, baseA+"/versions/2", nil, map[string]any{"text": "edited v2"})
			if status != http.StatusOK {
				t.Fatalf("same-text versioned patch v2: %d %s", status, raw)
			}
			var v3 api.QueuedMessage
			if err := json.Unmarshal(raw, &v3); err != nil {
				t.Fatal(err)
			}
			if v3.Version != 3 || v3.Text != "edited v2" {
				t.Fatalf("unexpected v3 response: %+v", v3)
			}

			// Stale versioned PATCH and DELETE return 409 Conflict.
			if status, raw := httpJSON(t, http.MethodPatch, baseA+"/versions/2", nil, map[string]any{"text": "stale"}); status != http.StatusConflict {
				t.Fatalf("stale patch status=%d body=%s, want 409", status, raw)
			}
			if status, raw := httpJSON(t, http.MethodDelete, baseA+"/versions/2", nil, nil); status != http.StatusConflict {
				t.Fatalf("stale delete status=%d body=%s, want 409", status, raw)
			}

			// Replaying original enqueue returns original acceptance receipt and does not roll back v3.
			status, raw = httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/"+nodeID+"/sessions/"+sessA+"/input", map[string]string{
				"Idempotency-Key": "cmd-q-1-" + nodeID,
			}, map[string]any{"mode": "queue", "text": "initial prompt"})
			if status != http.StatusOK {
				t.Fatalf("replay enqueue: %d %s", status, raw)
			}
			var replay api.SubmitInputResponse
			if err := json.Unmarshal(raw, &replay); err != nil || !replay.Replayed || replay.QueuedMessage == nil || replay.QueuedMessage.Version != 1 {
				t.Fatalf("unexpected replay response: %+v (%v)", replay, err)
			}

			// Legacy PATCH without version still works (v3 -> v4).
			status, raw = httpJSON(t, http.MethodPatch, baseA, nil, map[string]any{"text": "legacy edit v4"})
			if status != http.StatusOK {
				t.Fatalf("legacy patch: %d %s", status, raw)
			}
			var v4 api.QueuedMessage
			if err := json.Unmarshal(raw, &v4); err != nil {
				t.Fatal(err)
			}
			if v4.Version != 4 || v4.Text != "legacy edit v4" {
				t.Fatalf("unexpected legacy v4 response: %+v", v4)
			}

			// Versioned DELETE with matching version (v4) succeeds and returns AckResponse{Ok: true}.
			status, raw = httpJSON(t, http.MethodDelete, baseA+"/versions/4", nil, nil)
			if status != http.StatusOK {
				t.Fatalf("versioned delete v4: %d %s", status, raw)
			}
			var ack api.AckResponse
			if err := json.Unmarshal(raw, &ack); err != nil || !ack.Ok {
				t.Fatalf("unexpected delete ack: %+v (%v)", ack, err)
			}
			if status, raw := httpJSON(t, http.MethodDelete, baseA+"/versions/4", nil, nil); status != http.StatusNotFound {
				t.Fatalf("repeat versioned delete status=%d body=%s, want 404", status, raw)
			}

			// Legacy DELETE without version still works on msg2.
			if status, raw := httpJSON(t, http.MethodDelete, hubHTTP.URL+"/api/nodes/"+nodeID+"/sessions/"+sessA+"/queue/"+msg2.Id, nil, nil); status != http.StatusOK {
				t.Fatalf("legacy delete msg2: %d %s", status, raw)
			}
		})
	}
}
