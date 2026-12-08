package convert_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

func TestPlanUsageAndStructuredEventConversions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)

	int64Ptr := func(v int64) *int64 { return &v }
	float64Ptr := func(v float64) *float64 { return &v }
	boolPtr := func(v bool) *bool { return &v }
	intPtr := func(v int) *int { return &v }

	mustJSON := func(v any) json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return raw
	}

	cases := []struct {
		name     string
		kind     domain.StreamEventKind
		raw      json.RawMessage
		wantJSON string
	}{
		{
			name: "plan_populated",
			kind: domain.StreamEventKindPlan,
			raw: mustJSON(domain.PlanEventPayload{
				Kind:        domain.StreamEventKindPlan,
				Explanation: "Update plan",
				ToolCallID:  "tc-plan-1",
				Entries: []domain.PlanEntry{
					{Text: "Step 1", Status: domain.PlanEntryStatusCompleted, StepID: "s1"},
					{Text: "Step 2", Status: domain.PlanEntryStatusInProgress, ToolCallID: "tc-2"},
					{Text: "Step 3", Status: domain.PlanEntryStatusCancelled},
					{Text: "Step 4", Status: "unknown_status"},
				},
			}),
			wantJSON: `{"kind":"plan","explanation":"Update plan","toolCallId":"tc-plan-1","entries":[{"text":"Step 1","status":"completed","stepId":"s1"},{"text":"Step 2","status":"in_progress","toolCallId":"tc-2"},{"text":"Step 3","status":"cancelled"},{"text":"Step 4","status":"pending"}]}`,
		},
		{
			name: "plan_explicit_empty_clear",
			kind: domain.StreamEventKindPlan,
			raw: mustJSON(domain.PlanEventPayload{
				Kind:    domain.StreamEventKindPlan,
				Entries: []domain.PlanEntry{},
			}),
			wantJSON: `{"kind":"plan","entries":[]}`,
		},
		{
			name: "message_id_and_phase",
			kind: domain.StreamEventKindMessage,
			raw: mustJSON(domain.MessageEventPayload{
				Kind:      domain.StreamEventKindMessage,
				Role:      "assistant",
				Text:      "Final answer",
				MessageID: "msg-42",
				Phase:     domain.MessagePhaseFinalAnswer,
			}),
			wantJSON: `{"kind":"message","role":"assistant","text":"Final answer","messageId":"msg-42","phase":"final_answer"}`,
		},
		{
			name: "message_unknown_phase_omitted",
			kind: domain.StreamEventKindMessage,
			raw: mustJSON(domain.MessageEventPayload{
				Kind:      domain.StreamEventKindMessage,
				Role:      "assistant",
				Text:      "Chunk",
				MessageID: "msg-42",
				Phase:     "unexpected",
				Delta:     true,
			}),
			wantJSON: `{"kind":"message","role":"assistant","text":"Chunk","messageId":"msg-42","delta":true}`,
		},
		{
			name: "tool_call_started_at_reason_and_child_outcomes",
			kind: domain.StreamEventKindToolCall,
			raw: mustJSON(domain.ToolCallEventPayload{
				Kind:          domain.StreamEventKindToolCall,
				ToolCallID:    "tc-sub-1",
				Name:          "wait",
				Category:      domain.ToolCallCategorySubagent,
				Status:        domain.ToolCallStatusFailed,
				StatusReason:  "cancelled",
				StartedAt:     &now,
				ChildStreamID: "child-a",
				ChildOutcomes: []domain.ChildOutcome{
					{ChildStreamID: "child-a", Status: domain.StreamStatusCompleted, Message: "**PASS**"},
					{ChildStreamID: "child-b", Status: domain.StreamStatusFailed, Reason: "not_found"},
				},
			}),
			wantJSON: `{"kind":"tool_call","toolCallId":"tc-sub-1","name":"wait","category":"subagent","status":"failed","statusReason":"cancelled","startedAt":"2026-04-05T06:07:08Z","childStreamId":"child-a","childOutcomes":[{"childStreamId":"child-a","status":"completed","message":"**PASS**"},{"childStreamId":"child-b","status":"failed","reason":"not_found"}]}`,
		},
		{
			name: "turn_usage_zero_vs_nil_and_context_pair",
			kind: domain.StreamEventKindTurn,
			raw: mustJSON(domain.TurnEventPayload{
				Kind:              domain.StreamEventKindTurn,
				Status:            domain.TurnStatusCompleted,
				OutcomeConfidence: domain.TurnOutcomeConfidenceConfirmed,
				Usage: &domain.TokenUsage{
					InputTokens:      100,
					OutputTokens:     25,
					CacheReadTokens:  int64Ptr(0),
					CacheWriteTokens: nil,
					TotalTokens:      int64Ptr(125),
					CostUSD:          float64Ptr(0),
					CostEstimated:    boolPtr(true),
					ContextUsed:      int64Ptr(0),
					ContextLimit:     int64Ptr(1048576),
					UsageScope:       domain.TokenUsageScopeTurn,
				},
			}),
			wantJSON: `{"kind":"turn","status":"completed","outcomeConfidence":"confirmed","usage":{"inputTokens":100,"outputTokens":25,"cacheReadTokens":0,"totalTokens":125,"costUsd":0,"costEstimated":true,"contextUsed":0,"contextLimit":1048576,"usageScope":"turn"}}`,
		},
		{
			name: "turn_usage_drops_invalid_context_and_orphan_cost_estimated",
			kind: domain.StreamEventKindTurn,
			raw: mustJSON(domain.TurnEventPayload{
				Kind:              domain.StreamEventKindTurn,
				Status:            domain.TurnStatusCompleted,
				OutcomeConfidence: domain.TurnOutcomeConfidenceObserved,
				Usage: &domain.TokenUsage{
					InputTokens:   10,
					OutputTokens:  5,
					CostEstimated: boolPtr(true),
					ContextUsed:   int64Ptr(500),
					ContextLimit:  int64Ptr(0),
					UsageScope:    "invalid_scope",
				},
			}),
			wantJSON: `{"kind":"turn","status":"completed","outcomeConfidence":"observed","usage":{"inputTokens":10,"outputTokens":5}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := convert.StreamEventToAPI(domain.StreamEvent{
				Seq: 1, SessionID: "s-1", StreamID: "s-1:root", Kind: tc.kind, CreatedAt: now, PayloadJSON: tc.raw,
			})
			if err != nil {
				t.Fatalf("StreamEventToAPI(%s): %v", tc.name, err)
			}
			assertWireJSON(t, ev.Payload, tc.wantJSON)
		})
	}

	t.Run("session_summary_running_subagent_count_zero_vs_nil", func(t *testing.T) {
		base := domain.SessionSummary{
			ID: "s-1", NodeID: "n-1", Title: "Task", Harness: "codex",
			Status: domain.SessionStatusIdle, CreatedAt: now, UpdatedAt: now,
		}
		rawUnknown, err := json.Marshal(convert.SessionSummaryToAPI(base))
		if err != nil {
			t.Fatalf("marshal unknown: %v", err)
		}
		var mUnknown map[string]any
		if err := json.Unmarshal(rawUnknown, &mUnknown); err != nil {
			t.Fatalf("unmarshal unknown: %v", err)
		}
		if _, exists := mUnknown["runningSubagentCount"]; exists {
			t.Fatalf("expected runningSubagentCount omitted when nil, got %s", rawUnknown)
		}

		base.RunningSubagentCount = intPtr(0)
		rawZero, err := json.Marshal(convert.SessionSummaryToAPI(base))
		if err != nil {
			t.Fatalf("marshal zero: %v", err)
		}
		var mZero map[string]any
		if err := json.Unmarshal(rawZero, &mZero); err != nil {
			t.Fatalf("unmarshal zero: %v", err)
		}
		if got, exists := mZero["runningSubagentCount"]; !exists || got != float64(0) {
			t.Fatalf("expected runningSubagentCount=0, got %v (%s)", got, rawZero)
		}
	})
}
