package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	drivertransport "github.com/kaktusss123/zavod-next/internal/driver/transport"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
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

func TestStopSessionWithStalled1MiBStdinAndKnownTurnID(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "cli.pid")
	stdinMarker := filepath.Join(t.TempDir(), "partial-stdin")

	st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	drv := codex.New(codex.Config{
		BinaryPath: os.Args[0],
		BaseArgs:   []string{"-test.run=^TestHelperIntegrationCodexProcess$"},
		ExtraEnv: map[string]string{
			"ZAVOD_INTEGRATION_CODEX_SCENARIO": "stall_stdin_after_turn_start",
			"ZAVOD_INTEGRATION_PID_FILE":       pidFile,
			"ZAVOD_INTEGRATION_STDIN_MARKER":   stdinMarker,
		},
		CloseGrace:       150 * time.Millisecond,
		InitTimeout:      5 * time.Second,
		InterruptTimeout: 150 * time.Millisecond,
		Models:           codex.DefaultModels(),
	})

	eng, err := engine.New(engine.Config{
		NodeName:  "stall-stop-node",
		NodeRole:  domain.NodeRoleLocal,
		Store:     st,
		Workspace: workspace.New(dataDir),
		Drivers:   map[string]domain.HarnessDriver{drv.Name(): drv},
		ProcessKiller: &engine.UnixProcessKiller{
			IdentityFunc: drivertransport.InspectProcessIdentity,
		},
		StopGraceTimeout: 250 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "stall-create",
		Title:     "Stalled 1MiB Stdin Stop",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID

	// Turn 1 establishes a known active turnId ("turn-known-1"), then fake CLI stops reading stdin.
	res1, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "stall-turn-1",
		SessionID: sessID,
		Mode:      domain.InputModeSend,
		Text:      "establish known turn id",
	})
	if err != nil || res1.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("initial SendInput: res=%+v err=%v", res1, err)
	}

	var fakePID int
	waitUntil(t, 3*time.Second, "fake CLI PID written", func() bool {
		s, ok := readTrimmedFile(pidFile)
		if !ok {
			return false
		}
		p, pErr := strconv.Atoi(s)
		if pErr != nil || p <= 0 {
			return false
		}
		fakePID = p
		return true
	})

	leaderPID, err := syscall.Getpgid(fakePID)
	if err != nil || leaderPID <= 0 || leaderPID == fakePID {
		t.Fatalf("CLI PID %d group = %d, %v, want watchdog group", fakePID, leaderPID, err)
	}
	leasesBefore, err := st.ListStaleLeases(ctx)
	if err != nil || len(leasesBefore) != 1 || leasesBefore[0].PID != leaderPID || leasesBefore[0].PGID != leaderPID {
		t.Fatalf("expected 1 runtime lease for group leader %d before stop, got %+v (err=%v)", leaderPID, leasesBefore, err)
	}

	// Send a 1 MiB Steer frame so the driver waits for pipe space holding writeSem.
	steerDone := make(chan error, 1)
	go func() {
		result, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "stall-steer-1mib",
			SessionID: sessID,
			Mode:      domain.InputModeSteer,
			Text:      strings.Repeat("x", 1024*1024),
		})
		if err == nil && result.DeliveryState != domain.DeliveryStateUncertain {
			err = fmt.Errorf("partially written steer state = %s, want uncertain", result.DeliveryState)
		}
		steerDone <- err
	}()

	waitUntil(t, 5*time.Second, "fake CLI read a partial steer frame before stalling", func() bool {
		_, err := os.Stat(stdinMarker)
		return err == nil
	})

	// Engine.StopSession MUST return in < 50ms even though writeSem is wedged and active turnId is known.
	stopStart := time.Now()
	if err := eng.StopSession(ctx, sessID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	elapsed := time.Since(stopStart)
	if elapsed >= 50*time.Millisecond {
		t.Fatalf("StopSession took %v, want < 50ms", elapsed)
	}

	// StopTurn must not hang on writeSem; ds.Close must kill the CLI, confirm exit, and clear runtime_leases.
	waitUntil(t, 5*time.Second, "fake CLI killed and runtime_leases cleared", func() bool {
		_, cliErr := drivertransport.InspectProcessIdentity(fakePID)
		_, watchdogErr := drivertransport.InspectProcessIdentity(leaderPID)
		if !errors.Is(cliErr, os.ErrNotExist) || !errors.Is(watchdogErr, os.ErrNotExist) {
			return false
		}
		leases, lErr := st.ListStaleLeases(ctx)
		return lErr == nil && len(leases) == 0
	})

	select {
	case err := <-steerDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("wedged 1 MiB Steer goroutine did not unblock after StopSession + Close")
	}

	waitUntil(t, 3*time.Second, "session interrupted and queue paused after stop", func() bool {
		s, gErr := st.GetSession(ctx, sessID)
		return gErr == nil && s.Status == domain.SessionStatusInterrupted && s.QueuePaused
	})
}

