package engine_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func TestEngineDeliveryEvidenceLifecycleAndStaleGuard(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st := newMockStore("node-ev", "epoch-ev")

	var (
		sinkMu     sync.Mutex
		sinks      []domain.DriverEventSink
		lastTurnID string
		lastAttID  string
	)
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex", SupportsSteer: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(2000+int(spec.LaunchAttemptID), "native-ev", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				_ = ds.Close(context.Background())
				return nil, err
			}
			sinkMu.Lock()
			sinks = append(sinks, sink)
			sinkMu.Unlock()

			ds.sendHook = func(sendCtx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				if err := guard.BeforeWrite(); err != nil {
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "guard_rejected", Err: err}
				}
				sinkMu.Lock()
				lastTurnID = input.TurnID
				lastAttID = guard.DeliveryAttemptID
				sinkMu.Unlock()

				// Emit delivery evidence BEFORE returning DeliveryStateDelivered (early evidence before receipt).
				ev, evErr := domain.NewDeliveryEvidenceEvent(input.TurnID, guard.DeliveryAttemptID, domain.DeliveryEvidenceWritten, "")
				if evErr != nil {
					t.Errorf("NewDeliveryEvidenceEvent(written): %v", evErr)
					return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain}
				}
				if err := sink.OnEvent(sendCtx, ev); err != nil {
					t.Errorf("sink.OnEvent(written): %v", err)
				}
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     &mockWorkspace{},
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")

	// Submit direct send; driver emits written evidence before FinishDelivery commits delivered receipt.
	res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-eng-1",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "run task",
	})
	if err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	if res.DeliveryState != domain.DeliveryStateDelivered || res.DeliveryAttemptID == "" {
		t.Fatalf("unexpected SubmitInput result: %+v", res)
	}

	sinkMu.Lock()
	sink1 := sinks[0]
	turn1 := lastTurnID
	att1 := lastAttID
	sinkMu.Unlock()

	// Complete the native turn so the session becomes idle.
	rawComplete, err := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	if err != nil {
		t.Fatal(err)
	}
	if err := sink1.OnEvent(ctx, domain.NewStreamEvent{
		TurnID: turn1, Kind: domain.StreamEventKindTurn, PayloadJSON: rawComplete,
	}); err != nil {
		t.Fatalf("OnEvent(turn completed): %v", err)
	}
	idleSess, err := st.GetSession(ctx, sess.ID)
	if err != nil || idleSess.Status != domain.SessionStatusIdle {
		t.Fatalf("expected idle after native completion, got %+v err=%v", idleSess, err)
	}

	// Subscribe live before duplicate registered evidence to confirm skipped duplicates
	// never publish a zero or duplicate event to subscribers.
	liveSub, err := eng.SubscribeSession(ctx, sess.ID, "", 0)
	if err != nil {
		t.Fatalf("SubscribeSession live: %v", err)
	}
	defer liveSub.Close()

	// Emit post-receipt evidence (and a duplicate registered) while launch1 is still active:
	// must persist exactly one registered and NOT invoke handleRootTurnEvent (session must stay idle).
	for _, evKind := range []domain.DeliveryEvidence{
		domain.DeliveryEvidenceAcknowledged,
		domain.DeliveryEvidenceRegistered,
		domain.DeliveryEvidenceRegistered,
	} {
		ev, evErr := domain.NewDeliveryEvidenceEvent(turn1, att1, evKind, "")
		if evErr != nil {
			t.Fatal(evErr)
		}
		if err := sink1.OnEvent(ctx, ev); err != nil {
			t.Fatalf("sink1.OnEvent(%s): %v", evKind, err)
		}
	}
	// A delivery-addressed turn carrying a lifecycle status must also bypass handleRootTurnEvent.
	rawAttemptStatus, err := json.Marshal(domain.TurnEventPayload{
		Kind:              domain.StreamEventKindTurn,
		Status:            domain.TurnStatusStarted,
		DeliveryAttemptID: att1,
		DeliveryState:     domain.DeliveryStateDelivered,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sink1.OnEvent(ctx, domain.NewStreamEvent{
		TurnID: turn1, Kind: domain.StreamEventKindTurn, PayloadJSON: rawAttemptStatus,
	}); err != nil {
		t.Fatalf("sink1.OnEvent(delivery-addressed status): %v", err)
	}
	var liveEvents []domain.StreamEvent
	for len(liveEvents) < 3 {
		select {
		case ev := <-liveSub.Events():
			if ev.Seq <= 0 || ev.SessionID != sess.ID {
				t.Fatalf("live subscriber received zero/invalid event: %+v", ev)
			}
			liveEvents = append(liveEvents, ev)
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for 3 live events, got %d", len(liveEvents))
		}
	}
	select {
	case extra := <-liveSub.Events():
		t.Fatalf("unexpected extra live event after duplicate registered: %+v", extra)
	case <-time.After(30 * time.Millisecond):
	}
	stillIdle, err := st.GetSession(ctx, sess.ID)
	if err != nil || stillIdle.Status != domain.SessionStatusIdle {
		t.Fatalf("delivery evidence must not trigger handleRootTurnEvent / running transition: status=%q err=%v", stillIdle.Status, err)
	}

	// StopSession revokes launch1; late evidence from sink1 must be silently ignored as stale.
	if err := eng.StopSession(ctx, sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	lateEv, err := domain.NewDeliveryEvidenceEvent(turn1, att1, domain.DeliveryEvidenceLeftPending, "stale_generation")
	if err != nil {
		t.Fatal(err)
	}
	if err := sink1.OnEvent(ctx, lateEv); err != nil {
		t.Fatalf("stale sink1.OnEvent returned unexpected error: %v", err)
	}

	// Re-subscribe from scratch and verify ordering and absence of stale evidence.
	sub, err := eng.SubscribeSession(ctx, sess.ID, "", 0)
	if err != nil {
		t.Fatalf("SubscribeSession: %v", err)
	}
	defer sub.Close()
	snap := sub.Initial().Snapshot
	if snap == nil {
		t.Fatalf("expected full snapshot on fresh subscribe, got %+v", sub.Initial())
	}

	var seqMsg, seqWritten, seqDelivered, seqCompleted, seqAck, seqReg int64
	var registeredCount int
	for _, ev := range snap.Events {
		switch ev.Kind {
		case domain.StreamEventKindMessage:
			var p domain.MessageEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			if p.DeliveryAttemptID == att1 {
				seqMsg = ev.Seq
			}
		case domain.StreamEventKindTurn:
			var p domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			switch {
			case p.DeliveryAttemptID == att1 && p.DeliveryEvidence == domain.DeliveryEvidenceWritten:
				seqWritten = ev.Seq
			case p.DeliveryAttemptID == att1 && p.DeliveryState == domain.DeliveryStateDelivered && p.Status == "":
				seqDelivered = ev.Seq
			case p.DeliveryAttemptID == "" && p.Status == domain.TurnStatusCompleted:
				seqCompleted = ev.Seq
			case p.DeliveryAttemptID == att1 && p.DeliveryEvidence == domain.DeliveryEvidenceAcknowledged:
				seqAck = ev.Seq
			case p.DeliveryAttemptID == att1 && p.DeliveryEvidence == domain.DeliveryEvidenceRegistered:
				seqReg = ev.Seq
				registeredCount++
			case p.DeliveryEvidence == domain.DeliveryEvidenceLeftPending:
				t.Fatalf("stale launch evidence was persisted after StopSession: %+v", ev)
			}
		}
	}
	if seqMsg <= 0 || seqMsg >= seqWritten || seqWritten >= seqDelivered || seqDelivered >= seqCompleted || seqCompleted >= seqAck || seqAck >= seqReg {
		t.Fatalf("unexpected event order: msg=%d written=%d delivered=%d completed=%d ack=%d reg=%d",
			seqMsg, seqWritten, seqDelivered, seqCompleted, seqAck, seqReg)
	}
	if registeredCount != 1 {
		t.Fatalf("expected 1 deduplicated registered evidence event, got %d", registeredCount)
	}

	// Delta re-subscribe after seqDelivered must return the post-receipt evidence cleanly.
	deltaSub, err := eng.SubscribeSession(ctx, sess.ID, snap.NodeEpoch, seqDelivered)
	if err != nil {
		t.Fatalf("SubscribeSession delta: %v", err)
	}
	defer deltaSub.Close()
	var deltaEvidenceCount int
	for _, ev := range deltaSub.Initial().Events {
		if ev.Kind == domain.StreamEventKindTurn {
			var p domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err == nil && p.DeliveryEvidence != "" {
				deltaEvidenceCount++
			}
		}
	}
	if deltaEvidenceCount != 2 {
		t.Fatalf("expected 2 post-receipt evidence events on delta re-subscribe, got %d", deltaEvidenceCount)
	}
}
