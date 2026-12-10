package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func newRealNodeStack(
	t *testing.T,
	dataDir string,
	drv domain.HarnessDriver,
	fp engine.FailpointFunc,
) (*store.Store, *engine.Engine, *recordingKiller) {
	t.Helper()
	ctx := context.Background()

	st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	ws := workspace.New(dataDir)
	killer := &recordingKiller{}
	eng, err := engine.New(engine.Config{
		NodeName:      "test-node",
		NodeRole:      domain.NodeRoleLocal,
		Store:         st,
		Workspace:     ws,
		Drivers:       map[string]domain.HarnessDriver{drv.Name(): drv},
		ProcessKiller: killer,
		Failpoint:     fp,
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		_ = st.Close()
		t.Fatalf("engine.Start: %v", err)
	}
	return st, eng, killer
}

func TestIntegrationSuite1_BeginDialogAnswerIdempotencyAndCancel(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	drv := newScriptedDriver("codex")
	st, eng, _ := newRealNodeStack(t, dataDir, drv, nil)
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-dialog-sess",
		Title:     "Dialog Seam",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID

	// Kick off a turn so the driver session is live.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "start-turn-1",
		SessionID: sessID,
		Mode:      domain.InputModeSend,
		Text:      "run dangerous command",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	ds := drv.latestSession(sessID)
	if ds == nil {
		t.Fatalf("expected active scriptedSession")
	}

	// Open two distinct dialogs on the live driver sink.
	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID:   "req-A",
		SessionID:   sessID,
		Kind:        "approval",
		SchemaJSON:  json.RawMessage(`{"type":"object"}`),
		PayloadJSON: json.RawMessage(`{"command":"rm -rf tmp"}`),
	}); err != nil {
		t.Fatalf("OnDialogOpen req-A: %v", err)
	}
	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID:   "req-B",
		SessionID:   sessID,
		Kind:        "approval",
		SchemaJSON:  json.RawMessage(`{"type":"object"}`),
		PayloadJSON: json.RawMessage(`{"command":"git push"}`),
	}); err != nil {
		t.Fatalf("OnDialogOpen req-B: %v", err)
	}

	// Answer req-A with commandId.
	ansApprove := json.RawMessage(`{"decision":"approve"}`)
	res1, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID:  "dlg-cmd-1",
		SessionID:  sessID,
		RequestID:  "req-A",
		AnswerJSON: ansApprove,
	})
	if err != nil {
		t.Fatalf("RespondDialog first: %v", err)
	}
	if res1.Replayed || res1.State != domain.DialogStateAnswered || res1.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("unexpected first dialog result: %+v", res1)
	}
	if got := drv.respondCount.Load(); got != 1 {
		t.Fatalf("driver RespondDialog count = %d, want 1", got)
	}
	sub, err := eng.SubscribeSession(ctx, sessID, "", 0)
	if err != nil {
		t.Fatalf("SubscribeSession: %v", err)
	}
	defer sub.Close()
	before := sub.Initial().Snapshot
	if before == nil {
		t.Fatal("expected initial session snapshot")
	}

	// The native resolved callback may reach the sink after the answer commits.
	if err := ds.sink.OnDialogCancel(ctx, "req-A"); err != nil {
		t.Fatalf("late OnDialogCancel req-A: %v", err)
	}
	after, err := st.ReadSessionSnapshot(ctx, sessID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot after late cancellation: %v", err)
	}
	if after.Seq != before.Seq {
		t.Fatalf("late cancellation advanced session sequence from %d to %d", before.Seq, after.Seq)
	}

	// Replay with identical commandId + identical body -> must NOT return 409, must replay receipt.
	resReplay, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID:  "dlg-cmd-1",
		SessionID:  sessID,
		RequestID:  "req-A",
		AnswerJSON: ansApprove,
	})
	if err != nil {
		t.Fatalf("RespondDialog replay failed (false 409?): %v", err)
	}
	if !resReplay.Replayed || resReplay.DeliveryAttemptID != res1.DeliveryAttemptID ||
		resReplay.State != domain.DialogStateAnswered || resReplay.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("unexpected dialog replay result: %+v (first=%+v)", resReplay, res1)
	}
	if got := drv.respondCount.Load(); got != 1 {
		t.Fatalf("driver RespondDialog count after replay = %d, want 1", got)
	}

	// Replay with identical commandId + DIFFERENT body -> must return ErrConflict.
	_, err = eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID:  "dlg-cmd-1",
		SessionID:  sessID,
		RequestID:  "req-A",
		AnswerJSON: json.RawMessage(`{"decision":"deny"}`),
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("different bodyHash error = %v, want ErrConflict", err)
	}

	// Cancel req-B via harness sink, then answer with a NEW commandId -> must return ErrConflict.
	if err := ds.sink.OnDialogCancel(ctx, "req-B"); err != nil {
		t.Fatalf("OnDialogCancel req-B: %v", err)
	}
	select {
	case ev := <-sub.Events():
		var payload domain.DialogEventPayload
		if ev.Kind != domain.StreamEventKindDialog || json.Unmarshal(ev.PayloadJSON, &payload) != nil ||
			payload.Dialog.RequestID != "req-B" || payload.Dialog.State != domain.DialogStateCancelled {
			t.Fatalf("expected only the pending dialog to publish cancellation, got %+v: %s", ev, ev.PayloadJSON)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("subscriber did not receive pending dialog cancellation")
	}
	_, err = eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID:  "dlg-cmd-2",
		SessionID:  sessID,
		RequestID:  "req-B",
		AnswerJSON: ansApprove,
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("answer after CancelDialog error = %v, want ErrConflict", err)
	}

	// Verify req-A answer never leaked into req-B.
	ds.mu.Lock()
	_, answeredB := ds.dialogAnswers["req-B"]
	ds.mu.Unlock()
	if answeredB {
		t.Fatalf("req-B must never receive an answer")
	}
}

