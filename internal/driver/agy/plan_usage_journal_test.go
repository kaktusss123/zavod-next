package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestAgyPlanUpdateStepsAndContextUsage(t *testing.T) {
	t.Parallel()
	sink := recordingSink()
	s := newSession(Config{}, domain.LaunchSpec{SessionID: "s-1"}, sink, "")
	s.nativeID = "native-1"
	s.turn = &activeTurn{
		id:         "turn-1",
		cancelWait: func() {},
		tools:      make(map[string]toolSnapshot),
	}

	notify := func(update map[string]any) {
		raw, err := json.Marshal(map[string]any{"sessionId": "native-1", "update": update})
		if err != nil {
			t.Fatal(err)
		}
		s.handleNotification("session/update", raw)
	}

	// 1. Confirmed zero context usage (used=0, size=1048576) preserved distinctly from unknown.
	notify(map[string]any{"sessionUpdate": "usage_update", "used": 0, "size": 1048576})
	// Invalid size=0 must not overwrite valid pair.
	notify(map[string]any{"sessionUpdate": "usage_update", "used": 999, "size": 0})
	if s.turn.contextUsed == nil || *s.turn.contextUsed != 0 || s.turn.contextLimit == nil || *s.turn.contextLimit != 1048576 {
		t.Fatalf("context pair corrupted: used=%v limit=%v", s.turn.contextUsed, s.turn.contextLimit)
	}

	// 2. update_steps in_progress must NOT emit plan; completed emits plan with ToolCallID.
	notify(map[string]any{
		"sessionUpdate": "tool_call", "toolCallId": "us-1", "name": "update_steps", "status": "in_progress",
		"rawInput": map[string]any{"steps": []map[string]any{
			{"title": "Step A", "status": "in_progress"},
			{"title": "Step B", "status": "pending"},
		}},
	})
	// Partial update omitting rawInput still emits plan on completed.
	notify(map[string]any{
		"sessionUpdate": "tool_call_update", "toolCallId": "us-1", "status": "completed",
	})

	// 3. Failed update_steps with empty steps MUST NOT clear the plan.
	notify(map[string]any{
		"sessionUpdate": "tool_call", "toolCallId": "us-2", "name": "update_steps", "status": "in_progress",
		"rawInput": map[string]any{"steps": []any{}},
	})
	notify(map[string]any{
		"sessionUpdate": "tool_call_update", "toolCallId": "us-2", "status": "failed",
	})

	// 4. Explicit ACP plan update with empty entries emits explicit clear.
	notify(map[string]any{"sessionUpdate": "plan", "entries": []any{}})

	// 5. Tool clock semantics: in_progress -> pending clears StartedAt -> resumed in_progress sets fresh StartedAt.
	notify(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "cmd-1", "name": "run_command", "status": "in_progress"})
	notify(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "cmd-1", "status": "pending"})
	time.Sleep(5 * time.Millisecond)
	notify(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "cmd-1", "status": "in_progress"})
	notify(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "cmd-1", "status": "cancelled"})

	// 6. Two disjoint session/prompt responses accumulate without losing the first request.
	in1, out1, cr1, cw1, tot1 := int64(9881), int64(173), int64(0), int64(0), int64(10054)
	in2, out2, cr2, cw2, tot2 := int64(2346), int64(37), int64(7824), int64(0), int64(10207)
	s.turn.recordOutcome(true, promptOutcome{
		turnPayload: domain.TurnEventPayload{Status: domain.TurnStatusCompleted},
		stopReason:  "end_turn",
		usage: usageWire{
			InputTokens: &in1, OutputTokens: &out1,
			CachedReadTokens: &cr1, CachedWriteTokens: &cw1, TotalTokens: &tot1,
		},
	})
	s.turn.recordOutcome(false, promptOutcome{
		turnPayload: domain.TurnEventPayload{Status: domain.TurnStatusCompleted},
		stopReason:  "end_turn",
		usage: usageWire{
			InputTokens: &in2, OutputTokens: &out2,
			CachedReadTokens: &cr2, CachedWriteTokens: &cw2, TotalTokens: &tot2,
		},
	})
	finalUsage := s.turn.finalUsage()
	if finalUsage == nil || finalUsage.InputTokens != 12227 || finalUsage.OutputTokens != 210 ||
		finalUsage.CacheReadTokens == nil || *finalUsage.CacheReadTokens != 7824 ||
		finalUsage.CacheWriteTokens == nil || *finalUsage.CacheWriteTokens != 0 ||
		finalUsage.TotalTokens == nil || *finalUsage.TotalTokens != 20261 ||
		finalUsage.ContextUsed == nil || *finalUsage.ContextUsed != 0 ||
		finalUsage.ContextLimit == nil || *finalUsage.ContextLimit != 1048576 ||
		finalUsage.UsageScope != domain.TokenUsageScopeTurn {
		t.Fatalf("unexpected accumulated agy usage: %+v", finalUsage)
	}

	var plans []domain.PlanEventPayload
	var cmdEvents []domain.ToolCallEventPayload
	for len(sink.events) > 0 {
		ev := <-sink.events
		switch ev.Kind {
		case domain.StreamEventKindPlan:
			var p domain.PlanEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			plans = append(plans, p)
		case domain.StreamEventKindToolCall:
			var tc domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
				t.Fatal(err)
			}
			if tc.ToolCallID == "cmd-1" {
				cmdEvents = append(cmdEvents, tc)
			}
		}
	}

	if len(plans) != 2 {
		t.Fatalf("plans = %d, want 2: %+v", len(plans), plans)
	}
	if plans[0].ToolCallID != "us-1" || len(plans[0].Entries) != 2 ||
		plans[0].Entries[0].Text != "Step A" || plans[0].Entries[0].Status != domain.PlanEntryStatusInProgress {
		t.Fatalf("unexpected first plan: %+v", plans[0])
	}
	if plans[1].Entries == nil || len(plans[1].Entries) != 0 {
		t.Fatalf("expected explicit empty clear in second plan, got %+v", plans[1])
	}

	if len(cmdEvents) != 4 {
		t.Fatalf("cmdEvents = %d, want 4", len(cmdEvents))
	}
	if cmdEvents[0].StartedAt == nil || cmdEvents[1].StartedAt != nil ||
		cmdEvents[2].StartedAt == nil || !cmdEvents[2].StartedAt.After(*cmdEvents[0].StartedAt) ||
		cmdEvents[3].Status != domain.ToolCallStatusFailed || cmdEvents[3].StatusReason != "cancelled" ||
		cmdEvents[3].StartedAt == nil || !cmdEvents[3].StartedAt.Equal(*cmdEvents[2].StartedAt) {
		t.Fatalf("unexpected cmd lifecycle: %+v", cmdEvents)
	}
}

