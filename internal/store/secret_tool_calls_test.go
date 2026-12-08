package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (s *Store) hasVolatileSecretToolCall(sessionID, streamID, turnID, toolCallID string) bool {
	_, tracked := s.volatileSecretProof(sessionID, streamID, turnID, toolCallID)
	return tracked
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

	// Inject a mark-only write failure on secret journal marks so the
	// AppendEvents transaction rolls back and exercises the volatile barrier.
	if _, err := s.writer.ExecContext(ctx, `
		CREATE TRIGGER fail_secret_journal_insert
		BEFORE INSERT ON stream_events
		WHEN NEW.secret_tool_call_id <> ''
		BEGIN
			SELECT RAISE(ABORT, 'injected stream_events secret mark failure');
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

	// Verify DB rolled back (no secret journal mark persisted for tc-late).
	var persisted int
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM stream_events WHERE session_id = ? AND secret_tool_call_id = 'tc-late'`, sessionID).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if persisted != 0 {
		t.Fatalf("persisted journal marks for tc-late = %d, want 0 after rollback", persisted)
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
	if err := reopened.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM stream_events WHERE session_id = ? AND secret_tool_call_id = 'tc-late'`, sessionID).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if persisted != 0 {
		t.Fatalf("persisted journal marks for tc-late after reopen = %d, want 0", persisted)
	}

	// Drop journal trigger, commit the secret mark, and confirm old cursor forces baseline while fresh cursor replays normally.
	if _, err := reopened.writer.ExecContext(ctx, `DROP TRIGGER fail_secret_journal_insert`); err != nil {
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

	// A writer that failed before address lookup keeps a provisional mark.
	// It must not invalidate a cursor when the read snapshot proves absence.
	cancelledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := reopened.AppendEvents(cancelledCtx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t-unverified", Kind: domain.StreamEventKindToolCall,
		SecretToolCallID: "tc-unverified", SecretMarkExistingOnly: true,
	}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled absent SecretMarkExistingOnly AppendEvents = %v, want context.Canceled", err)
	}
	needsProof, tracked := reopened.volatileSecretProof(sessionID, rootStreamID(sessionID), "t-unverified", "tc-unverified")
	if !needsProof || !tracked {
		t.Fatal("unavailable writer must retain only an unproven mark")
	}
	if _, hasMore, err := reopened.ReadEventsAfter(ctx, sessionID, freshSeq, 100); err != nil || hasMore {
		t.Fatalf("a provisional absent address invalidated the live cursor: hasMore=%v err=%v", hasMore, err)
	}
	// An explicit writer proof of absence clears the provisional address.
	if _, err := reopened.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t-unverified", Kind: domain.StreamEventKindToolCall,
		SecretToolCallID: "tc-unverified", SecretMarkExistingOnly: true,
	}}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("live absent SecretMarkExistingOnly AppendEvents = %v, want ErrNotFound", err)
	}
	if reopened.hasVolatileSecretToolCall(sessionID, rootStreamID(sessionID), "t-unverified", "tc-unverified") {
		t.Fatal("absent SecretMarkExistingOnly unexpectedly recorded address in volatileSecrets")
	}
}

func TestSecretJournalDialogOnlyAndUncertainWindowRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "uncertain-window.sqlite")
	const (
		sessionID = "sess-uncertain"
		sentinel  = "SYNTHETIC_CRASH_WINDOW_SECRET_7788"
	)

	s, err := Open(ctx, path, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Uncertain Window", Harness: "agy",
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
	toolRaw := func(id, args string) json.RawMessage {
		raw, _ := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: id, Name: "run_command",
			Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusCompleted,
			Summary: "Run " + args, RawArguments: args, Output: "out " + args,
		})
		return raw
	}
	turnDoneRaw, _ := json.Marshal(domain.TurnEventPayload{
		Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
	})

	// Dialog-only SecretMarkExistingOnly must persist a redacted dialog
	// event in stream_events without fabricating a tool_call event.
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-only",
		SessionID:   sessionID,
		Kind:        "confirm",
		SchemaJSON:  permSchema("t0", "tc-dlg-only"),
		PayloadJSON: json.RawMessage(`{"title":"Dialog only ` + sentinel + `","availableDecisions":["approved","cancel"]}`),
	}); err != nil {
		t.Fatal(err)
	}
	markEvs, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t0", Kind: domain.StreamEventKindToolCall,
		SecretToolCallID: "tc-dlg-only", SecretMarkExistingOnly: true,
	}})
	if err != nil || len(markEvs) != 1 || markEvs[0].Kind != domain.StreamEventKindDialog {
		t.Fatalf("dialog-only SecretMarkExistingOnly = (%+v, %v), want 1 dialog event", markEvs, err)
	}

	// Launch 1: Turn 1 completes cleanly (advancing safe_through_seq).
	res1, err := s.ReserveLaunch(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if valid, err := s.RecordRuntimeLease(ctx, res1, domain.RuntimeLease{PID: 101, PGID: 101}); err != nil || !valid {
		t.Fatalf("RecordRuntimeLease(1) = (%v, %v)", valid, err)
	}
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-safe-t1", "safe-turn-1")},
		{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindTurn, PayloadJSON: turnDoneRaw},
	}); err != nil {
		t.Fatal(err)
	}

	// Turn 2 writes a tool_call + dialog, then secret mark fails to persist (volatile) and
	// FinalizeRuntime fails while DB is unwritable -> lease must remain intact.
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-t2", sentinel)},
	}); err != nil {
		t.Fatal(err)
	}
	dlgT2Ev, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-t2",
		SessionID:   sessionID,
		Kind:        "confirm",
		SchemaJSON:  permSchema("t2", "tc-t2"),
		PayloadJSON: json.RawMessage(`{"title":"Turn 2 ` + sentinel + `","availableDecisions":["approved","cancel"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.writer.ExecContext(ctx, `
		CREATE TRIGGER fail_all_secret_writes
		BEFORE INSERT ON stream_events
		WHEN NEW.secret_tool_call_id <> ''
		BEGIN
			SELECT RAISE(ABORT, 'disk full');
		END;
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: toolRaw("tc-t2", "safe"), SecretToolCallID: "tc-t2",
	}}); err == nil {
		t.Fatal("expected secret mark write failure")
	}
	if _, err := s.FinalizeRuntime(ctx, domain.RuntimeFinalization{
		SessionID: sessionID, ConfirmedLaunch: res1.LaunchAttemptID,
	}); err == nil {
		t.Fatal("expected FinalizeRuntime to fail while volatile secret flush fails")
	}
	leases, err := s.ListStaleLeases(ctx)
	if err != nil || len(leases) != 1 {
		t.Fatalf("runtime lease should remain after failed FinalizeRuntime: leases=%+v err=%v", leases, err)
	}

	// Simulate hard crash (lose in-memory volatileSecrets) and DB recovery, then stale lease recovery.
	if _, err := s.writer.ExecContext(ctx, `DROP TRIGGER fail_all_secret_writes`); err != nil {
		t.Fatal(err)
	}
	s.clearSessionVolatileSecrets(sessionID)

	if err := s.ClearRuntimeLease(ctx, sessionID, res1.LaunchAttemptID); err != nil {
		t.Fatalf("ClearRuntimeLease: %v", err)
	}

	// Launch 2 after recovery works normally and is outside the uncertain window.
	res2, err := s.ReserveLaunch(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if valid, err := s.RecordRuntimeLease(ctx, res2, domain.RuntimeLease{PID: 202, PGID: 202}); err != nil || !valid {
		t.Fatalf("RecordRuntimeLease(2) = (%v, %v)", valid, err)
	}
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t3", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-safe-t3", "safe-turn-3")},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinalizeRuntime(ctx, domain.RuntimeFinalization{
		SessionID: sessionID, ConfirmedLaunch: res2.LaunchAttemptID,
	}); err != nil {
		t.Fatal(err)
	}

	// Verify snapshot: turn 1 and turn 3 intact; turn 2 restricted with reason; no sentinel leaked.
	snap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var sawT1, sawT2Reason, sawT3 bool
	for _, ev := range snap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked in snapshot event seq=%d turn=%s: %s", ev.Seq, ev.TurnID, ev.PayloadJSON)
		}
		if ev.TurnID == "t1" && strings.Contains(string(ev.PayloadJSON), "safe-turn-1") {
			sawT1 = true
		}
		if ev.TurnID == "t2" && ev.Kind == domain.StreamEventKindToolCall && strings.Contains(string(ev.PayloadJSON), uncertainSecretToolSummary) {
			sawT2Reason = true
		}
		if ev.TurnID == "t3" && strings.Contains(string(ev.PayloadJSON), "safe-turn-3") {
			sawT3 = true
		}
	}
	if !sawT1 || !sawT2Reason || !sawT3 {
		t.Fatalf("snapshot check failed: sawT1=%v sawT2Reason=%v sawT3=%v", sawT1, sawT2Reason, sawT3)
	}
	for _, d := range snap.Dialogs {
		if strings.Contains(string(d.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked in snapshot dialog %s: %s", d.RequestID, d.PayloadJSON)
		}
		if d.RequestID == "dlg-t2" && string(d.PayloadJSON) != uncertainSecretDialogPayload {
			t.Fatalf("uncertain dialog payload = %s, want %s", d.PayloadJSON, uncertainSecretDialogPayload)
		}
	}

	// Cursor before recovery forces baseline in both ReadEventsAfter and ReadSessionHistory.
	if _, hasMore, err := s.ReadEventsAfter(ctx, sessionID, dlgT2Ev.Seq, 100); err != nil || !hasMore {
		t.Fatalf("ReadEventsAfter(pre-recovery cursor) = (hasMore=%v, err=%v), want (true, nil)", hasMore, err)
	}
	var histBase int64 = -1
	if err := s.ReadSessionHistory(ctx, sessionID, "epoch-1", dlgT2Ev.Seq, func(page domain.SessionHistoryPage) error {
		if histBase == -1 {
			histBase = page.BaseSeq
		}
		for _, ev := range page.Events {
			if strings.Contains(string(ev.PayloadJSON), sentinel) {
				t.Fatalf("sentinel leaked in history event: %s", ev.PayloadJSON)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if histBase != 0 {
		t.Fatalf("ReadSessionHistory(pre-recovery cursor) BaseSeq = %d, want 0", histBase)
	}

	// BeginDialogAnswer rejects restricted turn 2 dialog before writing receipt.
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID: "cmd-t2", BodyHash: "h-t2", SessionID: sessionID, RequestID: "dlg-t2",
		AnswerJSON: json.RawMessage(`{"decision":"approved"}`),
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("BeginDialogAnswer(dlg-t2) = %v, want ErrForbidden", err)
	}
}

func TestSecretSubagentStreamTitleProjection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "subagent-title.sqlite")
	const (
		sessionID = "sess-subagent-secret"
		sentinel  = "SYNTHETIC_SUBAGENT_TITLE_9911"
	)

	s, err := Open(ctx, path, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Subagent Titles", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}

	subToolRaw := func(id, summary, childID string) json.RawMessage {
		raw, _ := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: id, Name: "invoke_subagent",
			Category: domain.ToolCallCategorySubagent, Status: domain.ToolCallStatusRunning,
			Summary: summary, ChildStreamID: childID,
		})
		return raw
	}

	// Turn 1 spawns agy-child-sec (same local toolCallId "tc-sub") and creates its stream BEFORE mark.
	// Turn 2 spawns agy-child-ok with the SAME local toolCallId "tc-sub" — must remain unredacted!
	// Turn 3 spawns agy-child-async whose UpsertStream arrives AFTER its secret mark.
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: subToolRaw("tc-sub", "Run "+sentinel, "agy-child-sec")},
		{StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall, PayloadJSON: subToolRaw("tc-sub", "Safe neighbor", "agy-child-ok")},
		{StreamID: "root", TurnID: "t3", Kind: domain.StreamEventKindToolCall, PayloadJSON: subToolRaw("tc-async", "Async "+sentinel, "agy-child-async")},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertStream(ctx, domain.Stream{
		ID: "agy-child-sec", SessionID: sessionID, ParentStreamID: "root", ParentToolCallID: "tc-sub",
		Role: domain.StreamRoleSubagent, Title: "Run " + sentinel, Status: domain.StreamStatusRunning,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertStream(ctx, domain.Stream{
		ID: "agy-child-ok", SessionID: sessionID, ParentStreamID: "root", ParentToolCallID: "tc-sub",
		Role: domain.StreamRoleSubagent, Title: "Safe neighbor", Status: domain.StreamStatusRunning,
	}); err != nil {
		t.Fatal(err)
	}

	// Mark (root, t1, tc-sub) durably secret.
	safeRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-sub", Name: "tool", Category: domain.ToolCallCategorySubagent, Status: domain.ToolCallStatusFailed, ChildStreamID: "agy-child-sec",
	})
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: safeRaw, SecretToolCallID: "tc-sub",
	}}); err != nil {
		t.Fatal(err)
	}

	// Mark (root, t3, tc-async) under a write failure so it sits ONLY in the volatile barrier.
	if _, err := s.writer.ExecContext(ctx, `
		CREATE TRIGGER fail_async_secret
		BEFORE INSERT ON stream_events
		WHEN NEW.secret_tool_call_id = 'tc-async'
		BEGIN
			SELECT RAISE(ABORT, 'injected failure');
		END;
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t3", Kind: domain.StreamEventKindToolCall, PayloadJSON: safeRaw, SecretToolCallID: "tc-async",
	}}); err == nil {
		t.Fatal("expected injected failure for tc-async")
	}

	// Async child UpsertStream AFTER volatile secret mark must emit sanitized live lifecycle event!
	asyncEv, err := s.UpsertStream(ctx, domain.Stream{
		ID: "agy-child-async", SessionID: sessionID, ParentStreamID: "root", ParentToolCallID: "tc-async",
		Role: domain.StreamRoleSubagent, Title: "Async " + sentinel, Status: domain.StreamStatusRunning,
	})
	if err != nil || asyncEv == nil {
		t.Fatalf("UpsertStream(agy-child-async) = (%+v, %v)", asyncEv, err)
	}
	if strings.Contains(string(asyncEv.PayloadJSON), sentinel) || !strings.Contains(string(asyncEv.PayloadJSON), `"Title":"Subagent"`) {
		t.Fatalf("live async stream lifecycle leaked or missing fallback title: %s", asyncEv.PayloadJSON)
	}

	// Late lifecycle event on agy-child-sec (turn completion) must also emit sanitized live title!
	childDoneRaw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	doneEvs, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "agy-child-sec", TurnID: "child-t1", Kind: domain.StreamEventKindTurn, PayloadJSON: childDoneRaw,
	}})
	if err != nil || len(doneEvs) != 2 || doneEvs[1].Kind != domain.StreamEventKindStream {
		t.Fatalf("subagent completion events = (%+v, %v)", doneEvs, err)
	}
	if strings.Contains(string(doneEvs[1].PayloadJSON), sentinel) || !strings.Contains(string(doneEvs[1].PayloadJSON), `"Title":"Subagent"`) {
		t.Fatalf("live completion lifecycle leaked title: %s", doneEvs[1].PayloadJSON)
	}

	// Check both snapshot forms (ReadSessionSnapshot and ReadSessionHistory).
	checkStreams := func(where string, streams []domain.Stream) {
		t.Helper()
		seen := map[string]string{}
		for _, st := range streams {
			if strings.Contains(st.Title, sentinel) {
				t.Fatalf("%s leaked sentinel in stream %s title: %q", where, st.ID, st.Title)
			}
			seen[st.ID] = st.Title
		}
		if seen["agy-child-sec"] != secretSubagentTitle || seen["agy-child-async"] != secretSubagentTitle {
			t.Fatalf("%s unexpected hidden stream titles: %+v", where, seen)
		}
		if seen["agy-child-ok"] != "Safe neighbor" {
			t.Fatalf("%s neighbor stream title changed: got %q, want Safe neighbor", where, seen["agy-child-ok"])
		}
	}

	snap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	checkStreams("ReadSessionSnapshot", snap.Streams)
	for _, ev := range snap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("ReadSessionSnapshot leaked sentinel in event seq=%d kind=%s: %s", ev.Seq, ev.Kind, ev.PayloadJSON)
		}
	}

	var histStreams []domain.Stream
	if err := s.ReadSessionHistory(ctx, sessionID, "", 0, func(page domain.SessionHistoryPage) error {
		histStreams = append(histStreams, page.Streams...)
		for _, ev := range page.Events {
			if strings.Contains(string(ev.PayloadJSON), sentinel) {
				t.Fatalf("ReadSessionHistory leaked sentinel in event seq=%d kind=%s: %s", ev.Seq, ev.Kind, ev.PayloadJSON)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	checkStreams("ReadSessionHistory", histStreams)
}

func TestSecretExplicitPrecedenceOverUncertainAndScopedChildProjection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "precedence-child.sqlite")
	const (
		sessionID = "sess-precedence"
		sentinel  = "SYNTHETIC_PRECEDENCE_SECRET_5544"
	)

	s, err := Open(ctx, path, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Precedence", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}

	subToolRaw := func(id, summary, childID string) json.RawMessage {
		raw, _ := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: id, Name: "invoke_subagent",
			Category: domain.ToolCallCategorySubagent, Status: domain.ToolCallStatusRunning,
			Summary: summary, ChildStreamID: childID,
		})
		return raw
	}

	// Launch 1 writes a subagent tool_call + stream and crashes -> creates an uncertain window.
	res1, err := s.ReserveLaunch(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if valid, err := s.RecordRuntimeLease(ctx, res1, domain.RuntimeLease{PID: 301, PGID: 301}); err != nil || !valid {
		t.Fatalf("RecordRuntimeLease = (%v, %v)", valid, err)
	}
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: subToolRaw("tc-shared", "Run "+sentinel, "agy-child-explicit"),
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertStream(ctx, domain.Stream{
		ID: "agy-child-explicit", SessionID: sessionID, ParentStreamID: "root", ParentToolCallID: "tc-shared",
		Role: domain.StreamRoleSubagent, Title: "Run " + sentinel, Status: domain.StreamStatusRunning,
	}); err != nil {
		t.Fatal(err)
	}
	// Explicit durable mark on (root, t1, tc-shared) inside the same window that later becomes uncertain.
	safeRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-shared", Name: "tool",
		Category: domain.ToolCallCategorySubagent, Status: domain.ToolCallStatusFailed, ChildStreamID: "agy-child-explicit",
	})
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: safeRaw, SecretToolCallID: "tc-shared",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearRuntimeLease(ctx, sessionID, res1.LaunchAttemptID); err != nil {
		t.Fatalf("ClearRuntimeLease: %v", err)
	}

	// Turn 2 after recovery reuses local toolCallId "tc-shared" for an unrelated safe child stream.
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: subToolRaw("tc-shared", "Safe neighbor", "agy-child-neighbor"),
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertStream(ctx, domain.Stream{
		ID: "agy-child-neighbor", SessionID: sessionID, ParentStreamID: "root", ParentToolCallID: "tc-shared",
		Role: domain.StreamRoleSubagent, Title: "Safe neighbor", Status: domain.StreamStatusRunning,
	}); err != nil {
		t.Fatal(err)
	}

	snap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	titles := make(map[string]string, len(snap.Streams))
	for _, st := range snap.Streams {
		titles[st.ID] = st.Title
	}
	if titles["agy-child-explicit"] != secretSubagentTitle {
		t.Fatalf("explicit secret child title = %q, want %q (explicit must win over uncertain)", titles["agy-child-explicit"], secretSubagentTitle)
	}
	if titles["agy-child-neighbor"] != "Safe neighbor" {
		t.Fatalf("neighbor child title = %q, want Safe neighbor", titles["agy-child-neighbor"])
	}
	for _, ev := range snap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked in event seq=%d: %s", ev.Seq, ev.PayloadJSON)
		}
		if ev.TurnID == "t1" && ev.Kind == domain.StreamEventKindToolCall && strings.Contains(string(ev.PayloadJSON), uncertainSecretToolSummary) {
			t.Fatalf("explicit secret tool_call fell back to uncertain reason: %s", ev.PayloadJSON)
		}
	}
}

