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

func openEngineWithMockStore(t *testing.T, drv domain.HarnessDriver) (*mockStore, *engine.Engine) {
	t.Helper()
	ctx := context.Background()
	st := newMockStore("node-1", "epoch-1")
	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     &mockWorkspace{},
		ProcessKiller: &mockKiller{},
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	return st, eng
}

func createUniqueTestSession(t *testing.T, eng *engine.Engine, harness, commandID, title string) domain.Session {
	t.Helper()
	res, err := eng.CreateSession(context.Background(), domain.CreateSessionCmd{
		CommandID: commandID,
		Title:     title,
		Harness:   harness,
	})
	if err != nil {
		t.Fatalf("CreateSession(%s): %v", commandID, err)
	}
	if !res.Created {
		t.Fatalf("CreateSession(%s): expected Created=true, got replay for session %s", commandID, res.Session.ID)
	}
	return res.Session
}

func mockArchiveRevision(t *testing.T, st *mockStore, sessionID string) int64 {
	t.Helper()
	sum, err := st.GetShellSession(context.Background(), "node-1", sessionID)
	if err != nil || sum.Archive == nil {
		t.Fatalf("GetShellSession(%s): sum=%+v err=%v", sessionID, sum, err)
	}
	return sum.Archive.Revision
}

func waitForSignalOrErr(t *testing.T, signalCh <-chan struct{}, errCh <-chan error, timeout time.Duration, desc string) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-signalCh:
		return
	case err := <-errCh:
		t.Fatalf("operation exited before %s: err=%v", desc, err)
	case <-timer.C:
		t.Fatalf("timed out after %v waiting for %s", timeout, desc)
	}
}

func waitForErrResult(t *testing.T, errCh <-chan error, timeout time.Duration, desc string) error {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-errCh:
		return err
	case <-timer.C:
		t.Fatalf("timed out after %v waiting for %s", timeout, desc)
		return nil
	}
}

