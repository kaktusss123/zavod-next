package store

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func openAutoRenameTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(t.Context(), filepath.Join(t.TempDir(), "test.db"),
		WithNodeID("node-1"),
		WithNodeEpoch("epoch-1"),
	)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func mustMarshalJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return raw
}

func TestReadSessionDialogue(t *testing.T) {
	ctx := t.Context()
	st := openAutoRenameTestStore(t)

	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Initial placeholder",
		Harness: "agy",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := created.Session.ID

	// Create a subagent stream to verify subagent messages are excluded.
	subStreamID := "sub-1"
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:             subStreamID,
		SessionID:      sid,
		ParentStreamID: "root",
		Role:           domain.StreamRoleSubagent,
		Title:          "Subagent",
		Harness:        "agy",
		Status:         domain.StreamStatusRunning,
		StartedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertStream: %v", err)
	}

	events := []domain.NewStreamEvent{
		// Turn 1: user prompt with attachments + delta-only assistant chunks (agy style)
		{
			StreamID: "root",
			TurnID:   "turn-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalJSON(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "user",
				Text: "Debug login failure",
				Attachments: []domain.AttachmentRef{
					{ID: "att-1", Name: "auth.log", RelativePath: "uploads/att-1-auth.log"},
				},
			}),
		},
		{
			StreamID: "root",
			TurnID:   "turn-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalJSON(t, domain.MessageEventPayload{
				Kind:  domain.StreamEventKindMessage,
				Role:  "assistant",
				Text:  "Checking ",
				Delta: true,
			}),
		},
		{
			StreamID: "root",
			TurnID:   "turn-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalJSON(t, domain.MessageEventPayload{
				Kind:  domain.StreamEventKindMessage,
				Role:  "assistant",
				Text:  "token validation.",
				Delta: true,
			}),
		},
		// Subagent message on child stream (must be ignored)
		{
			StreamID: subStreamID,
			TurnID:   "sub-turn-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalJSON(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "Subagent internal note",
			}),
		},
		// Synthetic update_resume user message (must be ignored)
		{
			StreamID: "root",
			TurnID:   "turn-resume",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalJSON(t, domain.MessageEventPayload{
				Kind:   domain.StreamEventKindMessage,
				Role:   "user",
				Origin: domain.MessageOriginUpdateResume,
				Text:   "ZAVOD server restarted to apply an update...",
			}),
		},
		// Secret-marked message (must be ignored)
		{
			StreamID:    "root",
			TurnID:      "turn-secret",
			Kind:        domain.StreamEventKindMessage,
			PayloadJSON: json.RawMessage(`{"kind":"message","role":"user","text":"SECRET_TOKEN_XYZ","isSecret":true}`),
		},
		// Turn 2: user message + codex-style delta chunks + finalized non-delta assistant text
		{
			StreamID: "root",
			TurnID:   "turn-2",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalJSON(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "user",
				Text: "Apply the fix and add tests",
			}),
		},
		{
			StreamID: "root",
			TurnID:   "turn-2",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalJSON(t, domain.MessageEventPayload{
				Kind:  domain.StreamEventKindMessage,
				Role:  "assistant",
				Text:  "Delta chunk that should not duplicate",
				Delta: true,
			}),
		},
		{
			StreamID: "root",
			TurnID:   "turn-2",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalJSON(t, domain.MessageEventPayload{
				Kind:  domain.StreamEventKindMessage,
				Role:  "assistant",
				Text:  "Finalized fix summary",
				Delta: false,
			}),
		},
	}

	if _, err := st.AppendEvents(ctx, sid, events); err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}

	got, err := st.ReadSessionDialogue(ctx, sid)
	if err != nil {
		t.Fatalf("ReadSessionDialogue: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("len(dialogue) = %d, want 4: %+v", len(got), got)
	}
	if got[0].Role != "user" || got[0].Text != "Debug login failure" || len(got[0].AttachmentNames) != 1 || got[0].AttachmentNames[0] != "auth.log" {
		t.Fatalf("got[0] = %+v", got[0])
	}
	if got[1].Role != "assistant" || got[1].Text != "Checking token validation." {
		t.Fatalf("got[1] = %+v, want concatenated delta text", got[1])
	}
	if got[2].Role != "user" || got[2].Text != "Apply the fix and add tests" {
		t.Fatalf("got[2] = %+v", got[2])
	}
	if got[3].Role != "assistant" || got[3].Text != "Finalized fix summary" {
		t.Fatalf("got[3] = %+v, want finalized text without delta duplication", got[3])
	}

	// Deleted or missing session returns ErrNotFound.
	if _, err := st.DeleteSession(ctx, sid); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := st.ReadSessionDialogue(ctx, sid); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ReadSessionDialogue(deleted) err = %v, want ErrNotFound", err)
	}
}

