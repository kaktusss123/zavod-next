package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestDialogReplayBeforeExactHTTPDecoding(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	const sessionID = "sess-mcp"
	const requestID = "mcp-request"
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{SessionID: sessionID, Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID: requestID, SessionID: sessionID, StreamID: "root", Kind: domain.DialogKindMCPElicitation,
		SchemaJSON:  json.RawMessage(`{}`),
		PayloadJSON: json.RawMessage(`{"serverName":"tracker","mode":"form","requestedSchema":{"type":"object","properties":{"count":{"type":"number"}}}}`),
	}); err != nil {
		t.Fatal(err)
	}
	// The old HTTP decoder rounded the number before marshalling and hashing the answer.
	answer := json.RawMessage(`{"action":"accept","content":{"count":1}}`)
	req := domain.BeginDialogAnswerReq{CommandID: "mcp-cmd", SessionID: sessionID, RequestID: requestID, AnswerJSON: answer, BodyHash: fmt.Sprintf("%x", sha256.Sum256(answer))}
	lease, err := s.BeginDialogAnswer(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.FinishDialogAnswer(ctx, lease, domain.DialogStateAnswered, ""); err != nil {
		t.Fatal(err)
	}

	req.AnswerJSON = json.RawMessage(`{"action":"accept","content":{"count":1.0}}`)
	req.BodyHash = fmt.Sprintf("%x", sha256.Sum256(req.AnswerJSON))
	replay, err := s.BeginDialogAnswer(ctx, req)
	if err != nil || !replay.Replayed || replay.Attempt.AttemptID != lease.Attempt.AttemptID {
		t.Fatalf("original response was not replayed: %+v, %v", replay, err)
	}
	req.ExactNumbers = true
	if _, err = s.BeginDialogAnswer(ctx, req); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("exact mode matched a different legacy token: %v", err)
	}
	req.ExactNumbers = false
	req.AnswerJSON = json.RawMessage(`{"action":"accept","content":{"count":2.0}}`)
	req.BodyHash = fmt.Sprintf("%x", sha256.Sum256(req.AnswerJSON))
	if _, err = s.BeginDialogAnswer(ctx, req); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("changed answer matched the legacy receipt: %v", err)
	}
}

func TestBeginDialogAnswerIdempotencyConflictAndCancel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	_, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-dlg",
		Title:     "Dialogs",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "req-A",
		SessionID:   "sess-dlg",
		StreamID:    "root",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","properties":{"decision":{"type":"string","enum":["accept","decline"]}}}`),
		PayloadJSON: json.RawMessage(`{"message":"Allow A?"}`),
	}); err != nil {
		t.Fatalf("OpenDialog req-A: %v", err)
	}
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "req-B",
		SessionID:   "sess-dlg",
		StreamID:    "root",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","properties":{"decision":{"type":"string","enum":["accept","decline"]}}}`),
		PayloadJSON: json.RawMessage(`{"message":"Allow B?"}`),
	}); err != nil {
		t.Fatalf("OpenDialog req-B: %v", err)
	}

	// First answer to req-A succeeds.
	lease1, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-dlg-1",
		BodyHash:   "hash-allow",
		SessionID:  "sess-dlg",
		RequestID:  "req-A",
		AttemptID:  "att-dlg-1",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	})
	if err != nil {
		t.Fatalf("BeginDialogAnswer #1: %v", err)
	}
	if lease1.Replayed || lease1.Event == nil || lease1.Dialog.State != domain.DialogStateAnswering || lease1.Attempt.State != domain.DeliveryStateDispatching {
		t.Fatalf("unexpected BeginDialogAnswer #1: %+v", lease1)
	}

	// Finish req-A -> answered.
	if _, err := s.FinishDialogAnswer(ctx, lease1, domain.DialogStateAnswered, ""); err != nil {
		t.Fatalf("FinishDialogAnswer: %v", err)
	}

	// Retry with SAME command_id and SAME body_hash must return saved receipt (NOT ErrConflict),
	// even though req-A is no longer pending!
	replay, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-dlg-1",
		BodyHash:   "hash-allow",
		SessionID:  "sess-dlg",
		RequestID:  "req-A",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	})
	if err != nil {
		t.Fatalf("BeginDialogAnswer replay must not fail: %v", err)
	}
	if !replay.Replayed || replay.Event != nil || replay.Receipt.CommandID != "cmd-dlg-1" {
		t.Fatalf("unexpected replay lease: %+v", replay)
	}
	if replay.Dialog.State != domain.DialogStateAnswered || replay.Attempt.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected refreshed final states on replay, got dialog=%+v attempt=%+v", replay.Dialog, replay.Attempt)
	}

	// Retry with SAME command_id and DIFFERENT body_hash -> ErrConflict.
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-dlg-1",
		BodyHash:   "hash-deny",
		SessionID:  "sess-dlg",
		RequestID:  "req-A",
		AnswerJSON: json.RawMessage(`{"decision":"decline"}`),
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on body_hash mismatch, got %v", err)
	}

	// Cancel req-B, then answer req-B with a NEW command_id -> ErrConflict.
	if _, err := s.CancelDialog(ctx, "req-B"); err != nil {
		t.Fatalf("CancelDialog req-B: %v", err)
	}
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-dlg-2",
		BodyHash:   "hash-allow",
		SessionID:  "sess-dlg",
		RequestID:  "req-B",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict answering cancelled dialog with new command_id, got %v", err)
	}

	// Answering nonexistent dialog -> ErrNotFound.
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-dlg-3",
		BodyHash:   "hash-allow",
		SessionID:  "sess-dlg",
		RequestID:  "req-missing",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing dialog, got %v", err)
	}
}

