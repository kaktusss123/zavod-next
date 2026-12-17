package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/migrations"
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
	cur, ev, ok, err := st.UpdateSessionTitleIfMatch(ctx, sid, "Wrong expected", "New title", false)
	if err != nil {
		t.Fatalf("UpdateSessionTitleIfMatch mismatch err: %v", err)
	}
	if ok || ev != nil || cur.Title != "Placeholder title" {
		t.Fatalf("mismatch got (%q, %v, %v), want unchanged false nil", cur.Title, ev, ok)
	}

	// Matching expectedTitle updates title, emits session updated event, and updates FTS index.
	updatedSess, ev, ok, err := st.UpdateSessionTitleIfMatch(ctx, sid, "Placeholder title", "Auth token refresh fix", false)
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
	if _, _, _, err := st.UpdateSessionTitleIfMatch(ctx, "missing-id", "a", "b", false); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("UpdateSessionTitleIfMatch(missing) err = %v, want ErrNotFound", err)
	}
}

func TestTitleManualPersistenceCASAndLegacyMigrationDefault(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("persists title_manual on create and patch and enforces allowManual CAS", func(t *testing.T) {
		t.Parallel()
		st := openAutoRenameTestStore(t)

		autoSess, err := st.CreateSession(ctx, domain.CreateSessionCmd{
			Title:       "Draft placeholder",
			TitleManual: false,
			Harness:     "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession(auto): %v", err)
		}
		if autoSess.Session.TitleManual {
			t.Fatalf("auto session TitleManual = true, want false")
		}

		manualSess, err := st.CreateSession(ctx, domain.CreateSessionCmd{
			Title:       "User named session",
			TitleManual: true,
			Harness:     "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession(manual): %v", err)
		}
		if !manualSess.Session.TitleManual {
			t.Fatalf("manual session TitleManual = false, want true")
		}

		// Background auto-rename (allowManual=false) must NOT overwrite a manual title
		// even when expectedTitle matches.
		cur, ev, ok, err := st.UpdateSessionTitleIfMatch(ctx, manualSess.Session.ID, "User named session", "Auto generated", false)
		if err != nil {
			t.Fatalf("UpdateSessionTitleIfMatch(allowManual=false): %v", err)
		}
		if ok || ev != nil || cur.Title != "User named session" {
			t.Fatalf("manual title was overwritten by auto-rename: (%q, %v, %v)", cur.Title, ev, ok)
		}

		// Explicit regeneration (allowManual=true) succeeds when expectedTitle matches,
		// and fails CAS when expectedTitle is stale.
		cur, ev, ok, err = st.UpdateSessionTitleIfMatch(ctx, manualSess.Session.ID, "Stale title", "Regenerated", true)
		if err != nil || ok || ev != nil || cur.Title != "User named session" {
			t.Fatalf("stale allowManual CAS got (%q, %v, %v, %v), want unchanged", cur.Title, ev, ok, err)
		}
		updated, ev, ok, err := st.UpdateSessionTitleIfMatch(ctx, manualSess.Session.ID, "User named session", "Regenerated title", true)
		if err != nil || !ok || ev == nil || updated.Title != "Regenerated title" {
			t.Fatalf("matching allowManual CAS got (%q, %v, %v, %v), want updated", updated.Title, ev, ok, err)
		}

		// Patching non-title metadata preserves TitleManual=false.
		model := "gpt-5.4"
		patchedModel, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
			SessionID: autoSess.Session.ID,
			ModelID:   &model,
		})
		if err != nil {
			t.Fatalf("PatchSession(model): %v", err)
		}
		if patchedModel.TitleManual {
			t.Fatalf("patching ModelID unexpectedly set TitleManual=true")
		}

		// Patching Title sets TitleManual=true in SQLite even when keeping the same string,
		// blocking subsequent background auto-rename.
		sameTitle := "Draft placeholder"
		patchedTitle, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
			SessionID: autoSess.Session.ID,
			Title:     &sameTitle,
		})
		if err != nil {
			t.Fatalf("PatchSession(title): %v", err)
		}
		if !patchedTitle.TitleManual {
			t.Fatalf("patching Title did not set TitleManual=true")
		}
		reloaded, err := st.GetSession(ctx, autoSess.Session.ID)
		if err != nil || !reloaded.TitleManual {
			t.Fatalf("GetSession after title patch = (%+v, %v), want TitleManual=true", reloaded, err)
		}
		_, ev, ok, err = st.UpdateSessionTitleIfMatch(ctx, autoSess.Session.ID, "Draft placeholder", "Auto overwrite", false)
		if err != nil || ok || ev != nil {
			t.Fatalf("auto-rename overwrote manually patched title: (ok=%v, ev=%v, err=%v)", ok, ev, err)
		}
	})

	t.Run("legacy pre-migration sessions default to protected title_manual=1", func(t *testing.T) {
		t.Parallel()
		dbPath := filepath.Join(t.TempDir(), "legacy_title_manual.sqlite")
		writerDSN, _, err := buildDSNs(dbPath)
		if err != nil {
			t.Fatalf("buildDSNs: %v", err)
		}
		rawDB, err := sql.Open("sqlite", writerDSN)
		if err != nil {
			t.Fatalf("sql.Open: %v", err)
		}
		rawDB.SetMaxOpenConns(1)
		provider, err := goose.NewProvider(goose.DialectSQLite3, rawDB, migrations.FS)
		if err != nil {
			t.Fatalf("goose.NewProvider: %v", err)
		}
		if _, err := provider.UpTo(ctx, 25); err != nil {
			t.Fatalf("UpTo(25): %v", err)
		}
		if _, err := rawDB.ExecContext(ctx, `
			INSERT INTO sessions (
				id, title, harness, native_session_id, workspace_dir,
				model_id, thinking_level, permission_mode, status,
				queue_paused, active_launch_id, sandbox_restart_required,
				archived_at, deleted_at, created_at, updated_at
			) VALUES (
				'legacy-v25', 'Legacy Existing Title', 'codex', '', '/tmp',
				'', '', '', 'idle', 0, 0, 0, NULL, NULL,
				'2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z'
			)`); err != nil {
			t.Fatalf("seed v25 session: %v", err)
		}
		if err := rawDB.Close(); err != nil {
			t.Fatalf("close rawDB: %v", err)
		}

		st, err := Open(ctx, dbPath)
		if err != nil {
			t.Fatalf("Open upgraded store: %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })

		legacy, err := st.GetSession(ctx, "legacy-v25")
		if err != nil {
			t.Fatalf("GetSession(legacy-v25): %v", err)
		}
		if !legacy.TitleManual {
			t.Fatalf("legacy pre-migration session TitleManual = false, want true")
		}
		cur, ev, ok, err := st.UpdateSessionTitleIfMatch(ctx, "legacy-v25", "Legacy Existing Title", "Auto generated", false)
		if err != nil || ok || ev != nil || cur.Title != "Legacy Existing Title" {
			t.Fatalf("auto-rename overwrote legacy session: (%q, %v, %v, %v)", cur.Title, ev, ok, err)
		}
	})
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
