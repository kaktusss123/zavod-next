package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func TestEngineNeedsRestartPausesQueueBlocksActionsAndRecoversOnRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st := newMockStore("node-rg", "epoch-rg")

	var (
		mu       sync.Mutex
		sessions []*mockDriverSession
		turns    []string
	)
	drv := &mockDriver{
		name: "generic",
		caps: domain.Capabilities{Harness: "generic", SupportsSteer: true, SupportsNativeResume: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			nativeID := spec.NativeSessionID
			if nativeID == "" {
				nativeID = "native-rg-1"
			}
			ds := newMockDriverSession(3000+int(spec.LaunchAttemptID), nativeID, sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				_ = ds.Close(context.Background())
				return nil, err
			}
			ds.sendHook = func(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				if guard.BeforeWrite != nil {
					if err := guard.BeforeWrite(); err != nil {
						return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "guard_rejected", Err: err}
					}
				}
				ds.stdinWrite.Add(1)
				mu.Lock()
				ds.sentInputs = append(ds.sentInputs, input.Text)
				turns = append(turns, input.TurnID)
				mu.Unlock()
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			mu.Lock()
			sessions = append(sessions, ds)
			mu.Unlock()
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     &mockWorkspace{},
		Drivers:       map[string]domain.HarnessDriver{"generic": drv},
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "generic")

	// 1. Start an active turn.
	res1, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-send-1",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "first prompt",
	})
	if err != nil || res1.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SubmitInput(send 1): res=%+v err=%v", res1, err)
	}

	// 2. Enqueue a follow-up message while turn 1 is active.
	enq, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-queue-1",
		SessionID: sess.ID,
		Mode:      domain.InputModeQueue,
		Text:      "queued follow-up",
	})
	if err != nil || enq.QueuedMessage == nil {
		t.Fatalf("SubmitInput(queue): res=%+v err=%v", enq, err)
	}
	queuedID := enq.QueuedMessage.ID
	queuedVersion := enq.QueuedMessage.Version

	mu.Lock()
	ds1 := sessions[0]
	turn1 := turns[0]
	mu.Unlock()

	// 3. Process marks itself unsafe to reuse while turn 1 is still active.
	ds1.needsRestart.Store(true)

	// Guarded and legacy steer on a tainted live process must return structured restart_required conflict.
	steerText := "must be blocked steer"
	if _, err := eng.SteerSession(ctx, domain.SteerSessionCmd{
		CommandID:      "cmd-steer-blocked",
		SessionID:      sess.ID,
		ExpectedTurnID: turn1,
		Text:           &steerText,
	}); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonRestartRequired {
		t.Fatalf("SteerSession on tainted process err = %v (reason=%q), want ErrConflict(restart_required)", err, domain.ConflictReasonOf(err))
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-legacy-steer-blocked",
		SessionID: sess.ID,
		Mode:      domain.InputModeSteer,
		Text:      "must be blocked legacy steer",
	}); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonRestartRequired {
		t.Fatalf("SubmitInput(steer) on tainted process err = %v (reason=%q), want ErrConflict(restart_required)", err, domain.ConflictReasonOf(err))
	}

	// Complete turn 1 on the tainted process.
	rawDone, err := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	if err != nil {
		t.Fatal(err)
	}
	if err := ds1.sink.OnEvent(ctx, domain.NewStreamEvent{
		TurnID: turn1, Kind: domain.StreamEventKindTurn, PayloadJSON: rawDone,
	}); err != nil {
		t.Fatalf("OnEvent(turn completed): %v", err)
	}

	// 4. Queue must be paused in store and queued message untouched (not dispatched).
	afterSess, err := st.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if !afterSess.QueuePaused {
		t.Fatalf("expected queuePaused=true after NeedsRestart turn end, got %+v", afterSess)
	}
	qMsg, err := st.GetQueuedMessage(ctx, sess.ID, queuedID)
	if err != nil {
		t.Fatalf("GetQueuedMessage: %v", err)
	}
	if qMsg.Version != queuedVersion || qMsg.State != domain.QueuedMessageStateQueued {
		t.Fatalf("queued message mutated unexpectedly: %+v", qMsg)
	}
	if got := ds1.stdinWrite.Load(); got != 1 {
		t.Fatalf("tainted process received %d writes, want 1", got)
	}

	// 5. Manual send and ResumeQueue must be rejected deterministically with structured restart_required conflict before touching driver/queue.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-send-blocked",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "must be blocked",
	}); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonRestartRequired {
		t.Fatalf("SubmitInput(send) on tainted process err = %v (reason=%q), want ErrConflict(restart_required)", err, domain.ConflictReasonOf(err))
	}
	if err := eng.ResumeQueue(ctx, sess.ID); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonRestartRequired {
		t.Fatalf("ResumeQueue on tainted process err = %v (reason=%q), want ErrConflict(restart_required)", err, domain.ConflictReasonOf(err))
	}
	stillPaused, err := st.GetSession(ctx, sess.ID)
	if err != nil || !stillPaused.QueuePaused {
		t.Fatalf("ResumeQueue must not unpause queue on tainted process: %+v err=%v", stillPaused, err)
	}
	if got := ds1.stdinWrite.Load(); got != 1 {
		t.Fatalf("tainted process received extra write after blocked actions: %d", got)
	}

	// 6. Explicit RestartSession retires ds1, starts clean ds2 with same native session, and preserves pause.
	if err := eng.RestartSession(ctx, sess.ID); err != nil {
		t.Fatalf("RestartSession: %v", err)
	}
	afterRestart, err := st.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession after restart: %v", err)
	}
	if !afterRestart.QueuePaused {
		t.Fatalf("RestartSession must preserve queuePaused=true, got %+v", afterRestart)
	}
	if afterRestart.NativeSessionID != "native-rg-1" {
		t.Fatalf("RestartSession lost nativeSessionId: %q", afterRestart.NativeSessionID)
	}
	mu.Lock()
	if len(sessions) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 launched sessions after restart, got %d", len(sessions))
	}
	ds2 := sessions[1]
	mu.Unlock()
	if ds2.stdinWrite.Load() != 0 {
		t.Fatalf("RestartSession must not auto-dispatch paused queue, got %d writes", ds2.stdinWrite.Load())
	}

	// 7. Explicit ResumeQueue now succeeds and dispatches the queued message exactly once on ds2.
	if err := eng.ResumeQueue(ctx, sess.ID); err != nil {
		t.Fatalf("ResumeQueue after restart: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ds2.stdinWrite.Load() >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := ds2.stdinWrite.Load(); got != 1 {
		t.Fatalf("expected exactly 1 queued dispatch on clean ds2, got %d", got)
	}
	mu.Lock()
	sent2 := append([]string(nil), ds2.sentInputs...)
	mu.Unlock()
	if len(sent2) != 1 || sent2[0] != "queued follow-up" {
		t.Fatalf("unexpected inputs sent to clean ds2: %v", sent2)
	}
}

