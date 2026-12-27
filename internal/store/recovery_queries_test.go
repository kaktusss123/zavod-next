package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func TestMarkDispatchingAttemptsUncertainMatchesIntake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openTestStore(t)
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{SessionID: "s", Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	_, err := st.writer.ExecContext(ctx, `
		INSERT INTO delivery_attempts (attempt_id, session_id, source_kind, source_id, state, error_code, created_at)
		VALUES ('legacy', 's', 'input', 'a', 'dispatching', '', 'now'),
		       ('written', 's', 'input', 'b', 'dispatching', 'keep_me', 'now'),
		       ('pending', 's', 'input', 'c', 'dispatching', '', 'now'),
		       ('other', 's', 'input', 'd', 'dispatching', '', 'now'),
		       ('', 's', 'input', 'e', 'dispatching', '', 'now');
		INSERT INTO command_intake (command_id, node_id, node_epoch, operation, session_id, fingerprint,
		                           state, result_id, attempt_id, delivery_state, seq, reason, write_possible, created_at)
		VALUES ('b', 'n', 'e', 'submit_input', 's', '', 'applied', '', 'written', '', 1, '', 1, 'now'),
		       ('c', 'n', 'e', 'submit_input', 's', '', 'applied', '', 'pending', '', 2, '', 0, 'now'),
		       ('d', 'n', 'e', 'direct_input', 's', '', 'applied', '', 'other', '', 3, '', 0, 'now'),
		       ('e', 'n', 'e', 'direct_input', 's', '', 'applied', '', '', '', 4, '', 0, 'now'),
		       ('f', 'n', 'e', 'submit_input', 's', '', 'applied', '', '', '', 5, '', 0, 'now');`)
	if err != nil {
		t.Fatal(err)
	}

	q := db.New(st.writer)
	finished := sql.NullString{String: "later", Valid: true}
	check := func(want map[string][2]string) {
		t.Helper()
		rows, err := q.MarkDispatchingAttemptsUncertain(ctx, finished)
		if err != nil || len(rows) != len(want) {
			t.Fatalf("recovered %+v, want %v: %v", rows, want, err)
		}
		for _, row := range rows {
			if row.FinishedAt != finished || [2]string{row.State, row.ErrorCode} != want[row.AttemptID] {
				t.Fatalf("unexpected recovery %+v, want %v", row, want)
			}
			delete(want, row.AttemptID)
		}
	}
	check(map[string][2]string{
		"legacy":  {"uncertain", "process_restarted"},
		"written": {"uncertain", "keep_me"},
		"other":   {"not_sent", "target_restarted_before_write"},
	})
	// Any pending input wins, including among several receipts with an empty attempt ID.
	check(nil)
	if _, err := st.writer.ExecContext(ctx, "UPDATE command_intake SET write_possible = 1 WHERE operation = 'submit_input'"); err != nil {
		t.Fatal(err)
	}
	check(map[string][2]string{
		"pending": {"uncertain", "process_restarted"},
		"":        {"not_sent", "target_restarted_before_write"},
	})
}

func TestLookupCreateReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	for _, bad := range []string{"", "   ", "\t"} {
		if _, err := st.LookupCreateReceipt(ctx, bad); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("LookupCreateReceipt(%q) err = %v, want ErrBadRequest", bad, err)
		}
	}
	if _, err := st.LookupCreateReceipt(ctx, "missing-cmd"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupCreateReceipt(missing) err = %v, want ErrNotFound", err)
	}

	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-create-1", BodyHash: "hash-create-1", SessionID: "sess-create-1", Title: "First", Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if gotID, err := st.LookupCreateReceipt(ctx, "cmd-create-1"); err != nil || gotID != created.Session.ID {
		t.Fatalf("LookupCreateReceipt = %q, %v; want %q", gotID, err, created.Session.ID)
	}

	// Input receipt under another command ID is invisible to create lookup; replay body_hash stays strict.
	if _, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-input-only", BodyHash: "hash-input-only",
		SessionID: created.Session.ID, TurnID: "turn-1", AttemptID: "att-1",
		Mode: domain.InputModeSend, Text: "hello",
	}); err != nil {
		t.Fatalf("BeginDirectInput: %v", err)
	}
	if _, err := st.LookupCreateReceipt(ctx, "cmd-input-only"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupCreateReceipt(input cmd) err = %v, want ErrNotFound", err)
	}
	if _, err := st.LookupCreateReplay(ctx, "cmd-create-1", "wrong-hash"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("LookupCreateReplay(wrong hash) err = %v, want ErrConflict", err)
	}

	// Deleting the session hides the receipt and keeps the command key reserved.
	if _, err := st.DeleteSession(ctx, created.Session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := st.LookupCreateReceipt(ctx, "cmd-create-1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupCreateReceipt(deleted) err = %v, want ErrNotFound", err)
	}
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "cmd-create-1", BodyHash: "hash-create-1", Title: "Retry", Harness: "codex"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("CreateSession(deleted key, same hash) err = %v, want ErrNotFound", err)
	}
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "cmd-create-1", BodyHash: "different-hash", Title: "Retry", Harness: "codex"}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("CreateSession(deleted key, different hash) err = %v, want ErrConflict", err)
	}
}

