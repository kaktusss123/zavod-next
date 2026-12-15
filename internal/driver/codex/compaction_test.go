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
	if last.CompactionID != "ci-3" || last.TokensBefore == nil || *last.TokensBefore != 150000 || last.TokensAfter == nil || *last.TokensAfter != 30000 {
		t.Fatalf("reversed thread/compacted dropped token stats: %+v", last)
	}
}

func TestCompactionUsesContextSnapshotsWithinItem(t *testing.T) {
	sink := &compactionCaptureSink{}
	s := newSession(Config{}, domain.LaunchSpec{SessionID: "sess", Harness: HarnessName}, sink)
	s.setNativeThread("th", "gpt-5")
	item := json.RawMessage(`{"threadId":"th","turnId":"t","item":{"id":"c","type":"contextCompaction"}}`)
	s.handleNotification("thread/tokenUsage/updated", json.RawMessage(`{"threadId":"th","turnId":"prev","tokenUsage":{"last":{"totalTokens":262001},"total":{"totalTokens":900000}}}`))
	s.handleNotification("item/started", item)
	s.handleNotification("thread/tokenUsage/updated", json.RawMessage(`{"threadId":"th","turnId":"t","tokenUsage":{"last":{"totalTokens":10003},"total":{"totalTokens":910003}}}`))
	s.handleNotification("item/completed", item)
	s.handleNotification("thread/compacted", json.RawMessage(`{"threadId":"th","turnId":"t"}`))
	if len(sink.events) != 2 {
		t.Fatalf("expected start and finish, got %d events", len(sink.events))
	}
	var start, end domain.CompactionEventPayload
	if err := json.Unmarshal(sink.events[0].PayloadJSON, &start); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(sink.events[1].PayloadJSON, &end); err != nil {
		t.Fatal(err)
	}
	if start.Phase != domain.CompactionStarted || start.CompactionID != "c" || start.TokensBefore == nil || *start.TokensBefore != 262001 ||
		end.Phase != domain.CompactionCompleted || end.CompactionID != "c" || end.TokensAfter == nil || *end.TokensAfter != 10003 {
		t.Fatalf("unexpected start and finish: %s %s", sink.events[0].PayloadJSON, sink.events[1].PayloadJSON)
	}

	// A second compaction in the same turn must not reuse its starting count as the result.
	next := json.RawMessage(`{"threadId":"th","turnId":"t","item":{"id":"d","type":"contextCompaction"}}`)
	s.handleNotification("item/started", next)
	s.handleNotification("item/completed", next)
	var missing domain.CompactionEventPayload
	if len(sink.events) != 4 || json.Unmarshal(sink.events[3].PayloadJSON, &missing) != nil || missing.TokensAfter != nil {
		t.Fatalf("expected a separate completion without a new count, got %+v", sink.events)
	}
}

func TestCodexLiveContextEventsAndCompactionSync(t *testing.T) {
	sink := &compactionCaptureSink{}
	s := newSession(Config{}, domain.LaunchSpec{SessionID: "sess", Harness: HarnessName}, sink)
	s.setNativeThread("th", "gpt-5")

	// 1. Mid-turn tokenUsage updates emit deduplicated live context events.
	s.handleNotification("thread/tokenUsage/updated", json.RawMessage(`{"threadId":"th","turnId":"t1","tokenUsage":{"last":{"totalTokens":244867},"total":{"totalTokens":500000},"modelContextWindow":258400}}`))
	s.handleNotification("thread/tokenUsage/updated", json.RawMessage(`{"threadId":"th","turnId":"t1","tokenUsage":{"last":{"totalTokens":244867},"total":{"totalTokens":500000},"modelContextWindow":258400}}`))
	s.handleNotification("thread/tokenUsage/updated", json.RawMessage(`{"threadId":"th","turnId":"t1","tokenUsage":{"last":{"totalTokens":48477},"total":{"totalTokens":548477},"modelContextWindow":258400}}`))

	var ctxEvents []domain.ContextEventPayload
	for _, ev := range sink.events {
		if ev.Kind == domain.StreamEventKindContext {
			var p domain.ContextEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatalf("unmarshal context: %v", err)
			}
			ctxEvents = append(ctxEvents, p)
		}
	}
	if len(ctxEvents) != 2 ||
		ctxEvents[0].ContextUsed != 244867 || ctxEvents[0].ContextLimit != 258400 ||
		ctxEvents[1].ContextUsed != 48477 || ctxEvents[1].ContextLimit != 258400 {
		t.Fatalf("unexpected live context events: %+v", ctxEvents)
	}

	// 2. thread/compacted with tokensAfter updates pending turn usage so terminal turn never regresses.
	s.handleNotification("thread/tokenUsage/updated", json.RawMessage(`{"threadId":"th","turnId":"t2","tokenUsage":{"last":{"totalTokens":220000},"total":{"totalTokens":768477},"modelContextWindow":258400}}`))
	s.handleNotification("thread/compacted", json.RawMessage(`{"threadId":"th","turnId":"t2","tokensBefore":220000,"tokensAfter":39000}`))
	u2 := s.takeTurnUsage("th", "t2")
	if u2 == nil || u2.ContextUsed == nil || *u2.ContextUsed != 39000 || u2.ContextLimit == nil || *u2.ContextLimit != 258400 {
		t.Fatalf("expected post-compaction context on turn usage, got %+v", u2)
	}

	// 3. Compaction completed without a fresh post-compaction count drops stale pre-compaction context.
	s.handleNotification("thread/tokenUsage/updated", json.RawMessage(`{"threadId":"th","turnId":"t3","tokenUsage":{"last":{"totalTokens":230000},"total":{"totalTokens":998477},"modelContextWindow":258400}}`))
	item := json.RawMessage(`{"threadId":"th","turnId":"t3","item":{"id":"ci-3","type":"contextCompaction"}}`)
	s.handleNotification("item/started", item)
	s.handleNotification("item/completed", item)
	u3 := s.takeTurnUsage("th", "t3")
	if u3 == nil || u3.ContextUsed != nil || u3.ContextLimit != nil {
		t.Fatalf("expected stale pre-compaction context cleared, got %+v", u3)
	}
}
