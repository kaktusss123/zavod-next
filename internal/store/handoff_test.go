package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/migrations"
)

func TestMigration00027BackfillsSessionHarnessThreads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "backfill.db")

	writerDSN, _, err := buildDSNs(dbPath)
	if err != nil {
		t.Fatalf("buildDSNs: %v", err)
	}
	rawDB, err := sql.Open("sqlite", writerDSN)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = rawDB.Close() }()

	provider, err := goose.NewProvider(goose.DialectSQLite3, rawDB, migrations.FS)
	if err != nil {
		t.Fatalf("goose.NewProvider: %v", err)
	}
	if _, err := provider.UpTo(ctx, 26); err != nil {
		t.Fatalf("UpTo(26): %v", err)
	}

	now := "2026-12-17T10:00:00Z"
	if _, err := rawDB.ExecContext(ctx, `
		INSERT INTO sessions (
			id, title, title_manual, harness, native_session_id, workspace_dir,
			model_id, thinking_level, service_tier, permission_mode, status,
			queue_paused, active_launch_id, sandbox_restart_required,
			created_at, updated_at, status_changed_at
		) VALUES
			('sess-live', 'Live', 1, 'codex', 'codex-thread-1', '/tmp/s1', 'gpt-5', 'high', '', 'on-request', 'idle', 0, 0, 0, ?, ?, ?),
			('sess-empty', 'Empty', 1, 'agy', '', '/tmp/s2', 'gemini', 'medium', '', 'default', 'idle', 0, 0, 0, ?, ?, ?),
			('sess-deleted', 'Del', 1, 'codex', 'codex-del', '/tmp/s3', 'gpt-5', '', '', 'on-request', 'idle', 0, 0, 0, ?, ?, ?)
	`, now, now, now, now, now, now, now, now, now); err != nil {
		t.Fatalf("seed sessions: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `UPDATE sessions SET deleted_at = ? WHERE id = 'sess-deleted'`, now); err != nil {
		t.Fatalf("mark deleted: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
		INSERT INTO streams (id, session_id, parent_stream_id, parent_tool_call_id, role, title, harness, model_id, status, started_at)
		VALUES ('sess-live:root', 'sess-live', '', '', 'root', 'Live', 'codex', 'gpt-5', 'running', ?)
	`, now); err != nil {
		t.Fatalf("seed stream: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
		INSERT INTO stream_events (seq, session_id, stream_id, turn_id, kind, payload_json, created_at)
		VALUES
			(5, 'sess-live', 'sess-live:root', 't1', 'message', '{"kind":"message","role":"user","text":"hi"}', ?),
			(9, 'sess-live', 'sess-live:root', 't1', 'turn', '{"kind":"turn","status":"completed"}', ?)
	`, now, now); err != nil {
		t.Fatalf("seed stream_events: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close rawDB: %v", err)
	}

	st, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open after 00027: %v", err)
	}
	defer func() { _ = st.Close() }()

	thread, err := st.GetSessionHarnessThread(ctx, "sess-live", "codex")
	if err != nil {
		t.Fatalf("GetSessionHarnessThread: %v", err)
	}
	if thread == nil || thread.NativeSessionID != "codex-thread-1" || thread.LastSeenSeq != 9 {
		t.Fatalf("backfilled thread = %+v, want native=codex-thread-1 lastSeenSeq=9", thread)
	}
	has, err := st.HasSessionNativeThread(ctx, "sess-live", "codex", "codex-thread-1")
	if err != nil || !has {
		t.Fatalf("HasSessionNativeThread = (%v, %v), want (true, nil)", has, err)
	}

	emptyThread, err := st.GetSessionHarnessThread(ctx, "sess-empty", "agy")
	if err != nil || emptyThread != nil {
		t.Fatalf("sess-empty thread = (%+v, %v), want (nil, nil)", emptyThread, err)
	}
	deletedThread, err := st.GetSessionHarnessThread(ctx, "sess-deleted", "codex")
	if err != nil || deletedThread != nil {
		t.Fatalf("sess-deleted thread = (%+v, %v), want (nil, nil)", deletedThread, err)
	}

	sess, err := st.GetSession(ctx, "sess-live")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if sess.PendingHandoffPath != "" {
		t.Fatalf("PendingHandoffPath = %q, want empty", sess.PendingHandoffPath)
	}
}

