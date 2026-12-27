package engine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func waitCondition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

// TestStopDriverAsyncCloseErrorPreservesLease verifies that when ds.Close() fails:
// - ClearRuntimeLease is NOT called and session status becomes Error
// - subsequent SubmitInput (and queued dispatch) is rejected with ErrConflict without starting a new process
// - recovery via OnProcessExit(launch=1) OR a succeeding retry StopSession clears the lease and unblocks SubmitInput.
func TestStopDriverAsyncCloseErrorPreservesLease(t *testing.T) {
	for _, recoveryMode := range []string{"on_process_exit", "retry_stop_session"} {
		t.Run(recoveryMode, func(t *testing.T) {
			store := newMockStore("node-1", "epoch-1")
			var clearCalls atomic.Int32
			store.onClearRuntimeLease = func(_ string, _ int64) {
				clearCalls.Add(1)
			}

			var startCount atomic.Int32
			var failClose atomic.Bool
			failClose.Store(true)
			var firstSink domain.DriverEventSink
			var firstLaunchID atomic.Int64
			closeErr := errors.New("close failed: child still alive")

			drv := &mockDriver{
				name: "codex",
				caps: domain.Capabilities{Harness: "codex"},
				onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
					n := startCount.Add(1)
					ds := newMockDriverSession(7000+int(n), fmt.Sprintf("native-700%d", n), sink)
					if err := onSpawned(domain.RuntimeLease{
						SessionID:       spec.SessionID,
						LaunchAttemptID: spec.LaunchAttemptID,
						PID:             ds.PID(),
						PGID:            ds.PGID(),
						ProcessIdentity: fmt.Sprintf("linux:10%d:codex", n),
						StartedAt:       time.Now().UTC(),
					}); err != nil {
						return nil, err
					}
					if n == 1 {
						firstSink = sink
						firstLaunchID.Store(spec.LaunchAttemptID)
						ds.closeHook = func(context.Context) error {
							if failClose.Load() {
								return closeErr
							}
							return nil
						}
					}
					return ds, nil
				},
			}

			eng, err := engine.New(engine.Config{
				Store:         store,
				Workspace:     &mockWorkspace{},
				Drivers:       map[string]domain.HarnessDriver{"codex": drv},
				ProcessKiller: &mockKiller{},
			})
			if err != nil {
				t.Fatalf("engine.New: %v", err)
			}
			if err := eng.Start(context.Background()); err != nil {
				t.Fatalf("engine.Start: %v", err)
			}
			defer func() { _ = eng.Shutdown(context.Background()) }()

			sess := createTestSession(t, eng, "codex")
			if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
				CommandID: "cmd-close-err-send-1",
				SessionID: sess.ID,
				Mode:      domain.InputModeSend,
				Text:      "start process",
			}); err != nil {
				t.Fatalf("SubmitInput: %v", err)
			}

			if err := eng.StopSession(context.Background(), sess.ID); err != nil {
				t.Fatalf("StopSession: %v", err)
			}

			waitCondition(t, 2*time.Second, "session reaches error after failed Close", func() bool {
				s, err := store.GetSession(context.Background(), sess.ID)
				return err == nil && s.Status == domain.SessionStatusError
			})

			if clearCalls.Load() != 0 {
				t.Fatalf("ClearRuntimeLease was called %d times on Close error, want 0", clearCalls.Load())
			}
			leases, err := store.ListStaleLeases(context.Background())
			if err != nil {
				t.Fatalf("ListStaleLeases: %v", err)
			}
			if len(leases) != 1 || leases[0].SessionID != sess.ID || leases[0].LaunchAttemptID != 1 {
				t.Fatalf("expected stale lease launch=1 preserved after Close error, got %+v", leases)
			}

			// New direct SubmitInput MUST be rejected with ErrConflict without launching a new generation.
			_, err = eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
				CommandID: "cmd-close-err-blocked",
				SessionID: sess.ID,
				Mode:      domain.InputModeSend,
				Text:      "must be rejected while unconfirmed",
			})
			if !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("SubmitInput while exit unconfirmed: err = %v, want ErrConflict", err)
			}
			if got := startCount.Load(); got != 1 {
				t.Fatalf("driver Start called %d times while exit unconfirmed, want 1", got)
			}
			leases, _ = store.ListStaleLeases(context.Background())
			if len(leases) != 1 || leases[0].LaunchAttemptID != 1 {
				t.Fatalf("expected lease launch=1 still preserved after rejected SubmitInput, got %+v", leases)
			}

			// Enqueuing + ResumeQueue while exit is unconfirmed must also NOT launch a new generation.
			qRes, qErr := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
				CommandID: "cmd-close-err-queued",
				SessionID: sess.ID,
				Mode:      domain.InputModeQueue,
				Text:      "queued while unconfirmed",
			})
			if qErr != nil || qRes.QueuedMessage == nil {
				t.Fatalf("SubmitInput(queue) while unconfirmed: res=%+v err=%v", qRes, qErr)
			}
			if rErr := eng.ResumeQueue(context.Background(), sess.ID); rErr != nil {
				t.Fatalf("ResumeQueue while unconfirmed: %v", rErr)
			}
			time.Sleep(30 * time.Millisecond)
			if got := startCount.Load(); got != 1 {
				t.Fatalf("driver Start called %d times after ResumeQueue while unconfirmed, want 1", got)
			}
			if dErr := eng.DeleteQueuedMessage(context.Background(), sess.ID, qRes.QueuedMessage.ID); dErr != nil {
				t.Fatalf("DeleteQueuedMessage: %v", dErr)
			}

			// Recovery path: either OnProcessExit(launch=1) or retry StopSession with succeeding Close.
			switch recoveryMode {
			case "on_process_exit":
				firstSink.OnProcessExit(context.Background(), firstLaunchID.Load(), nil)
			case "retry_stop_session":
				failClose.Store(false)
				if err := eng.StopSession(context.Background(), sess.ID); err != nil {
					t.Fatalf("retry StopSession: %v", err)
				}
			}

			waitCondition(t, 2*time.Second, "lease cleared and session interrupted after exit confirmed", func() bool {
				l, _ := store.ListStaleLeases(context.Background())
				s, gErr := store.GetSession(context.Background(), sess.ID)
				return len(l) == 0 && gErr == nil && s.Status == domain.SessionStatusInterrupted
			})

			if clearCalls.Load() != 1 {
				t.Fatalf("ClearRuntimeLease calls = %d, want 1 after exit confirmed", clearCalls.Load())
			}

			// Now SubmitInput MUST succeed and launch generation 2.
			res, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
				CommandID: "cmd-close-err-recovered",
				SessionID: sess.ID,
				Mode:      domain.InputModeSend,
				Text:      "works after exit confirmed",
			})
			if err != nil {
				t.Fatalf("SubmitInput after recovery failed: %v", err)
			}
			if res.DeliveryState != domain.DeliveryStateDelivered {
				t.Fatalf("DeliveryState after recovery = %s, want delivered", res.DeliveryState)
			}
			if got := startCount.Load(); got != 2 {
				t.Fatalf("driver Start calls after recovery = %d, want 2", got)
			}
		})
	}
}

