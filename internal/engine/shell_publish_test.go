package engine_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func newStartedShellTestEngine(t *testing.T, st *mockStore, drivers map[string]domain.HarnessDriver) *engine.Engine {
	t.Helper()
	eng, err := engine.New(engine.Config{
		Store:         st,
		Drivers:       drivers,
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	return eng
}

func assertShellResyncClosed(t *testing.T, name string, sub domain.ShellSubscription) {
	t.Helper()
	select {
	case delta, ok := <-sub.Events():
		if ok {
			t.Fatalf("%s subscription received delta %+v instead of resync close", name, delta)
		}
		if !sub.NeedsResync() {
			t.Fatalf("%s subscription closed with NeedsResync=false", name)
		}
	case <-time.After(time.Second):
		t.Fatalf("%s subscription did not close for resync", name)
	}
}

func TestDeleteQueuedPublishesShellAfterRequestCancel(t *testing.T) {
	st := newMockStore("node-1", "epoch-1")
	eng := newStartedShellTestEngine(t, st, nil)

	sess := createTestSession(t, eng, "codex")
	if err := eng.StopSession(context.Background(), sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	enq, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-q1", SessionID: sess.ID, Mode: domain.InputModeQueue, Text: "queued",
	})
	if err != nil || enq.QueuedMessage == nil {
		t.Fatalf("enqueue: %+v (%v)", enq, err)
	}

	shellSub, err := eng.SubscribeShell(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer shellSub.Close()

	reqCtx, cancelReq := context.WithCancel(context.Background())
	st.mu.Lock()
	st.onDeleteQueued = func(string, string) { cancelReq() }
	st.onGetShellSession = func(ctx context.Context, _, _ string) error { return ctx.Err() }
	st.mu.Unlock()

	if err := eng.DeleteQueuedMessageVersion(reqCtx, sess.ID, enq.QueuedMessage.ID, 1); err != nil {
		t.Fatalf("DeleteQueuedMessageVersion: %v", err)
	}

	select {
	case delta, ok := <-shellSub.Events():
		if !ok {
			t.Fatal("shell subscription closed unexpectedly")
		}
		if len(delta.Upserts) != 1 || delta.Upserts[0].ID != sess.ID || delta.Upserts[0].QueuedCount != 0 {
			t.Fatalf("unexpected shell delta: %+v", delta)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for shell delta after request cancellation")
	}
}

func TestShellSummaryFailureInvalidatesAndRecovers(t *testing.T) {
	st := newMockStore("node-1", "epoch-1")
	eng := newStartedShellTestEngine(t, st, nil)

	sessA := createUniqueTestSession(t, eng, "codex", "create-a", "A")
	sessB := createUniqueTestSession(t, eng, "codex", "create-b", "B")
	if err := eng.StopSession(context.Background(), sessA.ID); err != nil {
		t.Fatal(err)
	}
	enqA, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-a", SessionID: sessA.ID, Mode: domain.InputModeQueue, Text: "a",
	})
	if err != nil {
		t.Fatal(err)
	}

	activeSub, err := eng.SubscribeShell(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer activeSub.Close()

	var failOnce atomic.Bool
	failOnce.Store(true)
	st.mu.Lock()
	st.onGetShellSession = func(_ context.Context, _, sessionID string) error {
		if sessionID == sessA.ID && failOnce.Swap(false) {
			return errors.New("injected read failure")
		}
		return nil
	}
	st.onListShellSnapshot = func(context.Context) {
		// While the second subscription is registered but not yet activated,
		// fail session A's shell publish and then publish session B's higher seq.
		st.mu.Lock()
		st.onListShellSnapshot = nil
		st.mu.Unlock()
		if err := eng.DeleteQueuedMessageVersion(context.Background(), sessA.ID, enqA.QueuedMessage.ID, 1); err != nil {
			t.Errorf("DeleteQueuedMessageVersion: %v", err)
		}
		title := "B updated"
		if _, err := eng.PatchSession(context.Background(), domain.PatchSessionCmd{SessionID: sessB.ID, Title: &title}); err != nil {
			t.Errorf("PatchSession B: %v", err)
		}
	}
	st.mu.Unlock()

	activatingSub, err := eng.SubscribeShell(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer activatingSub.Close()

	assertShellResyncClosed(t, "active", activeSub)
	assertShellResyncClosed(t, "activating", activatingSub)

	// Resubscribing recovers the full latest state after invalidation.
	recoveredSub, err := eng.SubscribeShell(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer recoveredSub.Close()

	byID := make(map[string]domain.SessionSummary, len(recoveredSub.Snapshot().Items))
	for _, item := range recoveredSub.Snapshot().Items {
		byID[item.ID] = item
	}
	if byID[sessA.ID].QueuedCount != 0 || byID[sessB.ID].Title != "B updated" {
		t.Fatalf("recovered snapshot missed committed updates: %+v", byID)
	}

	// Unexpected ErrNotFound after commit must force resync rather than silently
	// succeeding or fabricating a RemovedIDs delta.
	st.mu.Lock()
	st.onGetShellSession = func(context.Context, string, string) error { return domain.ErrNotFound }
	st.mu.Unlock()

	title := "B missing summary"
	if _, err := eng.PatchSession(context.Background(), domain.PatchSessionCmd{SessionID: sessB.ID, Title: &title}); err != nil {
		t.Fatalf("PatchSession: %v", err)
	}
	assertShellResyncClosed(t, "not_found", recoveredSub)
}

func TestDeleteSessionNodeMetaFailureInvalidatesShell(t *testing.T) {
	st := newMockStore("node-1", "epoch-1")
	st.sessions["s-del"] = domain.Session{ID: "s-del", Title: "Delete Me", Harness: "codex", Status: domain.SessionStatusIdle}

	eng, err := engine.New(engine.Config{Store: st, ProcessKiller: &mockKiller{}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	// SubscribeShell uses the snapshot's NodeID/NodeEpoch without populating e.metaLoaded.
	shellSub, err := eng.SubscribeShell(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer shellSub.Close()

	st.mu.Lock()
	st.nodeMetaErr = errors.New("node meta unavailable")
	st.mu.Unlock()

	if err := eng.DeleteSession(context.Background(), "s-del"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	assertShellResyncClosed(t, "delete_node_meta", shellSub)
}

func TestMultiEventBatchPublishesSingleShellSummary(t *testing.T) {
	st := newMockStore("node-1", "epoch-1")
	releaseStop := make(chan struct{})
	defer close(releaseStop)

	var activeSink domain.DriverEventSink
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(7001, "native-batch", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: ds.PID(), PGID: ds.PGID(),
			}); err != nil {
				return nil, err
			}
			ds.stopHook = func(ctx context.Context) error {
				select {
				case <-releaseStop:
				case <-ctx.Done():
				}
				return nil
			}
			activeSink = sink
			return ds, nil
		},
	}

	eng := newStartedShellTestEngine(t, st, map[string]domain.HarnessDriver{"codex": drv})
	sess := createTestSession(t, eng, "codex")
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-start", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "go",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	if err := activeSink.OnDialogOpen(context.Background(), domain.Dialog{
		RequestID: "dlg-1", SessionID: sess.ID, Kind: "approval",
	}); err != nil {
		t.Fatalf("OnDialogOpen: %v", err)
	}

	shellSub, err := eng.SubscribeShell(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer shellSub.Close()

	var shellReads atomic.Int32
	st.mu.Lock()
	st.onGetShellSession = func(context.Context, string, string) error {
		shellReads.Add(1)
		return nil
	}
	st.mu.Unlock()

	if err := eng.StopSession(context.Background(), sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	if got := shellReads.Load(); got != 1 {
		t.Fatalf("GetShellSession reads for multi-event RevokeLaunch = %d, want 1", got)
	}
	select {
	case delta, ok := <-shellSub.Events():
		if !ok || len(delta.Upserts) != 1 || !delta.Upserts[0].QueuePaused || delta.Upserts[0].PendingDialogsCount != 0 {
			t.Fatalf("unexpected shell delta: ok=%v delta=%+v", ok, delta)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for shell delta")
	}
}

func TestShellPublishSkipsWithoutSubscribersAndPublishesWhileActivating(t *testing.T) {
	st := newMockStore("node-1", "epoch-1")
	eng := newStartedShellTestEngine(t, st, nil)

	sess := createTestSession(t, eng, "codex")

	var shellReads atomic.Int32
	var failRead atomic.Bool
	st.mu.Lock()
	st.onGetShellSession = func(context.Context, string, string) error {
		shellReads.Add(1)
		if failRead.Swap(false) {
			return errors.New("injected read failure")
		}
		return nil
	}
	st.mu.Unlock()

	patchTitle := func(title string) {
		t.Helper()
		if _, err := eng.PatchSession(context.Background(), domain.PatchSessionCmd{
			SessionID: sess.ID,
			Title:     &title,
		}); err != nil {
			t.Fatalf("PatchSession(%q): %v", title, err)
		}
	}

	// No subscribers: skip GetShellSession completely.
	patchTitle("no subscribers")
	if got := shellReads.Load(); got != 0 {
		t.Fatalf("GetShellSession reads without subscribers = %d, want 0", got)
	}

	// Force-closed subscriber must not keep shell reads enabled afterward.
	sub, err := eng.SubscribeShell(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	failRead.Store(true)
	patchTitle("force resync")
	assertShellResyncClosed(t, "invalidated", sub)

	shellReads.Store(0)
	patchTitle("after resync close")
	if got := shellReads.Load(); got != 0 {
		t.Fatalf("GetShellSession reads after resync close = %d, want 0", got)
	}

	// An activating subscriber (registered before ListShellSnapshot, not yet activated)
	// must still observe post-commit deltas.
	st.mu.Lock()
	st.onListShellSnapshot = func(context.Context) {
		st.mu.Lock()
		st.onListShellSnapshot = nil
		st.mu.Unlock()
		patchTitle("during activation")
	}
	st.mu.Unlock()

	activatingSub, err := eng.SubscribeShell(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer activatingSub.Close()

	if got := shellReads.Load(); got != 1 {
		t.Fatalf("GetShellSession reads during activation = %d, want 1", got)
	}
	select {
	case delta, ok := <-activatingSub.Events():
		if !ok || len(delta.Upserts) != 1 || delta.Upserts[0].Title != "during activation" {
			t.Fatalf("unexpected activating shell delta: ok=%v delta=%+v", ok, delta)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for shell delta published during activation")
	}
}