func TestSecretMarkExistingOnlyPreTxFailureRetainsProtection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre-tx-secret.sqlite")
	const (
		sessionID = "sess-pre-tx"
		sentinel  = "SYNTHETIC_PRE_TX_SECRET_6D5C4B"
	)

	s, err := Open(ctx, path, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Pre-Tx Secret Failure", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}
	res, err := s.ReserveLaunch(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if valid, err := s.RecordRuntimeLease(ctx, res, domain.RuntimeLease{PID: 404, PGID: 404}); err != nil || !valid {
		t.Fatalf("RecordRuntimeLease = (%v, %v)", valid, err)
	}

	toolRaw, err := json.Marshal(domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   "tc-pre-tx",
		Name:         "run_command",
		Category:     domain.ToolCallCategoryBash,
		Status:       domain.ToolCallStatusRunning,
		Summary:      "Run " + sentinel,
		RawArguments: `{"cmd":"` + sentinel + `"}`,
		Output:       "out " + sentinel,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw,
	}}); err != nil {
		t.Fatal(err)
	}

	// Prove the full original payload is visible before the late secret mark fails.
	beforeSnap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var sawOriginal bool
	for _, ev := range beforeSnap.Events {
		if ev.TurnID == "t1" && ev.Kind == domain.StreamEventKindToolCall && strings.Contains(string(ev.PayloadJSON), sentinel) {
			sawOriginal = true
			break
		}
	}
	if !sawOriginal {
		t.Fatal("expected unredacted tool_call in snapshot before pre-tx failure")
	}

	// Occupy the single writer connection so AppendEvents fails before entering the writer tx.
	conn, err := s.writer.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	busyCtx, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	_, appendErr := s.AppendEvents(busyCtx, sessionID, []domain.NewStreamEvent{{
		StreamID:               "root",
		TurnID:                 "t1",
		Kind:                   domain.StreamEventKindToolCall,
		SecretToolCallID:       "tc-pre-tx",
		SecretMarkExistingOnly: true,
	}})
	cancel()
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if appendErr == nil || !errors.Is(appendErr, context.DeadlineExceeded) || !strings.Contains(appendErr.Error(), "begin write tx") {
		t.Fatalf("AppendEvents while writer conn occupied = %v, want begin write tx deadline exceeded", appendErr)
	}

	// Writer is available again before FinalizeRuntime. Pre-finalization snapshot must not leak.
	preFinSnap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range preFinSnap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Errorf("sentinel leaked before FinalizeRuntime in seq=%d: %s", ev.Seq, ev.PayloadJSON)
		}
	}

	// Finalize on the confirmed lease, then close and reopen Store to verify durable protection.
	if _, err := s.FinalizeRuntime(ctx, domain.RuntimeFinalization{
		SessionID:       sessionID,
		ConfirmedLaunch: res.LaunchAttemptID,
	}); err != nil {
		t.Fatalf("FinalizeRuntime: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen DB: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	afterSnap, err := reopened.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var sawSafeTool bool
	for _, ev := range afterSnap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked after FinalizeRuntime and reopen in seq=%d: %s", ev.Seq, ev.PayloadJSON)
		}
		if ev.TurnID == "t1" && ev.Kind == domain.StreamEventKindToolCall {
			var tc domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
				t.Fatal(err)
			}
			if tc.ToolCallID == "tc-pre-tx" {
				if tc.Name != "tool" || tc.RawArguments != "" || tc.Output != "" {
					t.Fatalf("tool_call not safely redacted after reopen: %+v", tc)
				}
				sawSafeTool = true
			}
		}
	}
	if !sawSafeTool {
		t.Fatal("expected safely redacted tc-pre-tx event after reopen")
	}
}

