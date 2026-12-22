package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type intakeRecord struct {
	receipt     domain.IntakeReceipt
	fingerprint string
}

type intakeFaultMockStore struct {
	*intakeCapableMockStore
	intakeMu        sync.Mutex
	records         map[string]intakeRecord
	queueIntakes    map[string]*domain.IntakeIdentity
	onMarkWrite     func(ctx context.Context, addr domain.IntakeAddress) (bool, error)
	onGetReceipt    func(ctx context.Context, addr domain.IntakeAddress, rec intakeRecord, exists bool) (domain.IntakeReceipt, string, error)
	markWriteCalls  atomic.Int32
	getReceiptCalls atomic.Int32
}

func newIntakeFaultMockStore() *intakeFaultMockStore {
	return &intakeFaultMockStore{
		intakeCapableMockStore: &intakeCapableMockStore{mockStore: newMockStore("node-1", "epoch-1")},
		records:                make(map[string]intakeRecord),
		queueIntakes:           make(map[string]*domain.IntakeIdentity),
	}
}

func (s *intakeFaultMockStore) GetIntakeReceipt(ctx context.Context, addr domain.IntakeAddress) (domain.IntakeReceipt, string, error) {
	s.getReceiptCalls.Add(1)
	s.intakeMu.Lock()
	rec, ok := s.records[addr.CommandID]
	hook := s.onGetReceipt
	s.intakeMu.Unlock()

	if ok && rec.receipt.AttemptID != "" {
		s.mu.Lock()
		if att, exists := s.attempts[rec.receipt.AttemptID]; exists {
			rec.receipt.DeliveryState = att.State
			rec.receipt.Reason = att.ErrorCode
			switch att.State {
			case domain.DeliveryStateNotSent:
				rec.receipt.State = domain.IntakeFailed
			case domain.DeliveryStateDelivered:
				rec.receipt.State = domain.IntakeApplied
			case domain.DeliveryStateUncertain:
				rec.receipt.State = domain.IntakeUncertain
			}
		}
		s.mu.Unlock()
	}

	if hook != nil {
		return hook(ctx, addr, rec, ok)
	}
	if !ok {
		return domain.IntakeReceipt{}, "", domain.ErrNotFound
	}
	return rec.receipt, rec.fingerprint, nil
}

func (s *intakeFaultMockStore) BeginDirectInput(ctx context.Context, req domain.BeginDirectInputReq) (domain.DirectInputLease, error) {
	lease, err := s.mockStore.BeginDirectInput(ctx, req)
	if err != nil {
		return lease, err
	}
	if req.Intake != nil && !lease.Replayed {
		s.intakeMu.Lock()
		s.records[req.Intake.Address.CommandID] = intakeRecord{
			fingerprint: req.Intake.Fingerprint,
			receipt: domain.IntakeReceipt{
				Address:   req.Intake.Address,
				Operation: req.Intake.Operation,
				IntakeResult: domain.IntakeResult{
					SessionID:     req.SessionID,
					AttemptID:     lease.Attempt.AttemptID,
					State:         domain.IntakeAccepted,
					DeliveryState: domain.DeliveryStateDispatching,
				},
			},
		}
		s.intakeMu.Unlock()
	}
	return lease, nil
}

func (s *intakeFaultMockStore) EnqueueMessage(ctx context.Context, cmd domain.EnqueueCmd) (domain.QueuedMessage, *domain.CommandReceipt, *domain.StreamEvent, error) {
	msg, rec, ev, err := s.mockStore.EnqueueMessage(ctx, cmd)
	if err != nil {
		return msg, rec, ev, err
	}
	if cmd.Intake != nil && ev != nil {
		idCopy := *cmd.Intake
		s.intakeMu.Lock()
		s.queueIntakes[msg.ID] = &idCopy
		s.records[cmd.Intake.Address.CommandID] = intakeRecord{
			fingerprint: cmd.Intake.Fingerprint,
			receipt: domain.IntakeReceipt{
				Address:   cmd.Intake.Address,
				Operation: cmd.Intake.Operation,
				IntakeResult: domain.IntakeResult{
					SessionID: cmd.SessionID,
					ResultID:  msg.ID,
					State:     domain.IntakeAccepted,
					Seq:       ev.Seq,
				},
			},
		}
		s.intakeMu.Unlock()
	}
	return msg, rec, ev, nil
}

