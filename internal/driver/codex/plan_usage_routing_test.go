package codex

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type localEventSink struct {
	mu      sync.Mutex
	events  []domain.NewStreamEvent
	streams []domain.Stream
}

func (s *localEventSink) OnEvent(_ context.Context, ev domain.NewStreamEvent) error {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
	return nil
}

func (s *localEventSink) OnStreamUpsert(_ context.Context, st domain.Stream) error {
	s.mu.Lock()
	s.streams = append(s.streams, st)
	s.mu.Unlock()
	return nil
}

func (s *localEventSink) OnDialogOpen(context.Context, domain.Dialog) error { return nil }
func (s *localEventSink) OnDialogCancel(context.Context, string) error      { return nil }
func (s *localEventSink) OnProcessExit(context.Context, int64, error)       {}

func (s *localEventSink) snapshotEvents() []domain.NewStreamEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.NewStreamEvent(nil), s.events...)
}

func mustMarshalRaw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

func TestAsyncQuestionRoutingBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, thread, turn, delivery, questions, want string
	}{
		{"status update", "root", "turn", "async", "null", "plain text"},
		{"empty list", "root", "turn", "async", "[]", "plain text"},
		{"malformed", "root", "turn", "async", `[{"title":""}]`, "plain text"},
		{"ordinary message", "root", "turn", "", `[{"title":"Which?"}]`, "plain text"},
		{"child", "child", "turn", "async", `[{"title":"Which?"}]`, "plain text"},
		{"old turn", "root", "old", "async", `[{"title":"Which?"}]`, "plain text"},
		{"secret", "root", "turn", "async", `[{"title":"Which?","is_secret":true}]`, secretQuestionRejectionMsg},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := &localEventSink{}
			sink := &dialogCaptureSink{DriverEventSink: events}
			sess := newSession(Config{}, domain.LaunchSpec{}, sink)
			sess.setNativeThread("root", "model")
			sess.activeTurn = &turnBinding{nativeID: "turn"}
			sess.streamByThread["child"] = "child"
			sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
				"threadId": tc.thread, "turnId": tc.turn,
				"item": map[string]any{
					"type": "agentMessage", "id": "call", "text": "plain text",
					"delivery": tc.delivery, "questions": json.RawMessage(tc.questions),
				},
			}))
			got := events.snapshotEvents()
			var msg domain.MessageEventPayload
			if len(sink.dialogs) != 0 || len(got) != 1 || json.Unmarshal(got[0].PayloadJSON, &msg) != nil || msg.Text != tc.want {
				t.Fatalf("unexpected routing: dialogs=%v events=%v", sink.dialogs, got)
			}
		})
	}
}

