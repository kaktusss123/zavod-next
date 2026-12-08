package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func TestDeliveryCorrelationFieldsOnDirectQueueAndDialog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "delivery-correlation.sqlite")
	st, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-corr",
		Title:     "Correlation",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. Direct send records inputMode=send and commandId without queueMessageId.
	sendLease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-send-1",
		BodyHash:  "hash-send-1",
		SessionID: "sess-corr",
		TurnID:    "turn-send-1",
		AttemptID: "att-send-1",
		Mode:      domain.InputModeSend,
		Text:      "direct send",
	})
	if err != nil || sendLease.Event == nil {
		t.Fatalf("BeginDirectInput send: lease=%+v err=%v", sendLease, err)
	}
	var sendPayload domain.MessageEventPayload
	if err := json.Unmarshal(sendLease.Event.PayloadJSON, &sendPayload); err != nil {
		t.Fatalf("unmarshal send payload: %v", err)
	}
	if sendPayload.InputMode != domain.InputModeSend || sendPayload.CommandID != "cmd-send-1" ||
		sendPayload.QueueMessageID != "" || sendPayload.DeliveryAttemptID != "att-send-1" ||
		sendPayload.DeliveryState != domain.DeliveryStateDispatching {
		t.Fatalf("unexpected direct send message payload: %+v", sendPayload)
	}

	// 2. Direct steer records inputMode=steer and commandId.
	steerLease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-steer-1",
		BodyHash:  "hash-steer-1",
		SessionID: "sess-corr",
		TurnID:    "turn-send-1",
		AttemptID: "att-steer-1",
		Mode:      domain.InputModeSteer,
		Text:      "steer note",
	})
	if err != nil || steerLease.Event == nil {
		t.Fatalf("BeginDirectInput steer: lease=%+v err=%v", steerLease, err)
	}
	var steerPayload domain.MessageEventPayload
	if err := json.Unmarshal(steerLease.Event.PayloadJSON, &steerPayload); err != nil {
		t.Fatalf("unmarshal steer payload: %v", err)
	}
	if steerPayload.InputMode != domain.InputModeSteer || steerPayload.CommandID != "cmd-steer-1" ||
		steerPayload.QueueMessageID != "" || steerPayload.DeliveryAttemptID != "att-steer-1" {
		t.Fatalf("unexpected steer message payload: %+v", steerPayload)
	}

	// 3. Queued message edited before claim preserves original intakeCommandId in commandId.
	qMsg, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-queue-intake-1",
		BodyHash:  "hash-q-1",
		SessionID: "sess-corr",
		MessageID: "qmsg-1",
		Text:      "draft A",
	})
	if err != nil {
		t.Fatalf("EnqueueMessage: %v", err)
	}
	if _, _, err := st.UpdateQueuedMessage(ctx, "sess-corr", qMsg.ID, "edited B"); err != nil {
		t.Fatalf("UpdateQueuedMessage: %v", err)
	}
	qLease, err := st.ClaimNextQueuedForDispatch(ctx, "sess-corr")
	if err != nil || qLease == nil || qLease.MessageEvent == nil {
		t.Fatalf("ClaimNextQueuedForDispatch: lease=%+v err=%v", qLease, err)
	}
	var qPayload domain.MessageEventPayload
	if err := json.Unmarshal(qLease.MessageEvent.PayloadJSON, &qPayload); err != nil {
		t.Fatalf("unmarshal queue dispatch payload: %v", err)
	}
	if qPayload.InputMode != domain.InputModeQueue || qPayload.CommandID != "cmd-queue-intake-1" ||
		qPayload.QueueMessageID != "qmsg-1" || qPayload.DeliveryAttemptID != qLease.AttemptID ||
		qPayload.DeliveryState != domain.DeliveryStateDispatching || qPayload.Text != "edited B" {
		t.Fatalf("unexpected queued dispatch message payload: %+v", qPayload)
	}

	// 4. Dialog answer start and finish events carry commandId and deliveryAttemptId,
	// while independent cancel does not.
	assertDialogEvent := func(ev domain.StreamEvent, reqID string, state domain.DialogState, cmdID, attID string) {
		t.Helper()
		var p domain.DialogEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
			t.Fatalf("unmarshal dialog event %s: %v", reqID, err)
		}
		if p.Dialog.RequestID != reqID || p.Dialog.State != state || p.CommandID != cmdID || p.DeliveryAttemptID != attID {
			t.Fatalf("dialog event mismatch: got %+v, want req=%q state=%q cmd=%q att=%q", p, reqID, state, cmdID, attID)
		}
	}

	assertInvalidDialogLeases := func(lease domain.DialogAnswerLease, state domain.DialogState, errCode string) {
		t.Helper()
		replayed := lease
		replayed.Replayed = true
		emptyAttempt := lease
		emptyAttempt.Attempt = domain.DeliveryAttempt{}
		foreignReceipt := lease
		foreignReceipt.Receipt.TargetID = "dlg-other"
		foreignAttempt := lease
		foreignAttempt.Attempt.SourceID = "dlg-other"
		wrongSession := lease
		wrongSession.Dialog.SessionID = "sess-other"
		wrongSession.Attempt.SessionID = "sess-other"
		wrongSession.Receipt.SessionID = "sess-other"

		cases := []struct {
			name  string
			lease domain.DialogAnswerLease
		}{
			{"replayed", replayed},
			{"empty_attempt", emptyAttempt},
			{"foreign_receipt", foreignReceipt},
			{"foreign_attempt", foreignAttempt},
			{"wrong_session", wrongSession},
		}
		for _, bc := range cases {
			if _, err := st.FinishDialogAnswer(ctx, bc.lease, state, errCode); !errors.Is(err, domain.ErrBadRequest) {
				t.Fatalf("FinishDialogAnswer(%s): got err=%v, want ErrBadRequest", bc.name, err)
			}
		}
	}

	dialogOutcomes := []struct {
		reqID, cmdID, attID string
		state               domain.DialogState
		errCode             string
	}{
		{"dlg-corr-1", "cmd-dlg-corr-1", "att-dlg-corr-1", domain.DialogStateAnswered, ""},
		{"dlg-corr-fail", "cmd-dlg-fail", "att-dlg-fail", domain.DialogStateFailed, "no_active_process"},
		{"dlg-corr-uncertain", "cmd-dlg-uncertain", "att-dlg-uncertain", domain.DialogStateUncertain, "write_timeout"},
	}
	for _, tc := range dialogOutcomes {
		if _, err := st.OpenDialog(ctx, domain.Dialog{
			RequestID:   tc.reqID,
			SessionID:   "sess-corr",
			StreamID:    "root",
			Kind:        "confirm",
			SchemaJSON:  json.RawMessage(`{"type":"object","properties":{"decision":{"type":"string","enum":["accept","decline"]}}}`),
			PayloadJSON: json.RawMessage(`{"message":"Proceed?"}`),
		}); err != nil {
			t.Fatalf("OpenDialog(%s): %v", tc.reqID, err)
		}
		lease, err := st.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
			CommandID:  tc.cmdID,
			BodyHash:   "hash-" + tc.reqID,
			SessionID:  "sess-corr",
			RequestID:  tc.reqID,
			AttemptID:  tc.attID,
			AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
		})
		if err != nil || lease.Event == nil {
			t.Fatalf("BeginDialogAnswer(%s): lease=%+v err=%v", tc.reqID, lease, err)
		}
		assertDialogEvent(*lease.Event, tc.reqID, domain.DialogStateAnswering, tc.cmdID, tc.attID)
		if tc.state == domain.DialogStateAnswered {
			assertInvalidDialogLeases(lease, tc.state, tc.errCode)
		}
		finEv, err := st.FinishDialogAnswer(ctx, lease, tc.state, tc.errCode)
		if err != nil {
			t.Fatalf("FinishDialogAnswer(%s): %v", tc.reqID, err)
		}
		assertDialogEvent(finEv, tc.reqID, tc.state, tc.cmdID, tc.attID)
	}

	if _, err := st.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-corr-cancel",
		SessionID:   "sess-corr",
		StreamID:    "root",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{}`),
		PayloadJSON: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatalf("OpenDialog(cancel): %v", err)
	}
	cancelEv, err := st.CancelDialog(ctx, "dlg-corr-cancel")
	if err != nil {
		t.Fatalf("CancelDialog: %v", err)
	}
	assertDialogEvent(cancelEv, "dlg-corr-cancel", domain.DialogStateCancelled, "", "")

	// 5. Reopen SQLite and verify snapshot & history preserve all correlation fields.
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	snap, err := reopened.ReadSessionSnapshot(ctx, "sess-corr")
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	type dialogKey struct {
		reqID string
		state domain.DialogState
	}
	wantDialogs := map[dialogKey][2]string{
		{"dlg-corr-1", domain.DialogStateAnswering}:         {"cmd-dlg-corr-1", "att-dlg-corr-1"},
		{"dlg-corr-1", domain.DialogStateAnswered}:          {"cmd-dlg-corr-1", "att-dlg-corr-1"},
		{"dlg-corr-fail", domain.DialogStateFailed}:         {"cmd-dlg-fail", "att-dlg-fail"},
		{"dlg-corr-uncertain", domain.DialogStateUncertain}: {"cmd-dlg-uncertain", "att-dlg-uncertain"},
		{"dlg-corr-cancel", domain.DialogStateCancelled}:    {"", ""},
	}
	var foundSend, foundQueue bool
	for _, ev := range snap.Events {
		switch ev.Kind {
		case domain.StreamEventKindMessage:
			var p domain.MessageEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			if p.DeliveryAttemptID == "att-send-1" && p.InputMode == domain.InputModeSend && p.CommandID == "cmd-send-1" {
				foundSend = true
			}
			if p.DeliveryAttemptID == qLease.AttemptID && p.InputMode == domain.InputModeQueue &&
				p.CommandID == "cmd-queue-intake-1" && p.QueueMessageID == "qmsg-1" {
				foundQueue = true
			}
		case domain.StreamEventKindDialog:
			var p domain.DialogEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			key := dialogKey{p.Dialog.RequestID, p.Dialog.State}
			if want, ok := wantDialogs[key]; ok {
				if p.CommandID != want[0] || p.DeliveryAttemptID != want[1] {
					t.Fatalf("dialog %+v after reopen: got (%q, %q), want (%q, %q)", key, p.CommandID, p.DeliveryAttemptID, want[0], want[1])
				}
				delete(wantDialogs, key)
			}
		}
	}
	if !foundSend || !foundQueue || len(wantDialogs) > 0 {
		t.Fatalf("missing correlation fields after reopen: send=%v queue=%v missingDialogs=%+v", foundSend, foundQueue, wantDialogs)
	}
}

func TestBeginDialogAnswerCrossSessionReplayIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	for _, sid := range []string{"sess-alpha", "sess-beta"} {
		if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: sid,
			Title:     sid,
			Harness:   "codex",
		}); err != nil {
			t.Fatalf("CreateSession(%s): %v", sid, err)
		}
	}

	if _, err := st.OpenDialog(ctx, domain.Dialog{
		RequestID:   "req-shared-id",
		SessionID:   "sess-alpha",
		StreamID:    "root",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","properties":{"decision":{"type":"string","enum":["accept","decline"]}}}`),
		PayloadJSON: json.RawMessage(`{"message":"Allow alpha?"}`),
	}); err != nil {
		t.Fatalf("OpenDialog: %v", err)
	}

	lease1, err := st.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-alpha-1",
		BodyHash:   "hash-alpha-accept",
		SessionID:  "sess-alpha",
		RequestID:  "req-shared-id",
		AttemptID:  "att-alpha-1",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	})
	if err != nil || lease1.Replayed {
		t.Fatalf("BeginDialogAnswer alpha: lease=%+v err=%v", lease1, err)
	}
	if _, err := st.FinishDialogAnswer(ctx, lease1, domain.DialogStateAnswered, ""); err != nil {
		t.Fatalf("FinishDialogAnswer: %v", err)
	}

	// Cross-session call using sess-beta with sess-alpha's exact commandId, requestId, and matching bodyHash
	// must NOT return sess-alpha's receipt or dialog data.
	if foreignLease, err := st.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-alpha-1",
		BodyHash:   "hash-alpha-accept",
		SessionID:  "sess-beta",
		RequestID:  "req-shared-id",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("foreign session replay with matching hash: got lease=%+v err=%v, want ErrNotFound", foreignLease, err)
	}

	// Cross-session call with mismatched bodyHash must also return ErrNotFound rather than leaking ErrConflict.
	if foreignLease, err := st.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-alpha-1",
		BodyHash:   "hash-different",
		SessionID:  "sess-beta",
		RequestID:  "req-shared-id",
		AnswerJSON: json.RawMessage(`{"decision":"decline"}`),
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("foreign session replay with mismatched hash: got lease=%+v err=%v, want ErrNotFound", foreignLease, err)
	}

	// Valid replay in the original owning session still succeeds before pending-state check.
	replay, err := st.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-alpha-1",
		BodyHash:   "hash-alpha-accept",
		SessionID:  "sess-alpha",
		RequestID:  "req-shared-id",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	})
	if err != nil || !replay.Replayed || replay.Dialog.SessionID != "sess-alpha" ||
		replay.Dialog.State != domain.DialogStateAnswered || replay.Attempt.AttemptID != "att-alpha-1" {
		t.Fatalf("valid owning-session replay failed: lease=%+v err=%v", replay, err)
	}
}

