package agy

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
	"github.com/kaktusss123/zavod-next/internal/store"
)

type captureBoundarySink struct {
	mu      sync.Mutex
	events  []domain.NewStreamEvent
	dialogs []domain.Dialog
}

func (s *captureBoundarySink) OnEvent(_ context.Context, ev domain.NewStreamEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	return nil
}

func (*captureBoundarySink) OnStreamUpsert(context.Context, domain.Stream) error { return nil }
func (s *captureBoundarySink) OnDialogOpen(_ context.Context, d domain.Dialog) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dialogs = append(s.dialogs, d)
	return nil
}
func (*captureBoundarySink) OnDialogCancel(context.Context, string) error { return nil }
func (*captureBoundarySink) OnProcessExit(context.Context, int64, error)  {}

func (s *captureBoundarySink) snapshot() []domain.NewStreamEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.NewStreamEvent, len(s.events))
	copy(out, s.events)
	return out
}

func (s *captureBoundarySink) snapshotDialogs() []domain.Dialog {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.Dialog, len(s.dialogs))
	copy(out, s.dialogs)
	return out
}

func TestAgentMessageAndThoughtChunksDropStructurallyMarkedFramesOnly(t *testing.T) {
	t.Parallel()
	const sentinel = "SYNTH_CHUNK_SECRET_05"

	sink := &captureBoundarySink{}
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-chunks", LaunchAttemptID: 1}, sink, "")
	sess.nativeID = "native-chunks"
	sess.turn = &activeTurn{id: "t1", tools: make(map[string]toolSnapshot)}

	// Structurally marked agent_message_chunk and agent_thought_chunk must be stopped before text extraction.
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-chunks",
		"update": {
			"sessionUpdate": "agent_message_chunk",
			"content": {"type": "text", "text": "msg `+sentinel+`", "isSecret": true}
		}
	}`))
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-chunks",
		"update": {
			"sessionUpdate": "agent_thought_chunk",
			"_meta": {"is_secret": true},
			"content": {"type": "text", "text": "thought `+sentinel+`"}
		}
	}`))

	// Normal prose mentioning literal "isSecret": true inside string text must NOT be dropped.
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-chunks",
		"update": {
			"sessionUpdate": "agent_thought_chunk",
			"content": {"type": "text", "text": "Check field {\"isSecret\": true} in schema"}
		}
	}`))
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-chunks",
		"update": {
			"sessionUpdate": "agent_message_chunk",
			"content": {"type": "text", "text": "Literal prose mentioning \"isSecret\": true"}
		}
	}`))

	evs := sink.snapshot()
	var sawThought, sawMessage bool
	for _, ev := range evs {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("structurally marked chunk leaked sentinel: %s", ev.PayloadJSON)
		}
		if ev.Kind == domain.StreamEventKindThinking && strings.Contains(string(ev.PayloadJSON), "Check field") {
			sawThought = true
		}
		if ev.Kind == domain.StreamEventKindMessage && strings.Contains(string(ev.PayloadJSON), "Literal prose") {
			sawMessage = true
		}
	}
	if !sawThought || !sawMessage {
		t.Fatalf("ordinary text mentioning isSecret was falsely dropped: thought=%v message=%v events=%+v", sawThought, sawMessage, evs)
	}
}

