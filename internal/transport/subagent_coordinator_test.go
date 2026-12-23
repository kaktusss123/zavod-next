package transport_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

type coordTestDriver struct {
	name string

	mu       sync.Mutex
	sessions map[string]*coordTestDriverSession
	onSend   func(sessionID string, input domain.TurnInput, sink domain.DriverEventSink)
	onSteer  func(sessionID string, input domain.TurnInput) domain.DeliveryOutcome
	stopped  map[string]int
}

func newCoordTestDriver(name string) *coordTestDriver {
	return &coordTestDriver{
		name:     name,
		sessions: make(map[string]*coordTestDriverSession),
		stopped:  make(map[string]int),
	}
}

func (d *coordTestDriver) Name() string { return d.name }

func (d *coordTestDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{
		Harness:          d.name,
		Availability:     domain.HarnessReady,
		SupportsSteer:    true,
		DialogAnswerMode: domain.DialogAckModeWrittenToStdin,
	}, nil
}

func (d *coordTestDriver) Start(
	_ context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	if onSpawned != nil {
		if err := onSpawned(domain.RuntimeLease{
			SessionID:       spec.SessionID,
			LaunchAttemptID: spec.LaunchAttemptID,
			PID:             4101,
			PGID:            4101,
			StartedAt:       time.Now().UTC(),
		}); err != nil {
			return nil, err
		}
	}
	ds := &coordTestDriverSession{driver: d, sessionID: spec.SessionID, sink: sink}
	d.mu.Lock()
	d.sessions[spec.SessionID] = ds
	d.mu.Unlock()
	return ds, nil
}

func (d *coordTestDriver) sinkFor(sessionID string) domain.DriverEventSink {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ds := d.sessions[sessionID]; ds != nil {
		return ds.sink
	}
	return nil
}

func (d *coordTestDriver) stopCount(sessionID string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stopped[sessionID]
}

type coordTestDriverSession struct {
	driver    *coordTestDriver
	sessionID string
	sink      domain.DriverEventSink
}

func (s *coordTestDriverSession) PID() int                { return 4101 }
func (s *coordTestDriverSession) PGID() int               { return 4101 }
func (s *coordTestDriverSession) NativeSessionID() string { return "native-" + s.sessionID }

