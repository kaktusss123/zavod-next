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

func simpleDriver(name string, supportsSteer bool, onSession func(*mockDriverSession)) *mockDriver {
	return &mockDriver{
		name: name,
		caps: domain.Capabilities{
			Harness:          name,
			SupportsSteer:    supportsSteer,
			DialogAnswerMode: domain.DialogAckModeWrittenToStdin,
		},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(7000, "native-"+name, sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID,
				PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			if onSession != nil {
				onSession(ds)
			}
			return ds, nil
		},
	}
}

// TestBrokerBackpressureAndResync verifies slow SubscribeSession subscribers receive
// ResyncReasonBackpressure and close without blocking fast subscribers on the same session.
func TestBrokerBackpressureAndResync(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	eng, err := engine.New(engine.Config{
		Store:                   store,
		Workspace:               &mockWorkspace{},
		Drivers:                 map[string]domain.HarnessDriver{"codex": simpleDriver("codex", false, nil)},
		ProcessKiller:           &mockKiller{},
		SessionSubscriberBuffer: 2,
		ShellSubscriberBuffer:   4,
		EventReplayLimit:        3,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createTestSession(t, eng, "codex")

	slowSub, err := eng.SubscribeSession(context.Background(), sess.ID, "", 0)
	if err != nil {
		t.Fatalf("SubscribeSession slow: %v", err)
	}
	defer slowSub.Close()

	fastSub, err := eng.SubscribeSession(context.Background(), sess.ID, "", 0)
	if err != nil {
		t.Fatalf("SubscribeSession fast: %v", err)
	}
	defer fastSub.Close()

	if slowSub.Initial().Snapshot == nil || fastSub.Initial().Snapshot == nil {
		t.Fatalf("expected initial snapshots")
	}

	// Drain fastSub concurrently while slowSub reads nothing.
	const totalMutations = 8
	fastGot := make([]domain.StreamEvent, 0, totalMutations)
	var fastWG sync.WaitGroup
	fastWG.Add(1)
	go func() {
		defer fastWG.Done()
		for ev := range fastSub.Events() {
			fastGot = append(fastGot, ev)
			if len(fastGot) == totalMutations {
				return
			}
		}
	}()

	for i := 0; i < totalMutations; i++ {
		title := "title-" + string(rune('a'+i))
		if _, err := eng.PatchSession(context.Background(), domain.PatchSessionCmd{
			SessionID: sess.ID,
			Title:     &title,
		}); err != nil {
			t.Fatalf("PatchSession %d: %v", i, err)
		}
	}

	// Slow subscriber MUST receive ResyncReasonBackpressure and have its Events() channel closed.
	select {
	case reason, ok := <-slowSub.Resync():
		if !ok || reason != domain.ResyncReasonBackpressure {
			t.Fatalf("expected ResyncReasonBackpressure, got (%q, %v)", reason, ok)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for backpressure resync signal")
	}

	// Drain buffered events on slowSub; channel must close without blocking.
	closed := false
	deadline := time.After(time.Second)
	for !closed {
		select {
		case _, ok := <-slowSub.Events():
			if !ok {
				closed = true
			}
		case <-deadline:
			t.Fatalf("expected slowSub.Events() to be closed after backpressure")
		}
	}

	// Fast subscriber MUST have received all mutations without blocking or resync.
	fastDone := make(chan struct{})
	go func() {
		fastWG.Wait()
		close(fastDone)
	}()
	select {
	case <-fastDone:
	case <-time.After(time.Second):
		t.Fatalf("fast subscriber timed out; received %d/%d events", len(fastGot), totalMutations)
	}
	select {
	case r := <-fastSub.Resync():
		if r != "" {
			t.Fatalf("fast subscriber unexpectedly got resync: %q", r)
		}
	default:
	}

	// Epoch mismatch -> ResyncReasonEpochChanged
	epochSub, err := eng.SubscribeSession(context.Background(), sess.ID, "old-epoch", 1)
	if err != nil {
		t.Fatalf("SubscribeSession epoch mismatch: %v", err)
	}
	defer epochSub.Close()
	if epochSub.Initial().ResyncReason != domain.ResyncReasonEpochChanged {
		t.Fatalf("expected epoch_changed, got %q", epochSub.Initial().ResyncReason)
	}

	// Too many missed events (EventReplayLimit=3, we emitted 8) -> ResyncReasonSeqGap
	gapSub, err := eng.SubscribeSession(context.Background(), sess.ID, "epoch-1", 1)
	if err != nil {
		t.Fatalf("SubscribeSession gap: %v", err)
	}
	defer gapSub.Close()
	if gapSub.Initial().ResyncReason != domain.ResyncReasonSeqGap {
		t.Fatalf("expected seq_gap, got %q", gapSub.Initial().ResyncReason)
	}
}

// TestSubscribeSessionAfterSeqNoGapsOrDuplicates verifies that events published concurrently
// while ReadEventsAfter is executing are delivered in strict seq order with zero gaps or duplicates.
func TestSubscribeSessionAfterSeqNoGapsOrDuplicates(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	eng, err := engine.New(engine.Config{
		Store:         store,
		Workspace:     &mockWorkspace{},
		Drivers:       map[string]domain.HarnessDriver{"codex": simpleDriver("codex", false, nil)},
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
	snap, err := store.ReadSessionSnapshot(context.Background(), sess.ID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	baseSeq := snap.Seq

	// Emit one event before subscribing
	t1 := "first"
	if _, err := eng.PatchSession(context.Background(), domain.PatchSessionCmd{SessionID: sess.ID, Title: &t1}); err != nil {
		t.Fatalf("PatchSession 1: %v", err)
	}

	// Inject a concurrent mutation while SubscribeSession is inside ReadEventsAfter!
	var injectedOnce sync.Once
	store.mu.Lock()
	store.onReadEvents = func(sessionID string) {
		injectedOnce.Do(func() {
			t2 := "during-subscribe"
			_, _ = eng.PatchSession(context.Background(), domain.PatchSessionCmd{SessionID: sessionID, Title: &t2})
		})
	}
	store.mu.Unlock()

	sub, err := eng.SubscribeSession(context.Background(), sess.ID, "epoch-1", baseSeq)
	if err != nil {
		t.Fatalf("SubscribeSession afterSeq: %v", err)
	}
	defer sub.Close()

	t3 := "after-subscribe"
	if _, err := eng.PatchSession(context.Background(), domain.PatchSessionCmd{SessionID: sess.ID, Title: &t3}); err != nil {
		t.Fatalf("PatchSession 3: %v", err)
	}

	seen := make([]int64, 0, 3)
	for _, ev := range sub.Initial().Events {
		seen = append(seen, ev.Seq)
	}
	for len(seen) < 3 {
		select {
		case ev := <-sub.Events():
			seen = append(seen, ev.Seq)
		case <-time.After(time.Second):
			t.Fatalf("timed out collecting events; got seqs=%v", seen)
		}
	}

	if len(seen) != 3 || seen[0] != baseSeq+1 || seen[1] != baseSeq+2 || seen[2] != baseSeq+3 {
		t.Fatalf("expected strictly monotonic seqs [%d,%d,%d], got %v", baseSeq+1, baseSeq+2, baseSeq+3, seen)
	}
}

// TestSendConflictAndSteerCapability verifies send conflict when busy and steer capability enforcement.
func TestSendConflictAndSteerCapability(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	var steerDS *mockDriverSession

	eng, err := engine.New(engine.Config{
		Store:     store,
		Workspace: &mockWorkspace{},
		Drivers: map[string]domain.HarnessDriver{
			"no-steer":  simpleDriver("no-steer", false, nil),
			"yes-steer": simpleDriver("yes-steer", true, func(ds *mockDriverSession) { steerDS = ds }),
		},
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	s1 := createTestSession(t, eng, "no-steer")
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "c1", SessionID: s1.ID, Mode: domain.InputModeSend, Text: "turn 1",
	}); err != nil {
		t.Fatalf("SubmitInput send: %v", err)
	}

	// Second send while turn active -> ErrConflict
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "c2", SessionID: s1.ID, Mode: domain.InputModeSend, Text: "turn 2",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict for send while busy, got %v", err)
	}

	// Steer on unsupported harness -> ErrUnsupportedCapability
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "c3", SessionID: s1.ID, Mode: domain.InputModeSteer, Text: "steer me",
	}); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("expected ErrUnsupportedCapability, got %v", err)
	}

	// Steer on supported harness while active -> succeeds
	s2 := createTestSession(t, eng, "yes-steer")
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "c4", SessionID: s2.ID, Mode: domain.InputModeSend, Text: "start",
	}); err != nil {
		t.Fatalf("SubmitInput send s2: %v", err)
	}
	res, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "c5", SessionID: s2.ID, Mode: domain.InputModeSteer, Text: "course correct",
	})
	if err != nil {
		t.Fatalf("SubmitInput steer: %v", err)
	}
	if res.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("expected Delivered steer, got %s", res.DeliveryState)
	}
	steerDS.mu.Lock()
	gotSteered := append([]string(nil), steerDS.steeredInputs...)
	steerDS.mu.Unlock()
	if len(gotSteered) != 1 || gotSteered[0] != "course correct" {
		t.Fatalf("expected steered input, got %v", gotSteered)
	}
}