func TestEngineNeedsRestartClearsAfterConfirmedProcessExit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st := newMockStore("node-exit", "epoch-exit")
	var (
		mu       sync.Mutex
		sessions []*mockDriverSession
		turns    []string
	)
	drv := &mockDriver{
		name: "generic",
		caps: domain.Capabilities{Harness: "generic", SupportsSteer: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(4000+int(spec.LaunchAttemptID), "native-exit-1", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				ds.stdinWrite.Add(1)
				mu.Lock()
				turns = append(turns, input.TurnID)
				mu.Unlock()
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			mu.Lock()
			sessions = append(sessions, ds)
			mu.Unlock()
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     &mockWorkspace{},
		Drivers:       map[string]domain.HarnessDriver{"generic": drv},
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "generic")
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-1", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "one",
	}); err != nil {
		t.Fatalf("SubmitInput 1: %v", err)
	}

	mu.Lock()
	ds1 := sessions[0]
	turn1 := turns[0]
	mu.Unlock()
	ds1.needsRestart.Store(true)
	rawDone, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	if err := ds1.sink.OnEvent(ctx, domain.NewStreamEvent{
		TurnID: turn1, Kind: domain.StreamEventKindTurn, PayloadJSON: rawDone,
	}); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}

	// Confirmed process exit removes the tainted live process; next send launches a fresh one.
	ds1.sink.OnProcessExit(ctx, 1, nil)
	res2, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-2", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "two",
	})
	if err != nil || res2.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SubmitInput after confirmed exit: res=%+v err=%v", res2, err)
	}
	mu.Lock()
	count := len(sessions)
	mu.Unlock()
	if count != 2 {
		t.Fatalf("expected fresh process launch after confirmed exit, got %d launches", count)
	}
}

