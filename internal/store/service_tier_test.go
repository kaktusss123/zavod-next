package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/migrations"
)

func TestSessionServiceTierMigrationAndPersistence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Upgrade a v22 database containing an existing session without service_tier.
	dbPath := filepath.Join(t.TempDir(), "service_tier_upgrade.sqlite")
	writerDSN, _, err := buildDSNs(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	rawDB, err := sql.Open("sqlite", writerDSN)
	if err != nil {
		t.Fatal(err)
	}
	rawDB.SetMaxOpenConns(1)
	provider, err := goose.NewProvider(goose.DialectSQLite3, rawDB, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 22); err != nil {
		t.Fatalf("UpTo(22): %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
		INSERT INTO sessions (
			id, title, harness, native_session_id, workspace_dir,
			model_id, thinking_level, permission_mode, status,
			queue_paused, active_launch_id, sandbox_restart_required,
			archived_at, deleted_at, created_at, updated_at
		) VALUES (
			'legacy-v22', 'Legacy', 'codex', '', '/tmp',
			'gpt-6.2-sol', 'high', 'on-request', 'idle',
			0, 0, 0, NULL, NULL, '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z'
		)`); err != nil {
		t.Fatalf("seed v22 session: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open upgraded store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	legacy, err := st.GetSession(ctx, "legacy-v22")
	if err != nil {
		t.Fatalf("GetSession(legacy-v22): %v", err)
	}
	if legacy.ServiceTier != "" {
		t.Fatalf("legacy session ServiceTier = %q, want empty", legacy.ServiceTier)
	}

	// 2. CreateSession persists ServiceTier and GetSession reads it back.
	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID:      "sess-tier",
		Title:          "Fast Codex",
		Harness:        "codex",
		ModelID:        "gpt-6.2-sol",
		ThinkingLevel:  "medium",
		ServiceTier:    "ultrafast",
		PermissionMode: "on-request",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if created.Session.ServiceTier != "ultrafast" {
		t.Fatalf("created ServiceTier = %q, want %q", created.Session.ServiceTier, "ultrafast")
	}

	// 3. Direct input snapshots SavedSettings.ServiceTier.
	lease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-tier-1",
		BodyHash:  "hash-tier-1",
		SessionID: "sess-tier",
		TurnID:    "turn-1",
		AttemptID: "att-tier-1",
		Mode:      domain.InputModeSend,
		Text:      "fast prompt",
	})
	if err != nil || lease.Event == nil {
		t.Fatalf("BeginDirectInput: lease=%+v err=%v", lease, err)
	}
	var msgPayload domain.MessageEventPayload
	if err := json.Unmarshal(lease.Event.PayloadJSON, &msgPayload); err != nil {
		t.Fatalf("unmarshal message event: %v", err)
	}
	if msgPayload.SavedSettings == nil || msgPayload.SavedSettings.ServiceTier != "ultrafast" {
		t.Fatalf("SavedSettings = %+v, want ServiceTier=ultrafast", msgPayload.SavedSettings)
	}

	// 4. PatchSession updates ServiceTier to explicit "default" and then clears it to "".
	stdTier := "default"
	patched, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID:   "sess-tier",
		ServiceTier: &stdTier,
	})
	if err != nil {
		t.Fatalf("PatchSession(default): %v", err)
	}
	if patched.ServiceTier != "default" {
		t.Fatalf("patched ServiceTier = %q, want %q", patched.ServiceTier, "default")
	}

	emptyTier := ""
	cleared, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID:   "sess-tier",
		ServiceTier: &emptyTier,
	})
	if err != nil {
		t.Fatalf("PatchSession(empty): %v", err)
	}
	if cleared.ServiceTier != "" {
		t.Fatalf("cleared ServiceTier = %q, want empty", cleared.ServiceTier)
	}

	reloaded, err := st.GetSession(ctx, "sess-tier")
	if err != nil {
		t.Fatalf("GetSession(sess-tier): %v", err)
	}
	if reloaded.ServiceTier != "" {
		t.Fatalf("reloaded ServiceTier = %q, want empty", reloaded.ServiceTier)
	}
}

func TestPatchSessionAtomicallyClearsThinkingLevelWithModelChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID:      "sess-model-reset",
		Title:          "Model parameter compatibility",
		Harness:        "codex",
		ModelID:        "gpt-6.2-sol",
		ThinkingLevel:  "high",
		ServiceTier:    "ultrafast",
		PermissionMode: "on-request",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if created.Session.ThinkingLevel != "high" || created.Session.ServiceTier != "ultrafast" {
		t.Fatalf("unexpected initial settings: %+v", created.Session)
	}

	// Omitting ThinkingLevel and ServiceTier preserves both values while updating ModelID.
	compatModel := "gpt-6.3-pro"
	preserved, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "sess-model-reset",
		ModelID:   &compatModel,
	})
	if err != nil {
		t.Fatalf("PatchSession(model only): %v", err)
	}
	if preserved.ModelID != compatModel || preserved.ThinkingLevel != "high" || preserved.ServiceTier != "ultrafast" {
		t.Fatalf("omitted fields were not preserved: %+v", preserved)
	}

	// Switching to a model without thinking levels or service tiers clears both atomically via empty string pointers.
	nextModel := "gpt-5-mini"
	emptyThinking := ""
	emptyTier := ""
	cleared, ev, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID:     "sess-model-reset",
		ModelID:       &nextModel,
		ThinkingLevel: &emptyThinking,
		ServiceTier:   &emptyTier,
	})
	if err != nil {
		t.Fatalf("PatchSession(atomic clear): %v", err)
	}
	if cleared.ModelID != nextModel || cleared.ThinkingLevel != "" || cleared.ServiceTier != "" {
		t.Fatalf("cleared session = %+v, want model=%q thinking='' serviceTier=''", cleared, nextModel)
	}

	var sessEv domain.SessionEventPayload
	if err := json.Unmarshal(ev.PayloadJSON, &sessEv); err != nil {
		t.Fatalf("unmarshal session event: %v", err)
	}
	if sessEv.Session == nil || sessEv.Session.ModelID != nextModel ||
		sessEv.Session.ThinkingLevel != "" || sessEv.Session.ServiceTier != "" {
		t.Fatalf("emitted session event = %+v, want cleared thinkingLevel and serviceTier", sessEv.Session)
	}

	reloaded, err := st.GetSession(ctx, "sess-model-reset")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if reloaded.ModelID != nextModel || reloaded.ThinkingLevel != "" || reloaded.ServiceTier != "" {
		t.Fatalf("reloaded session = %+v, want model=%q thinking='' serviceTier=''", reloaded, nextModel)
	}

	// Subsequent direct input snapshots the cleared settings rather than stale thinking/serviceTier.
	lease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-model-reset-1",
		BodyHash:  "hash-model-reset-1",
		SessionID: "sess-model-reset",
		TurnID:    "turn-1",
		AttemptID: "att-model-reset-1",
		Mode:      domain.InputModeSend,
		Text:      "verify cleared execution settings",
	})
	if err != nil || lease.Event == nil {
		t.Fatalf("BeginDirectInput: lease=%+v err=%v", lease, err)
	}
	var msgPayload domain.MessageEventPayload
	if err := json.Unmarshal(lease.Event.PayloadJSON, &msgPayload); err != nil {
		t.Fatalf("unmarshal message event: %v", err)
	}
	if msgPayload.SavedSettings == nil ||
		msgPayload.SavedSettings.ModelID != nextModel ||
		msgPayload.SavedSettings.ThinkingLevel != "" ||
		msgPayload.SavedSettings.ServiceTier != "" {
		t.Fatalf("SavedSettings = %+v, want model=%q with empty thinkingLevel and serviceTier",
			msgPayload.SavedSettings, nextModel)
	}
}