func (s *intakeFaultMockStore) ClaimNextQueuedForDispatch(ctx context.Context, sessionID string) (*domain.QueuedDispatchLease, error) {
	lease, err := s.mockStore.ClaimNextQueuedForDispatch(ctx, sessionID)
	if err != nil || lease == nil {
		return lease, err
	}
	s.intakeMu.Lock()
	lease.Intake = s.queueIntakes[lease.Message.ID]
	s.intakeMu.Unlock()
	return lease, nil
}

func (s *intakeFaultMockStore) MarkIntakeWritePossible(ctx context.Context, addr domain.IntakeAddress) (bool, error) {
	s.markWriteCalls.Add(1)
	s.intakeMu.Lock()
	hook := s.onMarkWrite
	s.intakeMu.Unlock()
	if hook != nil {
		return hook(ctx, addr)
	}
	return true, nil
}

func acceptInputCommand(
	t *testing.T,
	eng *engine.Engine,
	ctx context.Context,
	commandID, sessionID string,
	mode domain.InputMode,
	text string,
) (domain.IntakeReceipt, error) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"operation": domain.IntakeInput,
		"sessionId": sessionID,
		"body": map[string]any{
			"mode": mode,
			"text": text,
		},
	})
	if err != nil {
		t.Fatalf("marshal intake input: %v", err)
	}
	return eng.AcceptCommand(ctx, domain.IntakeSubmission{
		Address: domain.IntakeAddress{NodeID: "node-1", NodeEpoch: "epoch-1", CommandID: commandID},
		Request: raw,
	})
}