func TestEngineNeedsRestartPauseStoreFailureFailsClosedAndRecoversOnStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st := newMockStore("node-pfail", "epoch-pfail")
	var (
		mu       sync.Mutex
		sessions []*mockDriverSession
		turns    []string
	)
	drv := &mockDriver{
		name: "generic",
		caps: domain.Capabilities{Harness: "generic", SupportsSteer: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(5000+int(spec.LaunchAttemptID), "native-pfail", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				ds.stdinWrite.Add(1)
				mu.Lock()
				turns = append(turns, input.TurnID)
				mu.Unlock()
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			mu.Lock()
			sessions = append(sessions, ds)
			mu.Unlock()
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     &mockWorkspace{},
		Drivers:       map[string]domain.HarnessDriver{"generic": drv},
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "generic")
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-pfail-send", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "first",
	}); err != nil {
		t.Fatalf("SubmitInput(send): %v", err)
	}
	enq, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-pfail-queue", SessionID: sess.ID, Mode: domain.InputModeQueue, Text: "queued",
	})
	if err != nil || enq.QueuedMessage == nil {
		t.Fatalf("SubmitInput(queue): res=%+v err=%v", enq, err)
	}
	queuedID := enq.QueuedMessage.ID
	queuedVersion := enq.QueuedMessage.Version

	liveSub, err := eng.SubscribeSession(ctx, sess.ID, "", 0)
	if err != nil {
		t.Fatalf("SubscribeSession: %v", err)
	}
	defer liveSub.Close()

	pauseErr := errors.New("store pause failed")
	st.mu.Lock()
	st.onSetQueuePaused = func(_ context.Context, _ string, paused bool) error {
		if paused {
			return pauseErr
		}
		return nil
	}
	st.mu.Unlock()

	mu.Lock()
	ds1 := sessions[0]
	turn1 := turns[0]
	mu.Unlock()

	ds1.needsRestart.Store(true)
	rawDone, err := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	if err != nil {
		t.Fatal(err)
	}
	if err := ds1.sink.OnEvent(ctx, domain.NewStreamEvent{
		TurnID: turn1, Kind: domain.StreamEventKindTurn, PayloadJSON: rawDone,
	}); !errors.Is(err, pauseErr) {
		t.Fatalf("OnEvent(completed) err = %v, want %v", err, pauseErr)
	}

	// Pause was not confirmed: queuePaused must stay false, terminal must not be published,
	// and the queued item must not be dispatched onto the tainted process.
	afterFail, err := st.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if afterFail.QueuePaused {
		t.Fatalf("store QueuePaused unexpectedly became true after failed pause")
	}
	select {
	case ev := <-liveSub.Events():
		t.Fatalf("terminal event must not be published before durable pause: %+v", ev)
	case <-time.After(30 * time.Millisecond):
	}
	qMsg, err := st.GetQueuedMessage(ctx, sess.ID, queuedID)
	if err != nil {
		t.Fatalf("GetQueuedMessage: %v", err)
	}
	if qMsg.Version != queuedVersion || qMsg.State != domain.QueuedMessageStateQueued {
		t.Fatalf("queued message mutated on failed pause: %+v", qMsg)
	}
	if got := ds1.stdinWrite.Load(); got != 1 {
		t.Fatalf("tainted process received %d writes, want 1", got)
	}

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-pfail-blocked", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "blocked",
	}); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonRestartRequired {
		t.Fatalf("SubmitInput(send) err = %v (reason=%q), want ErrConflict(restart_required)", err, domain.ConflictReasonOf(err))
	}
	if err := eng.ResumeQueue(ctx, sess.ID); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonRestartRequired {
		t.Fatalf("ResumeQueue err = %v (reason=%q), want ErrConflict(restart_required)", err, domain.ConflictReasonOf(err))
	}

	// StopSession must remain reactive and cleanly retire the tainted process.
	st.mu.Lock()
	st.onSetQueuePaused = nil
	st.mu.Unlock()
	if err := eng.StopSession(ctx, sess.ID); err != nil {
		t.Fatalf("StopSession recovery failed: %v", err)
	}
	stopped, err := st.GetSession(ctx, sess.ID)
	if err != nil || !stopped.QueuePaused {
		t.Fatalf("expected StopSession to pause queue cleanly: %+v err=%v", stopped, err)
	}
	if got := ds1.stdinWrite.Load(); got != 1 {
		t.Fatalf("tainted process received extra writes during StopSession: %d", got)
	}
}