func TestLateACPSecretMarkTurnBoundaryAndAmbiguity(t *testing.T) {
	t.Parallel()
	const sentinel = "SYNTH_LATE_ACP_06"

	sink := &captureBoundarySink{}
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-late-acp", LaunchAttemptID: 1}, sink, "")
	sess.nativeID = "native-late"

	// Turn 1 observes tc-shared and finishes.
	turn1 := &activeTurn{
		id:         "t1",
		cancelWait: func() {},
		tools:      make(map[string]toolSnapshot),
	}
	sess.turn = turn1
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-late",
		"update": {"sessionUpdate": "tool_call", "toolCallId": "tc-shared", "title": "Turn 1 tool", "status": "completed"}
	}`))
	sess.detachTurnLocked(turn1)

	// Subcase A: Between turns (s.turn == nil), tc-shared was seen in ONLY t1 ->
	// late secret tool_call_update emits SecretMarkExistingOnly for (root, t1, tc-shared).
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-late",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-shared", "rawOutput": {"isSecret": true, "v": "`+sentinel+`"}}
	}`))
	evs := sink.snapshot()
	if len(evs) != 2 || !evs[1].SecretMarkExistingOnly || evs[1].TurnID != "t1" || evs[1].SecretToolCallID != "tc-shared" {
		t.Fatalf("between-turn unambiguous late mark = %+v, want SecretMarkExistingOnly for (t1, tc-shared)", evs)
	}

	// Subcase B: Turn 2 starts, has NOT created tc-shared yet. A late secret tool_call_update
	// for tc-shared is ambiguous across the turn boundary -> emits narrow uncertain target
	// for t1 only (without pre-marking t2) and drops the raw secret frame.
	turn2 := &activeTurn{
		id:          "t2",
		cancelWait:  func() {},
		tools:       make(map[string]toolSnapshot),
		dialogTools: make(map[string]struct{}),
	}
	sess.turn = turn2
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-late",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-shared", "rawOutput": {"isSecret": true, "v": "`+sentinel+`"}}
	}`))
	evs = sink.snapshot()
	if len(evs) != 3 || evs[2].SecretToolCallID != "" || len(evs[2].SecretUncertainTargets) != 1 ||
		evs[2].SecretUncertainTargets[0] != (domain.SecretToolCallAddress{StreamID: "root", TurnID: "t1", ToolCallID: "tc-shared"}) {
		t.Fatalf("ambiguous pre-seen tool_call_update = %+v, want narrow uncertain target for (root, t1, tc-shared)", evs)
	}
	// Now Turn 2 creates its own explicit unmarked tool_call with the SAME ID "tc-shared" ->
	// explicit tool_call proves its own start and succeeds intact.
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-late",
		"update": {"sessionUpdate": "tool_call", "toolCallId": "tc-shared", "title": "Turn 2 normal", "status": "completed", "rawOutput": {"stdout": "t2-ok"}}
	}`))
	evs = sink.snapshot()
	if len(evs) != 4 || evs[3].TurnID != "t2" || evs[3].SecretToolCallID != "" || !strings.Contains(string(evs[3].PayloadJSON), "t2-ok") {
		t.Fatalf("Turn 2 normal tool_call was falsely redacted: %+v", evs)
	}
	// A subsequent UNMARKED tool_call_update for tc-shared still lacks turnId and must be dropped.
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-late",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-shared", "status": "completed", "rawOutput": {"stdout": "unmarked-post-start-leak"}}
	}`))
	if len(sink.snapshot()) != 4 {
		t.Fatalf("unmarked post-start tool_call_update for uncertain ID unexpectedly emitted: %+v", sink.snapshot())
	}

	// Subcase B2: Even AFTER Turn 2 has seen tc-shared, ACP session/update still carries no turnId.
	// A secret tool_call_update for tc-shared remains ambiguous between Turn 1 and Turn 2 and emits
	// narrow uncertain targets for BOTH t1 and t2 without assigning an exact mark to Turn 2.
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-late",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-shared", "rawOutput": {"isSecret": true, "v": "`+sentinel+`"}}
	}`))
	evs = sink.snapshot()
	if len(evs) != 5 || evs[4].SecretToolCallID != "" || len(evs[4].SecretUncertainTargets) != 2 ||
		evs[4].SecretUncertainTargets[0] != (domain.SecretToolCallAddress{StreamID: "root", TurnID: "t1", ToolCallID: "tc-shared"}) ||
		evs[4].SecretUncertainTargets[1] != (domain.SecretToolCallAddress{StreamID: "root", TurnID: "t2", ToolCallID: "tc-shared"}) {
		t.Fatalf("ambiguous post-seen tool_call_update = %+v, want uncertain targets for t1 and t2", evs)
	}
	// Distinct toolCallId in the same turn continues normally.
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-late",
		"update": {"sessionUpdate": "tool_call", "toolCallId": "tc-distinct", "title": "Distinct tool", "status": "completed", "rawOutput": {"stdout": "distinct-ok"}}
	}`))
	evs = sink.snapshot()
	if len(evs) != 6 || evs[5].TurnID != "t2" || !strings.Contains(string(evs[5].PayloadJSON), "distinct-ok") {
		t.Fatalf("distinct toolCallId was affected by tc-shared uncertainty: %+v", evs)
	}
	sess.detachTurnLocked(turn2)

	// Subcase C: Between turns after BOTH t1 and t2 used tc-shared -> ambiguous!
	// Late secret tool_call_update emits narrow uncertain targets for t1 and t2 (no exact mark).
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-late",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-shared", "rawOutput": {"isSecret": true, "v": "`+sentinel+`"}}
	}`))
	evs = sink.snapshot()
	if len(evs) != 7 || evs[6].SecretToolCallID != "" || len(evs[6].SecretUncertainTargets) != 2 {
		t.Fatalf("ambiguous multi-turn late mark = %+v, want uncertain targets for t1 and t2", evs)
	}
	for _, ev := range evs {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("secret sentinel leaked: %+v", ev)
		}
	}
}

