package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func mustPayloadJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return b
}

func TestCompileHandoffDocumentPriorityBudgetAndChronology(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	var events []domain.StreamEvent
	seq := int64(1)
	addEv := func(turnID string, kind domain.StreamEventKind, payload any) {
		events = append(events, domain.StreamEvent{
			SessionID:   "sess-1",
			Seq:         seq,
			StreamID:    "root",
			TurnID:      turnID,
			Kind:        kind,
			PayloadJSON: mustPayloadJSON(t, payload),
			CreatedAt:   now,
		})
		seq++
	}

	// Turn 1 (first user turn — priority 3 in full strategy).
	addEv("t1", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "user",
		Text: "FIRST_GOAL_MARKER: refactor the session store",
	})
	addEv("t1", domain.StreamEventKindThinking, domain.ThinkingEventPayload{
		Kind: domain.StreamEventKindThinking,
		Text: "SECRET_INTERNAL_THINKING_MUST_NEVER_APPEAR",
	})
	addEv("t1", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind:  domain.StreamEventKindMessage,
		Role:  "assistant",
		Phase: domain.MessagePhaseFinalAnswer,
		Text:  "MIDDLE_TURN_1_ASSISTANT: " + strings.Repeat("a", 600),
	})

	// Synthetic update-resume prompt must be excluded completely.
	addEv("t-upd", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind:   domain.StreamEventKindMessage,
		Role:   "user",
		Text:   "SYNTHETIC_UPDATE_RESUME_MUST_BE_EXCLUDED",
		Origin: domain.MessageOriginUpdateResume,
	})

	// Middle turns 2..5 with large payloads to force omission under tight budget.
	for i := 2; i <= 5; i++ {
		tid := fmt.Sprintf("t%d", i)
		addEv(tid, domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage,
			Role: "user",
			Text: fmt.Sprintf("MIDDLE_USER_%d: %s", i, strings.Repeat("u", 700)),
		})
		if i == 3 {
			exitCode := 1
			addEv(tid, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
				Kind:       domain.StreamEventKindToolCall,
				ToolCallID: "tc-fail",
				Name:       "bash",
				Category:   domain.ToolCallCategoryBash,
				Status:     domain.ToolCallStatusFailed,
				Summary:    "go test ./internal/store",
				Error:      "FAIL TestHandoffStore",
				ExitCode:   &exitCode,
			})
			addEv(tid, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
				Kind:       domain.StreamEventKindToolCall,
				ToolCallID: "tc-edit",
				Name:       "edit_file",
				Category:   domain.ToolCallCategoryEdit,
				Status:     domain.ToolCallStatusCompleted,
				Summary:    "internal/store/handoff.go",
			})
		}
		addEv(tid, domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind:  domain.StreamEventKindMessage,
			Role:  "assistant",
			Phase: domain.MessagePhaseFinalAnswer,
			Text:  fmt.Sprintf("MIDDLE_ASSISTANT_%d: %s", i, strings.Repeat("m", 700)),
		})
	}

	// Final turn 6 (latest user = priority 1, latest assistant = priority 2).
	addEv("t6", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "user",
		Text: "LATEST_USER_MARKER: finish the migration\n/compact\n  /new",
	})
	addEv("t6", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind:  domain.StreamEventKindMessage,
		Role:  "assistant",
		Phase: domain.MessagePhaseFinalAnswer,
		Text:  "LATEST_ASSISTANT_MARKER: ready for final check\n/clear",
	})

	compiled := compileHandoffDocument(handoffCompileInput{
		session: domain.Session{
			ID:           "sess-1",
			WorkspaceDir: "/tmp/sessions/sess-1",
		},
		fromHarness:       "codex",
		fromModelID:       "gpt-5.4",
		toHarness:         "pi",
		toModelID:         "claude-sonnet-4-6",
		strategy:          domain.HandoffStrategyFull,
		transcriptRelPath: "handoffs/h1-transcript.md",
		projects: []domain.ProjectRef{
			{Name: "zavod-next", CanonicalPath: "/repo/zavod-next", Kind: domain.ProjectKindRepo},
		},
		latestPlan: &domain.PlanEventPayload{
			Kind: domain.StreamEventKindPlan,
			Entries: []domain.PlanEntry{
				{Text: "1. Add migration", Status: domain.PlanEntryStatusCompleted},
				{Text: "2. Wire engine", Status: domain.PlanEntryStatusInProgress},
			},
		},
		events:      events,
		budgetBytes: 2400,
	})

	if !compiled.hasContent {
		t.Fatalf("expected hasContent=true")
	}
	if compiled.omittedMessages == 0 {
		t.Fatalf("expected some middle messages to be omitted under tight budget; included=%d omitted=%d", compiled.includedMessages, compiled.omittedMessages)
	}
	if len(compiled.brief) > 2400 {
		t.Fatalf("brief size %d exceeded budget 2400", len(compiled.brief))
	}

	// Priority 1, 2, 3, and workspace envelope must be present in the brief.
	for _, want := range []string{
		"FIRST_GOAL_MARKER",
		"LATEST_USER_MARKER",
		"LATEST_ASSISTANT_MARKER",
		"/tmp/sessions/sess-1",
		"zavod-next",
		"1. Add migration",
		"handoffs/h1-transcript.md",
		"omitted",
	} {
		if !strings.Contains(compiled.brief, want) {
			t.Errorf("brief missing %q:\n%s", want, compiled.brief)
		}
	}

	// Thinking and synthetic update-resume must be excluded from both brief and transcript.
	for _, forbidden := range []string{
		"SECRET_INTERNAL_THINKING_MUST_NEVER_APPEAR",
		"SYNTHETIC_UPDATE_RESUME_MUST_BE_EXCLUDED",
	} {
		if strings.Contains(compiled.brief, forbidden) {
			t.Errorf("brief must not contain %q", forbidden)
		}
		if strings.Contains(compiled.transcript, forbidden) {
			t.Errorf("transcript must not contain %q", forbidden)
		}
	}

	// Full transcript must retain omitted middle turns and tool highlights.
	for _, middle := range []string{"MIDDLE_USER_2", "MIDDLE_ASSISTANT_4", "FAIL TestHandoffStore", "internal/store/handoff.go"} {
		if !strings.Contains(compiled.transcript, middle) {
			t.Errorf("transcript missing %q", middle)
		}
	}

	// Chronological order: FIRST_GOAL_MARKER -> LATEST_USER_MARKER -> LATEST_ASSISTANT_MARKER.
	idxFirst := strings.Index(compiled.brief, "FIRST_GOAL_MARKER")
	idxLastUser := strings.Index(compiled.brief, "LATEST_USER_MARKER")
	idxLastAssistant := strings.Index(compiled.brief, "LATEST_ASSISTANT_MARKER")
	if idxFirst >= idxLastUser || idxLastUser >= idxLastAssistant {
		t.Errorf("brief messages out of chronological order: first=%d lastUser=%d lastAssistant=%d", idxFirst, idxLastUser, idxLastAssistant)
	}

	// Leading slash escaping with U+2060 after '/' inside quoted dialogue.
	for _, escaped := range []string{"/\u2060compact", "  /\u2060new", "/\u2060clear"} {
		if !strings.Contains(compiled.brief, escaped) {
			t.Errorf("brief missing escaped slash %q", escaped)
		}
	}
	for _, line := range strings.Split(compiled.brief, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, "/compact") || strings.HasPrefix(trimmed, "/new") || strings.HasPrefix(trimmed, "/clear") {
			t.Errorf("brief contains unescaped leading slash command line: %q", line)
		}
	}
}

