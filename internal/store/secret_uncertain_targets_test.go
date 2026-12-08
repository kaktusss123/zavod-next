package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestNarrowUncertainSecretTargetsProjectionWriteBoundaryResyncAndReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "narrow-uncertain.sqlite")
	const (
		sessionID        = "sess-narrow-uncertain"
		t1CandidateOut   = "SYNTH_T1_CANDIDATE_OUT"
		t2CandidateOut   = "SYNTH_T2_CANDIDATE_OUT"
		t1NeighborOut    = "SYNTH_T1_NEIGHBOR_SAFE"
		t2NeighborOut    = "SYNTH_T2_NEIGHBOR_SAFE"
		postReopenSecret = "SYNTH_POST_REOPEN_SECRET"
	)

	s, err := Open(ctx, dbPath, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Narrow Uncertain", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}

	// Create two subagent streams: one linked to t1/tc-shared, one linked to t1/tc-neighbor.
	if _, err := s.UpsertStream(ctx, domain.Stream{
		ID: "agy-child-shared", SessionID: sessionID, ParentStreamID: "root",
		Role: domain.StreamRoleSubagent, Title: "Shared Subagent Secret Title", Harness: "agy", Status: domain.StreamStatusRunning,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertStream(ctx, domain.Stream{
		ID: "agy-child-neighbor", SessionID: sessionID, ParentStreamID: "root",
		Role: domain.StreamRoleSubagent, Title: "Neighbor Subagent Title", Harness: "agy", Status: domain.StreamStatusRunning,
	}); err != nil {
		t.Fatal(err)
	}

	marshalTC := func(tc domain.ToolCallEventPayload) json.RawMessage {
		tc.Kind = domain.StreamEventKindToolCall
		raw, marshalErr := json.Marshal(tc)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		return raw
	}

	// Record t1 and t2 normal tool calls + neighbors.
	evs1, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{
			StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: marshalTC(domain.ToolCallEventPayload{
				ToolCallID: "tc-shared", Name: "run_command", Category: domain.ToolCallCategorySubagent,
				Status: domain.ToolCallStatusCompleted, Output: t1CandidateOut, ChildStreamID: "agy-child-shared",
			}),
		},
		{
			StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: marshalTC(domain.ToolCallEventPayload{
				ToolCallID: "tc-neighbor", Name: "run_command", Category: domain.ToolCallCategorySubagent,
				Status: domain.ToolCallStatusCompleted, Output: t1NeighborOut, ChildStreamID: "agy-child-neighbor",
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	firstT1Seq := evs1[0].Seq

	// Open permission dialogs for t1/tc-shared and t1/tc-neighbor.
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-shared-t1",
		SessionID:   sessionID,
		StreamID:    "root",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","x-zavod-permission":{"turnId":"t1","toolCallId":"tc-shared"}}`),
		PayloadJSON: json.RawMessage(`{"title":"Shared T1 Perm","secretCandidate":"` + t1CandidateOut + `"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-neighbor-t1",
		SessionID:   sessionID,
		StreamID:    "root",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","x-zavod-permission":{"turnId":"t1","toolCallId":"tc-neighbor"}}`),
		PayloadJSON: json.RawMessage(`{"title":"Neighbor T1 Perm"}`),
	}); err != nil {
		t.Fatal(err)
	}

	// Record t2 tool calls.
	evs2, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{
			StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: marshalTC(domain.ToolCallEventPayload{
				ToolCallID: "tc-shared", Name: "run_command", Status: domain.ToolCallStatusCompleted, Output: t2CandidateOut,
			}),
		},
		{
			StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: marshalTC(domain.ToolCallEventPayload{
				ToolCallID: "tc-neighbor-2", Name: "run_command", Status: domain.ToolCallStatusCompleted, Output: t2NeighborOut,
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	oldCursorSeq := evs2[len(evs2)-1].Seq

	// Record narrow uncertain mark for ONLY (root, t1, tc-shared) and (root, t2, tc-shared).
	targets := []domain.SecretToolCallAddress{
		{StreamID: "root", TurnID: "t1", ToolCallID: "tc-shared"},
		{StreamID: "root", TurnID: "t2", ToolCallID: "tc-shared"},
	}
	markEvs, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID:               "root",
		Kind:                   domain.StreamEventKindSession,
		SecretUncertainTargets: targets,
	}})
	if err != nil {
		t.Fatalf("append narrow uncertain mark: %v", err)
	}
	if len(markEvs) != 1 || !markEvs[0].SecretMarkRecorded {
		t.Fatalf("expected 1 recorded narrow uncertain marker event, got %+v", markEvs)
	}
	markerSeq := markEvs[0].Seq
	if strings.Contains(string(markEvs[0].PayloadJSON), "secretUncertainTargets") {
		t.Fatalf("returned session event leaked internal metadata: %s", markEvs[0].PayloadJSON)
	}

	// Retry with the exact same targets must be an idempotent no-op.
	retryEvs, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID:               "root",
		Kind:                   domain.StreamEventKindSession,
		SecretUncertainTargets: targets,
	}})
	if err != nil {
		t.Fatalf("retry narrow uncertain mark: %v", err)
	}
	if len(retryEvs) != 0 {
		t.Fatalf("retry multiplied uncertain marker rows: %+v", retryEvs)
	}

	// Verify raw SQLite storage: exact secret_tool_call_id is empty, secret_uncertain_after_seq >= 0
	// covers the earliest candidate seq so older binaries fail closed, and old rows are untouched.
	var (
		dbSecretCol   string
		dbUncertainAt int64
	)
	if err := s.readers.QueryRowContext(ctx,
		`SELECT secret_tool_call_id, secret_uncertain_after_seq FROM stream_events WHERE seq = ?`, markerSeq,
	).Scan(&dbSecretCol, &dbUncertainAt); err != nil {
		t.Fatal(err)
	}
	if dbSecretCol != "" {
		t.Fatalf("narrow uncertain marker wrote exact secret_tool_call_id=%q", dbSecretCol)
	}
	if dbUncertainAt < 0 || dbUncertainAt >= firstT1Seq {
		t.Fatalf("secret_uncertain_after_seq=%d must be in [0, %d) for mixed-version fail-closed safety", dbUncertainAt, firstT1Seq)
	}
	var rawOldRow string
	if err := s.readers.QueryRowContext(ctx, `SELECT payload_json FROM stream_events WHERE seq = ?`, firstT1Seq).Scan(&rawOldRow); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rawOldRow, t1CandidateOut) {
		t.Fatalf("existing SQLite row was unexpectedly mutated: %s", rawOldRow)
	}

	// Verify old cursor triggers resync (hasMore=true, BaseSeq=0), while cursor >= markerSeq does not.
	_, hasMoreOld, err := s.ReadEventsAfter(ctx, sessionID, oldCursorSeq, 10)
	if err != nil || !hasMoreOld {
		t.Fatalf("old cursor ReadEventsAfter(afterSeq=%d) hasMore=%v err=%v, want true", oldCursorSeq, hasMoreOld, err)
	}
	_, hasMoreNew, err := s.ReadEventsAfter(ctx, sessionID, markerSeq, 10)
	if err != nil || hasMoreNew {
		t.Fatalf("new cursor ReadEventsAfter(afterSeq=%d) hasMore=%v err=%v, want false", markerSeq, hasMoreNew, err)
	}
	var histHeader domain.SessionHistoryPage
	if err := s.ReadSessionHistory(ctx, sessionID, "epoch-1", oldCursorSeq, func(p domain.SessionHistoryPage) error {
		if p.Session != nil {
			histHeader = p
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if histHeader.BaseSeq != 0 {
		t.Fatalf("old cursor ReadSessionHistory BaseSeq=%d, want 0 (baseline reload)", histHeader.BaseSeq)
	}

	// Reopen Store and verify projection + write boundary survive restart.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, dbPath, WithNodeID("node-1"), WithNodeEpoch("epoch-2"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()

	// Subsequent write to an already-uncertain address must be redacted on write without creating an exact mark.
	if _, err := reopened.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: marshalTC(domain.ToolCallEventPayload{
			ToolCallID: "tc-shared", Name: "run_command", Status: domain.ToolCallStatusCompleted, Output: postReopenSecret,
		}),
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-shared-t2-post-reopen",
		SessionID:   sessionID,
		StreamID:    "root",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","x-zavod-permission":{"turnId":"t2","toolCallId":"tc-shared"}}`),
		PayloadJSON: json.RawMessage(`{"title":"Post Reopen Perm","leak":"` + postReopenSecret + `"}`),
	}); err != nil {
		t.Fatal(err)
	}

	var leakedRows int
	if err := reopened.readers.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM stream_events WHERE session_id = ? AND instr(payload_json, ?) > 0`,
		sessionID, postReopenSecret,
	).Scan(&leakedRows); err != nil {
		t.Fatal(err)
	}
	if leakedRows != 0 {
		t.Fatalf("post-reopen write leaked raw payload into %d stream_events row(s)", leakedRows)
	}
	var leakedDialogs int
	if err := reopened.readers.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM dialogs WHERE session_id = ? AND instr(payload_json, ?) > 0`,
		sessionID, postReopenSecret,
	).Scan(&leakedDialogs); err != nil {
		t.Fatal(err)
	}
	if leakedDialogs != 0 {
		t.Fatalf("post-reopen OpenDialog leaked raw payload into %d dialogs row(s)", leakedDialogs)
	}

	snap, err := reopened.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var sawT1Uncertain, sawT2Uncertain, sawN1Intact, sawN2Intact bool
	for _, ev := range snap.Events {
		if strings.Contains(string(ev.PayloadJSON), "secretUncertainTargets") {
			t.Fatalf("snapshot exposed internal secretUncertainTargets: %s", ev.PayloadJSON)
		}
		if strings.Contains(string(ev.PayloadJSON), t1CandidateOut) ||
			strings.Contains(string(ev.PayloadJSON), t2CandidateOut) ||
			strings.Contains(string(ev.PayloadJSON), postReopenSecret) {
			t.Fatalf("snapshot leaked uncertain candidate content: %s", ev.PayloadJSON)
		}
		if ev.Kind != domain.StreamEventKindToolCall {
			continue
		}
		var tc domain.ToolCallEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
			t.Fatal(err)
		}
		switch {
		case ev.TurnID == "t1" && tc.ToolCallID == "tc-shared" && tc.Summary == ambiguousAddressSecretToolSummary:
			sawT1Uncertain = true
		case ev.TurnID == "t2" && tc.ToolCallID == "tc-shared" && tc.Summary == ambiguousAddressSecretToolSummary:
			sawT2Uncertain = true
		case ev.TurnID == "t1" && tc.ToolCallID == "tc-neighbor" && tc.Output == t1NeighborOut:
			sawN1Intact = true
		case ev.TurnID == "t2" && tc.ToolCallID == "tc-neighbor-2" && tc.Output == t2NeighborOut:
			sawN2Intact = true
		}
	}
	if !sawT1Uncertain || !sawT2Uncertain || !sawN1Intact || !sawN2Intact {
		t.Fatalf("snapshot check failed: t1Uncertain=%v t2Uncertain=%v n1Intact=%v n2Intact=%v",
			sawT1Uncertain, sawT2Uncertain, sawN1Intact, sawN2Intact)
	}

	// Verify dialogs: candidate dialogs redacted with factual address-attribution reason; neighbor untouched.
	var sawDlgSharedT1, sawDlgSharedT2, sawDlgNeighbor bool
	for _, d := range snap.Dialogs {
		switch d.RequestID {
		case "dlg-shared-t1":
			if string(d.PayloadJSON) != ambiguousAddressSecretDialogPayload {
				t.Fatalf("dlg-shared-t1 payload = %s, want %s", d.PayloadJSON, ambiguousAddressSecretDialogPayload)
			}
			sawDlgSharedT1 = true
		case "dlg-shared-t2-post-reopen":
			if string(d.PayloadJSON) != ambiguousAddressSecretDialogPayload {
				t.Fatalf("dlg-shared-t2 payload = %s, want %s", d.PayloadJSON, ambiguousAddressSecretDialogPayload)
			}
			sawDlgSharedT2 = true
		case "dlg-neighbor-t1":
			if !strings.Contains(string(d.PayloadJSON), "Neighbor T1 Perm") {
				t.Fatalf("neighbor dialog was falsely redacted: %s", d.PayloadJSON)
			}
			sawDlgNeighbor = true
		}
	}
	if !sawDlgSharedT1 || !sawDlgSharedT2 || !sawDlgNeighbor {
		t.Fatalf("dialog check failed: sharedT1=%v sharedT2=%v neighbor=%v", sawDlgSharedT1, sawDlgSharedT2, sawDlgNeighbor)
	}

	// Verify child streams: linked candidate stream gets factual address-ambiguity title, neighbor untouched.
	var sawChildShared, sawChildNeighbor bool
	for _, st := range snap.Streams {
		switch st.ID {
		case "agy-child-shared":
			if st.Title != ambiguousAddressSecretStreamTitle {
				t.Fatalf("agy-child-shared title = %q, want %q", st.Title, ambiguousAddressSecretStreamTitle)
			}
			sawChildShared = true
		case "agy-child-neighbor":
			if st.Title != "Neighbor Subagent Title" {
				t.Fatalf("agy-child-neighbor title = %q, want intact title", st.Title)
			}
			sawChildNeighbor = true
		}
	}
	if !sawChildShared || !sawChildNeighbor {
		t.Fatalf("stream check failed: shared=%v neighbor=%v", sawChildShared, sawChildNeighbor)
	}

	// Exact durable mark must override narrow address-attribution uncertainty for t1 while t2 stays narrow-uncertain.
	if _, err := reopened.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID:               "root",
		TurnID:                 "t1",
		Kind:                   domain.StreamEventKindToolCall,
		SecretToolCallID:       "tc-shared",
		SecretMarkExistingOnly: true,
	}}); err != nil {
		t.Fatalf("append exact mark overriding t1 uncertain target: %v", err)
	}
	snapAfterExact, err := reopened.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var sawT1Exact, sawT2StillAddrUncertain, sawChildExplicit bool
	for _, ev := range snapAfterExact.Events {
		if ev.Kind != domain.StreamEventKindToolCall {
			continue
		}
		var tc domain.ToolCallEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
			t.Fatal(err)
		}
		if ev.TurnID == "t1" && tc.ToolCallID == "tc-shared" && tc.Summary == "" {
			sawT1Exact = true
		}
		if ev.TurnID == "t2" && tc.ToolCallID == "tc-shared" && tc.Summary == ambiguousAddressSecretToolSummary {
			sawT2StillAddrUncertain = true
		}
	}
	for _, st := range snapAfterExact.Streams {
		if st.ID == "agy-child-shared" && st.Title == secretSubagentTitle {
			sawChildExplicit = true
		}
	}
	if !sawT1Exact || !sawT2StillAddrUncertain || !sawChildExplicit {
		t.Fatalf("exact precedence over address uncertainty failed: t1Exact=%v t2AddrUncertain=%v childExplicit=%v",
			sawT1Exact, sawT2StillAddrUncertain, sawChildExplicit)
	}
}

