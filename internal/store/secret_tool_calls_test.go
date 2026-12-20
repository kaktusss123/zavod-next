package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSecretToolCallDurableMarkAndCursorForcedBaseline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "durable-secret.sqlite")
	const (
		sessionID = "sess-durable-secret"
		sentinel  = "SYNTHETIC_DURABLE_SECRET_112233"
	)

	s, err := Open(ctx, path, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Durable Secret", Harness: "agy",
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

	safeRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-late", Name: "tool", Category: domain.ToolCallCategoryOther, Status: domain.ToolCallStatusFailed,
	})
	committed, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: safeRaw, SecretToolCallID: "tc-late",
	}})
	if err != nil || len(committed) != 1 || !committed[0].SecretMarkRecorded {
		t.Fatalf("AppendEvents(secret mark) = (%+v, %v), want 1 newly marked event", committed, err)
	}
	freshSeq := committed[0].Seq

	// BeginDialogAnswer rejects marked tool call dialog while neighbor stays answerable.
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

	// CancelDialog emits redacted payload instead of republishing sentinel.
	cancelEv, err := s.CancelDialog(ctx, "dlg-late")
	if err != nil || strings.Contains(string(cancelEv.PayloadJSON), sentinel) || !strings.Contains(string(cancelEv.PayloadJSON), `"isSecret":true`) {
		t.Fatalf("CancelDialog leaked or failed: ev=%s err=%v", cancelEv.PayloadJSON, err)
	}

	// Snapshot redacts pre-mark events and dialogs.
	snap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range snap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked in snapshot event seq=%d: %s", ev.Seq, ev.PayloadJSON)
		}
	}
	for _, d := range snap.Dialogs {
		if strings.Contains(string(d.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked in snapshot dialog %s: %s", d.RequestID, d.PayloadJSON)
		}
	}

	// Cursor before mark forces baseline; cursor at or after mark replays normally.
	if _, hasMore, err := s.ReadEventsAfter(ctx, sessionID, openEv.Seq, 100); err != nil || !hasMore {
		t.Fatalf("ReadEventsAfter(old cursor) = (hasMore=%v, err=%v), want (true, nil)", hasMore, err)
	}
	var gotBaseSeq int64 = -1
	if err := s.ReadSessionHistory(ctx, sessionID, "epoch-1", openEv.Seq, domain.SessionHistoryOpts{}, func(page domain.SessionHistoryPage) error {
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
		t.Fatalf("ReadSessionHistory(old cursor) BaseSeq = %d, want 0", gotBaseSeq)
	}
	if _, hasMore, err := s.ReadEventsAfter(ctx, sessionID, freshSeq, 100); err != nil || hasMore {
		t.Fatalf("ReadEventsAfter(fresh cursor) = (hasMore=%v, err=%v), want (false, nil)", hasMore, err)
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

	// Turn 1 spawns agy-child-sec; Turn 2 spawns agy-child-ok with the SAME local toolCallId "tc-sub".
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: subToolRaw("tc-sub", "Run "+sentinel, "agy-child-sec")},
		{StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall, PayloadJSON: subToolRaw("tc-sub", "Safe neighbor", "agy-child-ok")},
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

	// Late lifecycle event on agy-child-sec (turn completion) emits sanitized live title.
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

	// Verify both ReadSessionSnapshot and ReadSessionHistory sanitize agy-child-sec while preserving agy-child-ok.
	checkStreams := func(where string, streams []domain.Stream) {
		t.Helper()
		seen := map[string]string{}
		for _, st := range streams {
			if strings.Contains(st.Title, sentinel) {
				t.Fatalf("%s leaked sentinel in stream %s title: %q", where, st.ID, st.Title)
			}
			seen[st.ID] = st.Title
		}
		if seen["agy-child-sec"] != secretSubagentTitle {
			t.Fatalf("%s unexpected hidden stream title: %q", where, seen["agy-child-sec"])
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
	if err := s.ReadSessionHistory(ctx, sessionID, "", 0, domain.SessionHistoryOpts{}, func(page domain.SessionHistoryPage) error {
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