func TestDirectSendPreWriteBoundaryFailureReleasesBusyStatusAndRespectsRaces(t *testing.T) {
	t.Run("releases busy status on single MarkIntakeWritePossible failure so next send succeeds", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		st := newIntakeFaultMockStore()
		var driverWrites atomic.Int32
		var failOnce atomic.Bool
		failOnce.Store(true)
		st.onMarkWrite = func(_ context.Context, _ domain.IntakeAddress) (bool, error) {
			if failOnce.Swap(false) {
				return false, errors.New("injected write boundary failure")
			}
			return true, nil
		}

		drv := &mockDriver{
			name: "codex",
			onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
				ds := newMockDriverSession(1200+int(spec.LaunchAttemptID), "native-1", sink)
				if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
					return nil, err
				}
				ds.sendHook = func(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
					if err := guard.BeforeWrite(); err != nil {
						return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
					}
					driverWrites.Add(1)
					return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
				}
				return ds, nil
			},
		}

		eng, err := engine.New(engine.Config{
			Store: st, Workspace: &mockWorkspace{}, Drivers: map[string]domain.HarnessDriver{"codex": drv}, ProcessKiller: &mockKiller{},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = eng.Shutdown(context.Background()) }()

		sess := createTestSession(t, eng, "codex")
		cmd1 := "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f0001"
		rec1, err := acceptInputCommand(t, eng, ctx, cmd1, sess.ID, domain.InputModeSend, "first")
		if err != nil {
			t.Fatalf("AcceptCommand #1: %v", err)
		}

		// Wait until background direct send finishes not_sent and transitions session to error (not stuck busy).
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			gotSess, gErr := st.GetSession(ctx, sess.ID)
			gotRec, rErr := eng.GetCommandReceipt(ctx, rec1.Address)
			if gErr == nil && rErr == nil && gotSess.Status == domain.SessionStatusError && gotRec.DeliveryState == domain.DeliveryStateNotSent {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		gotRec, err := eng.GetCommandReceipt(ctx, rec1.Address)
		if err != nil || gotRec.DeliveryState != domain.DeliveryStateNotSent {
			t.Fatalf("receipt #1 = (%+v, %v), want NotSent", gotRec, err)
		}
		gotSess, err := st.GetSession(ctx, sess.ID)
		if err != nil || gotSess.Status != domain.SessionStatusError {
			t.Fatalf("session after pre-write failure = (%+v, %v), want error", gotSess, err)
		}
		if got := driverWrites.Load(); got != 0 {
			t.Fatalf("driver received %d writes on pre-write failure, want 0", got)
		}

		// Next allowed direct send must succeed immediately (not rejected as session_busy).
		res2, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-next-ok", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "second",
		})
		if err != nil || res2.DeliveryState != domain.DeliveryStateDelivered {
			t.Fatalf("next SubmitInput = (%+v, %v), want Delivered", res2, err)
		}
		if got := driverWrites.Load(); got != 1 {
			t.Fatalf("driver writes after retry = %d, want 1", got)
		}
	})

	t.Run("Stop race preserves pause and stale failure does not cancel newer turn", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		st := newIntakeFaultMockStore()
		entered := make(chan struct{})
		releaseFail := make(chan struct{})
		var driverWrites atomic.Int32
		st.onMarkWrite = func(_ context.Context, addr domain.IntakeAddress) (bool, error) {
			if addr.CommandID == "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f0002" {
				close(entered)
				<-releaseFail
				return false, errors.New("stale write boundary failure")
			}
			return true, nil
		}

		drv := &mockDriver{
			name: "codex",
			onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
				ds := newMockDriverSession(1300+int(spec.LaunchAttemptID), "native-2", sink)
				if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
					return nil, err
				}
				ds.sendHook = func(_ context.Context, _ domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
					if err := guard.BeforeWrite(); err != nil {
						return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
					}
					driverWrites.Add(1)
					return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
				}
				return ds, nil
			},
		}

		eng, err := engine.New(engine.Config{
			Store: st, Workspace: &mockWorkspace{}, Drivers: map[string]domain.HarnessDriver{"codex": drv}, ProcessKiller: &mockKiller{},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = eng.Shutdown(context.Background()) }()

		sess := createTestSession(t, eng, "codex")
		staleCmd := "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f0002"
		recStale, err := acceptInputCommand(t, eng, ctx, staleCmd, sess.ID, domain.InputModeSend, "stale")
		if err != nil {
			t.Fatalf("AcceptCommand(stale): %v", err)
		}
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("stale send never entered MarkIntakeWritePossible")
		}

		// Stop pauses queue and supersedes the stale turn; then resume and start a newer turn.
		if err := eng.StopSession(ctx, sess.ID); err != nil {
			t.Fatalf("StopSession: %v", err)
		}
		stoppedSess, err := st.GetSession(ctx, sess.ID)
		if err != nil || !stoppedSess.QueuePaused {
			t.Fatalf("expected StopSession to pause queue: %+v err=%v", stoppedSess, err)
		}
		if err := eng.ResumeQueue(ctx, sess.ID); err != nil {
			t.Fatalf("ResumeQueue: %v", err)
		}
		newerRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-newer-turn", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "newer",
		})
		if err != nil || newerRes.DeliveryState != domain.DeliveryStateDelivered {
			t.Fatalf("newer turn SubmitInput = (%+v, %v), want Delivered", newerRes, err)
		}

		// Now let the stale MarkIntakeWritePossible fail.
		close(releaseFail)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			rec, rErr := eng.GetCommandReceipt(ctx, recStale.Address)
			if rErr == nil && rec.DeliveryState == domain.DeliveryStateNotSent {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		// Newer turn must still be running and busy (not canceled by the stale failure).
		afterSess, err := st.GetSession(ctx, sess.ID)
		if err != nil || afterSess.Status != domain.SessionStatusRunning {
			t.Fatalf("newer turn status = %s (err=%v), want running", afterSess.Status, err)
		}
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-should-be-busy", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "busy",
		}); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonSessionBusy {
			t.Fatalf("expected session_busy while newer turn runs, got %v", err)
		}
		if got := driverWrites.Load(); got != 1 {
			t.Fatalf("driver writes = %d, want 1 (only newer turn)", got)
		}
	})
}