func TestFailedCLIExecReportsCauseAndClearsConfirmedLease(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create bool
		cause  string
	}{
		{name: "missing", cause: "no such file or directory"},
		{name: "not executable", create: true, cause: "permission denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			dataDir := t.TempDir()
			binary := filepath.Join(dataDir, "codex-fixture")
			if tc.create {
				if err := os.WriteFile(binary, []byte("test fixture"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close() }()

			drv := codex.New(codex.Config{BinaryPath: binary})
			var watchdogPID int
			eng, err := engine.New(engine.Config{
				NodeName:  "failed-exec",
				NodeRole:  domain.NodeRoleLocal,
				Store:     st,
				Workspace: workspace.New(dataDir),
				Drivers:   map[string]domain.HarnessDriver{drv.Name(): drv},
				Failpoint: func(ctx context.Context, point engine.FailpointPoint, _ string) error {
					if point == engine.FailpointAfterRecordLease {
						leases, err := st.ListStaleLeases(ctx)
						if err != nil {
							return fmt.Errorf("read watchdog lease: %w", err)
						}
						if len(leases) != 1 || leases[0].PID <= 0 {
							return fmt.Errorf("watchdog lease was not recorded: %+v", leases)
						}
						watchdogPID = leases[0].PID
					}
					return nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = eng.Shutdown(ctx) }()
			if err := eng.Start(ctx); err != nil {
				t.Fatal(err)
			}
			created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
				Title: "Failed CLI exec", Harness: "codex",
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = eng.SubmitInput(ctx, domain.SubmitInputCmd{
				CommandID: "start-invalid-cli",
				SessionID: created.Session.ID,
				Mode:      domain.InputModeSend,
				Text:      "start",
			})
			if err == nil || !strings.Contains(err.Error(), binary) || !strings.Contains(err.Error(), tc.cause) {
				t.Fatalf("launch error = %v, want %q and %q", err, binary, tc.cause)
			}
			leases, err := st.ListStaleLeases(ctx)
			if err != nil || len(leases) != 0 || watchdogPID <= 0 {
				t.Fatalf("watchdog PID = %d, remaining leases = %+v, %v", watchdogPID, leases, err)
			}
			if _, err := drivertransport.InspectProcessIdentity(watchdogPID); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("watchdog still live after failed exec: %v", err)
			}
		})
	}
}

func TestFailedCloseBlocksNextSubmitAndPreservesLease(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	drv := newScriptedDriver("codex")

	closeEntered := make(chan struct{})
	var closeOnce sync.Once
	drv.onClose = func(_ *scriptedSession, _ context.Context) error {
		closeOnce.Do(func() { close(closeEntered) })
		return fmt.Errorf("stubborn process ignored SIGKILL: %w", domain.ErrCloseFailed)
	}

	st, eng, _ := newRealNodeStack(t, dataDir, drv, nil)
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "failed-close-create",
		Title:     "Failed Close Lease Guard",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID

	res1, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "failed-close-send-1",
		SessionID: sessID,
		Mode:      domain.InputModeSend,
		Text:      "launch attempt 1",
	})
	if err != nil || res1.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("initial SubmitInput: res=%+v err=%v", res1, err)
	}

	leasesBefore, err := st.ListStaleLeases(ctx)
	if err != nil || len(leasesBefore) != 1 || leasesBefore[0].LaunchAttemptID != 1 {
		t.Fatalf("expected single runtime_leases row with launch=1 before stop, got %+v (err=%v)", leasesBefore, err)
	}
	origPID := leasesBefore[0].PID

	// StopSession triggers async Close() which fails with ErrCloseFailed.
	if err := eng.StopSession(ctx, sessID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	select {
	case <-closeEntered:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for driver Close()")
	}

	waitUntil(t, 3*time.Second, "session transitions to error after failed Close", func() bool {
		s, gErr := st.GetSession(ctx, sessID)
		return gErr == nil && s.Status == domain.SessionStatusError
	})

	// Next SubmitInput MUST be blocked with ErrConflict and MUST NOT overwrite runtime_leases.
	_, err = eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "failed-close-send-2",
		SessionID: sessID,
		Mode:      domain.InputModeSend,
		Text:      "must be rejected while launch 1 unconfirmed",
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("SubmitInput after failed Close err = %v, want ErrConflict", err)
	}
	if got := drv.startCount.Load(); got != 1 {
		t.Fatalf("driver Start count = %d, want 1 (no new launch allowed)", got)
	}

	leasesAfter, err := st.ListStaleLeases(ctx)
	if err != nil || len(leasesAfter) != 1 || leasesAfter[0].LaunchAttemptID != 1 || leasesAfter[0].PID != origPID {
		t.Fatalf("SQLite must retain the single runtime_leases row for launch=1 (pid=%d), got %+v (err=%v)", origPID, leasesAfter, err)
	}
}