func TestLaunchReservationAndRuntimeLeaseInvalidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	_, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-lease",
		Title:     "Leases",
		Harness:   "pi",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Valid flow: ReserveLaunch -> RecordRuntimeLease -> ListStaleLeases -> ClearRuntimeLease.
	res1, err := s.ReserveLaunch(ctx, "sess-lease")
	if err != nil {
		t.Fatalf("ReserveLaunch #1: %v", err)
	}
	valid, err := s.RecordRuntimeLease(ctx, res1, domain.RuntimeLease{
		SessionID:       "sess-lease",
		LaunchAttemptID: res1.LaunchAttemptID,
		PID:             4242,
		PGID:            4242,
		ProcessIdentity: "linux-proc-4242-999",
	})
	if err != nil || !valid {
		t.Fatalf("RecordRuntimeLease #1: valid=%v err=%v", valid, err)
	}

	leases, err := s.ListStaleLeases(ctx)
	if err != nil || len(leases) != 1 || leases[0].PID != 4242 || leases[0].LaunchAttemptID != res1.LaunchAttemptID || leases[0].ProcessIdentity != "linux-proc-4242-999" {
		t.Fatalf("ListStaleLeases: %+v err=%v", leases, err)
	}

	if err := s.ClearRuntimeLease(ctx, "sess-lease", res1.LaunchAttemptID); err != nil {
		t.Fatalf("ClearRuntimeLease: %v", err)
	}
	leases, err = s.ListStaleLeases(ctx)
	if err != nil || len(leases) != 0 {
		t.Fatalf("expected 0 leases after ClearRuntimeLease, got %+v err=%v", leases, err)
	}

	// RevokeLaunch invalidates in-flight LaunchReservation,
	// and on an idle session with NO lease keeps status=idle.
	res2, err := s.ReserveLaunch(ctx, "sess-lease")
	if err != nil {
		t.Fatalf("ReserveLaunch #2: %v", err)
	}
	stopEvents, err := s.RevokeLaunch(ctx, "sess-lease", nil, true)
	if err != nil {
		t.Fatalf("RevokeLaunch: %v", err)
	}
	if len(stopEvents) != 1 || stopEvents[0].Kind != domain.StreamEventKindSession {
		t.Fatalf("expected session event from RevokeLaunch, got %+v", stopEvents)
	}

	sess, err := s.GetSession(ctx, "sess-lease")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if !sess.QueuePaused || sess.Status != domain.SessionStatusIdle || sess.ActiveLaunchID == res2.LaunchAttemptID {
		t.Fatalf("unexpected idle session after RevokeLaunch without lease: %+v", sess)
	}

	valid, err = s.RecordRuntimeLease(ctx, res2, domain.RuntimeLease{
		SessionID:       "sess-lease",
		LaunchAttemptID: res2.LaunchAttemptID,
		PID:             4243,
		PGID:            4243,
	})
	if err != nil || valid {
		t.Fatalf("expected stillValid=false after RevokeLaunch, got valid=%v err=%v", valid, err)
	}

	// DeleteSession invalidates in-flight LaunchReservation.
	res3, err := s.ReserveLaunch(ctx, "sess-lease")
	if err != nil {
		t.Fatalf("ReserveLaunch #3: %v", err)
	}
	if _, err := s.DeleteSession(ctx, "sess-lease"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	valid, err = s.RecordRuntimeLease(ctx, res3, domain.RuntimeLease{
		SessionID:       "sess-lease",
		LaunchAttemptID: res3.LaunchAttemptID,
		PID:             4244,
		PGID:            4244,
	})
	if err != nil || valid {
		t.Fatalf("expected stillValid=false after DeleteSession, got valid=%v err=%v", valid, err)
	}
}

func TestRevokeLaunchAndCrashRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	// 1. Non-blocking statuses without a lease must keep their status on RevokeLaunch.
	for _, tc := range []struct {
		id     string
		status domain.SessionStatus
	}{
		{"sess-idle", domain.SessionStatusIdle},
		{"sess-interrupted", domain.SessionStatusInterrupted},
		{"sess-error", domain.SessionStatusError},
	} {
		if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: tc.id,
			Title:     tc.id,
			Harness:   "codex",
		}); err != nil {
			t.Fatalf("CreateSession %s: %v", tc.id, err)
		}
		if tc.status != domain.SessionStatusIdle {
			if _, _, err := s.UpdateSessionRuntime(ctx, tc.id, tc.status, nil); err != nil {
				t.Fatalf("UpdateSessionRuntime %s: %v", tc.id, err)
			}
		}

		before, err := s.GetSession(ctx, tc.id)
		if err != nil {
			t.Fatalf("GetSession before %s: %v", tc.id, err)
		}
		if _, err := s.RevokeLaunch(ctx, tc.id, nil, true); err != nil {
			t.Fatalf("RevokeLaunch %s: %v", tc.id, err)
		}
		after, err := s.GetSession(ctx, tc.id)
		if err != nil {
			t.Fatalf("GetSession after %s: %v", tc.id, err)
		}
		if after.Status != tc.status || !after.QueuePaused || after.ActiveLaunchID != before.ActiveLaunchID+1 {
			t.Fatalf("%s: expected status=%s queue_paused=true active_launch_id=%d, got %+v",
				tc.id, tc.status, before.ActiveLaunchID+1, after)
		}
	}

	// 2. Idle session WITH a runtime lease must transition to stopping.
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-idle-with-lease",
		Title:     "Idle With Lease",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession idle-with-lease: %v", err)
	}
	res, err := s.ReserveLaunch(ctx, "sess-idle-with-lease")
	if err != nil {
		t.Fatalf("ReserveLaunch: %v", err)
	}
	if valid, err := s.RecordRuntimeLease(ctx, res, domain.RuntimeLease{
		SessionID:       "sess-idle-with-lease",
		LaunchAttemptID: res.LaunchAttemptID,
		PID:             5150,
		PGID:            5150,
		ProcessIdentity: "pid-5150-id",
	}); err != nil || !valid {
		t.Fatalf("RecordRuntimeLease: valid=%v err=%v", valid, err)
	}
	if _, err := s.RevokeLaunch(ctx, "sess-idle-with-lease", nil, true); err != nil {
		t.Fatalf("RevokeLaunch with lease: %v", err)
	}
	withLeaseAfter, err := s.GetSession(ctx, "sess-idle-with-lease")
	if err != nil {
		t.Fatalf("GetSession with lease: %v", err)
	}
	if withLeaseAfter.Status != domain.SessionStatusStopping || !withLeaseAfter.QueuePaused {
		t.Fatalf("expected stopping+paused when lease exists, got %+v", withLeaseAfter)
	}

	// 3. waiting_input session + pending dialog -> MarkInflightUncertain marks session interrupted and dialog expired.
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-waiting",
		Title:     "Waiting Input",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession waiting: %v", err)
	}
	if _, _, err := s.UpdateSessionRuntime(ctx, "sess-waiting", domain.SessionStatusWaitingInput, nil); err != nil {
		t.Fatalf("UpdateSessionRuntime waiting_input: %v", err)
	}
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-pending-crash",
		SessionID:   "sess-waiting",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","properties":{"decision":{"type":"string","enum":["accept","decline"]}}}`),
		PayloadJSON: json.RawMessage(`{"availableDecisions":["accept","decline"]}`),
	}); err != nil {
		t.Fatalf("OpenDialog pending: %v", err)
	}

	affected, err := s.MarkInflightUncertain(ctx)
	if err != nil {
		t.Fatalf("MarkInflightUncertain: %v", err)
	}
	// sess-idle-with-lease (stopping->interrupted) + sess-waiting (waiting_input->interrupted) + dlg-pending-crash (pending->expired) = 3
	if affected != 3 {
		t.Fatalf("expected 3 affected rows from MarkInflightUncertain, got %d", affected)
	}

	waitSnap, err := s.ReadSessionSnapshot(ctx, "sess-waiting")
	if err != nil {
		t.Fatalf("ReadSessionSnapshot waiting: %v", err)
	}
	if waitSnap.Session.Status != domain.SessionStatusInterrupted {
		t.Fatalf("expected waiting_input -> interrupted, got %q", waitSnap.Session.Status)
	}
	if len(waitSnap.Dialogs) != 1 || waitSnap.Dialogs[0].State != domain.DialogStateExpired || waitSnap.Dialogs[0].ResolvedAt == nil {
		t.Fatalf("expected pending dialog -> expired with resolved_at set, got %+v", waitSnap.Dialogs)
	}

	// Untouched idle session must remain idle.
	idleSess, err := s.GetSession(ctx, "sess-idle")
	if err != nil || idleSess.Status != domain.SessionStatusIdle {
		t.Fatalf("expected sess-idle to remain idle, got %+v err=%v", idleSess, err)
	}
}

func TestBeginDialogAnswerSchemaValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-dlg-validation",
		Title:     "Dialog Validation",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	assertDialogPendingAndNoReceipt := func(t *testing.T, reqID, cmdID string) {
		t.Helper()
		snap, err := s.ReadSessionSnapshot(ctx, "sess-dlg-validation")
		if err != nil {
			t.Fatalf("ReadSessionSnapshot: %v", err)
		}
		var found *domain.Dialog
		for i := range snap.Dialogs {
			if snap.Dialogs[i].RequestID == reqID {
				found = &snap.Dialogs[i]
				break
			}
		}
		if found == nil || found.State != domain.DialogStatePending {
			t.Fatalf("dialog %q expected pending after rejected answer, got %+v", reqID, found)
		}
		rec, err := s.LookupReceipt(ctx, cmdID, opRespondDialog, reqID, "any-hash")
		if err != nil || rec != nil {
			t.Fatalf("expected no command receipt for rejected cmd %q, got rec=%+v err=%v", cmdID, rec, err)
		}
	}

	// 1. user_input dialog: rejects {value, text} and incomplete answers, accepts valid answers + replay.
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-user-input",
		SessionID:   "sess-dlg-validation",
		Kind:        "user_input",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["answers"],"properties":{"answers":{"type":"object"}}}`),
		PayloadJSON: json.RawMessage(`{"questions":[{"id":"q1","question":"Pick one"},{"id":"q2","question":"Why?"}]}`),
	}); err != nil {
		t.Fatalf("OpenDialog user_input: %v", err)
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{"bare_value_text", `{"value":"foo","text":"foo"}`},
		{"not_an_object", `["q1"]`},
		{"null_answer", `null`},
		{"missing_q2", `{"answers":{"q1":{"answers":["a"]}}}`},
		{"extra_id", `{"answers":{"q1":{"answers":["a"]},"q2":{"answers":["b"]},"extra":{"answers":["c"]}}}`},
		{"empty_answers_slice", `{"answers":{"q1":{"answers":["a"]},"q2":{"answers":[]}}}`},
		{"empty_string_entry", `{"answers":{"q1":{"answers":["a"]},"q2":{"answers":["   "]}}}`},
		{"flat_string_value", `{"answers":{"q1":"a","q2":"b"}}`},
	} {
		cmdID := "cmd-bad-ui-" + tc.name
		if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
			CommandID:  cmdID,
			BodyHash:   "h-" + tc.name,
			SessionID:  "sess-dlg-validation",
			RequestID:  "dlg-user-input",
			AnswerJSON: json.RawMessage(tc.body),
		}); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("user_input %s: expected ErrBadRequest, got %v", tc.name, err)
		}
		assertDialogPendingAndNoReceipt(t, "dlg-user-input", cmdID)
	}

	validUI := json.RawMessage(`{"answers":{"q1":{"answers":["opt1"]},"q2":{"answers":["because"]}}}`)
	uiLease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-ui-ok",
		BodyHash:   "hash-ui-ok",
		SessionID:  "sess-dlg-validation",
		RequestID:  "dlg-user-input",
		AnswerJSON: validUI,
	})
	if err != nil || uiLease.Replayed || uiLease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid user_input BeginDialogAnswer failed: lease=%+v err=%v", uiLease, err)
	}
	uiReplay, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-ui-ok",
		BodyHash:   "hash-ui-ok",
		SessionID:  "sess-dlg-validation",
		RequestID:  "dlg-user-input",
		AnswerJSON: validUI,
	})
	if err != nil || !uiReplay.Replayed || uiReplay.Receipt.CommandID != "cmd-ui-ok" {
		t.Fatalf("valid user_input replay failed: lease=%+v err=%v", uiReplay, err)
	}

	// 2. permissions dialog: rejects {approved, decision} and bad scope, accepts {} deny + valid scope.
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-perms",
		SessionID:   "sess-dlg-validation",
		Kind:        "permissions",
		SchemaJSON:  json.RawMessage(`{"type":"object","properties":{"permissions":{"type":"object"},"scope":{"type":"string","enum":["turn","session"]}}}`),
		PayloadJSON: json.RawMessage(`{"permissions":{"fileSystem":{"write":["/tmp"]}}}`),
	}); err != nil {
		t.Fatalf("OpenDialog permissions: %v", err)
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{"approved_decision", `{"approved":true,"decision":"accept"}`},
		{"missing_scope", `{"permissions":{}}`},
		{"bad_scope", `{"permissions":{},"scope":"forever"}`},
		{"non_object_permissions", `{"permissions":[],"scope":"turn"}`},
	} {
		cmdID := "cmd-bad-perm-" + tc.name
		if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
			CommandID:  cmdID,
			BodyHash:   "h-" + tc.name,
			SessionID:  "sess-dlg-validation",
			RequestID:  "dlg-perms",
			AnswerJSON: json.RawMessage(tc.body),
		}); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("permissions %s: expected ErrBadRequest, got %v", tc.name, err)
		}
		assertDialogPendingAndNoReceipt(t, "dlg-perms", cmdID)
	}

	permDeny := json.RawMessage(`{"permissions":{},"scope":"turn"}`)
	permLease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-perm-ok",
		BodyHash:   "hash-perm-ok",
		SessionID:  "sess-dlg-validation",
		RequestID:  "dlg-perms",
		AnswerJSON: permDeny,
	})
	if err != nil || permLease.Replayed || permLease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid permissions deny failed: lease=%+v err=%v", permLease, err)
	}

	// 3. confirm/approval dialog with availableDecisions (strings + policy object).
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-confirm",
		SessionID:   "sess-dlg-validation",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","properties":{"decision":{"type":"string","enum":["accept","acceptForSession","decline","cancel"]}}}`),
		PayloadJSON: json.RawMessage(`{"command":"git status","availableDecisions":["accept","decline",{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["git","status"]}}]}`),
	}); err != nil {
		t.Fatalf("OpenDialog confirm: %v", err)
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{"approved_only", `{"approved":true}`},
		{"unknown_approve_string", `{"decision":"approve"}`},
		{"not_in_available_decisions", `{"decision":"acceptForSession"}`},
		{"wrong_policy_object", `{"decision":{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["rm","-rf"]}}}`},
	} {
		cmdID := "cmd-bad-confirm-" + tc.name
		if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
			CommandID:  cmdID,
			BodyHash:   "h-" + tc.name,
			SessionID:  "sess-dlg-validation",
			RequestID:  "dlg-confirm",
			AnswerJSON: json.RawMessage(tc.body),
		}); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("confirm %s: expected ErrBadRequest, got %v", tc.name, err)
		}
		assertDialogPendingAndNoReceipt(t, "dlg-confirm", cmdID)
	}

	policyAnswer := json.RawMessage(`{"decision":{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["git","status"]}}}`)
	confirmLease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-confirm-ok",
		BodyHash:   "hash-confirm-ok",
		SessionID:  "sess-dlg-validation",
		RequestID:  "dlg-confirm",
		AnswerJSON: policyAnswer,
	})
	if err != nil || confirmLease.Replayed || confirmLease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid policy decision failed: lease=%+v err=%v", confirmLease, err)
	}

	// 4. Arbitrary dialog with schema.required enforces required fields.
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-custom",
		SessionID:   "sess-dlg-validation",
		Kind:        "custom_form",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["token","reason"]}`),
		PayloadJSON: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatalf("OpenDialog custom: %v", err)
	}
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-custom-bad",
		BodyHash:   "hash-custom-bad",
		SessionID:  "sess-dlg-validation",
		RequestID:  "dlg-custom",
		AnswerJSON: json.RawMessage(`{"token":"abc"}`),
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for missing required field, got %v", err)
	}
	assertDialogPendingAndNoReceipt(t, "dlg-custom", "cmd-custom-bad")
	if lease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-custom-ok",
		BodyHash:   "hash-custom-ok",
		SessionID:  "sess-dlg-validation",
		RequestID:  "dlg-custom",
		AnswerJSON: json.RawMessage(`{"token":"abc","reason":"approved"}`),
	}); err != nil || lease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid custom dialog answer failed: lease=%+v err=%v", lease, err)
	}
}

func TestRecordRuntimeLeaseProtectsUnconfirmedLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-lease-guard",
		Title:     "Unconfirmed Lease Guard",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	res1, err := s.ReserveLaunch(ctx, "sess-lease-guard")
	if err != nil {
		t.Fatalf("ReserveLaunch #1: %v", err)
	}
	valid, err := s.RecordRuntimeLease(ctx, res1, domain.RuntimeLease{
		SessionID:       "sess-lease-guard",
		LaunchAttemptID: res1.LaunchAttemptID,
		PID:             1111,
		PGID:            1111,
		ProcessIdentity: "linux:1111:codex",
	})
	if err != nil || !valid {
		t.Fatalf("RecordRuntimeLease #1: valid=%v err=%v", valid, err)
	}

	// Same launch_attempt_id upsert remains allowed.
	valid, err = s.RecordRuntimeLease(ctx, res1, domain.RuntimeLease{
		SessionID:       "sess-lease-guard",
		LaunchAttemptID: res1.LaunchAttemptID,
		PID:             1111,
		PGID:            1111,
		ProcessIdentity: "linux:1111:codex-updated",
	})
	if err != nil || !valid {
		t.Fatalf("RecordRuntimeLease same launch upsert: valid=%v err=%v", valid, err)
	}

	// Mark sandbox_restart_required via AttachProject while launch=1 lease is held.
	if _, _, err := s.AttachProject(ctx, "sess-lease-guard", domain.ProjectRef{
		Name:          "repo-guard",
		CanonicalPath: "/tmp/repo-guard",
		Kind:          domain.ProjectKindRepo,
	}, false); err != nil {
		t.Fatalf("AttachProject: %v", err)
	}

	// Reserve launch=2 WITHOUT clearing launch=1 lease (simulating failed Close).
	res2, err := s.ReserveLaunch(ctx, "sess-lease-guard")
	if err != nil {
		t.Fatalf("ReserveLaunch #2: %v", err)
	}
	if res2.LaunchAttemptID == res1.LaunchAttemptID {
		t.Fatalf("expected distinct launch attempt IDs: %d vs %d", res1.LaunchAttemptID, res2.LaunchAttemptID)
	}

	// Recording launch=2 while launch=1 lease exists must return false, ErrConflict and keep launch=1 untouched.
	valid, err = s.RecordRuntimeLease(ctx, res2, domain.RuntimeLease{
		SessionID:       "sess-lease-guard",
		LaunchAttemptID: res2.LaunchAttemptID,
		PID:             2222,
		PGID:            2222,
		ProcessIdentity: "linux:2222:codex",
	})
	if valid || !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("RecordRuntimeLease #2 with existing launch #1: got valid=%v err=%v, want false + ErrConflict", valid, err)
	}

	leases, err := s.ListStaleLeases(ctx)
	if err != nil || len(leases) != 1 {
		t.Fatalf("expected 1 preserved lease, got %+v err=%v", leases, err)
	}
	if leases[0].LaunchAttemptID != res1.LaunchAttemptID || leases[0].PID != 1111 || leases[0].ProcessIdentity != "linux:1111:codex-updated" {
		t.Fatalf("existing launch=1 lease was modified: %+v", leases[0])
	}

	sess, err := s.GetSession(ctx, "sess-lease-guard")
	if err != nil || !sess.SandboxRestartRequired {
		t.Fatalf("expected sandbox_restart_required to remain true on conflicted lease record, got %+v err=%v", sess, err)
	}

	// Once launch=1 lease is explicitly cleared, launch=2 can record cleanly.
	if err := s.ClearRuntimeLease(ctx, "sess-lease-guard", res1.LaunchAttemptID); err != nil {
		t.Fatalf("ClearRuntimeLease #1: %v", err)
	}
	valid, err = s.RecordRuntimeLease(ctx, res2, domain.RuntimeLease{
		SessionID:       "sess-lease-guard",
		LaunchAttemptID: res2.LaunchAttemptID,
		PID:             2222,
		PGID:            2222,
		ProcessIdentity: "linux:2222:codex",
	})
	if err != nil || !valid {
		t.Fatalf("RecordRuntimeLease #2 after clear: valid=%v err=%v", valid, err)
	}
	leases, err = s.ListStaleLeases(ctx)
	if err != nil || len(leases) != 1 || leases[0].LaunchAttemptID != res2.LaunchAttemptID || leases[0].PID != 2222 {
		t.Fatalf("expected launch=2 lease after clear, got %+v err=%v", leases, err)
	}
}

func TestDialogPermissionsSubsetSecretAndLegacyReviewDecision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-dlg-rules",
		Title:     "Dialog Validation Rules",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	assertPendingNoReceipt := func(t *testing.T, reqID, cmdID string) {
		t.Helper()
		snap, err := s.ReadSessionSnapshot(ctx, "sess-dlg-rules")
		if err != nil {
			t.Fatalf("ReadSessionSnapshot: %v", err)
		}
		var found *domain.Dialog
		for i := range snap.Dialogs {
			if snap.Dialogs[i].RequestID == reqID {
				found = &snap.Dialogs[i]
				break
			}
		}
		if found == nil || found.State != domain.DialogStatePending {
			t.Fatalf("dialog %q expected pending, got %+v", reqID, found)
		}
		rec, err := s.LookupReceipt(ctx, cmdID, opRespondDialog, reqID, "any")
		if err != nil || rec != nil {
			t.Fatalf("expected no receipt for rejected cmd %q, got rec=%+v err=%v", cmdID, rec, err)
		}
	}

	// 1. user_input with isSecret: true -> ErrForbidden (never stored in SQLite).
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-secret",
		SessionID:   "sess-dlg-rules",
		Kind:        "user_input",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["answers"],"properties":{"answers":{"type":"object"}}}`),
		PayloadJSON: json.RawMessage(`{"questions":[{"id":"q1","question":"User"},{"id":"q2","question":"API token","isSecret":true}]}`),
	}); err != nil {
		t.Fatalf("OpenDialog secret: %v", err)
	}
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-secret-1",
		BodyHash:   "hash-secret-1",
		SessionID:  "sess-dlg-rules",
		RequestID:  "dlg-secret",
		AnswerJSON: json.RawMessage(`{"answers":{"q1":{"answers":["alice"]},"q2":{"answers":["sk-secret"]}}}`),
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for isSecret user_input dialog, got %v", err)
	}
	assertPendingNoReceipt(t, "dlg-secret", "cmd-secret-1")

	// 2. permissions dialog: rejects unknown keys & unrequested network/fileSystem paths, accepts {} and valid subset.
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-perm-subset",
		SessionID:   "sess-dlg-rules",
		Kind:        "permissions",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["permissions","scope"],"properties":{"permissions":{"type":"object"},"scope":{"type":"string","enum":["turn","session"]}}}`),
		PayloadJSON: json.RawMessage(`{"permissions":{"fileSystem":{"read":["/repo/a","/repo/b"],"write":["/tmp/out"]}}}`),
	}); err != nil {
		t.Fatalf("OpenDialog perm-subset: %v", err)
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{"unknown_top_level_key", `{"permissions":{"shell":true},"scope":"turn"}`},
		{"unrequested_network_enabled", `{"permissions":{"network":{"enabled":true}},"scope":"turn"}`},
		{"unknown_network_key", `{"permissions":{"network":{"hosts":["example.com"]}},"scope":"turn"}`},
		{"non_bool_network_enabled", `{"permissions":{"network":{"enabled":"yes"}},"scope":"turn"}`},
		{"unknown_filesystem_key", `{"permissions":{"fileSystem":{"execute":["/tmp/out"]}},"scope":"turn"}`},
		{"unrequested_write_path", `{"permissions":{"fileSystem":{"write":["/tmp/out","/etc/passwd"]}},"scope":"turn"}`},
		{"unrequested_read_path", `{"permissions":{"fileSystem":{"read":["/etc/hosts"]}},"scope":"turn"}`},
		{"write_path_requested_as_read", `{"permissions":{"fileSystem":{"read":["/tmp/out"]}},"scope":"turn"}`},
		{"non_array_read_paths", `{"permissions":{"fileSystem":{"read":"/repo/a"}},"scope":"turn"}`},
		{"empty_string_path", `{"permissions":{"fileSystem":{"read":[""]}},"scope":"turn"}`},
	} {
		cmdID := "cmd-perm-bad-" + tc.name
		if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
			CommandID:  cmdID,
			BodyHash:   "h-" + tc.name,
			SessionID:  "sess-dlg-rules",
			RequestID:  "dlg-perm-subset",
			AnswerJSON: json.RawMessage(tc.body),
		}); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("permissions %s: expected ErrBadRequest, got %v", tc.name, err)
		}
		assertPendingNoReceipt(t, "dlg-perm-subset", cmdID)
	}

	// Valid strict subset succeeds.
	subsetLease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-perm-subset-ok",
		BodyHash:   "hash-perm-subset-ok",
		SessionID:  "sess-dlg-rules",
		RequestID:  "dlg-perm-subset",
		AnswerJSON: json.RawMessage(`{"permissions":{"fileSystem":{"read":["/repo/a"]},"network":{"enabled":false}},"scope":"turn"}`),
	})
	if err != nil || subsetLease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid permissions subset failed: lease=%+v err=%v", subsetLease, err)
	}

	// Permissions dialog requesting network.enabled=true allows granting network.enabled=true and {} deny.
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-perm-net",
		SessionID:   "sess-dlg-rules",
		Kind:        "permissions",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["permissions","scope"],"properties":{"permissions":{"type":"object"},"scope":{"type":"string","enum":["turn","session"]}}}`),
		PayloadJSON: json.RawMessage(`{"permissions":{"network":{"enabled":true}}}`),
	}); err != nil {
		t.Fatalf("OpenDialog perm-net: %v", err)
	}
	if lease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-perm-net-ok",
		BodyHash:   "hash-perm-net-ok",
		SessionID:  "sess-dlg-rules",
		RequestID:  "dlg-perm-net",
		AnswerJSON: json.RawMessage(`{"permissions":{"network":{"enabled":true}},"scope":"session"}`),
	}); err != nil || lease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid requested network.enabled=true failed: lease=%+v err=%v", lease, err)
	}

	const requestedRules = `{"fileSystem":{"entries":[{"access":"read","path":{"type":"path","path":"/repo/a"}},{"access":"deny","path":{"type":"glob_pattern","pattern":"/repo/a/**/.env"}}],"globScanMaxDepth":3}}`
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID: "perm-rules", SessionID: "sess-dlg-rules", Kind: "permissions",
		PayloadJSON: json.RawMessage(`{"permissions":` + requestedRules + `}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		RequestID: "perm-rules", SessionID: "sess-dlg-rules", CommandID: "drops-denial", BodyHash: "any",
		AnswerJSON: json.RawMessage(`{"permissions":{"fileSystem":{"entries":[{"access":"read","path":{"type":"path","path":"/repo/a"}}],"globScanMaxDepth":3}},"scope":"turn"}`),
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected dropping a denial to fail: %v", err)
	}
	assertPendingNoReceipt(t, "perm-rules", "drops-denial")
	if lease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		RequestID: "perm-rules", SessionID: "sess-dlg-rules", CommandID: "file-system-rules",
		AnswerJSON: json.RawMessage(`{"permissions":` + requestedRules + `,"scope":"turn"}`),
	}); err != nil || lease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("exact permissions request: %+v %v", lease, err)
	}

	// 3. Legacy ReviewDecision ("approved", "approved_for_session", "abort", {"denied":{"rejection":"..."}}).
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-legacy-approved",
		SessionID:   "sess-dlg-rules",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["decision"],"properties":{"decision":{"enum":["approved","approved_for_session","abort",{"denied":{"rejection":""}}]}}}`),
		PayloadJSON: json.RawMessage(`{"availableDecisions":["approved","approved_for_session","abort",{"denied":{"rejection":""}}]}`),
	}); err != nil {
		t.Fatalf("OpenDialog legacy-approved: %v", err)
	}

	// v2 decision "accept" must be rejected when availableDecisions only has legacy values.
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-legacy-v2-bad",
		BodyHash:   "h-v2-bad",
		SessionID:  "sess-dlg-rules",
		RequestID:  "dlg-legacy-approved",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for v2 accept on legacy dialog, got %v", err)
	}
	// Malformed legacy denied object must be rejected.
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-legacy-denied-bad",
		BodyHash:   "h-denied-bad",
		SessionID:  "sess-dlg-rules",
		RequestID:  "dlg-legacy-approved",
		AnswerJSON: json.RawMessage(`{"decision":{"denied":{"rejection":123}}}`),
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for malformed legacy denied object, got %v", err)
	}
	assertPendingNoReceipt(t, "dlg-legacy-approved", "cmd-legacy-denied-bad")

	// Valid legacy "approved" succeeds.
	if lease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-legacy-approved-ok",
		BodyHash:   "h-legacy-approved-ok",
		SessionID:  "sess-dlg-rules",
		RequestID:  "dlg-legacy-approved",
		AnswerJSON: json.RawMessage(`{"decision":"approved"}`),
	}); err != nil || lease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid legacy approved failed: lease=%+v err=%v", lease, err)
	}

	// Valid legacy {"denied":{"rejection":"no"}} succeeds when template is in availableDecisions.
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-legacy-denied",
		SessionID:   "sess-dlg-rules",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["decision"],"properties":{"decision":{"enum":["approved","approved_for_session","abort",{"denied":{"rejection":""}}]}}}`),
		PayloadJSON: json.RawMessage(`{"availableDecisions":["approved","approved_for_session","abort",{"denied":{"rejection":""}}]}`),
	}); err != nil {
		t.Fatalf("OpenDialog legacy-denied: %v", err)
	}
	if lease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-legacy-denied-ok",
		BodyHash:   "h-legacy-denied-ok",
		SessionID:  "sess-dlg-rules",
		RequestID:  "dlg-legacy-denied",
		AnswerJSON: json.RawMessage(`{"decision":{"denied":{"rejection":"no"}}}`),
	}); err != nil || lease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid legacy denied object failed: lease=%+v err=%v", lease, err)
	}

	// Legacy {"denied":{"rejection":"no"}} via schema_json.properties.decision.enum (without availableDecisions).
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-legacy-enum",
		SessionID:   "sess-dlg-rules",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["decision"],"properties":{"decision":{"enum":["approved","abort","denied"]}}}`),
		PayloadJSON: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatalf("OpenDialog legacy-enum: %v", err)
	}
	if lease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-legacy-enum-ok",
		BodyHash:   "h-legacy-enum-ok",
		SessionID:  "sess-dlg-rules",
		RequestID:  "dlg-legacy-enum",
		AnswerJSON: json.RawMessage(`{"decision":{"denied":{"rejection":"nope"}}}`),
	}); err != nil || lease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid legacy denied via schema enum failed: lease=%+v err=%v", lease, err)
	}
}