func TestNarrowUncertainTargetsPreserveOpaqueWhitespaceIDs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "opaque-ids.sqlite")
	const (
		sessionID    = "sess-opaque-ids"
		opaqueTurnID = " t1-opaque "
		opaqueToolID = " tc-opaque "
		sentinel     = "SYNTH_OPAQUE_SECRET_OUT"
	)

	s, err := Open(ctx, dbPath, WithNodeID("node-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Opaque IDs", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}

	rawTC, err := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: opaqueToolID, Name: "run_command",
		Status: domain.ToolCallStatusCompleted, Output: sentinel,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: opaqueTurnID, Kind: domain.StreamEventKindToolCall, PayloadJSON: rawTC,
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root",
		Kind:     domain.StreamEventKindSession,
		SecretUncertainTargets: []domain.SecretToolCallAddress{{
			StreamID: "root", TurnID: opaqueTurnID, ToolCallID: opaqueToolID,
		}},
	}}); err != nil {
		t.Fatal(err)
	}

	snap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var redactedOpaque bool
	for _, ev := range snap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("opaque ID tool_call leaked sentinel: %s", ev.PayloadJSON)
		}
		if ev.Kind == domain.StreamEventKindToolCall && ev.TurnID == opaqueTurnID {
			var tc domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
				t.Fatal(err)
			}
			if tc.ToolCallID == opaqueToolID && tc.Summary == ambiguousAddressSecretToolSummary {
				redactedOpaque = true
			}
		}
	}
	if !redactedOpaque {
		t.Fatal("opaque whitespace ID was not matched/redacted verbatim")
	}

	turnsByTool, secretIDs, err := s.LoadRootToolCallHistory(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if turns := turnsByTool[opaqueToolID]; len(turns) != 1 || turns[0] != opaqueTurnID {
		t.Fatalf("LoadRootToolCallHistory mutated opaque IDs: got %#v", turnsByTool)
	}
	if len(secretIDs) != 1 || secretIDs[0] != opaqueToolID {
		t.Fatalf("LoadRootToolCallHistory mutated secretToolIDs: got %#v", secretIDs)
	}
}