func TestAgyChildJournalConfidenceMultiTurnCancellationAndParentDiscovery(t *testing.T) {
	t.Parallel()
	appDir := t.TempDir()
	parentDir := filepath.Join(appDir, "brain", "parent-conv", ".system_generated", "logs")
	if err := os.MkdirAll(parentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	parentLog := filepath.Join(parentDir, "transcript.jsonl")
	parentContent := "" +
		// Prose outside invoke_subagent must be ignored.
		`{"type":"GENERIC","content":"Created the following subagent: {\"conversationId\":\"unverified-child\"}"}` + "\n" +
		// Real invoke_subagent followed by creation envelope (logAbsoluteUri must be ignored).
		`{"type":"PLANNER_RESPONSE","source":"MODEL","tool_calls":[{"name":"invoke_subagent"}]}` + "\n" +
		`{"type":"GENERIC","content":"Created At: 2026-01-01\nCreated the following subagent: {\"conversationId\":\"child-verified\",\"logAbsoluteUri\":\"/etc/passwd\"}"}` + "\n" +
		// Self reference must be ignored.
		`{"type":"PLANNER_RESPONSE","source":"MODEL","tool_calls":[{"name":"invoke_subagent"}]}` + "\n" +
		`{"type":"GENERIC","content":"Created the following subagent: {\"conversationId\":\"parent-conv\"}"}` + "\n"
	if err := os.WriteFile(parentLog, []byte(parentContent), 0o600); err != nil {
		t.Fatal(err)
	}

	discovered := discoverParentJournalChildSpecsFrom(appDir, "parent-conv", 0)
	if len(discovered) != 1 || discovered[0].id != "child-verified" {
		t.Fatalf("discovered = %+v, want only child-verified", discovered)
	}

	// Test multi-turn child journal: unclosed turn 1 rotates on turn 2 user boundary,
	// cancelled tool preserves StatusReason="cancelled", cancelled planner ends as interrupted+observed.
	sink := recordingSink()
	s := newSession(Config{}, domain.LaunchSpec{SessionID: "s-1", LaunchAttemptID: 3}, sink, appDir)
	child := childJournal{session: s, streamID: "agy-child-verified"}
	child.beginTurn(t.Context())

	lines := []string{
		`{"type":"USER_INPUT","content":"first request"}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"id":"t1","name":"run_command"}]}`,
		`{"type":"TOOL_RESULT","call_id":"t1","status":"CANCELLED","content":"aborted"}`,
		// Turn 1 had no final assistant text; turn 2 USER_INPUT must close turn 1 and open turn 2.
		`{"type":"USER_INPUT","content":"second request"}`,
		`{"type":"PLANNER_RESPONSE","status":"CANCELLED","response":"stopped early"}`,
	}
	for _, line := range lines {
		if err := child.apply(t.Context(), []byte(line)); err != nil {
			t.Fatalf("apply(%s): %v", line, err)
		}
	}

	var turns []domain.NewStreamEvent
	var tools []domain.ToolCallEventPayload
	for len(sink.events) > 0 {
		ev := <-sink.events
		switch ev.Kind {
		case domain.StreamEventKindTurn:
			turns = append(turns, ev)
		case domain.StreamEventKindToolCall:
			var tc domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
				t.Fatal(err)
			}
			tools = append(tools, tc)
		}
	}

	if len(turns) != 4 {
		t.Fatalf("expected 4 turn events (start1, end1, start2, end2), got %d", len(turns))
	}
	var end1, end2 domain.TurnEventPayload
	_ = json.Unmarshal(turns[1].PayloadJSON, &end1)
	_ = json.Unmarshal(turns[3].PayloadJSON, &end2)
	if turns[0].TurnID == turns[2].TurnID {
		t.Fatalf("turn 1 and turn 2 collided on same turnID %q", turns[0].TurnID)
	}
	if end1.Status != domain.TurnStatusCompleted || end1.OutcomeConfidence != domain.TurnOutcomeConfidenceObserved {
		t.Fatalf("unexpected end1: %+v", end1)
	}
	if end2.Status != domain.TurnStatusInterrupted || end2.ErrorCode != "cancelled" || end2.OutcomeConfidence != domain.TurnOutcomeConfidenceObserved {
		t.Fatalf("unexpected end2: %+v", end2)
	}
	if len(tools) != 2 || tools[0].StartedAt != nil || tools[1].StartedAt != nil ||
		tools[1].Status != domain.ToolCallStatusFailed || tools[1].StatusReason != "cancelled" {
		t.Fatalf("unexpected journal tool events: %+v", tools)
	}
}