func TestCompleteRootTurnAtomicCommitRollbackAndCrashRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("commits pause, terminal turn, result projection, and status atomically without post-crash interruption", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		meta, err := s.NodeMeta(ctx)
		if err != nil {
			t.Fatalf("NodeMeta: %v", err)
		}
		if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: "sess-atomic-ok",
			Title:     "Atomic Complete",
			Harness:   "codex",
		}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, _, err := s.UpdateSessionRuntime(ctx, "sess-atomic-ok", domain.SessionStatusRunning, nil); err != nil {
			t.Fatalf("UpdateSessionRuntime(running): %v", err)
		}
		startedRaw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted})
		msgRaw, _ := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "All checks green",
		})
		if _, err := s.AppendEvents(ctx, "sess-atomic-ok", []domain.NewStreamEvent{
			{StreamID: "root", TurnID: "turn-1", Kind: domain.StreamEventKindTurn, PayloadJSON: startedRaw},
			{StreamID: "root", TurnID: "turn-1", Kind: domain.StreamEventKindMessage, PayloadJSON: msgRaw},
		}); err != nil {
			t.Fatalf("AppendEvents: %v", err)
		}

		doneRaw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
		updated, events, err := s.CompleteRootTurn(ctx, "sess-atomic-ok", domain.NewStreamEvent{
			StreamID: "root", TurnID: "turn-1", Kind: domain.StreamEventKindTurn, PayloadJSON: doneRaw,
		}, domain.SessionStatusIdle, true)
		if err != nil {
			t.Fatalf("CompleteRootTurn: %v", err)
		}
		if updated.Status != domain.SessionStatusIdle || !updated.QueuePaused {
			t.Fatalf("updated session = (%s, paused=%v), want (idle, true)", updated.Status, updated.QueuePaused)
		}
		if len(events) != 3 {
			t.Fatalf("expected 3 atomic events [queue, turn, session], got %d", len(events))
		}
		if events[0].Kind != domain.StreamEventKindQueue ||
			events[1].Kind != domain.StreamEventKindTurn ||
			events[2].Kind != domain.StreamEventKindSession ||
			!(events[0].Seq < events[1].Seq && events[1].Seq < events[2].Seq) {
			t.Fatalf("unexpected event kinds/order: %+v", events)
		}

		sum, err := s.GetShellSession(ctx, meta.NodeID, "sess-atomic-ok")
		if err != nil {
			t.Fatalf("GetShellSession: %v", err)
		}
		if sum.Status != domain.SessionStatusIdle || !sum.QueuePaused || sum.Result == nil ||
			sum.Result.Status != domain.SessionResultStatusCompleted || sum.Result.Text != "All checks green" {
			t.Fatalf("unexpected shell summary after atomic commit: %+v", sum)
		}

		// Post-commit crash recovery must not flip the completed session back to interrupted.
		affected, err := s.MarkInflightUncertain(ctx)
		if err != nil {
			t.Fatalf("MarkInflightUncertain: %v", err)
		}
		if affected != 0 {
			t.Fatalf("expected 0 affected rows after completed turn, got %d", affected)
		}
		snap, err := s.ReadSessionSnapshot(ctx, "sess-atomic-ok")
		if err != nil {
			t.Fatalf("ReadSessionSnapshot: %v", err)
		}
		if snap.Session.Status != domain.SessionStatusIdle {
			t.Fatalf("session status after crash recovery = %s, want idle", snap.Session.Status)
		}
	})

	t.Run("rolls back pause, terminal turn, and result projection when status update fails", func(t *testing.T) {
		t.Parallel()
		s := openTestStore(t)
		meta, err := s.NodeMeta(ctx)
		if err != nil {
			t.Fatalf("NodeMeta: %v", err)
		}
		if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: "sess-atomic-rb",
			Title:     "Atomic Rollback",
			Harness:   "codex",
		}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, _, err := s.UpdateSessionRuntime(ctx, "sess-atomic-rb", domain.SessionStatusRunning, nil); err != nil {
			t.Fatalf("UpdateSessionRuntime(running): %v", err)
		}
		startedRaw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted})
		msgRaw, _ := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Pending result",
		})
		if _, err := s.AppendEvents(ctx, "sess-atomic-rb", []domain.NewStreamEvent{
			{StreamID: "root", TurnID: "turn-rb", Kind: domain.StreamEventKindTurn, PayloadJSON: startedRaw},
			{StreamID: "root", TurnID: "turn-rb", Kind: domain.StreamEventKindMessage, PayloadJSON: msgRaw},
		}); err != nil {
			t.Fatalf("AppendEvents: %v", err)
		}

		beforeSnap, err := s.ReadSessionSnapshot(ctx, "sess-atomic-rb")
		if err != nil {
			t.Fatalf("ReadSessionSnapshot before: %v", err)
		}

		// Fail the second write (status transition on sessions) inside the transaction.
		if _, err := s.writer.ExecContext(ctx, `
			CREATE TRIGGER fail_status_update_test
			BEFORE UPDATE OF status ON sessions
			WHEN NEW.id = 'sess-atomic-rb' AND NEW.status = 'idle'
			BEGIN
				SELECT RAISE(ABORT, 'injected status update failure');
			END;
		`); err != nil {
			t.Fatalf("create trigger: %v", err)
		}

		doneRaw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
		if _, _, err := s.CompleteRootTurn(ctx, "sess-atomic-rb", domain.NewStreamEvent{
			StreamID: "root", TurnID: "turn-rb", Kind: domain.StreamEventKindTurn, PayloadJSON: doneRaw,
		}, domain.SessionStatusIdle, true); err == nil {
			t.Fatal("expected CompleteRootTurn to fail under injected trigger")
		}

		if _, err := s.writer.ExecContext(ctx, `DROP TRIGGER fail_status_update_test`); err != nil {
			t.Fatalf("drop trigger: %v", err)
		}

		afterFailSnap, err := s.ReadSessionSnapshot(ctx, "sess-atomic-rb")
		if err != nil {
			t.Fatalf("ReadSessionSnapshot after failed tx: %v", err)
		}
		if afterFailSnap.Session.Status != domain.SessionStatusRunning || afterFailSnap.Session.QueuePaused {
			t.Fatalf("rolled-back session mutated: status=%s paused=%v", afterFailSnap.Session.Status, afterFailSnap.Session.QueuePaused)
		}
		if len(afterFailSnap.Events) != len(beforeSnap.Events) {
			t.Fatalf("rolled-back tx persisted events: before=%d after=%d", len(beforeSnap.Events), len(afterFailSnap.Events))
		}
		sumAfterFail, err := s.GetShellSession(ctx, meta.NodeID, "sess-atomic-rb")
		if err != nil {
			t.Fatalf("GetShellSession after rollback: %v", err)
		}
		if sumAfterFail.Result != nil && sumAfterFail.Result.Status == domain.SessionResultStatusCompleted {
			t.Fatalf("rolled-back tx leaked completed result projection: %+v", sumAfterFail.Result)
		}

		// Positive control: once the failure clears, the same completion commits cleanly.
		updated, events, err := s.CompleteRootTurn(ctx, "sess-atomic-rb", domain.NewStreamEvent{
			StreamID: "root", TurnID: "turn-rb", Kind: domain.StreamEventKindTurn, PayloadJSON: doneRaw,
		}, domain.SessionStatusIdle, true)
		if err != nil || updated.Status != domain.SessionStatusIdle || !updated.QueuePaused || len(events) != 3 {
			t.Fatalf("positive control CompleteRootTurn failed: sess=%+v events=%d err=%v", updated, len(events), err)
		}
	})
}