func (s *coordTestDriverSession) SendInput(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	s.driver.mu.Lock()
	fn := s.driver.onSend
	s.driver.mu.Unlock()
	if fn != nil {
		go fn(s.sessionID, input, s.sink)
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *coordTestDriverSession) Steer(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	s.driver.mu.Lock()
	fn := s.driver.onSteer
	s.driver.mu.Unlock()
	if fn != nil {
		return fn(s.sessionID, input)
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *coordTestDriverSession) RespondDialog(_ context.Context, _ string, _ []byte, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *coordTestDriverSession) StopTurn(context.Context) error {
	s.driver.mu.Lock()
	s.driver.stopped[s.sessionID]++
	s.driver.mu.Unlock()
	return nil
}

func (s *coordTestDriverSession) Close(context.Context) error {
	s.driver.mu.Lock()
	s.driver.stopped[s.sessionID]++
	s.driver.mu.Unlock()
	return nil
}

func newCoordNode(t *testing.T, nodeID, name string, role domain.NodeRole, drv *coordTestDriver) (*store.Store, *engine.Engine) {
	t.Helper()
	st, err := store.OpenSeeded(context.Background(), filepath.Join(t.TempDir(), nodeID+".db"), store.WithNodeID(nodeID))
	if err != nil {
		t.Fatalf("open store %s: %v", nodeID, err)
	}
	eng, err := engine.New(engine.Config{
		Store:    st,
		NodeName: name,
		NodeRole: role,
		Drivers:  map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("new engine %s: %v", nodeID, err)
	}
	if err := eng.Start(context.Background()); err != nil {
		_ = st.Close()
		t.Fatalf("start engine %s: %v", nodeID, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	})
	return st, eng
}

func emitCoordAssistantAndComplete(t *testing.T, sink domain.DriverEventSink, sessionID, turnID, text string) {
	t.Helper()
	msgRaw, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "assistant",
		Text: text,
	})
	if err := sink.OnEvent(context.Background(), domain.NewStreamEvent{
		StreamID: sessionID + ":root", TurnID: turnID, Kind: domain.StreamEventKindMessage, PayloadJSON: msgRaw, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("OnEvent assistant: %v", err)
	}
	turnRaw, _ := json.Marshal(domain.TurnEventPayload{
		Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
	})
	if err := sink.OnEvent(context.Background(), domain.NewStreamEvent{
		StreamID: sessionID + ":root", TurnID: turnID, Kind: domain.StreamEventKindTurn, PayloadJSON: turnRaw, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("OnEvent turn complete: %v", err)
	}
}

func waitCoord(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", desc)
}

func TestSubagentCoordinatorLocalPendingDialogWakeSteerCascadeAndRewatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	drv := newCoordTestDriver("codex")
	var (
		mu             sync.Mutex
		receivedInputs = map[string][]domain.TurnInput{}
	)
	drv.onSend = func(sessionID string, input domain.TurnInput, _ domain.DriverEventSink) {
		mu.Lock()
		receivedInputs[sessionID] = append(receivedInputs[sessionID], input)
		mu.Unlock()
	}

	st, eng := newCoordNode(t, "local-node", "Local", domain.NodeRoleLocal, drv)
	srv, err := transport.NewServer(transport.Config{
		Engine:    eng,
		AuthStore: st,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	if err := srv.StartSubagents(ctx); err != nil {
		t.Fatal(err)
	}

	parentRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "parent-create",
		Title:     "Parent Session",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	parentID := parentRes.Session.ID

	// 1. Spawn local subagent -> open dialog -> parent stream mirrors has_pending_dialog -> resolve -> complete -> idle parent gets direct wake.
	child1Res, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:       "child1-create",
		Title:           "Analyzer Subagent",
		TitleManual:     true,
		Kind:            domain.SessionKindSubagent,
		ParentNodeID:    "local-node",
		ParentSessionID: parentID,
		SubagentDepth:   1,
		Harness:         "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	child1ID := child1Res.Session.ID
	stream1ID, err := srv.Subagents.RegisterExternalSubagent(ctx, domain.ExternalSubagentSpec{
		ParentSessionID:  parentID,
		TargetNodeID:     "local-node",
		TargetSessionID:  child1ID,
		Title:            "Analyzer Subagent",
		Harness:          "codex",
		ParentToolCallID: "tc-sub-1",
		HasInitialPrompt: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "child1-send-1",
		SessionID: child1ID,
		Mode:      domain.InputModeSend,
		Text:      "audit auth",
	}); err != nil {
		t.Fatal(err)
	}

	waitCoord(t, 2*time.Second, "child1 turn started", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[child1ID]) == 1
	})
	mu.Lock()
	child1Turn1 := receivedInputs[child1ID][0].TurnID
	mu.Unlock()
	child1Sink := drv.sinkFor(child1ID)

	// Child opens a pending approval dialog via DriverEventSink.OnDialogOpen.
	if err := child1Sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID:   "dlg-1",
		SessionID:   child1ID,
		StreamID:    child1ID + ":root",
		Kind:        "approval",
		State:       domain.DialogStatePending,
		PayloadJSON: json.RawMessage(`{"title":"Run test"}`),
		CreatedAt:   time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	waitCoord(t, 2*time.Second, "parent stream sets hasPendingDialog=true", func() bool {
		s, err := st.GetSessionStream(ctx, parentID, stream1ID)
		return err == nil && s.Status == domain.StreamStatusRunning && s.HasPendingDialog
	})

	// Answer the dialog -> parent stream clears hasPendingDialog while staying running.
	if _, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID:  "ans-dlg-1",
		SessionID:  child1ID,
		RequestID:  "dlg-1",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	}); err != nil {
		t.Fatal(err)
	}
	waitCoord(t, 2*time.Second, "parent stream clears hasPendingDialog", func() bool {
		s, err := st.GetSessionStream(ctx, parentID, stream1ID)
		return err == nil && s.Status == domain.StreamStatusRunning && !s.HasPendingDialog
	})

	// Complete child1 turn -> parent stream becomes completed and idle parent receives direct subagent_wake!
	emitCoordAssistantAndComplete(t, child1Sink, child1ID, child1Turn1, "Found zero critical auth bugs.")
	waitCoord(t, 2*time.Second, "parent stream completed", func() bool {
		s, err := st.GetSessionStream(ctx, parentID, stream1ID)
		return err == nil && s.Status == domain.StreamStatusCompleted && s.FinishedAt != nil && s.WakeDeliveredTurnID == child1Turn1
	})
	waitCoord(t, 2*time.Second, "idle parent received direct wake", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[parentID]) == 1 && strings.Contains(receivedInputs[parentID][0].Text, "Found zero critical auth bugs.")
	})

	// 2. Parent is now BUSY (its turn from wake #1 hasn't completed yet).
	// Both workers should steer this turn, leaving the user's next turn untouched.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "user-next", SessionID: parentID, Mode: domain.InputModeQueue, Text: "next task",
	}); err != nil {
		t.Fatal(err)
	}
	var steers []domain.TurnInput
	drv.mu.Lock()
	drv.onSteer = func(id string, input domain.TurnInput) domain.DeliveryOutcome {
		if id == parentID {
			mu.Lock()
			steers = append(steers, input)
			mu.Unlock()
		}
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}
	drv.mu.Unlock()
	child2Res, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "child2-create", Title: "Worker A", TitleManual: true,
		Kind: domain.SessionKindSubagent, ParentNodeID: "local-node", ParentSessionID: parentID, SubagentDepth: 1, Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	child3Res, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "child3-create", Title: "Worker B", TitleManual: true,
		Kind: domain.SessionKindSubagent, ParentNodeID: "local-node", ParentSessionID: parentID, SubagentDepth: 1, Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Subagents.RegisterExternalSubagent(ctx, domain.ExternalSubagentSpec{
		ParentSessionID: parentID, TargetNodeID: "local-node", TargetSessionID: child2Res.Session.ID,
		Title: "Worker A", Harness: "codex", HasInitialPrompt: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Subagents.RegisterExternalSubagent(ctx, domain.ExternalSubagentSpec{
		ParentSessionID: parentID, TargetNodeID: "local-node", TargetSessionID: child3Res.Session.ID,
		Title: "Worker B", Harness: "codex", HasInitialPrompt: true,
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{child2Res.Session.ID, child3Res.Session.ID} {
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "send-" + id, SessionID: id, Mode: domain.InputModeSend, Text: "go",
		}); err != nil {
			t.Fatal(err)
		}
	}
	waitCoord(t, 2*time.Second, "child2 & child3 started", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[child2Res.Session.ID]) == 1 && len(receivedInputs[child3Res.Session.ID]) == 1
	})
	mu.Lock()
	c2Turn := receivedInputs[child2Res.Session.ID][0].TurnID
	c3Turn := receivedInputs[child3Res.Session.ID][0].TurnID
	mu.Unlock()
	emitCoordAssistantAndComplete(t, drv.sinkFor(child2Res.Session.ID), child2Res.Session.ID, c2Turn, "Worker A done.")
	emitCoordAssistantAndComplete(t, drv.sinkFor(child3Res.Session.ID), child3Res.Session.ID, c3Turn, "Worker B done.")
	waitCoord(t, 2*time.Second, "both workers steered the active parent", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(steers) == 2
	})
	mu.Lock()
	parentTurn1 := receivedInputs[parentID][0].TurnID
	first, second := steers[0], steers[1]
	mu.Unlock()
	summaries := first.Text + "\n" + second.Text
	if first.TurnID != parentTurn1 || second.TurnID != parentTurn1 ||
		strings.Count(summaries, "Worker A done.") != 1 || strings.Count(summaries, "Worker B done.") != 1 {
		t.Fatalf("unexpected steers for turn %s: %+v, %+v", parentTurn1, first, second)
	}
	waitCoord(t, 2*time.Second, "only user input left in queue", func() bool {
		snap, err := st.ReadSessionSnapshot(ctx, parentID)
		return err == nil && len(snap.Queue) == 1 && snap.Queue[0].Text == "next task"
	})

	emitCoordAssistantAndComplete(t, drv.sinkFor(parentID), parentID, parentTurn1, "Parent ack 1.")
	waitCoord(t, 2*time.Second, "queued user message dispatched to parent", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[parentID]) == 2 && receivedInputs[parentID][1].Text == "next task"
	})
	mu.Lock()
	parentTurn2 := receivedInputs[parentID][1].TurnID
	mu.Unlock()
	emitCoordAssistantAndComplete(t, drv.sinkFor(parentID), parentID, parentTurn2, "Parent ack 2.")
	waitCoord(t, 2*time.Second, "parent idle", func() bool {
		s, err := st.GetSession(ctx, parentID)
		return err == nil && s.Status == domain.SessionStatusIdle
	})

	// 3. Follow-up RewatchSubagent on child1 -> does NOT re-wake on child1Turn1, wakes on child1Turn2!
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "child1-send-2", SessionID: child1ID, Mode: domain.InputModeSend, Text: "follow-up check",
	}); err != nil {
		t.Fatal(err)
	}
	rewatched, err := srv.Subagents.RewatchSubagent(ctx, parentID, "local-node", child1ID)
	if err != nil || !rewatched {
		t.Fatalf("RewatchSubagent = (%v, %v), want (true, nil)", rewatched, err)
	}
	waitCoord(t, 2*time.Second, "child1 turn 2 started", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[child1ID]) == 2
	})
	mu.Lock()
	child1Turn2 := receivedInputs[child1ID][1].TurnID
	mu.Unlock()
	emitCoordAssistantAndComplete(t, drv.sinkFor(child1ID), child1ID, child1Turn2, "Follow-up confirmed clean.")
	waitCoord(t, 2*time.Second, "parent woken for child1 follow-up turn", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[parentID]) == 3 && strings.Contains(receivedInputs[parentID][2].Text, "Follow-up confirmed clean.")
	})

	// 4. Parent StopSession cascades stop to active running subagent and marks its stream interrupted without waking parent.
	child4Res, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "child4-create", Title: "Long Worker", TitleManual: true,
		Kind: domain.SessionKindSubagent, ParentNodeID: "local-node", ParentSessionID: parentID, SubagentDepth: 1, Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	stream4ID, err := srv.Subagents.RegisterExternalSubagent(ctx, domain.ExternalSubagentSpec{
		ParentSessionID: parentID, TargetNodeID: "local-node", TargetSessionID: child4Res.Session.ID,
		Title: "Long Worker", Harness: "codex", HasInitialPrompt: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "child4-send", SessionID: child4Res.Session.ID, Mode: domain.InputModeSend, Text: "long task",
	}); err != nil {
		t.Fatal(err)
	}
	waitCoord(t, 2*time.Second, "child4 started", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[child4Res.Session.ID]) == 1
	})

	if err := eng.StopSession(ctx, parentID); err != nil {
		t.Fatalf("StopSession parent: %v", err)
	}
	waitCoord(t, 3*time.Second, "child4 stopped and parent stream interrupted", func() bool {
		s, err := st.GetSessionStream(ctx, parentID, stream4ID)
		return err == nil && s.Status == domain.StreamStatusInterrupted && !s.HasPendingDialog && drv.stopCount(child4Res.Session.ID) > 0
	})
}