func TestCodexPlanMessagePhaseRoutingAndScopedToolCalls(t *testing.T) {
	t.Parallel()
	sink := &localEventSink{}
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "s-1"}, sink)
	sess.setNativeThread("thread-root", "gpt-6.2-astra")
	sess.activeTurn = &turnBinding{localTurnID: "turn-root-1", nativeID: "native-turn-1", done: make(chan struct{})}
	sess.nativeTurnToCanonical["native-turn-1"] = "turn-root-1"

	// Register child thread via thread/started with known parent.
	sess.handleNotification("thread/started", mustMarshalRaw(t, map[string]any{
		"thread": map[string]any{"id": "thread-child", "parentThreadId": "thread-root", "name": "Worker"},
	}))
	// Foreign child whose parent is unknown must NOT attach to root.
	sess.handleNotification("thread/started", mustMarshalRaw(t, map[string]any{
		"thread": map[string]any{"id": "thread-orphan", "parentThreadId": "thread-foreign", "name": "Foreign"},
	}))

	// Unknown foreign thread events must NOT leak onto root.
	sess.handleNotification("item/agentMessage/delta", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-foreign", "turnId": "t-f", "itemId": "m-f", "delta": "foreign-leak",
	}))
	sess.handleNotification("item/commandExecution/outputDelta", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-foreign", "turnId": "t-f", "itemId": "shared-cmd", "delta": "foreign-out",
	}))
	sess.handleNotification("turn/plan/updated", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-foreign", "turnId": "t-f", "plan": []map[string]any{{"step": "Foreign", "status": "pending"}},
	}))

	// Plain-text plan item must NOT emit a structured plan event.
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "native-turn-1",
		"item": map[string]any{"type": "plan", "id": "plan-text-1", "text": "1. Do X\n2. Do Y"},
	}))

	// Structured turn/plan/updated populates plan, then explicit empty array clears it.
	sess.handleNotification("turn/plan/updated", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "native-turn-1", "explanation": "Plan v1",
		"plan": []map[string]any{
			{"id": "p1", "step": "Check files", "status": "completed"},
			{"id": "p2", "step": "Run tests", "status": "inProgress"},
			{"id": "p3", "step": "Dropped", "status": "cancelled"},
		},
	}))
	sess.handleNotification("turn/plan/updated", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "native-turn-1", "plan": []any{},
	}))

	// agentMessage delta and completed preserve MessageID and Phase.
	sess.handleNotification("item/agentMessage/delta", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "native-turn-1", "itemId": "msg-7", "delta": "Thinking aloud",
	}))
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "native-turn-1",
		"item": map[string]any{"type": "agentMessage", "id": "msg-7", "text": "Thinking aloud", "phase": "commentary"},
	}))
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "native-turn-1",
		"item": map[string]any{"type": "agentMessage", "id": "msg-8", "text": "Final result", "phase": "final_answer"},
	}))

	// Same toolCallId "shared-cmd" on root vs child must NOT collide in toolCalls map.
	rootStartMs := int64(1796639483126)
	sess.handleNotification("item/started", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "native-turn-1",
		"item": map[string]any{"type": "commandExecution", "id": "shared-cmd", "command": "echo root", "status": "inProgress", "startedAtMs": rootStartMs},
	}))
	sess.handleNotification("item/commandExecution/outputDelta", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "native-turn-1", "itemId": "shared-cmd", "delta": "root-line\n",
	}))
	// Child emits delta WITHOUT item/started -> must not inherit root output or root StartedAt.
	sess.handleNotification("item/commandExecution/outputDelta", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-child", "turnId": "child-turn-1", "itemId": "shared-cmd", "delta": "child-line\n",
	}))
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "native-turn-1",
		"item": map[string]any{"type": "commandExecution", "id": "shared-cmd", "command": "echo root", "status": "completed", "exitCode": 0},
	}))

	// collabAgentToolCall carries structured ChildOutcomes including message and normalized reason.
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "native-turn-1",
		"item": map[string]any{
			"type":              "collabAgentToolCall",
			"id":                "wait-1",
			"tool":              "wait",
			"status":            "completed",
			"receiverThreadIds": []string{"thread-child", "thread-missing"},
			"agentsStates": map[string]any{
				"thread-child":   map[string]any{"status": "completed", "message": "**PASS — done**"},
				"thread-missing": map[string]any{"status": "notFound"},
			},
		},
	}))

	events := sink.snapshotEvents()
	var plans []domain.PlanEventPayload
	var messages []domain.MessageEventPayload
	var rootCmdCompleted *domain.ToolCallEventPayload
	var childCmdDelta *domain.ToolCallEventPayload
	var collabTool *domain.ToolCallEventPayload

	for _, ev := range events {
		if ev.StreamID == "thread-foreign" || ev.StreamID == "thread-orphan" {
			t.Fatalf("unexpected event for foreign thread: %+v", ev)
		}
		switch ev.Kind {
		case domain.StreamEventKindPlan:
			var p domain.PlanEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			plans = append(plans, p)
		case domain.StreamEventKindMessage:
			var m domain.MessageEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &m); err != nil {
				t.Fatal(err)
			}
			if m.Text == "foreign-leak" {
				t.Fatalf("foreign thread text leaked to stream %q", ev.StreamID)
			}
			messages = append(messages, m)
		case domain.StreamEventKindToolCall:
			var tc domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
				t.Fatal(err)
			}
			if ev.StreamID == "root" && tc.ToolCallID == "shared-cmd" && tc.Status == domain.ToolCallStatusCompleted {
				cp := tc
				rootCmdCompleted = &cp
			}
			if ev.StreamID == "thread-child" && tc.ToolCallID == "shared-cmd" {
				cp := tc
				childCmdDelta = &cp
			}
			if tc.ToolCallID == "wait-1" {
				cp := tc
				collabTool = &cp
			}
		}
	}

	if len(plans) != 2 {
		t.Fatalf("plans count = %d, want 2: %+v", len(plans), plans)
	}
	if plans[0].Explanation != "Plan v1" || len(plans[0].Entries) != 3 ||
		plans[0].Entries[0].Status != domain.PlanEntryStatusCompleted ||
		plans[0].Entries[1].Status != domain.PlanEntryStatusInProgress ||
		plans[0].Entries[2].Status != domain.PlanEntryStatusCancelled {
		t.Fatalf("unexpected first plan: %+v", plans[0])
	}
	if plans[1].Entries == nil || len(plans[1].Entries) != 0 {
		t.Fatalf("expected explicit empty plan clear, got %+v", plans[1])
	}

	if len(messages) != 3 ||
		messages[0].MessageID != "msg-7" || !messages[0].Delta ||
		messages[1].MessageID != "msg-7" || messages[1].Phase != domain.MessagePhaseCommentary ||
		messages[2].MessageID != "msg-8" || messages[2].Phase != domain.MessagePhaseFinalAnswer {
		t.Fatalf("unexpected messages: %+v", messages)
	}

	if rootCmdCompleted == nil || rootCmdCompleted.Output != "root-line\n" ||
		rootCmdCompleted.StartedAt == nil || !rootCmdCompleted.StartedAt.Equal(time.UnixMilli(rootStartMs).UTC()) {
		t.Fatalf("unexpected root command completion: %+v", rootCmdCompleted)
	}
	if childCmdDelta == nil || childCmdDelta.Output != "child-line\n" || childCmdDelta.StartedAt != nil {
		t.Fatalf("child command delta collided or fabricated StartedAt: %+v", childCmdDelta)
	}

	if collabTool == nil || collabTool.ChildStreamID != "thread-child" || len(collabTool.ChildOutcomes) != 2 ||
		collabTool.ChildOutcomes[0].Message != "**PASS — done**" || collabTool.ChildOutcomes[0].Status != domain.StreamStatusCompleted ||
		collabTool.ChildOutcomes[1].ChildStreamID != "thread-missing" || collabTool.ChildOutcomes[1].Reason != "not_found" {
		t.Fatalf("unexpected collab tool outcomes: %+v", collabTool)
	}
}