// TestLaunchInitCloseErrorPreservesLeaseAndBlocksSubmit verifies that when drv.Start fails
// with domain.ErrCloseFailed (ds == nil) or with ds != nil whose Close fails, the runtime lease
// is preserved, session transitions to Error, and subsequent SubmitInput is rejected with ErrConflict.
func TestLaunchInitCloseErrorPreservesLeaseAndBlocksSubmit(t *testing.T) {
	for _, mode := range []string{"err_close_failed_nil_ds", "non_nil_ds_close_error"} {
		t.Run(mode, func(t *testing.T) {
			store := newMockStore("node-1", "epoch-1")
			var clearCalls atomic.Int32
			store.onClearRuntimeLease = func(_ string, _ int64) {
				clearCalls.Add(1)
			}

			var startCount atomic.Int32
			var failClose atomic.Bool
			failClose.Store(true)
			var firstSink domain.DriverEventSink

			drv := &mockDriver{
				name: "codex",
				caps: domain.Capabilities{Harness: "codex"},
				onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
					n := startCount.Add(1)
					ds := newMockDriverSession(7050+int(n), fmt.Sprintf("native-init-%d", n), sink)
					if err := onSpawned(domain.RuntimeLease{
						SessionID:       spec.SessionID,
						LaunchAttemptID: spec.LaunchAttemptID,
						PID:             ds.PID(),
						PGID:            ds.PGID(),
						ProcessIdentity: fmt.Sprintf("linux:20%d:codex", n),
						StartedAt:       time.Now().UTC(),
					}); err != nil {
						return nil, err
					}
					if n == 1 {
						firstSink = sink
						if mode == "err_close_failed_nil_ds" {
							return nil, fmt.Errorf("handshake failed: %w", domain.ErrCloseFailed)
						}
						ds.closeHook = func(context.Context) error {
							if failClose.Load() {
								return errors.New("close failed after init error")
							}
							return nil
						}
						return ds, errors.New("handshake failed with live handle")
					}
					return ds, nil
				},
			}

			eng, err := engine.New(engine.Config{
				Store:         store,
				Workspace:     &mockWorkspace{},
				Drivers:       map[string]domain.HarnessDriver{"codex": drv},
				ProcessKiller: &mockKiller{},
			})
			if err != nil {
				t.Fatalf("engine.New: %v", err)
			}
			if err := eng.Start(context.Background()); err != nil {
				t.Fatalf("engine.Start: %v", err)
			}
			defer func() { _ = eng.Shutdown(context.Background()) }()

			sess := createTestSession(t, eng, "codex")
			if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
				CommandID: "cmd-init-fail-1",
				SessionID: sess.ID,
				Mode:      domain.InputModeSend,
				Text:      "trigger init failure",
			}); err == nil {
				t.Fatalf("expected SubmitInput to fail on drv.Start error")
			}

			if clearCalls.Load() != 0 {
				t.Fatalf("ClearRuntimeLease called %d times on init close failure, want 0", clearCalls.Load())
			}
			leases, _ := store.ListStaleLeases(context.Background())
			if len(leases) != 1 || leases[0].LaunchAttemptID != 1 {
				t.Fatalf("expected lease launch=1 preserved, got %+v", leases)
			}
			persisted, err := store.GetSession(context.Background(), sess.ID)
			if err != nil || persisted.Status != domain.SessionStatusError {
				t.Fatalf("expected session status=error, got %+v err=%v", persisted.Status, err)
			}

			// Subsequent SubmitInput MUST be blocked with ErrConflict and NOT call drv.Start again.
			if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
				CommandID: "cmd-init-fail-2",
				SessionID: sess.ID,
				Mode:      domain.InputModeSend,
				Text:      "must be blocked",
			}); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("expected ErrConflict while exit unconfirmed, got %v", err)
			}
			if startCount.Load() != 1 {
				t.Fatalf("expected driver Start count=1, got %d", startCount.Load())
			}

			// Confirm exit and verify recovery.
			if mode == "err_close_failed_nil_ds" {
				firstSink.OnProcessExit(context.Background(), 1, nil)
			} else {
				failClose.Store(false)
				if err := eng.StopSession(context.Background(), sess.ID); err != nil {
					t.Fatalf("retry StopSession: %v", err)
				}
			}
			waitCondition(t, 2*time.Second, "lease cleared after init close failure recovery", func() bool {
				l, _ := store.ListStaleLeases(context.Background())
				return len(l) == 0
			})
			if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
				CommandID: "cmd-init-recovered",
				SessionID: sess.ID,
				Mode:      domain.InputModeSend,
				Text:      "recovered",
			}); err != nil {
				t.Fatalf("SubmitInput after recovery failed: %v", err)
			}
		})
	}
}