func TestArchiveAllowsIdleProcessWithActiveLeaseAndBlocksLiveRuntime(t *testing.T) {
	ctx := context.Background()
	var sinkRef atomic.Pointer[domain.DriverEventSink]
	blockLaunch := make(chan struct{})
	inLaunch := make(chan struct{})
	var launchOnce sync.Once
	var gateLaunch atomic.Bool

	var unblockLaunchOnce sync.Once
	unblockLaunch := func() { unblockLaunchOnce.Do(func() { close(blockLaunch) }) }
	defer unblockLaunch()

	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(startCtx context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			if gateLaunch.Load() {
				launchOnce.Do(func() { close(inLaunch) })
				select {
				case <-blockLaunch:
				case <-startCtx.Done():
					return nil, startCtx.Err()
				}
			}
			ds := newMockDriverSession(4001, "native-"+spec.SessionID, sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID:       spec.SessionID,
				LaunchAttemptID: spec.LaunchAttemptID,
				PID:             4001,
				PGID:            4001,
			}); err != nil {
				return nil, err
			}
			sinkRef.Store(&sink)
			return ds, nil
		},
	}

	st, eng := openEngineWithMockStore(t, drv)
	sess := createUniqueTestSession(t, eng, "codex", "create-idle-1", "Idle Session")

	// 1. Run one turn and complete it: process stays alive with an active runtime lease while idle.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-idle-1", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "ping",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	emitTurnCompleted(t, *sinkRef.Load(), sess.ID)

	leases, err := st.ListStaleLeases(ctx)
	if err != nil || len(leases) != 1 {
		t.Fatalf("expected active runtime lease while idle, got %+v (err=%v)", leases, err)
	}

	// Active lease at idle MUST NOT block archiving.
	rev := mockArchiveRevision(t, st, sess.ID)
	// No shell subscribers here. The first release check hits a transient
	// summary timeout and must retry even with automatic expiry disabled.
	var reads atomic.Int32
	st.mu.Lock()
	st.onGetShellSession = func(context.Context, string, string) error {
		if reads.Add(1) == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}
	st.mu.Unlock()
	archived, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sess.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: rev,
		},
	})
	if err != nil || archived.ArchivedAt == nil || archived.ArchiveRevision == nil {
		t.Fatalf("idle active lease archive failed: sess=%+v err=%v", archived, err)
	}

	waitCondition(t, 2*time.Second, "archived process released", func() bool {
		remaining, err := st.ListStaleLeases(ctx)
		return err == nil && len(remaining) == 0
	})
	if reads.Load() < 2 {
		t.Fatal("archive did not recheck failed summary")
	}
	// Restore using returned ArchiveRevision.
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sess.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionRestore, ExpectedRevision: *archived.ArchiveRevision,
		},
	}); err != nil {
		t.Fatalf("conditional restore: %v", err)
	}

	resume := func(id string) domain.DriverEventSink {
		previous := sinkRef.Load()
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: id, SessionID: sess.ID, Mode: domain.InputModeSend, Text: "resume",
		}); err != nil {
			t.Fatalf("resume after archive: %v", err)
		}
		if sinkRef.Load() == previous {
			t.Fatal("old archived process reused")
		}
		current := *sinkRef.Load()
		emitTurnCompleted(t, current, sess.ID)
		return current
	}
	sink := resume("resume-first")
	// 2. Running subagent blocks archiving even when root session is idle;
	// finishing the subagent via OnStreamUpsert refreshes shell summary revision and unblocks.
	shellSub, err := eng.SubscribeShell(ctx)
	if err != nil {
		t.Fatalf("SubscribeShell: %v", err)
	}
	defer shellSub.Close()

	if err := sink.OnStreamUpsert(ctx, domain.Stream{
		ID: "sub-1", SessionID: sess.ID, Role: domain.StreamRoleSubagent,
		Title: "Worker", Harness: "codex", Status: domain.StreamStatusRunning,
	}); err != nil {
		t.Fatalf("OnStreamUpsert start: %v", err)
	}
	revRunningSub := mockArchiveRevision(t, st, sess.ID)
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sess.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: revRunningSub,
		},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("running subagent archive err = %v, want ErrConflict", err)
	}

	finishedAt := time.Now().UTC()
	if err := sink.OnStreamUpsert(ctx, domain.Stream{
		ID: "sub-1", SessionID: sess.ID, Role: domain.StreamRoleSubagent,
		Title: "Worker", Harness: "codex", Status: domain.StreamStatusCompleted, FinishedAt: &finishedAt,
	}); err != nil {
		t.Fatalf("OnStreamUpsert complete: %v", err)
	}

	// Shell subscriber must receive the updated archive.revision after OnStreamUpsert.
	wantSubFinishRev := mockArchiveRevision(t, st, sess.ID)
	var sawSubFinishRev int64
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for sawSubFinishRev < wantSubFinishRev {
		select {
		case delta, ok := <-shellSub.Events():
			if !ok {
				t.Fatalf("shell subscription closed before subagent revision %d", wantSubFinishRev)
			}
			for _, u := range delta.Upserts {
				if u.ID == sess.ID && u.Archive != nil {
					sawSubFinishRev = u.Archive.Revision
				}
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for shell revision after OnStreamUpsert; got %d, want %d", sawSubFinishRev, wantSubFinishRev)
		}
	}

	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sess.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: sawSubFinishRev,
		},
	}); err != nil {
		t.Fatalf("archive after subagent completion: %v", err)
	}

	waitCondition(t, 2*time.Second, "second archive released", func() bool {
		remaining, err := st.ListStaleLeases(ctx)
		return err == nil && len(remaining) == 0
	})
	restore := false
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: sess.ID, Archived: &restore}); err != nil {
		t.Fatal(err)
	}
	sink = resume("resume-second")
	// 3. Open dialog blocks archiving.
	if err := sink.OnDialogOpen(ctx, domain.Dialog{RequestID: "dlg-open", SessionID: sess.ID, Kind: "confirm"}); err != nil {
		t.Fatalf("OnDialogOpen: %v", err)
	}
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sess.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: mockArchiveRevision(t, st, sess.ID),
		},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("open dialog archive err = %v, want ErrConflict", err)
	}
	if err := sink.OnDialogCancel(ctx, "dlg-open"); err != nil {
		t.Fatalf("OnDialogCancel: %v", err)
	}

	// 4. Pre-write reservation window of submitDirectSend on a fresh session (distinct CommandID,
	// no runtime entry yet) blocks archive before BeginDirectInput writes to store.
	sess2 := createUniqueTestSession(t, eng, "codex", "create-prewrite-2", "Prewrite Session")
	if sess2.ID == sess.ID {
		t.Fatalf("expected distinct second session ID, got duplicate %s", sess2.ID)
	}
	gateLaunch.Store(true)
	sendErrCh := make(chan error, 1)
	go func() {
		_, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-prewrite", SessionID: sess2.ID, Mode: domain.InputModeSend, Text: "early",
		})
		sendErrCh <- err
	}()
	waitForSignalOrErr(t, inLaunch, sendErrCh, 2*time.Second, "driver launch entry")

	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sess2.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: mockArchiveRevision(t, st, sess2.ID),
		},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("pre-write direct send archive err = %v, want ErrConflict", err)
	}

	unblockLaunch()
	if err := waitForErrResult(t, sendErrCh, 2*time.Second, "SubmitInput completion"); err != nil {
		t.Fatalf("SubmitInput after releasing launch: %v", err)
	}
}

