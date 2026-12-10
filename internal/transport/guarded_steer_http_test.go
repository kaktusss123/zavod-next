package transport_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

type controllableSteerDriver struct {
	name          string
	supportsSteer bool

	mu       sync.Mutex
	turns    map[string]string
	sinks    map[string]domain.DriverEventSink
	sessions map[string]*controllableSteerSession
	sends    map[string]int
	steered  map[string][]domain.TurnInput
}

func newControllableSteerDriver(name string, supportsSteer bool) *controllableSteerDriver {
	return &controllableSteerDriver{
		name:          name,
		supportsSteer: supportsSteer,
		turns:         make(map[string]string),
		sinks:         make(map[string]domain.DriverEventSink),
		sessions:      make(map[string]*controllableSteerSession),
		sends:         make(map[string]int),
		steered:       make(map[string][]domain.TurnInput),
	}
}

func (d *controllableSteerDriver) Name() string { return d.name }

func (d *controllableSteerDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{
		Harness:              d.name,
		SupportsSteer:        d.supportsSteer,
		SupportsThinking:     true,
		SupportsNativeResume: true,
		DialogAnswerMode:     domain.DialogAckModeWrittenToStdin,
		Models:               []domain.ModelInfo{{ID: "test-model", DisplayName: "Test"}},
		PermissionModes:      []string{"default"},
	}, nil
}

func (d *controllableSteerDriver) Start(
	_ context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	if onSpawned != nil {
		if err := onSpawned(domain.RuntimeLease{
			SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 2001, PGID: 2001, StartedAt: time.Now().UTC(),
		}); err != nil {
			return nil, err
		}
	}
	sess := &controllableSteerSession{driver: d, sessionID: spec.SessionID}
	d.mu.Lock()
	d.sinks[spec.SessionID] = sink
	d.sessions[spec.SessionID] = sess
	d.mu.Unlock()
	return sess, nil
}

func (d *controllableSteerDriver) activeTurn(sessionID string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.turns[sessionID]
}

func (d *controllableSteerDriver) sendCount(sessionID string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sends[sessionID]
}

func (d *controllableSteerDriver) markNeedsRestart(sessionID string) bool {
	d.mu.Lock()
	sess := d.sessions[sessionID]
	d.mu.Unlock()
	if sess == nil {
		return false
	}
	sess.needsRestart.Store(true)
	return true
}

func (d *controllableSteerDriver) steerCount(sessionID string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.steered[sessionID])
}

func (d *controllableSteerDriver) completeTurn(sessionID string) {
	d.mu.Lock()
	sink := d.sinks[sessionID]
	turnID := d.turns[sessionID]
	d.mu.Unlock()
	if sink == nil || turnID == "" {
		return
	}
	payload, _ := json.Marshal(domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusCompleted,
	})
	_ = sink.OnEvent(context.Background(), domain.NewStreamEvent{
		StreamID:    sessionID + ":root",
		TurnID:      turnID,
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: payload,
		CreatedAt:   time.Now().UTC(),
	})
}

type controllableSteerSession struct {
	driver       *controllableSteerDriver
	sessionID    string
	needsRestart atomic.Bool
}

func (*controllableSteerSession) PID() int                       { return 2001 }
func (*controllableSteerSession) PGID() int                      { return 2001 }
func (s *controllableSteerSession) NativeSessionID() string      { return "native-" + s.sessionID }
func (s *controllableSteerSession) NeedsRestart() bool           { return s.needsRestart.Load() }
func (*controllableSteerSession) StopTurn(context.Context) error { return nil }

func (s *controllableSteerSession) Close(context.Context) error {
	s.driver.mu.Lock()
	if s.driver.sessions[s.sessionID] == s {
		delete(s.driver.sessions, s.sessionID)
	}
	s.driver.mu.Unlock()
	return nil
}

func (s *controllableSteerSession) SendInput(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	s.driver.mu.Lock()
	s.driver.turns[s.sessionID] = input.TurnID
	s.driver.sends[s.sessionID]++
	s.driver.mu.Unlock()
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *controllableSteerSession) Steer(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	s.driver.mu.Lock()
	s.driver.steered[s.sessionID] = append(s.driver.steered[s.sessionID], input)
	s.driver.mu.Unlock()
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (*controllableSteerSession) RespondDialog(_ context.Context, _ string, _ []byte, _ domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func newSteerTestNode(t *testing.T, nodeID, name string, role domain.NodeRole) (*testNode, *controllableSteerDriver) {
	t.Helper()
	st, err := store.OpenSeeded(context.Background(), filepath.Join(t.TempDir(), nodeID+".db"), store.WithNodeID(nodeID))
	if err != nil {
		t.Fatal(err)
	}
	codexDrv := newControllableSteerDriver("codex", true)
	noSteerDrv := newControllableSteerDriver("nosteer", false)
	eng, err := engine.New(engine.Config{
		Store:    st,
		NodeName: name,
		NodeRole: role,
		Drivers: map[string]domain.HarnessDriver{
			"codex":   codexDrv,
			"nosteer": noSteerDrv,
		},
	})
	if err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	})
	return &testNode{store: st, engine: eng, nodeID: nodeID}, codexDrv
}