func TestCodexTokenUsageHonestTurnDeltaAndDedup(t *testing.T) {
	t.Parallel()
	sink := &localEventSink{}
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "s-1"}, sink)
	sess.setNativeThread("thread-root", "gpt-6.2-astra")

	// Turn 1: 3 requests with cumulative total and duplicate final notification.
	sess.activeTurn = &turnBinding{localTurnID: "turn-1", nativeID: "nt-1", done: make(chan struct{})}
	sess.nativeTurnToCanonical["nt-1"] = "turn-1"
	sendUsage := func(turnID string, total, last map[string]any, ctxWin int64) {
		tu := map[string]any{}
		if total != nil {
			tu["total"] = total
		}
		if last != nil {
			tu["last"] = last
		}
		if ctxWin > 0 {
			tu["modelContextWindow"] = ctxWin
		}
		sess.handleNotification("thread/tokenUsage/updated", mustMarshalRaw(t, map[string]any{
			"threadId": "thread-root", "turnId": turnID, "tokenUsage": tu,
		}))
	}

	sendUsage("nt-1",
		map[string]any{"inputTokens": 17444, "cachedInputTokens": 13696, "cacheWriteInputTokens": 0, "outputTokens": 70, "totalTokens": 17514},
		map[string]any{"inputTokens": 17444, "cachedInputTokens": 13696, "cacheWriteInputTokens": 0, "outputTokens": 70, "totalTokens": 17514},
		258400,
	)
	sendUsage("nt-1",
		map[string]any{"inputTokens": 52592, "cachedInputTokens": 48512, "cacheWriteInputTokens": 0, "outputTokens": 92, "totalTokens": 52684},
		map[string]any{"inputTokens": 17614, "cachedInputTokens": 17408, "cacheWriteInputTokens": 0, "outputTokens": 7, "totalTokens": 17621},
		258400,
	)
	// Re-delivered identical notification must not double count.
	sendUsage("nt-1",
		map[string]any{"inputTokens": 52592, "cachedInputTokens": 48512, "cacheWriteInputTokens": 0, "outputTokens": 92, "totalTokens": 52684},
		map[string]any{"inputTokens": 17614, "cachedInputTokens": 17408, "cacheWriteInputTokens": 0, "outputTokens": 7, "totalTokens": 17621},
		258400,
	)
	sess.handleNotification("turn/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turn": map[string]any{"id": "nt-1", "status": "completed"},
	}))

	// Turn 2: cumulative total continues from Turn 1 -> delta must equal Turn 2's actual spend.
	sess.activeTurn = &turnBinding{localTurnID: "turn-2", nativeID: "nt-2", done: make(chan struct{})}
	sess.nativeTurnToCanonical["nt-2"] = "turn-2"
	sendUsage("nt-2",
		map[string]any{"inputTokens": 105862, "cachedInputTokens": 100992, "cacheWriteInputTokens": 0, "outputTokens": 170, "totalTokens": 106032},
		map[string]any{"inputTokens": 17833, "cachedInputTokens": 17536, "cacheWriteInputTokens": 0, "outputTokens": 7, "totalTokens": 17840},
		258400,
	)
	sess.handleNotification("turn/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turn": map[string]any{"id": "nt-2", "status": "completed"},
	}))

	// Turn 3: last-only update reports UsageScope=request.
	sess.activeTurn = &turnBinding{localTurnID: "turn-3", nativeID: "nt-3", done: make(chan struct{})}
	sess.nativeTurnToCanonical["nt-3"] = "turn-3"
	sendUsage("nt-3",
		nil,
		map[string]any{"inputTokens": 500, "outputTokens": 25},
		0,
	)
	sess.handleNotification("turn/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turn": map[string]any{"id": "nt-3", "status": "completed"},
	}))

	var turns []domain.TurnEventPayload
	for _, ev := range sink.snapshotEvents() {
		if ev.Kind == domain.StreamEventKindTurn {
			var p domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			turns = append(turns, p)
		}
	}
	if len(turns) != 3 {
		t.Fatalf("turns = %d, want 3", len(turns))
	}
	u1 := turns[0].Usage
	if u1 == nil || u1.UsageScope != domain.TokenUsageScopeTurn ||
		u1.InputTokens != 52592 || u1.OutputTokens != 92 ||
		u1.TotalTokens == nil || *u1.TotalTokens != 52684 ||
		u1.CacheWriteTokens == nil || *u1.CacheWriteTokens != 0 ||
		u1.ContextUsed == nil || *u1.ContextUsed != 17621 ||
		u1.ContextLimit == nil || *u1.ContextLimit != 258400 {
		t.Fatalf("unexpected turn 1 usage: %+v", u1)
	}
	u2 := turns[1].Usage
	if u2 == nil || u2.UsageScope != domain.TokenUsageScopeTurn ||
		u2.InputTokens != 53270 || u2.OutputTokens != 78 ||
		u2.TotalTokens == nil || *u2.TotalTokens != 53348 ||
		u2.ContextUsed == nil || *u2.ContextUsed != 17840 {
		t.Fatalf("unexpected turn 2 usage: %+v", u2)
	}
	u3 := turns[2].Usage
	if u3 == nil || u3.UsageScope != domain.TokenUsageScopeRequest ||
		u3.InputTokens != 500 || u3.OutputTokens != 25 ||
		u3.CacheReadTokens != nil || u3.ContextUsed != nil || u3.ContextLimit != nil {
		t.Fatalf("unexpected turn 3 usage: %+v", u3)
	}
	if turns[0].OutcomeConfidence != domain.TurnOutcomeConfidenceConfirmed {
		t.Fatalf("turn 1 outcomeConfidence = %q, want confirmed", turns[0].OutcomeConfidence)
	}
}