func TestArchiveBlocksStoppingAndUnconfirmedExit(t *testing.T) {
	ctx := context.Background()
	inClose := make(chan struct{})
	releaseClose := make(chan struct{})
	var failClose atomic.Bool
	var closeOnce sync.Once

	var unblockCloseOnce sync.Once
	unblockClose := func() { unblockCloseOnce.Do(func() { close(releaseClose) }) }
	defer unblockClose()

	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(5001, "native-stop", sink)
			ds.closeHook = func(closeCtx context.Context) error {
				closeOnce.Do(func() { close(inClose) })
				select {
				case <-releaseClose:
				case <-closeCtx.Done():
					return closeCtx.Err()
				}
				if failClose.Load() {
					return errors.New("close failed")
				}
				return nil
			}
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 5001, PGID: 5001,
			}); err != nil {
				return nil, err
			}
			return ds, nil
		},
	}

	st, eng := openEngineWithMockStore(t, drv)
	sess := createUniqueTestSession(t, eng, "codex", "create-stop-1", "Stop Session")
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-stop-1", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "run",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}

	// While ds.Close is in flight, stopping must block archiving.
	failClose.Store(true)
	if err := eng.StopSession(ctx, sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	waitForSignalOrErr(t, inClose, nil, 2*time.Second, "driver Close entry")

	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sess.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: mockArchiveRevision(t, st, sess.ID),
		},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stopping archive err = %v, want ErrConflict", err)
	}

	// Release close with failure -> unconfirmedExit must still block archiving even after stopping finishes.
	unblockClose()
	waitCondition(t, 2*time.Second, "session reaches error after failed close", func() bool {
		s, err := st.GetSession(ctx, sess.ID)
		return err == nil && s.Status == domain.SessionStatusError
	})
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sess.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: mockArchiveRevision(t, st, sess.ID),
		},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("unconfirmedExit archive err = %v, want ErrConflict", err)
	}
}