func TestQueuedDispatchPreWriteBoundaryFailureReleasesBusyStatusAndPreservesOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	st := newIntakeFaultMockStore()
	var driverWrites atomic.Int32
	var failFirst atomic.Bool
	failFirst.Store(true)
	st.onMarkWrite = func(_ context.Context, _ domain.IntakeAddress) (bool, error) {
		if failFirst.Swap(false) {
			return false, errors.New("injected queue write boundary failure")
		}
		return true, nil
	}

	drv := &mockDriver{
		name: "codex",
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(1400+int(spec.LaunchAttemptID), "native-q", sink)
			if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
				return nil, err
			}
			ds.sendHook = func(_ context.Context, _ domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				if err := guard.BeforeWrite(); err != nil {
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
				}
				driverWrites.Add(1)
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store: st, Workspace: &mockWorkspace{}, Drivers: map[string]domain.HarnessDriver{"codex": drv}, ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")
	// Pause via Engine.StopSession so runtime queuePaused stays in sync while enqueuing two ordered items.
	if err := eng.StopSession(ctx, sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	if _, err := acceptInputCommand(t, eng, ctx, "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f0010", sess.ID, domain.InputModeQueue, "first-queued"); err != nil {
		t.Fatalf("enqueue #1: %v", err)
	}
	if _, err := acceptInputCommand(t, eng, ctx, "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f0011", sess.ID, domain.InputModeQueue, "second-queued"); err != nil {
		t.Fatalf("enqueue #2: %v", err)
	}
	if err := eng.ResumeQueue(ctx, sess.ID); err != nil {
		t.Fatalf("ResumeQueue: %v", err)
	}

	// Wait for the failed dispatch attempt to settle to error without looping.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snap, sErr := st.ReadSessionSnapshot(ctx, sess.ID)
		if sErr == nil && st.markWriteCalls.Load() == 1 &&
			snap.Session.Status == domain.SessionStatusError &&
			len(snap.Queue) == 2 && snap.Queue[0].State == domain.QueuedMessageStateQueued {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(40 * time.Millisecond)

	if calls := st.markWriteCalls.Load(); calls != 1 {
		t.Fatalf("MarkIntakeWritePossible calls = %d, want 1 (no infinite retry loop)", calls)
	}
	if got := driverWrites.Load(); got != 0 {
		t.Fatalf("driver writes = %d, want 0", got)
	}
	snap, err := st.ReadSessionSnapshot(ctx, sess.ID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	if snap.Session.Status != domain.SessionStatusError {
		t.Fatalf("session status = %s, want error", snap.Session.Status)
	}
	if len(snap.Queue) != 2 || snap.Queue[0].Text != "first-queued" || snap.Queue[1].Text != "second-queued" ||
		snap.Queue[0].State != domain.QueuedMessageStateQueued {
		t.Fatalf("queued rows/order not preserved: %+v", snap.Queue)
	}

	// Next allowed send passes cleanly because session is no longer stuck busy.
	res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-after-q-fail", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "manual-send",
	})
	if err != nil || res.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("next direct send after queued pre-write failure = (%+v, %v), want Delivered", res, err)
	}
}

