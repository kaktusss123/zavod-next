package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func createTestSession(t *testing.T, eng *engine.Engine, harness string) domain.Session {
	t.Helper()
	res, err := eng.CreateSession(context.Background(), domain.CreateSessionCmd{
		CommandID: "create-" + harness,
		Title:     "Test Session",
		Harness:   harness,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return res.Session
}

func emitTurnCompleted(t *testing.T, sink domain.DriverEventSink, sessionID string) {
	t.Helper()
	raw, _ := json.Marshal(domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusCompleted,
	})
	if err := sink.OnEvent(context.Background(), domain.NewStreamEvent{
		StreamID:    sessionID + ":root",
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: raw,
		CreatedAt:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("OnEvent turn completed: %v", err)
	}
}

// TestBeforeWriteGuardBlocksStdinOnStop verifies that holding mockDriver.SendInput before
// guard.BeforeWrite, calling StopSession, then releasing the driver produces 0 stdin writes
// and finalizes the delivery attempt as not_sent.
func TestBeforeWriteGuardBlocksStdinOnStop(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	ws := &mockWorkspace{}
	killer := &mockKiller{}

	enteredSend := make(chan struct{})
	releaseSend := make(chan struct{})

	var activeDS *mockDriverSession
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(1001, "native-1", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				_ = ds.Close(context.Background())
				return nil, err
			}
			ds.sendHook = func(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				close(enteredSend)
				<-releaseSend
				if err := guard.BeforeWrite(); err != nil {
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "before_write_blocked", Err: err}
				}
				ds.stdinWrite.Add(1)
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			activeDS = ds
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:         store,
		Workspace:     ws,
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
		ProcessKiller: killer,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")

	var submitRes domain.SubmitInputResult
	var submitErr error
	submitDone := make(chan struct{})
	go func() {
		defer close(submitDone)
		submitRes, submitErr = eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
			CommandID: "cmd-send-1",
			SessionID: sess.ID,
			Mode:      domain.InputModeSend,
			Text:      "do not write me",
		})
	}()

	<-enteredSend

	if err := eng.StopSession(context.Background(), sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}

	close(releaseSend)
	<-submitDone

	if submitErr != nil {
		t.Fatalf("SubmitInput unexpected error: %v", submitErr)
	}
	if submitRes.DeliveryState != domain.DeliveryStateNotSent {
		t.Fatalf("expected DeliveryState=%s, got %s", domain.DeliveryStateNotSent, submitRes.DeliveryState)
	}
	if activeDS.stdinWrite.Load() != 0 {
		t.Fatalf("expected 0 stdin writes, got %d", activeDS.stdinWrite.Load())
	}

	store.mu.Lock()
	att := store.attempts[submitRes.DeliveryAttemptID]
	persistedSess := store.sessions[sess.ID]
	store.mu.Unlock()

	if att.State != domain.DeliveryStateNotSent {
		t.Fatalf("expected persisted attempt state=not_sent, got %s", att.State)
	}
	if !persistedSess.QueuePaused {
		t.Fatalf("expected session queue_paused=true after StopSession")
	}
}