func TestCodexSubagentLifecycleNeverSticksRunning(t *testing.T) {
	t.Parallel()
	sink := &localEventSink{}
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-sub-lifecycle"}, sink)
	sess.setNativeThread("thread-root", "gpt-5.3-codex")

	// 1. Late thread/started after collab wait(completed) must not flip child back to running.
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "t-1",
		"item": map[string]any{
			"type": "collabAgentToolCall", "id": "wait-1", "tool": "wait", "status": "completed",
			"receiverThreadIds": []string{"child-done"},
			"agentsStates":      map[string]any{"child-done": map[string]any{"status": "completed"}},
		},
	}))
	sess.handleNotification("thread/started", mustMarshalRaw(t, map[string]any{
		"thread": map[string]any{"id": "child-done", "parentThreadId": "thread-root", "name": "Worker"},
	}))

	// 2. thread/status/changed -> idle transitions a running subagent to completed.
	sess.handleNotification("thread/started", mustMarshalRaw(t, map[string]any{
		"thread": map[string]any{"id": "child-idle", "parentThreadId": "thread-root", "name": "Reviewer"},
	}))
	sess.handleNotification("thread/status/changed", mustMarshalRaw(t, map[string]any{
		"threadId": "child-idle", "status": map[string]any{"type": "idle"},
	}))

	// 3. closeAgent without agentsStates transitions a running subagent to interrupted,
	//    but does not clobber an already-completed subagent or create an unknown stream.
	sess.handleNotification("thread/started", mustMarshalRaw(t, map[string]any{
		"thread": map[string]any{"id": "child-closed", "parentThreadId": "thread-root", "name": "Closer"},
	}))
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "t-1",
		"item": map[string]any{
			"type": "collabAgentToolCall", "id": "close-1", "tool": "closeAgent", "status": "completed",
			"receiverThreadIds": []string{"child-closed", "child-done", "child-unknown"},
		},
	}))

	// 4. subAgentActivity failed/shutdown maps to failed/interrupted rather than running.
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "t-1",
		"item": map[string]any{
			"type": "subAgentActivity", "id": "act-1", "kind": "failed",
			"agentThreadId": "child-fail", "agentPath": "Failer",
		},
	}))

	// 5. thread/closed transitions a running subagent to interrupted.
	sess.handleNotification("thread/started", mustMarshalRaw(t, map[string]any{
		"thread": map[string]any{"id": "child-tclosed", "parentThreadId": "thread-root", "name": "Closing"},
	}))
	sess.handleNotification("thread/closed", mustMarshalRaw(t, map[string]any{
		"threadId": "child-tclosed",
	}))

	latest := make(map[string]domain.StreamStatus)
	sink.mu.Lock()
	for _, st := range sink.streams {
		latest[st.ID] = st.Status
	}
	sink.mu.Unlock()

	want := map[string]domain.StreamStatus{
		"child-done":    domain.StreamStatusCompleted,
		"child-idle":    domain.StreamStatusCompleted,
		"child-closed":  domain.StreamStatusInterrupted,
		"child-fail":    domain.StreamStatusFailed,
		"child-tclosed": domain.StreamStatusInterrupted,
	}
	for id, wantStatus := range want {
		if got := latest[id]; got != wantStatus {
			t.Errorf("subagent %s final status = %q, want %q", id, got, wantStatus)
		}
	}
	if _, created := latest["child-unknown"]; created {
		t.Errorf("closeAgent must not create unknown subagent stream, got %+v", latest)
	}

	// 6. Subagent activity, collab calls, or thread/started referencing the root
	//    session's native thread (/root) must never register a subagent stream.
	sess.handleNotification("thread/started", mustMarshalRaw(t, map[string]any{
		"thread": map[string]any{"id": "child-reporter", "parentThreadId": "thread-root", "name": "/root/drivers"},
	}))
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "child-reporter", "turnId": "child-turn-1",
		"item": map[string]any{
			"type": "subAgentActivity", "id": "act-root", "kind": "running",
			"agentThreadId": "thread-root", "agentPath": "/root",
		},
	}))
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "child-reporter", "turnId": "child-turn-1",
		"item": map[string]any{
			"type": "collabAgentToolCall", "id": "send-root", "tool": "sendInput", "status": "completed",
			"receiverThreadIds": []string{"thread-root"},
			"agentsStates":      map[string]any{"thread-root": map[string]any{"status": "running"}},
		},
	}))
	sess.handleNotification("thread/started", mustMarshalRaw(t, map[string]any{
		"thread": map[string]any{"id": "thread-root", "parentThreadId": "child-reporter", "name": "/root"},
	}))

	sink.mu.Lock()
	defer sink.mu.Unlock()
	for _, st := range sink.streams {
		if st.ID == "thread-root" {
			t.Fatalf("root native thread must never be registered as a subagent stream: %+v", st)
		}
	}
	for _, ev := range sink.events {
		if ev.Kind != domain.StreamEventKindToolCall {
			continue
		}
		var tc domain.ToolCallEventPayload
		if json.Unmarshal(ev.PayloadJSON, &tc) == nil && tc.ToolCallID == "send-root" {
			if tc.ChildStreamID == "thread-root" {
				t.Fatalf("collab call targeting root must not link ChildStreamID to root thread: %+v", tc)
			}
			if len(tc.ChildOutcomes) != 0 {
				t.Fatalf("collab call targeting root must not emit root as child outcome: %+v", tc.ChildOutcomes)
			}
		}
	}
}

