package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestDeliveryEvidenceOrderGuardsAndResubscribe(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		sendMu     sync.Mutex
		lastTurnID string
		lastAttID  string
	)
	drv := newScriptedDriver("codex")
	drv.onSend = func(sess *scriptedSession, sendCtx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "guard_rejected", Err: err}
		}
		sendMu.Lock()
		lastTurnID = input.TurnID
		lastAttID = guard.DeliveryAttemptID
		sendMu.Unlock()

		// Emit delivery evidence BEFORE returning DeliveryStateDelivered (early evidence before receipt).
		ev, evErr := domain.NewDeliveryEvidenceEvent(input.TurnID, guard.DeliveryAttemptID, domain.DeliveryEvidenceWritten, "")
		if evErr != nil {
			t.Errorf("NewDeliveryEvidenceEvent(written): %v", evErr)
			return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain}
		}
		if err := sess.sink.OnEvent(sendCtx, ev); err != nil {
			t.Errorf("sink.OnEvent(written): %v", err)
		}
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}

	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() {
		_ = eng.Shutdown(context.Background())
		_ = st.Close()
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-delivery-evidence",
		Title:     "Delivery Evidence",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sess := created.Session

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

	ds1 := drv.latestSession(sess.ID)
	if ds1 == nil {
		t.Fatal("expected active scriptedSession")
	}
	sink1 := ds1.sink

	sendMu.Lock()
	turn1 := lastTurnID
	att1 := lastAttID
	sendMu.Unlock()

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

	// Subscribe live before emitting post-receipt evidence so we verify skipped
	// duplicate registered observations never publish a zero or duplicate event.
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
	var liveSeqs []int64
	for len(liveSeqs) < 2 {
		select {
		case ev := <-liveSub.Events():
			if ev.Seq <= 0 || ev.SessionID != sess.ID {
				t.Fatalf("live subscriber received zero/invalid event: %+v", ev)
			}
			liveSeqs = append(liveSeqs, ev.Seq)
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for 2 live evidence events, got %d", len(liveSeqs))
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

	// Bad address (wrong turnID / unknown attempt) must be rejected by SQLite store and not persisted.
	badTurnEv, err := domain.NewDeliveryEvidenceEvent("turn-other", att1, domain.DeliveryEvidenceCompleted, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := sink1.OnEvent(ctx, badTurnEv); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("wrong turn evidence err = %v, want ErrBadRequest", err)
	}
	badAttEv, err := domain.NewDeliveryEvidenceEvent(turn1, "att-unknown", domain.DeliveryEvidenceCompleted, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := sink1.OnEvent(ctx, badAttEv); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("unknown attempt evidence err = %v, want ErrBadRequest", err)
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

	// Re-subscribe from scratch and verify exact ordering and absence of stale/invalid evidence.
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
				if p.InputMode != domain.InputModeSend || p.CommandID != "cmd-eng-1" {
					t.Fatalf("unexpected message correlation fields: %+v", p)
				}
			}
		case domain.StreamEventKindTurn:
			var p domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			switch {
			case p.DeliveryAttemptID == att1 && p.DeliveryEvidence == domain.DeliveryEvidenceWritten:
				seqWritten = ev.Seq
			case p.DeliveryAttemptID == att1 && p.DeliveryState == domain.DeliveryStateDelivered:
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
	if liveSeqs[0] != seqAck || liveSeqs[1] != seqReg {
		t.Fatalf("live subscription seqs=%v, want [%d %d]", liveSeqs, seqAck, seqReg)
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