// TestDialogOpenRespondReplayAndCancel verifies 1-tx dialog answering, replay without double driver call,
// conflict on body mismatch, and dialog cancel.
func TestDialogOpenRespondReplayAndCancel(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	var activeDS *mockDriverSession

	eng, err := engine.New(engine.Config{
		Store:         store,
		Workspace:     &mockWorkspace{},
		Drivers:       map[string]domain.HarnessDriver{"codex": simpleDriver("codex", false, func(ds *mockDriverSession) { activeDS = ds })},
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
		CommandID: "start-turn", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "run tool",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}

	if err := activeDS.sink.OnDialogOpen(context.Background(), domain.Dialog{
		RequestID: "dlg-1", Kind: "confirm", SchemaJSON: json.RawMessage(`{}`), PayloadJSON: json.RawMessage(`{"q":"ok?"}`),
	}); err != nil {
		t.Fatalf("OnDialogOpen: %v", err)
	}

	cur, _ := store.GetSession(context.Background(), sess.ID)
	if cur.Status != domain.SessionStatusWaitingInput {
		t.Fatalf("expected waiting_input after OnDialogOpen, got %s", cur.Status)
	}

	ans := json.RawMessage(`{"approved":true}`)
	res, err := eng.RespondDialog(context.Background(), domain.RespondDialogCmd{
		CommandID: "dlg-cmd-1", BodyHash: "h1", SessionID: sess.ID, RequestID: "dlg-1", AnswerJSON: ans,
	})
	if err != nil {
		t.Fatalf("RespondDialog: %v", err)
	}
	if res.Replayed || res.State != domain.DialogStateAnswered || res.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("unexpected RespondDialog result: %+v", res)
	}

	// Replay with same commandId and bodyHash -> Replayed=true, driver NOT called a second time
	writesBefore := activeDS.stdinWrite.Load()
	replay, err := eng.RespondDialog(context.Background(), domain.RespondDialogCmd{
		CommandID: "dlg-cmd-1", BodyHash: "h1", SessionID: sess.ID, RequestID: "dlg-1", AnswerJSON: ans,
	})
	if err != nil {
		t.Fatalf("RespondDialog replay: %v", err)
	}
	if !replay.Replayed {
		t.Fatalf("expected Replayed=true")
	}
	if activeDS.stdinWrite.Load() != writesBefore {
		t.Fatalf("expected no extra driver write on replay")
	}

	// Different bodyHash with same commandId -> ErrConflict
	if _, err := eng.RespondDialog(context.Background(), domain.RespondDialogCmd{
		CommandID: "dlg-cmd-1", BodyHash: "different", SessionID: sess.ID, RequestID: "dlg-1", AnswerJSON: json.RawMessage(`{"approved":false}`),
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on bodyHash mismatch, got %v", err)
	}

	// Open second dialog and cancel it from driver
	if err := activeDS.sink.OnDialogOpen(context.Background(), domain.Dialog{
		RequestID: "dlg-2", Kind: "confirm", SchemaJSON: json.RawMessage(`{}`), PayloadJSON: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatalf("OnDialogOpen dlg-2: %v", err)
	}
	if err := activeDS.sink.OnDialogCancel(context.Background(), "dlg-2"); err != nil {
		t.Fatalf("OnDialogCancel: %v", err)
	}
	store.mu.Lock()
	d2 := store.dialogs["dlg-2"]
	store.mu.Unlock()
	if d2.State != domain.DialogStateCancelled {
		t.Fatalf("expected dlg-2 cancelled, got %s", d2.State)
	}
}

// TestProjectsSandboxRestartAndShellSubscription verifies Attach/Detach project,
// sandboxRestartRequired flag lifecycle, file/upload forwarding, and SubscribeShell deltas.
func TestProjectsSandboxRestartAndShellSubscription(t *testing.T) {
	store := newMockStore("node-1", "epoch-1")
	ws := &mockWorkspace{}
	var activeDS *mockDriverSession

	eng, err := engine.New(engine.Config{
		Store:         store,
		Workspace:     ws,
		Drivers:       map[string]domain.HarnessDriver{"codex": simpleDriver("codex", false, func(ds *mockDriverSession) { activeDS = ds })},
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	shellSub, err := eng.SubscribeShell(context.Background())
	if err != nil {
		t.Fatalf("SubscribeShell: %v", err)
	}
	defer shellSub.Close()
	if len(shellSub.Snapshot().Items) != 0 {
		t.Fatalf("expected empty initial shell snapshot")
	}

	sess := createTestSession(t, eng, "codex")

	// Before process starts, AttachProject does NOT require sandbox restart.
	proj, err := eng.AttachProject(context.Background(), sess.ID, "/repo/alpha")
	if err != nil {
		t.Fatalf("AttachProject: %v", err)
	}
	if proj.Name != "alpha" {
		t.Fatalf("expected project name alpha, got %q", proj.Name)
	}
	view, err := eng.InspectWorkspace(context.Background(), sess.ID)
	if err != nil {
		t.Fatalf("InspectWorkspace: %v", err)
	}
	if view.SandboxRestartRequired {
		t.Fatalf("expected SandboxRestartRequired=false before process start")
	}

	// Start a live process via SubmitInput
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-launch", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "hello",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	emitTurnCompleted(t, activeDS.sink, sess.ID)

	// AttachProject while live process is running -> SandboxRestartRequired=true!
	if _, err := eng.AttachProject(context.Background(), sess.ID, "/repo/beta"); err != nil {
		t.Fatalf("AttachProject beta: %v", err)
	}
	view, err = eng.InspectWorkspace(context.Background(), sess.ID)
	if err != nil {
		t.Fatalf("InspectWorkspace 2: %v", err)
	}
	if !view.SandboxRestartRequired {
		t.Fatalf("expected SandboxRestartRequired=true after AttachProject on live process")
	}

	// Also verify SubscribeSession snapshot reports SandboxRestartRequired=true
	sessSub, err := eng.SubscribeSession(context.Background(), sess.ID, "", 0)
	if err != nil {
		t.Fatalf("SubscribeSession: %v", err)
	}
	if !sessSub.Initial().Snapshot.SandboxRestartRequired {
		t.Fatalf("expected session snapshot SandboxRestartRequired=true")
	}
	sessSub.Close()

	// DetachProject keeps SandboxRestartRequired=true while live process is running
	if err := eng.DetachProject(context.Background(), sess.ID, "beta"); err != nil {
		t.Fatalf("DetachProject: %v", err)
	}
	view, _ = eng.InspectWorkspace(context.Background(), sess.ID)
	if !view.SandboxRestartRequired {
		t.Fatalf("expected SandboxRestartRequired=true after DetachProject on live process")
	}

	// SaveUpload and ReadFile delegate cleanly
	att, err := eng.SaveUpload(context.Background(), sess.ID, "note.txt", "text/plain", strings.NewReader("abc"))
	if err != nil || att.SizeBytes != 3 {
		t.Fatalf("SaveUpload: (%+v, %v)", att, err)
	}
	fc, err := eng.ReadFile(context.Background(), sess.ID, "README.md")
	if err != nil || fc.Content != "hello" {
		t.Fatalf("ReadFile: (%+v, %v)", fc, err)
	}

	// Process exits -> next launch clears SandboxRestartRequired
	activeDS.sink.OnProcessExit(context.Background(), 0, nil)
	view, _ = eng.InspectWorkspace(context.Background(), sess.ID)
	if view.SandboxRestartRequired {
		t.Fatalf("expected SandboxRestartRequired=false after process exit")
	}

	// DeleteSession emits RemovedIDs on shellSub
	if err := eng.DeleteSession(context.Background(), sess.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	foundRemoved := false
	timeout := time.After(time.Second)
	for !foundRemoved {
		select {
		case d := <-shellSub.Events():
			for _, rid := range d.RemovedIDs {
				if rid == sess.ID {
					foundRemoved = true
				}
			}
		case <-timeout:
			t.Fatalf("timed out waiting for shell delta RemovedIDs for %s", sess.ID)
		}
	}
}

// TestNodeInfoResumeQueueAndDeleteQueued covers NodeInfo, ResumeQueue after StopSession,
// DeleteQueuedMessage, and LocalDiff.
func TestNodeInfoResumeQueueAndDeleteQueued(t *testing.T) {
	store := newMockStore("node-alpha", "epoch-42")
	deliveredCh := make(chan string, 4)

	drv := simpleDriver("codex", true, func(ds *mockDriverSession) {
		ds.sendHook = func(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
			if err := guard.BeforeWrite(); err != nil {
				return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
			}
			deliveredCh <- input.Text
			return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
		}
	})

	eng, err := engine.New(engine.Config{
		NodeName:      "work-mac",
		NodeRole:      domain.NodeRoleNode,
		Store:         store,
		Workspace:     &mockWorkspace{},
		Drivers:       map[string]domain.HarnessDriver{"codex": drv, "pi": simpleDriver("pi", false, nil)},
		ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	info, err := eng.NodeInfo(context.Background())
	if err != nil {
		t.Fatalf("NodeInfo: %v", err)
	}
	if info.NodeID != "node-alpha" || info.Name != "work-mac" || info.Role != domain.NodeRoleNode || len(info.Capabilities) != 2 {
		t.Fatalf("unexpected NodeInfo: %+v", info)
	}
	if info.Capabilities[0].Harness != "codex" || info.Capabilities[1].Harness != "pi" {
		t.Fatalf("expected sorted capabilities [codex, pi], got %+v", info.Capabilities)
	}

	sess := createTestSession(t, eng, "codex")
	if _, err := eng.LocalDiff(context.Background(), sess.ID, domain.DiffOpts{}); err != nil {
		t.Fatalf("LocalDiff: %v", err)
	}

	// Start turn 1, enqueue M1 and M2, delete M1, stop session (pauses queue), then resume queue -> M2 dispatches!
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-1", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "turn 1",
	}); err != nil {
		t.Fatalf("SubmitInput turn 1: %v", err)
	}
	<-deliveredCh

	q1, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-q1", SessionID: sess.ID, Mode: domain.InputModeQueue, Text: "drop me",
	})
	if err != nil || q1.QueuedMessage == nil {
		t.Fatalf("enqueue q1: (%+v, %v)", q1, err)
	}
	if _, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-q2", SessionID: sess.ID, Mode: domain.InputModeQueue, Text: "run after resume",
	}); err != nil {
		t.Fatalf("enqueue q2: %v", err)
	}
	if err := eng.DeleteQueuedMessage(context.Background(), sess.ID, q1.QueuedMessage.ID); err != nil {
		t.Fatalf("DeleteQueuedMessage: %v", err)
	}

	if err := eng.StopSession(context.Background(), sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	// While paused, nothing should dispatch
	select {
	case msg := <-deliveredCh:
		t.Fatalf("unexpected dispatch while paused: %q", msg)
	case <-time.After(80 * time.Millisecond):
	}

	if err := eng.ResumeQueue(context.Background(), sess.ID); err != nil {
		t.Fatalf("ResumeQueue: %v", err)
	}
	select {
	case msg := <-deliveredCh:
		if msg != "run after resume" {
			t.Fatalf("expected 'run after resume', got %q", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for M2 after ResumeQueue")
	}
}