func TestStoreHandoffLifecycleThreadsAndOriginSync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:      "cmd-create-1",
		Title:          "Handoff session",
		Harness:        "agy",
		WorkspaceDir:   t.TempDir(),
		ModelID:        "gemini-2.5-pro",
		ThinkingLevel:  "high",
		PermissionMode: "accept-edits",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := created.Session.ID

	if _, _, err := st.RecordOpenedNativeSession(ctx, sid, domain.SessionStatusRunning, "agy-native-1"); err != nil {
		t.Fatalf("RecordOpenedNativeSession: %v", err)
	}
	thread, err := st.GetSessionHarnessThread(ctx, sid, "agy")
	if err != nil || thread == nil || thread.NativeSessionID != "agy-native-1" {
		t.Fatalf("after open thread = (%+v, %v), want agy-native-1", thread, err)
	}

	turnPayload, _ := json.Marshal(domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusCompleted,
	})
	_, turnEvents, err := st.CompleteRootTurn(ctx, sid, domain.NewStreamEvent{
		TurnID:      "turn-1",
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: turnPayload,
	}, domain.SessionStatusIdle, false)
	if err != nil {
		t.Fatalf("CompleteRootTurn: %v", err)
	}
	thread, err = st.GetSessionHarnessThread(ctx, sid, "agy")
	if err != nil || thread == nil || thread.LastSeenSeq != turnEvents[0].Seq {
		t.Fatalf("after CompleteRootTurn thread = (%+v, %v), want lastSeenSeq=%d", thread, err, turnEvents[0].Seq)
	}

	// Enqueue one message so PauseQueue is exercised.
	if _, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-q1",
		SessionID: sid,
		MessageID: "q1",
		Text:      "queued msg",
	}); err != nil {
		t.Fatalf("EnqueueMessage: %v", err)
	}

	// Full handoff agy -> codex.
	updated, events, err := st.CommitSessionHandoff(ctx, domain.CommitSessionHandoffCmd{
		SessionID:          sid,
		FromHarness:        "agy",
		FromNativeID:       "agy-native-1",
		ToHarness:          "codex",
		ToNativeID:         "",
		ToModelID:          "gpt-5.4",
		ToThinkingLevel:    "medium",
		ToServiceTier:      "fast",
		ToPermissionMode:   "read-only",
		PendingHandoffPath: "handoffs/h1-brief.md",
		PauseQueue:         true,
		EventPayload: domain.HandoffEventPayload{
			FromHarness:      "agy",
			ToHarness:        "codex",
			FromModelID:      "gemini-2.5-pro",
			ToModelID:        "gpt-5.4",
			Strategy:         domain.HandoffStrategyFull,
			TranscriptPath:   "handoffs/h1-transcript.md",
			IncludedMessages: 2,
			OmittedMessages:  0,
		},
	})
	if err != nil {
		t.Fatalf("CommitSessionHandoff full: %v", err)
	}
	if updated.Harness != "codex" || updated.ModelID != "gpt-5.4" || updated.ServiceTier != "fast" ||
		updated.PermissionMode != "read-only" || updated.NativeSessionID != "" ||
		updated.PendingHandoffPath != "handoffs/h1-brief.md" || !updated.QueuePaused {
		t.Fatalf("unexpected updated session after full handoff: %+v", updated)
	}
	if len(events) != 3 || events[0].Kind != domain.StreamEventKindQueue ||
		events[1].Kind != domain.StreamEventKindHandoff || events[2].Kind != domain.StreamEventKindSession {
		t.Fatalf("unexpected events after full handoff with queue pause: %+v", events)
	}

	// ClearPendingHandoff ignores mismatched path, clears matching path.
	if err := st.ClearPendingHandoff(ctx, sid, "handoffs/other.md"); err != nil {
		t.Fatalf("ClearPendingHandoff mismatch: %v", err)
	}
	stillPending, _ := st.GetSession(ctx, sid)
	if stillPending.PendingHandoffPath != "handoffs/h1-brief.md" {
		t.Fatalf("mismatched ClearPendingHandoff cleared path: %q", stillPending.PendingHandoffPath)
	}
	if err := st.ClearPendingHandoff(ctx, sid, "handoffs/h1-brief.md"); err != nil {
		t.Fatalf("ClearPendingHandoff match: %v", err)
	}
	cleared, _ := st.GetSession(ctx, sid)
	if cleared.PendingHandoffPath != "" {
		t.Fatalf("PendingHandoffPath after clear = %q, want empty", cleared.PendingHandoffPath)
	}

	// Open codex native session and complete a turn.
	if _, _, err := st.RecordOpenedNativeSession(ctx, sid, domain.SessionStatusRunning, "codex-native-1"); err != nil {
		t.Fatalf("RecordOpenedNativeSession codex: %v", err)
	}
	if _, _, err := st.CompleteRootTurn(ctx, sid, domain.NewStreamEvent{
		TurnID:      "turn-2",
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: turnPayload,
	}, domain.SessionStatusIdle, false); err != nil {
		t.Fatalf("CompleteRootTurn codex: %v", err)
	}

	// Delta handoff back to agy restores agy-native-1 and preserves codex thread for historical viz auth.
	agySaved, err := st.GetSessionHarnessThread(ctx, sid, "agy")
	if err != nil || agySaved == nil || agySaved.NativeSessionID != "agy-native-1" || agySaved.LastSeenSeq <= 0 {
		t.Fatalf("saved agy thread = (%+v, %v)", agySaved, err)
	}
	backSess, backEvents, err := st.CommitSessionHandoff(ctx, domain.CommitSessionHandoffCmd{
		SessionID:          sid,
		FromHarness:        "codex",
		ToHarness:          "agy",
		ToNativeID:         agySaved.NativeSessionID,
		ToModelID:          "gemini-2.5-pro",
		ToPermissionMode:   "plan",
		PendingHandoffPath: "handoffs/h2-brief.md",
		EventPayload: domain.HandoffEventPayload{
			FromHarness:    "codex",
			ToHarness:      "agy",
			Strategy:       domain.HandoffStrategyDelta,
			TranscriptPath: "handoffs/h2-transcript.md",
		},
	})
	if err != nil {
		t.Fatalf("CommitSessionHandoff delta: %v", err)
	}
	if backSess.Harness != "agy" || backSess.NativeSessionID != "agy-native-1" || backSess.PendingHandoffPath != "handoffs/h2-brief.md" {
		t.Fatalf("unexpected delta handoff session: %+v", backSess)
	}
	if len(backEvents) != 2 || backEvents[0].Kind != domain.StreamEventKindHandoff {
		t.Fatalf("unexpected delta handoff events: %+v", backEvents)
	}
	hasCodex, err := st.HasSessionNativeThread(ctx, sid, "codex", "codex-native-1")
	if err != nil || !hasCodex {
		t.Fatalf("HasSessionNativeThread(codex) = (%v, %v), want (true, nil)", hasCodex, err)
	}

	// ResetStaleDeltaHandoff clears stale agy thread and installs full brief path.
	resetSess, resetEv, err := st.ResetStaleDeltaHandoff(ctx, sid, "agy", "handoffs/h3-brief.md")
	if err != nil {
		t.Fatalf("ResetStaleDeltaHandoff: %v", err)
	}
	if resetSess.NativeSessionID != "" || resetSess.PendingHandoffPath != "handoffs/h3-brief.md" || resetEv.Kind != domain.StreamEventKindSession {
		t.Fatalf("unexpected ResetStaleDeltaHandoff result: sess=%+v ev=%+v", resetSess, resetEv)
	}
	afterResetThread, err := st.GetSessionHarnessThread(ctx, sid, "agy")
	if err != nil || afterResetThread != nil {
		t.Fatalf("agy thread after reset = (%+v, %v), want nil", afterResetThread, err)
	}
}