// TestStopTurnHangDoesNotDelayDriverClose verifies that a stuck StopTurn call never delays
// calling ds.Close past StopGraceTimeout.
func TestStopTurnHangDoesNotDelayDriverClose(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	closeCalledAt := make(chan time.Time, 1)
	unblockStopTurn := make(chan struct{})
	defer close(unblockStopTurn)

	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(7099, "native-hang", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID:       spec.SessionID,
				LaunchAttemptID: spec.LaunchAttemptID,
				PID:             ds.PID(),
				PGID:            ds.PGID(),
				ProcessIdentity: "linux:999:codex",
				StartedAt:       time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			ds.stopHook = func(context.Context) error {
				// Deliberately ignore stopCtx and block for 5s unless test cleans up.
				select {
				case <-time.After(5 * time.Second):
				case <-unblockStopTurn:
				}
				return nil
			}
			ds.closeHook = func(context.Context) error {
				closeCalledAt <- time.Now()
				return nil
			}
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:            store,
		Workspace:        &mockWorkspace{},
		Drivers:          map[string]domain.HarnessDriver{"codex": drv},
		ProcessKiller:    &mockKiller{},
		StopGraceTimeout: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-hang-send",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "start turn",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}

	stopStarted := time.Now()
	if err := eng.StopSession(context.Background(), sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}

	select {
	case calledAt := <-closeCalledAt:
		elapsed := calledAt.Sub(stopStarted)
		if elapsed > 1*time.Second {
			t.Fatalf("ds.Close was delayed by stuck StopTurn: elapsed=%v, want near 50ms", elapsed)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for ds.Close while StopTurn was hung")
	}

	waitCondition(t, 2*time.Second, "session interrupted and lease cleared", func() bool {
		l, _ := store.ListStaleLeases(context.Background())
		s, gErr := store.GetSession(context.Background(), sess.ID)
		return len(l) == 0 && gErr == nil && s.Status == domain.SessionStatusInterrupted
	})
}

// TestDeleteSessionLeaseClearedOnlyAfterConfirmedClose verifies that DeleteSession preserves
// the runtime lease when ds.Close fails and clears it only after ds.Close succeeds.
func TestDeleteSessionLeaseClearedOnlyAfterConfirmedClose(t *testing.T) {
	t.Run("close_error_preserves_lease", func(t *testing.T) {
		store := newMockStore("node-1", "epoch-1")
		closeCalled := make(chan struct{})
		signalClose := sync.OnceFunc(func() { close(closeCalled) })
		closeErr := errors.New("still alive")
		drv := &mockDriver{
			name: "codex",
			caps: domain.Capabilities{Harness: "codex"},
			onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
				ds := newMockDriverSession(7002, "native-7002", sink)
				if err := onSpawned(domain.RuntimeLease{
					SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
					PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
				}); err != nil {
					return nil, err
				}
				ds.closeHook = func(context.Context) error {
					signalClose()
					return closeErr
				}
				return ds, nil
			},
		}

		eng, err := engine.New(engine.Config{
			Store:         store,
			Workspace:     &mockWorkspace{},
			Drivers:       map[string]domain.HarnessDriver{"codex": drv},
			ProcessKiller: &mockKiller{},
		})
		if err != nil {
			t.Fatalf("engine.New: %v", err)
		}
		if err := eng.Start(context.Background()); err != nil {
			t.Fatalf("engine.Start: %v", err)
		}

		sess := createTestSession(t, eng, "codex")
		if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
			CommandID: "cmd-del-1",
			SessionID: sess.ID,
			Mode:      domain.InputModeSend,
			Text:      "hi",
		}); err != nil {
			t.Fatalf("SubmitInput: %v", err)
		}
		if err := eng.DeleteSession(context.Background(), sess.ID); err != nil {
			t.Fatalf("DeleteSession: %v", err)
		}
		<-closeCalled
		if err := eng.Shutdown(context.Background()); !errors.Is(err, closeErr) {
			t.Fatalf("Shutdown = %v, want %v", err, closeErr)
		}

		leases, _ := store.ListStaleLeases(context.Background())
		if len(leases) != 1 {
			t.Fatalf("expected lease preserved after failed Close in DeleteSession, got %+v", leases)
		}
	})

	t.Run("close_success_clears_lease_after_close", func(t *testing.T) {
		store := newMockStore("node-1", "epoch-1")
		enteredClose := make(chan struct{})
		releaseClose := make(chan struct{})
		drv := &mockDriver{
			name: "codex",
			caps: domain.Capabilities{Harness: "codex"},
			onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
				ds := newMockDriverSession(7003, "native-7003", sink)
				if err := onSpawned(domain.RuntimeLease{
					SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
					PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
				}); err != nil {
					return nil, err
				}
				ds.closeHook = func(context.Context) error {
					close(enteredClose)
					<-releaseClose
					return nil
				}
				return ds, nil
			},
		}

		eng, err := engine.New(engine.Config{
			Store:         store,
			Workspace:     &mockWorkspace{},
			Drivers:       map[string]domain.HarnessDriver{"codex": drv},
			ProcessKiller: &mockKiller{},
		})
		if err != nil {
			t.Fatalf("engine.New: %v", err)
		}
		if err := eng.Start(context.Background()); err != nil {
			t.Fatalf("engine.Start: %v", err)
		}
		defer func() { _ = eng.Shutdown(context.Background()) }()

		sess := createTestSession(t, eng, "codex")
		if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
			CommandID: "cmd-del-2",
			SessionID: sess.ID,
			Mode:      domain.InputModeSend,
			Text:      "hi",
		}); err != nil {
			t.Fatalf("SubmitInput: %v", err)
		}
		if err := eng.DeleteSession(context.Background(), sess.ID); err != nil {
			t.Fatalf("DeleteSession: %v", err)
		}
		<-enteredClose

		// While Close is still running, lease MUST still exist.
		leases, _ := store.ListStaleLeases(context.Background())
		if len(leases) != 1 {
			t.Fatalf("expected lease present before Close completes, got %+v", leases)
		}

		close(releaseClose)
		waitCondition(t, 2*time.Second, "lease cleared after DeleteSession Close succeeds", func() bool {
			l, _ := store.ListStaleLeases(context.Background())
			return len(l) == 0
		})
	})
}