func TestLookupInputReceiptStatesScopeAndLegacyOp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	for _, tc := range []struct{ sid, cid string }{
		{"", "cmd"}, {"sess", ""}, {"  ", "cmd"}, {"sess", "  "},
	} {
		if _, err := st.LookupInputReceipt(ctx, tc.sid, tc.cid); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("LookupInputReceipt(%q, %q) err = %v, want ErrBadRequest", tc.sid, tc.cid, err)
		}
	}
	for _, sid := range []string{"sess-a", "sess-b"} {
		if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{SessionID: sid, Title: sid, Harness: "codex"}); err != nil {
			t.Fatalf("CreateSession(%s): %v", sid, err)
		}
	}
	if _, err := st.LookupInputReceipt(ctx, "sess-a", "missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupInputReceipt(missing) err = %v, want ErrNotFound", err)
	}

	beginInput := func(cmdID, hash, turnID, attID string) string {
		t.Helper()
		lease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
			CommandID: cmdID, BodyHash: hash, SessionID: "sess-a",
			TurnID: turnID, AttemptID: attID, Mode: domain.InputModeSend, Text: cmdID,
		})
		if err != nil {
			t.Fatalf("BeginDirectInput(%s): %v", cmdID, err)
		}
		return lease.Attempt.AttemptID
	}
	assertReceipt := func(sid, cmdID, wantAtt string, wantState domain.DeliveryState) {
		t.Helper()
		got, err := st.LookupInputReceipt(ctx, sid, cmdID)
		if err != nil || got.SessionID != sid || got.DeliveryAttemptID != wantAtt || got.DeliveryState != wantState {
			t.Fatalf("LookupInputReceipt(%q, %q) = (%+v, %v), want attempt=%q state=%q", sid, cmdID, got, err, wantAtt, wantState)
		}
	}

	// 1. Live Dispatching -> Delivered transition and foreign session isolation.
	att1 := beginInput("cmd-delivered", "hash-1", "turn-1", "att-1")
	assertReceipt("sess-a", "cmd-delivered", att1, domain.DeliveryStateDispatching)
	if _, err := st.FinishDelivery(ctx, att1, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatalf("FinishDelivery(delivered): %v", err)
	}
	assertReceipt("sess-a", "cmd-delivered", att1, domain.DeliveryStateDelivered)
	if _, err := st.LookupInputReceipt(ctx, "sess-b", "cmd-delivered"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupInputReceipt(foreign session) err = %v, want ErrNotFound", err)
	}

	// 2. NotSent and crash-recovered Uncertain states.
	att2 := beginInput("cmd-not-sent", "hash-2", "turn-2", "att-2")
	if _, err := st.FinishDelivery(ctx, att2, domain.DeliveryStateNotSent, "guard_rejected"); err != nil {
		t.Fatalf("FinishDelivery(not_sent): %v", err)
	}
	assertReceipt("sess-a", "cmd-not-sent", att2, domain.DeliveryStateNotSent)

	att3 := beginInput("cmd-uncertain", "hash-3", "turn-3", "att-3")
	if _, err := st.MarkInflightUncertain(ctx); err != nil {
		t.Fatalf("MarkInflightUncertain: %v", err)
	}
	assertReceipt("sess-a", "cmd-uncertain", att3, domain.DeliveryStateUncertain)

	// 3. Legacy "direct_input" operation name is recognized.
	if err := st.withWriterTx(ctx, func(q *db.Queries) error {
		nowStr := formatTime(st.now())
		if err := q.InsertDeliveryAttempt(ctx, db.InsertDeliveryAttemptParams{
			AttemptID: "att-legacy", SessionID: "sess-b", SourceKind: string(domain.DeliverySourceInput),
			SourceID: "cmd-legacy", SourceVersion: 1, State: string(domain.DeliveryStateDelivered), CreatedAt: nowStr,
		}); err != nil {
			return err
		}
		raw, _ := json.Marshal(domain.DeliveryAttempt{AttemptID: "att-legacy"})
		return q.InsertCommandReceipt(ctx, db.InsertCommandReceiptParams{
			CommandID: "cmd-legacy", SessionID: "sess-b", Operation: "direct_input",
			TargetID: "sess-b", BodyHash: "hash-legacy", ResultJson: string(raw), CreatedAt: nowStr,
		})
	}); err != nil {
		t.Fatalf("insert legacy direct_input receipt: %v", err)
	}
	assertReceipt("sess-b", "cmd-legacy", "att-legacy", domain.DeliveryStateDelivered)

	// 4. Queued receipts are excluded; body_hash conflict on replay and delete hiding remain intact.
	if _, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-queued", BodyHash: "hash-queued", SessionID: "sess-a", MessageID: "qmsg-1", Text: "queued",
	}); err != nil {
		t.Fatalf("EnqueueMessage: %v", err)
	}
	if _, err := st.LookupInputReceipt(ctx, "sess-a", "cmd-queued"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupInputReceipt(queued) err = %v, want ErrNotFound", err)
	}
	if _, err := st.LookupInputReplay(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-delivered", SessionID: "sess-a", Mode: domain.InputModeSend,
	}, "wrong-hash"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("LookupInputReplay(wrong hash) err = %v, want ErrConflict", err)
	}
	if _, err := st.DeleteSession(ctx, "sess-a"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := st.LookupInputReceipt(ctx, "sess-a", "cmd-delivered"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupInputReceipt(deleted session) err = %v, want ErrNotFound", err)
	}
}

func TestListProjectPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	if empty, err := st.ListProjectPaths(ctx); err != nil || len(empty) != 0 {
		t.Fatalf("ListProjectPaths(empty) = %v, %v; want empty", empty, err)
	}
	for _, cmd := range []domain.CreateSessionCmd{
		{SessionID: "sess-1", Title: "S1", Harness: "codex", Projects: []domain.ProjectRef{
			{Name: "zeta", CanonicalPath: "/repos/zeta", Kind: domain.ProjectKindRepo},
			{Name: "alpha", CanonicalPath: "/repos/alpha", Kind: domain.ProjectKindRepo},
		}},
		{SessionID: "sess-2", Title: "S2", Harness: "codex", Projects: []domain.ProjectRef{
			{Name: "alpha-dup", CanonicalPath: "/repos/alpha", Kind: domain.ProjectKindRepo},
			{Name: "mid", CanonicalPath: "/repos/mid", Kind: domain.ProjectKindDir},
		}},
	} {
		if _, err := st.CreateSession(ctx, cmd); err != nil {
			t.Fatalf("CreateSession(%s): %v", cmd.SessionID, err)
		}
	}

	// Archived session projects remain known paths; deleting sess-1 removes only its unique path.
	archived := true
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{SessionID: "sess-2", Archived: &archived}); err != nil {
		t.Fatalf("PatchSession(archive): %v", err)
	}
	if paths, err := st.ListProjectPaths(ctx); err != nil || !slices.Equal(paths, []string{"/repos/alpha", "/repos/mid", "/repos/zeta"}) {
		t.Fatalf("ListProjectPaths = %v, %v", paths, err)
	}
	if _, err := st.DeleteSession(ctx, "sess-1"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if paths, err := st.ListProjectPaths(ctx); err != nil || !slices.Equal(paths, []string{"/repos/alpha", "/repos/mid"}) {
		t.Fatalf("ListProjectPaths(after delete) = %v, %v", paths, err)
	}
}