func TestCompleteRootTurnFailureBlocksMutationPublishAndQueueDispatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	st := newMockStore("node-1", "epoch-1")
	var mu sync.Mutex
	var sessions []*mockDriverSession
	var turns []string
	var writes atomic.Int32
	drv := &mockDriver{
		name: "codex",
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(1500+int(spec.LaunchAttemptID), "native-atomic", sink)
			if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
				return nil, err
			}
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				mu.Lock()
				turns = append(turns, input.TurnID)
				mu.Unlock()
				writes.Add(1)
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			mu.Lock()
			sessions = append(sessions, ds)
			mu.Unlock()
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store: st, Workspace: &mockWorkspace{}, Drivers: map[string]domain.HarnessDriver{"codex": drv}, ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-t1", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "turn 1",
	}); err != nil {
		t.Fatalf("SubmitInput(send): %v", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-q1", SessionID: sess.ID, Mode: domain.InputModeQueue, Text: "queued next",
	}); err != nil {
		t.Fatalf("SubmitInput(queue): %v", err)
	}

	sub, err := eng.SubscribeSession(ctx, sess.ID, "", 0)
	if err != nil {
		t.Fatalf("SubscribeSession: %v", err)
	}
	defer sub.Close()

	commitErr := errors.New("injected CompleteRootTurn failure")
	var failOnce atomic.Bool
	failOnce.Store(true)
	st.mu.Lock()
	st.onCompleteRootTurn = func(completeCtx context.Context, _ string, _ domain.NewStreamEvent, _ domain.SessionStatus, _ bool) error {
		// Verify CompleteRootTurn uses an independent finalization context with a >5s deadline
		// even if the driver callback context was already canceled.
		dl, ok := completeCtx.Deadline()
		if !ok || time.Until(dl) < 6*time.Second || completeCtx.Err() != nil {
			return fmt.Errorf("expected fresh 10s finalization ctx, got err=%w hasDeadline=%v remaining=%v", completeCtx.Err(), ok, time.Until(dl))
		}
		if failOnce.Swap(false) {
			return commitErr
		}
		return nil
	}
	st.mu.Unlock()

	mu.Lock()
	ds := sessions[0]
	turn1 := turns[0]
	mu.Unlock()

	doneRaw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	canceledCtx, cancelDriver := context.WithCancel(ctx)
	cancelDriver()

	if err := ds.sink.OnEvent(canceledCtx, domain.NewStreamEvent{
		TurnID: turn1, Kind: domain.StreamEventKindTurn, PayloadJSON: doneRaw,
	}); !errors.Is(err, commitErr) {
		t.Fatalf("OnEvent(completed) err = %v, want %v", err, commitErr)
	}

	// Failure must NOT mutate memory, publish events, or dispatch queued work.
	select {
	case ev := <-sub.Events():
		t.Fatalf("unexpected event published after CompleteRootTurn failure: %+v", ev)
	case <-time.After(40 * time.Millisecond):
	}
	if got := writes.Load(); got != 1 {
		t.Fatalf("queued turn dispatched prematurely after commit failure: writes=%d", got)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-still-busy", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "busy",
	}); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonSessionBusy {
		t.Fatalf("expected turn to remain active/busy after failed completion, got %v", err)
	}

	// Once CompleteRootTurn succeeds (even with a canceled caller ctx), events publish and queue dispatches.
	if err := ds.sink.OnEvent(canceledCtx, domain.NewStreamEvent{
		TurnID: turn1, Kind: domain.StreamEventKindTurn, PayloadJSON: doneRaw,
	}); err != nil {
		t.Fatalf("retry OnEvent(completed): %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if writes.Load() == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := writes.Load(); got != 2 {
		t.Fatalf("expected queued message to dispatch after successful CompleteRootTurn, writes=%d", got)
	}
}