func TestUpdateSessionTitleIfMatch(t *testing.T) {
	ctx := t.Context()
	st := openAutoRenameTestStore(t)

	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Placeholder title",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := created.Session.ID

	// Mismatched expectedTitle does not overwrite or emit event.
	cur, ev, ok, err := st.UpdateSessionTitleIfMatch(ctx, sid, "Wrong expected", "New title")
	if err != nil {
		t.Fatalf("UpdateSessionTitleIfMatch mismatch err: %v", err)
	}
	if ok || ev != nil || cur.Title != "Placeholder title" {
		t.Fatalf("mismatch got (%q, %v, %v), want unchanged false nil", cur.Title, ev, ok)
	}

	// Matching expectedTitle updates title, emits session updated event, and updates FTS index.
	updatedSess, ev, ok, err := st.UpdateSessionTitleIfMatch(ctx, sid, "Placeholder title", "Auth token refresh fix")
	if err != nil {
		t.Fatalf("UpdateSessionTitleIfMatch match err: %v", err)
	}
	if !ok || ev == nil || updatedSess.Title != "Auth token refresh fix" {
		t.Fatalf("match got (%q, %v, %v), want updated true + event", updatedSess.Title, ev, ok)
	}
	if ev.Kind != domain.StreamEventKindSession {
		t.Fatalf("ev.Kind = %q, want %q", ev.Kind, domain.StreamEventKindSession)
	}
	var payload domain.SessionEventPayload
	if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
		t.Fatalf("unmarshal session event: %v", err)
	}
	if payload.Action != domain.SessionMutationUpdated || payload.Session == nil || payload.Session.Title != "Auth token refresh fix" {
		t.Fatalf("unexpected session event payload: %+v", payload)
	}

	// Verify FTS search finds the new title.
	searchRes, err := st.SearchSessions(ctx, "node-1", "refresh", 10, true)
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(searchRes.Hits) != 1 || searchRes.Hits[0].SessionID != sid {
		t.Fatalf("SearchSessions hits = %+v, want hit for %s", searchRes.Hits, sid)
	}

	// Missing session returns ErrNotFound.
	if _, _, _, err := st.UpdateSessionTitleIfMatch(ctx, "missing-id", "a", "b"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("UpdateSessionTitleIfMatch(missing) err = %v, want ErrNotFound", err)
	}
}

func TestNodeSettingsAutoRenamePersistence(t *testing.T) {
	ctx := t.Context()
	st := openAutoRenameTestStore(t)

	updated, err := st.UpdateNodeSettings(ctx, 0, domain.NodeSettings{
		AutoRename: domain.AutoRenameSettings{
			Enabled:       true,
			Harness:       "PI",
			ModelID:       "anthropic/claude-haiku-4-5",
			ThinkingLevel: "off",
		},
	})
	if err != nil {
		t.Fatalf("UpdateNodeSettings: %v", err)
	}
	if updated.Settings.AutoRename.Harness != "pi" || !updated.Settings.AutoRename.IsConfigured() {
		t.Fatalf("unexpected saved autoRename: %+v", updated.Settings.AutoRename)
	}

	loaded, err := st.GetNodeSettings(ctx)
	if err != nil {
		t.Fatalf("GetNodeSettings: %v", err)
	}
	if loaded.Settings.AutoRename != updated.Settings.AutoRename {
		t.Fatalf("loaded autoRename = %+v, want %+v", loaded.Settings.AutoRename, updated.Settings.AutoRename)
	}
}
