package peer

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSteerSessionPeerCompatibilityAndNoUnsafeFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	hub, conn := dialRawTestPeer(t, ctx, "old-steer-node")

	// Old peer does not advertise SupportsGuardedDelivery.
	peers, err := hub.ListPeerNodes(ctx)
	if err != nil || len(peers) != 1 || peers[0].SupportsGuardedDelivery {
		t.Fatalf("old peer ListPeerNodes = %+v (%v), want SupportsGuardedDelivery=false", peers, err)
	}

	// 1. Invalid SteerSessionCmd is rejected locally before sending any RPC.
	txt := "adjust"
	for _, bad := range []domain.SteerSessionCmd{
		{CommandID: "c1", SessionID: "s1", ExpectedTurnID: "", Text: &txt},
		{CommandID: "c1", SessionID: "s1", ExpectedTurnID: "t1"},
		{CommandID: "c1", SessionID: "s1", ExpectedTurnID: "t1", Text: &txt, QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 1}},
		{CommandID: "c1", SessionID: "s1", ExpectedTurnID: "t1", QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 0}},
	} {
		if _, err := hub.SteerSession(ctx, "old-steer-node", bad); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("SteerSession(%+v) err = %v, want ErrBadRequest", bad, err)
		}
	}

	// 2. SteerSession ALWAYS uses MethodSteerSession; old peer rejection never falls back to MethodSubmitInput.
	done := make(chan error, 1)
	go func() {
		_, err := hub.SteerSession(ctx, "old-steer-node", domain.SteerSessionCmd{
			CommandID:      "cmd-steer-1",
			SessionID:      "s-1",
			ExpectedTurnID: "turn-1",
			QueuedMessage:  &domain.SteerQueuedMessageRef{ID: "m-1", Version: 2},
		})
		done <- err
	}()
	req := readTextEnvelope(t, ctx, conn)
	if req.Type != FrameRPCRequest || req.Method != MethodSteerSession {
		t.Fatalf("expected RPC %q, got type=%v method=%q", MethodSteerSession, req.Type, req.Method)
	}
	var payload domain.SteerSessionCmd
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		t.Fatalf("unmarshal steer payload: %v", err)
	}
	if payload.CommandID != "cmd-steer-1" || payload.SessionID != "s-1" || payload.ExpectedTurnID != "turn-1" ||
		payload.QueuedMessage == nil || payload.QueuedMessage.ID != "m-1" || payload.QueuedMessage.Version != 2 {
		t.Fatalf("unexpected steer payload: %+v", payload)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{
		Type:  FrameRPCResponse,
		ID:    req.ID,
		Error: encodeRPCError(errors.Join(domain.ErrBadRequest, errors.New("unknown peer method"))),
	}, nil)
	if err := <-done; !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("old peer steer err = %v, want ErrBadRequest", err)
	}

	// 3. Invalid/unconfirmed peer response is classified as ErrPeerUncertain.
	done = make(chan error, 1)
	go func() {
		_, err := hub.SteerSession(ctx, "old-steer-node", domain.SteerSessionCmd{
			CommandID:      "cmd-steer-2",
			SessionID:      "s-1",
			ExpectedTurnID: "turn-1",
			Text:           &txt,
		})
		done <- err
	}()
	req = readTextEnvelope(t, ctx, conn)
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.SubmitInputResult{
		CommandID: "cmd-steer-2", Mode: domain.InputModeSend, Accepted: true,
	})
	if err := <-done; !errors.Is(err, domain.ErrPeerUncertain) {
		t.Fatalf("invalid steer response err = %v, want ErrPeerUncertain", err)
	}

	// 4. Dropped tunnel after forwarding returns ErrPeerUncertain (502).
	done = make(chan error, 1)
	go func() {
		_, err := hub.SteerSession(ctx, "old-steer-node", domain.SteerSessionCmd{
			CommandID:      "cmd-steer-3",
			SessionID:      "s-1",
			ExpectedTurnID: "turn-1",
			Text:           &txt,
		})
		done <- err
	}()
	_ = readTextEnvelope(t, ctx, conn)
	_ = conn.CloseNow()
	if err := <-done; !errors.Is(err, domain.ErrPeerUncertain) {
		t.Fatalf("dropped tunnel steer err = %v, want ErrPeerUncertain", err)
	}
}