// TestStopSessionNonBlockingUnderBlockedDriver verifies that StopSession returns in < 50ms
// even when mockDriver.SendInput and StopTurn are blocked for 5 seconds, and immediately sets queue_paused=true.
func TestStopSessionNonBlockingUnderBlockedDriver(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	ws := &mockWorkspace{}

	enteredSend := make(chan struct{})
	unblockDriver := make(chan struct{})
	stopCalled := make(chan struct{}, 1)

	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(2002, "native-2", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			ds.sendHook = func(ctx context.Context, _ domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				close(enteredSend)
				select {
				case <-time.After(5 * time.Second):
				case <-unblockDriver:
				case <-ctx.Done():
				}
				if err := guard.BeforeWrite(); err != nil {
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
				}
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			ds.stopHook = func(ctx context.Context) error {
				select {
				case stopCalled <- struct{}{}:
				default:
				}
				select {
				case <-time.After(5 * time.Second):
				case <-unblockDriver:
				case <-ctx.Done():
				}
				return nil
			}
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:            store,
		Workspace:        ws,
		Drivers:          map[string]domain.HarnessDriver{"codex": drv},
		ProcessKiller:    &mockKiller{},
		StopGraceTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}

	sess := createTestSession(t, eng, "codex")

	sendCtx, cancelSend := context.WithCancel(context.Background())
	sendDone := make(chan struct{})
	go func() {
		defer close(sendDone)
		_, _ = eng.SubmitInput(sendCtx, domain.SubmitInputCmd{
			CommandID: "cmd-hung-1",
			SessionID: sess.ID,
			Mode:      domain.InputModeSend,
			Text:      "hang cli",
		})
	}()

	<-enteredSend

	start := time.Now()
	if err := eng.StopSession(context.Background(), sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed >= 50*time.Millisecond {
		t.Fatalf("StopSession blocked for %v, expected < 50ms", elapsed)
	}

	persisted, err := store.GetSession(context.Background(), sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if !persisted.QueuePaused {
		t.Fatalf("expected queue_paused=true immediately after StopSession")
	}

	select {
	case <-stopCalled:
	case <-time.After(time.Second):
		t.Fatalf("expected driver.StopTurn to be invoked asynchronously")
	}

	close(unblockDriver)
	cancelSend()
	<-sendDone
	if err := eng.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

// TestResumeVsDeleteAndStopInOnSpawnedWindow verifies that when StopSession or DeleteSession
// races during Start/onSpawned, onSpawned returns ErrLaunchSuperseded and the late child receives Close().
func TestResumeVsDeleteAndStopInOnSpawnedWindow(t *testing.T) {
	cases := []struct {
		name   string
		action func(eng *engine.Engine, sessionID string) error
	}{
		{
			name: "StopSession_during_onSpawned",
			action: func(eng *engine.Engine, sessionID string) error {
				return eng.StopSession(context.Background(), sessionID)
			},
		},
		{
			name: "DeleteSession_during_onSpawned",
			action: func(eng *engine.Engine, sessionID string) error {
				return eng.DeleteSession(context.Background(), sessionID)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newMockStore("node-1", "epoch-1")
			enteredStart := make(chan struct{})
			proceedOnSpawned := make(chan struct{})

			var spawnedDS *mockDriverSession
			var onSpawnedErr error

			drv := &mockDriver{
				name: "codex",
				caps: domain.Capabilities{Harness: "codex"},
				onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
					ds := newMockDriverSession(3003, "native-3", sink)
					spawnedDS = ds
					close(enteredStart)
					<-proceedOnSpawned

					onSpawnedErr = onSpawned(domain.RuntimeLease{
						SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
						PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
					})
					if onSpawnedErr != nil {
						_ = ds.Close(context.Background())
						return nil, onSpawnedErr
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

			submitErrCh := make(chan error, 1)
			go func() {
				_, sErr := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
					CommandID: "cmd-resume-race",
					SessionID: sess.ID,
					Mode:      domain.InputModeSend,
					Text:      "resume me",
				})
				submitErrCh <- sErr
			}()

			<-enteredStart

			if err := tc.action(eng, sess.ID); err != nil {
				t.Fatalf("racing action failed: %v", err)
			}

			close(proceedOnSpawned)
			submitErr := <-submitErrCh

			if !errors.Is(onSpawnedErr, domain.ErrLaunchSuperseded) {
				t.Fatalf("expected onSpawned to return ErrLaunchSuperseded, got %v", onSpawnedErr)
			}
			if !errors.Is(submitErr, domain.ErrLaunchSuperseded) {
				t.Fatalf("expected SubmitInput to return ErrLaunchSuperseded, got %v", submitErr)
			}
			if spawnedDS.closeCalls.Load() < 1 {
				t.Fatalf("expected late process Close() to be called, got %d", spawnedDS.closeCalls.Load())
			}
		})
	}
}

// TestQueueEditAndIntakeReplay verifies:
// enqueue A -> edit A->B -> replay intakeCommandId(A) returns receipt of A (replayed) ->
// on dispatch, driver receives B exactly once.
func TestQueueEditAndIntakeReplay(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")

	var mu sync.Mutex
	var delivered []string
	deliveredCh := make(chan string, 4)
	var activeSink domain.DriverEventSink

	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(4004, "native-4", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			activeSink = sink
			ds.sendHook = func(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				if err := guard.BeforeWrite(); err != nil {
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
				}
				mu.Lock()
				delivered = append(delivered, input.Text)
				mu.Unlock()
				deliveredCh <- input.Text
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

	// Start an active turn so queued messages stay queued while we edit them.
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-initial",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "initial turn",
	}); err != nil {
		t.Fatalf("SubmitInput initial: %v", err)
	}
	if got := <-deliveredCh; got != "initial turn" {
		t.Fatalf("expected initial turn, got %q", got)
	}

	// 1. Enqueue A with intakeCommandId("cmd-A")
	enqRes, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-A",
		BodyHash:  "hash-A",
		SessionID: sess.ID,
		Mode:      domain.InputModeQueue,
		Text:      "message A",
	})
	if err != nil {
		t.Fatalf("enqueue A: %v", err)
	}
	if enqRes.Replayed || enqRes.QueuedMessage == nil {
		t.Fatalf("expected fresh queued message, got %+v", enqRes)
	}
	msgID := enqRes.QueuedMessage.ID

	// 2. Edit A -> B (bumps version, preserves intakeCommandId)
	updated, err := eng.UpdateQueuedMessage(context.Background(), sess.ID, msgID, "message B")
	if err != nil {
		t.Fatalf("UpdateQueuedMessage: %v", err)
	}
	if updated.Version != 2 || updated.Text != "message B" {
		t.Fatalf("unexpected updated queued message: %+v", updated)
	}

	// 3. Replay intakeCommandId("cmd-A") with same bodyHash -> returns receipt of A, no duplicate queued item
	replayRes, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-A",
		BodyHash:  "hash-A",
		SessionID: sess.ID,
		Mode:      domain.InputModeQueue,
		Text:      "message A",
	})
	if err != nil {
		t.Fatalf("replay enqueue A: %v", err)
	}
	if !replayRes.Replayed {
		t.Fatalf("expected Replayed=true for intakeCommandId(A)")
	}
	if replayRes.QueuedMessage == nil || replayRes.QueuedMessage.Text != "message A" {
		t.Fatalf("expected original receipt A, got %+v", replayRes.QueuedMessage)
	}

	// 4. Complete initial turn -> dispatcher sends B exactly once
	emitTurnCompleted(t, activeSink, sess.ID)

	select {
	case got := <-deliveredCh:
		if got != "message B" {
			t.Fatalf("expected dispatched message 'message B', got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for queued message B dispatch")
	}

	// Complete second turn and verify nothing else is dispatched
	emitTurnCompleted(t, activeSink, sess.ID)
	select {
	case extra := <-deliveredCh:
		t.Fatalf("unexpected duplicate dispatch: %q", extra)
	case <-time.After(100 * time.Millisecond):
	}

	mu.Lock()
	gotAll := append([]string(nil), delivered...)
	mu.Unlock()
	if len(gotAll) != 2 || gotAll[0] != "initial turn" || gotAll[1] != "message B" {
		t.Fatalf("unexpected delivered sequence: %v", gotAll)
	}
}

// TestCrashInjectionBeforeAndAfterDriverSend verifies that failpoints before or after driver.SendInput
// leave the delivery attempt dispatching in store, and after restart Engine.Start marks it uncertain
// without auto-retrying, while cleaning up stale leases via ProcessKiller.
func TestCrashInjectionBeforeAndAfterDriverSend(t *testing.T) {
	cases := []struct {
		name           string
		point          engine.FailpointPoint
		wantDriverSend int32
	}{
		{
			name:           "crash_before_driver_send",
			point:          engine.FailpointBeforeDriverSend,
			wantDriverSend: 0,
		},
		{
			name:           "crash_after_driver_send",
			point:          engine.FailpointAfterDriverSend,
			wantDriverSend: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newMockStore("node-1", "epoch-1")
			var driverSendCount atomic.Int32

			makeDriver := func() *mockDriver {
				return &mockDriver{
					name: "codex",
					caps: domain.Capabilities{Harness: "codex"},
					onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
						ds := newMockDriverSession(5005, "native-5", sink)
						if err := onSpawned(domain.RuntimeLease{
							SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
							PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
						}); err != nil {
							return nil, err
						}
						ds.sendHook = func(_ context.Context, _ domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
							if err := guard.BeforeWrite(); err != nil {
								return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
							}
							driverSendCount.Add(1)
							return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
						}
						return ds, nil
					},
				}
			}

			eng1, err := engine.New(engine.Config{
				Store:         store,
				Workspace:     &mockWorkspace{},
				Drivers:       map[string]domain.HarnessDriver{"codex": makeDriver()},
				ProcessKiller: &mockKiller{},
				Failpoint: func(_ context.Context, point engine.FailpointPoint, _ string) error {
					if point == tc.point {
						return errInjectedCrash
					}
					return nil
				},
			})
			if err != nil {
				t.Fatalf("engine.New #1: %v", err)
			}
			if err := eng1.Start(context.Background()); err != nil {
				t.Fatalf("eng1.Start: %v", err)
			}

			sess := createTestSession(t, eng1, "codex")

			_, err = eng1.SubmitInput(context.Background(), domain.SubmitInputCmd{
				CommandID: "cmd-crash-1",
				SessionID: sess.ID,
				Mode:      domain.InputModeSend,
				Text:      "risky prompt",
			})
			if !errors.Is(err, errInjectedCrash) {
				t.Fatalf("expected injected crash error, got %v", err)
			}
			if driverSendCount.Load() != tc.wantDriverSend {
				t.Fatalf("expected driverSendCount=%d before restart, got %d", tc.wantDriverSend, driverSendCount.Load())
			}

			// Simulate process crash (do NOT call eng1.Shutdown) -> boot fresh engine on same store!
			killer2 := &mockKiller{}
			eng2, err := engine.New(engine.Config{
				Store:         store,
				Workspace:     &mockWorkspace{},
				Drivers:       map[string]domain.HarnessDriver{"codex": makeDriver()},
				ProcessKiller: killer2,
			})
			if err != nil {
				t.Fatalf("engine.New #2: %v", err)
			}
			if err := eng2.Start(context.Background()); err != nil {
				t.Fatalf("eng2.Start: %v", err)
			}
			defer func() { _ = eng2.Shutdown(context.Background()) }()

			// Verify stale runtime lease was killed and cleared on startup
			killer2.mu.Lock()
			killedLen := len(killer2.killed)
			killer2.mu.Unlock()
			if killedLen != 1 {
				t.Fatalf("expected 1 stale lease killed on startup, got %d", killedLen)
			}
			staleAfter, _ := store.ListStaleLeases(context.Background())
			if len(staleAfter) != 0 {
				t.Fatalf("expected 0 remaining stale leases, got %d", len(staleAfter))
			}

			// Verify attempt is marked uncertain and NOT auto-retried
			store.mu.Lock()
			var attempts []domain.DeliveryAttempt
			for _, a := range store.attempts {
				attempts = append(attempts, a)
			}
			store.mu.Unlock()

			if len(attempts) != 1 {
				t.Fatalf("expected 1 delivery attempt, got %d", len(attempts))
			}
			if attempts[0].State != domain.DeliveryStateUncertain {
				t.Fatalf("expected delivery attempt state=uncertain after restart, got %s", attempts[0].State)
			}
			if driverSendCount.Load() != tc.wantDriverSend {
				t.Fatalf("expected NO auto-retry after restart (count=%d), got %d", tc.wantDriverSend, driverSendCount.Load())
			}
		})
	}
}