func TestAppendEventsDeliveryEvidenceValidationAndSideEffects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t, WithNodeID("ev-node"))

	for _, sid := range []string{"sess-ev-1", "sess-ev-2"} {
		if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: sid,
			Title:     sid,
			Harness:   "pi",
		}); err != nil {
			t.Fatalf("CreateSession(%s): %v", sid, err)
		}
	}

	// Establish a confirmed prior turn result so we can prove delivery evidence never clears or overwrites it.
	mustJSON := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if _, err := st.AppendEvents(ctx, "sess-ev-1", []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t-prev", Kind: domain.StreamEventKindTurn, PayloadJSON: mustJSON(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted})},
		{StreamID: "root", TurnID: "t-prev", Kind: domain.StreamEventKindMessage, PayloadJSON: mustJSON(domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Confirmed result"})},
		{StreamID: "root", TurnID: "t-prev", Kind: domain.StreamEventKindTurn, PayloadJSON: mustJSON(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})},
	}); err != nil {
		t.Fatalf("seed prior turn: %v", err)
	}
	wantResult := &domain.SessionResultPreview{TurnID: "t-prev", Status: domain.SessionResultStatusCompleted, Text: "Confirmed result"}

	// Create intake attempts in sess-ev-1 and sess-ev-2.
	lease1, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-ev-1", BodyHash: "hash-ev-1",
		SessionID: "sess-ev-1", TurnID: "turn-ev-1", AttemptID: "att-ev-1",
		Mode: domain.InputModeSend, Text: "hello",
	})
	if err != nil {
		t.Fatalf("BeginDirectInput sess-ev-1: %v", err)
	}
	if _, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-ev-2", BodyHash: "hash-ev-2",
		SessionID: "sess-ev-2", TurnID: "turn-ev-2", AttemptID: "att-ev-2",
		Mode: domain.InputModeSend, Text: "other",
	}); err != nil {
		t.Fatalf("BeginDirectInput sess-ev-2: %v", err)
	}

	// Evidence BEFORE FinishDelivery is accepted and does not modify delivery_attempts or result projection.
	writtenEv, err := domain.NewDeliveryEvidenceEvent("turn-ev-1", "att-ev-1", domain.DeliveryEvidenceWritten, "")
	if err != nil {
		t.Fatal(err)
	}
	if committed, err := st.AppendEvents(ctx, "sess-ev-1", []domain.NewStreamEvent{writtenEv}); err != nil || len(committed) != 1 {
		t.Fatalf("AppendEvents(written before receipt): committed=%d err=%v", len(committed), err)
	}
	attRow, err := db.New(st.readers).GetDeliveryAttempt(ctx, "att-ev-1")
	if err != nil || attRow.State != string(domain.DeliveryStateDispatching) || attRow.FinishedAt.Valid {
		t.Fatalf("delivery_attempts mutated by evidence: row=%+v err=%v", attRow, err)
	}
	sum, err := st.GetShellSession(ctx, "ev-node", "sess-ev-1")
	if err != nil || !reflect.DeepEqual(sum.Result, wantResult) {
		t.Fatalf("result projection altered by evidence: got=%+v want=%+v err=%v", sum.Result, wantResult, err)
	}

	// Finish delivery as not_sent, archive the session, then append late evidence:
	// must succeed without restoring archive, changing delivery_attempts, or overwriting result.
	if _, err := st.FinishDelivery(ctx, lease1.Attempt.AttemptID, domain.DeliveryStateNotSent, "guard_rejected"); err != nil {
		t.Fatalf("FinishDelivery: %v", err)
	}
	archived := true
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{SessionID: "sess-ev-1", Archived: &archived}); err != nil {
		t.Fatalf("PatchSession archive: %v", err)
	}
	rejectedEv, err := domain.NewDeliveryEvidenceEvent("turn-ev-1", "att-ev-1", domain.DeliveryEvidenceRejected, "late_reject")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendEvents(ctx, "sess-ev-1", []domain.NewStreamEvent{rejectedEv, rejectedEv}); err != nil {
		t.Fatalf("AppendEvents(post-receipt + duplicate): %v", err)
	}
	sessAfter, err := st.GetSession(ctx, "sess-ev-1")
	if err != nil || sessAfter.ArchivedAt == nil {
		t.Fatalf("delivery evidence must not restore archived session: sess=%+v err=%v", sessAfter, err)
	}
	attRow, err = db.New(st.readers).GetDeliveryAttempt(ctx, "att-ev-1")
	if err != nil || attRow.State != string(domain.DeliveryStateNotSent) || attRow.ErrorCode != "guard_rejected" {
		t.Fatalf("delivery_attempts altered after late evidence: row=%+v err=%v", attRow, err)
	}
	sum, err = st.GetShellSession(ctx, "ev-node", "sess-ev-1")
	if err != nil || !reflect.DeepEqual(sum.Result, wantResult) {
		t.Fatalf("result projection altered after late evidence: got=%+v want=%+v err=%v", sum.Result, wantResult, err)
	}

	// Create a subagent stream to test wrong-stream rejection, and a dialog attempt to test non-message rejection.
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID: "sub-ev", SessionID: "sess-ev-1", Role: domain.StreamRoleSubagent, ParentStreamID: "root",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenDialog(ctx, domain.Dialog{
		RequestID: "dlg-ev-1", SessionID: "sess-ev-1", StreamID: "root", Kind: "confirm",
		SchemaJSON: json.RawMessage(`{}`), PayloadJSON: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID: "cmd-dlg-ev-1", BodyHash: "h", SessionID: "sess-ev-1", RequestID: "dlg-ev-1",
		AttemptID: "att-dlg-ev-1", AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	}); err != nil {
		t.Fatal(err)
	}

	badEvents := []struct {
		name string
		ev   domain.NewStreamEvent
	}{
		{
			name: "unknown_attempt",
			ev:   mustEvidenceEvent(t, "turn-ev-1", "att-missing", domain.DeliveryEvidenceWritten, ""),
		},
		{
			name: "foreign_session_attempt",
			ev:   mustEvidenceEvent(t, "turn-ev-2", "att-ev-2", domain.DeliveryEvidenceWritten, ""),
		},
		{
			name: "wrong_turn_id",
			ev:   mustEvidenceEvent(t, "turn-wrong", "att-ev-1", domain.DeliveryEvidenceWritten, ""),
		},
		{
			name: "wrong_stream_id",
			ev: domain.NewStreamEvent{
				StreamID:    "sub-ev",
				TurnID:      "turn-ev-1",
				Kind:        domain.StreamEventKindTurn,
				PayloadJSON: mustEvidenceEvent(t, "turn-ev-1", "att-ev-1", domain.DeliveryEvidenceWritten, "").PayloadJSON,
			},
		},
		{
			name: "dialog_attempt_without_message_origin",
			ev:   mustEvidenceEvent(t, "turn-ev-1", "att-dlg-ev-1", domain.DeliveryEvidenceWritten, ""),
		},
		{
			name: "status_not_started",
			ev: domain.NewStreamEvent{
				StreamID: "root", TurnID: "turn-ev-1", Kind: domain.StreamEventKindTurn,
				PayloadJSON: mustJSON(domain.TurnEventPayload{
					Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
					DeliveryAttemptID: "att-ev-1", DeliveryEvidence: domain.DeliveryEvidenceCompleted,
				}),
			},
		},
		{
			name: "delivery_state_set",
			ev: domain.NewStreamEvent{
				StreamID: "root", TurnID: "turn-ev-1", Kind: domain.StreamEventKindTurn,
				PayloadJSON: mustJSON(domain.TurnEventPayload{
					Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted,
					DeliveryAttemptID: "att-ev-1", DeliveryState: domain.DeliveryStateDelivered,
					DeliveryEvidence: domain.DeliveryEvidenceWritten,
				}),
			},
		},
		{
			name: "missing_evidence_with_attempt",
			ev: domain.NewStreamEvent{
				StreamID: "root", TurnID: "turn-ev-1", Kind: domain.StreamEventKindTurn,
				PayloadJSON: mustJSON(domain.TurnEventPayload{
					Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted,
					DeliveryAttemptID: "att-ev-1",
				}),
			},
		},
		{
			name: "invalid_evidence_enum",
			ev: domain.NewStreamEvent{
				StreamID: "root", TurnID: "turn-ev-1", Kind: domain.StreamEventKindTurn,
				PayloadJSON: mustJSON(domain.TurnEventPayload{
					Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted,
					DeliveryAttemptID: "att-ev-1", DeliveryEvidence: domain.DeliveryEvidence("bogus"),
				}),
			},
		},
		{
			name: "unsafe_error_code",
			ev: domain.NewStreamEvent{
				StreamID: "root", TurnID: "turn-ev-1", Kind: domain.StreamEventKindTurn,
				PayloadJSON: mustJSON(domain.TurnEventPayload{
					Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted,
					DeliveryAttemptID: "att-ev-1", DeliveryEvidence: domain.DeliveryEvidenceFailed,
					ErrorCode: "has spaces",
				}),
			},
		},
		{
			name: "error_message_not_allowed",
			ev: domain.NewStreamEvent{
				StreamID: "root", TurnID: "turn-ev-1", Kind: domain.StreamEventKindTurn,
				PayloadJSON: mustJSON(domain.TurnEventPayload{
					Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted,
					DeliveryAttemptID: "att-ev-1", DeliveryEvidence: domain.DeliveryEvidenceFailed,
					ErrorMessage: "raw detail",
				}),
			},
		},
	}
	for _, tc := range badEvents {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := st.AppendEvents(ctx, "sess-ev-1", []domain.NewStreamEvent{tc.ev}); !errors.Is(err, domain.ErrBadRequest) {
				t.Fatalf("%s: got err=%v, want ErrBadRequest", tc.name, err)
			}
		})
	}
}