// TestSinkTurnCompletedDuringStoppingAndNewSendWaitsForStopDone verifies that:
// 1) sink turn(completed) arriving during stopping does not clear stopping or start queue before ds.Close() returns.
// 2) A new Send arriving while stopDriverAsync is running waits for stopDriverAsync to finish before starting a new process.
func TestSinkTurnCompletedDuringStoppingAndNewSendWaitsForStopDone(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")

	enteredClose := make(chan struct{})
	releaseClose := make(chan struct{})
	var closeFinished atomic.Bool
	var startCount atomic.Int32
	var secondStartAfterClose atomic.Bool
	var firstSink domain.DriverEventSink

	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			n := startCount.Add(1)
			if n == 2 {
				secondStartAfterClose.Store(closeFinished.Load())
			}
			ds := newMockDriverSession(7100+int(n), fmt.Sprintf("native-%d", n), sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			if n == 1 {
				firstSink = sink
				ds.closeHook = func(context.Context) error {
					close(enteredClose)
					<-releaseClose
					closeFinished.Store(true)
					return nil
				}
			}
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:         store,
		Workspace:     &mockWorkspace{},
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-stop-turn1",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "turn 1",
	}); err != nil {
		t.Fatalf("SubmitInput turn 1: %v", err)
	}

	if err := eng.StopSession(context.Background(), sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	<-enteredClose

	// Emit turn(completed) from the dying process sink while Close() is still blocked.
	emitTurnCompleted(t, firstSink, sess.ID)

	// Session MUST still be stopping (sink must NOT have cleared stopping or transitioned to idle).
	curSess, err := store.GetSession(context.Background(), sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if curSess.Status != domain.SessionStatusStopping {
		t.Fatalf("status after sink turn(completed) during stopping = %s, want stopping", curSess.Status)
	}

	// Start a new Send while stopDriverAsync is still running; it MUST wait for Close to finish.
	sendDone := make(chan error, 1)
	go func() {
		_, sErr := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
			CommandID: "cmd-stop-turn2",
			SessionID: sess.ID,
			Mode:      domain.InputModeSend,
			Text:      "turn 2 after stop",
		})
		sendDone <- sErr
	}()

	// Give the new Send goroutine time to reach stopDone wait; Start must NOT be called a second time yet.
	time.Sleep(50 * time.Millisecond)
	if got := startCount.Load(); got != 1 {
		t.Fatalf("driver Start called %d times before Close completed, want 1", got)
	}

	// Release ds1.Close() -> stopDriverAsync completes -> Send #2 wakes up and starts ds2.
	close(releaseClose)

	select {
	case sErr := <-sendDone:
		if sErr != nil {
			t.Fatalf("SubmitInput turn 2 failed: %v", sErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for turn 2 Send after stopDriverAsync finished")
	}

	if got := startCount.Load(); got != 2 {
		t.Fatalf("expected 2 driver Start calls, got %d", got)
	}
	if !secondStartAfterClose.Load() {
		t.Fatalf("expected second driver Start strictly after first Close completed")
	}
}

func findDeadPID(t *testing.T) int {
	t.Helper()
	for pid := 4000000; pid > 100000; pid -= 997 {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) && errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH) {
			return pid
		}
	}
	t.Fatalf("could not find unused PID returning ESRCH")
	return 0
}