func TestBidirectionalSupportsGuardedDeliveryAndForgedBodyHashIgnored(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	nodeA := newBidirTestNode(t, "node-gd-a", "Node A", domain.NodeRoleHub)
	nodeB := newBidirTestNode(t, "node-gd-b", "Node B", domain.NodeRoleNode)

	_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, "Node B", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, cred, err := nodeA.authSvc.JoinPeer(ctx, token, "node-gd-b", "Node B")
	if err != nil {
		t.Fatal(err)
	}

	clientCtx, cancelClient := context.WithCancel(ctx)
	client, err := NewClient(ClientConfig{
		HubURL: nodeA.server.URL, Credential: cred, Engine: nodeB.engine, Hub: nodeB.hub,
		BaseBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = client.Run(clientCtx) }()
	t.Cleanup(func() { cancelClient(); <-done })

	if err := client.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	waitForPeerState(t, nodeA.hub, "node-gd-b", true)
	waitForPeerState(t, nodeB.hub, "node-gd-a", true)

	for _, dir := range []struct {
		name   string
		caller *Hub
		target string
	}{{"A->B", nodeA.hub, "node-gd-b"}, {"B->A", nodeB.hub, "node-gd-a"}} {
		t.Run(dir.name, func(t *testing.T) {
			peers, err := dir.caller.ListPeerNodes(ctx)
			if err != nil || len(peers) != 1 || !peers[0].SupportsGuardedDelivery {
				t.Fatalf("ListPeerNodes = %+v (%v), want SupportsGuardedDelivery=true", peers, err)
			}

			created, err := dir.caller.CreateSession(ctx, dir.target, domain.CreateSessionCmd{
				CommandID: "create-gd-" + dir.name, Title: "GD " + dir.name, Harness: "codex",
			})
			if err != nil {
				t.Fatalf("CreateSession: %v", err)
			}

			// Forged BodyHash sent over peer on SubmitInput must be ignored by the owner:
			// a different body with the same CommandID and same forged BodyHash MUST conflict.
			if _, err := dir.caller.SubmitInput(ctx, dir.target, domain.SubmitInputCmd{
				CommandID: "forged-cmd-" + dir.name,
				BodyHash:  "forged-same-hash",
				SessionID: created.Session.ID,
				Mode:      domain.InputModeQueue,
				Text:      "first text",
			}); err != nil {
				t.Fatalf("SubmitInput #1: %v", err)
			}
			if _, err := dir.caller.SubmitInput(ctx, dir.target, domain.SubmitInputCmd{
				CommandID: "forged-cmd-" + dir.name,
				BodyHash:  "forged-same-hash",
				SessionID: created.Session.ID,
				Mode:      domain.InputModeQueue,
				Text:      "different text",
			}); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonIdempotencyKeyConflict {
				t.Fatalf("forged BodyHash on peer err = %v, want idempotency_key_conflict", err)
			}
		})
	}
}

type spyPeerInputEngine struct {
	domain.EngineService
	submitCalls int
	steerCalls  int
	lastSubmit  domain.SubmitInputCmd
	lastSteer   domain.SteerSessionCmd
}

func (e *spyPeerInputEngine) SubmitInput(_ context.Context, cmd domain.SubmitInputCmd) (domain.SubmitInputResult, error) {
	e.submitCalls++
	e.lastSubmit = cmd
	return domain.SubmitInputResult{CommandID: cmd.CommandID, Mode: cmd.Mode, Accepted: true}, nil
}

func (e *spyPeerInputEngine) SteerSession(_ context.Context, cmd domain.SteerSessionCmd) (domain.SubmitInputResult, error) {
	e.steerCalls++
	e.lastSteer = cmd
	return domain.SubmitInputResult{
		CommandID:         cmd.CommandID,
		Mode:              domain.InputModeSteer,
		Accepted:          true,
		DeliveryAttemptID: "att-spy",
		DeliveryState:     domain.DeliveryStateDelivered,
	}, nil
}

func TestPeerLegacySubmitInputAndSteerModeRejection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	spy := &spyPeerInputEngine{}
	responder := newLocalResponder(ctx, spy, nil, nil, 0, false, false)

	// Legacy submit_input must reject guarded-steer addressing fields (including case variations)
	// before invoking the local engine.
	for _, raw := range []string{
		`{"CommandID":"c1","SessionID":"s1","Mode":"steer","expectedTurnId":"obsolete","Text":"misaddressed"}`,
		`{"CommandID":"c1","SessionID":"s1","Mode":"steer","EXPECTEDTURNID":"obsolete","Text":"misaddressed"}`,
		`{"CommandID":"c1","SessionID":"s1","Mode":"steer","queuedMessage":{"id":"m1","version":1},"Text":""}`,
		`{"CommandID":"c1","SessionID":"s1","Mode":"steer","QueuedMessage":null,"Text":"misaddressed"}`,
	} {
		if _, err := responder.dispatchRPC(ctx, MethodSubmitInput, json.RawMessage(raw), nil); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("dispatchRPC(%s, %s) err = %v, want ErrBadRequest", MethodSubmitInput, raw, err)
		}
	}
	if spy.submitCalls != 0 {
		t.Fatalf("rejected submit_input reached engine %d times, want 0", spy.submitCalls)
	}

	// Valid legacy submit_input with unrelated unknown field still succeeds and strips forged BodyHash.
	if _, err := responder.dispatchRPC(ctx, MethodSubmitInput, json.RawMessage(
		`{"CommandID":"c-ok","BodyHash":"forged","SessionID":"s1","Mode":"steer","Text":"legacy ok","unknownField":42}`,
	), nil); err != nil {
		t.Fatalf("valid legacy submit_input err = %v", err)
	}
	if spy.submitCalls != 1 || spy.lastSubmit.BodyHash != "" || spy.lastSubmit.Text != "legacy ok" {
		t.Fatalf("unexpected legacy submit_input dispatch: calls=%d cmd=%+v", spy.submitCalls, spy.lastSubmit)
	}

	// steer_session must reject contradictory mode values and whitespace-only text before invoking engine.
	for _, raw := range []string{
		`{"commandId":"c2","sessionId":"s1","expectedTurnId":"t1","mode":"queue","text":"wrong"}`,
		`{"commandId":"c2","sessionId":"s1","expectedTurnId":"t1","mode":"send","text":"wrong"}`,
		`{"commandId":"c2","sessionId":"s1","expectedTurnId":"t1","MODE":"queue","text":"wrong"}`,
		`{"commandId":"c2","sessionId":"s1","expectedTurnId":"t1","mode":null,"text":"wrong"}`,
		`{"commandId":"c2","sessionId":"s1","expectedTurnId":"t1","text":"   \t\n"}`,
	} {
		if _, err := responder.dispatchRPC(ctx, MethodSteerSession, json.RawMessage(raw), nil); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("dispatchRPC(%s, %s) err = %v, want ErrBadRequest", MethodSteerSession, raw, err)
		}
	}
	if spy.steerCalls != 0 {
		t.Fatalf("rejected steer_session reached engine %d times, want 0", spy.steerCalls)
	}

	// Omitted mode or explicit mode="steer" succeeds.
	for _, raw := range []string{
		`{"commandId":"c3","sessionId":"s1","expectedTurnId":"t1","text":"ok"}`,
		`{"commandId":"c4","sessionId":"s1","expectedTurnId":"t1","mode":"steer","text":"ok"}`,
	} {
		if _, err := responder.dispatchRPC(ctx, MethodSteerSession, json.RawMessage(raw), nil); err != nil {
			t.Fatalf("valid steer_session %s err = %v", raw, err)
		}
	}
	if spy.steerCalls != 2 {
		t.Fatalf("valid steer_session calls = %d, want 2", spy.steerCalls)
	}
}