func TestAcceptCommandReceiptReadFailureReplaysIdempotently(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	st := newIntakeFaultMockStore()
	readErr := errors.New("transient post-commit receipt read failure")
	var failSecondRead atomic.Bool
	failSecondRead.Store(true)
	st.onGetReceipt = func(_ context.Context, _ domain.IntakeAddress, rec intakeRecord, exists bool) (domain.IntakeReceipt, string, error) {
		if exists && failSecondRead.Swap(false) {
			return domain.IntakeReceipt{}, "", readErr
		}
		if !exists {
			return domain.IntakeReceipt{}, "", domain.ErrNotFound
		}
		return rec.receipt, rec.fingerprint, nil
	}

	eng, err := engine.New(engine.Config{
		Store: st, Workspace: &mockWorkspace{}, Drivers: map[string]domain.HarnessDriver{"codex": &mockDriver{name: "codex"}}, ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")
	if _, err := st.SetQueuePaused(ctx, sess.ID, true); err != nil {
		t.Fatalf("SetQueuePaused: %v", err)
	}

	cmdID := "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f0099"
	if _, err := acceptInputCommand(t, eng, ctx, cmdID, sess.ID, domain.InputModeQueue, "idempotent text"); !errors.Is(err, readErr) {
		t.Fatalf("first AcceptCommand err = %v, want %v", err, readErr)
	}

	// Replaying the same command returns the original committed receipt without duplicating the row.
	replayed, err := acceptInputCommand(t, eng, ctx, cmdID, sess.ID, domain.InputModeQueue, "idempotent text")
	if err != nil || !replayed.Replayed {
		t.Fatalf("replayed AcceptCommand = (%+v, %v), want Replayed=true", replayed, err)
	}
	snap, err := st.ReadSessionSnapshot(ctx, sess.ID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	if len(snap.Queue) != 1 || snap.Queue[0].Text != "idempotent text" {
		t.Fatalf("expected exactly 1 queued row after replay, got %+v", snap.Queue)
	}

	// Different body with same commandId is rejected as conflict.
	if _, err := acceptInputCommand(t, eng, ctx, cmdID, sess.ID, domain.InputModeQueue, "different text"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("conflicting replay err = %v, want ErrConflict", err)
	}
}

func TestMetaJSONAttachmentDeliveredDirectAndQueued(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	st := newMockStore("node-1", "epoch-1")
	ws := &mockWorkspace{
		resolveHook: func(_ context.Context, _, id string) (domain.AttachmentRef, []byte, error) {
			switch id {
			case "att-meta":
				return domain.AttachmentRef{
					ID:           "att-meta",
					Name:         "report.meta.json",
					RelativePath: "uploads/att-meta-report.meta.json",
					MimeType:     "application/json",
					SizeBytes:    14,
				}, nil, nil
			case "att-bad":
				return domain.AttachmentRef{
					ID:           "att-bad",
					Name:         "escape.meta.json",
					RelativePath: "uploads/../escape.meta.json",
					MimeType:     "application/json",
					SizeBytes:    14,
				}, nil, nil
			default:
				return domain.AttachmentRef{}, nil, domain.ErrForbidden
			}
		},
	}

	var mu sync.Mutex
	var deliveredPaths []string
	var lastSink domain.DriverEventSink
	drv := &mockDriver{
		name: "codex",
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(1600+int(spec.LaunchAttemptID), "native-meta", sink)
			if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
				return nil, err
			}
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				mu.Lock()
				for _, att := range input.Attachments {
					deliveredPaths = append(deliveredPaths, att.RelativePath)
				}
				lastSink = sink
				mu.Unlock()
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store: st, Workspace: ws, Drivers: map[string]domain.HarnessDriver{"codex": drv}, ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")

	// Traversal path remains rejected.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-bad-meta", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "bad",
		Attachments: []domain.AttachmentRef{{ID: "att-bad"}},
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("traversal attachment err = %v, want ErrForbidden", err)
	}

	// Direct send with report.meta.json succeeds.
	res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-direct-meta", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "direct",
		Attachments: []domain.AttachmentRef{{ID: "att-meta"}},
	})
	if err != nil || res.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("direct .meta.json send = (%+v, %v), want Delivered", res, err)
	}

	// Queue with report.meta.json delivers once the active turn completes.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-queue-meta", SessionID: sess.ID, Mode: domain.InputModeQueue, Text: "queued",
		Attachments: []domain.AttachmentRef{{ID: "att-meta"}},
	}); err != nil {
		t.Fatalf("queued .meta.json submit: %v", err)
	}
	mu.Lock()
	sink := lastSink
	mu.Unlock()
	emitTurnCompleted(t, sink, sess.ID)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(deliveredPaths)
		mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	gotPaths := append([]string(nil), deliveredPaths...)
	mu.Unlock()
	if len(gotPaths) != 2 || gotPaths[0] != "uploads/att-meta-report.meta.json" || gotPaths[1] != "uploads/att-meta-report.meta.json" {
		t.Fatalf("delivered attachment paths = %+v, want two report.meta.json paths", gotPaths)
	}
}