func TestSubmitInputBusySessionReturnsSessionBusyBeforeReceipt(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(6006, "native-busy", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			ds.sendHook = func(_ context.Context, _ domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				if err := guard.BeforeWrite(); err != nil {
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
				}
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

	// Start an active turn from another client/tab.
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-tab-1",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "turn from another tab",
	}); err != nil {
		t.Fatalf("first SubmitInput: %v", err)
	}

	// A fresh direct send while the session is busy must fail with session_busy before any receipt is stored.
	_, err = eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-tab-2",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "first-send prompt",
	})
	if !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonSessionBusy {
		t.Fatalf("busy SubmitInput err = %v (reason=%q), want ErrConflict(session_busy)", err, domain.ConflictReasonOf(err))
	}
	store.mu.Lock()
	_, hasReceipt := store.receipts["cmd-tab-2"]
	store.mu.Unlock()
	if hasReceipt {
		t.Fatal("busy rejection must happen before recording an intake receipt")
	}

	// Reusing an already accepted key with different text while busy must report idempotency_key_conflict, not session_busy.
	_, err = eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-tab-1",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "different body for same key",
	})
	if !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonIdempotencyKeyConflict {
		t.Fatalf("key collision err = %v (reason=%q), want ErrConflict(idempotency_key_conflict)", err, domain.ConflictReasonOf(err))
	}
}