func TestCodexToolOutputDeltaThrottlesAndOmitsRepeatedArguments(t *testing.T) {
	t.Parallel()
	sink := &localEventSink{}
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "s-throttle"}, sink)
	sess.setNativeThread("thread-root", "gpt-6.2-astra")
	sess.activeTurn = &turnBinding{localTurnID: "t-throttle", nativeID: "t-throttle", done: make(chan struct{})}
	sess.nativeTurnToCanonical["t-throttle"] = "t-throttle"

	sess.handleNotification("item/started", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "t-throttle",
		"item": map[string]any{
			"type":    "commandExecution",
			"id":      "cmd-noisy",
			"command": "echo big-command",
			"status":  "inProgress",
		},
	}))
	for i := 0; i < 20; i++ {
		sess.handleNotification("item/commandExecution/outputDelta", mustMarshalRaw(t, map[string]any{
			"threadId": "thread-root", "turnId": "t-throttle", "itemId": "cmd-noisy", "delta": "line\n",
		}))
	}
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "t-throttle",
		"item": map[string]any{
			"type":     "commandExecution",
			"id":       "cmd-noisy",
			"command":  "echo big-command",
			"status":   "completed",
			"exitCode": 0,
		},
	}))

	var runningEvents []domain.ToolCallEventPayload
	var completed *domain.ToolCallEventPayload
	for _, ev := range sink.snapshotEvents() {
		if ev.Kind != domain.StreamEventKindToolCall {
			continue
		}
		var tc domain.ToolCallEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
			t.Fatal(err)
		}
		if tc.ToolCallID != "cmd-noisy" {
			continue
		}
		switch tc.Status {
		case domain.ToolCallStatusRunning:
			runningEvents = append(runningEvents, tc)
		case domain.ToolCallStatusCompleted:
			cp := tc
			completed = &cp
		}
	}

	// item/started + 1 immediate delta; rapid subsequent deltas within 250ms are throttled.
	if len(runningEvents) != 2 {
		t.Fatalf("running tool_call events = %d, want 2 (started + first delta)", len(runningEvents))
	}
	if runningEvents[0].RawArguments == "" || runningEvents[0].Summary == "" {
		t.Fatalf("item/started must carry rawArguments and summary: %+v", runningEvents[0])
	}
	if runningEvents[1].RawArguments != "" || runningEvents[1].Summary != "" {
		t.Fatalf("intermediate outputDelta after item/started must omit repeated rawArguments/summary: %+v", runningEvents[1])
	}
	if runningEvents[1].Output != "line\n" {
		t.Fatalf("first delta output = %q, want %q", runningEvents[1].Output, "line\n")
	}
	if completed == nil {
		t.Fatal("missing completed tool_call event")
	}
	if gotLines := strings.Count(completed.Output, "line\n"); gotLines != 20 {
		t.Fatalf("completed accumulated output lines = %d, want 20", gotLines)
	}
}

