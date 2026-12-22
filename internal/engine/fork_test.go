package engine

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func mustForkEvent(t *testing.T, seq int64, turnID string, kind domain.StreamEventKind, payload any) domain.StreamEvent {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return domain.StreamEvent{
		Seq:         seq,
		SessionID:   "sess-1",
		StreamID:    "sess-1:root",
		TurnID:      turnID,
		Kind:        kind,
		PayloadJSON: raw,
		CreatedAt:   time.Date(2026, 12, 22, 10, int(seq), 0, 0, time.UTC),
	}
}

func TestPlanForkCutoff(t *testing.T) {
	events := []domain.StreamEvent{
		// Turn 1: user message + streamed assistant deltas + final assistant message + completed turn
		mustForkEvent(t, 1, "t1", domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "user", Text: "First prompt",
		}),
		mustForkEvent(t, 2, "t1", domain.StreamEventKindTurn, domain.TurnEventPayload{
			Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted,
		}),
		mustForkEvent(t, 3, "t1", domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m1", Text: "First ", Delta: true,
		}),
		mustForkEvent(t, 4, "t1", domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m1", Text: "First reply", Delta: false,
		}),
		mustForkEvent(t, 5, "t1", domain.StreamEventKindTurn, domain.TurnEventPayload{
			Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
		}),
		// Turn 2: user message + tool call + commentary + final answer + completed turn
		mustForkEvent(t, 6, "t2", domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "user", Text: "Second prompt",
		}),
		mustForkEvent(t, 7, "t2", domain.StreamEventKindTurn, domain.TurnEventPayload{
			Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted,
		}),
		mustForkEvent(t, 8, "t2", domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m2a", Text: "Checking files",
		}),
		mustForkEvent(t, 9, "t2", domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc1", Name: "bash", Status: domain.ToolCallStatusCompleted, Summary: "ls",
		}),
		mustForkEvent(t, 10, "t2", domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m2b", Text: "Second reply",
		}),
		mustForkEvent(t, 11, "t2", domain.StreamEventKindTurn, domain.TurnEventPayload{
			Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
		}),
	}

	t.Run("user message 2 cuts strictly before turn 2 and prefills text", func(t *testing.T) {
		plan, err := planForkCutoff(events, 6, "")
		if err != nil {
			t.Fatalf("planForkCutoff: %v", err)
		}
		if plan.cutoffSeq != 5 {
			t.Fatalf("cutoffSeq = %d, want 5", plan.cutoffSeq)
		}
		if plan.prefillText != "Second prompt" {
			t.Fatalf("prefillText = %q, want %q", plan.prefillText, "Second prompt")
		}
		if plan.isTip {
			t.Fatalf("expected isTip=false")
		}
		if !plan.canNativeTurnFork || plan.dropTurnsFromEnd != 1 {
			t.Fatalf("canNativeTurnFork=%v dropTurnsFromEnd=%d, want true/1", plan.canNativeTurnFork, plan.dropTurnsFromEnd)
		}
		if plan.piCutBeforeUserIndex != 1 || plan.piCutBeforeUserText != "Second prompt" {
			t.Fatalf("pi user cut = (%d, %q), want (1, %q)", plan.piCutBeforeUserIndex, plan.piCutBeforeUserText, "Second prompt")
		}
	})

	t.Run("assistant message 1 matched by initial delta seq includes final message and terminal turn event", func(t *testing.T) {
		plan, err := planForkCutoff(events, 3, "")
		if err != nil {
			t.Fatalf("planForkCutoff: %v", err)
		}
		if plan.cutoffSeq != 5 {
			t.Fatalf("cutoffSeq = %d, want 5", plan.cutoffSeq)
		}
		if plan.prefillText != "" {
			t.Fatalf("prefillText = %q, want empty", plan.prefillText)
		}
		if !plan.canNativeTurnFork || plan.dropTurnsFromEnd != 1 {
			t.Fatalf("canNativeTurnFork=%v dropTurnsFromEnd=%d, want true/1", plan.canNativeTurnFork, plan.dropTurnsFromEnd)
		}
		if plan.piCutAfterAsstIndex != 0 || plan.piCutAfterAsstText != "First reply" {
			t.Fatalf("pi asst cut = (%d, %q), want (0, %q)", plan.piCutAfterAsstIndex, plan.piCutAfterAsstText, "First reply")
		}
	})

	t.Run("mid-turn assistant message cuts before trailing tool call and marks open turn", func(t *testing.T) {
		plan, err := planForkCutoff(events, 8, domain.ForkAnchorModeAfter)
		if err != nil {
			t.Fatalf("planForkCutoff: %v", err)
		}
		if plan.cutoffSeq != 8 {
			t.Fatalf("cutoffSeq = %d, want 8", plan.cutoffSeq)
		}
		if plan.openTurnIDAtCutoff != "t2" {
			t.Fatalf("openTurnIDAtCutoff = %q, want t2", plan.openTurnIDAtCutoff)
		}
		if plan.canNativeTurnFork {
			t.Fatalf("expected canNativeTurnFork=false for mid-turn cut")
		}
	})

	t.Run("final assistant message of latest turn is tip", func(t *testing.T) {
		plan, err := planForkCutoff(events, 10, "")
		if err != nil {
			t.Fatalf("planForkCutoff: %v", err)
		}
		if plan.cutoffSeq != 11 || !plan.isTip || !plan.canNativeTurnFork || plan.dropTurnsFromEnd != 0 {
			t.Fatalf("unexpected tip plan: %+v", plan)
		}
	})

	t.Run("first user message yields empty prefix with prefillText", func(t *testing.T) {
		plan, err := planForkCutoff(events, 1, "")
		if err != nil {
			t.Fatalf("planForkCutoff: %v", err)
		}
		if plan.cutoffSeq != 0 || plan.includedDialogueCount != 0 || plan.prefillText != "First prompt" {
			t.Fatalf("unexpected first-user plan: %+v", plan)
		}
	})

	t.Run("rejects synthetic system user message", func(t *testing.T) {
		withSynthetic := append([]domain.StreamEvent(nil), events...)
		withSynthetic = append(withSynthetic, mustForkEvent(t, 12, "t3", domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "user", Origin: domain.MessageOriginUpdateResume, Text: "Resumed",
		}))
		if _, err := planForkCutoff(withSynthetic, 12, ""); err == nil {
			t.Fatalf("expected error for synthetic message anchor")
		}
	})
}