func TestEngineRestartSessionAutoResumesActiveRunningTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st := newMockStore("node-ar", "epoch-ar")

	var (
		mu       sync.Mutex
		sessions []*mockDriverSession
	)
	drv := &mockDriver{
		name: "generic",
		caps: domain.Capabilities{Harness: "generic", SupportsSteer: true, SupportsNativeResume: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			nativeID := spec.NativeSessionID
			if nativeID == "" {
				nativeID = "native-ar-1"
			}
			ds := newMockDriverSession(5000+int(spec.LaunchAttemptID), nativeID, sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				_ = ds.Close(context.Background())
				return nil, err
			}
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				ds.stdinWrite.Add(1)
				mu.Lock()
				ds.sentInputs = append(ds.sentInputs, input.Text)
				mu.Unlock()
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			mu.Lock()
			sessions = append(sessions, ds)
			mu.Unlock()
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     &mockWorkspace{},
		Drivers:       map[string]domain.HarnessDriver{"generic": drv},
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "generic")

	// Start an active turn and pause the queue with a queued item to verify paused queues stay paused.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-ar-send-1",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "work on task",
	}); err != nil {
		t.Fatalf("SubmitInput(send): %v", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-ar-queue-1",
		SessionID: sess.ID,
		Mode:      domain.InputModeQueue,
		Text:      "later queued item",
	}); err != nil {
		t.Fatalf("SubmitInput(queue): %v", err)
	}
	if _, err := st.SetQueuePaused(ctx, sess.ID, true); err != nil {
		t.Fatalf("SetQueuePaused: %v", err)
	}

	// Restart while the turn is actively running.
	if err := eng.RestartSession(ctx, sess.ID); err != nil {
		t.Fatalf("RestartSession: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	var ds2 *mockDriverSession
	for time.Now().Before(deadline) {
		mu.Lock()
		if len(sessions) >= 2 && sessions[1].stdinWrite.Load() >= 1 {
			ds2 = sessions[1]
			mu.Unlock()
			break
		}
		mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	if ds2 == nil {
		t.Fatalf("expected restarted session ds2 to auto-resume active turn")
	}

	mu.Lock()
	sent2 := append([]string(nil), ds2.sentInputs...)
	mu.Unlock()
	if len(sent2) != 1 || !strings.Contains(sent2[0], "restarted the agent process") {
		t.Fatalf("unexpected auto-resume inputs on ds2: %v", sent2)
	}

	after, err := st.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if !after.QueuePaused {
		t.Fatalf("expected queuePaused=true to remain preserved across restart auto-resume")
	}
}

func TestEngineRestartSessionDoesNotAutoResumeWhenWaitingInput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st := newMockStore("node-ar-wait", "epoch-ar-wait")
	var (
		mu       sync.Mutex
		sessions []*mockDriverSession
	)
	drv := &mockDriver{
		name: "generic",
		caps: domain.Capabilities{Harness: "generic", SupportsSteer: true, SupportsNativeResume: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			nativeID := spec.NativeSessionID
			if nativeID == "" {
				nativeID = "native-ar-wait-1"
			}
			ds := newMockDriverSession(5100+int(spec.LaunchAttemptID), nativeID, sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				_ = ds.Close(context.Background())
				return nil, err
			}
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				ds.stdinWrite.Add(1)
				mu.Lock()
				ds.sentInputs = append(ds.sentInputs, input.Text)
				mu.Unlock()
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			mu.Lock()
			sessions = append(sessions, ds)
			mu.Unlock()
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     &mockWorkspace{},
		Drivers:       map[string]domain.HarnessDriver{"generic": drv},
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "generic")
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-wait-1",
		SessionID: sess.ID,
		Mode:      domain.InputModeSend,
		Text:      "ask permission",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}

	mu.Lock()
	ds1 := sessions[0]
	mu.Unlock()
	if err := ds1.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID:   "dlg-1",
		SessionID:   sess.ID,
		Kind:        "permission",
		PayloadJSON: []byte(`{"tool":"bash"}`),
	}); err != nil {
		t.Fatalf("OnDialogOpen: %v", err)
	}

	if err := eng.RestartSession(ctx, sess.ID); err != nil {
		t.Fatalf("RestartSession: %v", err)
	}
	time.Sleep(100 * time.Millisecond)

	mu.Lock()
	if len(sessions) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 driver sessions, got %d", len(sessions))
	}
	ds2 := sessions[1]
	mu.Unlock()
	if got := ds2.stdinWrite.Load(); got != 0 {
		t.Fatalf("waiting_input session must not auto-resume on restart, got %d writes", got)
	}
}
