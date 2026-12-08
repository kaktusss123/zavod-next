package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSecretWriteBoundaryUpsertStreamBeforeAndAfterMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "write-boundary-stream.sqlite")
	const (
		sessionID = "sess-wb-stream"
		sentinel  = "SYNTH_CHILD_TITLE_WB_01"
	)

	s, err := Open(ctx, path, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Write Boundary Stream", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}

	subToolRaw := func(id, summary, childID string) json.RawMessage {
		raw, err := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: id, Name: "invoke_subagent",
			Category: domain.ToolCallCategorySubagent, Status: domain.ToolCallStatusRunning,
			Summary: summary, ChildStreamID: childID,
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	// Emit parent tool calls linking child streams before any subagent row exists in `streams`.
	// Turn 1 and Turn 2 share the exact same local toolCallId "tc-sub".
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: subToolRaw("tc-sub", "Run "+sentinel, "agy-child-secret")},
		{StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall, PayloadJSON: subToolRaw("tc-sub", "Safe neighbor", "agy-child-neighbor")},
	}); err != nil {
		t.Fatal(err)
	}

	// Exact secret mark arrives BEFORE first UpsertStream of agy-child-secret.
	markRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-sub", Name: "tool",
		Category: domain.ToolCallCategorySubagent, Status: domain.ToolCallStatusCompleted,
		ChildStreamID: "agy-child-secret",
	})
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: markRaw, SecretToolCallID: "tc-sub",
	}}); err != nil {
		t.Fatal(err)
	}

	// First UpsertStream for agy-child-secret must NOT write raw title to SQLite `streams`
	// or return it in the live lifecycle event.
	secEv, err := s.UpsertStream(ctx, domain.Stream{
		ID: "agy-child-secret", SessionID: sessionID, ParentStreamID: "root", ParentToolCallID: "tc-sub",
		Role: domain.StreamRoleSubagent, Title: "Run " + sentinel, Status: domain.StreamStatusRunning,
	})
	if err != nil || secEv == nil {
		t.Fatalf("UpsertStream(agy-child-secret) = (%+v, %v)", secEv, err)
	}
	if strings.Contains(string(secEv.PayloadJSON), sentinel) {
		t.Fatalf("returned lifecycle event leaked sentinel: %s", secEv.PayloadJSON)
	}
	var storedSecretTitle string
	if err := s.readers.QueryRowContext(ctx, `SELECT title FROM streams WHERE id = ?`, "agy-child-secret").Scan(&storedSecretTitle); err != nil {
		t.Fatal(err)
	}
	if storedSecretTitle != secretSubagentTitle || strings.Contains(storedSecretTitle, sentinel) {
		t.Fatalf("SQLite streams.title for secret child = %q, want %q", storedSecretTitle, secretSubagentTitle)
	}
	var storedEventPayload string
	if err := s.readers.QueryRowContext(ctx, `SELECT payload_json FROM stream_events WHERE seq = ?`, secEv.Seq).Scan(&storedEventPayload); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(storedEventPayload, sentinel) {
		t.Fatalf("SQLite stream_events lifecycle leaked sentinel: %s", storedEventPayload)
	}

	// Neighbor child with the SAME ParentToolCallID ("tc-sub") in Turn 2 must keep its real title.
	neighborEv, err := s.UpsertStream(ctx, domain.Stream{
		ID: "agy-child-neighbor", SessionID: sessionID, ParentStreamID: "root", ParentToolCallID: "tc-sub",
		Role: domain.StreamRoleSubagent, Title: "Safe neighbor", Status: domain.StreamStatusRunning,
	})
	if err != nil || neighborEv == nil {
		t.Fatalf("UpsertStream(agy-child-neighbor) = (%+v, %v)", neighborEv, err)
	}
	if !strings.Contains(string(neighborEv.PayloadJSON), "Safe neighbor") {
		t.Fatalf("neighbor lifecycle lost title: %s", neighborEv.PayloadJSON)
	}
	var storedNeighborTitle string
	if err := s.readers.QueryRowContext(ctx, `SELECT title FROM streams WHERE id = ?`, "agy-child-neighbor").Scan(&storedNeighborTitle); err != nil {
		t.Fatal(err)
	}
	if storedNeighborTitle != "Safe neighbor" {
		t.Fatalf("SQLite streams.title for neighbor child = %q, want %q", storedNeighborTitle, "Safe neighbor")
	}
}

