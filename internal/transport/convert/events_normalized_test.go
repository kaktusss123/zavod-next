package convert

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestStreamEventToAPINormalizedPayloadMatchesFullConversion(t *testing.T) {
	t.Parallel()

	startedAt := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	exitCode := 0
	lineCount := 42

	cases := []struct {
		name    string
		kind    domain.StreamEventKind
		payload any
	}{
		{
			name: "deferred_tool_call",
			kind: domain.StreamEventKindToolCall,
			payload: domain.ToolCallEventPayload{
				Kind:            domain.StreamEventKindToolCall,
				ToolCallID:      "tc-1",
				Name:            "bash",
				Category:        domain.ToolCallCategoryBash,
				Status:          domain.ToolCallStatusCompleted,
				StartedAt:       &startedAt,
				Cwd:             "/repo",
				ExitCode:        &exitCode,
				LineCount:       &lineCount,
				Summary:         "go test ./...",
				DetailsDeferred: true,
			},
		},
		{
			name: "assistant_message",
			kind: domain.StreamEventKindMessage,
			payload: domain.MessageEventPayload{
				Kind:      domain.StreamEventKindMessage,
				Role:      "assistant",
				Text:      "Done.",
				MessageID: "m-1",
				Phase:     domain.MessagePhaseFinalAnswer,
			},
		},
		{
			name: "thinking",
			kind: domain.StreamEventKindThinking,
			payload: domain.ThinkingEventPayload{
				Kind:     domain.StreamEventKindThinking,
				Text:     "checking invariants",
				Finished: true,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw, err := json.Marshal(tc.payload)
			if err != nil {
				t.Fatal(err)
			}
			base := domain.StreamEvent{
				Seq:         7,
				SessionID:   "sess-1",
				StreamID:    "sess-1:root",
				TurnID:      "turn-1",
				Kind:        tc.kind,
				PayloadJSON: raw,
				CreatedAt:   startedAt,
			}
			fullAPI, err := StreamEventToAPI(base)
			if err != nil {
				t.Fatalf("full StreamEventToAPI: %v", err)
			}
			fast := base
			fast.NormalizedPayload = true
			fastAPI, err := StreamEventToAPI(fast)
			if err != nil {
				t.Fatalf("fast StreamEventToAPI: %v", err)
			}
			fullJSON, err := json.Marshal(fullAPI)
			if err != nil {
				t.Fatal(err)
			}
			fastJSON, err := json.Marshal(fastAPI)
			if err != nil {
				t.Fatal(err)
			}
			var fullObj, fastObj any
			if err := json.Unmarshal(fullJSON, &fullObj); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(fastJSON, &fastObj); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(fullObj, fastObj) {
				t.Fatalf("fast JSON semantic mismatch:\n full=%s\n fast=%s", string(fullJSON), string(fastJSON))
			}
		})
	}
}
