package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
	"github.com/kaktusss123/zavod-next/migrations"
)

func openV7LegacyDB(t *testing.T, ctx context.Context, path string) *sql.DB {
	t.Helper()
	writerDSN, _, err := buildDSNs(path)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", writerDSN)
	if err != nil {
		t.Fatal(err)
	}
	writer.SetMaxOpenConns(1)
	provider, err := goose.NewProvider(goose.DialectSQLite3, writer, migrations.FS)
	if err != nil {
		_ = writer.Close()
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 7); err != nil {
		_ = writer.Close()
		t.Fatal(err)
	}
	return writer
}

func TestSecretToolCallsMigrationAndAssociatedRedaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy-secret.sqlite")
	const (
		sessionID = "sess-assoc"
		sentinel  = "SYNTHETIC_ASSOC_SECRET_4C3B2A"
	)

	rawDB := openV7LegacyDB(t, ctx, path)
	legacy := &Store{writer: rawDB, clock: func() time.Time { return time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC) }}
	if err := legacy.initNodeMeta(ctx, "node-1", "epoch-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Legacy Secret Assoc", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.UpsertStream(ctx, domain.Stream{
		ID: "child-1", SessionID: sessionID, Role: domain.StreamRoleSubagent, Status: domain.StreamStatusRunning,
	}); err != nil {
		t.Fatal(err)
	}

	permSchema := func(turnID, toolCallID string) json.RawMessage {
		raw, _, err := domain.BuildPermissionDialog(
			domain.PermissionMetadata{TurnID: turnID, ToolCallID: toolCallID, AnswerMode: domain.DialogAckModeWrittenToStdin},
			[]domain.PermissionDecisionOption{
				{Const: "approved", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce}},
				{Const: "cancel", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel}},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	toolPayload := func(id, args, output string) json.RawMessage {
		raw, err := json.Marshal(domain.ToolCallEventPayload{
			Kind:         domain.StreamEventKindToolCall,
			ToolCallID:   id,
			Name:         "run_command",
			Category:     domain.ToolCallCategoryBash,
			Status:       domain.ToolCallStatusCompleted,
			Summary:      "Run " + args,
			RawArguments: args,
			Output:       output,
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	// Unmarked copy BEFORE the flagged dialog.
	if err := legacy.withWriterTx(ctx, func(q *db.Queries) error {
		stamp := formatTime(legacy.now())
		if err := insertLegacyEventTx(ctx, q, sessionID, rootStreamID(sessionID), "t1", domain.StreamEventKindToolCall,
			toolPayload("tc-linked", `{"cmd":"before `+sentinel+`"}`, "before "+sentinel), stamp); err != nil {
			return err
		}
		// Same local toolCallId in another turn and another stream must remain unredacted.
		if err := insertLegacyEventTx(ctx, q, sessionID, rootStreamID(sessionID), "t2", domain.StreamEventKindToolCall,
			toolPayload("tc-linked", `{"cmd":"other-turn-ok"}`, "other-turn-ok"), stamp); err != nil {
			return err
		}
		if err := insertLegacyEventTx(ctx, q, sessionID, "child-1", "t1", domain.StreamEventKindToolCall,
			toolPayload("tc-linked", `{"cmd":"other-stream-ok"}`, "other-stream-ok"), stamp); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Flagged dialog for (root, t1, tc-linked) with >1000-level nesting, escaped key, and sibling 1e400.
	deepMarker := strings.Repeat("[", 1100) + `{"\u0069s_secret":true,"v":"` + sentinel + `"}` + strings.Repeat("]", 1100)
	flaggedEv, err := legacy.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-flagged",
		SessionID:   sessionID,
		Kind:        "confirm",
		SchemaJSON:  permSchema("t1", "tc-linked"),
		PayloadJSON: json.RawMessage(`{"title":"Flagged ` + sentinel + `","big":1e400,"items":` + deepMarker + `,"availableDecisions":["approved","cancel"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Unmarked pending dialogs for same (root, t1, tc-linked), incomplete key, and tool-linked dialog.
	for _, dlg := range []domain.Dialog{
		{
			RequestID:   "dlg-unmarked-pending",
			SessionID:   sessionID,
			Kind:        "confirm",
			SchemaJSON:  permSchema("t1", "tc-linked"),
			PayloadJSON: json.RawMessage(`{"title":"Unmarked pending ` + sentinel + `","availableDecisions":["approved","cancel"]}`),
		},
		{
			RequestID:   "dlg-incomplete-key",
			SessionID:   sessionID,
			Kind:        "confirm",
			SchemaJSON:  permSchema("", "tc-incomplete"),
			PayloadJSON: json.RawMessage(`{"title":"Incomplete key","isSecret":true,"availableDecisions":["approved","cancel"]}`),
		},
		{
			RequestID:   "dlg-from-tool",
			SessionID:   sessionID,
			Kind:        "confirm",
			SchemaJSON:  permSchema("t3", "tc-from-tool"),
			PayloadJSON: json.RawMessage(`{"title":"Linked from tool ` + sentinel + `","availableDecisions":["approved","cancel"]}`),
		},
	} {
		if _, err := legacy.OpenDialog(ctx, dlg); err != nil {
			t.Fatalf("OpenDialog %s: %v", dlg.RequestID, err)
		}
	}

	// Seed an already-answered legacy dialog with its delivery attempt and receipt directly on v7.
	if err := legacy.withWriterTx(ctx, func(q *db.Queries) error {
		now := legacy.now()
		stamp := formatTime(now)
		answeredDlg := domain.Dialog{
			RequestID:   "dlg-unmarked-answered",
			SessionID:   sessionID,
			StreamID:    rootStreamID(sessionID),
			Kind:        "confirm",
			SchemaJSON:  permSchema("t1", "tc-linked"),
			PayloadJSON: json.RawMessage(`{"title":"Unmarked answered ` + sentinel + `","availableDecisions":["approved","cancel"]}`),
			State:       domain.DialogStateAnswered,
			AnswerJSON:  json.RawMessage(`{"decision":"approved"}`),
			CreatedAt:   now,
			ResolvedAt:  &now,
		}
		if err := q.InsertDialog(ctx, db.InsertDialogParams{
			RequestID:   answeredDlg.RequestID,
			SessionID:   answeredDlg.SessionID,
			StreamID:    answeredDlg.StreamID,
			Kind:        answeredDlg.Kind,
			SchemaJson:  string(answeredDlg.SchemaJSON),
			PayloadJson: string(answeredDlg.PayloadJSON),
			State:       string(answeredDlg.State),
			AnswerJson:  sql.NullString{String: string(answeredDlg.AnswerJSON), Valid: true},
			CreatedAt:   stamp,
			ResolvedAt:  sql.NullString{String: stamp, Valid: true},
		}); err != nil {
			return err
		}
		att := domain.DeliveryAttempt{
			AttemptID:     "att-replay-ok",
			SessionID:     sessionID,
			SourceKind:    domain.DeliverySourceDialog,
			SourceID:      answeredDlg.RequestID,
			SourceVersion: 1,
			State:         domain.DeliveryStateDelivered,
			CreatedAt:     now,
			FinishedAt:    &now,
		}
		if err := q.InsertDeliveryAttempt(ctx, db.InsertDeliveryAttemptParams{
			AttemptID:     att.AttemptID,
			SessionID:     att.SessionID,
			SourceKind:    string(att.SourceKind),
			SourceID:      att.SourceID,
			SourceVersion: att.SourceVersion,
			State:         string(att.State),
			CreatedAt:     stamp,
			FinishedAt:    sql.NullString{String: stamp, Valid: true},
		}); err != nil {
			return err
		}
		rawReceipt, err := json.Marshal(dialogAnswerReceiptPayload{Dialog: answeredDlg, Attempt: att})
		if err != nil {
			return err
		}
		return q.InsertCommandReceipt(ctx, db.InsertCommandReceiptParams{
			CommandID:  "cmd-replay-ok",
			SessionID:  sessionID,
			Operation:  opRespondDialog,
			TargetID:   answeredDlg.RequestID,
			BodyHash:   "hash-replay-ok",
			ResultJson: string(rawReceipt),
			CreatedAt:  stamp,
		})
	}); err != nil {
		t.Fatalf("seed legacy answered dialog: %v", err)
	}

	// Unmarked copy AFTER the flagged dialog + tool_call-sourced secret in t3 + unmarked late tool in t4.
	if err := legacy.withWriterTx(ctx, func(q *db.Queries) error {
		stamp := formatTime(legacy.now())
		if err := insertLegacyEventTx(ctx, q, sessionID, rootStreamID(sessionID), "t1", domain.StreamEventKindToolCall,
			toolPayload("tc-linked", `{"cmd":"after `+sentinel+`"}`, "after "+sentinel), stamp); err != nil {
			return err
		}
		if err := insertLegacyEventTx(ctx, q, sessionID, rootStreamID(sessionID), "t3", domain.StreamEventKindToolCall,
			toolPayload("tc-from-tool", `plain text`, `{"big":1e400,"nested":[{"isSecret":true,"v":"`+sentinel+`"}]}`), stamp); err != nil {
			return err
		}
		if err := insertLegacyEventTx(ctx, q, sessionID, rootStreamID(sessionID), "t4", domain.StreamEventKindToolCall,
			toolPayload("tc-late", `{"cmd":"late `+sentinel+`"}`, "late "+sentinel), stamp); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	// Upgrade v7 -> latest via Store.Open.
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open upgraded DB: %v", err)
	}
	defer func() { _ = s.Close() }()

	// Verify incomplete key was NOT inserted into secret_tool_calls.
	var keyCount int
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM secret_tool_calls WHERE session_id = ?`, sessionID).Scan(&keyCount); err != nil {
		t.Fatal(err)
	}
	if keyCount != 2 {
		t.Fatalf("secret_tool_calls count = %d, want 2 (tc-linked and tc-from-tool)", keyCount)
	}

	// 1. ReadSessionSnapshot: associated copies on both sides are redacted, while t2/child-1 remain intact.
	snap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range snap.Dialogs {
		if strings.Contains(string(d.PayloadJSON), sentinel) || strings.Contains(string(d.SchemaJSON), sentinel) {
			t.Fatalf("sentinel leaked in snapshot dialog %s: %s", d.RequestID, d.PayloadJSON)
		}
		if d.RequestID == "dlg-unmarked-pending" || d.RequestID == "dlg-from-tool" {
			if string(d.PayloadJSON) != `{"isSecret":true}` {
				t.Fatalf("associated dialog %s not redacted: %s", d.RequestID, d.PayloadJSON)
			}
		}
	}
	var sawOtherTurn, sawOtherStream bool
	for _, ev := range snap.Events {
		if ev.TurnID != "t4" && strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked in snapshot event seq=%d turn=%s: %s", ev.Seq, ev.TurnID, ev.PayloadJSON)
		}
		if ev.TurnID == "t2" && strings.Contains(string(ev.PayloadJSON), "other-turn-ok") {
			sawOtherTurn = true
		}
		if ev.StreamID == "child-1" && strings.Contains(string(ev.PayloadJSON), "other-stream-ok") {
			sawOtherStream = true
		}
	}
	if !sawOtherTurn || !sawOtherStream {
		t.Fatalf("unrelated copies with same local toolCallId were affected: otherTurn=%v otherStream=%v", sawOtherTurn, sawOtherStream)
	}

	// 2. ReadEventsAfter with cursor AFTER the flagged event still redacts the later unmarked copy.
	afterEvents, _, err := s.ReadEventsAfter(ctx, sessionID, flaggedEv.Seq, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range afterEvents {
		if ev.TurnID != "t4" && strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked after cursor seq=%d: %s", ev.Seq, ev.PayloadJSON)
		}
	}

	// 3. ReadSessionHistory (baseline + event pages) redacts associated dialogs and events.
	if err := s.ReadSessionHistory(ctx, sessionID, "", 0, func(page domain.SessionHistoryPage) error {
		for _, d := range page.Dialogs {
			if strings.Contains(string(d.PayloadJSON), sentinel) {
				t.Fatalf("sentinel leaked in history dialog %s: %s", d.RequestID, d.PayloadJSON)
			}
		}
		for _, ev := range page.Events {
			if ev.TurnID != "t4" && strings.Contains(string(ev.PayloadJSON), sentinel) {
				t.Fatalf("sentinel leaked in history event seq=%d: %s", ev.Seq, ev.PayloadJSON)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 4. BeginDialogAnswer rejects associated old pending dialogs before receipt, while replay keeps normal status.
	for _, reqID := range []string{"dlg-unmarked-pending", "dlg-from-tool"} {
		cmdID := "cmd-new-" + reqID
		if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
			CommandID:  cmdID,
			BodyHash:   "h-" + reqID,
			SessionID:  sessionID,
			RequestID:  reqID,
			AnswerJSON: json.RawMessage(`{"decision":"approved"}`),
		}); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("BeginDialogAnswer(%s) = %v, want ErrForbidden", reqID, err)
		}
		if rec, err := s.LookupReceipt(ctx, cmdID, opRespondDialog, reqID, "h-"+reqID); err != nil || rec != nil {
			t.Fatalf("rejected secret answer wrote receipt: rec=%+v err=%v", rec, err)
		}
	}
	replay, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-replay-ok",
		BodyHash:   "hash-replay-ok",
		SessionID:  sessionID,
		RequestID:  "dlg-unmarked-answered",
		AnswerJSON: json.RawMessage(`{"decision":"approved"}`),
	})
	if err != nil || !replay.Replayed || replay.Attempt.State != domain.DeliveryStateDelivered || string(replay.Dialog.PayloadJSON) != `{"isSecret":true}` {
		t.Fatalf("replayed receipt = %+v err=%v", replay, err)
	}

	// 5. CancelDialog on associated old pending dialog emits redacted payload.
	cancelEv, err := s.CancelDialog(ctx, "dlg-unmarked-pending")
	if err != nil || strings.Contains(string(cancelEv.PayloadJSON), sentinel) || !strings.Contains(string(cancelEv.PayloadJSON), `"isSecret":true`) {
		t.Fatalf("CancelDialog leaked or failed: ev=%s err=%v", cancelEv.PayloadJSON, err)
	}

	// 6. Late mark via AppendEvents persists across reopen and retroactively redacts earlier t4 copy.
	latePayload, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-late", Name: "tool", Category: domain.ToolCallCategoryOther, Status: domain.ToolCallStatusFailed,
	})
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t4", Kind: domain.StreamEventKindToolCall, PayloadJSON: latePayload, SecretToolCallID: "tc-late",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen DB: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	snap2, err := reopened.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range snap2.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("late mark did not redact t4 event seq=%d after reopen: %s", ev.Seq, ev.PayloadJSON)
		}
	}

	// Raw DB rows remain unmodified.
	var rawStored string
	if err := reopened.readers.QueryRowContext(ctx, `SELECT payload_json FROM dialogs WHERE request_id = ?`, "dlg-flagged").Scan(&rawStored); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rawStored, sentinel) {
		t.Fatalf("raw DB dialog bytes were mutated: %s", rawStored)
	}

	// 7. DeleteSession cascades secret_tool_calls via FK ON DELETE CASCADE.
	if _, err := reopened.DeleteSession(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	if err := reopened.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM secret_tool_calls WHERE session_id = ?`, sessionID).Scan(&keyCount); err != nil {
		t.Fatal(err)
	}
	if keyCount != 0 {
		t.Fatalf("secret_tool_calls not cascaded on DeleteSession: remaining=%d", keyCount)
	}
}

func TestSecretToolCallsBackfillRunsOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "backfill-once.sqlite")

	rawDB := openV7LegacyDB(t, ctx, path)
	legacy := &Store{writer: rawDB, clock: time.Now}
	if err := legacy.initNodeMeta(ctx, "node-1", "epoch-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-once", Title: "Backfill Once", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}
	if err := legacy.withWriterTx(ctx, func(q *db.Queries) error {
		stamp := formatTime(legacy.now())
		for range 200 {
			if err := insertLegacyEventTx(ctx, q, "sess-once", rootStreamID("sess-once"), "t-normal", domain.StreamEventKindMessage,
				domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "ok"}, stamp); err != nil {
				return err
			}
		}
		return insertLegacyEventTx(ctx, q, "sess-once", rootStreamID("sess-once"), "t-sec", domain.StreamEventKindToolCall,
			domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-once", Name: "bash", Status: domain.ToolCallStatusCompleted,
				RawArguments: `{"isSecret":true}`,
			}, stamp)
	}); err != nil {
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	// First open runs the one-time Goose backfill (v9) and threshold migration (v10).
	s1, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	var (
		count             int
		invalidateThrough int64
		nodeLastSeq       int64
	)
	if err := s1.readers.QueryRowContext(ctx, `SELECT last_seq FROM node_meta WHERE id = 1`).Scan(&nodeLastSeq); err != nil {
		t.Fatal(err)
	}
	if err := s1.readers.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(invalidate_through_seq), 0) FROM secret_tool_calls WHERE session_id = 'sess-once'`).Scan(&count, &invalidateThrough); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("first open secret_tool_calls count = %d, want 1", count)
	}
	if invalidateThrough != nodeLastSeq || nodeLastSeq == 0 {
		t.Fatalf("migrated invalidate_through_seq = %d, want current node_meta.last_seq (%d)", invalidateThrough, nodeLastSeq)
	}
	// Migrated cursor at historical boundary conservatively forces baseline; next real event yields a replayable cursor.
	if _, hasMore, err := s1.ReadEventsAfter(ctx, "sess-once", nodeLastSeq, 100); err != nil || !hasMore {
		t.Fatalf("ReadEventsAfter at migrated boundary = (hasMore=%v, err=%v), want (true, nil)", hasMore, err)
	}
	msgRaw, _ := json.Marshal(domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "after-migration"})
	afterEvs, err := s1.AppendEvents(ctx, "sess-once", []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t-after", Kind: domain.StreamEventKindMessage, PayloadJSON: msgRaw,
	}})
	if err != nil || len(afterEvs) != 1 {
		t.Fatalf("AppendEvents after migration = (%d, %v), want 1 event", len(afterEvs), err)
	}
	if evs, hasMore, err := s1.ReadEventsAfter(ctx, "sess-once", afterEvs[0].Seq, 100); err != nil || hasMore || len(evs) != 0 {
		t.Fatalf("ReadEventsAfter with post-migration cursor = (%d, hasMore=%v, err=%v), want (0, false, nil)", len(evs), hasMore, err)
	}
	// Clear table manually to prove a subsequent Open does not re-scan stream_events/dialogs.
	if _, err := s1.writer.ExecContext(ctx, `DELETE FROM secret_tool_calls`); err != nil {
		t.Fatal(err)
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s2.Close() }()
	if err := s2.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM secret_tool_calls WHERE session_id = 'sess-once'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("second open unexpectedly re-ran backfill: count = %d, want 0", count)
	}
}

