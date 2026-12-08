package pi

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestPiUsageDedupCostHonestyAndToolStartedAt(t *testing.T) {
	t.Parallel()
	sink := newTestSink()
	s := newSession(Config{}, domain.LaunchSpec{SessionID: "s-1"}, sink)

	turn := &activeTurn{
		id:    "turn-1",
		ref:   &rpcTurn{started: true},
		tools: make(map[string]domain.ToolCallEventPayload),
	}
	s.turn = turn

	emitRaw := func(kind string, body map[string]any) {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.handleEvent(kind, raw); err != nil {
			t.Fatalf("handleEvent(%s): %v", kind, err)
		}
	}

	// 1. Message 1 with responseId "resp-1" and estimated cost.
	msg1 := map[string]any{
		"message": map[string]any{
			"role":       "assistant",
			"responseId": "resp-1",
			"stopReason": "toolUse",
			"content":    []any{map[string]any{"type": "text", "text": "part1"}},
			"usage": map[string]any{
				"input": 1000, "output": 100, "cacheRead": 0, "totalTokens": 1100,
				"cost": map[string]any{"total": 0.01, "totalFromProvider": false},
			},
		},
	}
	emitRaw("message_start", map[string]any{"message": map[string]any{"role": "assistant"}})
	emitRaw("message_end", msg1)
	// Re-delivered message_end with same responseId must NOT double-count tokens or cost.
	emitRaw("message_end", msg1)

	// 2. Message 2 with distinct responseId "resp-2" and NO cost field -> keeps existing cost, does not add bogus 0.
	emitRaw("message_end", map[string]any{
		"message": map[string]any{
			"role":       "assistant",
			"responseId": "resp-2",
			"stopReason": "stop",
			"content":    []any{map[string]any{"type": "text", "text": "part2"}},
			"usage": map[string]any{
				"input": 500, "output": 50, "cacheRead": 200, "totalTokens": 750,
			},
		},
	})

	// 3. Consecutive message_end WITHOUT responseId and WITHOUT new message_start must NOT double-count.
	emitRaw("message_start", map[string]any{"message": map[string]any{"role": "assistant"}})
	msgNoID := map[string]any{
		"message": map[string]any{
			"role": "assistant", "stopReason": "stop",
			"usage": map[string]any{"input": 10, "output": 5, "totalTokens": 15},
		},
	}
	emitRaw("message_end", msgNoID)
	emitRaw("message_end", msgNoID)

	// 4. Tool with explicit start carries StartedAt through update & end; tool without start leaves StartedAt nil.
	emitRaw("tool_execution_start", map[string]any{"toolCallId": "tc-1", "toolName": "bash"})
	emitRaw("tool_execution_end", map[string]any{"toolCallId": "tc-1", "toolName": "bash", "isError": false})
	emitRaw("tool_execution_end", map[string]any{"toolCallId": "tc-nostart", "toolName": "bash", "isError": true})

	emitRaw("agent_end", map[string]any{"willRetry": false})
	emitRaw("agent_settled", map[string]any{"aborted": false})

	var terminal *domain.TurnEventPayload
	var tc1Start, tc1End, tcNoStart *domain.ToolCallEventPayload
	for len(sink.events) > 0 {
		ev := <-sink.events
		switch ev.Kind {
		case domain.StreamEventKindTurn:
			p := decode[domain.TurnEventPayload](t, ev.PayloadJSON)
			terminal = &p
		case domain.StreamEventKindToolCall:
			tc := decode[domain.ToolCallEventPayload](t, ev.PayloadJSON)
			switch {
			case tc.ToolCallID == "tc-1" && tc.Status == domain.ToolCallStatusRunning:
				tc1Start = &tc
			case tc.ToolCallID == "tc-1" && tc.Status == domain.ToolCallStatusCompleted:
				tc1End = &tc
			case tc.ToolCallID == "tc-nostart":
				tcNoStart = &tc
			}
		}
	}

	if terminal == nil || terminal.OutcomeConfidence != domain.TurnOutcomeConfidenceConfirmed {
		t.Fatalf("unexpected terminal: %+v", terminal)
	}
	u := terminal.Usage
	if u == nil || u.InputTokens != 1510 || u.OutputTokens != 155 ||
		u.CacheReadTokens == nil || *u.CacheReadTokens != 200 ||
		u.CacheWriteTokens != nil ||
		u.TotalTokens == nil || *u.TotalTokens != 1865 ||
		u.CostUSD == nil || math.Abs(*u.CostUSD-0.01) > 1e-9 ||
		u.CostEstimated == nil || !*u.CostEstimated ||
		u.UsageScope != domain.TokenUsageScopeTurn {
		t.Fatalf("unexpected accumulated usage: %+v", u)
	}
	if tc1Start == nil || tc1Start.StartedAt == nil || tc1End == nil || tc1End.StartedAt == nil || !tc1End.StartedAt.Equal(*tc1Start.StartedAt) {
		t.Fatalf("expected confirmed StartedAt preserved across tc-1 start/end: start=%+v end=%+v", tc1Start, tc1End)
	}
	if tcNoStart == nil || tcNoStart.StartedAt != nil || tcNoStart.Status != domain.ToolCallStatusFailed {
		t.Fatalf("expected nil StartedAt for tool without start: %+v", tcNoStart)
	}

	// Verify omitted cost produces CostUSD == nil (never CostUSD == 0).
	var noCost *domain.TokenUsage
	in, out := int64(42), int64(8)
	(&usageWire{Input: &in, Output: &out}).accumulate(&noCost)
	if noCost == nil || noCost.CostUSD != nil || noCost.CostEstimated != nil {
		t.Fatalf("omitted cost must stay nil, got %+v", noCost)
	}
}
