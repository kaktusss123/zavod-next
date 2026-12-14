package pi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type piCompactionSink struct {
	events []domain.NewStreamEvent
}

func (s *piCompactionSink) OnEvent(_ context.Context, ev domain.NewStreamEvent) error {
	s.events = append(s.events, ev)
	return nil
}

func (s *piCompactionSink) OnStreamUpsert(context.Context, domain.Stream) error { return nil }
func (s *piCompactionSink) OnDialogOpen(context.Context, domain.Dialog) error   { return nil }
func (s *piCompactionSink) OnDialogCancel(context.Context, string) error        { return nil }
func (s *piCompactionSink) OnProcessExit(context.Context, int64, error)         {}

func TestPiAutoCompactionEndEvent(t *testing.T) {
	sink := &piCompactionSink{}
	sess := &Session{
		spec: domain.LaunchSpec{SessionID: "sess-pi", Harness: HarnessName},
		sink: sink,
	}

	// Aborted compaction must be ignored.
	if err := sess.handleEvent("auto_compaction_end", json.RawMessage(`{"type":"auto_compaction_end","aborted":true}`)); err != nil {
		t.Fatalf("aborted compaction err: %v", err)
	}
	if len(sink.events) != 0 {
		t.Fatalf("expected aborted compaction to be ignored, got %d events", len(sink.events))
	}

	// Successful compaction outside an active turn still emits cleanly.
	if err := sess.handleEvent("auto_compaction_end", json.RawMessage(`{"type":"auto_compaction_end","aborted":false,"result":{"tokensBefore":95000,"tokensAfter":24000}}`)); err != nil {
		t.Fatalf("successful compaction err: %v", err)
	}
	if len(sink.events) != 1 || sink.events[0].Kind != domain.StreamEventKindCompaction {
		t.Fatalf("expected 1 compaction event, got %+v", sink.events)
	}
	var p domain.CompactionEventPayload
	if err := json.Unmarshal(sink.events[0].PayloadJSON, &p); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if p.TokensBefore == nil || *p.TokensBefore != 95000 || p.TokensAfter == nil || *p.TokensAfter != 24000 {
		t.Fatalf("unexpected payload: %+v", p)
	}
}

func TestPiCompactionLifecycle(t *testing.T) {
	for _, prefix := range []string{"auto_", ""} {
		sink := &piCompactionSink{}
		sess := &Session{sink: sink}
		for _, e := range []struct {
			kind, raw string
			phase     domain.CompactionPhase
		}{
			{"start", `{}`, domain.CompactionStarted},
			{"end", `{"aborted":true}`, domain.CompactionCancelled},
			{"start", `{}`, domain.CompactionStarted},
			{"end", `{"errorMessage":"failed"}`, domain.CompactionCancelled},
			{"start", `{}`, domain.CompactionStarted},
			{"end", `{"result":{"tokensBefore":1000,"estimatedTokensAfter":200}}`, domain.CompactionCompleted},
		} {
			if err := sess.handleEvent(prefix+"compaction_"+e.kind, json.RawMessage(e.raw)); err != nil {
				t.Fatal(err)
			}
			var p domain.CompactionEventPayload
			if len(sink.events) != 1 || json.Unmarshal(sink.events[0].PayloadJSON, &p) != nil || p.Phase != e.phase {
				t.Fatalf("expected %s for %scompaction_%s, got %+v", e.phase, prefix, e.kind, sink.events)
			}
			if e.phase == domain.CompactionCompleted && (p.TokensAfter != nil || p.EstimatedTokensAfter == nil || *p.EstimatedTokensAfter != 200) {
				t.Fatalf("expected a separate token estimate, got %+v", p)
			}
			sink.events = nil
		}
	}
}