func TestSecretToolCallVolatileBarrierAndCursorForcedBaseline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "volatile-secret.sqlite")
	const (
		sessionID = "sess-volatile"
		sentinel  = "SYNTHETIC_VOLATILE_SECRET_112233"
	)

	s, err := Open(ctx, path, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Volatile Barrier", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}

	permSchema := func(turnID, toolCallID string) json.RawMessage {
		raw, _, err := domain.BuildPermissionDialog(
			domain.PermissionMetadata{TurnID: turnID, ToolCallID: toolCallID, AnswerMode: domain.DialogAckModeWrittenToStdin},
			[]domain.PermissionDecisionOption{
				{Const: "approved", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce}},
				{Const: "cancel", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel}},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	toolRaw, err := json.Marshal(domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   "tc-late",
		Name:         "run_command",
		Category:     domain.ToolCallCategoryBash,
		Status:       domain.ToolCallStatusRunning,
		Summary:      "Run " + sentinel,
		RawArguments: `{"cmd":"` + sentinel + `"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw,
	}}); err != nil {
		t.Fatal(err)
	}
	openEv, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-late",
		SessionID:   sessionID,
		Kind:        "confirm",
		SchemaJSON:  permSchema("t1", "tc-late"),
		PayloadJSON: json.RawMessage(`{"title":"Pending ` + sentinel + `","availableDecisions":["approved","cancel"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-neighbor",
		SessionID:   sessionID,
		Kind:        "confirm",
		SchemaJSON:  permSchema("t1", "tc-neighbor"),
		PayloadJSON: json.RawMessage(`{"title":"Neighbor command","availableDecisions":["approved","cancel"]}`),
	}); err != nil {
		t.Fatal(err)
	}

	// Inject a persistent SQLite failure on secret_tool_calls insert so the
	// entire AppendEvents transaction rolls back.
	if _, err := s.writer.ExecContext(ctx, `
		CREATE TRIGGER fail_secret_insert
		BEFORE INSERT ON secret_tool_calls
		BEGIN
			SELECT RAISE(ABORT, 'injected secret_tool_calls failure');
		END;
	`); err != nil {
		t.Fatal(err)
	}

	safeRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-late", Name: "tool", Category: domain.ToolCallCategoryOther, Status: domain.ToolCallStatusFailed,
	})
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: safeRaw, SecretToolCallID: "tc-late",
	}}); err == nil {
		t.Fatal("expected injected AppendEvents failure")
	}

	// Verify DB rolled back (no secret_tool_calls row persisted).
	var persisted int
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM secret_tool_calls WHERE session_id = ?`, sessionID).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if persisted != 0 {
		t.Fatalf("persisted secret_tool_calls = %d, want 0 after rollback", persisted)
	}

	// Process-local barrier must protect all store paths while this Store is alive:
	// 1. BeginDialogAnswer rejects tc-late before receipt; neighbor still works.
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID: "cmd-late", BodyHash: "h-late", SessionID: sessionID, RequestID: "dlg-late",
		AnswerJSON: json.RawMessage(`{"decision":"approved"}`),
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("BeginDialogAnswer(dlg-late) = %v, want ErrForbidden", err)
	}
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID: "cmd-neighbor", BodyHash: "h-neighbor", SessionID: sessionID, RequestID: "dlg-neighbor",
		AnswerJSON: json.RawMessage(`{"decision":"approved"}`),
	}); err != nil {
		t.Fatalf("BeginDialogAnswer(dlg-neighbor) = %v, want nil", err)
	}

	// 2. CancelDialog emits redacted payload instead of republishing sentinel.
	cancelEv, err := s.CancelDialog(ctx, "dlg-late")
	if err != nil || strings.Contains(string(cancelEv.PayloadJSON), sentinel) || !strings.Contains(string(cancelEv.PayloadJSON), `"isSecret":true`) {
		t.Fatalf("CancelDialog leaked or failed: ev=%s err=%v", cancelEv.PayloadJSON, err)
	}

	// 3. Snapshot, cursor ReadEventsAfter, and cursor ReadSessionHistory redact and force baseline.
	snap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range snap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked in snapshot event seq=%d: %s", ev.Seq, ev.PayloadJSON)
		}
	}
	if _, hasMore, err := s.ReadEventsAfter(ctx, sessionID, openEv.Seq, 100); err != nil || !hasMore {
		t.Fatalf("ReadEventsAfter with volatile secret = (hasMore=%v, err=%v), want (true, nil)", hasMore, err)
	}
	var gotBaseSeq int64 = -1
	if err := s.ReadSessionHistory(ctx, sessionID, "epoch-1", openEv.Seq, func(page domain.SessionHistoryPage) error {
		if gotBaseSeq == -1 {
			gotBaseSeq = page.BaseSeq
		}
		for _, ev := range page.Events {
			if strings.Contains(string(ev.PayloadJSON), sentinel) {
				t.Fatalf("sentinel leaked in history page: %s", ev.PayloadJSON)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if gotBaseSeq != 0 {
		t.Fatalf("ReadSessionHistory BaseSeq = %d, want 0 (forced baseline)", gotBaseSeq)
	}

	// Restart (reopen) must not fabricate durability when DB never recorded the row.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	if err := reopened.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM secret_tool_calls WHERE session_id = ?`, sessionID).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if persisted != 0 {
		t.Fatalf("persisted secret_tool_calls after reopen = %d, want 0", persisted)
	}

	// Drop trigger, commit the secret mark, and confirm old cursor forces baseline while fresh cursor replays normally.
	if _, err := reopened.writer.ExecContext(ctx, `DROP TRIGGER fail_secret_insert`); err != nil {
		t.Fatal(err)
	}
	committed, err := reopened.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: safeRaw, SecretToolCallID: "tc-late",
	}})
	if err != nil || len(committed) != 1 {
		t.Fatalf("AppendEvents(first secret) = (%d, %v), want 1 event", len(committed), err)
	}
	freshSeq := committed[0].Seq

	if _, hasMore, err := reopened.ReadEventsAfter(ctx, sessionID, openEv.Seq, 100); err != nil || !hasMore {
		t.Fatalf("ReadEventsAfter(old cursor) = (hasMore=%v, err=%v), want (true, nil)", hasMore, err)
	}
	// Fresh cursor at the safe committed event is immediately replayable.
	if evs, hasMore, err := reopened.ReadEventsAfter(ctx, sessionID, freshSeq, 100); err != nil || hasMore || len(evs) != 0 {
		t.Fatalf("ReadEventsAfter(fresh cursor) = (%d, hasMore=%v, err=%v), want (0, false, nil)", len(evs), hasMore, err)
	}
	gotBaseSeq = -1
	if err := reopened.ReadSessionHistory(ctx, sessionID, "epoch-1", openEv.Seq, func(page domain.SessionHistoryPage) error {
		if gotBaseSeq == -1 {
			gotBaseSeq = page.BaseSeq
		}
		for _, ev := range page.Events {
			if strings.Contains(string(ev.PayloadJSON), sentinel) {
				t.Fatalf("sentinel leaked in committed history page: %s", ev.PayloadJSON)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if gotBaseSeq != 0 {
		t.Fatalf("committed ReadSessionHistory(old cursor) BaseSeq = %d, want 0", gotBaseSeq)
	}
	gotBaseSeq = -1
	if err := reopened.ReadSessionHistory(ctx, sessionID, "epoch-1", freshSeq, func(page domain.SessionHistoryPage) error {
		if gotBaseSeq == -1 {
			gotBaseSeq = page.BaseSeq
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if gotBaseSeq != freshSeq {
		t.Fatalf("committed ReadSessionHistory(fresh cursor) BaseSeq = %d, want %d", gotBaseSeq, freshSeq)
	}

	// Repeated secret mark for the same key preserves the original threshold (INSERT OR IGNORE).
	if _, err := reopened.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: safeRaw, SecretToolCallID: "tc-late",
	}}); err != nil {
		t.Fatal(err)
	}
	if evs, hasMore, err := reopened.ReadEventsAfter(ctx, sessionID, freshSeq, 100); err != nil || hasMore || len(evs) != 1 {
		t.Fatalf("ReadEventsAfter after repeat secret mark = (%d, hasMore=%v, err=%v), want (1, false, nil)", len(evs), hasMore, err)
	}

	// Failed SQLite lookup for SecretMarkExistingOnly must not record an unverified address
	// in volatileSecrets, while normal active marks still keep the volatile barrier.
	cancelledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := reopened.AppendEvents(cancelledCtx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t-unverified", Kind: domain.StreamEventKindToolCall,
		SecretToolCallID: "tc-unverified", SecretMarkExistingOnly: true,
	}}); err == nil {
		t.Fatal("expected cancelled SecretMarkExistingOnly AppendEvents to fail")
	}
	if reopened.hasVolatileSecretToolCall(sessionID, rootStreamID(sessionID), "t-unverified", "tc-unverified") {
		t.Fatal("failed SQLite lookup unexpectedly recorded unverified address in volatileSecrets")
	}
}