func TestArchiveBlocksDuringQueueClaimWindow(t *testing.T) {
	ctx := context.Background()
	inClaim := make(chan struct{})
	releaseClaim := make(chan struct{})
	var claimOnce sync.Once

	var unblockClaimOnce sync.Once
	unblockClaim := func() { unblockClaimOnce.Do(func() { close(releaseClaim) }) }
	defer unblockClaim()

	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(5101, "native-qclaim", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 5101, PGID: 5101,
			}); err != nil {
				return nil, err
			}
			return ds, nil
		},
	}

	st, eng := openEngineWithMockStore(t, drv)
	sess := createUniqueTestSession(t, eng, "codex", "create-qclaim-1", "Queue Claim Session")
	if err := eng.StopSession(ctx, sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-qclaim-1", SessionID: sess.ID, Mode: domain.InputModeQueue, Text: "queued work",
	}); err != nil {
		t.Fatalf("SubmitInput queue: %v", err)
	}

	st.mu.Lock()
	st.onClaimQueued = func(claimCtx context.Context, sessionID string) {
		if sessionID != sess.ID {
			return
		}
		claimOnce.Do(func() { close(inClaim) })
		select {
		case <-releaseClaim:
		case <-claimCtx.Done():
		}
	}
	st.mu.Unlock()

	if err := eng.ResumeQueue(ctx, sess.ID); err != nil {
		t.Fatalf("ResumeQueue: %v", err)
	}
	waitForSignalOrErr(t, inClaim, nil, 2*time.Second, "ClaimNextQueuedForDispatch entry")

	revBeforeClaim := mockArchiveRevision(t, st, sess.ID)
	hideErrCh := make(chan error, 1)
	go func() {
		_, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
			SessionID: sess.ID,
			GuardedArchive: &domain.GuardedArchiveCmd{
				Action: domain.GuardedArchiveActionHide, ExpectedRevision: revBeforeClaim, Confirm: true,
			},
		})
		hideErrCh <- err
	}()

	// Give PatchSession a moment to queue on commitPublishMu, then release the claim.
	time.Sleep(15 * time.Millisecond)
	unblockClaim()

	hideErr := waitForErrResult(t, hideErrCh, 2*time.Second, "concurrent PatchSession hide")
	if !errors.Is(hideErr, domain.ErrConflict) {
		t.Fatalf("hide during queue claim window err = %v, want ErrConflict", hideErr)
	}
	finalSess, err := st.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if finalSess.ArchivedAt != nil {
		t.Fatalf("session ended up archived during queue claim window")
	}
}