func TestDeliveryEvidenceExcludedFromCrashRecoveryAndReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "evidence-recovery.sqlite")
	st, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-rec-ev",
		Title:     "Recovery Evidence",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-rec-1", BodyHash: "hash-rec-1",
		SessionID: "sess-rec-ev", TurnID: "turn-rec-1", AttemptID: "att-rec-1",
		Mode: domain.InputModeSend, Text: "maybe written",
	}); err != nil {
		t.Fatalf("BeginDirectInput: %v", err)
	}
	if _, _, err := st.UpdateSessionRuntime(ctx, "sess-rec-ev", domain.SessionStatusRunning, nil); err != nil {
		t.Fatalf("UpdateSessionRuntime running: %v", err)
	}

	// Only delivery evidence (status=started, no deliveryState) arrived before crash;
	// neither FinishDelivery(delivered) nor native turn(started) was recorded.
	ev := mustEvidenceEvent(t, "turn-rec-1", "att-rec-1", domain.DeliveryEvidenceWritten, "")
	if _, err := st.AppendEvents(ctx, "sess-rec-ev", []domain.NewStreamEvent{ev}); err != nil {
		t.Fatalf("AppendEvents evidence: %v", err)
	}

	if _, err := st.MarkInflightUncertain(ctx); err != nil {
		t.Fatalf("MarkInflightUncertain: %v", err)
	}

	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	snap, err := reopened.ReadSessionSnapshot(ctx, "sess-rec-ev")
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	if snap.Session.Status != domain.SessionStatusInterrupted {
		t.Fatalf("session status = %q, want interrupted", snap.Session.Status)
	}

	var sawWrittenEvidence, sawUncertainReceipt bool
	for _, e := range snap.Events {
		if e.Kind != domain.StreamEventKindTurn {
			continue
		}
		var p domain.TurnEventPayload
		if err := json.Unmarshal(e.PayloadJSON, &p); err != nil {
			t.Fatal(err)
		}
		if p.DeliveryAttemptID == "" && p.Status == domain.TurnStatusInterrupted {
			t.Fatalf("crash recovery fabricated a native interrupted turn from delivery evidence: %+v", e)
		}
		if p.DeliveryAttemptID == "att-rec-1" && p.DeliveryEvidence == domain.DeliveryEvidenceWritten && p.DeliveryState == "" {
			sawWrittenEvidence = true
		}
		if p.DeliveryAttemptID == "att-rec-1" && p.DeliveryState == domain.DeliveryStateUncertain && p.DeliveryEvidence == "" {
			sawUncertainReceipt = true
		}
	}
	if !sawWrittenEvidence || !sawUncertainReceipt {
		t.Fatalf("expected both written evidence and uncertain receipt after reopen: written=%v uncertain=%v", sawWrittenEvidence, sawUncertainReceipt)
	}
}