func TestSubagentCoordinatorStartupRecoveryIdempotency(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	drv := newCoordTestDriver("codex")
	var parentWakes atomic.Int32
	drv.onSend = func(sessionID string, _ domain.TurnInput, _ domain.DriverEventSink) {
		if sessionID != "" {
			parentWakes.Add(1)
		}
	}
	st, eng := newCoordNode(t, "local-rec", "Local", domain.NodeRoleLocal, drv)

	parentRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "rec-p", Title: "Parent", Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	childRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "rec-c", Title: "Child", TitleManual: true,
		Kind: domain.SessionKindSubagent, ParentNodeID: "local-rec", ParentSessionID: parentRes.Session.ID, SubagentDepth: 1, Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Persist child's already-completed turn + assistant output while coordinator is NOT running.
	msgRaw, _ := json.Marshal(domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Recovered result."})
	turnRaw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	if _, err := st.AppendEvents(ctx, childRes.Session.ID, []domain.NewStreamEvent{
		{StreamID: childRes.Session.ID + ":root", TurnID: "rec-turn-1", Kind: domain.StreamEventKindMessage, PayloadJSON: msgRaw},
		{StreamID: childRes.Session.ID + ":root", TurnID: "rec-turn-1", Kind: domain.StreamEventKindTurn, PayloadJSON: turnRaw},
	}); err != nil {
		t.Fatal(err)
	}
	// Persist a running external stream in parent pointing to child (simulating hub crash before wake).
	if err := eng.UpsertExternalStream(ctx, domain.Stream{
		ID:              "ext:" + childRes.Session.ID,
		SessionID:       parentRes.Session.ID,
		ParentStreamID:  parentRes.Session.ID + ":root",
		Role:            domain.StreamRoleSubagent,
		Title:           "Child",
		Harness:         "codex",
		Status:          domain.StreamStatusRunning,
		StartedAt:       time.Now().UTC(),
		TargetNodeID:    "local-rec",
		TargetSessionID: childRes.Session.ID,
	}); err != nil {
		t.Fatal(err)
	}

	srv, err := transport.NewServer(transport.Config{Engine: eng, AuthStore: st})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	if err := srv.StartSubagents(ctx); err != nil {
		t.Fatal(err)
	}
	waitCoord(t, 2*time.Second, "startup recovery completes stream and delivers wake once", func() bool {
		s, err := st.GetSessionStream(ctx, parentRes.Session.ID, "ext:"+childRes.Session.ID)
		return err == nil && s.Status == domain.StreamStatusCompleted && s.WakeDeliveredTurnID == "rec-turn-1" && parentWakes.Load() == 1
	})

	// Second recovery attempt with same wake token must not double-wake.
	if err := srv.StartSubagents(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if got := parentWakes.Load(); got != 1 {
		t.Fatalf("parentWakes after second StartSubagents = %d, want 1", got)
	}
}

func TestSubagentCoordinatorCrossNodeReconnectAndCascade(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	hubDrv := newCoordTestDriver("codex")
	peerDrv := newCoordTestDriver("codex")

	var (
		mu         sync.Mutex
		hubInputs  = map[string][]domain.TurnInput{}
		peerInputs = map[string][]domain.TurnInput{}
	)
	hubDrv.onSend = func(sessionID string, input domain.TurnInput, _ domain.DriverEventSink) {
		mu.Lock()
		hubInputs[sessionID] = append(hubInputs[sessionID], input)
		mu.Unlock()
	}
	peerDrv.onSend = func(sessionID string, input domain.TurnInput, _ domain.DriverEventSink) {
		mu.Lock()
		peerInputs[sessionID] = append(peerInputs[sessionID], input)
		mu.Unlock()
	}

	hubStore, hubEng := newCoordNode(t, "hub-node", "Hub", domain.NodeRoleHub, hubDrv)
	_, peerEng := newCoordNode(t, "remote-node", "Remote", domain.NodeRoleNode, peerDrv)

	hubSrv, err := transport.NewServer(transport.Config{Engine: hubEng, AuthStore: hubStore})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hubSrv.Close() })
	if err := hubSrv.StartSubagents(ctx); err != nil {
		t.Fatal(err)
	}

	hubHTTP := httptest.NewServer(hubSrv)
	t.Cleanup(hubHTTP.Close)

	cred := pairNodeViaHTTP(t, hubHTTP.URL, "remote-node", "Remote")
	peerClient, err := peer.NewClient(peer.ClientConfig{
		HubURL:      hubHTTP.URL,
		Credential:  cred,
		Engine:      peerEng,
		BaseBackoff: 25 * time.Millisecond,
		MaxBackoff:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	peerCtx, cancelPeer := context.WithCancel(ctx)
	peerDone := make(chan struct{})
	go func() { defer close(peerDone); _ = peerClient.Run(peerCtx) }()
	t.Cleanup(func() { cancelPeer(); <-peerDone })
	if err := peerClient.WaitConnected(ctx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}

	parentRes, err := hubEng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cross-parent", Title: "Hub Parent", Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	parentID := parentRes.Session.ID

	// 1. Spawn subagent on remote-node, drop peer tunnel mid-turn, complete on peer while offline, reconnect -> reconcile & idempotent wake!
	remoteSub, err := hubSrv.NodeRouter.CreateSession(ctx, "remote-node", domain.CreateSessionCmd{
		CommandID:       "cross-sub-1",
		Title:           "Remote Worker",
		TitleManual:     true,
		Kind:            domain.SessionKindSubagent,
		ParentNodeID:    "hub-node",
		ParentSessionID: parentID,
		SubagentDepth:   1,
		Harness:         "codex",
	})
	if err != nil {
		t.Fatalf("remote CreateSession subagent: %v", err)
	}
	streamID, err := hubSrv.Subagents.RegisterExternalSubagent(ctx, domain.ExternalSubagentSpec{
		ParentSessionID: parentID, TargetNodeID: "remote-node", TargetSessionID: remoteSub.Session.ID,
		Title: "Remote Worker", Harness: "codex", HasInitialPrompt: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hubSrv.NodeRouter.SubmitInput(ctx, "remote-node", domain.SubmitInputCmd{
		CommandID: "cross-sub-1-send", SessionID: remoteSub.Session.ID, Mode: domain.InputModeSend, Text: "remote work",
	}); err != nil {
		t.Fatal(err)
	}
	waitCoord(t, 3*time.Second, "remote subagent turn started", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(peerInputs[remoteSub.Session.ID]) == 1
	})

	// Drop the peer tunnel while the subagent is still running.
	peerClient.DropConnection()
	time.Sleep(60 * time.Millisecond)

	// Verify stream was NOT prematurely failed during disconnect.
	midStream, err := hubStore.GetSessionStream(ctx, parentID, streamID)
	if err != nil || midStream.Status != domain.StreamStatusRunning {
		t.Fatalf("stream during disconnect = %+v (%v), want running", midStream, err)
	}

	// Finish the remote subagent's turn while tunnel is reconnecting/offline.
	mu.Lock()
	remoteTurnID := peerInputs[remoteSub.Session.ID][0].TurnID
	mu.Unlock()
	emitCoordAssistantAndComplete(t, peerDrv.sinkFor(remoteSub.Session.ID), remoteSub.Session.ID, remoteTurnID, "Remote result survived disconnect.")

	// Wait for reconnect + reconciliation + direct wake on hub parent!
	waitCoord(t, 5*time.Second, "remote subagent reconciled on reconnect and woke hub parent", func() bool {
		s, err := hubStore.GetSessionStream(ctx, parentID, streamID)
		if err != nil || s.Status != domain.StreamStatusCompleted || s.WakeDeliveredTurnID != remoteTurnID {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		return len(hubInputs[parentID]) == 1 && strings.Contains(hubInputs[parentID][0].Text, "Remote result survived disconnect.")
	})

	// 2. Parent StopSession on hub cascades stop to a running remote subagent on remote-node.
	remoteSub2, err := hubSrv.NodeRouter.CreateSession(ctx, "remote-node", domain.CreateSessionCmd{
		CommandID:       "cross-sub-2",
		Title:           "Remote Long Worker",
		TitleManual:     true,
		Kind:            domain.SessionKindSubagent,
		ParentNodeID:    "hub-node",
		ParentSessionID: parentID,
		SubagentDepth:   1,
		Harness:         "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	stream2ID, err := hubSrv.Subagents.RegisterExternalSubagent(ctx, domain.ExternalSubagentSpec{
		ParentSessionID: parentID, TargetNodeID: "remote-node", TargetSessionID: remoteSub2.Session.ID,
		Title: "Remote Long Worker", Harness: "codex", HasInitialPrompt: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hubSrv.NodeRouter.SubmitInput(ctx, "remote-node", domain.SubmitInputCmd{
		CommandID: "cross-sub-2-send", SessionID: remoteSub2.Session.ID, Mode: domain.InputModeSend, Text: "hold",
	}); err != nil {
		t.Fatal(err)
	}
	waitCoord(t, 3*time.Second, "remote subagent 2 started", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(peerInputs[remoteSub2.Session.ID]) == 1
	})

	if err := hubEng.StopSession(ctx, parentID); err != nil {
		t.Fatal(err)
	}
	waitCoord(t, 5*time.Second, "hub StopSession cascaded to remote subagent 2", func() bool {
		s, err := hubStore.GetSessionStream(ctx, parentID, stream2ID)
		return err == nil && s.Status == domain.StreamStatusInterrupted && peerDrv.stopCount(remoteSub2.Session.ID) > 0
	})
}

func TestSubagentCoordinatorIgnoresDeliveryTurnEventsInSnapshotAndLiveStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	drv := newCoordTestDriver("codex")
	var (
		mu             sync.Mutex
		receivedInputs = map[string][]domain.TurnInput{}
	)
	drv.onSend = func(sessionID string, input domain.TurnInput, _ domain.DriverEventSink) {
		mu.Lock()
		receivedInputs[sessionID] = append(receivedInputs[sessionID], input)
		mu.Unlock()
	}

	st, eng := newCoordNode(t, "local-deliv", "Local", domain.NodeRoleLocal, drv)

	parentRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "deliv-parent", Title: "Parent", Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	parentID := parentRes.Session.ID

	// 1. Snapshot/resync case: a fast turn completes BEFORE FinishDelivery(DeliveryStateDelivered)
	// commits its trailing TurnStatusStarted delivery turn event (and delivery evidence event).
	// The watcher must ignore delivery turn events and still wake the parent.
	fastChild, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "deliv-fast-child", Title: "Fast Child", TitleManual: true,
		Kind: domain.SessionKindSubagent, ParentNodeID: "local-deliv", ParentSessionID: parentID, SubagentDepth: 1, Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	fastLease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "fast-cmd-1",
		SessionID: fastChild.Session.ID,
		StreamID:  fastChild.Session.ID + ":root",
		TurnID:    "fast-turn-1",
		AttemptID: "att-fast-1",
		Mode:      domain.InputModeSend,
		Text:      "fast task",
	})
	if err != nil {
		t.Fatal(err)
	}
	fastMsgRaw, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Fast turn completed cleanly.",
	})
	nextMsgRaw, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Next turn in progress.",
	})
	fastDoneRaw, _ := json.Marshal(domain.TurnEventPayload{
		Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
	})
	fastEvidenceRaw, _ := json.Marshal(domain.TurnEventPayload{
		Kind:              domain.StreamEventKindTurn,
		Status:            domain.TurnStatusStarted,
		DeliveryAttemptID: fastLease.Attempt.AttemptID,
		DeliveryEvidence:  domain.DeliveryEvidenceRegistered,
	})
	if _, err := st.AppendEvents(ctx, fastChild.Session.ID, []domain.NewStreamEvent{
		{StreamID: fastChild.Session.ID + ":root", TurnID: "fast-turn-1", Kind: domain.StreamEventKindMessage, PayloadJSON: fastMsgRaw},
		{StreamID: fastChild.Session.ID + ":root", TurnID: "fast-turn-1", Kind: domain.StreamEventKindTurn, PayloadJSON: fastDoneRaw},
		{StreamID: fastChild.Session.ID + ":root", TurnID: "fast-turn-1", Kind: domain.StreamEventKindTurn, PayloadJSON: fastEvidenceRaw},
		// A newer reply must not replace the completed turn's summary.
		{StreamID: fastChild.Session.ID + ":root", TurnID: "fast-turn-2", Kind: domain.StreamEventKindMessage, PayloadJSON: nextMsgRaw},
	}); err != nil {
		t.Fatal(err)
	}
	// FinishDelivery commits a trailing StreamEventKindTurn with Status=TurnStatusStarted and DeliveryState=delivered.
	if _, err := st.FinishDelivery(ctx, fastLease.Attempt.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	fastStreamID := "ext:" + fastChild.Session.ID
	if err := eng.UpsertExternalStream(ctx, domain.Stream{
		ID:              fastStreamID,
		SessionID:       parentID,
		ParentStreamID:  parentID + ":root",
		Role:            domain.StreamRoleSubagent,
		Title:           "Fast Child",
		Harness:         "codex",
		Status:          domain.StreamStatusRunning,
		StartedAt:       time.Now().UTC(),
		TargetNodeID:    "local-deliv",
		TargetSessionID: fastChild.Session.ID,
	}); err != nil {
		t.Fatal(err)
	}

	srv, err := transport.NewServer(transport.Config{Engine: eng, AuthStore: st})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	if err := srv.StartSubagents(ctx); err != nil {
		t.Fatal(err)
	}

	waitCoord(t, 2*time.Second, "fast turn snapshot ignores trailing delivery turn events and wakes parent", func() bool {
		s, gErr := st.GetSessionStream(ctx, parentID, fastStreamID)
		if gErr != nil || s.Status != domain.StreamStatusCompleted || s.WakeDeliveredTurnID != "fast-turn-1" {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[parentID]) == 1 && strings.Contains(receivedInputs[parentID][0].Text, "Fast turn completed cleanly.")
	})

	// Finish parent's wake turn so parent returns idle for the next check.
	mu.Lock()
	parentTurn1 := receivedInputs[parentID][0].TurnID
	mu.Unlock()
	emitCoordAssistantAndComplete(t, drv.sinkFor(parentID), parentID, parentTurn1, "Parent ack.")
	waitCoord(t, 2*time.Second, "parent returned idle", func() bool {
		s, gErr := st.GetSession(ctx, parentID)
		return gErr == nil && s.Status == domain.SessionStatusIdle
	})

	// 2. Live event case: a DeliveryStateNotSent (Status: TurnStatusFailed) turn event arriving mid-turn
	// must be ignored so the watcher waits for the real terminal turn event.
	liveChild, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "deliv-live-child", Title: "Live Child", TitleManual: true,
		Kind: domain.SessionKindSubagent, ParentNodeID: "local-deliv", ParentSessionID: parentID, SubagentDepth: 1, Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	liveStreamID, err := srv.Subagents.RegisterExternalSubagent(ctx, domain.ExternalSubagentSpec{
		ParentSessionID: parentID, TargetNodeID: "local-deliv", TargetSessionID: liveChild.Session.ID,
		Title: "Live Child", Harness: "codex", HasInitialPrompt: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "deliv-live-send", SessionID: liveChild.Session.ID, Mode: domain.InputModeSend, Text: "long analysis",
	}); err != nil {
		t.Fatal(err)
	}
	waitCoord(t, 2*time.Second, "live child turn started", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[liveChild.Session.ID]) == 1
	})
	mu.Lock()
	liveTurnID := receivedInputs[liveChild.Session.ID][0].TurnID
	mu.Unlock()
	liveSink := drv.sinkFor(liveChild.Session.ID)

	drv.mu.Lock()
	drv.onSteer = func(_ string, _ domain.TurnInput) domain.DeliveryOutcome {
		return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "guard_rejected"}
	}
	drv.mu.Unlock()
	steerRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "deliv-live-steer-not-sent",
		SessionID: liveChild.Session.ID,
		Mode:      domain.InputModeSteer,
		Text:      "rejected steer",
	})
	if err != nil {
		t.Fatalf("SubmitInput steer not_sent: %v", err)
	}
	if steerRes.DeliveryState != domain.DeliveryStateNotSent {
		t.Fatalf("steer deliveryState = %q, want %q", steerRes.DeliveryState, domain.DeliveryStateNotSent)
	}

	time.Sleep(100 * time.Millisecond)
	midStream, err := st.GetSessionStream(ctx, parentID, liveStreamID)
	if err != nil {
		t.Fatal(err)
	}
	if midStream.Status != domain.StreamStatusRunning {
		t.Fatalf("stream status after mid-turn not_sent delivery event = %q, want running", midStream.Status)
	}
	mu.Lock()
	prematureWakes := len(receivedInputs[parentID])
	mu.Unlock()
	if prematureWakes != 1 {
		t.Fatalf("parent received premature wake on not_sent delivery event (count=%d, want 1)", prematureWakes)
	}

	emitCoordAssistantAndComplete(t, liveSink, liveChild.Session.ID, liveTurnID, "Real live completion.")
	waitCoord(t, 2*time.Second, "live child completes and wakes parent on real terminal turn", func() bool {
		s, gErr := st.GetSessionStream(ctx, parentID, liveStreamID)
		if gErr != nil || s.Status != domain.StreamStatusCompleted || s.WakeDeliveredTurnID != liveTurnID {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[parentID]) == 2 && strings.Contains(receivedInputs[parentID][1].Text, "Real live completion.")
	})
}