type storeBackedChildSink struct {
	st        *store.Store
	sessionID string
}

func (s *storeBackedChildSink) OnEvent(ctx context.Context, ev domain.NewStreamEvent) error {
	_, err := s.st.AppendEvents(ctx, s.sessionID, []domain.NewStreamEvent{ev})
	return err
}

func (s *storeBackedChildSink) OnStreamUpsert(ctx context.Context, st domain.Stream) error {
	st.SessionID = s.sessionID
	_, err := s.st.UpsertStream(ctx, st)
	return err
}

func (*storeBackedChildSink) OnDialogOpen(context.Context, domain.Dialog) error { return nil }
func (*storeBackedChildSink) OnDialogCancel(context.Context, string) error      { return nil }
func (*storeBackedChildSink) OnProcessExit(context.Context, int64, error)       {}

func TestChildJournalLaunchScopedTurnIDPreventsCrossLaunchFalseRedaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "child-launch-turn.sqlite")
	const (
		sessionID = "sess-child-launch"
		childID   = "child-reused-id"
		streamID  = "agy-" + childID
		sentinel  = "SYNTH_CHILD_LAUNCH1_SECRET_07"
	)

	st, err := store.Open(ctx, dbPath, store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Child Launch Scope", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}

	sink := &storeBackedChildSink{st: st, sessionID: sessionID}
	if err := sink.OnStreamUpsert(ctx, domain.Stream{
		ID: streamID, ParentStreamID: "root", Role: domain.StreamRoleSubagent,
		Title: "Reused Subagent", Harness: HarnessName, Status: domain.StreamStatusRunning,
	}); err != nil {
		t.Fatal(err)
	}

	// Launch 1: child journal runs local toolCallID "call-1" which turns out secret.
	sess1 := newSession(Config{}, domain.LaunchSpec{SessionID: sessionID, LaunchAttemptID: 1}, sink, "")
	child1 := childJournal{session: sess1, streamID: streamID}
	if err := child1.apply(ctx, []byte(`{"type":"PLANNER_RESPONSE","tool_calls":[{"id":"call-1","name":"run_command","args":{"cmd":"launch1 `+sentinel+`"}}]}`)); err != nil {
		t.Fatal(err)
	}
	if err := child1.apply(ctx, []byte(`{"type":"TOOL_RESULT","call_id":"call-1","status":"COMPLETED","output":{"isSecret":true,"token":"`+sentinel+`"}}`)); err != nil {
		t.Fatal(err)
	}
	child1.endTurn(ctx, domain.TurnStatusCompleted, "")

	// Launch 2: same native child ID ("agy-child-reused-id") reopened on LaunchAttemptID 2,
	// with the EXACT same local toolCallID "call-1", but normal content.
	sess2 := newSession(Config{}, domain.LaunchSpec{SessionID: sessionID, LaunchAttemptID: 2}, sink, "")
	child2 := childJournal{session: sess2, streamID: streamID}
	if err := child2.apply(ctx, []byte(`{"type":"PLANNER_RESPONSE","tool_calls":[{"id":"call-1","name":"run_command","args":{"cmd":"echo launch2-safe"}}]}`)); err != nil {
		t.Fatal(err)
	}
	if err := child2.apply(ctx, []byte(`{"type":"TOOL_RESULT","call_id":"call-1","status":"COMPLETED","output":{"stdout":"launch2-safe-output"}}`)); err != nil {
		t.Fatal(err)
	}
	child2.endTurn(ctx, domain.TurnStatusCompleted, "")

	snap, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var sawLaunch1Redacted, sawLaunch2Safe bool
	for _, ev := range snap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("snapshot leaked Launch 1 sentinel: %s", ev.PayloadJSON)
		}
		if ev.StreamID != streamID || ev.Kind != domain.StreamEventKindToolCall {
			continue
		}
		var tc domain.ToolCallEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(ev.TurnID, "-launch-1-") && tc.ToolCallID == "call-1" && tc.Name == "tool" && tc.Output == "" {
			sawLaunch1Redacted = true
		}
		if strings.Contains(ev.TurnID, "-launch-2-") && tc.ToolCallID == "call-1" && tc.Output == "launch2-safe-output" {
			sawLaunch2Safe = true
		}
	}
	if !sawLaunch1Redacted || !sawLaunch2Safe {
		t.Fatalf("launch-scoped child turns check failed: launch1Redacted=%v launch2Safe=%v", sawLaunch1Redacted, sawLaunch2Safe)
	}
}

