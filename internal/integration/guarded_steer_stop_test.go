package integration_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestIntegrationGuardedSteerStopAfterClaimBeforeWrite(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	drv := newScriptedDriver("codex")
	st, eng, _ := newRealNodeStack(t, dataDir, drv, nil)
	t.Cleanup(func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	})

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-gs-stop-claim",
		Harness:   "codex",
		Title:     "Guarded Steer Stop After Claim",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessID := created.Session.ID

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "send-stop-claim-1",
		SessionID: sessID,
		Mode:      domain.InputModeSend,
		Text:      "initial turn",
	}); err != nil {
		t.Fatal(err)
	}
	ds := drv.latestSession(sessID)
	turn1 := ds.inputs()[0].TurnID

	enqRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "enq-stop-claim",
		SessionID: sessID,
		Mode:      domain.InputModeQueue,
		Text:      "stop after claim",
	})
	if err != nil || enqRes.QueuedMessage == nil {
		t.Fatalf("enqueue: %+v (%v)", enqRes, err)
	}

	enteredSteer := make(chan struct{})
	stopFinished := make(chan struct{})
	var (
		written  atomic.Int32
		guardErr error
	)
	drv.mu.Lock()
	drv.onSend = func(_ *scriptedSession, _ context.Context, _ domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
		close(enteredSteer)
		<-stopFinished
		guardErr = guard.WithWriteAttempt(func() {
			written.Add(1)
		})
		if guardErr != nil {
			return domain.DeliveryOutcome{
				State:     domain.DeliveryStateNotSent,
				ErrorCode: "guard_rejected",
				Err:       guardErr,
			}
		}
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}
	drv.mu.Unlock()

	promoteCmd := domain.SteerSessionCmd{
		CommandID:      "steer-stop-after-claim",
		SessionID:      sessID,
		ExpectedTurnID: turn1,
		QueuedMessage:  &domain.SteerQueuedMessageRef{ID: enqRes.QueuedMessage.ID, Version: 1},
	}
	type steerOut struct {
		res domain.SubmitInputResult
		err error
	}
	outCh := make(chan steerOut, 1)
	go func() {
		res, err := eng.SteerSession(ctx, promoteCmd)
		outCh <- steerOut{res: res, err: err}
	}()

	select {
	case <-enteredSteer:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SteerSession to reach driver after claim")
	}

	if err := eng.StopSession(ctx, sessID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	close(stopFinished)

	out := <-outCh
	if out.err != nil {
		t.Fatalf("SteerSession err = %v, want nil with not_sent result", out.err)
	}
	if !out.res.Accepted || out.res.Replayed || out.res.Mode != domain.InputModeSteer ||
		out.res.DeliveryState != domain.DeliveryStateNotSent || out.res.DeliveryAttemptID == "" {
		t.Fatalf("unexpected SteerSession result: %+v", out.res)
	}
	if !errors.Is(guardErr, domain.ErrLaunchSuperseded) || written.Load() != 0 {
		t.Fatalf("deliveryGuard did not block write after Stop: guardErr=%v written=%d", guardErr, written.Load())
	}

	assertNotSentPromotedSteer(t, ctx, st, eng, sessID, enqRes.QueuedMessage.ID, promoteCmd.CommandID, "stop after claim", out.res.DeliveryAttemptID, "guard_rejected")

	beforeReplay := drv.sendCount.Load()
	replay, err := eng.SteerSession(ctx, promoteCmd)
	if err != nil || !replay.Replayed || replay.DeliveryAttemptID != out.res.DeliveryAttemptID || replay.DeliveryState != domain.DeliveryStateNotSent {
		t.Fatalf("replay after Stop-blocked steer = %+v (%v), want not_sent replay", replay, err)
	}
	if drv.sendCount.Load() != beforeReplay {
		t.Fatal("replay after Stop-blocked steer must not invoke driver")
	}
}