func TestSubagentCoordinatorIdleParentStopUsesDBFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	drv := newCoordTestDriver("codex")
	var (
		mu             sync.Mutex
		receivedInputs = map[string][]domain.TurnInput{}
	)
	drv.onSend = func(sessionID string, input domain.TurnInput, _ domain.DriverEventSink) {
		mu.Lock()
		receivedInputs[sessionID] = append(receivedInputs[sessionID], input)
		mu.Unlock()
	}

	st, eng := newCoordNode(t, "local-fallback", "Local", domain.NodeRoleLocal, drv)
	srv, err := transport.NewServer(transport.Config{Engine: eng, AuthStore: st})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	// Parent remains idle with no driver process (ds == nil).
	parentRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "fb-parent", Title: "Idle Parent", Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	parentID := parentRes.Session.ID

	childRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "fb-child", Title: "Running Child", TitleManual: true,
		Kind: domain.SessionKindSubagent, ParentNodeID: "local-fallback", ParentSessionID: parentID, SubagentDepth: 1, Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	childID := childRes.Session.ID
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "fb-child-send", SessionID: childID, Mode: domain.InputModeSend, Text: "hold open",
	}); err != nil {
		t.Fatal(err)
	}
	waitCoord(t, 2*time.Second, "fallback child running", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[childID]) == 1
	})

	// Persist the running external stream directly without registering an in-memory watcher on srv.Subagents.
	streamID := "ext:" + childID
	if err := eng.UpsertExternalStream(ctx, domain.Stream{
		ID:               streamID,
		SessionID:        parentID,
		ParentStreamID:   parentID + ":root",
		Role:             domain.StreamRoleSubagent,
		Title:            "Running Child",
		Harness:          "codex",
		Status:           domain.StreamStatusRunning,
		StartedAt:        time.Now().UTC(),
		TargetNodeID:     "local-fallback",
		TargetSessionID:  childID,
		HasPendingDialog: true,
	}); err != nil {
		t.Fatal(err)
	}

	if err := eng.StopSession(ctx, parentID); err != nil {
		t.Fatalf("StopSession idle parent: %v", err)
	}

	waitCoord(t, 3*time.Second, "idle parent StopSession stops child via DB fallback and interrupts stream", func() bool {
		s, gErr := st.GetSessionStream(ctx, parentID, streamID)
		return gErr == nil &&
			s.Status == domain.StreamStatusInterrupted &&
			!s.HasPendingDialog &&
			s.FinishedAt != nil &&
			drv.stopCount(childID) > 0
	})
}

