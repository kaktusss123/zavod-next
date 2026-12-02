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
		SchemaJSON:  json.RawMessage(`{"type":"boolean"}`),
		PayloadJSON: json.RawMessage(`{"message":"Allow A?"}`),
	}); err != nil {
		t.Fatalf("OpenDialog req-A: %v", err)
	}
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "req-B",
		SessionID:   "sess-dlg",
		StreamID:    "root",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"boolean"}`),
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
		AnswerJSON: json.RawMessage(`{"approved":true}`),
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
		AnswerJSON: json.RawMessage(`{"approved":true}`),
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
		AnswerJSON: json.RawMessage(`{"approved":false}`),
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
		AnswerJSON: json.RawMessage(`{"approved":true}`),
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict answering cancelled dialog with new command_id, got %v", err)
	}

	// Answering nonexistent dialog -> ErrNotFound.
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-dlg-3",
		BodyHash:   "hash-allow",
		SessionID:  "sess-dlg",
		RequestID:  "req-missing",
		AnswerJSON: json.RawMessage(`{"approved":true}`),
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
	})
	if err != nil || !valid {
		t.Fatalf("RecordRuntimeLease #1: valid=%v err=%v", valid, err)
	}

	leases, err := s.ListStaleLeases(ctx)
	if err != nil || len(leases) != 1 || leases[0].PID != 4242 || leases[0].LaunchAttemptID != res1.LaunchAttemptID {
		t.Fatalf("ListStaleLeases: %+v err=%v", leases, err)
	}

	if err := s.ClearRuntimeLease(ctx, "sess-lease", res1.LaunchAttemptID); err != nil {
		t.Fatalf("ClearRuntimeLease: %v", err)
	}
	leases, err = s.ListStaleLeases(ctx)
	if err != nil || len(leases) != 0 {
		t.Fatalf("expected 0 leases after ClearRuntimeLease, got %+v err=%v", leases, err)
	}

	// RevokeLaunchAndPause invalidates in-flight LaunchReservation.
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
	if !sess.QueuePaused || sess.Status != domain.SessionStatusStopping || sess.ActiveLaunchID == res2.LaunchAttemptID {
		t.Fatalf("unexpected session after RevokeLaunchAndPause: %+v", sess)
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