func TestAppendEventsDeduplicatesRegisteredDeliveryEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-dedup",
		Title:     "Dedup Registered",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	for _, tc := range []struct {
		cmdID, attID string
		mode         domain.InputMode
	}{
		{"cmd-1", "att-1", domain.InputModeSend},
		{"cmd-2", "att-2", domain.InputModeSteer},
	} {
		if _, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
			CommandID: tc.cmdID,
			BodyHash:  "hash-" + tc.cmdID,
			SessionID: "sess-dedup",
			TurnID:    "turn-1",
			AttemptID: tc.attID,
			Mode:      tc.mode,
			Text:      tc.cmdID,
		}); err != nil {
			t.Fatalf("BeginDirectInput(%s): %v", tc.attID, err)
		}
	}

	reg1 := mustEvidenceEvent(t, "turn-1", "att-1", domain.DeliveryEvidenceRegistered, "")
	ack1 := mustEvidenceEvent(t, "turn-1", "att-1", domain.DeliveryEvidenceAcknowledged, "")
	reg2 := mustEvidenceEvent(t, "turn-1", "att-2", domain.DeliveryEvidenceRegistered, "")

	// Duplicate registered in the same batch commits only the first observation.
	committed, err := st.AppendEvents(ctx, "sess-dedup", []domain.NewStreamEvent{reg1, reg1})
	if err != nil {
		t.Fatalf("AppendEvents(batch dup registered): %v", err)
	}
	if len(committed) != 1 {
		t.Fatalf("batch duplicate registered committed %d events, want 1", len(committed))
	}
	firstRegSeq := committed[0].Seq

	ackCommitted, err := st.AppendEvents(ctx, "sess-dedup", []domain.NewStreamEvent{ack1})
	if err != nil || len(ackCommitted) != 1 {
		t.Fatalf("AppendEvents(ack): committed=%d err=%v", len(ackCommitted), err)
	}
	ackSeq := ackCommitted[0].Seq

	// Later duplicate registered returns empty slice and preserves first observation seq without advancing last_seq.
	dupCommitted, err := st.AppendEvents(ctx, "sess-dedup", []domain.NewStreamEvent{reg1})
	if err != nil {
		t.Fatalf("AppendEvents(later dup registered): %v", err)
	}
	if len(dupCommitted) != 0 {
		t.Fatalf("later duplicate registered committed %+v, want empty slice", dupCommitted)
	}
	snapBeforeAtt2, err := st.ReadSessionSnapshot(ctx, "sess-dedup")
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	if snapBeforeAtt2.Seq != ackSeq {
		t.Fatalf("duplicate registered advanced snapshot seq to %d, want %d", snapBeforeAtt2.Seq, ackSeq)
	}

	// A different attempt on the same turn is still registered independently.
	att2Committed, err := st.AppendEvents(ctx, "sess-dedup", []domain.NewStreamEvent{reg2})
	if err != nil || len(att2Committed) != 1 {
		t.Fatalf("AppendEvents(att-2 registered): committed=%d err=%v", len(att2Committed), err)
	}

	snap, err := st.ReadSessionSnapshot(ctx, "sess-dedup")
	if err != nil {
		t.Fatalf("ReadSessionSnapshot final: %v", err)
	}
	var att1RegSeqs, att2RegSeqs []int64
	for _, ev := range snap.Events {
		if ev.Kind != domain.StreamEventKindTurn {
			continue
		}
		var p domain.TurnEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
			t.Fatal(err)
		}
		if p.DeliveryEvidence != domain.DeliveryEvidenceRegistered {
			continue
		}
		switch p.DeliveryAttemptID {
		case "att-1":
			att1RegSeqs = append(att1RegSeqs, ev.Seq)
		case "att-2":
			att2RegSeqs = append(att2RegSeqs, ev.Seq)
		}
	}
	if len(att1RegSeqs) != 1 || att1RegSeqs[0] != firstRegSeq || firstRegSeq >= ackSeq {
		t.Fatalf("att-1 registered seqs=%v, want [%d] (< ackSeq=%d)", att1RegSeqs, firstRegSeq, ackSeq)
	}
	if len(att2RegSeqs) != 1 || att2RegSeqs[0] != att2Committed[0].Seq {
		t.Fatalf("att-2 registered seqs=%v, want [%d]", att2RegSeqs, att2Committed[0].Seq)
	}
}

func mustEvidenceEvent(t *testing.T, turnID, attemptID string, evidence domain.DeliveryEvidence, errCode string) domain.NewStreamEvent {
	t.Helper()
	ev, err := domain.NewDeliveryEvidenceEvent(turnID, attemptID, evidence, errCode)
	if err != nil {
		t.Fatalf("NewDeliveryEvidenceEvent: %v", err)
	}
	return ev
}