func TestDirectSendEarlyLaunchFailureMarksSessionError(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	st := newIntakeFaultMockStore()
	var failStart atomic.Bool
	failStart.Store(true)
	drv := &mockDriver{
		name: "codex",
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			if failStart.Swap(false) {
				return nil, domain.ErrPayloadTooLarge
			}
			ds := newMockDriverSession(1800+int(spec.LaunchAttemptID), "native-ok", sink)
			if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
				return nil, err
			}
			ds.sendHook = func(_ context.Context, _ domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store: st, Workspace: &mockWorkspace{}, Drivers: map[string]domain.HarnessDriver{"codex": drv}, ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")
	cmd1 := "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f0099"
	rec1, err := acceptInputCommand(t, eng, ctx, cmd1, sess.ID, domain.InputModeSend, "first")
	if err != nil {
		t.Fatalf("AcceptCommand: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		gotSess, gErr := st.GetSession(ctx, sess.ID)
		gotRec, rErr := eng.GetCommandReceipt(ctx, rec1.Address)
		if gErr == nil && rErr == nil && gotSess.Status == domain.SessionStatusError && gotRec.DeliveryState == domain.DeliveryStateNotSent {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	gotSess, err := st.GetSession(ctx, sess.ID)
	if err != nil || gotSess.Status != domain.SessionStatusError {
		t.Fatalf("session after early launch failure = (%+v, %v), want error", gotSess, err)
	}

	// Retry after error status must still be accepted immediately.
	res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-retry-after-err", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "second",
	})
	if err != nil || res.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("retry SubmitInput after error = (%+v, %v), want Delivered", res, err)
	}
}

func TestQueuedDispatchEarlyLaunchFailureMarksSessionError(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	st := newIntakeFaultMockStore()
	var startCalls atomic.Int32
	drv := &mockDriver{
		name: "codex",
		onStart: func(_ context.Context, _ domain.LaunchSpec, _ func(domain.RuntimeLease) error, _ domain.DriverEventSink) (domain.DriverSession, error) {
			startCalls.Add(1)
			return nil, errors.New("driver start failed")
		},
	}

	eng, err := engine.New(engine.Config{
		Store: st, Workspace: &mockWorkspace{}, Drivers: map[string]domain.HarnessDriver{"codex": drv}, ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-queued-early-fail", SessionID: sess.ID, Mode: domain.InputModeQueue, Text: "queued-first",
	}); err != nil {
		t.Fatalf("SubmitInput(queue): %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snap, sErr := st.ReadSessionSnapshot(ctx, sess.ID)
		if sErr == nil && startCalls.Load() == 1 &&
			snap.Session.Status == domain.SessionStatusError &&
			len(snap.Queue) == 1 && snap.Queue[0].State == domain.QueuedMessageStateQueued {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	snap, err := st.ReadSessionSnapshot(ctx, sess.ID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	if snap.Session.Status != domain.SessionStatusError {
		t.Fatalf("session status = %s, want error", snap.Session.Status)
	}
	if len(snap.Queue) != 1 || snap.Queue[0].Text != "queued-first" || snap.Queue[0].State != domain.QueuedMessageStateQueued {
		t.Fatalf("queue after early launch failure = %+v, want [queued-first(queued)]", snap.Queue)
	}
	if got := startCalls.Load(); got != 1 {
		t.Fatalf("driver Start calls = %d, want 1 (no dispatch retry loop)", got)
	}
}