func TestSecretWriteBoundaryAppendEventsSubsequentStructuralAndBatchOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "write-boundary-events.sqlite")
	const (
		sessionID = "sess-wb-events"
		sentinel  = "SYNTH_EVENT_WB_02"
	)

	s, err := Open(ctx, path, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Write Boundary Events", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertStream(ctx, domain.Stream{
		ID: "child-other", SessionID: sessionID, ParentStreamID: "root",
		Role: domain.StreamRoleSubagent, Title: "Other Stream", Status: domain.StreamStatusRunning,
	}); err != nil {
		t.Fatal(err)
	}

	toolRaw := func(id, summary, args, output string) json.RawMessage {
		raw, err := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: id, Name: "run_command",
			Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusCompleted,
			Summary: summary, RawArguments: args, Output: output,
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	// 1. Explicit mark followed by subsequent ordinary update to the same address,
	// plus same toolCallId neighbors in another turn and another stream.
	markRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-1", Name: "tool",
		Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusRunning,
	})
	markEvs, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: markRaw, SecretToolCallID: "tc-1",
	}})
	if err != nil || len(markEvs) != 1 || !markEvs[0].SecretMarkRecorded {
		t.Fatalf("first explicit mark = (%+v, %v), want SecretMarkRecorded=true", markEvs, err)
	}

	subsequentEvs, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-1", "Sum "+sentinel, `{"k":"`+sentinel+`"}`, "Out "+sentinel)},
		{StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-1", "Safe turn 2", `{"k":"ok-t2"}`, "ok-t2")},
		{StreamID: "child-other", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-1", "Safe child", `{"k":"ok-child"}`, "ok-child")},
	})
	if err != nil || len(subsequentEvs) != 3 {
		t.Fatalf("subsequent AppendEvents = (%+v, %v)", subsequentEvs, err)
	}
	if strings.Contains(string(subsequentEvs[0].PayloadJSON), sentinel) || subsequentEvs[0].SecretMarkRecorded {
		t.Fatalf("subsequent update on marked address leaked or re-invalidated: %+v", subsequentEvs[0])
	}
	if !strings.Contains(string(subsequentEvs[1].PayloadJSON), "ok-t2") {
		t.Fatalf("neighbor turn event lost details: %s", subsequentEvs[1].PayloadJSON)
	}
	if !strings.Contains(string(subsequentEvs[2].PayloadJSON), "ok-child") {
		t.Fatalf("neighbor stream event lost details: %s", subsequentEvs[2].PayloadJSON)
	}

	// 2. Structural marker discovered ONLY at Store boundary (no SecretToolCallID set).
	preEvs, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t3", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-struct", "Before mark", `{"step":1}`, "before")},
		{StreamID: "root", TurnID: "t4", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-struct", "Neighbor t4", `{"step":2}`, "keep-t4")},
	})
	if err != nil || len(preEvs) != 2 {
		t.Fatalf("pre structural AppendEvents = (%+v, %v)", preEvs, err)
	}
	cursorBefore := preEvs[1].Seq

	structEvs, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t3", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: toolRaw("tc-struct", "Struct "+sentinel, `{"isSecret":true,"secret":"`+sentinel+`"}`, "out "+sentinel),
	}})
	if err != nil || len(structEvs) != 1 {
		t.Fatalf("structural AppendEvents = (%+v, %v)", structEvs, err)
	}
	if strings.Contains(string(structEvs[0].PayloadJSON), sentinel) || !structEvs[0].SecretMarkRecorded {
		t.Fatalf("structural mark event = (%s, recorded=%v), want redacted + SecretMarkRecorded=true",
			structEvs[0].PayloadJSON, structEvs[0].SecretMarkRecorded)
	}
	var dbSecretCol string
	if err := s.readers.QueryRowContext(ctx, `SELECT secret_tool_call_id FROM stream_events WHERE seq = ?`, structEvs[0].Seq).Scan(&dbSecretCol); err != nil {
		t.Fatal(err)
	}
	if dbSecretCol != "tc-struct" {
		t.Fatalf("SQLite secret_tool_call_id = %q, want tc-struct", dbSecretCol)
	}
	// Old cursor before the structural mark must force baseline resync.
	afterEvs, hasMore, err := s.ReadEventsAfter(ctx, sessionID, cursorBefore, 100)
	if err != nil || !hasMore || len(afterEvs) != 0 {
		t.Fatalf("ReadEventsAfter(old cursor) = (%d events, hasMore=%v, err=%v), want forced baseline (0, true, nil)",
			len(afterEvs), hasMore, err)
	}

	// 3. Batch ordering: [normal, structural mark] and [explicit mark, normal] with neighbors in same batch.
	batchA, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t5", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-b1", "Pre "+sentinel, `{"a":"`+sentinel+`"}`, "pre "+sentinel)},
		{StreamID: "root", TurnID: "t5", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-b1", "Mark "+sentinel, `{"a":"ok"}`, `{"is_secret":true,"v":"`+sentinel+`"}`)},
		{StreamID: "root", TurnID: "t6", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-b1", "BatchA neighbor", `{"ok":"batchA"}`, "keep-batchA")},
	})
	if err != nil || len(batchA) != 3 {
		t.Fatalf("batchA = (%+v, %v)", batchA, err)
	}
	if strings.Contains(string(batchA[0].PayloadJSON), sentinel) || strings.Contains(string(batchA[1].PayloadJSON), sentinel) {
		t.Fatalf("batchA leaked sentinel: %s | %s", batchA[0].PayloadJSON, batchA[1].PayloadJSON)
	}
	if !batchA[1].SecretMarkRecorded {
		t.Fatal("batchA[1] must set SecretMarkRecorded=true")
	}
	if !strings.Contains(string(batchA[2].PayloadJSON), "keep-batchA") {
		t.Fatalf("batchA neighbor lost details: %s", batchA[2].PayloadJSON)
	}

	batchB, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t7", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-b2", "Mark "+sentinel, `{"x":"`+sentinel+`"}`, "x "+sentinel), SecretToolCallID: "tc-b2"},
		{StreamID: "root", TurnID: "t7", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-b2", "Follow "+sentinel, `{"y":"`+sentinel+`"}`, "y "+sentinel)},
		{StreamID: "child-other", TurnID: "t7", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-b2", "BatchB neighbor", `{"ok":"batchB"}`, "keep-batchB")},
	})
	if err != nil || len(batchB) != 3 {
		t.Fatalf("batchB = (%+v, %v)", batchB, err)
	}
	if strings.Contains(string(batchB[0].PayloadJSON), sentinel) || strings.Contains(string(batchB[1].PayloadJSON), sentinel) {
		t.Fatalf("batchB leaked sentinel: %s | %s", batchB[0].PayloadJSON, batchB[1].PayloadJSON)
	}
	if !batchB[0].SecretMarkRecorded || batchB[1].SecretMarkRecorded {
		t.Fatalf("batchB SecretMarkRecorded = (%v, %v), want (true, false)", batchB[0].SecretMarkRecorded, batchB[1].SecretMarkRecorded)
	}
	if !strings.Contains(string(batchB[2].PayloadJSON), "keep-batchB") {
		t.Fatalf("batchB neighbor lost details: %s", batchB[2].PayloadJSON)
	}

	// Direct SQLite invariant check: ZERO occurrences of sentinel across all stream_events rows!
	var leakedCount int
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM stream_events WHERE session_id = ? AND instr(payload_json, ?) > 0`, sessionID, sentinel).Scan(&leakedCount); err != nil {
		t.Fatal(err)
	}
	if leakedCount != 0 {
		t.Fatalf("SQLite stream_events contains %d rows with sentinel %q, want 0", leakedCount, sentinel)
	}
}

func TestSecretWriteBoundaryOpenDialogAndAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "write-boundary-dialogs.sqlite")
	const (
		sessionID = "sess-wb-dialogs"
		sentinel  = "SYNTH_DIALOG_WB_03"
	)

	s, err := Open(ctx, path, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Write Boundary Dialogs", Harness: "agy",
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

	// Mark (root, t1, tc-marked) first.
	markRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-marked", Name: "tool", Status: domain.ToolCallStatusRunning,
	})
	preEvs, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: markRaw, SecretToolCallID: "tc-marked",
	}})
	if err != nil {
		t.Fatal(err)
	}
	cursorBefore := preEvs[0].Seq

	// 1. OpenDialog for an ALREADY-marked address must write & return redacted dialog without re-invalidating.
	ev1, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-already-marked",
		SessionID:   sessionID,
		Kind:        "confirm",
		SchemaJSON:  permSchema("t1", "tc-marked"),
		PayloadJSON: json.RawMessage(`{"title":"Secret ` + sentinel + `","availableDecisions":["approved","cancel"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ev1.PayloadJSON), sentinel) || ev1.SecretMarkRecorded {
		t.Fatalf("already-marked OpenDialog = (%s, recorded=%v), want redacted + false", ev1.PayloadJSON, ev1.SecretMarkRecorded)
	}

	// 2. OpenDialog with direct structural secret marker on a new permission address must redact,
	// persist secret_tool_call_id, set SecretMarkRecorded=true, and force old-cursor baseline.
	ev2, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-direct-secret",
		SessionID:   sessionID,
		Kind:        "confirm",
		SchemaJSON:  permSchema("t2", "tc-dlg-direct"),
		PayloadJSON: json.RawMessage(`{"title":"Direct ` + sentinel + `","toolCall":{"isSecret":true,"secret":"` + sentinel + `"},"availableDecisions":["approved","cancel"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ev2.PayloadJSON), sentinel) || !ev2.SecretMarkRecorded {
		t.Fatalf("direct-secret OpenDialog = (%s, recorded=%v), want redacted + true", ev2.PayloadJSON, ev2.SecretMarkRecorded)
	}
	afterEvs, hasMore, err := s.ReadEventsAfter(ctx, sessionID, cursorBefore, 100)
	if err != nil || !hasMore || len(afterEvs) != 0 {
		t.Fatalf("ReadEventsAfter after direct-secret OpenDialog = (%d, %v, %v), want forced baseline", len(afterEvs), hasMore, err)
	}

	// 3. Neighbor dialog in Turn 3 with same toolCallId remains intact, and answering it with a
	// structurally secret AnswerJSON must not persist raw secret answer into dialogs.answer_json.
	ev3, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-neighbor",
		SessionID:   sessionID,
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["decision"]}`),
		PayloadJSON: json.RawMessage(`{"title":"Safe neighbor"}`),
	})
	if err != nil || !strings.Contains(string(ev3.PayloadJSON), "Safe neighbor") {
		t.Fatalf("neighbor OpenDialog = (%+v, %v)", ev3, err)
	}
	lease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-sec-ans",
		BodyHash:   "h-sec-ans",
		SessionID:  sessionID,
		RequestID:  "dlg-neighbor",
		AnswerJSON: json.RawMessage(`{"decision":"approved","meta":{"isSecret":true,"secret":"` + sentinel + `"}}`),
	})
	if err != nil {
		t.Fatalf("BeginDialogAnswer: %v", err)
	}
	if lease.Event == nil || strings.Contains(string(lease.Event.PayloadJSON), sentinel) {
		t.Fatalf("BeginDialogAnswer event leaked sentinel: %+v", lease.Event)
	}
	var answerNull sql.NullString
	if err := s.readers.QueryRowContext(ctx, `SELECT answer_json FROM dialogs WHERE request_id = ?`, "dlg-neighbor").Scan(&answerNull); err != nil {
		t.Fatal(err)
	}
	if answerNull.Valid {
		t.Fatalf("dialogs.answer_json must be NULL for secret-marked answer, got %q", answerNull.String)
	}

	// Direct SQLite check across dialogs & stream_events: ZERO sentinel bytes persisted.
	var leakedDialogs, leakedEvents int
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM dialogs WHERE session_id = ? AND (instr(payload_json, ?) > 0 OR instr(schema_json, ?) > 0 OR instr(COALESCE(answer_json, ''), ?) > 0)`, sessionID, sentinel, sentinel, sentinel).Scan(&leakedDialogs); err != nil {
		t.Fatal(err)
	}
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM stream_events WHERE session_id = ? AND instr(payload_json, ?) > 0`, sessionID, sentinel).Scan(&leakedEvents); err != nil {
		t.Fatal(err)
	}
	if leakedDialogs != 0 || leakedEvents != 0 {
		t.Fatalf("SQLite leaked sentinel: dialogs=%d stream_events=%d, want 0/0", leakedDialogs, leakedEvents)
	}
}