// TestUnixProcessKillerStrictIdentityAndSafety verifies strict stale runtime lease diagnostics:
// - empty ProcessIdentity on a live process returns an error without signaling
// - inspection error returns an error without signaling
// - identity mismatch on a live process returns an error without signaling
// - exited leader with live group members returns an error without clearing the lease
// - confirmed ESRCH returns nil
// - Engine.Start preserves the lease whenever KillProcessGroup returns an error.
func TestUnixProcessKillerStrictIdentityAndSafety(t *testing.T) {
	selfPID := os.Getpid()
	selfPGID := syscall.Getpgrp()
	deadPID := findDeadPID(t)

	killer := engine.NewUnixProcessKiller(100 * time.Millisecond)

	// 1) Empty ProcessIdentity on a live process -> explicit error (no signal sent to self!).
	err := killer.KillProcessGroup(context.Background(), domain.RuntimeLease{
		SessionID:       "sess-unverified-live",
		LaunchAttemptID: 1,
		PID:             selfPID,
		PGID:            selfPGID,
		ProcessIdentity: "",
	})
	if err == nil || !strings.Contains(err.Error(), "unverified runtime lease") {
		t.Fatalf("expected unverified runtime lease error on live process, got %v", err)
	}

	// 2) Empty ProcessIdentity on a confirmed dead PID/PGID (ESRCH) -> nil.
	if err := killer.KillProcessGroup(context.Background(), domain.RuntimeLease{
		SessionID:       "sess-unverified-dead",
		LaunchAttemptID: 2,
		PID:             deadPID,
		PGID:            deadPID,
		ProcessIdentity: "",
	}); err != nil {
		t.Fatalf("expected nil for empty ProcessIdentity on ESRCH target, got %v", err)
	}

	// 3) Inspection error (non-os.ErrNotExist) -> returns error without signaling.
	inspectErr := errors.New("procfs permission denied")
	killer.IdentityFunc = func(int) (string, error) {
		return "", inspectErr
	}
	err = killer.KillProcessGroup(context.Background(), domain.RuntimeLease{
		SessionID:       "sess-inspect-err",
		LaunchAttemptID: 3,
		PID:             selfPID,
		PGID:            selfPGID,
		ProcessIdentity: "linux:11111:old-codex",
	})
	if !errors.Is(err, inspectErr) {
		t.Fatalf("expected wrapped inspection error, got %v", err)
	}

	// 4) Identity mismatch (PID reused) while group is alive -> returns diagnostic error without signaling.
	killer.IdentityFunc = func(pid int) (string, error) {
		if pid == selfPID {
			return "linux:99999:unrelated-reused-proc", nil
		}
		return "", os.ErrNotExist
	}
	err = killer.KillProcessGroup(context.Background(), domain.RuntimeLease{
		SessionID:       "sess-mismatch-live",
		LaunchAttemptID: 4,
		PID:             selfPID,
		PGID:            selfPGID,
		ProcessIdentity: "linux:11111:old-codex",
	})
	if err == nil || !strings.Contains(err.Error(), "identity mismatch") {
		t.Fatalf("expected identity mismatch error on live group, got %v", err)
	}

	// 5) Identity mismatch when target group is confirmed dead (ESRCH) -> nil.
	killer.IdentityFunc = func(int) (string, error) {
		return "linux:99999:unrelated-reused-proc", nil
	}
	if err := killer.KillProcessGroup(context.Background(), domain.RuntimeLease{
		SessionID:       "sess-mismatch-dead",
		LaunchAttemptID: 5,
		PID:             deadPID,
		PGID:            deadPID,
		ProcessIdentity: "linux:11111:old-codex",
	}); err != nil {
		t.Fatalf("expected nil for mismatched identity on ESRCH target, got %v", err)
	}

	// 6) Leader exited (os.ErrNotExist) while pgid still has live members -> explicit error.
	killer.IdentityFunc = func(int) (string, error) {
		return "", os.ErrNotExist
	}
	err = killer.KillProcessGroup(context.Background(), domain.RuntimeLease{
		SessionID:       "sess-leader-gone-group-alive",
		LaunchAttemptID: 6,
		PID:             deadPID,
		PGID:            selfPGID,
		ProcessIdentity: "linux:11111:old-codex",
	})
	if err == nil || !strings.Contains(err.Error(), "still has live members") {
		t.Fatalf("expected live group members error when leader exited, got %v", err)
	}

	// 7) Leader exited (os.ErrNotExist) and group is confirmed dead (ESRCH) -> nil.
	if err := killer.KillProcessGroup(context.Background(), domain.RuntimeLease{
		SessionID:       "sess-leader-gone-group-dead",
		LaunchAttemptID: 7,
		PID:             deadPID,
		PGID:            deadPID,
		ProcessIdentity: "linux:11111:old-codex",
	}); err != nil {
		t.Fatalf("expected nil when leader and group both return ESRCH, got %v", err)
	}

	// 8) Engine.Start must NOT clear a stale lease when ProcessKiller returns an error.
	store := newMockStore("node-1", "epoch-1")
	store.mu.Lock()
	store.leases["sess-stale"] = domain.RuntimeLease{
		SessionID:       "sess-stale",
		LaunchAttemptID: 5,
		PID:             deadPID,
		PGID:            deadPID,
		ProcessIdentity: "linux:1:codex",
	}
	store.mu.Unlock()

	failingKiller := &mockKiller{err: errors.New("kill failed")}
	eng, err := engine.New(engine.Config{
		Store:         store,
		Workspace:     &mockWorkspace{},
		ProcessKiller: failingKiller,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err == nil {
		t.Fatalf("expected Engine.Start to fail when ProcessKiller returns error")
	}
	leases, _ := store.ListStaleLeases(context.Background())
	if len(leases) != 1 {
		t.Fatalf("expected stale lease preserved when KillProcessGroup fails, got %+v", leases)
	}
}

// TestStopIdleSessionResumeQueueAndSend verifies that CreateSession -> StopSession (idempotent)
// -> ResumeQueue -> Send never gets stuck in 'stopping'.
func TestStopIdleSessionResumeQueueAndSend(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(7201, "native-7201", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:         store,
		Workspace:     &mockWorkspace{},
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")

	// Stop idle session with no running process.
	if err := eng.StopSession(context.Background(), sess.ID); err != nil {
		t.Fatalf("StopSession #1: %v", err)
	}
	persisted, err := store.GetSession(context.Background(), sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if persisted.Status == domain.SessionStatusStopping {
		t.Fatalf("idle session stuck in stopping after StopSession")
	}
	if persisted.Status != domain.SessionStatusIdle {
		t.Fatalf("expected idle session to stay idle after StopSession, got %s", persisted.Status)
	}
	if !persisted.QueuePaused {
		t.Fatalf("expected queue_paused=true after StopSession")
	}

	// Second StopSession must be idempotent.
	if err := eng.StopSession(context.Background(), sess.ID); err != nil {
		t.Fatalf("StopSession #2 (idempotent): %v", err)
	}

	// ResumeQueue -> Send must succeed!
	if err := eng.ResumeQueue(context.Background(), sess.ID); err != nil {
		t.Fatalf("ResumeQueue: %v", err)
	}
	res, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-idle-stop-send",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "works after stop",
	})
	if err != nil {
		t.Fatalf("SubmitInput after StopSession->ResumeQueue failed: %v", err)
	}
	if res.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("expected DeliveryState=delivered, got %s", res.DeliveryState)
	}

	// Also verify a session with stale 'stopping' status in DB (and no live process) transitions to 'interrupted'.
	res2, err := eng.CreateSession(context.Background(), domain.CreateSessionCmd{
		CommandID: "create-stale-stopping",
		Title:     "Stale Stopping Session",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession #2: %v", err)
	}
	sess2 := res2.Session
	store.mu.Lock()
	s2 := store.sessions[sess2.ID]
	s2.Status = domain.SessionStatusStopping
	store.sessions[sess2.ID] = s2
	store.mu.Unlock()

	if err := eng.StopSession(context.Background(), sess2.ID); err != nil {
		t.Fatalf("StopSession on stale stopping session: %v", err)
	}
	p2, _ := store.GetSession(context.Background(), sess2.ID)
	if p2.Status != domain.SessionStatusInterrupted {
		t.Fatalf("expected stale stopping session to become interrupted, got %s", p2.Status)
	}
}

// TestCancelledContextStillFinalizesDirectSendSteerAndDialog verifies that cancelling the caller
// context during driver SendInput / Steer / RespondDialog still commits FinishDelivery / FinishDialogAnswer
// with a detached non-cancelled context.
func TestCancelledContextStillFinalizesDirectSendSteerAndDialog(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	var activeDS *mockDriverSession

	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex", SupportsSteer: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(7301, "native-7301", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			activeDS = ds
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:         store,
		Workspace:     &mockWorkspace{},
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")

	// Warm up driver session cleanly first.
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-cancel-warmup",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "warmup",
	}); err != nil {
		t.Fatalf("warmup SubmitInput: %v", err)
	}

	// 1) Steer with caller ctx cancelled inside ds.Steer.
	steerCtx, cancelSteer := context.WithCancel(context.Background())
	activeDS.steerHook = func(ctx context.Context, _ domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
		cancelSteer()
		<-ctx.Done()
		return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain, ErrorCode: "client_canceled"}
	}
	steerRes, err := eng.SubmitInput(steerCtx, domain.SubmitInputCmd{
		CommandID: "cmd-cancel-steer",
		SessionID: sess.ID,
		Mode:      domain.InputModeSteer,
		Text:      "steer during cancel",
	})
	if err != nil {
		t.Fatalf("SubmitInput(steer) should finalize with detached ctx, got err: %v", err)
	}
	if steerRes.DeliveryState != domain.DeliveryStateUncertain {
		t.Fatalf("steer DeliveryState = %s, want uncertain", steerRes.DeliveryState)
	}
	store.mu.Lock()
	steerAtt := store.attempts[steerRes.DeliveryAttemptID]
	store.mu.Unlock()
	if steerAtt.State != domain.DeliveryStateUncertain {
		t.Fatalf("persisted steer attempt state = %s, want uncertain", steerAtt.State)
	}

	// 2) RespondDialog with caller ctx cancelled inside ds.RespondDialog.
	if err := activeDS.sink.OnDialogOpen(context.Background(), domain.Dialog{
		RequestID:   "dlg-cancel",
		SessionID:   sess.ID,
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object"}`),
		PayloadJSON: json.RawMessage(`{"prompt":"ok?"}`),
	}); err != nil {
		t.Fatalf("OnDialogOpen: %v", err)
	}

	dlgCtx, cancelDlg := context.WithCancel(context.Background())
	activeDS.dialogHook = func(ctx context.Context, _ string, _ []byte, _ domain.DeliveryGuard) domain.DeliveryOutcome {
		cancelDlg()
		<-ctx.Done()
		return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain, ErrorCode: "client_canceled"}
	}
	dlgRes, err := eng.RespondDialog(dlgCtx, domain.RespondDialogCmd{
		CommandID:  "cmd-cancel-dlg",
		SessionID:  sess.ID,
		RequestID:  "dlg-cancel",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	})
	if err != nil {
		t.Fatalf("RespondDialog should finalize with detached ctx, got err: %v", err)
	}
	if dlgRes.State != domain.DialogStateUncertain {
		t.Fatalf("dialog state = %s, want uncertain", dlgRes.State)
	}
	store.mu.Lock()
	persistedDlg := store.dialogs["dlg-cancel"]
	sessionStatus := store.sessions[sess.ID].Status
	store.mu.Unlock()
	if persistedDlg.State != domain.DialogStateUncertain {
		t.Fatalf("persisted dialog state = %s, want uncertain", persistedDlg.State)
	}
	if sessionStatus != domain.SessionStatusRunning {
		t.Fatalf("active turn with no actionable dialogs: status = %s, want running", sessionStatus)
	}

	// 3) Direct Send with caller ctx cancelled inside ds.SendInput.
	emitTurnCompleted(t, activeDS.sink, sess.ID)
	sendCtx, cancelSend := context.WithCancel(context.Background())
	activeDS.sendHook = func(ctx context.Context, _ domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
		cancelSend()
		<-ctx.Done()
		return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "client_canceled"}
	}
	sendRes, err := eng.SubmitInput(sendCtx, domain.SubmitInputCmd{
		CommandID: "cmd-cancel-send",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "send during cancel",
	})
	if err != nil {
		t.Fatalf("SubmitInput(send) should finalize with detached ctx, got err: %v", err)
	}
	if sendRes.DeliveryState != domain.DeliveryStateNotSent {
		t.Fatalf("send DeliveryState = %s, want not_sent", sendRes.DeliveryState)
	}
	store.mu.Lock()
	sendAtt := store.attempts[sendRes.DeliveryAttemptID]
	store.mu.Unlock()
	if sendAtt.State != domain.DeliveryStateNotSent {
		t.Fatalf("persisted send attempt state = %s, want not_sent", sendAtt.State)
	}
}