type faultySubagentHost struct {
	domain.SubagentHostService

	mu             sync.Mutex
	failDeliverErr error
	holdDelivery   <-chan struct{}
	deliverCalls   int
	alreadyCount   int
}

func (h *faultySubagentHost) DeliverSubagentWake(ctx context.Context, req domain.SubagentWakeRequest) (domain.SubagentWakeResult, error) {
	h.mu.Lock()
	h.deliverCalls++
	err := h.failDeliverErr
	h.mu.Unlock()
	if err != nil {
		return domain.SubagentWakeResult{}, err
	}
	if h.holdDelivery != nil {
		select {
		case <-h.holdDelivery:
		case <-ctx.Done():
			return domain.SubagentWakeResult{}, ctx.Err()
		}
	}
	res, dErr := h.SubagentHostService.DeliverSubagentWake(ctx, req)
	if dErr == nil && res.AlreadyDelivered {
		h.mu.Lock()
		h.alreadyCount++
		h.mu.Unlock()
	}
	return res, dErr
}

func (h *faultySubagentHost) stats() (calls int, already int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.deliverCalls, h.alreadyCount
}

func TestSubagentCoordinatorWakeDurabilityAndAlreadyDeliveredFinalization(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	drv := newCoordTestDriver("codex")
	var parentWakes atomic.Int32
	drv.onSend = func(sessionID string, _ domain.TurnInput, _ domain.DriverEventSink) {
		if sessionID != "" {
			parentWakes.Add(1)
		}
	}

	st, eng := newCoordNode(t, "local-dur", "Local", domain.NodeRoleLocal, drv)
	router := transport.NewNodeRouter(eng, nil)

	parentRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "dur-parent", Title: "Parent", Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	childRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "dur-child", Title: "Child", TitleManual: true,
		Kind: domain.SessionKindSubagent, ParentNodeID: "local-dur", ParentSessionID: parentRes.Session.ID, SubagentDepth: 1, Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	msgRaw, _ := json.Marshal(domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Durable output."})
	turnRaw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	if _, err := st.AppendEvents(ctx, childRes.Session.ID, []domain.NewStreamEvent{
		{StreamID: childRes.Session.ID + ":root", TurnID: "dur-turn-1", Kind: domain.StreamEventKindMessage, PayloadJSON: msgRaw},
		{StreamID: childRes.Session.ID + ":root", TurnID: "dur-turn-1", Kind: domain.StreamEventKindTurn, PayloadJSON: turnRaw},
	}); err != nil {
		t.Fatal(err)
	}
	streamID := "ext:" + childRes.Session.ID
	baseStream := domain.Stream{
		ID:              streamID,
		SessionID:       parentRes.Session.ID,
		ParentStreamID:  parentRes.Session.ID + ":root",
		Role:            domain.StreamRoleSubagent,
		Title:           "Child",
		Harness:         "codex",
		Status:          domain.StreamStatusRunning,
		StartedAt:       time.Now().UTC(),
		TargetNodeID:    "local-dur",
		TargetSessionID: childRes.Session.ID,
	}
	if err := eng.UpsertExternalStream(ctx, baseStream); err != nil {
		t.Fatal(err)
	}

	// 1. First attempt fails DeliverSubagentWake with ErrLaunchSuperseded:
	// parent stream must remain running (NOT marked terminal) and zero wakes delivered.
	faultHost := &faultySubagentHost{
		SubagentHostService: eng,
		failDeliverErr:      domain.ErrLaunchSuperseded,
	}
	coord1 := transport.NewSubagentCoordinator(faultHost, router, nil, nil)
	if err := coord1.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitCoord(t, 2*time.Second, "first wake attempt failed", func() bool {
		calls, _ := faultHost.stats()
		return calls >= 1
	})
	if err := coord1.Close(); err != nil {
		t.Fatal(err)
	}
	afterFail, err := st.GetSessionStream(ctx, parentRes.Session.ID, streamID)
	if err != nil {
		t.Fatal(err)
	}
	if afterFail.Status != domain.StreamStatusRunning || afterFail.FinishedAt != nil || afterFail.WakeDeliveredTurnID != "" {
		t.Fatalf("stream after failed wake = %+v, want still running with empty WakeDeliveredTurnID", afterFail)
	}
	if got := parentWakes.Load(); got != 0 {
		t.Fatalf("parentWakes after failed wake = %d, want 0", got)
	}

	// 2. Subsequent recovery succeeds once and transitions stream to completed.
	faultHost.mu.Lock()
	faultHost.failDeliverErr = nil
	faultHost.mu.Unlock()
	coord2 := transport.NewSubagentCoordinator(faultHost, router, nil, nil)
	if err := coord2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitCoord(t, 2*time.Second, "recovery delivers wake once and completes stream", func() bool {
		s, gErr := st.GetSessionStream(ctx, parentRes.Session.ID, streamID)
		return gErr == nil &&
			s.Status == domain.StreamStatusCompleted &&
			s.FinishedAt != nil &&
			s.WakeDeliveredTurnID == "dur-turn-1" &&
			parentWakes.Load() == 1
	})
	if err := coord2.Close(); err != nil {
		t.Fatal(err)
	}

	// 3. Simulate a crash right after DeliverSubagentWake persisted wake_delivered_turn_id
	// and before UpsertExternalStream marked the stream terminal. Recovery must get
	// AlreadyDelivered=true, avoid a duplicate wake, and still finalize the stream to completed.
	crashStream := baseStream
	crashStream.Status = domain.StreamStatusRunning
	crashStream.FinishedAt = nil
	crashStream.WakeDeliveredTurnID = "dur-turn-1"
	if err := eng.UpsertExternalStream(ctx, crashStream); err != nil {
		t.Fatal(err)
	}
	coord3 := transport.NewSubagentCoordinator(faultHost, router, nil, nil)
	if err := coord3.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitCoord(t, 2*time.Second, "AlreadyDelivered recovery finalizes stream without duplicate wake", func() bool {
		s, gErr := st.GetSessionStream(ctx, parentRes.Session.ID, streamID)
		_, already := faultHost.stats()
		return gErr == nil &&
			s.Status == domain.StreamStatusCompleted &&
			s.FinishedAt != nil &&
			s.WakeDeliveredTurnID == "dur-turn-1" &&
			already >= 1
	})
	if err := coord3.Close(); err != nil {
		t.Fatal(err)
	}
	if got := parentWakes.Load(); got != 1 {
		t.Fatalf("parentWakes after AlreadyDelivered recovery = %d, want 1", got)
	}
}

func TestSubagentCoordinatorQueuedFollowUpRunsAndWakesBothTurns(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	drv := newCoordTestDriver("codex")
	var (
		mu             sync.Mutex
		receivedInputs = map[string][]domain.TurnInput{}
	)
	drv.onSend = func(sessionID string, input domain.TurnInput, _ domain.DriverEventSink) {
		mu.Lock()
		receivedInputs[sessionID] = append(receivedInputs[sessionID], input)
		mu.Unlock()
	}

	st, eng := newCoordNode(t, "local-qfu", "Local", domain.NodeRoleLocal, drv)
	srv, err := transport.NewServer(transport.Config{Engine: eng, AuthStore: st})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	if err := srv.StartSubagents(ctx); err != nil {
		t.Fatal(err)
	}

	parentRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "qfu-parent", Title: "Parent", Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	parentID := parentRes.Session.ID

	childRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "qfu-child", Title: "Queued Worker", TitleManual: true,
		Kind: domain.SessionKindSubagent, ParentNodeID: "local-qfu", ParentSessionID: parentID, SubagentDepth: 1, Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	childID := childRes.Session.ID
	streamID, err := srv.Subagents.RegisterExternalSubagent(ctx, domain.ExternalSubagentSpec{
		ParentSessionID: parentID, TargetNodeID: "local-qfu", TargetSessionID: childID,
		Title: "Queued Worker", Harness: "codex", HasInitialPrompt: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start child turn 1 (held open until we explicitly complete it).
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "qfu-send-1", SessionID: childID, Mode: domain.InputModeSend, Text: "step 1",
	}); err != nil {
		t.Fatal(err)
	}
	waitCoord(t, 2*time.Second, "child turn 1 started", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[childID]) == 1
	})
	mu.Lock()
	childTurn1 := receivedInputs[childID][0].TurnID
	mu.Unlock()

	// Enqueue mode="queue" follow-up while turn 1 is still active and call RewatchSubagent.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "qfu-queue-2", SessionID: childID, Mode: domain.InputModeQueue, Text: "step 2",
	}); err != nil {
		t.Fatal(err)
	}
	rewatched, err := srv.Subagents.RewatchSubagent(ctx, parentID, "local-qfu", childID)
	if err != nil || !rewatched {
		t.Fatalf("RewatchSubagent while running = (%v, %v), want (true, nil)", rewatched, err)
	}

	// Finish child turn 1 -> wake 1 delivered to parent, queued turn 2 starts automatically,
	// and parent stream remains running while turn 2 is active.
	emitCoordAssistantAndComplete(t, drv.sinkFor(childID), childID, childTurn1, "Turn 1 finished.")
	waitCoord(t, 3*time.Second, "wake 1 delivered and child turn 2 started", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[parentID]) == 1 &&
			strings.Contains(receivedInputs[parentID][0].Text, "Turn 1 finished.") &&
			len(receivedInputs[childID]) == 2 &&
			receivedInputs[childID][1].Text == "step 2"
	})
	midStream, err := st.GetSessionStream(ctx, parentID, streamID)
	if err != nil {
		t.Fatal(err)
	}
	if midStream.Status != domain.StreamStatusRunning || midStream.FinishedAt != nil || midStream.WakeDeliveredTurnID != childTurn1 {
		t.Fatalf("stream while queued turn 2 runs = %+v, want running with WakeDeliveredTurnID=%q", midStream, childTurn1)
	}

	// Complete parent's wake 1 turn so wake 2 can also deliver cleanly as direct wake.
	mu.Lock()
	parentTurn1 := receivedInputs[parentID][0].TurnID
	childTurn2 := receivedInputs[childID][1].TurnID
	mu.Unlock()
	emitCoordAssistantAndComplete(t, drv.sinkFor(parentID), parentID, parentTurn1, "Parent ack 1.")
	waitCoord(t, 2*time.Second, "parent idle before wake 2", func() bool {
		s, gErr := st.GetSession(ctx, parentID)
		return gErr == nil && s.Status == domain.SessionStatusIdle
	})

	// Finish child turn 2 -> wake 2 delivered to parent and stream transitions to completed!
	emitCoordAssistantAndComplete(t, drv.sinkFor(childID), childID, childTurn2, "Turn 2 finished.")
	waitCoord(t, 3*time.Second, "wake 2 delivered and stream completed", func() bool {
		s, gErr := st.GetSessionStream(ctx, parentID, streamID)
		if gErr != nil || s.Status != domain.StreamStatusCompleted || s.FinishedAt == nil || s.WakeDeliveredTurnID != childTurn2 {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[parentID]) == 2 && strings.Contains(receivedInputs[parentID][1].Text, "Turn 2 finished.")
	})
}