func TestCodexBoundsToolArgumentsSummaryAndSkipsEmptyReasoning(t *testing.T) {
	t.Parallel()
	sink := &localEventSink{}
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "s-bounds"}, sink)
	sess.setNativeThread("thread-root", "gpt-6.3-astra")
	sess.activeTurn = &turnBinding{localTurnID: "t-bounds", nativeID: "t-bounds", done: make(chan struct{})}
	sess.nativeTurnToCanonical["t-bounds"] = "t-bounds"

	// 1. Standalone empty reasoning (no deltas) emits 0 thinking events.
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "t-bounds",
		"item": map[string]any{"type": "reasoning", "id": "r-empty", "summary": []string{}, "content": []string{}},
	}))
	// 2. Streamed reasoning delta followed by empty completed item still emits the closing marker.
	sess.handleNotification("item/reasoning/summaryTextDelta", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "t-bounds", "itemId": "r-stream", "delta": "thinking...",
	}))
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "t-bounds",
		"item": map[string]any{"type": "reasoning", "id": "r-stream", "summary": []string{}, "content": []string{}},
	}))
	// 3. Oversized bash commandExecution bounds Summary and keeps valid JSON RawArguments within budget.
	hugeCmd := strings.Repeat("echo привет && ", 5000)
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "t-bounds",
		"item": map[string]any{
			"type":           "commandExecution",
			"id":             "cmd-huge",
			"command":        hugeCmd,
			"cwd":            "/repo",
			"status":         "completed",
			"commandActions": []map[string]any{{"type": "run", "command": hugeCmd}},
		},
	}))
	// 3b. Escape-dense bash command (<>&") still produces valid JSON strictly within maxCommandRawArgsBytes.
	escapeDenseCmd := strings.Repeat(`<>&"`+"\n", 4000)
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "t-bounds",
		"item": map[string]any{
			"type":    "commandExecution",
			"id":      "cmd-escape-dense",
			"command": escapeDenseCmd,
			"cwd":     "/repo",
			"status":  "completed",
		},
	}))
	// 4. Oversized fileChange and mcpToolCall bound RawArguments to maxToolOutputBytes.
	hugeDiff := strings.Repeat("+line\n", 40000)
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "t-bounds",
		"item": map[string]any{
			"type":   "fileChange",
			"id":     "fc-huge",
			"status": "completed",
			"changes": []map[string]any{
				{"path": "big.txt", "kind": "update", "diff": hugeDiff},
			},
		},
	}))
	sess.handleNotification("item/completed", mustMarshalRaw(t, map[string]any{
		"threadId": "thread-root", "turnId": "t-bounds",
		"item": map[string]any{
			"type":      "mcpToolCall",
			"id":        "mcp-huge",
			"server":    "srv",
			"tool":      "op",
			"status":    "completed",
			"arguments": map[string]string{"blob": strings.Repeat("a", maxToolOutputBytes+1024)},
		},
	}))

	var thinkingEvents []domain.ThinkingEventPayload
	tools := map[string]domain.ToolCallEventPayload{}
	for _, ev := range sink.snapshotEvents() {
		switch ev.Kind {
		case domain.StreamEventKindThinking:
			var th domain.ThinkingEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &th); err != nil {
				t.Fatal(err)
			}
			thinkingEvents = append(thinkingEvents, th)
		case domain.StreamEventKindToolCall:
			var tc domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
				t.Fatal(err)
			}
			tools[tc.ToolCallID] = tc
		}
	}

	if len(thinkingEvents) != 2 || !thinkingEvents[0].Delta || thinkingEvents[0].Text != "thinking..." || !thinkingEvents[1].Finished {
		t.Fatalf("thinkingEvents = %+v, want [delta:'thinking...', finished closing marker] (no standalone empty reasoning)", thinkingEvents)
	}
	cmdTC := tools["cmd-huge"]
	if len(cmdTC.Summary) > maxToolSummaryBytes || len(cmdTC.RawArguments) > maxCommandRawArgsBytes || !json.Valid([]byte(cmdTC.RawArguments)) {
		t.Fatalf("cmd-huge bounds failed: summaryLen=%d rawArgsLen=%d validJSON=%v", len(cmdTC.Summary), len(cmdTC.RawArguments), json.Valid([]byte(cmdTC.RawArguments)))
	}
	escTC := tools["cmd-escape-dense"]
	if len(escTC.Summary) > maxToolSummaryBytes || len(escTC.RawArguments) > maxCommandRawArgsBytes || !json.Valid([]byte(escTC.RawArguments)) {
		t.Fatalf("cmd-escape-dense bounds failed: summaryLen=%d rawArgsLen=%d validJSON=%v", len(escTC.Summary), len(escTC.RawArguments), json.Valid([]byte(escTC.RawArguments)))
	}
	if len(tools["fc-huge"].RawArguments) > maxToolOutputBytes {
		t.Fatalf("fc-huge RawArguments len=%d, want <= %d", len(tools["fc-huge"].RawArguments), maxToolOutputBytes)
	}
	if len(tools["mcp-huge"].RawArguments) > maxToolOutputBytes {
		t.Fatalf("mcp-huge RawArguments len=%d, want <= %d", len(tools["mcp-huge"].RawArguments), maxToolOutputBytes)
	}
}