func TestSecretMarkExistingOnlyDualFailureResolvesWithoutNeighborLeak(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "dual-fail-secret.sqlite")
	const (
		sessionID = "sess-dual-fail"
		sentinel  = "SYNTHETIC_DUAL_FAIL_SECRET_3E2D1C"
	)

	s, err := Open(ctx, path, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Dual Failure Secret", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}
	res, err := s.ReserveLaunch(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if valid, err := s.RecordRuntimeLease(ctx, res, domain.RuntimeLease{PID: 505, PGID: 505}); err != nil || !valid {
		t.Fatalf("RecordRuntimeLease = (%v, %v)", valid, err)
	}

	toolPayload := func(summary, args string) json.RawMessage {
		raw, err := json.Marshal(domain.ToolCallEventPayload{
			Kind:         domain.StreamEventKindToolCall,
			ToolCallID:   "tc-shared",
			Name:         "run_command",
			Category:     domain.ToolCallCategoryBash,
			Status:       domain.ToolCallStatusRunning,
			Summary:      summary,
			RawArguments: args,
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolPayload("Run "+sentinel, `{"cmd":"`+sentinel+`"}`)},
		{StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolPayload("neighbor-visible", `{"cmd":"neighbor-visible"}`)},
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate both write and read paths unavailable for existing (t1) and absent (t-missing) closing marks.
	savedReaders := s.readers
	s.readers = nil
	cancelledCtx, cancel := context.WithCancel(ctx)
	cancel()
	for _, turnID := range []string{"t1", "t-missing"} {
		if _, err := s.AppendEvents(cancelledCtx, sessionID, []domain.NewStreamEvent{{
			StreamID: "root", TurnID: turnID, Kind: domain.StreamEventKindToolCall,
			SecretToolCallID: "tc-shared", SecretMarkExistingOnly: true,
		}}); err == nil || errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("dual-failure AppendEvents(%s) = %v, want non-ErrNotFound error", turnID, err)
		}
	}
	s.readers = savedReaders

	// Once readable, ReadSessionSnapshot proves t1 (redacted) and preserves t2 neighbor
	// without mutating volatileSecrets from a read snapshot; writer flush owns cleanup.
	snap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var sawNeighbor bool
	for _, ev := range snap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked after dual-failure read resolution in seq=%d: %s", ev.Seq, ev.PayloadJSON)
		}
		if ev.TurnID == "t2" && strings.Contains(string(ev.PayloadJSON), "neighbor-visible") {
			sawNeighbor = true
		}
	}
	if !sawNeighbor {
		t.Fatal("neighbor tool_call in t2 was unexpectedly masked")
	}
	if !s.hasVolatileSecretToolCall(sessionID, rootStreamID(sessionID), "t-missing", "tc-shared") {
		t.Fatal("read snapshot must not mutate volatileSecrets before writer flush")
	}

	// A new ordinary event with the same address as an unproven closing mark
	// must remain visible. The mark was only allowed to target existing data.
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t-missing", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: toolPayload("new address remains visible", "{}"),
	}}); err != nil {
		t.Fatal(err)
	}
	newSnap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var sawNew bool
	for _, event := range newSnap.Events {
		if event.TurnID == "t-missing" && strings.Contains(string(event.PayloadJSON), "new address remains visible") {
			sawNew = true
		}
	}
	if !sawNew {
		t.Fatal("an unproven closing mark redacted a later tool with the same address")
	}

	// Persistent write failure keeps runtime lease intact and projection fail-closed.
	if _, err := s.writer.ExecContext(ctx, `
		CREATE TRIGGER fail_dual_secret_flush
		BEFORE INSERT ON stream_events
		WHEN NEW.secret_tool_call_id <> ''
		BEGIN
			SELECT RAISE(ABORT, 'disk full');
		END;
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinalizeRuntime(ctx, domain.RuntimeFinalization{
		SessionID: sessionID, ConfirmedLaunch: res.LaunchAttemptID,
	}); err == nil {
		t.Fatal("expected FinalizeRuntime to fail while secret flush is blocked")
	}
	leases, err := s.ListStaleLeases(ctx)
	if err != nil || len(leases) != 1 {
		t.Fatalf("lease was released despite failed secret flush: leases=%+v err=%v", leases, err)
	}

	// After recovery FinalizeRuntime flushes t1 durably without appending a mark for t-missing.
	if _, err := s.writer.ExecContext(ctx, `DROP TRIGGER fail_dual_secret_flush`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinalizeRuntime(ctx, domain.RuntimeFinalization{
		SessionID: sessionID, ConfirmedLaunch: res.LaunchAttemptID,
	}); err != nil {
		t.Fatalf("FinalizeRuntime after recovery: %v", err)
	}
	if s.hasVolatileSecretToolCall(sessionID, rootStreamID(sessionID), "t-missing", "tc-shared") {
		t.Fatal("absent address remained in volatileSecrets after writer flush")
	}
	var missingRows int
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM stream_events WHERE session_id = ? AND turn_id = 't-missing' AND secret_tool_call_id <> ''`, sessionID).Scan(&missingRows); err != nil {
		t.Fatal(err)
	}
	if missingRows != 0 {
		t.Fatalf("absent address fabricated %d stream_events row(s)", missingRows)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	afterSnap, err := reopened.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range afterSnap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked after FinalizeRuntime and reopen in seq=%d: %s", ev.Seq, ev.PayloadJSON)
		}
	}
}

