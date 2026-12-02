package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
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

// TestStopDriverAsyncCloseErrorPreservesLease verifies F5:
// when ds.Close() returns an error, ClearRuntimeLease MUST NOT be called so recovery retains the lease.
func TestStopDriverAsyncCloseErrorPreservesLease(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	var clearCalls atomic.Int32
	store.onClearRuntimeLease = func(_ string, _ int64) {
		clearCalls.Add(1)
	}

	closeErr := errors.New("close failed: child still alive")
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(7001, "native-7001", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID:       spec.SessionID,
				LaunchAttemptID: spec.LaunchAttemptID,
				PID:             ds.PID(),
				PGID:            ds.PGID(),
				ProcessIdentity: "linux:100:codex",
				StartedAt:       time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			ds.closeHook = func(context.Context) error {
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
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-f5-send",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "start process",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}

	if err := eng.StopSession(context.Background(), sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}

	waitCondition(t, 2*time.Second, "session reaches interrupted after failed Close", func() bool {
		s, err := store.GetSession(context.Background(), sess.ID)
		return err == nil && s.Status == domain.SessionStatusInterrupted
	})

	if clearCalls.Load() != 0 {
		t.Fatalf("ClearRuntimeLease was called %d times on Close error, want 0", clearCalls.Load())
	}
	leases, err := store.ListStaleLeases(context.Background())
	if err != nil {
		t.Fatalf("ListStaleLeases: %v", err)
	}
	if len(leases) != 1 || leases[0].SessionID != sess.ID {
		t.Fatalf("expected stale lease preserved after Close error, got %+v", leases)
	}
}

// TestDeleteSessionLeaseClearedOnlyAfterConfirmedClose verifies F5 in DeleteSession:
// lease is preserved when ds.Close fails and cleared only after ds.Close succeeds.
func TestDeleteSessionLeaseClearedOnlyAfterConfirmedClose(t *testing.T) {
	t.Run("close_error_preserves_lease", func(t *testing.T) {
		store := newMockStore("node-1", "epoch-1")
		closeCalled := make(chan struct{})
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
					close(closeCalled)
					return errors.New("still alive")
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
		if err := eng.Shutdown(context.Background()); err != nil {
			t.Fatalf("Shutdown: %v", err)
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

// TestSinkTurnCompletedDuringStoppingAndNewSendWaitsForStopDone verifies F1:
// 1) sink turn(completed) arriving during stopping MUST NOT clear stopping or start queue before ds.Close() returns.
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
		CommandID: "cmd-f1-turn1",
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
			CommandID: "cmd-f1-turn2",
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

// TestUnixProcessKillerIdentityMismatchDoesNotSignal verifies F3:
// UnixProcessKiller refuses to signal a process whose current OS identity does not match the lease
// (or when identity is empty), and Engine.Start preserves the lease if KillProcessGroup errors.
func TestUnixProcessKillerIdentityMismatchDoesNotSignal(t *testing.T) {
	selfPID := os.Getpid()

	killer := engine.NewUnixProcessKiller(100 * time.Millisecond)
	killer.IdentityFunc = func(pid int) string {
		if pid == selfPID {
			return "linux:99999:unrelated-reused-proc"
		}
		return ""
	}

	// If UnixProcessKiller wrongly sent SIGTERM to selfPID, this test process would terminate.
	err := killer.KillProcessGroup(context.Background(), domain.RuntimeLease{
		SessionID:       "sess-f3",
		LaunchAttemptID: 1,
		PID:             selfPID,
		PGID:            selfPID,
		ProcessIdentity: "linux:11111:old-codex",
	})
	if err != nil {
		t.Fatalf("KillProcessGroup with mismatched identity returned error: %v", err)
	}

	// Empty current identity (dead/missing process) must also be a safe no-op returning nil.
	killer.IdentityFunc = func(int) string { return "" }
	if err := killer.KillProcessGroup(context.Background(), domain.RuntimeLease{
		SessionID:       "sess-f3-dead",
		LaunchAttemptID: 2,
		PID:             selfPID,
		PGID:            selfPID,
		ProcessIdentity: "linux:11111:old-codex",
	}); err != nil {
		t.Fatalf("KillProcessGroup with empty current identity returned error: %v", err)
	}

	// Engine.Start must NOT clear a stale lease when ProcessKiller returns an error.
	store := newMockStore("node-1", "epoch-1")
	store.mu.Lock()
	store.leases["sess-stale"] = domain.RuntimeLease{
		SessionID:       "sess-stale",
		LaunchAttemptID: 5,
		PID:             999999,
		PGID:            999999,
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

// TestStopIdleSessionResumeQueueAndSend verifies F4:
// CreateSession -> StopSession (idempotent) -> ResumeQueue -> Send never gets stuck in 'stopping'.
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
		CommandID: "cmd-f4-send",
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
		CommandID: "create-f4-stale-stopping",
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

// TestCancelledContextStillFinalizesDirectSendSteerAndDialog verifies F6:
// cancelling the caller context during driver SendInput / Steer / RespondDialog still commits
// FinishDelivery / FinishDialogAnswer with a detached non-cancelled context.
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
		CommandID: "cmd-f6-warmup",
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
		CommandID: "cmd-f6-steer",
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
		RequestID:   "dlg-f6",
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
		CommandID:  "cmd-f6-dlg",
		SessionID:  sess.ID,
		RequestID:  "dlg-f6",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	})
	if err != nil {
		t.Fatalf("RespondDialog should finalize with detached ctx, got err: %v", err)
	}
	if dlgRes.State != domain.DialogStateUncertain {
		t.Fatalf("dialog state = %s, want uncertain", dlgRes.State)
	}
	store.mu.Lock()
	persistedDlg := store.dialogs["dlg-f6"]
	store.mu.Unlock()
	if persistedDlg.State != domain.DialogStateUncertain {
		t.Fatalf("persisted dialog state = %s, want uncertain", persistedDlg.State)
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
		CommandID: "cmd-f6-send",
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

// TestQueueDispatchPublishesUserMessageAndPassesTurnID verifies F9:
// ClaimNextQueuedForDispatch publishes both queue(dispatched) and message(user) events in seq order
// and passes lease.TurnID (or lease.AttemptID fallback) to ds.SendInput.
func TestQueueDispatchPublishesUserMessageAndPassesTurnID(t *testing.T) {
	for _, fallbackToAttempt := range []bool{false, true} {
		name := "uses_lease_turn_id"
		if fallbackToAttempt {
			name = "falls_back_to_attempt_id"
		}
		t.Run(name, func(t *testing.T) {
			store := newMockStore("node-1", "epoch-1")
			store.emitQueueMsgEvent = true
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
				CommandID: "cmd-f9-init",
				SessionID: sess.ID,
				Mode:      domain.InputModeSend,
				Text:      "initial",
			}); err != nil {
				t.Fatalf("SubmitInput initial: %v", err)
			}
			<-gotInputCh

			enqRes, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
				CommandID: "cmd-f9-q1",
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

			// Verify subscriber receives queue(dispatched) followed by message(role="user") in ascending seq order.
			var seenQueueSeq, seenMsgSeq int64
			deadline := time.After(2 * time.Second)
			for seenQueueSeq == 0 || seenMsgSeq == 0 {
				select {
				case ev := <-sub.Events():
					if ev.Kind == domain.StreamEventKindQueue {
						var qp domain.QueueEventPayload
						if json.Unmarshal(ev.PayloadJSON, &qp) == nil && qp.Action == domain.QueueActionDispatched {
							seenQueueSeq = ev.Seq
						}
					}
					if ev.Kind == domain.StreamEventKindMessage {
						var mp domain.MessageEventPayload
						if json.Unmarshal(ev.PayloadJSON, &mp) == nil && mp.Role == "user" && mp.Text == "queued prompt" {
							seenMsgSeq = ev.Seq
						}
					}
				case <-deadline:
					t.Fatalf("timed out waiting for queue+message events (queueSeq=%d msgSeq=%d)", seenQueueSeq, seenMsgSeq)
				}
			}
			if seenMsgSeq <= seenQueueSeq {
				t.Fatalf("expected user message seq (%d) > queue dispatched seq (%d)", seenMsgSeq, seenQueueSeq)
			}
		})
	}
}

// TestConcurrentPatchSessionShellDeltasStrictSeqOrder verifies F11:
// concurrent PatchSession calls on two sessions A and B publish ShellDeltas in strict ascending seq order
// without dropping either session.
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
		CommandID: "create-f11-A",
		Title:     "Session A",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession A: %v", err)
	}
	resB, err := eng.CreateSession(context.Background(), domain.CreateSessionCmd{
		CommandID: "create-f11-B",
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

// TestSubmitInputAttachmentVerification verifies F16:
// forged attachments without valid uploads/<id>.meta.json are rejected with ErrForbidden,
// while valid uploaded attachments are replaced with server-authoritative RelativePath and MimeType.
func TestSubmitInputAttachmentVerification(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	ws := &mockWorkspace{
		strictFiles: true,
		files:       make(map[string]domain.FileContent),
	}

	var receivedAttachments []domain.AttachmentRef
	var driverSendCalls atomic.Int32
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(7501, "native-7501", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				driverSendCalls.Add(1)
				receivedAttachments = append([]domain.AttachmentRef(nil), input.Attachments...)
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

	// 1) Forged relativePath "/etc/passwd" without valid uploads/<id>.meta.json -> ErrForbidden.
	for _, badAtt := range []domain.AttachmentRef{
		{ID: "forged-1", Name: "passwd", RelativePath: "/etc/passwd", MimeType: "image/png"},
		{ID: "", Name: "passwd", RelativePath: "/etc/passwd", MimeType: "image/png"},
		{ID: "../escape", Name: "passwd", RelativePath: "/etc/passwd", MimeType: "image/png"},
		{ID: "sub/id", Name: "passwd", RelativePath: "/etc/passwd", MimeType: "image/png"},
		{ID: "nul\x00id", Name: "passwd", RelativePath: "/etc/passwd", MimeType: "image/png"},
	} {
		_, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
			CommandID:   "cmd-f16-bad-" + badAtt.ID,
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

	// 2) Valid sidecar uploads/att-valid.meta.json + uploaded file -> client-supplied RelativePath & MimeType are overwritten!
	serverRef := domain.AttachmentRef{
		ID:           "att-valid",
		Name:         "diagram.png",
		RelativePath: "uploads/att-valid-diagram.png",
		MimeType:     "image/png",
		SizeBytes:    128,
		CreatedAt:    time.Now().UTC().Truncate(time.Second),
	}
	metaRaw, _ := json.Marshal(serverRef)
	ws.mu.Lock()
	ws.files["uploads/att-valid.meta.json"] = domain.FileContent{
		Path:    "uploads/att-valid.meta.json",
		Content: string(metaRaw),
	}
	ws.files["uploads/att-valid-diagram.png"] = domain.FileContent{
		Path:   "uploads/att-valid-diagram.png",
		Binary: true,
	}
	ws.mu.Unlock()

	_, err = eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-f16-valid-send",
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
		t.Fatalf("SubmitInput with valid attachment failed: %v", err)
	}
	if len(receivedAttachments) != 1 {
		t.Fatalf("expected 1 attachment delivered to driver, got %d", len(receivedAttachments))
	}
	got := receivedAttachments[0]
	if got.RelativePath != serverRef.RelativePath || got.MimeType != serverRef.MimeType || got.Name != serverRef.Name {
		t.Fatalf("expected server-verified attachment %+v, got %+v", serverRef, got)
	}

	// 3) Queue mode also replaces client attachment with server-verified metadata.
	qRes, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-f16-valid-queue",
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

	// 4) Corrupted/escaped meta.json pointing outside uploads/ is rejected with ErrForbidden.
	badMeta, _ := json.Marshal(domain.AttachmentRef{
		ID:           "att-escape",
		Name:         "secret",
		RelativePath: "uploads/../secret.txt",
		MimeType:     "text/plain",
	})
	ws.mu.Lock()
	ws.files["uploads/att-escape.meta.json"] = domain.FileContent{
		Path:    "uploads/att-escape.meta.json",
		Content: string(badMeta),
	}
	ws.mu.Unlock()
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID:   "cmd-f16-escape-meta",
		SessionID:   sess.ID,
		Mode:        domain.InputModeQueue,
		Text:        "escape",
		Attachments: []domain.AttachmentRef{{ID: "att-escape"}},
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("escaped meta.json error = %v, want ErrForbidden", err)
	}
}
