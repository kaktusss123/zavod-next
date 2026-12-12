package codex

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type compactionCaptureSink struct {
	events []domain.NewStreamEvent
}

func (s *compactionCaptureSink) OnEvent(_ context.Context, ev domain.NewStreamEvent) error {
	s.events = append(s.events, ev)
	return nil
}

func (s *compactionCaptureSink) OnStreamUpsert(context.Context, domain.Stream) error { return nil }
func (s *compactionCaptureSink) OnDialogOpen(context.Context, domain.Dialog) error   { return nil }
func (s *compactionCaptureSink) OnDialogCancel(context.Context, string) error        { return nil }
func (s *compactionCaptureSink) OnProcessExit(context.Context, int64, error)         {}

func TestCodexCompactionEmissionAndDedup(t *testing.T) {
	sink := &compactionCaptureSink{}
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-1", Harness: HarnessName}, sink)
	sess.setNativeThread("th-1", "gpt-5")

	// 1. thread/compacted followed by item/completed(contextCompaction) for same turn -> emit once.
	sess.handleNotification("thread/compacted", json.RawMessage(`{"threadId":"th-1","turnId":"turn-1","tokensBefore":120000,"tokensAfter":28000}`))
	sess.handleNotification("item/completed", json.RawMessage(`{"threadId":"th-1","turnId":"turn-1","item":{"id":"ci-1","type":"contextCompaction"}}`))

	// 2. Standalone contextCompaction item in a different turn -> emits compaction event.
	sess.handleNotification("item/completed", json.RawMessage(`{"threadId":"th-1","turnId":"turn-2","item":{"id":"ci-2","type":"contextCompaction"}}`))

	// 3. Reversed order: contextCompaction arrives first, then thread/compacted with token stats -> stats preserved.
	sess.handleNotification("item/completed", json.RawMessage(`{"threadId":"th-1","turnId":"turn-3","item":{"id":"ci-3","type":"contextCompaction"}}`))
	sess.handleNotification("thread/compacted", json.RawMessage(`{"threadId":"th-1","turnId":"turn-3","tokensBefore":150000,"tokensAfter":30000}`))

	var compactions []domain.CompactionEventPayload
	for _, ev := range sink.events {
		if ev.Kind == domain.StreamEventKindCompaction {
			var p domain.CompactionEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatalf("unmarshal compaction: %v", err)
			}
			compactions = append(compactions, p)
		}
	}
	if len(compactions) != 4 {
		t.Fatalf("got %d compaction events, want 4: %+v", len(compactions), compactions)
	}
	if compactions[0].TokensBefore == nil || *compactions[0].TokensBefore != 120000 || compactions[0].TokensAfter == nil || *compactions[0].TokensAfter != 28000 {
		t.Fatalf("unexpected first compaction payload: %+v", compactions[0])
	}
	last := compactions[len(compactions)-1]
	if last.TokensBefore == nil || *last.TokensBefore != 150000 || last.TokensAfter == nil || *last.TokensAfter != 30000 {
		t.Fatalf("reversed thread/compacted dropped token stats: %+v", last)
	}
}
