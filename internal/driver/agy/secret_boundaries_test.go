package agy

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/store"
)

type captureBoundarySink struct {
	mu     sync.Mutex
	events []domain.NewStreamEvent
}

func (s *captureBoundarySink) OnEvent(_ context.Context, ev domain.NewStreamEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	return nil
}

func (*captureBoundarySink) OnStreamUpsert(context.Context, domain.Stream) error { return nil }
func (*captureBoundarySink) OnDialogOpen(context.Context, domain.Dialog) error   { return nil }
func (*captureBoundarySink) OnDialogCancel(context.Context, string) error        { return nil }
func (*captureBoundarySink) OnProcessExit(context.Context, int64, error)         {}

func (s *captureBoundarySink) snapshot() []domain.NewStreamEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.NewStreamEvent, len(s.events))
	copy(out, s.events)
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
	// for tc-shared is ambiguous across the turn boundary -> must drop raw frame WITHOUT
	// pre-marking Turn 2's future same-ID tool call.
	turn2 := &activeTurn{
		id:         "t2",
		cancelWait: func() {},
		tools:      make(map[string]toolSnapshot),
	}
	sess.turn = turn2
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-late",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-shared", "rawOutput": {"isSecret": true, "v": "`+sentinel+`"}}
	}`))
	if len(sink.snapshot()) != 2 {
		t.Fatalf("ambiguous cross-turn tool_call_update unexpectedly emitted event: %+v", sink.snapshot())
	}
	// Now Turn 2 creates its own normal tool_call with the SAME ID "tc-shared" -> must succeed intact!
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-late",
		"update": {"sessionUpdate": "tool_call", "toolCallId": "tc-shared", "title": "Turn 2 normal", "status": "completed", "rawOutput": {"stdout": "t2-ok"}}
	}`))
	evs = sink.snapshot()
	if len(evs) != 3 || evs[2].TurnID != "t2" || evs[2].SecretToolCallID != "" || !strings.Contains(string(evs[2].PayloadJSON), "t2-ok") {
		t.Fatalf("Turn 2 normal tool_call was falsely redacted: %+v", evs)
	}

	// Subcase B2: Even AFTER Turn 2 has seen tc-shared, ACP session/update still carries no turnId.
	// A secret tool_call_update for tc-shared remains ambiguous between Turn 1 and Turn 2 and must
	// drop the raw frame without assigning an irreversible exact mark to Turn 2.
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-late",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-shared", "rawOutput": {"isSecret": true, "v": "`+sentinel+`"}}
	}`))
	if len(sink.snapshot()) != 3 {
		t.Fatalf("ambiguous post-seen tool_call_update unexpectedly emitted event: %+v", sink.snapshot())
	}
	sess.detachTurnLocked(turn2)

	// Subcase C: Between turns after BOTH t1 and t2 used tc-shared -> ambiguous!
	// Late secret tool_call_update must NOT emit any mark.
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-late",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-shared", "rawOutput": {"isSecret": true, "v": "`+sentinel+`"}}
	}`))
	if len(sink.snapshot()) != 3 {
		t.Fatalf("ambiguous multi-turn late mark unexpectedly emitted event: %+v", sink.snapshot())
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
