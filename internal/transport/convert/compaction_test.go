package convert

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestStreamEventToAPI_Compaction(t *testing.T) {
	before := int64(142000)
	after := int64(31000)
	raw, err := json.Marshal(domain.CompactionEventPayload{
		Kind:         domain.StreamEventKindCompaction,
		Phase:        domain.CompactionCompleted,
		CompactionID: "compact-1",
		TokensBefore: &before,
		TokensAfter:  &after,
		Summary:      "Сжато автоматически",
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	ev, err := StreamEventToAPI(domain.StreamEvent{
		Seq:         7,
		SessionID:   "sess-1",
		StreamID:    "sess-1:root",
		TurnID:      "turn-1",
		Kind:        domain.StreamEventKindCompaction,
		PayloadJSON: raw,
		CreatedAt:   time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("StreamEventToAPI: %v", err)
	}

	cp, err := ev.Payload.AsCompactionEventPayload()
	if err != nil {
		t.Fatalf("AsCompactionEventPayload: %v", err)
	}
	if cp.Kind != "compaction" {
		t.Fatalf("kind = %q, want compaction", cp.Kind)
	}
	if cp.Phase == nil || *cp.Phase != "completed" || cp.CompactionId == nil || *cp.CompactionId != "compact-1" {
		t.Fatalf("missing compaction metadata: %+v", cp)
	}
	if cp.TokensBefore == nil || *cp.TokensBefore != before {
		t.Fatalf("tokensBefore = %v, want %d", cp.TokensBefore, before)
	}
	if cp.TokensAfter == nil || *cp.TokensAfter != after {
		t.Fatalf("tokensAfter = %v, want %d", cp.TokensAfter, after)
	}
	if cp.Summary == nil || *cp.Summary != "Сжато автоматически" {
		t.Fatalf("summary = %v, want Сжато автоматически", cp.Summary)
	}
}

func TestStreamEventToAPI_Context(t *testing.T) {
	raw, err := json.Marshal(domain.ContextEventPayload{
		Kind:         domain.StreamEventKindContext,
		ContextUsed:  48477,
		ContextLimit: 258400,
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	ev, err := StreamEventToAPI(domain.StreamEvent{
		Seq:         8,
		SessionID:   "sess-1",
		StreamID:    "sess-1:root",
		TurnID:      "turn-1",
		Kind:        domain.StreamEventKindContext,
		PayloadJSON: raw,
		CreatedAt:   time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("StreamEventToAPI: %v", err)
	}

	ctxEv, err := ev.Payload.AsContextEventPayload()
	if err != nil {
		t.Fatalf("AsContextEventPayload: %v", err)
	}
	if ctxEv.Kind != "context" || ctxEv.ContextUsed != 48477 || ctxEv.ContextLimit != 258400 {
		t.Fatalf("unexpected context payload: %+v", ctxEv)
	}

	for _, invalid := range []domain.ContextEventPayload{
		{Kind: domain.StreamEventKindContext, ContextUsed: -1, ContextLimit: 1000},
		{Kind: domain.StreamEventKindContext, ContextUsed: 100, ContextLimit: 0},
	} {
		badRaw, err := json.Marshal(invalid)
		if err != nil {
			t.Fatalf("marshal invalid payload: %v", err)
		}
		if _, err := StreamEventToAPI(domain.StreamEvent{
			Seq:         9,
			SessionID:   "sess-1",
			StreamID:    "sess-1:root",
			TurnID:      "turn-1",
			Kind:        domain.StreamEventKindContext,
			PayloadJSON: badRaw,
			CreatedAt:   time.Now().UTC(),
		}); err == nil {
			t.Fatalf("expected error for invalid context payload %+v", invalid)
		}
	}
}
