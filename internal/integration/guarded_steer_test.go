package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func TestIntegrationGuardedSteerPromotionRacesAndConsistency(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	drv := newScriptedDriver("codex")
	st, eng, _ := newRealNodeStack(t, dataDir, drv, nil)
	t.Cleanup(func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	})

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-gs-races",
		Harness:   "codex",
		Title:     "Guarded Steer Races",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessID := created.Session.ID

	// Start turn-1 and keep it open.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "send-turn-1",
		SessionID: sessID,
		Mode:      domain.InputModeSend,
		Text:      "turn one",
	}); err != nil {
		t.Fatal(err)
	}
	ds := drv.latestSession(sessID)
	if ds == nil || len(ds.inputs()) != 1 {
		t.Fatalf("expected active turn-1, got inputs=%v", ds)
	}
	turn1 := ds.inputs()[0].TurnID

	enqueue := func(cmdID, text string) domain.QueuedMessage {
		t.Helper()
		res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: cmdID,
			SessionID: sessID,
			Mode:      domain.InputModeQueue,
			Text:      text,
		})
		if err != nil || res.QueuedMessage == nil {
			t.Fatalf("enqueue %s: %+v (%v)", cmdID, res, err)
		}
		return *res.QueuedMessage
	}

	// 1. Race: concurrent promote vs versioned edit of the same version.
	// Exactly one wins: if edit wins, promote fails with ErrConflict and driver sees 0 steers;
	// if promote wins, edit fails with ErrNotFound and driver sees 1 steer with v1 text.
	t.Run("promote vs versioned edit", func(t *testing.T) {
		msg := enqueue("enq-race-edit", "v1 text")
		before := drv.sendCount.Load()

		start := make(chan struct{})
		var (
			wg         sync.WaitGroup
			promoteErr error
			editErr    error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, promoteErr = eng.SteerSession(ctx, domain.SteerSessionCmd{
				CommandID:      "steer-race-edit",
				SessionID:      sessID,
				ExpectedTurnID: turn1,
				QueuedMessage:  &domain.SteerQueuedMessageRef{ID: msg.ID, Version: 1},
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			_, editErr = eng.UpdateQueuedMessageVersion(ctx, sessID, msg.ID, 1, "v2 edited")
		}()
		close(start)
		wg.Wait()

		delta := drv.sendCount.Load() - before
		switch {
		case promoteErr == nil && errors.Is(editErr, domain.ErrNotFound):
			if delta != 1 {
				t.Fatalf("driver calls = %d, want 1", delta)
			}
			inputs := ds.inputs()
			if last := inputs[len(inputs)-1]; last.Text != "v1 text" || last.TurnID != turn1 {
				t.Fatalf("promoted input = %+v, want v1 text on %s", last, turn1)
			}
		case editErr == nil && errors.Is(promoteErr, domain.ErrConflict):
			if delta != 0 {
				t.Fatalf("driver calls = %d, want 0 when edit won", delta)
			}
			saved, err := st.GetQueuedMessage(ctx, sessID, msg.ID)
			if err != nil || saved.Version != 2 || saved.Text != "v2 edited" {
				t.Fatalf("saved row = %+v (%v), want v2 edited", saved, err)
			}
			_ = eng.DeleteQueuedMessageVersion(ctx, sessID, msg.ID, 2)
		default:
			t.Fatalf("unexpected race outcome: promoteErr=%v editErr=%v delta=%d", promoteErr, editErr, delta)
		}
	})

	// 2. Race: concurrent promote vs versioned delete.
	t.Run("promote vs versioned delete", func(t *testing.T) {
		msg := enqueue("enq-race-del", "to delete or promote")
		before := drv.sendCount.Load()

		start := make(chan struct{})
		var (
			wg         sync.WaitGroup
			promoteErr error
			delErr     error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, promoteErr = eng.SteerSession(ctx, domain.SteerSessionCmd{
				CommandID:      "steer-race-del",
				SessionID:      sessID,
				ExpectedTurnID: turn1,
				QueuedMessage:  &domain.SteerQueuedMessageRef{ID: msg.ID, Version: 1},
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			delErr = eng.DeleteQueuedMessageVersion(ctx, sessID, msg.ID, 1)
		}()
		close(start)
		wg.Wait()

		delta := drv.sendCount.Load() - before
		switch {
		case promoteErr == nil && errors.Is(delErr, domain.ErrNotFound):
			if delta != 1 {
				t.Fatalf("driver calls = %d, want 1", delta)
			}
		case delErr == nil && errors.Is(promoteErr, domain.ErrNotFound):
			if delta != 0 {
				t.Fatalf("driver calls = %d, want 0 when delete won", delta)
			}
		default:
			t.Fatalf("unexpected race outcome: promoteErr=%v delErr=%v delta=%d", promoteErr, delErr, delta)
		}
	})

	// 3. Race: two clients promoting the exact same queued message with different Idempotency-Keys.
	t.Run("two concurrent promotes", func(t *testing.T) {
		msg := enqueue("enq-race-two", "promote once")
		before := drv.sendCount.Load()

		start := make(chan struct{})
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				_, errs[idx] = eng.SteerSession(ctx, domain.SteerSessionCmd{
					CommandID:      "steer-race-two-" + string(rune('a'+idx)),
					SessionID:      sessID,
					ExpectedTurnID: turn1,
					QueuedMessage:  &domain.SteerQueuedMessageRef{ID: msg.ID, Version: 1},
				})
			}(i)
		}
		close(start)
		wg.Wait()

		succeeded := 0
		notFound := 0
		for _, err := range errs {
			switch {
			case err == nil:
				succeeded++
			case errors.Is(err, domain.ErrNotFound):
				notFound++
			default:
				t.Fatalf("unexpected concurrent promote err: %v", err)
			}
		}
		if succeeded != 1 || notFound != 1 {
			t.Fatalf("succeeded=%d notFound=%d, want 1 and 1 (errs=%v)", succeeded, notFound, errs)
		}
		if delta := drv.sendCount.Load() - before; delta != 1 {
			t.Fatalf("driver calls = %d, want 1", delta)
		}
	})

	// 4. Race: promote vs turn completion + auto-dispatch of the queued item.
	// Outcomes:
	// (a) promote wins and writes before turn1 completes -> Delivered, driver receives text once on turn1;
	// (b) promote claims the queued item, then turn1 completes before driver write -> NotSent, driver receives
	//     text 0 times, saved message + explicit not_sent turn event + receipt exist, queue stays empty;
	// (c) turn1 completes before promote claims -> promote fails with ErrConflict/ErrNotFound and auto-dispatch
	//     delivers the queued item once on a new turn.
	t.Run("promote vs turn completion and auto-dispatch", func(t *testing.T) {
		msg := enqueue("enq-race-auto", "single delivery only")
		before := drv.sendCount.Load()

		start := make(chan struct{})
		var (
			wg          sync.WaitGroup
			promoteRes  domain.SubmitInputResult
			promoteErr  error
			completeErr error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			promoteRes, promoteErr = eng.SteerSession(ctx, domain.SteerSessionCmd{
				CommandID:      "steer-race-auto",
				SessionID:      sessID,
				ExpectedTurnID: turn1,
				QueuedMessage:  &domain.SteerQueuedMessageRef{ID: msg.ID, Version: 1},
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			completeErr = ds.emitAssistantMessageAndComplete(ctx, turn1, "done turn1")
		}()
		close(start)
		wg.Wait()

		if completeErr != nil {
			t.Fatalf("emitAssistantMessageAndComplete: %v", completeErr)
		}

		matchingInputs := func() []domain.TurnInput {
			var out []domain.TurnInput
			for _, in := range ds.inputs() {
				if in.Text == "single delivery only" {
					out = append(out, in)
				}
			}
			return out
		}

		if promoteErr != nil {
			if !errors.Is(promoteErr, domain.ErrConflict) && !errors.Is(promoteErr, domain.ErrNotFound) {
				t.Fatalf("unexpected promoteErr: %v", promoteErr)
			}
			waitUntil(t, 3*time.Second, "auto-dispatch completes delivery of queued item", func() bool {
				_, err := st.GetQueuedMessage(ctx, sessID, msg.ID)
				return errors.Is(err, domain.ErrNotFound) && len(matchingInputs()) > 0
			})
			got := matchingInputs()
			if len(got) != 1 || got[0].TurnID == turn1 {
				t.Fatalf("auto-dispatch inputs = %+v, want exactly 1 input on a new turn (not %s)", got, turn1)
			}
			return
		}

		if !promoteRes.Accepted || promoteRes.Replayed || promoteRes.Mode != domain.InputModeSteer || promoteRes.DeliveryAttemptID == "" {
			t.Fatalf("unexpected promoteRes: %+v", promoteRes)
		}
		if _, err := st.GetQueuedMessage(ctx, sessID, msg.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("promoted queued item still present: %v", err)
		}
		got := matchingInputs()
		switch promoteRes.DeliveryState {
		case domain.DeliveryStateDelivered:
			if len(got) != 1 || got[0].TurnID != turn1 {
				t.Fatalf("delivered steer inputs = %+v, want exactly 1 on %s (delta=%d)", got, turn1, drv.sendCount.Load()-before)
			}
		case domain.DeliveryStateNotSent:
			if len(got) != 0 {
				t.Fatalf("not_sent steer wrote %d times, want 0", len(got))
			}
			assertNotSentPromotedSteer(t, ctx, st, eng, sessID, msg.ID, "steer-race-auto", "single delivery only", promoteRes.DeliveryAttemptID, "")
		default:
			t.Fatalf("unexpected promote delivery state: %+v (delta=%d)", promoteRes, drv.sendCount.Load()-before)
		}
	})
}

func assertNotSentPromotedSteer(
	t *testing.T,
	ctx context.Context,
	st domain.Store,
	eng *engine.Engine,
	sessID, queueMsgID, commandID, wantText, attemptID, wantErrCode string,
) {
	t.Helper()
	if _, err := st.GetQueuedMessage(ctx, sessID, queueMsgID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("not_sent promoted item must not return to queue: %v", err)
	}
	rec, err := eng.LookupInputReceipt(ctx, sessID, commandID)
	if err != nil || rec.DeliveryAttemptID != attemptID || rec.DeliveryState != domain.DeliveryStateNotSent {
		t.Fatalf("LookupInputReceipt = %+v (%v), want not_sent for %s", rec, err, attemptID)
	}
	snap, err := st.ReadSessionSnapshot(ctx, sessID)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Queue) != 0 {
		t.Fatalf("queue after not_sent promote = %+v, want empty", snap.Queue)
	}
	var foundMsg, foundTurn bool
	for _, ev := range snap.Events {
		switch ev.Kind {
		case domain.StreamEventKindMessage:
			var mp domain.MessageEventPayload
			if json.Unmarshal(ev.PayloadJSON, &mp) == nil && mp.CommandID == commandID {
				foundMsg = true
				if mp.Text != wantText || mp.InputMode != domain.InputModeSteer ||
					mp.QueueMessageID != queueMsgID || mp.DeliveryAttemptID != attemptID {
					t.Fatalf("unexpected saved not_sent message payload: %+v", mp)
				}
			}
		case domain.StreamEventKindTurn:
			var tp domain.TurnEventPayload
			if json.Unmarshal(ev.PayloadJSON, &tp) == nil && tp.DeliveryAttemptID == attemptID && tp.DeliveryState == domain.DeliveryStateNotSent {
				if wantErrCode == "" || tp.ErrorCode == wantErrCode {
					foundTurn = true
				}
			}
		}
	}
	if !foundMsg || !foundTurn {
		t.Fatalf("missing persisted not_sent evidence: foundMsg=%v foundTurn=%v", foundMsg, foundTurn)
	}
}

func TestIntegrationGuardedSteerCrashRecoveryAndAttachments(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	drv := newScriptedDriver("codex")

	var failOnce atomic.Bool
	st, eng, _ := newRealNodeStack(t, dataDir, drv, func(_ context.Context, point engine.FailpointPoint, _ string) error {
		if point == engine.FailpointAfterDriverSend && failOnce.CompareAndSwap(true, false) {
			return errors.New("simulated crash after steer write")
		}
		return nil
	})
	defer func() {
		_ = st.Close()
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-gs-crash",
		Harness:   "codex",
		Title:     "Guarded Steer Crash",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessID := created.Session.ID

	att, err := eng.SaveUpload(ctx, sessID, "note.txt", "text/plain", strings.NewReader("attachment payload"))
	if err != nil {
		t.Fatalf("SaveUpload: %v", err)
	}

	// Start turn-1.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "send-crash-1",
		SessionID: sessID,
		Mode:      domain.InputModeSend,
		Text:      "initial turn",
	}); err != nil {
		t.Fatal(err)
	}
	ds := drv.latestSession(sessID)
	turn1 := ds.inputs()[0].TurnID

	// Enqueue with attachment, then promote with FailpointAfterDriverSend triggered -> leaves attempt dispatching until recovery.
	enqRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:   "enq-crash-att",
		SessionID:   sessID,
		Mode:        domain.InputModeQueue,
		Text:        "steer with upload",
		Attachments: []domain.AttachmentRef{att},
	})
	if err != nil || enqRes.QueuedMessage == nil {
		t.Fatalf("enqueue: %+v (%v)", enqRes, err)
	}

	failOnce.Store(true)
	promoteCmd := domain.SteerSessionCmd{
		CommandID:      "steer-crash-1",
		SessionID:      sessID,
		ExpectedTurnID: turn1,
		QueuedMessage:  &domain.SteerQueuedMessageRef{ID: enqRes.QueuedMessage.ID, Version: 1},
	}
	if _, err := eng.SteerSession(ctx, promoteCmd); err == nil {
		t.Fatal("expected simulated crash error after steer write")
	}

	// Shutdown and restart engine against the same SQLite database to run MarkInflightUncertain.
	_ = eng.Shutdown(ctx)
	eng2, err := engine.New(engine.Config{
		Store:         st,
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
		ProcessKiller: &recordingKiller{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng2.Shutdown(ctx) }()

	// Promoted item must NOT be returned to the queue; its message stays in history with uncertain delivery state.
	snap, err := st.ReadSessionSnapshot(ctx, sessID)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Queue) != 0 {
		t.Fatalf("queue after uncertain promoted steer = %+v, want empty", snap.Queue)
	}
	foundMsg := false
	foundDeleted := false
	for _, ev := range snap.Events {
		switch ev.Kind {
		case domain.StreamEventKindQueue:
			var qp domain.QueueEventPayload
			if json.Unmarshal(ev.PayloadJSON, &qp) == nil && qp.Action == domain.QueueActionDeleted && qp.MessageID == enqRes.QueuedMessage.ID {
				foundDeleted = true
			}
		case domain.StreamEventKindMessage:
			var mp domain.MessageEventPayload
			if json.Unmarshal(ev.PayloadJSON, &mp) == nil && mp.CommandID == "steer-crash-1" {
				foundMsg = true
				if mp.InputMode != domain.InputModeSteer || mp.QueueMessageID != enqRes.QueuedMessage.ID ||
					mp.Text != "steer with upload" || len(mp.Attachments) != 1 || mp.Attachments[0].ID != att.ID {
					t.Fatalf("unexpected recovered steer message payload: %+v", mp)
				}
			}
		}
	}
	if !foundDeleted || !foundMsg {
		t.Fatalf("recovery missing events: foundDeleted=%v foundMsg=%v", foundDeleted, foundMsg)
	}

	// Receipt lookup and replay both report uncertain without re-delivering to the driver.
	rec, err := eng2.LookupInputReceipt(ctx, sessID, "steer-crash-1")
	if err != nil || rec.DeliveryState != domain.DeliveryStateUncertain {
		t.Fatalf("LookupInputReceipt after recovery = %+v (%v), want uncertain", rec, err)
	}
	before := drv.sendCount.Load()
	replay, err := eng2.SteerSession(ctx, promoteCmd)
	if err != nil || !replay.Replayed || replay.DeliveryState != domain.DeliveryStateUncertain || replay.DeliveryAttemptID != rec.DeliveryAttemptID {
		t.Fatalf("replay after recovery = %+v (%v), want uncertain replay", replay, err)
	}
	if drv.sendCount.Load() != before {
		t.Fatal("replay after recovery must not invoke driver")
	}
}
