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

func TestPiLiveContextAndCompactionSync(t *testing.T) {
	sink := &piCompactionSink{}
	turn := &activeTurn{
		id:    "turn-pi-1",
		ref:   &rpcTurn{started: true},
		tools: make(map[string]domain.ToolCallEventPayload),
	}
	sess := &Session{
		spec:         domain.LaunchSpec{SessionID: "sess-pi", Harness: HarnessName},
		sink:         sink,
		contextLimit: 200000,
		turn:         turn,
	}

	// 1. Assistant message_end emits live context event and sets turn.usage context pair.
	emit := func(kind, raw string) {
		t.Helper()
		if err := sess.handleEvent(kind, json.RawMessage(raw)); err != nil {
			t.Fatalf("handleEvent(%s): %v", kind, err)
		}
	}
	emit("message_start", `{"message":{"role":"assistant"}}`)
	emit("message_end", `{"message":{"role":"assistant","responseId":"r1","stopReason":"toolUse","usage":{"input":150000,"output":2000,"cacheRead":30000,"totalTokens":182000}}}`)
	// Duplicate responseId must not emit a duplicate context event.
	emit("message_end", `{"message":{"role":"assistant","responseId":"r1","stopReason":"toolUse","usage":{"input":150000,"output":2000,"cacheRead":30000,"totalTokens":182000}}}`)
	// Aborted/error messages must not overwrite context occupancy.
	emit("message_start", `{"message":{"role":"assistant"}}`)
	emit("message_end", `{"message":{"role":"assistant","responseId":"r2","stopReason":"error","usage":{"input":10,"output":0,"totalTokens":10}}}`)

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
	if len(ctxEvents) != 1 || ctxEvents[0].ContextUsed != 182000 || ctxEvents[0].ContextLimit != 200000 {
		t.Fatalf("unexpected live context events: %+v", ctxEvents)
	}
	if turn.usage == nil || turn.usage.ContextUsed == nil || *turn.usage.ContextUsed != 182000 || turn.usage.ContextLimit == nil || *turn.usage.ContextLimit != 200000 {
		t.Fatalf("unexpected turn.usage context: %+v", turn.usage)
	}

	// 2. Confirmed tokensAfter from compaction updates turn.usage and emits a live context event.
	sink.events = nil
	emit("auto_compaction_start", `{}`)
	emit("auto_compaction_end", `{"result":{"tokensBefore":182000,"tokensAfter":36000}}`)
	ctxEvents = nil
	for _, ev := range sink.events {
		if ev.Kind == domain.StreamEventKindContext {
			var p domain.ContextEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatalf("unmarshal context: %v", err)
			}
			ctxEvents = append(ctxEvents, p)
		}
	}
	if len(ctxEvents) != 1 || ctxEvents[0].ContextUsed != 36000 || ctxEvents[0].ContextLimit != 200000 {
		t.Fatalf("expected post-compaction context event, got %+v", ctxEvents)
	}
	if turn.usage.ContextUsed == nil || *turn.usage.ContextUsed != 36000 {
		t.Fatalf("expected turn.usage.ContextUsed updated to 36000, got %+v", turn.usage)
	}

	// 3. Estimate-only compaction clears stale pre-compaction context on turn.usage.
	emit("auto_compaction_start", `{}`)
	emit("auto_compaction_end", `{"result":{"tokensBefore":36000,"estimatedTokensAfter":18000}}`)
	if turn.usage.ContextUsed != nil || turn.usage.ContextLimit != nil {
		t.Fatalf("expected turn.usage context cleared after estimate-only compaction, got %+v", turn.usage)
	}

	// 4. Subsequent message_end without totalTokens sums component tokens cleanly.
	sink.events = nil
	emit("message_start", `{"message":{"role":"assistant"}}`)
	emit("message_end", `{"message":{"role":"assistant","responseId":"r3","stopReason":"stop","usage":{"input":12000,"output":500,"cacheRead":8000,"cacheWrite":1000}}}`)
	if turn.usage.ContextUsed == nil || *turn.usage.ContextUsed != 21500 {
		t.Fatalf("expected summed component context 21500, got %+v", turn.usage)
	}
}

func TestPiOpenContextWindowFromStateAndSetModel(t *testing.T) {
	// 1. Default model from get_state sets contextLimit.
	cfg1, _ := fakeConfig(t, "context-window")
	raw1 := startSession(t, New(cfg1), launchSpec(t), nil)
	if s1 := raw1.(*Session); s1.contextLimit != 200000 {
		t.Fatalf("default contextLimit = %d, want 200000", s1.contextLimit)
	}

	// 2. Explicit set_model returning contextWindow uses the newly selected model's window.
	spec2 := launchSpec(t)
	spec2.ModelID = "other/base"
	cfg2, _ := fakeConfig(t, "context-window")
	raw2 := startSession(t, New(cfg2), spec2, nil)
	if s2 := raw2.(*Session); s2.contextLimit != 128000 {
		t.Fatalf("selected contextLimit = %d, want 128000", s2.contextLimit)
	}

	// 3. Switching to a different model whose set_model omits contextWindow must not reuse the old model's window.
	spec3 := launchSpec(t)
	spec3.ModelID = "other/strict"
	cfg3, _ := fakeConfig(t, "context-window")
	raw3 := startSession(t, New(cfg3), spec3, nil)
	if s3 := raw3.(*Session); s3.contextLimit != 0 {
		t.Fatalf("switched model without window contextLimit = %d, want 0", s3.contextLimit)
	}
}