func TestAgyParentDiscoveryParallelMixedToolsAndRoleLinking(t *testing.T) {
	t.Parallel()
	appDir := t.TempDir()
	parentDir := filepath.Join(appDir, "brain", "parent-conv", ".system_generated", "logs")
	if err := os.MkdirAll(parentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	parentLog := filepath.Join(parentDir, "transcript.jsonl")
	parentContent := "" +
		`{"type":"PLANNER_RESPONSE","source":"MODEL","tool_calls":[` +
		`{"name":"run_command","args":{"CommandLine":"\"go test\""}},` +
		`{"name":"invoke_subagent","args":{"Role":"\"Visual Approver Stage 1-2\"","Prompt":"\"Verify stages 1 and 2\""}},` +
		`{"name":"invoke_subagent","args":{"Role":"Code Reviewer","Prompt":"Review backend changes"}}` +
		`]}` + "\n" +
		// Unrelated run_command result must NOT consume pending invoke_subagent calls.
		`{"type":"GENERIC","content":"Command exited with code 0."}` + "\n" +
		`{"type":"GENERIC","content":"Created At: 2026-12-11\nCreated the following subagent: {\"conversationId\":\"child-visual\"}"}` + "\n" +
		`{"type":"GENERIC","content":"Created At: 2026-12-11\nCreated the following subagent: {\"conversationId\":\"child-review\"}"}` + "\n"
	if err := os.WriteFile(parentLog, []byte(parentContent), 0o600); err != nil {
		t.Fatal(err)
	}

	specs := discoverParentJournalChildSpecsFrom(appDir, "parent-conv", 0)
	if len(specs) != 2 {
		t.Fatalf("discoverParentJournalChildSpecsFrom len = %d, want 2: %+v", len(specs), specs)
	}
	if specs[0].id != "child-visual" || specs[0].role != "Visual Approver Stage 1-2" || specs[0].prompt != "Verify stages 1 and 2" {
		t.Fatalf("specs[0] = %+v", specs[0])
	}
	if specs[1].id != "child-review" || specs[1].role != "Code Reviewer" || specs[1].prompt != "Review backend changes" {
		t.Fatalf("specs[1] = %+v", specs[1])
	}

	// Verify linkAndStartDiscoveredChild links ChildStreamID back onto the completed
	// invoke_subagent tool call and emits the updated parent tool_call BEFORE OnStreamUpsert.
	childDir := filepath.Join(appDir, "brain", "child-visual", ".system_generated", "logs")
	if err := os.MkdirAll(childDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(childDir, "transcript.jsonl"), []byte(`{"type":"USER_INPUT","content":"Verify stages 1 and 2"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	sink := recordingSink()
	s := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-link"}, sink, appDir)
	turn := &activeTurn{
		id: "turn-1",
		tools: map[string]toolSnapshot{
			"call-visual": {
				payload: domain.ToolCallEventPayload{
					Kind:         domain.StreamEventKindToolCall,
					ToolCallID:   "call-visual",
					Name:         "invoke_subagent",
					Category:     domain.ToolCallCategorySubagent,
					Status:       domain.ToolCallStatusCompleted,
					Summary:      "Run invoke_subagent",
					RawArguments: `{"Role":"Visual Approver Stage 1-2","Prompt":"Verify stages 1 and 2"}`,
				},
			},
		},
	}
	s.turn = turn
	s.nativeID = "parent-conv"

	s.linkAndStartDiscoveredChildWithGen(turn, "call-visual", specs[0], s.currentKillAllGen())
	defer func() {
		s.journalCancel()
		s.journalWG.Wait()
	}()

	// Expect parent tool_call event updated with ChildStreamID="agy-child-visual".
	var linkedTool domain.ToolCallEventPayload
	ev := receive(t, sink.events)
	if ev.StreamID != "root" || ev.Kind != domain.StreamEventKindToolCall {
		t.Fatalf("first event = %+v, want root tool_call", ev)
	}
	if err := json.Unmarshal(ev.PayloadJSON, &linkedTool); err != nil {
		t.Fatal(err)
	}
	if linkedTool.ToolCallID != "call-visual" || linkedTool.ChildStreamID != "agy-child-visual" {
		t.Fatalf("linkedTool = %+v, want ChildStreamID=agy-child-visual", linkedTool)
	}

	// Expect child stream upserted with real role title and ParentToolCallID.
	stream := receive(t, sink.streams)
	if stream.ID != "agy-child-visual" || stream.ParentToolCallID != "call-visual" || stream.Title != "Visual Approver Stage 1-2" {
		t.Fatalf("child stream = %+v, want Title='Visual Approver Stage 1-2' and ParentToolCallID='call-visual'", stream)
	}

	// Verify subagentTitle prefers Role over generic summary.
	if got := subagentTitle(linkedTool); got != "Visual Approver Stage 1-2" {
		t.Fatalf("subagentTitle = %q, want 'Visual Approver Stage 1-2'", got)
	}
}

func TestAgyParentDiscoveryEdgeCasesRoleFallbackRunningParallelPromptOnlyAndSecrets(t *testing.T) {
	t.Parallel()
	appDir := t.TempDir()
	parentDir := filepath.Join(appDir, "brain", "parent-edge", ".system_generated", "logs")
	if err := os.MkdirAll(parentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, cid := range []string{"child-role-fb", "child-running", "child-prompt-only"} {
		cdir := filepath.Join(appDir, "brain", cid, ".system_generated", "logs")
		if err := os.MkdirAll(cdir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cdir, "transcript.jsonl"), []byte(`{"type":"USER_INPUT","content":"ok"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Secret-marked stringified args must return empty.
	if role, prompt := extractSubagentArgs(json.RawMessage(`"{\"Role\":\"Secret Role\",\"Prompt\":\"Secret\",\"isSecret\":true}"`)); role != "" || prompt != "" {
		t.Fatalf("secret stringified args leaked: role=%q prompt=%q", role, prompt)
	}

	// Secret PLANNER_RESPONSE after an unconsumed pending call must clear pendingCalls so
	// a following unmarked creation envelope is NOT misattributed to the earlier call.
	parentLog := filepath.Join(parentDir, "transcript.jsonl")
	parentContent := "" +
		`{"type":"PLANNER_RESPONSE","source":"MODEL","tool_calls":[{"name":"invoke_subagent","args":{"Role":"Stale Unlinked"}}]}` + "\n" +
		`{"type":"PLANNER_RESPONSE","source":"MODEL","isSecret":true,"tool_calls":[{"name":"invoke_subagent"}]}` + "\n" +
		`{"type":"GENERIC","content":"Created the following subagent: {\"conversationId\":\"child-secret\"}"}` + "\n" +
		`{"type":"PLANNER_RESPONSE","source":"MODEL","tool_calls":[` +
		`{"id":"call-role-fb","name":"invoke_subagent","args":{"Role":"Journal Role"}},` +
		`{"name":"invoke_subagent","args":{"Role":"Parallel Running","Prompt":"Run parallel"}},` +
		`{"name":"invoke_subagent","args":{"Prompt":"Prompt Only Task"}}` +
		`]}` + "\n" +
		`{"type":"GENERIC","call_id":"call-role-fb","content":"Created the following subagent: {\"conversationId\":\"child-role-fb\"}"}` + "\n" +
		`{"type":"GENERIC","content":"Created the following subagent: {\"conversationId\":\"child-running\"}"}` + "\n" +
		`{"type":"GENERIC","content":"Created the following subagent: {\"conversationId\":\"child-prompt-only\"}"}` + "\n"
	if err := os.WriteFile(parentLog, []byte(parentContent), 0o600); err != nil {
		t.Fatal(err)
	}

	specs := discoverParentJournalChildSpecsFrom(appDir, "parent-edge", 0)
	if len(specs) != 3 {
		t.Fatalf("discoverParentJournalChildSpecsFrom = %+v, want 3 (secret child excluded)", specs)
	}
	for _, sp := range specs {
		if sp.id == "child-secret" {
			t.Fatalf("secret child was discovered through stale pendingCalls: %+v", specs)
		}
	}

	sink := recordingSink()
	s := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-edge"}, sink, appDir)
	turn := &activeTurn{
		id: "turn-edge",
		tools: map[string]toolSnapshot{
			// Generic summary + empty RawArguments -> must inherit child.role ("Journal Role").
			"call-role-fb": {
				payload: domain.ToolCallEventPayload{
					Kind:       domain.StreamEventKindToolCall,
					ToolCallID: "call-role-fb",
					Name:       "invoke_subagent",
					Category:   domain.ToolCallCategorySubagent,
					Status:     domain.ToolCallStatusCompleted,
					Summary:    "Run invoke_subagent",
				},
			},
			// Still Running when sibling completes -> must still link cleanly.
			"call-running": {
				payload: domain.ToolCallEventPayload{
					Kind:         domain.StreamEventKindToolCall,
					ToolCallID:   "call-running",
					Name:         "invoke_subagent",
					Category:     domain.ToolCallCategorySubagent,
					Status:       domain.ToolCallStatusRunning,
					Summary:      "Run invoke_subagent",
					RawArguments: `{"Role":"Parallel Running","Prompt":"Run parallel"}`,
				},
			},
			// Prompt-only invoke_subagent (no Role) -> must link by prompt match.
			"call-prompt-only": {
				payload: domain.ToolCallEventPayload{
					Kind:         domain.StreamEventKindToolCall,
					ToolCallID:   "call-prompt-only",
					Name:         "invoke_subagent",
					Category:     domain.ToolCallCategorySubagent,
					Status:       domain.ToolCallStatusCompleted,
					Summary:      "Run invoke_subagent",
					RawArguments: `{"Prompt":"Prompt Only Task"}`,
				},
			},
		},
	}
	s.turn = turn
	s.nativeID = "parent-edge"
	defer func() {
		s.journalCancel()
		s.journalWG.Wait()
	}()

	for _, sp := range specs {
		if !s.linkAndStartDiscoveredChildWithGen(turn, "call-role-fb", sp, s.currentKillAllGen()) {
			t.Fatalf("expected linkAndStartDiscoveredChildWithGen(%s) to start child", sp.id)
		}
	}

	streamsByID := make(map[string]domain.Stream)
	for range 3 {
		st := receive(t, sink.streams)
		streamsByID[st.ID] = st
	}
	if st := streamsByID["agy-child-role-fb"]; st.ParentToolCallID != "call-role-fb" || st.Title != "Journal Role" {
		t.Fatalf("role fallback stream = %+v", st)
	}
	if st := streamsByID["agy-child-running"]; st.ParentToolCallID != "call-running" || st.Title != "Parallel Running" {
		t.Fatalf("running parallel stream = %+v", st)
	}
	if st := streamsByID["agy-child-prompt-only"]; st.ParentToolCallID != "call-prompt-only" {
		t.Fatalf("prompt-only stream = %+v", st)
	}
}

func TestAgyParentDiscoverySkipsHistoricalChildrenAfterResumeBaseline(t *testing.T) {
	t.Parallel()
	appDir := t.TempDir()
	parentDir := filepath.Join(appDir, "brain", "parent-resumed", ".system_generated", "logs")
	if err := os.MkdirAll(parentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id      string
		content string
	}{
		{
			id: "child-old-cancelled",
			content: `{"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","tool_calls":[{"name":"run_command"}]}` + "\n" +
				`{"type":"GENERIC","status":"CANCELED","content":"Step was canceled"}` + "\n",
		},
		{
			id: "child-new-launch",
			content: `{"type":"USER_INPUT","content":"Check new work"}` + "\n" +
				`{"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","response":"All good"}` + "\n",
		},
	} {
		cdir := filepath.Join(appDir, "brain", tc.id, ".system_generated", "logs")
		if err := os.MkdirAll(cdir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cdir, "transcript.jsonl"), []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	parentLog := filepath.Join(parentDir, "transcript.jsonl")
	historical := "" +
		`{"type":"PLANNER_RESPONSE","source":"MODEL","tool_calls":[{"name":"invoke_subagent","args":{"Role":"Old Cancelled Child"}}]}` + "\n" +
		`{"type":"GENERIC","content":"Created At: 2026-12-12\nCreated the following subagent: {\"conversationId\":\"child-old-cancelled\"}"}` + "\n"
	if err := os.WriteFile(parentLog, []byte(historical), 0o600); err != nil {
		t.Fatal(err)
	}

	sink := recordingSink()
	s := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-resumed"}, sink, appDir)
	s.nativeID = "parent-resumed"
	s.baselineParentChildDiscovery("parent-resumed")

	// New launch appends one new subagent invocation after the baseline offset.
	newLines := "" +
		`{"type":"USER_INPUT","content":"Continue"}` + "\n" +
		`{"type":"PLANNER_RESPONSE","source":"MODEL","tool_calls":[{"name":"invoke_subagent","args":{"Role":"New Reviewer","Prompt":"Check new work"}}]}` + "\n" +
		`{"type":"GENERIC","content":"Created At: 2026-12-12\nCreated the following subagent: {\"conversationId\":\"child-new-launch\"}"}` + "\n"
	f, err := os.OpenFile(parentLog, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(newLines); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	turn := &activeTurn{
		id: "turn-resumed",
		tools: map[string]toolSnapshot{
			"call-new": {
				payload: domain.ToolCallEventPayload{
					Kind:         domain.StreamEventKindToolCall,
					ToolCallID:   "call-new",
					Name:         "invoke_subagent",
					Category:     domain.ToolCallCategorySubagent,
					Status:       domain.ToolCallStatusCompleted,
					Summary:      "Run invoke_subagent",
					RawArguments: `{"Role":"New Reviewer","Prompt":"Check new work"}`,
				},
			},
		},
	}
	s.turn = turn
	s.triggerParentJournalDiscovery("parent-resumed", turn, "call-new")
	defer func() {
		s.journalCancel()
		s.journalWG.Wait()
	}()

	st := receive(t, sink.streams)
	if st.ID != "agy-child-new-launch" || st.ParentToolCallID != "call-new" || st.Title != "New Reviewer" {
		t.Fatalf("unexpected discovered stream: %+v", st)
	}
	select {
	case extra := <-sink.streams:
		t.Fatalf("historical subagent must not be resurrected after resume baseline, got %+v", extra)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestAgyChildJournalCompletesOnEmptyDonePlannerResponse(t *testing.T) {
	t.Parallel()
	sink := recordingSink()
	s := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-empty-done"}, sink, t.TempDir())
	child := childJournal{session: s, streamID: "agy-child-silent"}
	child.beginTurn(t.Context())

	lines := []string{
		`{"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","tool_calls":[{"name":"send_message","args":{"Message":"done"}}]}`,
		`{"type":"GENERIC","status":"DONE","content":"Message sent to parent."}`,
		`{"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","thinking":"Reported result to parent."}`,
	}
	for _, line := range lines {
		if err := child.apply(t.Context(), []byte(line)); err != nil {
			t.Fatalf("apply %s: %v", line, err)
		}
	}

	var completed bool
	for len(sink.events) > 0 {
		ev := <-sink.events
		if ev.Kind != domain.StreamEventKindTurn {
			continue
		}
		var payload domain.TurnEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Status == domain.TurnStatusCompleted {
			completed = true
		}
	}
	if !completed {
		t.Fatalf("expected child turn to complete on empty DONE PLANNER_RESPONSE without tool calls")
	}
}