func TestAmbiguousACPSecretToolCallUpdateClosesFollowupUnmarkedUpdate(t *testing.T) {
	t.Parallel()
	const sentinel = "SYNTH_AMBIG_FOLLOWUP_08"

	sink := &captureBoundarySink{}
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-ambig-update", LaunchAttemptID: 1}, sink, "")
	sess.nativeID = "native-ambig"

	turn1 := &activeTurn{id: "t1", cancelWait: func() {}, tools: make(map[string]toolSnapshot)}
	sess.turn = turn1
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-ambig",
		"update": {"sessionUpdate": "tool_call", "toolCallId": "tc-shared", "title": "Turn 1 tool", "status": "completed", "rawOutput": {"stdout": "t1-candidate"}}
	}`))
	sess.detachTurnLocked(turn1)

	turn2 := &activeTurn{id: "t2", cancelWait: func() {}, tools: make(map[string]toolSnapshot)}
	sess.turn = turn2
	// Ambiguous marked tool_call_update on active turn2 before any new tool_call for tc-shared.
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-ambig",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-shared", "rawOutput": {"isSecret": true, "v": "`+sentinel+`"}}
	}`))
	// Subsequent UNMARKED tool_call_update for the same ID before any new tool_call must NOT be recorded as ordinary.
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-ambig",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-shared", "status": "completed", "rawOutput": {"stdout": "leaked-unmarked-followup"}}
	}`))

	for _, ev := range sink.snapshot() {
		if strings.Contains(string(ev.PayloadJSON), "leaked-unmarked-followup") {
			t.Fatalf("subsequent unmarked tool_call_update after ambiguous secret signal was emitted as ordinary: %+v", ev)
		}
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("secret sentinel leaked: %+v", ev)
		}
	}
}

func TestAmbiguousACPPermissionRespectsCompletedTurnsAndBlocksFollowup(t *testing.T) {
	t.Parallel()
	const sentinel = "SYNTH_AMBIG_PERM_09"

	sink := &captureBoundarySink{}
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-ambig-perm", LaunchAttemptID: 1}, sink, "")
	sess.tr.Store(&transport.JsonRpcStdioTransport{})
	close(sess.ready)
	sess.nativeID = "native-perm"
	sess.closed = true

	turn1 := &activeTurn{id: "t1", cancelWait: func() {}, tools: make(map[string]toolSnapshot)}
	sess.turn = turn1
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-perm",
		"update": {"sessionUpdate": "tool_call", "toolCallId": "tc-shared", "title": "Turn 1 tool", "status": "completed"}
	}`))
	sess.detachTurnLocked(turn1)

	turn2 := &activeTurn{id: "t2", cancelWait: func() {}, tools: make(map[string]toolSnapshot)}
	sess.turn = turn2
	// Directly marked permission for tc-shared during turn2 is ambiguous with turn1:
	// must NOT open a dialog and must NOT set an exact mark on turn2.
	sess.handleServerRequest(transport.IncomingRequest{
		IDKey:  `"perm-marked"`,
		RawID:  json.RawMessage(`"perm-marked"`),
		Method: permissionMethod,
		Params: json.RawMessage(`{
			"sessionId": "native-perm",
			"toolCall": {"toolCallId": "tc-shared", "title": "Secret perm", "rawInput": {"isSecret": true, "secret": "` + sentinel + `"}},
			"options": [{"optionId": "allow", "kind": "allow_once", "name": "Allow"}]
		}`),
	})
	// Subsequent UNMARKED permission for the same tc-shared must NOT open an interactive dialog.
	sess.handleServerRequest(transport.IncomingRequest{
		IDKey:  `"perm-unmarked"`,
		RawID:  json.RawMessage(`"perm-unmarked"`),
		Method: permissionMethod,
		Params: json.RawMessage(`{
			"sessionId": "native-perm",
			"toolCall": {"toolCallId": "tc-shared", "title": "Followup perm"},
			"options": [{"optionId": "allow", "kind": "allow_once", "name": "Allow"}]
		}`),
	})

	if dlgs := sink.snapshotDialogs(); len(dlgs) != 0 {
		t.Fatalf("ambiguous permission opened %d interactive dialog(s): %+v", len(dlgs), dlgs)
	}
	var sawUncertainT1 bool
	for _, ev := range sink.snapshot() {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("permission sentinel leaked: %+v", ev)
		}
		if ev.TurnID == "t2" && ev.SecretToolCallID == "tc-shared" {
			t.Fatalf("ambiguous permission set a false exact mark on t2: %+v", ev)
		}
		if len(ev.SecretUncertainTargets) == 1 &&
			ev.SecretUncertainTargets[0] == (domain.SecretToolCallAddress{StreamID: "root", TurnID: "t1", ToolCallID: "tc-shared"}) {
			sawUncertainT1 = true
		}
	}
	if !sawUncertainT1 {
		t.Fatalf("ambiguous permission did not emit narrow uncertain target for t1: %+v", sink.snapshot())
	}
}