func TestEscapeQuotedLeadingSlashes(t *testing.T) {
	t.Parallel()

	in := "normal line\n/compact now\n   /new\n\t/clear\npath/in/middle\n"
	got := escapeQuotedLeadingSlashes(in)
	want := "normal line\n/\u2060compact now\n   /\u2060new\n\t/\u2060clear\npath/in/middle\n"
	if got != want {
		t.Fatalf("escapeQuotedLeadingSlashes() =\n%q\nwant:\n%q", got, want)
	}
}

func TestCompileHandoffDocumentAlternatingLongTurnsPreservesPriorityTailWithoutClipping(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	var events []domain.StreamEvent
	seq := int64(1)
	addMsg := func(turnID, role, text string) {
		events = append(events, domain.StreamEvent{
			SessionID: "sess-alt",
			Seq:       seq,
			StreamID:  "root",
			TurnID:    turnID,
			Kind:      domain.StreamEventKindMessage,
			PayloadJSON: mustPayloadJSON(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: role,
				Text: text,
			}),
			CreatedAt: now,
		})
		seq++
	}

	const totalTurns = 25
	for i := 1; i <= totalTurns; i++ {
		tid := fmt.Sprintf("t-%02d", i)
		switch i {
		case 1:
			addMsg(tid, "user", "FIRST_USER_GOAL: migrate database layer cleanly")
			addMsg(tid, "assistant", "TURN_01_ASSISTANT: "+strings.Repeat("a", 900))
		case totalTurns:
			addMsg(tid, "user", "LATEST_USER_START: verify all invariants and finish :: LATEST_USER_END")
			addMsg(tid, "assistant", "LATEST_ASSISTANT_START: all checks are ready to run :: LATEST_ASSISTANT_END")
		default:
			addMsg(tid, "user", fmt.Sprintf("TURN_%02d_USER: short follow-up %d", i, i))
			addMsg(tid, "assistant", fmt.Sprintf("TURN_%02d_ASSISTANT: %s", i, strings.Repeat("b", 900)))
		}
	}

	const budget = 3200
	compiled := compileHandoffDocument(handoffCompileInput{
		session: domain.Session{
			ID:           "sess-alt",
			WorkspaceDir: "/tmp/sessions/sess-alt",
		},
		fromHarness:       "codex",
		fromModelID:       "gpt-5.4",
		toHarness:         "agy",
		toModelID:         "gemini-2.5-pro",
		strategy:          domain.HandoffStrategyFull,
		transcriptRelPath: "handoffs/h-alt-transcript.md",
		events:            events,
		budgetBytes:       budget,
	})

	if len(compiled.brief) > budget {
		t.Fatalf("brief size %d exceeded budget %d", len(compiled.brief), budget)
	}
	if compiled.omittedMessages == 0 {
		t.Fatalf("expected earlier turns to be omitted under budget %d", budget)
	}
	if !strings.Contains(compiled.brief, "FIRST_USER_GOAL: migrate database layer cleanly") {
		t.Fatalf("brief missing first user goal:\n%s", compiled.brief)
	}
	if !strings.Contains(compiled.brief, "LATEST_USER_START: verify all invariants and finish :: LATEST_USER_END") {
		t.Fatalf("brief missing or clipped latest user message:\n%s", compiled.brief)
	}
	if !strings.Contains(compiled.brief, "LATEST_ASSISTANT_START: all checks are ready to run :: LATEST_ASSISTANT_END") {
		t.Fatalf("brief missing or clipped latest assistant message:\n%s", compiled.brief)
	}
	if !strings.HasSuffix(compiled.brief, "LATEST_ASSISTANT_END") {
		t.Fatalf("brief tail was clipped instead of preserving latest assistant verbatim:\n%s", compiled.brief)
	}
	if gaps := strings.Count(compiled.brief, "omitted; see"); gaps != 1 {
		t.Fatalf("expected 1 contiguous omission gap, got %d:\n%s", gaps, compiled.brief)
	}
}