func TestHTTPAndPeerGuardedSteerEndToEnd(t *testing.T) {
	hubNode, hubDrv := newSteerTestNode(t, "hub-gs", "Hub", domain.NodeRoleHub)
	workNode, workDrv := newSteerTestNode(t, "work-gs", "Work", domain.NodeRoleNode)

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

	cred := pairNodeViaHTTP(t, hubHTTP.URL, "work-gs", "Work")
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
	waitHubPeerOnline(t, hubSrv.PeerHub, "work-gs")

	// 1. GET /api/nodes advertises supportsGuardedDelivery=true on both local and remote nodes,
	// while keeping capabilities[].supportsSteer separate per harness.
	status, raw := httpJSON(t, http.MethodGet, hubHTTP.URL+"/api/nodes", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/nodes: %d %s", status, raw)
	}
	var nodesResp api.ListNodesResponse
	if err := json.Unmarshal(raw, &nodesResp); err != nil {
		t.Fatal(err)
	}
	for _, n := range nodesResp.Nodes {
		if n.SupportsGuardedDelivery == nil || !*n.SupportsGuardedDelivery {
			t.Fatalf("node %s missing supportsGuardedDelivery=true: %+v", n.NodeId, n)
		}
		var sawCodex, sawNoSteer bool
		for _, c := range n.Capabilities {
			if c.Harness == "codex" && c.SupportsSteer {
				sawCodex = true
			}
			if c.Harness == "nosteer" && !c.SupportsSteer {
				sawNoSteer = true
			}
		}
		if !sawCodex || !sawNoSteer {
			t.Fatalf("node %s harness supportsSteer separation broken: %+v", n.NodeId, n.Capabilities)
		}
	}

	// 2. Unauthenticated non-loopback request returns 401 Unauthorized.
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/nodes/local/sessions/s-1/steer", strings.NewReader(`{"expectedTurnId":"t-1","text":"hi"}`))
	unauthReq.RemoteAddr = "203.0.113.10:12345"
	unauthReq.Header.Set("Content-Type", "application/json")
	unauthReq.Header.Set("Idempotency-Key", "cmd-unauth")
	unauthRec := httptest.NewRecorder()
	hubSrv.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated steer status=%d body=%s, want 401", unauthRec.Code, unauthRec.Body.String())
	}

	// 3. Offline remote node returns 503 NodeOffline.
	if status, raw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/offline-node/sessions/s-1/steer", map[string]string{
		"Idempotency-Key": "cmd-offline",
	}, map[string]any{"expectedTurnId": "t-1", "text": "hi"}); status != http.StatusServiceUnavailable {
		t.Fatalf("offline steer status=%d body=%s, want 503", status, raw)
	}

	for _, tc := range []struct {
		nodeID string
		drv    *controllableSteerDriver
	}{{"local", hubDrv}, {"work-gs", workDrv}} {
		t.Run(tc.nodeID, func(t *testing.T) {
			status, raw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/"+tc.nodeID+"/sessions", map[string]string{
				"Idempotency-Key": "create-gs-" + tc.nodeID,
			}, map[string]any{"title": "GS " + tc.nodeID, "harness": "codex"})
			if status != http.StatusCreated {
				t.Fatalf("create session: %d %s", status, raw)
			}
			var created api.CreateSessionResponse
			if err := json.Unmarshal(raw, &created); err != nil {
				t.Fatal(err)
			}
			sessID := created.Session.Id
			steerURL := hubHTTP.URL + "/api/nodes/" + tc.nodeID + "/sessions/" + sessID + "/steer"

			// Malformed forms return 400 Bad Request.
			for _, badBody := range []map[string]any{
				{"text": "missing expectedTurnId"},
				{"expectedTurnId": "", "text": "empty expectedTurnId"},
				{"expectedTurnId": "t-1"},
				{"expectedTurnId": "t-1", "text": ""},
				{"expectedTurnId": "t-1", "text": "  \t\n "},
				{"expectedTurnId": "t-1", "text": "both", "queuedMessage": map[string]any{"id": "m-1", "version": 1}},
				{"expectedTurnId": "t-1", "attachments": []any{}, "queuedMessage": map[string]any{"id": "m-1", "version": 1}},
				{"expectedTurnId": "t-1", "queuedMessage": map[string]any{"id": "m-1", "version": 0}},
				{"expectedTurnId": "t-1", "mode": "queue", "text": "wrong mode"},
				{"expectedTurnId": "t-1", "mode": "send", "text": "wrong mode"},
				{"expectedTurnId": "t-1", "MODE": "queue", "text": "wrong mode case"},
			} {
				if status, raw := httpJSON(t, http.MethodPost, steerURL, map[string]string{
					"Idempotency-Key": "cmd-bad-" + tc.nodeID,
				}, badBody); status != http.StatusBadRequest {
					t.Fatalf("bad body %v: status=%d body=%s, want 400", badBody, status, raw)
				}
			}

			// Start an active turn.
			inputURL := hubHTTP.URL + "/api/nodes/" + tc.nodeID + "/sessions/" + sessID + "/input"
			if status, raw := httpJSON(t, http.MethodPost, inputURL, map[string]string{
				"Idempotency-Key": "send-1-" + tc.nodeID,
			}, map[string]any{"mode": "send", "text": "start"}); status != http.StatusOK {
				t.Fatalf("send: %d %s", status, raw)
			}
			turn1 := tc.drv.activeTurn(sessID)
			if turn1 == "" {
				t.Fatal("expected active turn1")
			}

			// Legacy /input must reject guarded-steer fields (including case variations) and deliver nothing.
			for i, misaddressed := range []map[string]any{
				{"mode": "steer", "expectedTurnId": "obsolete", "text": "misaddressed"},
				{"mode": "steer", "EXPECTEDTURNID": "obsolete", "text": "misaddressed"},
				{"mode": "steer", "queuedMessage": map[string]any{"id": "m-1", "version": 1}, "text": ""},
				{"mode": "steer", "QueuedMessage": nil, "text": "misaddressed"},
			} {
				if status, raw := httpJSON(t, http.MethodPost, inputURL, map[string]string{
					"Idempotency-Key": "cmd-legacy-reject-" + tc.nodeID + "-" + string(rune('a'+i)),
				}, misaddressed); status != http.StatusBadRequest {
					t.Fatalf("legacy /input with guarded field %v: status=%d body=%s, want 400", misaddressed, status, raw)
				}
			}
			// Contradictory mode on /steer with an active turn must reject and deliver nothing.
			for i, badSteer := range []map[string]any{
				{"expectedTurnId": turn1, "mode": "queue", "text": "not steer"},
				{"expectedTurnId": turn1, "mode": "send", "text": "not steer"},
				{"expectedTurnId": turn1, "MODE": "send", "text": "not steer"},
				{"expectedTurnId": turn1, "text": "   "},
			} {
				if status, raw := httpJSON(t, http.MethodPost, steerURL, map[string]string{
					"Idempotency-Key": "cmd-steer-reject-" + tc.nodeID + "-" + string(rune('a'+i)),
				}, badSteer); status != http.StatusBadRequest {
					t.Fatalf("/steer with invalid body %v: status=%d body=%s, want 400", badSteer, status, raw)
				}
			}
			if got := tc.drv.steerCount(sessID); got != 0 {
				t.Fatalf("rejected /input or /steer delivered %d steers, want 0", got)
			}

			// Legacy /input still tolerates unrelated unknown fields.
			status, raw = httpJSON(t, http.MethodPost, inputURL, map[string]string{
				"Idempotency-Key": "enq-unknown-" + tc.nodeID,
			}, map[string]any{"mode": "queue", "text": "legacy unknown ok", "unknownLegacyField": true})
			if status != http.StatusOK {
				t.Fatalf("legacy /input with unrelated unknown field: %d %s", status, raw)
			}
			var unknownResp api.SubmitInputResponse
			if err := json.Unmarshal(raw, &unknownResp); err != nil || unknownResp.QueuedMessage == nil {
				t.Fatalf("decode legacy unknown enqueue: %+v (%v)", unknownResp, err)
			}
			if status, raw := httpJSON(t, http.MethodDelete, hubHTTP.URL+"/api/nodes/"+tc.nodeID+"/sessions/"+sessID+"/queue/"+unknownResp.QueuedMessage.Id+"/versions/1", nil, nil); status != http.StatusOK {
				t.Fatalf("cleanup legacy unknown queued message: %d %s", status, raw)
			}

			// Wrong expectedTurnId returns 409 Conflict.
			if status, raw := httpJSON(t, http.MethodPost, steerURL, map[string]string{
				"Idempotency-Key": "cmd-wrong-turn-" + tc.nodeID,
			}, map[string]any{"expectedTurnId": "wrong-turn", "text": "nope"}); status != http.StatusConflict {
				t.Fatalf("wrong turn status=%d body=%s, want 409", status, raw)
			}

			// Enqueue a message and promote it atomically via /steer.
			status, raw = httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/"+tc.nodeID+"/sessions/"+sessID+"/input", map[string]string{
				"Idempotency-Key": "enq-1-" + tc.nodeID,
			}, map[string]any{"mode": "queue", "text": "promote me"})
			if status != http.StatusOK {
				t.Fatalf("enqueue: %d %s", status, raw)
			}
			var enqResp api.SubmitInputResponse
			if err := json.Unmarshal(raw, &enqResp); err != nil || enqResp.QueuedMessage == nil {
				t.Fatalf("decode enqueue: %+v (%v)", enqResp, err)
			}

			promoteKey := "cmd-promote-" + tc.nodeID
			promoteBody := map[string]any{
				"expectedTurnId": turn1,
				"queuedMessage":  map[string]any{"id": enqResp.QueuedMessage.Id, "version": 1},
			}
			status, raw = httpJSON(t, http.MethodPost, steerURL, map[string]string{
				"Idempotency-Key": promoteKey,
			}, promoteBody)
			if status != http.StatusOK {
				t.Fatalf("promote steer: %d %s", status, raw)
			}
			var steerResp api.SubmitInputResponse
			if err := json.Unmarshal(raw, &steerResp); err != nil || !steerResp.Accepted || steerResp.Replayed ||
				steerResp.Mode != api.InputModeSteer || steerResp.DeliveryAttemptId == nil || steerResp.DeliveryState == nil ||
				*steerResp.DeliveryState != api.DeliveryStateDelivered {
				t.Fatalf("unexpected promote response: %+v (%v)", steerResp, err)
			}

			// Direct input receipt lookup works for the new /steer command.
			status, raw = httpJSON(t, http.MethodGet, hubHTTP.URL+"/api/nodes/"+tc.nodeID+"/sessions/"+sessID+"/input-receipts/"+promoteKey, nil, nil)
			if status != http.StatusOK {
				t.Fatalf("GET input-receipts: %d %s", status, raw)
			}
			var receipt api.InputReceipt
			if err := json.Unmarshal(raw, &receipt); err != nil || receipt.DeliveryAttemptId != *steerResp.DeliveryAttemptId || receipt.DeliveryState != api.DeliveryStateDelivered {
				t.Fatalf("unexpected input receipt: %+v (%v)", receipt, err)
			}

			// Complete turn1, then verify:
			// (a) identical replay still returns 200 Replayed=true;
			// (b) same key with different expectedTurnId returns 409 idempotency_key_conflict.
			tc.drv.completeTurn(sessID)

			status, raw = httpJSON(t, http.MethodPost, steerURL, map[string]string{
				"Idempotency-Key": promoteKey,
			}, promoteBody)
			if status != http.StatusOK {
				t.Fatalf("replay after turn completion: %d %s", status, raw)
			}
			var replayResp api.SubmitInputResponse
			if err := json.Unmarshal(raw, &replayResp); err != nil || !replayResp.Replayed || replayResp.DeliveryAttemptId == nil || *replayResp.DeliveryAttemptId != *steerResp.DeliveryAttemptId {
				t.Fatalf("unexpected replay response: %+v (%v)", replayResp, err)
			}

			status, raw = httpJSON(t, http.MethodPost, steerURL, map[string]string{
				"Idempotency-Key": promoteKey,
			}, map[string]any{"expectedTurnId": "turn-other", "text": "conflict"})
			if status != http.StatusConflict {
				t.Fatalf("conflict after turn completion: %d %s, want 409", status, raw)
			}
			var errResp api.ErrorResponse
			if err := json.Unmarshal(raw, &errResp); err != nil || errResp.Code != api.ErrorCodeConflict || errResp.Details["reason"] != string(domain.ConflictReasonIdempotencyKeyConflict) {
				t.Fatalf("unexpected conflict response: %+v (%v)", errResp, err)
			}
		})
	}
}
