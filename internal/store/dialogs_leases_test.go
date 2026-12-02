package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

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
	if _, err := s.FinishDialogAnswer(ctx, "req-A", lease1.Attempt.AttemptID, domain.DialogStateAnswered, ""); err != nil {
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

	// RevokeLaunchAndPause invalidates in-flight LaunchReservation,
	// and on an idle session with NO lease keeps status=idle (F4).
	res2, err := s.ReserveLaunch(ctx, "sess-lease")
	if err != nil {
		t.Fatalf("ReserveLaunch #2: %v", err)
	}
	stopEv, err := s.RevokeLaunchAndPause(ctx, "sess-lease")
	if err != nil {
		t.Fatalf("RevokeLaunchAndPause: %v", err)
	}
	if stopEv.Kind != domain.StreamEventKindSession {
		t.Fatalf("expected session event from RevokeLaunchAndPause, got %+v", stopEv)
	}

	sess, err := s.GetSession(ctx, "sess-lease")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if !sess.QueuePaused || sess.Status != domain.SessionStatusIdle || sess.ActiveLaunchID == res2.LaunchAttemptID {
		t.Fatalf("unexpected idle session after RevokeLaunchAndPause without lease: %+v", sess)
	}

	valid, err = s.RecordRuntimeLease(ctx, res2, domain.RuntimeLease{
		SessionID:       "sess-lease",
		LaunchAttemptID: res2.LaunchAttemptID,
		PID:             4243,
		PGID:            4243,
	})
	if err != nil || valid {
		t.Fatalf("expected stillValid=false after RevokeLaunchAndPause, got valid=%v err=%v", valid, err)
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

func TestHardeningF4_RevokeLaunchAndPauseAndCrashRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	// 1. Non-blocking statuses without a lease must keep their status on RevokeLaunchAndPause.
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
		if _, err := s.RevokeLaunchAndPause(ctx, tc.id); err != nil {
			t.Fatalf("RevokeLaunchAndPause %s: %v", tc.id, err)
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
	if _, err := s.RevokeLaunchAndPause(ctx, "sess-idle-with-lease"); err != nil {
		t.Fatalf("RevokeLaunchAndPause with lease: %v", err)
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

func TestHardeningF7_BeginDialogAnswerSchemaValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-f7",
		Title:     "Dialog Validation",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	assertDialogPendingAndNoReceipt := func(t *testing.T, reqID, cmdID string) {
		t.Helper()
		snap, err := s.ReadSessionSnapshot(ctx, "sess-f7")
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
		SessionID:   "sess-f7",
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
		{"empty_answers_slice", `{"answers":{"q1":{"answers":["a"]},"q2":{"answers":[]}}}`},
		{"empty_string_entry", `{"answers":{"q1":{"answers":["a"]},"q2":{"answers":["   "]}}}`},
		{"flat_string_value", `{"answers":{"q1":"a","q2":"b"}}`},
	} {
		cmdID := "cmd-bad-ui-" + tc.name
		if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
			CommandID:  cmdID,
			BodyHash:   "h-" + tc.name,
			SessionID:  "sess-f7",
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
		SessionID:  "sess-f7",
		RequestID:  "dlg-user-input",
		AnswerJSON: validUI,
	})
	if err != nil || uiLease.Replayed || uiLease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid user_input BeginDialogAnswer failed: lease=%+v err=%v", uiLease, err)
	}
	uiReplay, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-ui-ok",
		BodyHash:   "hash-ui-ok",
		SessionID:  "sess-f7",
		RequestID:  "dlg-user-input",
		AnswerJSON: validUI,
	})
	if err != nil || !uiReplay.Replayed || uiReplay.Receipt.CommandID != "cmd-ui-ok" {
		t.Fatalf("valid user_input replay failed: lease=%+v err=%v", uiReplay, err)
	}

	// 2. permissions dialog: rejects {approved, decision} and bad scope, accepts {} deny + valid scope.
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-perms",
		SessionID:   "sess-f7",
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
			SessionID:  "sess-f7",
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
		SessionID:  "sess-f7",
		RequestID:  "dlg-perms",
		AnswerJSON: permDeny,
	})
	if err != nil || permLease.Replayed || permLease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid permissions deny failed: lease=%+v err=%v", permLease, err)
	}

	// 3. confirm/approval dialog with availableDecisions (strings + policy object).
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-confirm",
		SessionID:   "sess-f7",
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
			SessionID:  "sess-f7",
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
		SessionID:  "sess-f7",
		RequestID:  "dlg-confirm",
		AnswerJSON: policyAnswer,
	})
	if err != nil || confirmLease.Replayed || confirmLease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid policy decision failed: lease=%+v err=%v", confirmLease, err)
	}

	// 4. Arbitrary dialog with schema.required enforces required fields.
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-custom",
		SessionID:   "sess-f7",
		Kind:        "custom_form",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["token","reason"]}`),
		PayloadJSON: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatalf("OpenDialog custom: %v", err)
	}
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-custom-bad",
		BodyHash:   "hash-custom-bad",
		SessionID:  "sess-f7",
		RequestID:  "dlg-custom",
		AnswerJSON: json.RawMessage(`{"token":"abc"}`),
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for missing required field, got %v", err)
	}
	assertDialogPendingAndNoReceipt(t, "dlg-custom", "cmd-custom-bad")
	if lease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-custom-ok",
		BodyHash:   "hash-custom-ok",
		SessionID:  "sess-f7",
		RequestID:  "dlg-custom",
		AnswerJSON: json.RawMessage(`{"token":"abc","reason":"approved"}`),
	}); err != nil || lease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid custom dialog answer failed: lease=%+v err=%v", lease, err)
	}
}
