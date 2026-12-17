package engine_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func newBasicMockDriver(name string) *mockDriver {
	var pidSeq atomic.Int32
	return &mockDriver{
		name: name,
		caps: domain.Capabilities{Harness: name},
		onStart: func(_ context.Context, spec domain.LaunchSpec, spawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			pid := 3000 + int(pidSeq.Add(1))
			if err := spawned(domain.RuntimeLease{
				SessionID:       spec.SessionID,
				LaunchAttemptID: spec.LaunchAttemptID,
				PID:             pid,
				PGID:            pid,
				StartedAt:       time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			return newMockDriverSession(pid, "native-"+spec.SessionID, sink), nil
		},
	}
}

func TestSubagentShellSilenceAndArchiveRejection(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node-1", "epoch-1")
	drv := newBasicMockDriver("codex")
	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     &mockWorkspace{},
		ProcessKiller: &mockKiller{},
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	shellSub, err := eng.SubscribeShell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer shellSub.Close()

	parent, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-parent",
		Title:     "Parent",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatal(err)
	}

	select {
	case delta := <-shellSub.Events():
		if len(delta.Upserts) != 1 || delta.Upserts[0].ID != parent.Session.ID {
			t.Fatalf("unexpected parent shell delta: %+v", delta)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for parent shell delta")
	}

	child, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:       "cmd-sub",
		Title:           "Hidden Subagent",
		TitleManual:     true,
		Kind:            domain.SessionKindSubagent,
		ParentNodeID:    "node-1",
		ParentSessionID: parent.Session.ID,
		SubagentDepth:   1,
		Harness:         "codex",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Send input on subagent to exercise publishShellUpsert on session/turn updates.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-sub-send",
		SessionID: child.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "work",
	}); err != nil {
		t.Fatal(err)
	}

	// Archiving a subagent (even while running!) must fail with ErrBadRequest, not ErrConflict.
	archiveTrue := true
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: child.Session.ID,
		Archived:  &archiveTrue,
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("PatchSession archive subagent err = %v, want ErrBadRequest", err)
	}

	// Deleting a subagent must NOT publish a shell removal or invalidate shell subscribers.
	if err := eng.DeleteSession(ctx, child.Session.ID); err != nil {
		t.Fatal(err)
	}

	select {
	case delta, ok := <-shellSub.Events():
		if !ok {
			t.Fatalf("shell subscription unexpectedly closed (NeedsResync=%v)", shellSub.NeedsResync())
		}
		t.Fatalf("unexpected shell delta for hidden subagent: %+v", delta)
	case <-time.After(100 * time.Millisecond):
	}
	if shellSub.NeedsResync() {
		t.Fatal("subagent lifecycle triggered InvalidateShell")
	}
}

