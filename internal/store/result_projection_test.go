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
	"unicode/utf8"

	"github.com/pressly/goose/v3"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
	"github.com/kaktusss123/zavod-next/migrations"
)

func TestShellSummaryResultProjection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t, WithNodeID("result-node"))

	mustJSON := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	appendRoot := func(sessionID, turnID string, kind domain.StreamEventKind, payload any) {
		t.Helper()
		if _, err := st.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
			StreamID: "root", TurnID: turnID, Kind: kind, PayloadJSON: mustJSON(payload),
		}}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{SessionID: "s-res", Harness: "pi", Title: "Results"}); err != nil {
		t.Fatal(err)
	}

	// 1. Empty idle session has no result.
	sum, err := st.GetShellSession(ctx, "result-node", "s-res")
	if err != nil || sum.Result != nil {
		t.Fatalf("empty idle session result = %+v, err=%v", sum.Result, err)
	}

	// 2. Intermediate assistant message before tool_call is not mistaken for final answer;
	// deltas + final full text do not duplicate.
	appendRoot("s-res", "t1", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted})
	appendRoot("s-res", "t1", domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Let me check..."})
	appendRoot("s-res", "t1", domain.StreamEventKindToolCall, domain.ToolCallEventPayload{Kind: domain.StreamEventKindToolCall, ToolCallID: "tc1", Name: "bash", Status: domain.ToolCallStatusCompleted})
	appendRoot("s-res", "t1", domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "Final "})
	appendRoot("s-res", "t1", domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "answer"})
	appendRoot("s-res", "t1", domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: false, Text: "Final answer"})
	appendRoot("s-res", "t1", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})

	sum, err = st.GetShellSession(ctx, "result-node", "s-res")
	if err != nil {
		t.Fatal(err)
	}
	wantT1 := &domain.SessionResultPreview{TurnID: "t1", Status: domain.SessionResultStatusCompleted, Text: "Final answer"}
	if !reflect.DeepEqual(sum.Result, wantT1) {
		t.Fatalf("after t1: got %+v, want %+v", sum.Result, wantT1)
	}

	// 3. Subagent stream completion does not overwrite root result.
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID: "sub-1", SessionID: "s-res", Role: domain.StreamRoleSubagent, ParentStreamID: "root",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendEvents(ctx, "s-res", []domain.NewStreamEvent{
		{StreamID: "sub-1", TurnID: "sub-t1", Kind: domain.StreamEventKindMessage, PayloadJSON: mustJSON(domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "subagent reply"})},
		{StreamID: "sub-1", TurnID: "sub-t1", Kind: domain.StreamEventKindTurn, PayloadJSON: mustJSON(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})},
	}); err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "result-node", "s-res")
	if err != nil || !reflect.DeepEqual(sum.Result, wantT1) {
		t.Fatalf("after subagent: got %+v, want %+v (err=%v)", sum.Result, wantT1, err)
	}

	// 4. Pre-write not_sent delivery receipt does not fake failure or wipe prior result.
	notSentLease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		AttemptID: "att-notsent", SessionID: "s-res", TurnID: "t-notsent", Mode: domain.InputModeSend, Text: "nope",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishDelivery(ctx, notSentLease.Attempt.AttemptID, domain.DeliveryStateNotSent, "payload_too_large"); err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "result-node", "s-res")
	if err != nil || !reflect.DeepEqual(sum.Result, wantT1) {
		t.Fatalf("after not_sent: got %+v, want %+v (err=%v)", sum.Result, wantT1, err)
	}

	// 5. Active running status hides stale result even before next turn events arrive.
	if _, _, err := st.UpdateSessionRuntime(ctx, "s-res", domain.SessionStatusRunning, nil); err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "result-node", "s-res")
	if err != nil || sum.Result != nil {
		t.Fatalf("while running: got %+v, want nil (err=%v)", sum.Result, err)
	}

	// 6. New turn t2 starts, late tail of t1 is ignored, then t2 completes with only intermediate text -> empty text.
	appendRoot("s-res", "t2", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted})
	appendRoot("s-res", "t1", domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "late tail from t1"})
	appendRoot("s-res", "t1", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusFailed, ErrorMessage: "late failure from t1"})
	appendRoot("s-res", "t2", domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Thinking out loud"})
	appendRoot("s-res", "t2", domain.StreamEventKindThinking, domain.ThinkingEventPayload{Kind: domain.StreamEventKindThinking, Text: "internal"})
	appendRoot("s-res", "t2", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	if _, _, err := st.UpdateSessionRuntime(ctx, "s-res", domain.SessionStatusIdle, nil); err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "result-node", "s-res")
	if err != nil {
		t.Fatal(err)
	}
	wantT2 := &domain.SessionResultPreview{TurnID: "t2", Status: domain.SessionResultStatusCompleted, Text: ""}
	if !reflect.DeepEqual(sum.Result, wantT2) {
		t.Fatalf("after t2 without post-thinking text: got %+v, want %+v", sum.Result, wantT2)
	}

	// 7. Interrupted turn clears prior result.
	appendRoot("s-res", "t3", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted})
	appendRoot("s-res", "t3", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusInterrupted})
	sum, err = st.GetShellSession(ctx, "result-node", "s-res")
	if err != nil || sum.Result != nil {
		t.Fatalf("after interrupted t3: got %+v, want nil (err=%v)", sum.Result, err)
	}

	// 8. Failed turn uses errorMessage (or errorCode fallback) and truncates safely by Unicode runes.
	longCyrillic := strings.Repeat("Ошибка сборки 🚀 ", 40)
	appendRoot("s-res", "t4", domain.StreamEventKindTurn, domain.TurnEventPayload{
		Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusFailed, ErrorCode: "boom", ErrorMessage: longCyrillic,
	})
	sum, err = st.GetShellSession(ctx, "result-node", "s-res")
	if err != nil || sum.Result == nil {
		t.Fatalf("after failed t4: got %+v, err=%v", sum.Result, err)
	}
	if sum.Result.TurnID != "t4" || sum.Result.Status != domain.SessionResultStatusFailed {
		t.Fatalf("failed t4 metadata = %+v", sum.Result)
	}
	if !utf8.ValidString(sum.Result.Text) || utf8.RuneCountInString(sum.Result.Text) > maxResultPreviewRunes || !strings.HasSuffix(sum.Result.Text, "…") {
		t.Fatalf("failed t4 preview not safely truncated: runes=%d text=%q", utf8.RuneCountInString(sum.Result.Text), sum.Result.Text)
	}

	// 9. Huge delta stream stays bounded and matches snapshot.
	appendRoot("s-res", "t5", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted})
	for range 50 {
		appendRoot("s-res", "t5", domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "строка-данных-🎉-",
		})
	}
	appendRoot("s-res", "t5", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	sum, err = st.GetShellSession(ctx, "result-node", "s-res")
	if err != nil || sum.Result == nil {
		t.Fatalf("after huge delta t5: got %+v, err=%v", sum.Result, err)
	}
	if sum.Result.TurnID != "t5" || sum.Result.Status != domain.SessionResultStatusCompleted ||
		!utf8.ValidString(sum.Result.Text) || utf8.RuneCountInString(sum.Result.Text) > maxResultPreviewRunes ||
		!strings.HasSuffix(sum.Result.Text, "…") {
		t.Fatalf("huge delta t5 preview = %+v", sum.Result)
	}

	// 10. Late delivered receipt for the same active turn must not discard already received assistant text.
	sameTurnLease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		AttemptID: "att-late-same", SessionID: "s-res", TurnID: "t6", Mode: domain.InputModeSend, Text: "quick question",
	})
	if err != nil {
		t.Fatal(err)
	}
	appendRoot("s-res", "t6", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted})
	appendRoot("s-res", "t6", domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Real answer before receipt"})
	if _, err := st.FinishDelivery(ctx, sameTurnLease.Attempt.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	appendRoot("s-res", "t6", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})

	sum, err = st.GetShellSession(ctx, "result-node", "s-res")
	if err != nil {
		t.Fatal(err)
	}
	wantT6 := &domain.SessionResultPreview{TurnID: "t6", Status: domain.SessionResultStatusCompleted, Text: "Real answer before receipt"}
	if !reflect.DeepEqual(sum.Result, wantT6) {
		t.Fatalf("after late same-turn receipt: got %+v, want %+v", sum.Result, wantT6)
	}

	snap, err := st.ListShellSnapshot(ctx)
	if err != nil || len(snap.Items) != 1 || !reflect.DeepEqual(snap.Items[0], sum) {
		t.Fatalf("snapshot mismatch: snap=%+v sum=%+v err=%v", snap.Items, sum, err)
	}
}