func TestIntegrationSuite1_QueueClaimEditReplayAndFinishOutcomes(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	drv := newScriptedDriver("codex")
	st, eng, _ := newRealNodeStack(t, dataDir, drv, nil)
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-queue-sess",
		Title:     "Queue Seam",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID

	// Start an active turn so queued messages wait for completion.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "turn-0",
		SessionID: sessID,
		Mode:      domain.InputModeSend,
		Text:      "initial turn",
	}); err != nil {
		t.Fatalf("SubmitInput initial: %v", err)
	}
	ds := drv.latestSession(sessID)

	// 1) Enqueue A with intakeCommandId("intake-A") -> Edit A to B -> Replay intakeCommandId("intake-A").
	enqA, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "intake-A",
		SessionID: sessID,
		Mode:      domain.InputModeQueue,
		Text:      "message A",
	})
	if err != nil || enqA.QueuedMessage == nil {
		t.Fatalf("enqueue A: res=%+v err=%v", enqA, err)
	}
	msgID := enqA.QueuedMessage.ID

	updatedB, err := eng.UpdateQueuedMessage(ctx, sessID, msgID, "message B")
	if err != nil {
		t.Fatalf("UpdateQueuedMessage A->B: %v", err)
	}
	if updatedB.Version != 2 || updatedB.IntakeCommandID != "intake-A" || updatedB.Text != "message B" {
		t.Fatalf("unexpected updated queued message: %+v", updatedB)
	}

	replayA, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "intake-A",
		SessionID: sessID,
		Mode:      domain.InputModeQueue,
		Text:      "message A",
	})
	if err != nil {
		t.Fatalf("replay intake-A: %v", err)
	}
	if !replayA.Replayed || replayA.QueuedMessage == nil || replayA.QueuedMessage.Text != "message A" {
		t.Fatalf("expected intake receipt for original A, got %+v", replayA)
	}

	// Complete initial turn -> dispatcher must claim version 2 ("message B") once and remove it on delivered.
	if err := ds.completeLatestTurn(ctx, "done 0"); err != nil {
		t.Fatalf("emit complete: %v", err)
	}

	waitUntil(t, 3*time.Second, "queued message B delivered and deleted", func() bool {
		snap, err := st.ReadSessionSnapshot(ctx, sessID)
		return err == nil && len(snap.Queue) == 0 && len(ds.inputs()) == 2
	})

	inputs := ds.inputs()
	if len(inputs) != 2 || inputs[1].Text != "message B" {
		t.Fatalf("expected second delivered input to be 'message B' exactly once, got %+v", inputs)
	}

	// Complete turn for B so session returns to idle.
	if err := ds.emitAssistantMessageAndComplete(ctx, inputs[1].TurnID, "done B"); err != nil {
		t.Fatalf("emit complete B: %v", err)
	}
	waitUntil(t, 3*time.Second, "session idle after B", func() bool {
		s, err := st.GetSession(ctx, sessID)
		return err == nil && s.Status == domain.SessionStatusIdle
	})

	// 2) Verify FinishDelivery(not_sent) under unpaused vs paused, and FinishDelivery(uncertain).
	enqNotSent, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "intake-notsent",
		SessionID: sessID,
		Mode:      domain.InputModeQueue,
		Text:      "retryable payload",
	})
	if err != nil {
		t.Fatalf("enqueue retryable: %v", err)
	}
	// Pause immediately via store and inspect direct ClaimNextQueuedForDispatch + FinishDelivery branches
	// on a fresh session so async engine auto-dispatch doesn't race with our direct seam checks.
	_ = enqNotSent
	created2, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-queue-branches",
		Title:     "Queue Branches",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession 2: %v", err)
	}
	s2 := created2.Session.ID

	// Pause queue first so enqueued messages stay parked while we test exact Claim + FinishDelivery states.
	if _, err := st.SetQueuePaused(ctx, s2, true); err != nil {
		t.Fatalf("SetQueuePaused(true): %v", err)
	}
	if _, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "q-b1",
		BodyHash:  "hb1",
		SessionID: s2,
		MessageID: "msg-b1",
		Text:      "branch item",
	}); err != nil {
		t.Fatalf("EnqueueMessage b1: %v", err)
	}

	// While paused, ClaimNextQueuedForDispatch must return nil.
	if lease, err := st.ClaimNextQueuedForDispatch(ctx, s2); err != nil || lease != nil {
		t.Fatalf("claim while paused = (%+v, %v), want (nil, nil)", lease, err)
	}

	// Unpause -> claim -> FinishDelivery(not_sent) while unpaused -> returns to 'queued'.
	if _, err := st.SetQueuePaused(ctx, s2, false); err != nil {
		t.Fatalf("SetQueuePaused(false): %v", err)
	}
	lease1, err := st.ClaimNextQueuedForDispatch(ctx, s2)
	if err != nil || lease1 == nil {
		t.Fatalf("claim unpaused = (%+v, %v)", lease1, err)
	}
	if _, err := st.FinishDelivery(ctx, lease1.AttemptID, domain.DeliveryStateNotSent, "transient"); err != nil {
		t.Fatalf("FinishDelivery not_sent (unpaused): %v", err)
	}
	snap2, err := st.ReadSessionSnapshot(ctx, s2)
	if err != nil || len(snap2.Queue) != 1 || snap2.Queue[0].State != domain.QueuedMessageStateQueued {
		t.Fatalf("expected state=queued after not_sent(unpaused), got %+v (err=%v)", snap2.Queue, err)
	}

	// Claim again -> pause queue -> FinishDelivery(not_sent) while paused -> returns to 'paused'.
	lease2, err := st.ClaimNextQueuedForDispatch(ctx, s2)
	if err != nil || lease2 == nil {
		t.Fatalf("claim #2 = (%+v, %v)", lease2, err)
	}
	if _, err := st.SetQueuePaused(ctx, s2, true); err != nil {
		t.Fatalf("SetQueuePaused(true) mid-dispatch: %v", err)
	}
	if _, err := st.FinishDelivery(ctx, lease2.AttemptID, domain.DeliveryStateNotSent, "paused_before_write"); err != nil {
		t.Fatalf("FinishDelivery not_sent (paused): %v", err)
	}
	snap2, err = st.ReadSessionSnapshot(ctx, s2)
	if err != nil || len(snap2.Queue) != 1 || snap2.Queue[0].State != domain.QueuedMessageStatePaused {
		t.Fatalf("expected state=paused after not_sent(paused), got %+v (err=%v)", snap2.Queue, err)
	}

	// Resume -> claim -> FinishDelivery(uncertain) -> state='uncertain', HasUncertain=true, no re-claim!
	if _, err := st.SetQueuePaused(ctx, s2, false); err != nil {
		t.Fatalf("SetQueuePaused(false) #2: %v", err)
	}
	lease3, err := st.ClaimNextQueuedForDispatch(ctx, s2)
	if err != nil || lease3 == nil {
		t.Fatalf("claim #3 = (%+v, %v)", lease3, err)
	}
	if _, err := st.FinishDelivery(ctx, lease3.AttemptID, domain.DeliveryStateUncertain, "eof_after_write"); err != nil {
		t.Fatalf("FinishDelivery uncertain: %v", err)
	}
	snap2, err = st.ReadSessionSnapshot(ctx, s2)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot uncertain: %v", err)
	}
	if !snap2.Session.HasUncertain || len(snap2.Queue) != 1 || snap2.Queue[0].State != domain.QueuedMessageStateUncertain {
		t.Fatalf("expected uncertain queue item and HasUncertain=true, got sess=%+v queue=%+v", snap2.Session, snap2.Queue)
	}
	if lease4, err := st.ClaimNextQueuedForDispatch(ctx, s2); err != nil || lease4 != nil {
		t.Fatalf("uncertain item must never auto-retry: got (%+v, %v)", lease4, err)
	}
}