func TestSecretWriteBoundaryDialogAddressMismatchDoesNotMarkWrongTurn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "write-boundary-mismatch.sqlite")
	const (
		sessionID = "sess-wb-mismatch"
		sentinel  = "SYNTH_MISMATCH_DLG_08"
	)

	s, err := Open(ctx, path, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Dialog Address Mismatch", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}

	permSchema, _, err := domain.BuildPermissionDialog(
		domain.PermissionMetadata{TurnID: "t-perm", ToolCallID: "tc-shared", AnswerMode: domain.DialogAckModeWrittenToStdin},
		[]domain.PermissionDecisionOption{
			{Const: "approved", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce}},
			{Const: "cancel", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel}},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	// Seed a normal tool call in t-other with the same toolCallId "tc-shared".
	normalTool, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-shared", Name: "run_command",
		Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusCompleted,
		Summary: "Normal t-other", Output: "keep-t-other",
	})
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t-other", Kind: domain.StreamEventKindToolCall, PayloadJSON: normalTool,
	}}); err != nil {
		t.Fatal(err)
	}

	// Append a structurally marked dialog event whose event TurnID ("t-other")
	// disagrees with its permission schema turnId ("t-perm").
	// The raw dialog payload must still be redacted, but it must NOT create a
	// durable secret_tool_call_id mark under "t-other"!
	mismatchedRaw, _ := json.Marshal(domain.DialogEventPayload{
		Kind: domain.StreamEventKindDialog,
		Dialog: domain.Dialog{
			RequestID:   "dlg-mismatch",
			SessionID:   sessionID,
			StreamID:    rootStreamID(sessionID),
			Kind:        "confirm",
			SchemaJSON:  permSchema,
			PayloadJSON: json.RawMessage(`{"title":"Secret ` + sentinel + `","isSecret":true}`),
			State:       domain.DialogStatePending,
		},
	})
	evs, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t-other", Kind: domain.StreamEventKindDialog, PayloadJSON: mismatchedRaw,
	}})
	if err != nil || len(evs) != 1 {
		t.Fatalf("AppendEvents(mismatched dialog) = (%+v, %v)", evs, err)
	}
	if strings.Contains(string(evs[0].PayloadJSON), sentinel) {
		t.Fatalf("mismatched dialog event leaked sentinel: %s", evs[0].PayloadJSON)
	}
	if evs[0].SecretMarkRecorded {
		t.Fatalf("mismatched dialog must not record a durable mark on wrong turn")
	}
	var secretCol string
	if err := s.readers.QueryRowContext(ctx, `SELECT secret_tool_call_id FROM stream_events WHERE seq = ?`, evs[0].Seq).Scan(&secretCol); err != nil {
		t.Fatal(err)
	}
	if secretCol != "" {
		t.Fatalf("SQLite secret_tool_call_id = %q on mismatched turn t-other, want empty", secretCol)
	}

	// Verify normal tool call in t-other was NOT falsely redacted in snapshot.
	snap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	foundOther := false
	for _, ev := range snap.Events {
		if ev.Kind == domain.StreamEventKindToolCall && ev.TurnID == "t-other" {
			foundOther = true
			if !strings.Contains(string(ev.PayloadJSON), "keep-t-other") {
				t.Fatalf("normal tool call in t-other was falsely redacted: %s", ev.PayloadJSON)
			}
		}
	}
	if !foundOther {
		t.Fatal("missing t-other tool call in snapshot")
	}
}