// TestQueueDispatchPublishesUserMessageAndPassesTurnID verifies that ClaimNextQueuedForDispatch
// publishes both queue(dispatched) and message(user) events in seq order, passes lease.TurnID
// (or lease.AttemptID fallback) to ds.SendInput, and publishes all events emitted by FinishDelivery
// (terminal turn + queue mutation) in ascending seq order without duplicates.
func TestQueueDispatchPublishesUserMessageAndPassesTurnID(t *testing.T) {
	for _, fallbackToAttempt := range []bool{false, true} {
		name := "uses_lease_turn_id"
		if fallbackToAttempt {
			name = "falls_back_to_attempt_id"
		}
		t.Run(name, func(t *testing.T) {
			store := newMockStore("node-1", "epoch-1")
			store.emitQueueMsgEvent = true
			store.emitQueueFinishTurnAndQueue = true
			store.clearQueueTurnID = fallbackToAttempt

			var activeSink domain.DriverEventSink
			gotInputCh := make(chan domain.TurnInput, 4)

			drv := &mockDriver{
				name: "codex",
				caps: domain.Capabilities{Harness: "codex"},
				onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
					ds := newMockDriverSession(7401, "native-7401", sink)
					if err := onSpawned(domain.RuntimeLease{
						SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
						PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
					}); err != nil {
						return nil, err
					}
					activeSink = sink
					ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
						gotInputCh <- input
						return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
					}
					return ds, nil
				},
			}

			eng, err := engine.New(engine.Config{
				Store:         store,
				Workspace:     &mockWorkspace{},
				Drivers:       map[string]domain.HarnessDriver{"codex": drv},
				ProcessKiller: &mockKiller{},
			})
			if err != nil {
				t.Fatalf("engine.New: %v", err)
			}
			if err := eng.Start(context.Background()); err != nil {
				t.Fatalf("engine.Start: %v", err)
			}
			defer func() { _ = eng.Shutdown(context.Background()) }()

			sess := createTestSession(t, eng, "codex")
			if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
				CommandID: "cmd-qdisp-init",
				SessionID: sess.ID,
				Mode:      domain.InputModeSend,
				Text:      "initial",
			}); err != nil {
				t.Fatalf("SubmitInput initial: %v", err)
			}
			<-gotInputCh

			enqRes, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
				CommandID: "cmd-qdisp-q1",
				SessionID: sess.ID,
				Mode:      domain.InputModeQueue,
				Text:      "queued prompt",
			})
			if err != nil || enqRes.QueuedMessage == nil {
				t.Fatalf("enqueue: res=%+v err=%v", enqRes, err)
			}
			msgID := enqRes.QueuedMessage.ID

			sub, err := eng.SubscribeSession(context.Background(), sess.ID, "", 0)
			if err != nil {
				t.Fatalf("SubscribeSession: %v", err)
			}
			defer sub.Close()

			store.mu.Lock()
			store.readEventsAfterErr = context.Canceled
			store.mu.Unlock()
			defer func() {
				store.mu.Lock()
				store.readEventsAfterErr = nil
				store.mu.Unlock()
			}()

			emitTurnCompleted(t, activeSink, sess.ID)

			var dispatchedInput domain.TurnInput
			select {
			case dispatchedInput = <-gotInputCh:
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for queued SendInput")
			}

			wantTurnID := "qturn-" + msgID
			if fallbackToAttempt {
				wantTurnID = "qatt-" + msgID
			}
			if dispatchedInput.TurnID != wantTurnID {
				t.Fatalf("SendInput TurnID = %q, want %q", dispatchedInput.TurnID, wantTurnID)
			}

			// Verify subscriber receives queue(dispatched), message(role="user"),
			// terminal turn(deliveryAttemptId, deliveryState=delivered), and queue(deleted)
			// in strict ascending seq order with zero duplicates.
			var seenQueueDispSeq, seenMsgSeq, seenFinishTurnSeq, seenQueueDelSeq int64
			var lastSeq int64
			seenSeqs := make(map[int64]bool)
			deadline := time.After(2 * time.Second)
			for seenQueueDispSeq == 0 || seenMsgSeq == 0 || seenFinishTurnSeq == 0 || seenQueueDelSeq == 0 {
				select {
				case ev := <-sub.Events():
					if seenSeqs[ev.Seq] {
						t.Fatalf("duplicate event published for seq=%d kind=%s", ev.Seq, ev.Kind)
					}
					if ev.Seq <= lastSeq {
						t.Fatalf("non-ascending event seq=%d after %d", ev.Seq, lastSeq)
					}
					seenSeqs[ev.Seq] = true
					lastSeq = ev.Seq

					switch ev.Kind {
					case domain.StreamEventKindQueue:
						var qp domain.QueueEventPayload
						if json.Unmarshal(ev.PayloadJSON, &qp) == nil {
							if qp.Action == domain.QueueActionDispatched {
								seenQueueDispSeq = ev.Seq
							}
							if qp.Action == domain.QueueActionDeleted && qp.MessageID == msgID {
								seenQueueDelSeq = ev.Seq
							}
						}
					case domain.StreamEventKindMessage:
						var mp domain.MessageEventPayload
						if json.Unmarshal(ev.PayloadJSON, &mp) == nil && mp.Role == "user" && mp.Text == "queued prompt" {
							seenMsgSeq = ev.Seq
						}
					case domain.StreamEventKindTurn:
						var tp domain.TurnEventPayload
						if json.Unmarshal(ev.PayloadJSON, &tp) == nil &&
							tp.DeliveryAttemptID == "qatt-"+msgID &&
							tp.DeliveryState == domain.DeliveryStateDelivered {
							seenFinishTurnSeq = ev.Seq
						}
					}
				case <-deadline:
					t.Fatalf("timed out waiting for queued delivery events (disp=%d msg=%d finishTurn=%d del=%d)",
						seenQueueDispSeq, seenMsgSeq, seenFinishTurnSeq, seenQueueDelSeq)
				}
			}
			if seenMsgSeq <= seenQueueDispSeq {
				t.Fatalf("expected user message seq (%d) > queue dispatched seq (%d)", seenMsgSeq, seenQueueDispSeq)
			}
			if seenFinishTurnSeq <= seenMsgSeq {
				t.Fatalf("expected FinishDelivery turn seq (%d) > user message seq (%d)", seenFinishTurnSeq, seenMsgSeq)
			}
			if seenQueueDelSeq <= seenFinishTurnSeq {
				t.Fatalf("expected queue deleted seq (%d) > FinishDelivery turn seq (%d)", seenQueueDelSeq, seenFinishTurnSeq)
			}
		})
	}
}