func TestSubagentWakeSettlesAfterParentTurn(t *testing.T) {
	for _, state := range []domain.DeliveryState{
		domain.DeliveryStateDelivered, domain.DeliveryStateNotSent, domain.DeliveryStateUncertain,
	} {
		t.Run(string(state), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			drv := newCoordTestDriver("codex")
			st, eng := newCoordNode(t, "local", "Local", domain.NodeRoleLocal, drv)
			host := &faultySubagentHost{SubagentHostService: eng}
			resume := make(chan struct{})
			if state == domain.DeliveryStateNotSent {
				host.holdDelivery = resume
			}
			coord := transport.NewSubagentCoordinator(host, transport.NewNodeRouter(eng, nil), nil, nil)
			t.Cleanup(func() { _ = coord.Close() })
			if err := coord.Start(ctx); err != nil {
				t.Fatal(err)
			}

			// The active parent is itself a worker. Its own watcher must eventually settle.
			root, err := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "root", Title: "Root", Harness: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			// Both summaries can join the same running root without racing its startup.
			if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
				CommandID: "start-root", SessionID: root.Session.ID, Mode: domain.InputModeSend, Text: "start worker",
			}); err != nil {
				t.Fatal(err)
			}
			parent, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
				CommandID: "worker", Title: "Worker", Harness: "codex", Kind: domain.SessionKindSubagent,
				ParentNodeID: "local", ParentSessionID: root.Session.ID, SubagentDepth: 1,
			})
			if err != nil {
				t.Fatal(err)
			}
			id := parent.Session.ID
			stream, err := coord.RegisterExternalSubagent(ctx, domain.ExternalSubagentSpec{
				ParentSessionID: root.Session.ID, TargetNodeID: "local", TargetSessionID: id,
				Title: "Worker", Harness: "codex", HasInitialPrompt: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			inputs := make(chan domain.TurnInput, 3)
			steering := make(chan struct{}, 2)
			release := make(chan struct{})
			drv.mu.Lock()
			drv.onSend = func(sessionID string, input domain.TurnInput, _ domain.DriverEventSink) {
				if sessionID == id {
					inputs <- input
				}
			}
			drv.onSteer = func(sessionID string, _ domain.TurnInput) domain.DeliveryOutcome {
				if sessionID == id {
					steering <- struct{}{}
					select {
					case <-release:
					case <-ctx.Done():
					}
					return domain.DeliveryOutcome{State: state}
				}
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			drv.mu.Unlock()
			if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
				CommandID: "start", SessionID: id, Mode: domain.InputModeSend, Text: "delegate",
			}); err != nil {
				t.Fatal(err)
			}
			var turn string
			select {
			case input := <-inputs:
				turn = input.TurnID
			case <-ctx.Done():
				t.Fatal("parent did not start")
			}
			if _, err := eng.DeliverSubagentWake(ctx, domain.SubagentWakeRequest{ParentSessionID: id, Text: "nested result"}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-steering:
			case <-ctx.Done():
				t.Fatal("steer did not start")
			}
			emitCoordAssistantAndComplete(t, drv.sinkFor(id), id, turn, "finished while steering")
			waitCoord(t, 2*time.Second, "outer wake started before steer acknowledgement", func() bool {
				if state == domain.DeliveryStateNotSent {
					calls, _ := host.stats()
					return calls == 1
				}
				s, err := st.GetSessionStream(ctx, root.Session.ID, stream)
				return err == nil && s.WakeDeliveredTurnID == turn
			})
			close(release)
			if state == domain.DeliveryStateNotSent {
				select {
				case next := <-inputs:
					if next.Text != "nested result" || next.TurnID == turn {
						t.Fatalf("unexpected fallback: %+v", next)
					}
					turn = next.TurnID
					emitCoordAssistantAndComplete(t, drv.sinkFor(id), id, turn, "received fallback")
					// The fallback already finished when the coordinator checks for more work.
					close(resume)
				case <-ctx.Done():
					t.Fatal("missed queue dispatch after late rejection")
				}
			}
			waitCoord(t, 2*time.Second, "worker stream completed", func() bool {
				s, err := st.GetSessionStream(ctx, root.Session.ID, stream)
				return err == nil && s.WakeDeliveredTurnID == turn && s.Status == domain.StreamStatusCompleted
			})
			if state == domain.DeliveryStateNotSent {
				page, err := eng.ReadSessionMessages(ctx, root.Session.ID, domain.ReadSessionMessagesOpts{Tail: 5})
				if err != nil || len(page.Messages) != 3 ||
					!strings.Contains(page.Messages[1].Text, "finished while steering") ||
					!strings.Contains(page.Messages[2].Text, "received fallback") {
					t.Fatalf("expected both results at root: %+v, %v", page.Messages, err)
				}
			}
			snap, err := st.ReadSessionSnapshot(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if state == domain.DeliveryStateUncertain {
				if len(snap.Queue) != 1 || snap.Queue[0].State != domain.QueuedMessageStateUncertain {
					t.Fatalf("missing uncertain delivery: %+v", snap.Queue)
				}
			} else if len(snap.Queue) != 0 {
				t.Fatalf("unexpected queue: %+v", snap.Queue)
			}
		})
	}
}