func TestSecretMarkBatchRetainsProvenMarkOnSiblingNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "batch-sibling-not-found.sqlite")
	const (
		sessionID = "sess-batch-nf"
		sentinel  = "SYNTHETIC_BATCH_NF_SECRET_9A8B7C"
	)

	s, err := Open(ctx, path, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Batch Sibling NotFound", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}
	res, err := s.ReserveLaunch(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if valid, err := s.RecordRuntimeLease(ctx, res, domain.RuntimeLease{PID: 606, PGID: 606}); err != nil || !valid {
		t.Fatalf("RecordRuntimeLease = (%v, %v)", valid, err)
	}

	toolRaw, err := json.Marshal(domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   "tc-existing",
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

	// The committed address and an address introduced in this batch both
	// appear in its writer snapshot. When that batch rolls back, neither
	// becomes a confirmed marker just because the writer saw it.
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "rolled-back", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw},
		{StreamID: "root", TurnID: "rolled-back", Kind: domain.StreamEventKindToolCall, SecretToolCallID: "tc-existing", SecretMarkExistingOnly: true},
		{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, SecretToolCallID: "tc-existing", SecretMarkExistingOnly: true},
		{StreamID: "root", TurnID: "t-missing", Kind: domain.StreamEventKindToolCall, SecretToolCallID: "tc-missing", SecretMarkExistingOnly: true},
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("batch AppendEvents = %v, want ErrNotFound", err)
	}
	if !s.hasVolatileSecretToolCall(sessionID, rootStreamID(sessionID), "t1", "tc-existing") {
		t.Fatal("mark targeting a committed tool was lost when sibling returned ErrNotFound")
	}
	if needsProof, tracked := s.volatileSecretProof(sessionID, rootStreamID(sessionID), "rolled-back", "tc-existing"); !needsProof || !tracked {
		t.Fatal("rolled-back data was treated as proof of a secret address")
	}
	if s.hasVolatileSecretToolCall(sessionID, rootStreamID(sessionID), "t-missing", "tc-missing") {
		t.Fatal("absent sibling was unexpectedly recorded in volatileSecrets")
	}

	snap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range snap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked after batch ErrNotFound in seq=%d: %s", ev.Seq, ev.PayloadJSON)
		}
	}

	if _, err := s.FinalizeRuntime(ctx, domain.RuntimeFinalization{
		SessionID: sessionID, ConfirmedLaunch: res.LaunchAttemptID,
	}); err != nil {
		t.Fatalf("FinalizeRuntime: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	afterSnap, err := reopened.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range afterSnap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked after reopen in seq=%d: %s", ev.Seq, ev.PayloadJSON)
		}
	}
}
