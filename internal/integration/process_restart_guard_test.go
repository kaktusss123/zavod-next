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

func TestProcessNeedsRestartPausesSQLiteQueueAndRecoversAfterRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		mu     sync.Mutex
		turn1  string
		sends2 []domain.TurnInput
	)
	drv := newScriptedDriver("generic")
	drv.onSend = func(sess *scriptedSession, _ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
		if guard.BeforeWrite != nil {
			if err := guard.BeforeWrite(); err != nil {
				return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "guard_rejected", Err: err}
			}
		}
		sess.mu.Lock()
		sess.sentInputs = append(sess.sentInputs, input)
		sess.mu.Unlock()
		mu.Lock()
		if turn1 == "" {
			turn1 = input.TurnID
		} else {
			sends2 = append(sends2, input)
		}
		mu.Unlock()
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}

	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() {
		_ = eng.Shutdown(context.Background())
		_ = st.Close()
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-restart-guard",
		Title:     "Restart Guard",
		Harness:   "generic",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sess := created.Session

	// 1. Start turn 1 and enqueue a pending message in SQLite.
	res1, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-send-1",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "initial turn",
	})
	if err != nil || res1.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SubmitInput(send 1): res=%+v err=%v", res1, err)
	}
	enq, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-queue-1",
		SessionID: sess.ID,
		Mode:      domain.InputModeQueue,
		Text:      "queued after settle",
	})
	if err != nil || enq.QueuedMessage == nil {
		t.Fatalf("SubmitInput(queue): res=%+v err=%v", enq, err)
	}
	queuedID := enq.QueuedMessage.ID
	queuedVersion := enq.QueuedMessage.Version

	ds1 := drv.latestSession(sess.ID)
	if ds1 == nil {
		t.Fatal("expected active scriptedSession")
	}
	mu.Lock()
	firstTurnID := turn1
	mu.Unlock()

	// 2. Mark process unsafe to reuse and complete turn 1.
	ds1.needsRestart.Store(true)
	rawComplete, err := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	if err != nil {
		t.Fatal(err)
	}
	if err := ds1.sink.OnEvent(ctx, domain.NewStreamEvent{
		TurnID: firstTurnID, Kind: domain.StreamEventKindTurn, PayloadJSON: rawComplete,
	}); err != nil {
		t.Fatalf("OnEvent(completed): %v", err)
	}

	// 3. Verify SQLite paused the queue before releasing the turn and kept the queued item intact.
	persisted, err := st.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if !persisted.QueuePaused {
		t.Fatalf("expected persisted QueuePaused=true, got %+v", persisted)
	}
	qMsg, err := st.GetQueuedMessage(ctx, sess.ID, queuedID)
	if err != nil {
		t.Fatalf("GetQueuedMessage: %v", err)
	}
	if qMsg.Version != queuedVersion || (qMsg.State != domain.QueuedMessageStateQueued && qMsg.State != domain.QueuedMessageStatePaused) {
		t.Fatalf("queued item changed unexpectedly: %+v", qMsg)
	}

	// 4. Direct send and ResumeQueue must fail with ErrConflict before any claim or write.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-send-blocked",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "blocked send",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("SubmitInput(send) err = %v, want ErrConflict", err)
	}
	if err := eng.ResumeQueue(ctx, sess.ID); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("ResumeQueue err = %v, want ErrConflict", err)
	}
	if got := len(ds1.inputs()); got != 1 {
		t.Fatalf("tainted process received %d inputs, want 1", got)
	}

	// 5. Explicit RestartSession starts a clean process with the same native session and keeps pause.
	if err := eng.RestartSession(ctx, sess.ID); err != nil {
		t.Fatalf("RestartSession: %v", err)
	}
	ds2 := drv.latestSession(sess.ID)
	if ds2 == nil || ds2 == ds1 {
		t.Fatalf("expected a new driver session after RestartSession")
	}
	if ds2.NativeSessionID() != ds1.NativeSessionID() {
		t.Fatalf("native session changed across restart: %q != %q", ds2.NativeSessionID(), ds1.NativeSessionID())
	}
	restarted, err := st.GetSession(ctx, sess.ID)
	if err != nil || !restarted.QueuePaused {
		t.Fatalf("RestartSession must preserve QueuePaused=true: %+v err=%v", restarted, err)
	}
	if len(ds2.inputs()) != 0 {
		t.Fatalf("RestartSession must not dispatch paused queue: %+v", ds2.inputs())
	}

	// 6. Explicit ResumeQueue dispatches the queued message exactly once on ds2.
	if err := eng.ResumeQueue(ctx, sess.ID); err != nil {
		t.Fatalf("ResumeQueue after restart: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(ds2.inputs()) >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	got2 := ds2.inputs()
	if len(got2) != 1 || got2[0].Text != "queued after settle" {
		t.Fatalf("unexpected inputs on restarted process: %+v", got2)
	}
	mu.Lock()
	totalAfterRestart := len(sends2)
	mu.Unlock()
	if totalAfterRestart != 1 {
		t.Fatalf("expected exactly 1 dispatch after resume, got %d", totalAfterRestart)
	}
}