func TestResultProjectionRebuildParityAcrossPagesAndReceipts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t, WithNodeID("parity-node"))

	mustJSON := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	appendRoot := func(sessionID, turnID string, kind domain.StreamEventKind, payload any) {
		t.Helper()
		if _, err := st.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
			StreamID: "root", TurnID: turnID, Kind: kind, PayloadJSON: mustJSON(payload),
		}}); err != nil {
			t.Fatal(err)
		}
	}

	const sid = "s-parity"
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{SessionID: sid, Harness: "codex", Title: "Parity"}); err != nil {
		t.Fatal(err)
	}

	// Case 1: Intake uses a local turnId while native events arrive under a different turnId
	// before FinishDelivery commits the delivered receipt. Because the intake message row
	// already exists at an earlier seq, HasEarlierRootTurnEvent ignores the late receipt
	// identically in both live ingestion and paged rebuild.
	intake1, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		AttemptID: "att-1", SessionID: sid, TurnID: "intake-t1", Mode: domain.InputModeSend, Text: "prompt 1",
	})
	if err != nil {
		t.Fatal(err)
	}
	appendRoot(sid, "native-t1", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted})
	appendRoot(sid, "native-t1", domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "First native answer"})
	if _, err := st.FinishDelivery(ctx, intake1.Attempt.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	appendRoot(sid, "native-t1", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})

	// Case 2: Delivered receipt arrives before a different native turnId, followed by enough
	// heavy tool_call/thinking events and late out-of-order events to cross multiple pages
	// even at defaultResultRebuildPageSize.
	intake2, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		AttemptID: "att-2", SessionID: sid, TurnID: "intake-t2", Mode: domain.InputModeSend, Text: "prompt 2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishDelivery(ctx, intake2.Attempt.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	appendRoot(sid, "native-t2", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted})

	heavyBlob := strings.Repeat("x", 4096)
	for i := range defaultResultRebuildPageSize + 20 {
		if i%2 == 0 {
			appendRoot(sid, "native-t2", domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: fmt.Sprintf("tc-%d", i),
				Name: "bash", Status: domain.ToolCallStatusCompleted, Output: heavyBlob,
			})
		} else {
			appendRoot(sid, "native-t2", domain.StreamEventKindThinking, domain.ThinkingEventPayload{
				Kind: domain.StreamEventKindThinking, Text: heavyBlob,
			})
		}
	}
	// Late events from earlier turns must be ignored identically before and after rebuild.
	appendRoot(sid, "native-t1", domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "stale tail"})
	appendRoot(sid, "intake-t2", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusFailed, ErrorMessage: "late intake failure"})

	// Case 3: Same-turn late delivered receipt while streaming final answer must keep the answer.
	intake3, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		AttemptID: "att-3", SessionID: sid, TurnID: "native-t2", Mode: domain.InputModeSteer, Text: "clarify",
	})
	if err != nil {
		t.Fatal(err)
	}
	appendRoot(sid, "native-t2", domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "Final "})
	if _, err := st.FinishDelivery(ctx, intake3.Attempt.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	appendRoot(sid, "native-t2", domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "multi-page answer"})
	appendRoot(sid, "native-t2", domain.StreamEventKindTurn, domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})

	liveRow, err := db.New(st.readers).GetSessionResultProjection(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	liveSummary, err := st.GetShellSession(ctx, "parity-node", sid)
	if err != nil {
		t.Fatal(err)
	}
	wantResult := &domain.SessionResultPreview{
		TurnID: "native-t2",
		Status: domain.SessionResultStatusCompleted,
		Text:   "Final multi-page answer",
	}
	if !reflect.DeepEqual(liveSummary.Result, wantResult) {
		t.Fatalf("live result = %+v, want %+v", liveSummary.Result, wantResult)
	}

	// Verify small-page rebuild matches live persisted projection state field-for-field.
	var smallPageState resultProjection
	if err := st.withReaderTx(ctx, func(q *db.Queries) error {
		var err error
		smallPageState, err = rebuildSessionResultProjectionTx(ctx, q, sid, 3)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	smallPageState.SessionID = sid
	if db.SessionResultProjection(smallPageState) != liveRow {
		t.Fatalf("small-page rebuild = %+v, want live row %+v", smallPageState, liveRow)
	}

	// Delete projection row and run full backfillSessionResults (multi-page at default page size).
	if _, err := st.writer.ExecContext(ctx, "DELETE FROM session_result_projections WHERE session_id = ?", sid); err != nil {
		t.Fatal(err)
	}
	if err := st.backfillSessionResults(ctx); err != nil {
		t.Fatal(err)
	}
	rebuiltRow, err := db.New(st.readers).GetSessionResultProjection(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if rebuiltRow != liveRow {
		t.Fatalf("backfill rebuilt row = %+v, want live row %+v", rebuiltRow, liveRow)
	}
	rebuiltSummary, err := st.GetShellSession(ctx, "parity-node", sid)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rebuiltSummary.Result, liveSummary.Result) {
		t.Fatalf("backfill summary result = %+v, want %+v", rebuiltSummary.Result, liveSummary.Result)
	}
}

func TestShellSummaryMigrationUpgradeAndDowngrade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "upgrade-summary.sqlite")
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
	if _, err := provider.UpTo(ctx, 6); err != nil {
		_ = writer.Close()
		t.Fatal(err)
	}

	now := "2026-12-05T12:00:00Z"
	seedExec := func(query string, args ...any) {
		t.Helper()
		if _, err := writer.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("seed %q: %v", query, err)
		}
	}
	seedExec(`INSERT INTO node_meta (id, node_id, node_epoch, last_seq, created_at) VALUES (1, 'old-node', 'old-epoch', 10, ?)`, now)

	// Completed Pi session with deltas + final full text, plus an empty idle session and a failed session.
	for _, s := range []struct {
		id, title, harness, status string
	}{
		{"pi-done", "Pi Completed", "pi", "idle"},
		{"empty-idle", "Empty Session", "pi", "idle"},
		{"failed-turn", "Failed Turn", "codex", "error"},
		{"interrupted-after-done", "Interrupted After Done", "pi", "interrupted"},
	} {
		seedExec(`INSERT INTO sessions (id, title, harness, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
			s.id, s.title, s.harness, s.status, now, now)
		seedExec(`INSERT INTO streams (id, session_id, role, title, harness, status, started_at) VALUES (?, ?, 'root', ?, ?, 'running', ?)`,
			s.id+":root", s.id, s.title, s.harness, now)
	}

	seq := int64(0)
	seedEvent := func(sessionID, turnID, kind, payload string) {
		seq++
		seedExec(`INSERT INTO stream_events (seq, session_id, stream_id, turn_id, kind, payload_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			seq, sessionID, sessionID+":root", turnID, kind, payload, now)
	}

	// pi-done: intermediate -> tool_call -> deltas -> final full message -> turn completed.
	seedEvent("pi-done", "pi-t1", "turn", `{"kind":"turn","status":"started"}`)
	seedEvent("pi-done", "pi-t1", "message", `{"kind":"message","role":"assistant","text":"Checking repo"}`)
	seedEvent("pi-done", "pi-t1", "tool_call", `{"kind":"tool_call","toolCallId":"tc1","name":"read","status":"completed"}`)
	seedEvent("pi-done", "pi-t1", "message", `{"kind":"message","role":"assistant","delta":true,"text":"Готово: "}`)
	seedEvent("pi-done", "pi-t1", "message", `{"kind":"message","role":"assistant","delta":true,"text":"всё исправлено."}`)
	seedEvent("pi-done", "pi-t1", "message", `{"kind":"message","role":"assistant","delta":false,"text":"Готово: всё исправлено."}`)
	seedEvent("pi-done", "pi-t1", "turn", `{"kind":"turn","status":"completed"}`)

	// empty-idle: only session updated event (no turns).
	seedEvent("empty-idle", "", "session", `{"kind":"session","action":"updated"}`)

	// failed-turn: native failure with errorCode fallback.
	seedEvent("failed-turn", "f-t1", "turn", `{"kind":"turn","status":"started"}`)
	seedEvent("failed-turn", "f-t1", "turn", `{"kind":"turn","status":"failed","errorCode":"process_exited"}`)

	// interrupted-after-done: t1 completed, then t2 interrupted -> must not resurface t1.
	seedEvent("interrupted-after-done", "i-t1", "message", `{"kind":"message","role":"assistant","text":"Old result"}`)
	seedEvent("interrupted-after-done", "i-t1", "turn", `{"kind":"turn","status":"completed"}`)
	seedEvent("interrupted-after-done", "i-t2", "turn", `{"kind":"turn","status":"started"}`)
	seedEvent("interrupted-after-done", "i-t2", "turn", `{"kind":"turn","status":"interrupted"}`)

	totalBefore := seq
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}

	// Verify history count is untouched.
	var totalAfter int64
	if err := upgraded.readers.QueryRowContext(ctx, "SELECT COUNT(*) FROM stream_events").Scan(&totalAfter); err != nil {
		_ = upgraded.Close()
		t.Fatal(err)
	}
	if totalAfter != totalBefore {
		_ = upgraded.Close()
		t.Fatalf("migration altered stream_events count: got %d, want %d", totalAfter, totalBefore)
	}

	piSum, err := upgraded.GetShellSession(ctx, "old-node", "pi-done")
	if err != nil {
		_ = upgraded.Close()
		t.Fatal(err)
	}
	wantPi := &domain.SessionResultPreview{TurnID: "pi-t1", Status: domain.SessionResultStatusCompleted, Text: "Готово: всё исправлено."}
	if !reflect.DeepEqual(piSum.Result, wantPi) {
		_ = upgraded.Close()
		t.Fatalf("upgraded pi-done result = %+v, want %+v", piSum.Result, wantPi)
	}

	emptySum, err := upgraded.GetShellSession(ctx, "old-node", "empty-idle")
	if err != nil {
		_ = upgraded.Close()
		t.Fatal(err)
	}
	if emptySum.Result != nil {
		_ = upgraded.Close()
		t.Fatalf("upgraded empty-idle must not have result, got %+v", emptySum.Result)
	}
	if emptySum.ProjectCount == nil || *emptySum.ProjectCount != 0 {
		_ = upgraded.Close()
		t.Fatalf("upgraded empty-idle projectCount = %v, want explicit 0", emptySum.ProjectCount)
	}

	failedSum, err := upgraded.GetShellSession(ctx, "old-node", "failed-turn")
	if err != nil {
		_ = upgraded.Close()
		t.Fatal(err)
	}
	wantFailed := &domain.SessionResultPreview{TurnID: "f-t1", Status: domain.SessionResultStatusFailed, Text: "process_exited"}
	if !reflect.DeepEqual(failedSum.Result, wantFailed) {
		_ = upgraded.Close()
		t.Fatalf("upgraded failed-turn result = %+v, want %+v", failedSum.Result, wantFailed)
	}

	intSum, err := upgraded.GetShellSession(ctx, "old-node", "interrupted-after-done")
	if err != nil {
		_ = upgraded.Close()
		t.Fatal(err)
	}
	if intSum.Result != nil {
		_ = upgraded.Close()
		t.Fatalf("upgraded interrupted-after-done must have nil result, got %+v", intSum.Result)
	}

	// Verify DownTo(6) and re-upgrade round-trip cleanly.
	providerUp, err := goose.NewProvider(goose.DialectSQLite3, upgraded.writer, migrations.FS)
	if err != nil {
		_ = upgraded.Close()
		t.Fatal(err)
	}
	if _, err := providerUp.DownTo(ctx, 6); err != nil {
		_ = upgraded.Close()
		t.Fatal(err)
	}
	if err := upgraded.Close(); err != nil {
		t.Fatal(err)
	}

	reUpgraded, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reUpgraded.Close() })
	piAfterRoundTrip, err := reUpgraded.GetShellSession(ctx, "old-node", "pi-done")
	if err != nil || !reflect.DeepEqual(piAfterRoundTrip.Result, wantPi) {
		t.Fatalf("after down/up round-trip pi-done result = %+v (err=%v), want %+v", piAfterRoundTrip.Result, err, wantPi)
	}
}