// TestConcurrentPatchSessionShellDeltasStrictSeqOrder verifies that concurrent PatchSession calls
// on two sessions A and B publish ShellDeltas in strict ascending seq order without dropping either session.
func TestConcurrentPatchSessionShellDeltasStrictSeqOrder(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	eng, err := engine.New(engine.Config{
		Store:                 store,
		Workspace:             &mockWorkspace{},
		ProcessKiller:         &mockKiller{},
		ShellSubscriberBuffer: 256,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	resA, err := eng.CreateSession(context.Background(), domain.CreateSessionCmd{
		CommandID: "create-seq-A",
		Title:     "Session A",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession A: %v", err)
	}
	resB, err := eng.CreateSession(context.Background(), domain.CreateSessionCmd{
		CommandID: "create-seq-B",
		Title:     "Session B",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}
	idA, idB := resA.Session.ID, resB.Session.ID

	sub, err := eng.SubscribeShell(context.Background())
	if err != nil {
		t.Fatalf("SubscribeShell: %v", err)
	}
	defer sub.Close()

	const perSession = 25
	var wg sync.WaitGroup
	errCh := make(chan error, perSession*2)
	for i := range perSession {
		wg.Add(2)
		go func(idx int) {
			defer wg.Done()
			title := fmt.Sprintf("A-%d", idx)
			if _, pErr := eng.PatchSession(context.Background(), domain.PatchSessionCmd{
				SessionID: idA,
				Title:     &title,
			}); pErr != nil {
				errCh <- pErr
			}
		}(i)
		go func(idx int) {
			defer wg.Done()
			title := fmt.Sprintf("B-%d", idx)
			if _, pErr := eng.PatchSession(context.Background(), domain.PatchSessionCmd{
				SessionID: idB,
				Title:     &title,
			}); pErr != nil {
				errCh <- pErr
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for pErr := range errCh {
		t.Fatalf("PatchSession failed: %v", pErr)
	}

	var (
		lastSeq  = sub.Snapshot().Seq
		countA   int
		countB   int
		received int
	)
	totalExpected := perSession * 2
	deadline := time.After(3 * time.Second)
	for received < totalExpected {
		select {
		case delta, ok := <-sub.Events():
			if !ok {
				t.Fatalf("shell subscription closed early after %d/%d deltas", received, totalExpected)
			}
			if delta.Seq <= lastSeq {
				t.Fatalf("non-increasing ShellDelta seq: got %d after %d", delta.Seq, lastSeq)
			}
			lastSeq = delta.Seq
			received++
			for _, u := range delta.Upserts {
				switch u.ID {
				case idA:
					countA++
				case idB:
					countB++
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for shell deltas: got %d/%d (A=%d B=%d)", received, totalExpected, countA, countB)
		}
	}

	if countA != perSession || countB != perSession {
		t.Fatalf("dropped shell deltas: countA=%d (want %d), countB=%d (want %d)", countA, perSession, countB, perSession)
	}
}

// TestSubmitInputAttachmentVerification verifies that SubmitInput resolves attachments through
// WorkspaceInspector.ResolveUpload, rejects unauthorized/forged attachments with ErrForbidden,
// keeps Store attachments free of raw bytes, and delivers verified Data bytes to the driver
// for direct send, steer, and queued dispatch.
func TestSubmitInputAttachmentVerification(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	ws := &mockWorkspace{
		strictFiles: true,
		uploads:     make(map[string]mockUploadRecord),
	}

	var activeSink domain.DriverEventSink
	receivedSendCh := make(chan []domain.AttachmentRef, 4)
	receivedSteerCh := make(chan []domain.AttachmentRef, 4)
	var driverSendCalls atomic.Int32
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex", SupportsSteer: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(7501, "native-7501", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			activeSink = sink
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				driverSendCalls.Add(1)
				receivedSendCh <- append([]domain.AttachmentRef(nil), input.Attachments...)
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			ds.steerHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				receivedSteerCh <- append([]domain.AttachmentRef(nil), input.Attachments...)
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:         store,
		Workspace:     ws,
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")

	// 1) Forged / unknown / unsafe attachment IDs -> ErrForbidden without invoking driver.
	for _, badAtt := range []domain.AttachmentRef{
		{ID: "forged-1", Name: "passwd", RelativePath: "/etc/passwd", MimeType: "image/png"},
		{ID: "", Name: "passwd", RelativePath: "/etc/passwd", MimeType: "image/png"},
		{ID: "../escape", Name: "passwd", RelativePath: "/etc/passwd", MimeType: "image/png"},
		{ID: "sub/id", Name: "passwd", RelativePath: "/etc/passwd", MimeType: "image/png"},
		{ID: "nul\x00id", Name: "passwd", RelativePath: "/etc/passwd", MimeType: "image/png"},
	} {
		_, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
			CommandID:   "cmd-att-bad-" + badAtt.ID,
			SessionID:   sess.ID,
			Mode:        domain.InputModeSend,
			Text:        "leak file",
			Attachments: []domain.AttachmentRef{badAtt},
		})
		if !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("forged attachment %+v error = %v, want ErrForbidden", badAtt, err)
		}
	}
	if driverSendCalls.Load() != 0 {
		t.Fatalf("driver must not be invoked on forged attachments, got %d calls", driverSendCalls.Load())
	}

	// 2) Valid uploaded attachment in private registry -> ResolveUpload overwrites spoofed fields and populates Data.
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}
	serverRef := domain.AttachmentRef{
		ID:           "att-valid",
		Name:         "diagram.png",
		RelativePath: "uploads/att-valid-diagram.png",
		MimeType:     "image/png",
		SizeBytes:    int64(len(pngBytes)),
		CreatedAt:    time.Now().UTC().Truncate(time.Second),
	}
	ws.mu.Lock()
	ws.uploads["att-valid"] = mockUploadRecord{ref: serverRef, data: pngBytes}
	ws.mu.Unlock()

	_, err = eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-att-valid-send",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "check diagram",
		Attachments: []domain.AttachmentRef{{
			ID:           "att-valid",
			Name:         "spoofed.txt",
			RelativePath: "/etc/passwd",
			MimeType:     "text/evil",
			SizeBytes:    999999,
		}},
	})
	if err != nil {
		t.Fatalf("SubmitInput(send) with valid attachment failed: %v", err)
	}
	receivedAttachments := <-receivedSendCh
	if len(receivedAttachments) != 1 {
		t.Fatalf("expected 1 attachment delivered to driver, got %d", len(receivedAttachments))
	}
	got := receivedAttachments[0]
	if got.RelativePath != serverRef.RelativePath || got.MimeType != serverRef.MimeType || got.Name != serverRef.Name {
		t.Fatalf("expected server-verified attachment %+v, got %+v", serverRef, got)
	}
	if !bytes.Equal(got.Data, pngBytes) {
		t.Fatalf("expected driver SendInput to receive verified Data bytes, got %x", got.Data)
	}

	// 3) Steer mode also resolves and passes verified Data bytes to ds.Steer.
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID:   "cmd-att-valid-steer",
		SessionID:   sess.ID,
		Mode:        domain.InputModeSteer,
		Text:        "steer with diagram",
		Attachments: []domain.AttachmentRef{{ID: "att-valid"}},
	}); err != nil {
		t.Fatalf("SubmitInput(steer) with valid attachment failed: %v", err)
	}
	steeredAtts := <-receivedSteerCh
	if len(steeredAtts) != 1 || !bytes.Equal(steeredAtts[0].Data, pngBytes) {
		t.Fatalf("expected driver Steer to receive verified Data bytes, got %+v", steeredAtts)
	}

	// 4) Queue mode verifies via ResolveUpload on enqueue (storing metadata without Data),
	// and re-resolves bytes via ResolveUpload on dispatchOneQueued before ds.SendInput.
	beforeQueueResolves := ws.resolveCalls.Load()
	qRes, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-att-valid-queue",
		SessionID: sess.ID,
		Mode:      domain.InputModeQueue,
		Text:      "queued with attachment",
		Attachments: []domain.AttachmentRef{{
			ID:           "att-valid",
			RelativePath: "/etc/shadow",
			MimeType:     "application/x-fake",
		}},
	})
	if err != nil {
		t.Fatalf("SubmitInput(queue) with valid attachment failed: %v", err)
	}
	if qRes.QueuedMessage == nil || len(qRes.QueuedMessage.Attachments) != 1 {
		t.Fatalf("expected queued message with 1 verified attachment, got %+v", qRes.QueuedMessage)
	}
	if qRes.QueuedMessage.Attachments[0].RelativePath != serverRef.RelativePath ||
		qRes.QueuedMessage.Attachments[0].MimeType != serverRef.MimeType {
		t.Fatalf("queued attachment not replaced with server metadata: %+v", qRes.QueuedMessage.Attachments[0])
	}
	if len(qRes.QueuedMessage.Attachments[0].Data) != 0 {
		t.Fatalf("expected Store QueuedMessage to omit raw Data bytes, got %d bytes", len(qRes.QueuedMessage.Attachments[0].Data))
	}

	// Finish current turn to trigger dispatchOneQueued and confirm ResolveUpload is called again with Data passed to ds.SendInput.
	emitTurnCompleted(t, activeSink, sess.ID)
	select {
	case queuedDriverAtts := <-receivedSendCh:
		if len(queuedDriverAtts) != 1 {
			t.Fatalf("expected 1 attachment on queued SendInput, got %d", len(queuedDriverAtts))
		}
		if !bytes.Equal(queuedDriverAtts[0].Data, pngBytes) {
			t.Fatalf("expected queued SendInput to receive re-resolved Data bytes, got %x", queuedDriverAtts[0].Data)
		}
		if ws.resolveCalls.Load() < beforeQueueResolves+2 {
			t.Fatalf("expected ResolveUpload called on both enqueue and queue dispatch, calls=%d", ws.resolveCalls.Load()-beforeQueueResolves)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for queued SendInput with attachment")
	}

	// 5) Unsafe RelativePath returned by ResolveUpload is rejected with ErrForbidden.
	ws.mu.Lock()
	ws.uploads["att-escape"] = mockUploadRecord{
		ref: domain.AttachmentRef{
			ID:           "att-escape",
			Name:         "secret",
			RelativePath: "uploads/../secret.txt",
			MimeType:     "text/plain",
		},
		data: []byte("secret"),
	}
	ws.mu.Unlock()
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID:   "cmd-att-escape",
		SessionID:   sess.ID,
		Mode:        domain.InputModeQueue,
		Text:        "escape",
		Attachments: []domain.AttachmentRef{{ID: "att-escape"}},
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("escaped RelativePath error = %v, want ErrForbidden", err)
	}
}
