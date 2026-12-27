package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
	"github.com/kaktusss123/zavod-next/migrations"
)

func TestResultProjectionReupgradeRecoveryAfterLegacyWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "reupgrade-recovery.sqlite")
	writerDSN, _, err := buildDSNs(path)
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
		_ = rawDB.Close()
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 6); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}

	const now = "2026-12-06T01:00:00Z"
	execSQL := func(conn *sql.DB, query string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("exec %q: %v", query, err)
		}
	}

	seq := int64(0)
	insertSession := func(conn *sql.DB, id, title, status string) {
		t.Helper()
		execSQL(conn, `INSERT INTO sessions (id, title, harness, status, created_at, updated_at) VALUES (?, ?, 'pi', ?, ?, ?)`,
			id, title, status, now, now)
		execSQL(conn, `INSERT INTO streams (id, session_id, role, title, harness, status, started_at) VALUES (?, ?, 'root', ?, 'pi', 'running', ?)`,
			id+":root", id, title, now)
	}
	insertEvent := func(conn *sql.DB, sessionID, turnID, kind, payload string) int64 {
		t.Helper()
		seq++
		execSQL(conn, `INSERT INTO stream_events (seq, session_id, stream_id, turn_id, kind, payload_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			seq, sessionID, sessionID+":root", turnID, kind, payload, now)
		execSQL(conn, `UPDATE node_meta SET last_seq = ? WHERE id = 1`, seq)
		return seq
	}

	execSQL(rawDB, `INSERT INTO node_meta (id, node_id, node_epoch, last_seq, created_at) VALUES (1, 'reupgrade-node', 'epoch-1', 0, ?)`, now)

	for _, id := range []string{
		"empty-then-turn",
		"done-then-updated",
		"done-then-interrupted",
		"done-then-failed",
		"done-then-noop-tail",
		"untouched",
	} {
		insertSession(rawDB, id, id, "idle")
	}

	insertEvent(rawDB, "empty-then-turn", "", "session", `{"kind":"session","action":"updated"}`)

	insertEvent(rawDB, "done-then-updated", "t1", "turn", `{"kind":"turn","status":"started"}`)
	insertEvent(rawDB, "done-then-updated", "t1", "message", `{"kind":"message","role":"assistant","text":"Old answer"}`)
	insertEvent(rawDB, "done-then-updated", "t1", "turn", `{"kind":"turn","status":"completed"}`)

	insertEvent(rawDB, "done-then-interrupted", "t1", "turn", `{"kind":"turn","status":"started"}`)
	insertEvent(rawDB, "done-then-interrupted", "t1", "message", `{"kind":"message","role":"assistant","text":"Stale answer"}`)
	insertEvent(rawDB, "done-then-interrupted", "t1", "turn", `{"kind":"turn","status":"completed"}`)

	insertEvent(rawDB, "done-then-failed", "t1", "turn", `{"kind":"turn","status":"started"}`)
	insertEvent(rawDB, "done-then-failed", "t1", "message", `{"kind":"message","role":"assistant","text":"Initial ok"}`)
	insertEvent(rawDB, "done-then-failed", "t1", "turn", `{"kind":"turn","status":"completed"}`)

	insertEvent(rawDB, "done-then-noop-tail", "t1", "turn", `{"kind":"turn","status":"started"}`)
	insertEvent(rawDB, "done-then-noop-tail", "t1", "message", `{"kind":"message","role":"assistant","text":"Keep me"}`)
	insertEvent(rawDB, "done-then-noop-tail", "t1", "turn", `{"kind":"turn","status":"completed"}`)

	insertEvent(rawDB, "untouched", "u-t1", "turn", `{"kind":"turn","status":"started"}`)
	insertEvent(rawDB, "untouched", "u-t1", "message", `{"kind":"message","role":"assistant","text":"Untouched"}`)
	insertEvent(rawDB, "untouched", "u-t1", "turn", `{"kind":"turn","status":"completed"}`)

	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	// First upgrade applies 00007 and populates projections for all existing sessions.
	firstUpgrade, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := db.New(firstUpgrade.readers).ListSessionsNeedingResultProjectionSync(ctx)
	if err != nil {
		_ = firstUpgrade.Close()
		t.Fatal(err)
	}
	if len(pending) != 0 {
		_ = firstUpgrade.Close()
		t.Fatalf("after first upgrade pending sync = %v, want empty", pending)
	}
	if err := firstUpgrade.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate rollback to an older binary: it writes to sessions/stream_events
	// without knowing about or updating session_result_projections.
	legacyDB, err := sql.Open("sqlite", writerDSN)
	if err != nil {
		t.Fatal(err)
	}
	legacyDB.SetMaxOpenConns(1)

	// 1. Previously empty session gets a full turn with intermediate tool call + deltas.
	insertEvent(legacyDB, "empty-then-turn", "t1", "turn", `{"kind":"turn","status":"started"}`)
	insertEvent(legacyDB, "empty-then-turn", "t1", "message", `{"kind":"message","role":"assistant","text":"Checking..."}`)
	insertEvent(legacyDB, "empty-then-turn", "t1", "tool_call", `{"kind":"tool_call","toolCallId":"tc1","name":"read","status":"completed"}`)
	insertEvent(legacyDB, "empty-then-turn", "t1", "message", `{"kind":"message","role":"assistant","delta":true,"text":"New answer "}`)
	insertEvent(legacyDB, "empty-then-turn", "t1", "message", `{"kind":"message","role":"assistant","delta":true,"text":"in empty session"}`)
	insertEvent(legacyDB, "empty-then-turn", "t1", "message", `{"kind":"message","role":"assistant","delta":false,"text":"New answer in empty session"}`)
	insertEvent(legacyDB, "empty-then-turn", "t1", "turn", `{"kind":"turn","status":"completed"}`)

	// 2. Existing completed session gets a multi-page follow-up turn plus a late t1 event.
	insertEvent(legacyDB, "done-then-updated", "t2", "turn", `{"kind":"turn","status":"started"}`)
	for i := range defaultResultRebuildPageSize + 15 {
		insertEvent(legacyDB, "done-then-updated", "t2", "tool_call",
			fmt.Sprintf(`{"kind":"tool_call","toolCallId":"tc-%d","name":"bash","status":"completed"}`, i))
	}
	insertEvent(legacyDB, "done-then-updated", "t1", "message", `{"kind":"message","role":"assistant","text":"late t1 tail"}`)
	insertEvent(legacyDB, "done-then-updated", "t2", "message", `{"kind":"message","role":"assistant","text":"Updated answer"}`)
	insertEvent(legacyDB, "done-then-updated", "t2", "turn", `{"kind":"turn","status":"completed"}`)

	// 3. Existing completed session gets interrupted -> stale result must disappear.
	insertEvent(legacyDB, "done-then-interrupted", "t2", "turn", `{"kind":"turn","status":"started"}`)
	insertEvent(legacyDB, "done-then-interrupted", "t2", "message", `{"kind":"message","role":"assistant","text":"Partial before cancel"}`)
	insertEvent(legacyDB, "done-then-interrupted", "t2", "turn", `{"kind":"turn","status":"interrupted"}`)

	// 4. Existing completed session fails on next turn -> result becomes failed.
	insertEvent(legacyDB, "done-then-failed", "t2", "turn", `{"kind":"turn","status":"started"}`)
	insertEvent(legacyDB, "done-then-failed", "t2", "turn", `{"kind":"turn","status":"failed","errorMessage":"legacy crash"}`)

	// 5. Existing completed session receives only non-changing root result events.
	insertEvent(legacyDB, "done-then-noop-tail", "t1", "message", `{"kind":"message","role":"assistant","text":"ignored after close"}`)
	noopTailSeq := insertEvent(legacyDB, "done-then-noop-tail", "t-notsent", "turn", `{"kind":"turn","deliveryAttemptId":"att-1","deliveryState":"not_sent"}`)

	// 6. Brand new session created while rolled back (no projection row at all).
	insertSession(legacyDB, "created-by-legacy", "created-by-legacy", "idle")
	insertEvent(legacyDB, "created-by-legacy", "leg-t1", "turn", `{"kind":"turn","status":"started"}`)
	insertEvent(legacyDB, "created-by-legacy", "leg-t1", "message", `{"kind":"message","role":"assistant","text":"Created on old version"}`)
	insertEvent(legacyDB, "created-by-legacy", "leg-t1", "turn", `{"kind":"turn","status":"completed"}`)

	// 7. Untouched session receives only a non-result session metadata event.
	insertEvent(legacyDB, "untouched", "", "session", `{"kind":"session","action":"updated"}`)

	totalEventsBeforeReupgrade := seq

	// Verify before Open that only the sessions with missing projections or newer root result
	// events are selected, excluding "untouched".
	beforeSync, err := db.New(legacyDB).ListSessionsNeedingResultProjectionSync(ctx)
	if err != nil {
		_ = legacyDB.Close()
		t.Fatal(err)
	}
	wantDirty := []string{
		"created-by-legacy",
		"done-then-failed",
		"done-then-interrupted",
		"done-then-noop-tail",
		"done-then-updated",
		"empty-then-turn",
	}
	if !reflect.DeepEqual(beforeSync, wantDirty) {
		_ = legacyDB.Close()
		t.Fatalf("dirty sessions before re-upgrade = %v, want %v", beforeSync, wantDirty)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatal(err)
	}

	// Re-upgrade must catch up all dirty sessions without appending history rows.
	wantResults := map[string]*domain.SessionResultPreview{
		"empty-then-turn":       {TurnID: "t1", Status: domain.SessionResultStatusCompleted, Text: "New answer in empty session"},
		"done-then-updated":     {TurnID: "t2", Status: domain.SessionResultStatusCompleted, Text: "Updated answer"},
		"done-then-interrupted": nil,
		"done-then-failed":      {TurnID: "t2", Status: domain.SessionResultStatusFailed, Text: "legacy crash"},
		"done-then-noop-tail":   {TurnID: "t1", Status: domain.SessionResultStatusCompleted, Text: "Keep me"},
		"created-by-legacy":     {TurnID: "leg-t1", Status: domain.SessionResultStatusCompleted, Text: "Created on old version"},
		"untouched":             {TurnID: "u-t1", Status: domain.SessionResultStatusCompleted, Text: "Untouched"},
	}

	verifyStore := func(st *Store, stage string) {
		t.Helper()

		var eventCount int64
		if err := st.readers.QueryRowContext(ctx, "SELECT COUNT(*) FROM stream_events").Scan(&eventCount); err != nil {
			t.Fatalf("%s: count stream_events: %v", stage, err)
		}
		if eventCount != totalEventsBeforeReupgrade {
			t.Fatalf("%s: stream_events count = %d, want %d", stage, eventCount, totalEventsBeforeReupgrade)
		}

		pending, err := db.New(st.readers).ListSessionsNeedingResultProjectionSync(ctx)
		if err != nil {
			t.Fatalf("%s: list pending sync: %v", stage, err)
		}
		if len(pending) != 0 {
			t.Fatalf("%s: pending sync after open = %v, want empty", stage, pending)
		}

		noopRow, err := db.New(st.readers).GetSessionResultProjection(ctx, "done-then-noop-tail")
		if err != nil {
			t.Fatalf("%s: get done-then-noop-tail projection: %v", stage, err)
		}
		if noopRow.LastProcessedSeq != noopTailSeq {
			t.Fatalf("%s: done-then-noop-tail last_processed_seq = %d, want %d", stage, noopRow.LastProcessedSeq, noopTailSeq)
		}

		for sid, want := range wantResults {
			sum, err := st.GetShellSession(ctx, "reupgrade-node", sid)
			if err != nil {
				t.Fatalf("%s: get shell session %q: %v", stage, sid, err)
			}
			if !reflect.DeepEqual(sum.Result, want) {
				t.Fatalf("%s: session %q result = %+v, want %+v", stage, sid, sum.Result, want)
			}

			persisted, err := db.New(st.readers).GetSessionResultProjection(ctx, sid)
			if err != nil {
				t.Fatalf("%s: get projection %q: %v", stage, sid, err)
			}
			var rebuilt resultProjection
			if err := st.withReaderTx(ctx, func(q *db.Queries) error {
				var err error
				rebuilt, err = advanceSessionResultProjectionTx(ctx, q, sid, resultProjection{}, 3)
				return err
			}); err != nil {
				t.Fatalf("%s: rebuild %q: %v", stage, sid, err)
			}
			rebuilt.SessionID = sid
			if db.SessionResultProjection(rebuilt) != persisted {
				t.Fatalf("%s: session %q persisted %+v != full rebuild %+v", stage, sid, persisted, rebuilt)
			}
		}
	}

	reupgraded, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	verifyStore(reupgraded, "reupgrade")
	if err := reupgraded.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening a second time must preserve all results and perform no cyclic re-reads.
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	verifyStore(reopened, "reopen")
}

func TestResultProjectionLiveCursorOptimizationAndIndexPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "live-cursor.sqlite")

	st, err := Open(ctx, path, WithNodeID("cursor-node"))
	if err != nil {
		t.Fatal(err)
	}

	// Verify the sync query uses idx_stream_events_stream_seq rather than scanning stream_events.
	rows, err := st.readers.QueryContext(ctx, `EXPLAIN QUERY PLAN
		SELECT s.id
		FROM sessions s
		LEFT JOIN session_result_projections rp ON rp.session_id = s.id
		WHERE s.deleted_at IS NULL
		  AND (
			  rp.session_id IS NULL
			  OR EXISTS (
				  SELECT 1
				  FROM stream_events se
				  WHERE se.stream_id = s.id || ':root'
					AND se.seq > rp.last_processed_seq
					AND se.kind IN ('message', 'thinking', 'tool_call', 'turn')
			  )
		  )
		ORDER BY s.created_at ASC, s.id ASC`)
	if err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	var planLines []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			_ = rows.Close()
			_ = st.Close()
			t.Fatal(err)
		}
		planLines = append(planLines, detail)
	}
	if err := rows.Close(); err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	planText := strings.Join(planLines, "\n")
	if !strings.Contains(planText, "idx_stream_events_stream_seq") {
		_ = st.Close()
		t.Fatalf("expected sync query to use idx_stream_events_stream_seq, got plan:\n%s", planText)
	}

	mustJSON := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	appendRoot := func(sessionID, turnID string, kind domain.StreamEventKind, payload any) int64 {
		t.Helper()
		evs, err := st.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
			StreamID: "root", TurnID: turnID, Kind: kind, PayloadJSON: mustJSON(payload),
		}})
		if err != nil {
			t.Fatal(err)
		}
		return evs[0].Seq
	}

	const sid = "s-cursor"
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{SessionID: sid, Harness: "pi", Title: "Cursor"}); err != nil {
		_ = st.Close()
		t.Fatal(err)
	}

	// Fill draft past maxResultDraftRunes so subsequent delta tokens do not mutate projection state.
	appendRoot(sid, "t1", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted})
	appendRoot(sid, "t1", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: strings.Repeat("a", maxResultDraftRunes+10),
	})
	rowAfterTruncate, err := db.New(st.readers).GetSessionResultProjection(ctx, sid)
	if err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	if rowAfterTruncate.DraftTruncated == 0 {
		_ = st.Close()
		t.Fatalf("expected DraftTruncated=1, got %+v", rowAfterTruncate)
	}

	// Extra delta tokens on an already-truncated draft must not rewrite the projection row.
	extraDeltaSeq := appendRoot(sid, "t1", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "ignored tail",
	})
	rowAfterExtraDelta, err := db.New(st.readers).GetSessionResultProjection(ctx, sid)
	if err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	if rowAfterExtraDelta.LastProcessedSeq != rowAfterTruncate.LastProcessedSeq || extraDeltaSeq <= rowAfterTruncate.LastProcessedSeq {
		_ = st.Close()
		t.Fatalf("expected no-op delta to skip cursor write: before=%d after=%d deltaSeq=%d",
			rowAfterTruncate.LastProcessedSeq, rowAfterExtraDelta.LastProcessedSeq, extraDeltaSeq)
	}

	// Completing the turn advances the cursor atomically with the finalized result.
	completedSeq := appendRoot(sid, "t1", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	rowAfterComplete, err := db.New(st.readers).GetSessionResultProjection(ctx, sid)
	if err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	if rowAfterComplete.LastProcessedSeq != completedSeq {
		_ = st.Close()
		t.Fatalf("after turn completed last_processed_seq = %d, want %d", rowAfterComplete.LastProcessedSeq, completedSeq)
	}

	// Append a trailing no-op event after completion (late event for closed turn),
	// then close and reopen twice to verify cursor advances once and does not loop.
	trailingSeq := appendRoot(sid, "t1", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "late after close",
	})
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	reopened1, err := Open(ctx, path, WithNodeID("cursor-node"))
	if err != nil {
		t.Fatal(err)
	}
	rowAfterReopen, err := db.New(reopened1.readers).GetSessionResultProjection(ctx, sid)
	if err != nil {
		_ = reopened1.Close()
		t.Fatal(err)
	}
	if rowAfterReopen.LastProcessedSeq != trailingSeq {
		_ = reopened1.Close()
		t.Fatalf("after first reopen last_processed_seq = %d, want %d", rowAfterReopen.LastProcessedSeq, trailingSeq)
	}
	if rowAfterReopen.ResultTurnID != rowAfterComplete.ResultTurnID ||
		rowAfterReopen.ResultStatus != rowAfterComplete.ResultStatus ||
		rowAfterReopen.ResultText != rowAfterComplete.ResultText {
		_ = reopened1.Close()
		t.Fatalf("reopen altered finalized result: got %+v, want %+v", rowAfterReopen, rowAfterComplete)
	}
	pending, err := db.New(reopened1.readers).ListSessionsNeedingResultProjectionSync(ctx)
	if err != nil {
		_ = reopened1.Close()
		t.Fatal(err)
	}
	if len(pending) != 0 {
		_ = reopened1.Close()
		t.Fatalf("pending sync after first reopen = %v, want empty", pending)
	}
	if err := reopened1.Close(); err != nil {
		t.Fatal(err)
	}

	reopened2, err := Open(ctx, path, WithNodeID("cursor-node"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened2.Close() })
	pending2, err := db.New(reopened2.readers).ListSessionsNeedingResultProjectionSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending2) != 0 {
		t.Fatalf("pending sync after second reopen = %v, want empty", pending2)
	}
}