func TestArchiveConflictDoesNotPublishStaleShellDelta(t *testing.T) {
	ctx := context.Background()
	var sinkRef atomic.Pointer[domain.DriverEventSink]
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(6101, "native-"+spec.SessionID, sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 6101, PGID: 6101,
			}); err != nil {
				return nil, err
			}
			sinkRef.Store(&sink)
			return ds, nil
		},
	}

	st, eng := openEngineWithMockStore(t, drv)
	sessA := createUniqueTestSession(t, eng, "codex", "create-seq-a", "Session A")
	sessB := createUniqueTestSession(t, eng, "codex", "create-seq-b", "Session B")

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-seq-a-1", SessionID: sessA.ID, Mode: domain.InputModeSend, Text: "init A",
	}); err != nil {
		t.Fatalf("SubmitInput A: %v", err)
	}
	emitTurnCompleted(t, *sinkRef.Load(), sessA.ID)
	staleRevA := mockArchiveRevision(t, st, sessA.ID)

	sub1, err := eng.SubscribeShell(ctx)
	if err != nil {
		t.Fatalf("SubscribeShell 1: %v", err)
	}
	defer sub1.Close()

	// Session-only message event on A advances A's revision without publishing a shell delta.
	rawNote, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "late tail",
	})
	if err := (*sinkRef.Load()).OnEvent(ctx, domain.NewStreamEvent{
		StreamID: sessA.ID + ":root", Kind: domain.StreamEventKindMessage, PayloadJSON: rawNote,
	}); err != nil {
		t.Fatalf("OnEvent A: %v", err)
	}
	freshRevA := mockArchiveRevision(t, st, sessA.ID)
	if freshRevA <= staleRevA {
		t.Fatalf("expected session A revision to advance: stale=%d fresh=%d", staleRevA, freshRevA)
	}

	// Session B advances the global shell cursor past A's revision.
	newTitleB := "Session B Updated"
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sessB.ID, Title: &newTitleB,
	}); err != nil {
		t.Fatalf("PatchSession B: %v", err)
	}

	var cursorB int64
	timerB := time.NewTimer(2 * time.Second)
	defer timerB.Stop()
	for cursorB == 0 {
		select {
		case delta := <-sub1.Events():
			if delta.Seq <= freshRevA {
				t.Fatalf("expected session B delta seq > %d, got %d", freshRevA, delta.Seq)
			}
			cursorB = delta.Seq
		case <-timerB.C:
			t.Fatalf("timed out waiting for session B shell delta")
		}
	}

	// Stale guarded hide on A returns ErrConflict and MUST NOT emit any event or stale shell delta.
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sessA.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: staleRevA,
		},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale hide err = %v, want ErrConflict", err)
	}

	select {
	case unexpected := <-sub1.Events():
		t.Fatalf("archive conflict must not publish shell delta, got seq=%d upserts=%+v", unexpected.Seq, unexpected.Upserts)
	case <-time.After(80 * time.Millisecond):
	}

	// Fresh SubscribeShell returns current global cursorB and freshRevA for session A.
	sub2, err := eng.SubscribeShell(ctx)
	if err != nil {
		t.Fatalf("SubscribeShell 2: %v", err)
	}
	defer sub2.Close()

	snap := sub2.Snapshot()
	if snap.Seq != cursorB {
		t.Fatalf("fresh snapshot seq = %d, want %d (conflict must not create an event)", snap.Seq, cursorB)
	}
	var snapRevA int64
	for _, item := range snap.Items {
		if item.ID == sessA.ID && item.Archive != nil {
			snapRevA = item.Archive.Revision
		}
	}
	if snapRevA != freshRevA {
		t.Fatalf("fresh snapshot session A revision = %d, want %d", snapRevA, freshRevA)
	}

	// Retry hide with fresh revision from fresh snapshot succeeds and publishes a strictly newer seq.
	archived, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sessA.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: snapRevA,
		},
	})
	if err != nil || archived.ArchivedAt == nil || archived.ArchiveRevision == nil {
		t.Fatalf("hide with fresh snapshot revision failed: sess=%+v err=%v", archived, err)
	}
	if *archived.ArchiveRevision <= cursorB {
		t.Fatalf("expected hide revision > %d, got %d", cursorB, *archived.ArchiveRevision)
	}

	for name, sub := range map[string]domain.ShellSubscription{"sub1": sub1, "sub2": sub2} {
		select {
		case delta := <-sub.Events():
			if delta.Seq != *archived.ArchiveRevision {
				t.Fatalf("%s hide delta seq = %d, want %d", name, delta.Seq, *archived.ArchiveRevision)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s timed out waiting for hide shell delta", name)
		}
	}
}

func TestStopSessionWithoutLiveProcessClearsOrphanedRunningSubagentForArchive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	st := newMockStore("node-1", "epoch-1")
	eng, err := engine.New(engine.Config{DataDir: t.TempDir(), Store: st})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createUniqueTestSession(t, eng, "codex", "create-orphan-sub", "Reviewer session")
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:             "orphan-child",
		SessionID:      sess.ID,
		ParentStreamID: "root",
		Role:           domain.StreamRoleSubagent,
		Title:          "Orphaned Reviewer Subagent",
		Harness:        "codex",
		Status:         domain.StreamStatusRunning,
		StartedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertStream(orphan): %v", err)
	}

	// Shell summary must report blockedBy=running while the orphaned subagent is running.
	before, err := st.GetShellSession(ctx, "node-1", sess.ID)
	if err != nil || before.Archive == nil || before.Archive.BlockedBy != domain.ArchiveBlockReasonRunning {
		t.Fatalf("expected archive blockedBy=running with orphaned subagent, got %+v err=%v", before.Archive, err)
	}

	// StopSession clears orphaned running subagents even when no driver process is attached.
	if err := eng.StopSession(ctx, sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}

	after, err := st.GetShellSession(ctx, "node-1", sess.ID)
	if err != nil || after.Archive == nil || after.Archive.BlockedBy != "" {
		t.Fatalf("expected archive unblocked after StopSession, got %+v err=%v", after.Archive, err)
	}
	archived, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sess.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: after.Archive.Revision,
		},
	})
	if err != nil || archived.ArchivedAt == nil {
		t.Fatalf("archive after clearing orphaned subagent failed: sess=%+v err=%v", archived, err)
	}
}