func TestQueuedDeliveryNotSentRetryDeliveredEmitsTerminalTurnEvents(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	drv := newScriptedDriver("codex")

	var sendAttempt atomic.Int32
	drv.onSend = func(s *scriptedSession, _ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
		if guard.BeforeWrite != nil {
			if err := guard.BeforeWrite(); err != nil {
				return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "before_write_blocked", Err: err}
			}
		}
		n := sendAttempt.Add(1)
		if n == 1 {
			return domain.DeliveryOutcome{
				State:     domain.DeliveryStateNotSent,
				ErrorCode: "transient_write_error",
				Err:       errors.New("transient pre-write failure"),
			}
		}
		s.mu.Lock()
		s.sentInputs = append(s.sentInputs, input)
		s.mu.Unlock()
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}

	st, eng, _ := newRealNodeStack(t, dataDir, drv, nil)
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "queue-retry-create",
		Title:     "Queue Retry Terminal Turn Events",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID

	sub, err := eng.SubscribeSession(ctx, sessID, "", 0)
	if err != nil {
		t.Fatalf("SubscribeSession: %v", err)
	}
	defer sub.Close()

	var liveMu sync.Mutex
	var liveEvents []domain.StreamEvent
	liveDone := make(chan struct{})
	go func() {
		defer close(liveDone)
		for ev := range sub.Events() {
			liveMu.Lock()
			liveEvents = append(liveEvents, ev)
			liveMu.Unlock()
		}
	}()

	// Enqueue item on idle session -> Attempt 1 immediately dispatches and finishes as not_sent.
	enqRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "queue-retry-intake",
		SessionID: sessID,
		Mode:      domain.InputModeQueue,
		Text:      "retryable queued prompt",
	})
	if err != nil || enqRes.QueuedMessage == nil {
		t.Fatalf("enqueue: res=%+v err=%v", enqRes, err)
	}

	// Wait for Attempt 1 to fail as not_sent and return the item to queued state.
	waitUntil(t, 3*time.Second, "attempt 1 finished as not_sent and item back in queued state", func() bool {
		if sendAttempt.Load() < 1 {
			return false
		}
		snap, sErr := st.ReadSessionSnapshot(ctx, sessID)
		if sErr != nil || snap.Session.Status != domain.SessionStatusIdle {
			return false
		}
		if len(snap.Queue) != 1 || snap.Queue[0].State != domain.QueuedMessageStateQueued {
			return false
		}
		for _, ev := range snap.Events {
			if ev.Kind == domain.StreamEventKindTurn {
				var tp domain.TurnEventPayload
				if json.Unmarshal(ev.PayloadJSON, &tp) == nil && tp.DeliveryState == domain.DeliveryStateNotSent {
					return true
				}
			}
		}
		return false
	})

	// Trigger Attempt 2 via ResumeQueue -> dispatches and succeeds as delivered.
	if err := eng.ResumeQueue(ctx, sessID); err != nil {
		t.Fatalf("ResumeQueue retry: %v", err)
	}

	type attemptOutcome struct {
		attemptID string
		state     domain.DeliveryState
		errorCode string
	}
	extractTerminalTurnAttempts := func(events []domain.StreamEvent) []attemptOutcome {
		var out []attemptOutcome
		for _, ev := range events {
			if ev.Kind != domain.StreamEventKindTurn {
				continue
			}
			var tp domain.TurnEventPayload
			if json.Unmarshal(ev.PayloadJSON, &tp) != nil {
				continue
			}
			if tp.DeliveryAttemptID != "" && (tp.DeliveryState == domain.DeliveryStateNotSent || tp.DeliveryState == domain.DeliveryStateDelivered) {
				out = append(out, attemptOutcome{
					attemptID: tp.DeliveryAttemptID,
					state:     tp.DeliveryState,
					errorCode: tp.ErrorCode,
				})
			}
		}
		return out
	}

	waitUntil(t, 3*time.Second, "attempt 2 delivered in snapshot and live subscription", func() bool {
		snap, sErr := st.ReadSessionSnapshot(ctx, sessID)
		if sErr != nil || len(snap.Queue) != 0 {
			return false
		}
		snapOutcomes := extractTerminalTurnAttempts(snap.Events)
		liveMu.Lock()
		liveCopy := append([]domain.StreamEvent(nil), liveEvents...)
		liveMu.Unlock()
		liveOutcomes := extractTerminalTurnAttempts(liveCopy)
		return len(snapOutcomes) >= 2 && len(liveOutcomes) >= 2
	})

	snap, err := st.ReadSessionSnapshot(ctx, sessID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	snapOutcomes := extractTerminalTurnAttempts(snap.Events)
	if len(snapOutcomes) != 2 {
		t.Fatalf("expected 2 terminal turn delivery events in snapshot, got %+v", snapOutcomes)
	}
	if snapOutcomes[0].state != domain.DeliveryStateNotSent || snapOutcomes[0].errorCode != "transient_write_error" {
		t.Fatalf("snapshot attempt-1 = %+v, want not_sent/transient_write_error", snapOutcomes[0])
	}
	if snapOutcomes[1].state != domain.DeliveryStateDelivered {
		t.Fatalf("snapshot attempt-2 = %+v, want delivered", snapOutcomes[1])
	}
	if snapOutcomes[0].attemptID == snapOutcomes[1].attemptID {
		t.Fatalf("expected distinct attempt IDs for retry, both were %q", snapOutcomes[0].attemptID)
	}

	sub.Close()
	<-liveDone

	liveMu.Lock()
	liveOutcomes := extractTerminalTurnAttempts(liveEvents)
	liveMu.Unlock()
	if len(liveOutcomes) != 2 {
		t.Fatalf("expected 2 terminal turn delivery events in live subscription, got %+v", liveOutcomes)
	}
	if liveOutcomes[0] != snapOutcomes[0] || liveOutcomes[1] != snapOutcomes[1] {
		t.Fatalf("live subscription terminal turn events %+v != snapshot %+v", liveOutcomes, snapOutcomes)
	}
}