func TestACPRestartBoundarySessionLoadVsSessionNew(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "acp-restart-boundary.sqlite")
	const (
		sessionID = "sess-acp-restart"
		nativeID  = "native-restart-1"
		sentinel  = "SYNTH_RESTART_ACP_10"
	)

	st, err := store.Open(ctx, dbPath, store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "ACP Restart Boundary", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}

	// Launch 1: t1 runs tc-shared and tc-neighbor; t2 gets an ambiguous marked tool_call_update for tc-shared.
	sink1 := &storeBackedChildSink{st: st, sessionID: sessionID}
	sess1 := newSession(Config{}, domain.LaunchSpec{
		SessionID: sessionID, LaunchAttemptID: 1, NativeSessionID: nativeID,
	}, sink1, "")
	sess1.nativeID = nativeID

	turn1 := &activeTurn{id: "t1", cancelWait: func() {}, tools: make(map[string]toolSnapshot), dialogTools: make(map[string]struct{})}
	sess1.turn = turn1
	sess1.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "`+nativeID+`",
		"update": {"sessionUpdate": "tool_call", "toolCallId": "tc-shared", "title": "T1 shared", "status": "completed", "rawOutput": {"stdout": "t1-candidate-output"}}
	}`))
	sess1.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "`+nativeID+`",
		"update": {"sessionUpdate": "tool_call", "toolCallId": "tc-neighbor", "title": "T1 neighbor", "status": "completed", "rawOutput": {"stdout": "t1-neighbor-ok"}}
	}`))
	sess1.detachTurnLocked(turn1)

	turn2 := &activeTurn{id: "t2", cancelWait: func() {}, tools: make(map[string]toolSnapshot), dialogTools: make(map[string]struct{})}
	sess1.turn = turn2
	sess1.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "`+nativeID+`",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-shared", "rawOutput": {"isSecret": true, "v": "`+sentinel+`"}}
	}`))
	sess1.detachTurnLocked(turn2)

	// Reopen Store to simulate full process restart.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(ctx, dbPath, store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-2"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()

	priorTurns, priorSecrets, err := reopened.LoadRootToolCallHistory(ctx, sessionID)
	if err != nil {
		t.Fatalf("LoadRootToolCallHistory: %v", err)
	}

	// Launch 2: session/load resumes the SAME NativeSessionID with the store seed.
	sink2 := &captureBoundarySink{}
	sess2 := newSession(Config{}, domain.LaunchSpec{
		SessionID:              sessionID,
		LaunchAttemptID:        2,
		NativeSessionID:        nativeID,
		PriorToolCallTurns:     priorTurns,
		PriorSecretToolCallIDs: priorSecrets,
	}, sink2, "")
	sess2.tr.Store(&transport.JsonRpcStdioTransport{})
	close(sess2.ready)
	sess2.nativeID = nativeID
	sess2.closed = true

	turn3 := &activeTurn{id: "t3", cancelWait: func() {}, tools: make(map[string]toolSnapshot), dialogTools: make(map[string]struct{})}
	sess2.turn = turn3
	// Late unmarked tool_call_update and permission for tc-shared must be blocked after restart.
	sess2.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "`+nativeID+`",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-shared", "status": "completed", "rawOutput": {"stdout": "post-restart-unmarked-leak"}}
	}`))
	sess2.handleServerRequest(transport.IncomingRequest{
		IDKey:  `"perm-post-restart"`,
		RawID:  json.RawMessage(`"perm-post-restart"`),
		Method: permissionMethod,
		Params: json.RawMessage(`{
			"sessionId": "` + nativeID + `",
			"toolCall": {"toolCallId": "tc-shared", "title": "Post-restart perm"},
			"options": [{"optionId": "allow", "kind": "allow_once", "name": "Allow"}]
		}`),
	})
	// Distinct toolCallId in Launch 2 works normally.
	sess2.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "`+nativeID+`",
		"update": {"sessionUpdate": "tool_call", "toolCallId": "tc-fresh", "title": "Fresh tool", "status": "completed", "rawOutput": {"stdout": "fresh-ok"}}
	}`))
	sess2.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "`+nativeID+`",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-fresh", "status": "completed", "rawOutput": {"stdout": "fresh-update-ok"}}
	}`))

	if len(sink2.snapshotDialogs()) != 0 {
		t.Fatalf("post-restart unmarked permission opened dialog: %+v", sink2.snapshotDialogs())
	}
	var sawFreshUpdate bool
	for _, ev := range sink2.snapshot() {
		if strings.Contains(string(ev.PayloadJSON), "post-restart-unmarked-leak") {
			t.Fatalf("post-restart unmarked update leaked: %+v", ev)
		}
		if strings.Contains(string(ev.PayloadJSON), "fresh-update-ok") {
			sawFreshUpdate = true
		}
	}
	if !sawFreshUpdate {
		t.Fatalf("distinct toolCallId after restart did not emit update: %+v", sink2.snapshot())
	}

	// Launch 3: session/new (empty NativeSessionID) is a distinct native session -> not seeded.
	sink3 := &captureBoundarySink{}
	sess3 := newSession(Config{}, domain.LaunchSpec{
		SessionID:              sessionID,
		LaunchAttemptID:        3,
		NativeSessionID:        "",
		PriorToolCallTurns:     priorTurns,
		PriorSecretToolCallIDs: priorSecrets,
	}, sink3, "")
	sess3.nativeID = "native-brand-new-2"
	turn4 := &activeTurn{id: "t4", cancelWait: func() {}, tools: make(map[string]toolSnapshot), dialogTools: make(map[string]struct{})}
	sess3.turn = turn4
	sess3.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-brand-new-2",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-shared", "status": "completed", "rawOutput": {"stdout": "new-native-ok"}}
	}`))
	if evs := sink3.snapshot(); len(evs) != 1 || !strings.Contains(string(evs[0].PayloadJSON), "new-native-ok") {
		t.Fatalf("distinct native session (session/new) was falsely blocked: %+v", evs)
	}
}

func TestReusedToolCallIDPermissionAllowedOnlyWithProvenDistinctExplicitStart(t *testing.T) {
	t.Parallel()
	const (
		nativeID    = "native-reuse-proof"
		oldSentinel = "SYNTH_REUSE_OLD_01"
	)

	// Helper: build a session with a live (closed=false) active turn only when
	// expecting an opened dialog; for refusal cases closed=true avoids nil stdio write.
	newPriorExactSession := func(closed bool) (*Session, *captureBoundarySink) {
		sink := &captureBoundarySink{}
		sess := newSession(Config{}, domain.LaunchSpec{
			SessionID: "sess-reuse", LaunchAttemptID: 1, NativeSessionID: nativeID,
		}, sink, "")
		sess.tr.Store(&transport.JsonRpcStdioTransport{})
		close(sess.ready)
		sess.nativeID = nativeID
		sess.closed = true // closed during turn1 refusal so unit test doesn't write to nil stdio

		turn1 := &activeTurn{
			id: "t1", cancelWait: func() {}, tools: make(map[string]toolSnapshot), dialogTools: make(map[string]struct{}),
		}
		sess.turn = turn1
		sess.handleNotification("session/update", json.RawMessage(`{
			"sessionId": "`+nativeID+`",
			"update": {
				"sessionUpdate": "tool_call",
				"toolCallId": "associated-tool",
				"title": "Old start",
				"rawInput": {"CommandLine": "echo `+oldSentinel+`", "seq": 9007199254740992}
			}
		}`))
		sess.handleServerRequest(transport.IncomingRequest{
			IDKey:  `"p-t1"`,
			RawID:  json.RawMessage(`"p-t1"`),
			Method: permissionMethod,
			Params: json.RawMessage(`{
				"sessionId": "` + nativeID + `",
				"toolCall": {"toolCallId": "associated-tool", "rawInput": {"isSecret": true, "CommandLine": "echo ` + oldSentinel + `"}},
				"options": [{"optionId": "allow", "kind": "allow_once", "name": "Allow"}]
			}`),
		})
		sess.detachTurnLocked(turn1)
		sess.closed = closed
		return sess, sink
	}

	// 1. Positive case: new explicit tool_call start with distinct non-empty rawInput object
	// (including large integer) + matching unmarked permission opens dialog using ONLY
	// proven start fields; unverified permission fields are stripped; tool_call_update stays blocked.
	t.Run("positive_distinct_explicit_start_sanitizes_toolcall_and_blocks_update", func(t *testing.T) {
		sess, sink := newPriorExactSession(false)
		turn2 := &activeTurn{
			id: "t2", cancelWait: func() {}, tools: make(map[string]toolSnapshot), dialogTools: make(map[string]struct{}),
		}
		sess.turn = turn2
		sess.handleNotification("session/update", json.RawMessage(`{
			"sessionId": "`+nativeID+`",
			"update": {
				"sessionUpdate": "tool_call",
				"toolCallId": "associated-tool",
				"title": "Proven Start Title",
				"rawInput": {"CommandLine": "echo PUBLIC_NEW", "seq": 9007199254740993}
			}
		}`))
		sess.handleServerRequest(transport.IncomingRequest{
			IDKey:  `"p-t2-ok"`,
			RawID:  json.RawMessage(`"p-t2-ok"`),
			Method: permissionMethod,
			Params: json.RawMessage(`{
				"sessionId": "` + nativeID + `",
				"toolCall": {
					"toolCallId": "associated-tool",
					"title": "UNVERIFIED_PERM_TITLE",
					"rawInput": {"seq": 9007199254740993, "CommandLine": "echo PUBLIC_NEW"},
					"args": {"leak": "UNVERIFIED_ARGS"},
					"rawOutput": {"stdout": "UNVERIFIED_OUT"}
				},
				"options": [
					{"optionId": "allow", "kind": "allow_once", "name": "Allow once"},
					{"optionId": "deny", "kind": "reject_once", "name": "Deny once"}
				]
			}`),
		})
		dlgs := sink.snapshotDialogs()
		if len(dlgs) != 1 {
			t.Fatalf("expected 1 opened dialog for proven reused start, got %d", len(dlgs))
		}
		payloadStr := string(dlgs[0].PayloadJSON)
		if !strings.Contains(payloadStr, "Proven Start Title") || !strings.Contains(payloadStr, "echo PUBLIC_NEW") {
			t.Fatalf("dialog payload missing proven start fields: %s", payloadStr)
		}
		for _, forbidden := range []string{"UNVERIFIED_PERM_TITLE", "UNVERIFIED_ARGS", "UNVERIFIED_OUT", oldSentinel} {
			if strings.Contains(payloadStr, forbidden) {
				t.Fatalf("dialog payload leaked unverified/old field %q: %s", forbidden, payloadStr)
			}
		}

		// Subsequent unmarked tool_call_update for the reused ID must still be dropped.
		beforeEvs := len(sink.snapshot())
		sess.handleNotification("session/update", json.RawMessage(`{
			"sessionId": "`+nativeID+`",
			"update": {"sessionUpdate": "tool_call_update", "toolCallId": "associated-tool", "status": "completed", "rawOutput": {"stdout": "unmarked-update-blocked"}}
		}`))
		if len(sink.snapshot()) != beforeEvs {
			t.Fatalf("unmarked tool_call_update for reused ID was not blocked: %+v", sink.snapshot()[beforeEvs:])
		}
	})

	// 2. Negative controls: all must refuse (0 dialogs opened).
	negCases := []struct {
		name         string
		startRaw     string // empty => no explicit tool_call in turn2
		permRawInput string
		preAmbiguous bool
	}{
		{
			name:         "no_explicit_start",
			startRaw:     "",
			permRawInput: `{"CommandLine": "echo PUBLIC_NEW"}`,
		},
		{
			name:         "same_old_rawInput",
			startRaw:     `{"CommandLine": "echo ` + oldSentinel + `", "seq": 9007199254740992}`,
			permRawInput: `{"CommandLine": "echo ` + oldSentinel + `", "seq": 9007199254740992}`,
		},
		{
			name:         "mismatched_new_rawInput",
			startRaw:     `{"CommandLine": "echo START_A"}`,
			permRawInput: `{"CommandLine": "echo PERM_B"}`,
		},
		{
			name:         "large_number_precision_mismatch",
			startRaw:     `{"CommandLine": "echo BIG", "seq": 9007199254740993}`,
			permRawInput: `{"CommandLine": "echo BIG", "seq": 9007199254740992}`,
		},
		{
			name:         "empty_object_rawInput",
			startRaw:     `{}`,
			permRawInput: `{}`,
		},
		{
			name:         "non_object_rawInput",
			startRaw:     `"not-an-object"`,
			permRawInput: `"not-an-object"`,
		},
		{
			name:         "prior_ambiguous_mark_disables_exception",
			startRaw:     `{"CommandLine": "echo PUBLIC_AFTER_AMBIG"}`,
			permRawInput: `{"CommandLine": "echo PUBLIC_AFTER_AMBIG"}`,
			preAmbiguous: true,
		},
	}

	for _, tc := range negCases {
		t.Run("negative_"+tc.name, func(t *testing.T) {
			sess, sink := newPriorExactSession(true)
			if tc.preAmbiguous {
				sess.uncertainToolCalls["associated-tool"] = toolSecretHistory{ambiguous: true}
			}
			turn2 := &activeTurn{
				id: "t2", cancelWait: func() {}, tools: make(map[string]toolSnapshot), dialogTools: make(map[string]struct{}),
			}
			sess.turn = turn2
			if tc.startRaw != "" {
				sess.handleNotification("session/update", json.RawMessage(`{
					"sessionId": "`+nativeID+`",
					"update": {"sessionUpdate": "tool_call", "toolCallId": "associated-tool", "title": "T2", "rawInput": `+tc.startRaw+`}
				}`))
			}
			// Temporarily verify classification directly with closed=false would still drop (never allow).
			sess.eventMu.Lock()
			sess.mu.Lock()
			parsed := parseServerRequest(permissionMethod, json.RawMessage(`{
				"sessionId": "`+nativeID+`",
				"toolCall": {"toolCallId": "associated-tool", "rawInput": `+tc.permRawInput+`},
				"options": [{"optionId": "allow", "kind": "allow_once", "name": "Allow"}]
			}`))
			var (
				hasPermRaw bool
				permHash   [32]byte
			)
			if !parsed.toolCallInvalid && parsed.toolCall != nil {
				if rawObj, ok := parsed.toolCall["rawInput"].(map[string]any); ok {
					permHash, hasPermRaw = fingerprintNonEmptyObjectMap(rawObj)
				}
			}
			decision := sess.classifyToolSignalLocked(acpToolSignalPermission, parsed.toolCallID, parsed.hasSecretMarker, turn2, hasPermRaw, permHash)
			sess.mu.Unlock()
			sess.eventMu.Unlock()
			if decision.action != acpActionDrop {
				t.Fatalf("case %s: classifyToolSignalLocked = %+v, want acpActionDrop", tc.name, decision)
			}
			if len(sink.snapshotDialogs()) != 0 {
				t.Fatalf("case %s: unexpectedly opened dialog", tc.name)
			}
		})
	}

	// 3. Negative control: after restart / Store reopen, preloaded PriorSecretToolCallIDs
	// enforce protection only and MUST NOT grant the reuse exception.
	t.Run("negative_post_restart_preloaded_without_local_proof", func(t *testing.T) {
		sink := &captureBoundarySink{}
		sess := newSession(Config{}, domain.LaunchSpec{
			SessionID:              "sess-reuse-restarted",
			LaunchAttemptID:        2,
			NativeSessionID:        nativeID,
			PriorToolCallTurns:     map[string][]string{"associated-tool": {"t1"}},
			PriorSecretToolCallIDs: []string{"associated-tool"},
		}, sink, "")
		sess.nativeID = nativeID
		turn2 := &activeTurn{
			id: "t2", cancelWait: func() {}, tools: make(map[string]toolSnapshot), dialogTools: make(map[string]struct{}),
		}
		sess.turn = turn2
		sess.handleNotification("session/update", json.RawMessage(`{
			"sessionId": "`+nativeID+`",
			"update": {"sessionUpdate": "tool_call", "toolCallId": "associated-tool", "title": "Post-restart start", "rawInput": {"CommandLine": "echo NEW_AFTER_RESTART"}}
		}`))
		hash, _, ok := fingerprintNonEmptyJSONObject(json.RawMessage(`{"CommandLine": "echo NEW_AFTER_RESTART"}`))
		if !ok {
			t.Fatal("expected valid fingerprint")
		}
		sess.eventMu.Lock()
		sess.mu.Lock()
		decision := sess.classifyToolSignalLocked(acpToolSignalPermission, "associated-tool", false, turn2, true, hash)
		sess.mu.Unlock()
		sess.eventMu.Unlock()
		if decision.action != acpActionDrop {
			t.Fatalf("post-restart preloaded ID unexpectedly allowed reuse exception: %+v", decision)
		}
	})
}