func TestReadHandoffSourceEventsRedactsAllSecretPayloads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:    "cmd-secret-1",
		Title:        "Secret redaction",
		Harness:      "agy",
		WorkspaceDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := created.Session.ID

	publicUser, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "user",
		Text: "Please check config",
	})
	secretMsg := json.RawMessage(`{"kind":"message","role":"assistant","text":"TOP_SECRET_MESSAGE_VALUE","isSecret":true}`)
	// Pre-mark tool_call that is later retroactively marked secret by a completion event with SecretToolCallID.
	earlyTool, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   "tc-secret-1",
		Name:         "bash",
		Category:     domain.ToolCallCategoryBash,
		Status:       domain.ToolCallStatusRunning,
		RawArguments: `{"cmd":"echo EARLY_SECRET_ARG"}`,
		Summary:      "EARLY_SECRET_ARG",
	})
	lateSecretTool, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:       domain.StreamEventKindToolCall,
		ToolCallID: "tc-secret-1",
		Name:       "bash",
		Category:   domain.ToolCallCategoryBash,
		Status:     domain.ToolCallStatusCompleted,
		Output:     "LATE_SECRET_OUTPUT",
	})
	// Direct is_secret marked tool call.
	directSecretTool := json.RawMessage(`{"kind":"tool_call","toolCallId":"tc-secret-2","name":"read","status":"completed","output":"DIRECT_SECRET_OUT","is_secret":true}`)
	// Public tool call that must survive.
	publicTool, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:       domain.StreamEventKindToolCall,
		ToolCallID: "tc-public-1",
		Name:       "edit_file",
		Category:   domain.ToolCallCategoryEdit,
		Status:     domain.ToolCallStatusCompleted,
		Summary:    "Edited main.go",
	})
	// Dialog bound to the secret tool call via x-zavod-permission.
	secretDialogSchema := json.RawMessage(`{"type":"object","required":["decision"],"properties":{"decision":{"anyOf":[{"const":"allow","x-zavod-option":{"kind":"allow_once"}}]}},"x-zavod-permission":{"turnId":"t1","toolCallId":"tc-secret-1","command":"SECRET_DIALOG_CMD"}}`)
	secretDialogEvent, _ := json.Marshal(domain.DialogEventPayload{
		Kind: domain.StreamEventKindDialog,
		Dialog: domain.Dialog{
			RequestID:   "dlg-secret-1",
			SessionID:   sid,
			StreamID:    sid + ":root",
			Kind:        "confirm",
			SchemaJSON:  secretDialogSchema,
			PayloadJSON: json.RawMessage(`{"command":"SECRET_DIALOG_PAYLOAD"}`),
			State:       domain.DialogStatePending,
		},
	})
	publicAssistant, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "assistant",
		Text: "Updated main.go cleanly.",
	})

	if _, err := st.AppendEvents(ctx, sid, []domain.NewStreamEvent{
		{TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: publicUser},
		{TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: secretMsg},
		{TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: earlyTool},
		{TurnID: "t1", Kind: domain.StreamEventKindDialog, PayloadJSON: secretDialogEvent},
		{TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: lateSecretTool, SecretToolCallID: "tc-secret-1"},
		{TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: directSecretTool},
		{TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: publicTool},
		{TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: publicAssistant},
	}); err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}

	events, err := st.ReadHandoffSourceEvents(ctx, sid, 0)
	if err != nil {
		t.Fatalf("ReadHandoffSourceEvents: %v", err)
	}

	var combined strings.Builder
	for _, ev := range events {
		combined.Write(ev.PayloadJSON)
		combined.WriteByte('\n')
	}
	blob := combined.String()

	for _, forbidden := range []string{
		"TOP_SECRET_MESSAGE_VALUE",
		"EARLY_SECRET_ARG",
		"LATE_SECRET_OUTPUT",
		"DIRECT_SECRET_OUT",
		"SECRET_DIALOG_CMD",
		"SECRET_DIALOG_PAYLOAD",
		"tc-secret-1",
		"tc-secret-2",
		"dlg-secret-1",
	} {
		if strings.Contains(blob, forbidden) {
			t.Fatalf("ReadHandoffSourceEvents leaked secret substring %q:\n%s", forbidden, blob)
		}
	}
	for _, required := range []string{
		"Please check config",
		"Edited main.go",
		"Updated main.go cleanly.",
	} {
		if !strings.Contains(blob, required) {
			t.Fatalf("ReadHandoffSourceEvents dropped public substring %q:\n%s", required, blob)
		}
	}
}