func TestSubagentCoordinatorMirrorsModelThinkingAndLiveActivity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	drv := newCoordTestDriver("codex")
	st, eng := newCoordNode(t, "local-act", "Local", domain.NodeRoleLocal, drv)

	router := transport.NewNodeRouter(eng, nil)
	coord := transport.NewSubagentCoordinator(eng, router, nil, nil)
	coord.SetActivityThrottle(750 * time.Millisecond)
	if err := coord.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = coord.Close() }()

	parent, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "parent-act",
		Title:     "Parent",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:       "child-act",
		Title:           "Arena Worker",
		Harness:         "codex",
		ModelID:         "gpt-5.4",
		ThinkingLevel:   "high",
		Kind:            domain.SessionKindSubagent,
		ParentNodeID:    "local-act",
		ParentSessionID: parent.Session.ID,
		SubagentDepth:   1,
	})
	if err != nil {
		t.Fatal(err)
	}

	childTurnCh := make(chan string, 1)
	drv.mu.Lock()
	drv.onSend = func(sessionID string, input domain.TurnInput, _ domain.DriverEventSink) {
		if sessionID == child.Session.ID {
			childTurnCh <- input.TurnID
		}
	}
	drv.mu.Unlock()

	streamID, err := coord.RegisterExternalSubagent(ctx, domain.ExternalSubagentSpec{
		ParentSessionID:  parent.Session.ID,
		TargetNodeID:     "local-act",
		TargetSessionID:  child.Session.ID,
		Title:            child.Session.Title,
		Harness:          child.Session.Harness,
		ModelID:          child.Session.ModelID,
		ThinkingLevel:    child.Session.ThinkingLevel,
		HasInitialPrompt: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "child-send-1",
		SessionID: child.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "inspect files",
	}); err != nil {
		t.Fatal(err)
	}

	var childTurnID string
	select {
	case childTurnID = <-childTurnCh:
	case <-ctx.Done():
		t.Fatal("child turn did not start")
	}
	childSink := drv.sinkFor(child.Session.ID)
	if childSink == nil {
		t.Fatal("child sink missing")
	}

	// Emit observed runtimeSettings update (model/thinking) + first running tool call.
	turnRaw, _ := json.Marshal(domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusStarted,
		RuntimeSettings: &domain.RuntimeSettings{
			Observed: &domain.ExecutionSettings{ModelID: "gpt-5.4-pro", ThinkingLevel: "xhigh"},
			Scope:    domain.RuntimeSettingsScopeThread,
		},
	})
	if err := childSink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: childTurnID, Kind: domain.StreamEventKindTurn, PayloadJSON: turnRaw,
	}); err != nil {
		t.Fatal(err)
	}

	// Mirror an evolving first line without restarting the displayed activity.
	emitThinking := func(p domain.ThinkingEventPayload) {
		t.Helper()
		p.Kind = domain.StreamEventKindThinking
		raw, _ := json.Marshal(p)
		if err := childSink.OnEvent(ctx, domain.NewStreamEvent{
			StreamID: "root", TurnID: childTurnID, Kind: domain.StreamEventKindThinking, PayloadJSON: raw,
		}); err != nil {
			t.Fatal(err)
		}
	}
	emitThinking(domain.ThinkingEventPayload{Text: "Now", Delta: true})
	var thinkingID string
	waitCoord(t, 2*time.Second, "initial thinking activity", func() bool {
		got, err := st.GetSessionStream(ctx, parent.Session.ID, streamID)
		if err != nil || got.ActiveActivity == nil || got.ActiveActivity.Summary != "Now" {
			return false
		}
		thinkingID = got.ActiveActivity.ID
		return true
	})
	emitThinking(domain.ThinkingEventPayload{Text: " ", Delta: true})
	emitThinking(domain.ThinkingEventPayload{Text: "check", Delta: true})
	emitThinking(domain.ThinkingEventPayload{Text: "ing configs\nignored", Delta: true})
	emitThinking(domain.ThinkingEventPayload{Text: " again", Delta: true})
	waitCoord(t, 2*time.Second, "continued thinking activity", func() bool {
		got, err := st.GetSessionStream(ctx, parent.Session.ID, streamID)
		return err == nil && got.ActiveActivity != nil &&
			got.ActiveActivity.ID == thinkingID && got.ActiveActivity.Summary == "Now checking configs"
	})

	// A snapshot replaces the prefix, even when the previous line was complete.
	emitThinking(domain.ThinkingEventPayload{Text: "\n**" + strings.Repeat("я", 159)})
	emitThinking(domain.ThinkingEventPayload{Text: "зык", Delta: true})
	// Finishing before the next refresh must not discard the pending summary.
	emitThinking(domain.ThinkingEventPayload{Finished: true})
	waitCoord(t, 2*time.Second, "replacement thinking bounded by runes", func() bool {
		got, err := st.GetSessionStream(ctx, parent.Session.ID, streamID)
		return err == nil && got.ActiveActivity != nil &&
			got.ActiveActivity.ID == thinkingID && got.ActiveActivity.Summary == strings.Repeat("я", 159)+"з…"
	})

	tc1Raw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:       domain.StreamEventKindToolCall,
		ToolCallID: "child-tc-1",
		Name:       "read_file",
		Category:   domain.ToolCallCategoryRead,
		Status:     domain.ToolCallStatusRunning,
		Summary:    "web/src/components/feed/TurnCard.svelte",
	})
	if err := childSink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: childTurnID, Kind: domain.StreamEventKindToolCall, PayloadJSON: tc1Raw,
	}); err != nil {
		t.Fatal(err)
	}

	waitCoord(t, 2*time.Second, "first tool activity and runtime settings mirrored", func() bool {
		got, gErr := st.GetSessionStream(ctx, parent.Session.ID, streamID)
		return gErr == nil &&
			got.ModelID == "gpt-5.4-pro" &&
			got.ThinkingLevel == "xhigh" &&
			got.ActiveActivity != nil &&
			got.ActiveActivity.Kind == "tool_call" &&
			got.ActiveActivity.ID == "child-tc-1" &&
			got.ActiveActivity.Summary == "web/src/components/feed/TurnCard.svelte"
	})

	// Emit a second tool call within the throttle window; verify deferred flush catches it.
	tc2Raw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:       domain.StreamEventKindToolCall,
		ToolCallID: "child-tc-2",
		Name:       "grep",
		Category:   domain.ToolCallCategorySearch,
		Status:     domain.ToolCallStatusRunning,
		Summary:    "zavod_create_session",
	})
	if err := childSink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: childTurnID, Kind: domain.StreamEventKindToolCall, PayloadJSON: tc2Raw,
	}); err != nil {
		t.Fatal(err)
	}
	waitCoord(t, 2*time.Second, "throttled second tool activity flushed", func() bool {
		got, gErr := st.GetSessionStream(ctx, parent.Session.ID, streamID)
		return gErr == nil &&
			got.ActiveActivity != nil &&
			got.ActiveActivity.ID == "child-tc-2" &&
			got.ActiveActivity.Summary == "zavod_create_session"
	})

	// Complete child turn -> ActiveActivity must be cleared when stream becomes terminal.
	emitCoordAssistantAndComplete(t, childSink, child.Session.ID, childTurnID, "All done")
	waitCoord(t, 2*time.Second, "completed stream clears active activity", func() bool {
		got, gErr := st.GetSessionStream(ctx, parent.Session.ID, streamID)
		return gErr == nil && got.Status == domain.StreamStatusCompleted && got.ActiveActivity == nil
	})
}
