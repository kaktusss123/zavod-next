package integration_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func TestIntegrationSuite1_CrashFailpointsBeforeAndAfterDriverSend(t *testing.T) {
	cases := []struct {
		name             string
		failpoint        engine.FailpointPoint
		wantDriverSends  int32
		wantLeaseCleaned int
	}{
		{
			name:             "crash_before_driver_send",
			failpoint:        engine.FailpointBeforeDriverSend,
			wantDriverSends:  0,
			wantLeaseCleaned: 1,
		},
		{
			name:             "crash_after_driver_send",
			failpoint:        engine.FailpointAfterDriverSend,
			wantDriverSends:  1,
			wantLeaseCleaned: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dataDir := t.TempDir()
			drv1 := newScriptedDriver("codex")

			crashErr := errors.New("simulated hard process crash")
			st1, eng1, _ := newRealNodeStack(t, dataDir, drv1, func(_ context.Context, point engine.FailpointPoint, _ string) error {
				if point == tc.failpoint {
					return crashErr
				}
				return nil
			})

			created, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{
				CommandID: "cmd-create-" + tc.name,
				Title:     tc.name,
				Harness:   "codex",
			})
			if err != nil {
				t.Fatalf("CreateSession: %v", err)
			}
			sessID := created.Session.ID

			_, err = eng1.SubmitInput(ctx, domain.SubmitInputCmd{
				CommandID: "cmd-send-" + tc.name,
				SessionID: sessID,
				Mode:      domain.InputModeSend,
				Text:      "critical mutation",
			})
			if !errors.Is(err, crashErr) {
				t.Fatalf("SubmitInput err = %v, want %v", err, crashErr)
			}
			if got := drv1.sendCount.Load(); got != tc.wantDriverSends {
				t.Fatalf("pre-crash driver sends = %d, want %d", got, tc.wantDriverSends)
			}

			// Simulate hard crash (do NOT call eng1.Shutdown, just close SQLite handle and restart fresh Engine).
			_ = st1.Close()

			drv2 := newScriptedDriver("codex")
			st2, eng2, killer2 := newRealNodeStack(t, dataDir, drv2, nil)
			defer func() {
				_ = eng2.Shutdown(ctx)
				_ = st2.Close()
			}()

			// Engine.Start must have cleaned the stale runtime lease and marked inflight delivery uncertain.
			if killer2.count() != tc.wantLeaseCleaned {
				t.Fatalf("stale leases killed on restart = %d, want %d", killer2.count(), tc.wantLeaseCleaned)
			}

			sessAfter, err := st2.GetSession(ctx, sessID)
			if err != nil {
				t.Fatalf("GetSession after restart: %v", err)
			}
			if !sessAfter.HasUncertain {
				t.Fatalf("expected HasUncertain=true after crash recovery, got %+v", sessAfter)
			}
			if sessAfter.Status != domain.SessionStatusInterrupted {
				t.Fatalf("expected Status=interrupted after crash recovery, got %q", sessAfter.Status)
			}

			// Verify NO silent auto-retry occurred on the restarted engine.
			time.Sleep(100 * time.Millisecond)
			if got := drv2.sendCount.Load(); got != 0 {
				t.Fatalf("restarted engine must NOT auto-retry uncertain delivery, got %d sends", got)
			}
		})
	}
}

func TestIntegrationSuite1_StopSessionNonBlockingAndBeforeWriteZeroBytes(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	drv := newScriptedDriver("codex")

	enteredSend := make(chan struct{})
	releaseSend := make(chan struct{})
	var sendOnce sync.Once
	var sendOutcome domain.DeliveryOutcome
	sendDone := make(chan struct{})

	drv.onSend = func(_ *scriptedSession, _ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
		sendOnce.Do(func() { close(enteredSend) })
		// Simulate slow/hung CLI work before acquiring stdin write lock + BeforeWrite check.
		<-releaseSend
		if guard.BeforeWrite != nil {
			if err := guard.BeforeWrite(); err != nil {
				return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "superseded_before_write", Err: err}
			}
		}
		drv.stdinBytes.Add(int64(len(input.Text)))
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}

	stopBlocked := make(chan struct{})
	drv.onStopTurn = func(_ *scriptedSession, stopCtx context.Context) error {
		// Simulate a hung CLI that ignores StopTurn for a while; StopSession must NOT block on it.
		select {
		case <-stopBlocked:
		case <-stopCtx.Done():
		}
		return nil
	}

	st, eng, _ := newRealNodeStack(t, dataDir, drv, nil)
	defer func() {
		close(stopBlocked)
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-stop-sess",
		Title:     "Stop Race",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID

	go func() {
		defer close(sendDone)
		res, _ := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-hung-send",
			SessionID: sessID,
			Mode:      domain.InputModeSend,
			Text:      "must-not-write-a-single-byte",
		})
		sendOutcome = domain.DeliveryOutcome{State: res.DeliveryState}
	}()

	select {
	case <-enteredSend:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for driver SendInput entry")
	}

	// StopSession must return in < 50ms even while SendInput and StopTurn are hung.
	start := time.Now()
	if err := eng.StopSession(ctx, sessID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed >= 50*time.Millisecond {
		t.Fatalf("StopSession took %v, want < 50ms", elapsed)
	}

	// Verify queue_paused=true immediately in SQLite.
	sess, err := st.GetSession(ctx, sessID)
	if err != nil {
		t.Fatalf("GetSession after stop: %v", err)
	}
	if !sess.QueuePaused {
		t.Fatalf("expected queue_paused=true immediately after StopSession")
	}

	// Now unblock SendInput so it hits guard.BeforeWrite() -> must write 0 bytes and report NotSent.
	close(releaseSend)
	select {
	case <-sendDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for SendInput to finish")
	}

	if gotBytes := drv.stdinBytes.Load(); gotBytes != 0 {
		t.Fatalf("BeforeWrite guard failed: wrote %d bytes to stdin after StopSession, want 0", gotBytes)
	}
	if sendOutcome.State != domain.DeliveryStateNotSent {
		t.Fatalf("delivery state after BeforeWrite block = %q, want %q", sendOutcome.State, domain.DeliveryStateNotSent)
	}
}
