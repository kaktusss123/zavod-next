package convert

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func TestSessionHandoffConversions(t *testing.T) {
	t.Parallel()

	nodeAPI := NodeInfoToAPI(domain.NodeInfo{NodeID: "n1", SupportsSessionHandoff: true, SupportsLiveTurnSettings: true})
	if nodeAPI.SupportsSessionHandoff == nil || !*nodeAPI.SupportsSessionHandoff {
		t.Fatalf("NodeInfoToAPI supportsSessionHandoff = %v, want true", nodeAPI.SupportsSessionHandoff)
	}
	if nodeAPI.SupportsLiveTurnSettings == nil || !*nodeAPI.SupportsLiveTurnSettings {
		t.Fatalf("NodeInfoToAPI supportsLiveTurnSettings = %v, want true", nodeAPI.SupportsLiveTurnSettings)
	}
	legacyAPI := NodeInfoToAPI(domain.NodeInfo{NodeID: "n2", SupportsSessionHandoff: false, SupportsLiveTurnSettings: false})
	if legacyAPI.SupportsSessionHandoff != nil {
		t.Fatalf("NodeInfoToAPI legacy supportsSessionHandoff = %v, want nil", legacyAPI.SupportsSessionHandoff)
	}
	if legacyAPI.SupportsLiveTurnSettings != nil {
		t.Fatalf("NodeInfoToAPI legacy supportsLiveTurnSettings = %v, want nil", legacyAPI.SupportsLiveTurnSettings)
	}

	resAPI := HandoffSessionResultToAPI(domain.HandoffSessionResult{
		Session: domain.Session{
			ID:      "sess-1",
			Harness: "agy",
			ModelID: "gemini-3-pro",
		},
		Strategy:         domain.HandoffStrategyDelta,
		TranscriptPath:   "handoffs/h1-transcript.md",
		IncludedMessages: 4,
		OmittedMessages:  2,
	})
	if resAPI.Strategy != api.HandoffStrategyDelta || resAPI.TranscriptPath != "handoffs/h1-transcript.md" ||
		resAPI.IncludedMessages != 4 || resAPI.OmittedMessages != 2 || resAPI.Session.Harness != "agy" {
		t.Fatalf("unexpected HandoffSessionResultToAPI: %+v", resAPI)
	}

	raw, err := json.Marshal(domain.HandoffEventPayload{
		Kind:              domain.StreamEventKindHandoff,
		FromHarness:       "codex",
		ToHarness:         "agy",
		FromModelID:       "gpt-5.4",
		FromThinkingLevel: "medium",
		ToModelID:         "gemini-3-pro",
		ToThinkingLevel:   "high",
		ToPermissionMode:  "default",
		Strategy:          domain.HandoffStrategyFull,
		TranscriptPath:    "handoffs/h1-transcript.md",
		IncludedMessages:  6,
		OmittedMessages:   1,
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	evAPI, err := StreamEventToAPI(domain.StreamEvent{
		Seq:         7,
		SessionID:   "sess-1",
		StreamID:    "sess-1:root",
		Kind:        domain.StreamEventKindHandoff,
		PayloadJSON: raw,
		CreatedAt:   time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("StreamEventToAPI(handoff): %v", err)
	}
	got, err := evAPI.Payload.AsHandoffEventPayload()
	if err != nil {
		t.Fatalf("AsHandoffEventPayload: %v", err)
	}
	if got.Kind != api.HandoffEventPayloadKindHandoff ||
		got.FromHarness != "codex" || got.ToHarness != "agy" ||
		got.FromModelId == nil || *got.FromModelId != "gpt-5.4" ||
		got.FromThinkingLevel == nil || *got.FromThinkingLevel != "medium" ||
		got.ToModelId == nil || *got.ToModelId != "gemini-3-pro" ||
		got.ToThinkingLevel == nil || *got.ToThinkingLevel != "high" ||
		got.Strategy != api.HandoffStrategyFull ||
		got.IncludedMessages == nil || *got.IncludedMessages != 6 ||
		got.OmittedMessages == nil || *got.OmittedMessages != 1 {
		t.Fatalf("unexpected HandoffEventPayload: %+v", got)
	}
}