func TestDeliverSubagentWakeDirectAndCoalesced(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node-1", "epoch-1")

	var (
		mu         sync.Mutex
		sentInputs []domain.TurnInput
		lastSink   domain.DriverEventSink
	)
	drv := &mockDriver{
		name: "agy",
		onStart: func(_ context.Context, _ domain.LaunchSpec, spawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			if err := spawned(domain.RuntimeLease{PID: 4201, PGID: 4201}); err != nil {
				return nil, err
			}
			ds := newMockDriverSession(4201, "native-parent", sink)
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				mu.Lock()
				sentInputs = append(sentInputs, input)
				lastSink = sink
				mu.Unlock()
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     &mockWorkspace{},
		ProcessKiller: &mockKiller{},
		Drivers:       map[string]domain.HarnessDriver{"agy": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	parent := createTestSession(t, eng, "agy")
	if err := eng.UpsertExternalStream(ctx, domain.Stream{
		ID:              "ext:child-1",
		SessionID:       parent.ID,
		ParentStreamID:  parent.ID + ":root",
		Role:            domain.StreamRoleSubagent,
		Title:           "Child 1",
		Harness:         "codex",
		Status:          domain.StreamStatusCompleted,
		TargetNodeID:    "node-1",
		TargetSessionID: "child-1",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Parent idle + unpaused + empty queue -> direct async send.
	res1, err := eng.DeliverSubagentWake(ctx, domain.SubagentWakeRequest{
		ParentSessionID: parent.ID,
		StreamID:        "ext:child-1",
		WakeToken:       "child-turn-1",
		Text:            "Wake #1 from child-1",
	})
	if err != nil {
		t.Fatalf("DeliverSubagentWake direct: %v", err)
	}
	if !res1.DeliveredDirect || res1.AlreadyDelivered || res1.Coalesced {
		t.Fatalf("unexpected direct wake result: %+v", res1)
	}
	waitCondition(t, 2*time.Second, "direct wake delivered to driver", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sentInputs) == 1 && sentInputs[0].Text == "Wake #1 from child-1"
	})

	// 2. Duplicate wake token must be idempotent no-op.
	resDup, err := eng.DeliverSubagentWake(ctx, domain.SubagentWakeRequest{
		ParentSessionID: parent.ID,
		StreamID:        "ext:child-1",
		WakeToken:       "child-turn-1",
		Text:            "Wake #1 from child-1",
	})
	if err != nil {
		t.Fatalf("DeliverSubagentWake dup: %v", err)
	}
	if !resDup.AlreadyDelivered {
		t.Fatalf("expected AlreadyDelivered=true, got %+v", resDup)
	}

	// 3. While parent turn is active (busy), wakes must go to coalesced queue.
	if err := eng.UpsertExternalStream(ctx, domain.Stream{
		ID:              "ext:child-2",
		SessionID:       parent.ID,
		ParentStreamID:  parent.ID + ":root",
		Role:            domain.StreamRoleSubagent,
		Title:           "Child 2",
		Harness:         "codex",
		Status:          domain.StreamStatusCompleted,
		TargetNodeID:    "node-1",
		TargetSessionID: "child-2",
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.UpsertExternalStream(ctx, domain.Stream{
		ID:              "ext:child-3",
		SessionID:       parent.ID,
		ParentStreamID:  parent.ID + ":root",
		Role:            domain.StreamRoleSubagent,
		Title:           "Child 3",
		Harness:         "codex",
		Status:          domain.StreamStatusCompleted,
		TargetNodeID:    "node-1",
		TargetSessionID: "child-3",
	}); err != nil {
		t.Fatal(err)
	}

	res2, err := eng.DeliverSubagentWake(ctx, domain.SubagentWakeRequest{
		ParentSessionID: parent.ID,
		StreamID:        "ext:child-2",
		WakeToken:       "child-turn-2",
		Text:            "Wake #2 from child-2",
	})
	if err != nil {
		t.Fatalf("DeliverSubagentWake busy 1: %v", err)
	}
	if res2.DeliveredDirect || res2.Coalesced || res2.QueuedMessage == nil {
		t.Fatalf("expected queued non-coalesced wake, got %+v", res2)
	}

	res3, err := eng.DeliverSubagentWake(ctx, domain.SubagentWakeRequest{
		ParentSessionID: parent.ID,
		StreamID:        "ext:child-3",
		WakeToken:       "child-turn-3",
		Text:            "Wake #3 from child-3",
	})
	if err != nil {
		t.Fatalf("DeliverSubagentWake busy 2: %v", err)
	}
	if res3.DeliveredDirect || !res3.Coalesced || res3.QueuedMessage == nil ||
		!strings.Contains(res3.QueuedMessage.Text, "Wake #2 from child-2\n\n---\n\nWake #3 from child-3") {
		t.Fatalf("expected coalesced wake, got %+v", res3)
	}

	// Complete the parent's active turn -> coalesced wake should automatically dispatch next!
	mu.Lock()
	sink := lastSink
	mu.Unlock()
	emitTurnCompleted(t, sink, parent.ID)
	waitCondition(t, 2*time.Second, "coalesced wake dispatched after turn completion", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sentInputs) == 2 && strings.Contains(sentInputs[1].Text, "Wake #3 from child-3")
	})
}

func TestOnSessionStopFiresOnStopAndDeleteNotRestart(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node-1", "epoch-1")
	drv := newBasicMockDriver("agy")
	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     &mockWorkspace{},
		ProcessKiller: &mockKiller{},
		Drivers:       map[string]domain.HarnessDriver{"agy": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	var (
		mu      sync.Mutex
		stopped []string
	)
	eng.SetOnSessionStop(func(sessionID string) {
		// Verify hook runs after commitPublishMu is released by calling back into Engine.
		_, _ = eng.NodeInfo(context.Background())
		mu.Lock()
		stopped = append(stopped, sessionID)
		mu.Unlock()
	})

	sess := createTestSession(t, eng, "agy")
	if err := eng.RestartSession(ctx, sess.ID); err != nil {
		t.Fatalf("RestartSession: %v", err)
	}
	mu.Lock()
	if len(stopped) != 0 {
		mu.Unlock()
		t.Fatalf("RestartSession unexpectedly fired OnSessionStop: %v", stopped)
	}
	mu.Unlock()

	if err := eng.StopSession(ctx, sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	if err := eng.DeleteSession(ctx, sess.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(stopped) != 2 || stopped[0] != sess.ID || stopped[1] != sess.ID {
		t.Fatalf("OnSessionStop calls = %v, want [%s %s]", stopped, sess.ID, sess.ID)
	}
}

func TestSubagentFastIdleRelease(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node-1", "epoch-1")

	var (
		mu          sync.Mutex
		sessionsMap = map[string]*mockDriverSession{}
		pidSeq      atomic.Int32
	)
	drv := &mockDriver{
		name: "codex",
		onStart: func(_ context.Context, spec domain.LaunchSpec, spawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			pid := 5000 + int(pidSeq.Add(1))
			if err := spawned(domain.RuntimeLease{PID: pid, PGID: pid}); err != nil {
				return nil, err
			}
			ds := newMockDriverSession(pid, "native-"+spec.SessionID, sink)
			mu.Lock()
			sessionsMap[spec.SessionID] = ds
			mu.Unlock()
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:               st,
		Workspace:           &mockWorkspace{},
		ProcessKiller:       &mockKiller{},
		Drivers:             map[string]domain.HarnessDriver{"codex": drv},
		HarnessIdleTimeout:  10 * time.Second,
		SubagentIdleTimeout: 40 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	userSess := createTestSession(t, eng, "codex")
	subRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:       "sub-idle-1",
		Title:           "Sub Idle",
		TitleManual:     true,
		Kind:            domain.SessionKindSubagent,
		ParentNodeID:    "node-1",
		ParentSessionID: userSess.ID,
		SubagentDepth:   1,
		Harness:         "codex",
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{userSess.ID, subRes.Session.ID} {
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "send-" + id,
			SessionID: id,
			Mode:      domain.InputModeSend,
			Text:      "ping",
		}); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		ds := sessionsMap[id]
		mu.Unlock()
		emitTurnCompleted(t, ds.sink, id)
	}

	waitCondition(t, 2*time.Second, "subagent released by SubagentIdleTimeout", func() bool {
		mu.Lock()
		ds := sessionsMap[subRes.Session.ID]
		mu.Unlock()
		return ds != nil && ds.closeCalls.Load() > 0
	})

	mu.Lock()
	userDS := sessionsMap[userSess.ID]
	mu.Unlock()
	if userDS.closeCalls.Load() != 0 {
		t.Fatal("user session was prematurely released by SubagentIdleTimeout")
	}
}

func TestUpdateResumeSkipsSubagentButCountsActivity(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node-1", "epoch-1")
	drv := newBasicMockDriver("codex")
	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     &mockWorkspace{},
		ProcessKiller: &mockKiller{},
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	subRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:     "sub-upd",
		Title:         "Sub Update",
		TitleManual:   true,
		Kind:          domain.SessionKindSubagent,
		SubagentDepth: 1,
		Harness:       "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "sub-upd-send",
		SessionID: subRes.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "run",
	}); err != nil {
		t.Fatal(err)
	}

	act, err := eng.CountUpdateActivity(ctx)
	if err != nil {
		t.Fatalf("CountUpdateActivity: %v", err)
	}
	if act.RunningSessions != 1 {
		t.Fatalf("CountUpdateActivity should count running subagent, got %+v", act)
	}
	if act.ResumableSessions == nil || *act.ResumableSessions != 0 {
		t.Fatalf("subagent should not be auto-resumable, got %+v", act)
	}
	if act.NonResumableReasons["subagent"] != 1 {
		t.Fatalf("expected NonResumableReasons[subagent]=1, got %+v", act.NonResumableReasons)
	}
}
