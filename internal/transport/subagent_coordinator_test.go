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

func (s *coordTestDriverSession) Steer(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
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

func TestSubagentCoordinatorLocalPendingDialogWakeCoalesceCascadeAndRewatch(t *testing.T) {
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
	stream1ID, err := srv.Subagents.RegisterExternalSubagent(ctx, parentID, "local-node", child1ID, "Analyzer Subagent", "codex", "tc-sub-1", true)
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
	// Spawn two more subagents and complete both -> wakes must coalesce into a single queued message!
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
	if _, err := srv.Subagents.RegisterExternalSubagent(ctx, parentID, "local-node", child2Res.Session.ID, "Worker A", "codex", "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Subagents.RegisterExternalSubagent(ctx, parentID, "local-node", child3Res.Session.ID, "Worker B", "codex", "", true); err != nil {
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
	waitCoord(t, 2*time.Second, "first busy wake queued", func() bool {
		snap, err := st.ReadSessionSnapshot(ctx, parentID)
		return err == nil && len(snap.Queue) == 1 && snap.Queue[0].Origin == domain.MessageOriginSubagentWake
	})
	emitCoordAssistantAndComplete(t, drv.sinkFor(child3Res.Session.ID), child3Res.Session.ID, c3Turn, "Worker B done.")
	waitCoord(t, 2*time.Second, "second busy wake coalesced into single queued message", func() bool {
		snap, err := st.ReadSessionSnapshot(ctx, parentID)
		return err == nil && len(snap.Queue) == 1 &&
			strings.Contains(snap.Queue[0].Text, "Worker A done.") &&
			strings.Contains(snap.Queue[0].Text, "\n\n---\n\n") &&
			strings.Contains(snap.Queue[0].Text, "Worker B done.")
	})

	// Finish parent's turn 1 and turn 2 so parent returns to idle.
	mu.Lock()
	parentTurn1 := receivedInputs[parentID][0].TurnID
	mu.Unlock()
	emitCoordAssistantAndComplete(t, drv.sinkFor(parentID), parentID, parentTurn1, "Parent ack 1.")
	waitCoord(t, 2*time.Second, "coalesced wake dispatched to parent", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(receivedInputs[parentID]) == 2 && strings.Contains(receivedInputs[parentID][1].Text, "Worker B done.")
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
	stream4ID, err := srv.Subagents.RegisterExternalSubagent(ctx, parentID, "local-node", child4Res.Session.ID, "Long Worker", "codex", "", true)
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
	streamID, err := hubSrv.Subagents.RegisterExternalSubagent(ctx, parentID, "remote-node", remoteSub.Session.ID, "Remote Worker", "codex", "", true)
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
	stream2ID, err := hubSrv.Subagents.RegisterExternalSubagent(ctx, parentID, "remote-node", remoteSub2.Session.ID, "Remote Long Worker", "codex", "", true)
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
