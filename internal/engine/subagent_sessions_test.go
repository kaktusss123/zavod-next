package engine_test

import (
	"context"
	"encoding/json"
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

	// 3. Without steer support, wakes for an active parent must coalesce in the queue.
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

func TestRestartAndHandoffPreserveExternalSubagentStreams(t *testing.T) {
	ctx := context.Background()
	st := newHandoffMockStore("node-1", "epoch-1")
	ws := newHandoffMockWorkspace()
	var (
		agyMu     sync.Mutex
		lastAgyDS *mockDriverSession
	)
	agyDrv := &mockDriver{
		name: "agy",
		caps: domain.Capabilities{Harness: "agy", Availability: domain.HarnessReady},
		onStart: func(_ context.Context, spec domain.LaunchSpec, spawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			if err := spawned(domain.RuntimeLease{
				SessionID:       spec.SessionID,
				LaunchAttemptID: spec.LaunchAttemptID,
				PID:             3101,
				PGID:            3101,
				StartedAt:       time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			ds := newMockDriverSession(3101, "native-"+spec.SessionID, sink)
			agyMu.Lock()
			lastAgyDS = ds
			agyMu.Unlock()
			return ds, nil
		},
	}
	codexDrv := newBasicMockDriver("codex")
	codexDrv.caps.Availability = domain.HarnessReady

	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     ws,
		ProcessKiller: &mockKiller{},
		Drivers: map[string]domain.HarnessDriver{
			"agy":   agyDrv,
			"codex": codexDrv,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	parent := createTestSession(t, eng, "agy")

	extStream := domain.Stream{
		ID:               "ext:child-ext-1",
		SessionID:        parent.ID,
		ParentStreamID:   parent.ID + ":root",
		Role:             domain.StreamRoleSubagent,
		Title:            "External Worker",
		Harness:          "codex",
		Status:           domain.StreamStatusRunning,
		StartedAt:        time.Now().UTC(),
		TargetNodeID:     "node-1",
		TargetSessionID:  "child-ext-1",
		HasPendingDialog: true,
	}
	if err := eng.UpsertExternalStream(ctx, extStream); err != nil {
		t.Fatalf("UpsertExternalStream external: %v", err)
	}
	inproc1 := domain.Stream{
		ID:             "inproc-1",
		SessionID:      parent.ID,
		ParentStreamID: parent.ID + ":root",
		Role:           domain.StreamRoleSubagent,
		Title:          "In-process 1",
		Harness:        "agy",
		Status:         domain.StreamStatusRunning,
		StartedAt:      time.Now().UTC(),
	}
	if err := eng.UpsertExternalStream(ctx, inproc1); err != nil {
		t.Fatalf("UpsertExternalStream in-process 1: %v", err)
	}

	// 1. RestartSession on an idle parent (ds == nil) preserves external stream and interrupts in-process stream.
	if err := eng.RestartSession(ctx, parent.ID); err != nil {
		t.Fatalf("RestartSession (idle): %v", err)
	}
	gotExt, err := st.GetSessionStream(ctx, parent.ID, extStream.ID)
	if err != nil {
		t.Fatalf("GetSessionStream ext after idle restart: %v", err)
	}
	if gotExt.Status != domain.StreamStatusRunning || !gotExt.HasPendingDialog || gotExt.FinishedAt != nil {
		t.Fatalf("external stream after idle restart = %+v, want running + hasPendingDialog=true", gotExt)
	}
	gotInproc1, err := st.GetSessionStream(ctx, parent.ID, inproc1.ID)
	if err != nil {
		t.Fatalf("GetSessionStream inproc1 after idle restart: %v", err)
	}
	if gotInproc1.Status != domain.StreamStatusInterrupted {
		t.Fatalf("in-process stream 1 after idle restart = %+v, want interrupted", gotInproc1)
	}

	// 2. Start a live parent driver process (ds != nil), complete the turn so the process
	// stays alive while idle, add another in-process subagent, and call RestartSession.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "parent-run-before-restart",
		SessionID: parent.ID,
		Mode:      domain.InputModeSend,
		Text:      "work",
	}); err != nil {
		t.Fatalf("SubmitInput before restart: %v", err)
	}
	agyMu.Lock()
	dsBeforeRestart := lastAgyDS
	agyMu.Unlock()
	emitTurnCompleted(t, dsBeforeRestart.sink, parent.ID)
	inproc2 := domain.Stream{
		ID:             "inproc-2",
		SessionID:      parent.ID,
		ParentStreamID: parent.ID + ":root",
		Role:           domain.StreamRoleSubagent,
		Title:          "In-process 2",
		Harness:        "agy",
		Status:         domain.StreamStatusRunning,
		StartedAt:      time.Now().UTC(),
	}
	if err := eng.UpsertExternalStream(ctx, inproc2); err != nil {
		t.Fatalf("UpsertExternalStream in-process 2: %v", err)
	}
	if err := eng.RestartSession(ctx, parent.ID); err != nil {
		t.Fatalf("RestartSession (active): %v", err)
	}
	waitCondition(t, 2*time.Second, "in-process stream 2 interrupted on active restart", func() bool {
		s, gErr := st.GetSessionStream(ctx, parent.ID, inproc2.ID)
		return gErr == nil && s.Status == domain.StreamStatusInterrupted
	})
	gotExt, err = st.GetSessionStream(ctx, parent.ID, extStream.ID)
	if err != nil {
		t.Fatalf("GetSessionStream ext after active restart: %v", err)
	}
	if gotExt.Status != domain.StreamStatusRunning || !gotExt.HasPendingDialog || gotExt.FinishedAt != nil {
		t.Fatalf("external stream after active restart = %+v, want running + hasPendingDialog=true", gotExt)
	}

	// 3. HandoffSession from agy -> codex with an active driver process also preserves external stream
	// while still interrupting in-process driver subagents.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "parent-run-before-handoff",
		SessionID: parent.ID,
		Mode:      domain.InputModeSend,
		Text:      "more work",
	}); err != nil {
		t.Fatalf("SubmitInput before handoff: %v", err)
	}
	inproc3 := domain.Stream{
		ID:             "inproc-3",
		SessionID:      parent.ID,
		ParentStreamID: parent.ID + ":root",
		Role:           domain.StreamRoleSubagent,
		Title:          "In-process 3",
		Harness:        "agy",
		Status:         domain.StreamStatusRunning,
		StartedAt:      time.Now().UTC(),
	}
	if err := eng.UpsertExternalStream(ctx, inproc3); err != nil {
		t.Fatalf("UpsertExternalStream in-process 3: %v", err)
	}
	handoffRes, err := eng.HandoffSession(ctx, domain.HandoffSessionCmd{
		SessionID: parent.ID,
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("HandoffSession: %v", err)
	}
	if handoffRes.Session.Harness != "codex" {
		t.Fatalf("handoff harness = %q, want codex", handoffRes.Session.Harness)
	}
	gotInproc3, err := st.GetSessionStream(ctx, parent.ID, inproc3.ID)
	if err != nil {
		t.Fatalf("GetSessionStream inproc3 after handoff: %v", err)
	}
	if gotInproc3.Status != domain.StreamStatusInterrupted {
		t.Fatalf("in-process stream 3 after handoff = %+v, want interrupted", gotInproc3)
	}
	gotExt, err = st.GetSessionStream(ctx, parent.ID, extStream.ID)
	if err != nil {
		t.Fatalf("GetSessionStream ext after handoff: %v", err)
	}
	if gotExt.Status != domain.StreamStatusRunning || !gotExt.HasPendingDialog || gotExt.FinishedAt != nil {
		t.Fatalf("external stream after handoff = %+v, want running + hasPendingDialog=true", gotExt)
	}
}

func TestDriverSinkLinksZavodCreateSessionToolCallToExternalStream(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node-1", "epoch-1")

	var (
		mu       sync.Mutex
		lastSink domain.DriverEventSink
	)
	drv := &mockDriver{
		name: "agy",
		caps: domain.Capabilities{Harness: "agy"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, spawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			if err := spawned(domain.RuntimeLease{
				SessionID:       spec.SessionID,
				LaunchAttemptID: spec.LaunchAttemptID,
				PID:             4100,
				PGID:            4100,
				StartedAt:       time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
			mu.Lock()
			lastSink = sink
			mu.Unlock()
			return newMockDriverSession(4100, "native-"+spec.SessionID, sink), nil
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
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "start-parent",
		SessionID: parent.ID,
		Mode:      domain.InputModeSend,
		Text:      "spawn subagents",
	}); err != nil {
		t.Fatal(err)
	}
	waitCondition(t, 2*time.Second, "driver sink ready", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastSink != nil
	})
	mu.Lock()
	sink := lastSink
	mu.Unlock()

	for _, child := range []struct {
		streamID string
		sessID   string
		toolID   string
		toolName string
		output   string
	}{
		{
			streamID: "ext:child-raw",
			sessID:   "child-raw",
			toolID:   "tc-raw-1",
			toolName: "zavod/zavod_create_session",
			output:   `{"nodeId":"local","streamId":"ext:child-raw","kind":"subagent"}`,
		},
		{
			streamID: "ext:child-mcp",
			sessID:   "child-mcp",
			toolID:   "tc-mcp-2",
			toolName: "mcp__zavod__zavod_create_session",
			output:   `[{"type":"text","text":"{\"nodeId\":\"local\",\"streamId\":\"ext:child-mcp\",\"kind\":\"subagent\"}"}]`,
		},
	} {
		if err := eng.UpsertExternalStream(ctx, domain.Stream{
			ID:               child.streamID,
			SessionID:        parent.ID,
			ParentStreamID:   parent.ID + ":root",
			ParentToolCallID: child.streamID,
			Role:             domain.StreamRoleSubagent,
			Title:            "Worker " + child.sessID,
			Harness:          "codex",
			ModelID:          "gpt-5.4",
			ThinkingLevel:    "high",
			Status:           domain.StreamStatusRunning,
			StartedAt:        time.Now().UTC(),
			TargetNodeID:     "local",
			TargetSessionID:  child.sessID,
		}); err != nil {
			t.Fatalf("UpsertExternalStream(%s): %v", child.streamID, err)
		}

		rawPayload, err := json.Marshal(domain.ToolCallEventPayload{
			Kind:       domain.StreamEventKindToolCall,
			ToolCallID: child.toolID,
			Name:       child.toolName,
			Category:   domain.ToolCallCategoryOther,
			Status:     domain.ToolCallStatusCompleted,
			Output:     child.output,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := sink.OnEvent(ctx, domain.NewStreamEvent{
			StreamID:    "root",
			TurnID:      "turn-1",
			Kind:        domain.StreamEventKindToolCall,
			PayloadJSON: rawPayload,
		}); err != nil {
			t.Fatalf("OnEvent(%s): %v", child.toolID, err)
		}

		gotStream, err := st.GetSessionStream(ctx, parent.ID, child.streamID)
		if err != nil {
			t.Fatalf("GetSessionStream(%s): %v", child.streamID, err)
		}
		if gotStream.ParentToolCallID != child.toolID {
			t.Fatalf("stream %s ParentToolCallID = %q, want %q", child.streamID, gotStream.ParentToolCallID, child.toolID)
		}
	}

	// Verify unknown ext stream ID is not linked.
	unknownPayload, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:       domain.StreamEventKindToolCall,
		ToolCallID: "tc-unknown",
		Name:       "zavod_create_session",
		Category:   domain.ToolCallCategoryOther,
		Status:     domain.ToolCallStatusCompleted,
		Output:     `{"streamId":"ext:does-not-exist"}`,
	})
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID:    "root",
		TurnID:      "turn-1",
		Kind:        domain.StreamEventKindToolCall,
		PayloadJSON: unknownPayload,
	}); err != nil {
		t.Fatal(err)
	}

	snap, err := st.ReadSessionSnapshot(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]domain.ToolCallEventPayload{}
	for _, ev := range snap.Events {
		if ev.Kind != domain.StreamEventKindToolCall {
			continue
		}
		var p domain.ToolCallEventPayload
		if json.Unmarshal(ev.PayloadJSON, &p) == nil {
			found[p.ToolCallID] = p
		}
	}
	if p := found["tc-raw-1"]; p.ChildStreamID != "ext:child-raw" || p.Category != domain.ToolCallCategorySubagent {
		t.Fatalf("tc-raw-1 = %+v, want childStreamId=ext:child-raw category=subagent", p)
	}
	if p := found["tc-mcp-2"]; p.ChildStreamID != "ext:child-mcp" || p.Category != domain.ToolCallCategorySubagent {
		t.Fatalf("tc-mcp-2 = %+v, want childStreamId=ext:child-mcp category=subagent", p)
	}
	if p := found["tc-unknown"]; p.ChildStreamID != "" {
		t.Fatalf("tc-unknown unexpectedly linked: %+v", p)
	}

	// Linking external subagent streams must not leak entries into rt.runningSubagents:
	// once the external children finish and the parent turn completes, the engine must
	// become idle for storage maintenance and allow archiving the parent session.
	doneAt := time.Now().UTC()
	for _, id := range []string{"ext:child-raw", "ext:child-mcp"} {
		stRow, gErr := st.GetSessionStream(ctx, parent.ID, id)
		if gErr != nil {
			t.Fatalf("GetSessionStream(%s): %v", id, gErr)
		}
		stRow.Status = domain.StreamStatusCompleted
		stRow.FinishedAt = &doneAt
		if err := eng.UpsertExternalStream(ctx, stRow); err != nil {
			t.Fatalf("complete external stream %s: %v", id, err)
		}
	}
	emitTurnCompleted(t, sink, parent.ID)
	waitCondition(t, 2*time.Second, "engine idle after external subagents linked and completed", func() bool {
		return eng.IsIdleForStorageMaintenance(ctx)
	})
	archived := true
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: parent.ID,
		Archived:  &archived,
	}); err != nil {
		t.Fatalf("PatchSession archive parent after linked external subagents: %v", err)
	}
}
