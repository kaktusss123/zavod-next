package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSessionSnoozeLifecycleAndValidation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	st, err := Open(ctx, ":memory:", WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-snooze-1",
		Title:     "Snooze lifecycle",
		Harness:   "pi",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := created.Session.ID

	// 1. Timed snooze persists in GetSession and ListShellSnapshot.
	until := now.Add(2 * time.Hour)
	patched, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sid,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &until},
	})
	if err != nil {
		t.Fatalf("PatchSession(timed): %v", err)
	}
	if patched.SnoozedUntil == nil || !patched.SnoozedUntil.Equal(until) || patched.SnoozeIndefinite {
		t.Fatalf("unexpected timed snooze session: %+v", patched)
	}

	snap, err := st.ListShellSnapshot(ctx)
	if err != nil {
		t.Fatalf("ListShellSnapshot: %v", err)
	}
	if len(snap.Items) != 1 || snap.Items[0].SnoozedUntil == nil || !snap.Items[0].SnoozedUntil.Equal(until) {
		t.Fatalf("unexpected shell snapshot timed snooze: %+v", snap.Items)
	}

	// 2. Indefinite snooze clears SnoozedUntil and sets SnoozeIndefinite.
	patched, _, err = st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sid,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
	})
	if err != nil {
		t.Fatalf("PatchSession(forever): %v", err)
	}
	if !patched.SnoozeIndefinite || patched.SnoozedUntil != nil {
		t.Fatalf("unexpected forever snooze session: %+v", patched)
	}

	// 3. Archiving clears active snooze, and snoozing an archived session is rejected.
	archivedTrue := true
	archivedSess, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sid,
		Archived:  &archivedTrue,
	})
	if err != nil {
		t.Fatalf("PatchSession(archive): %v", err)
	}
	if archivedSess.SnoozeIndefinite || archivedSess.SnoozedUntil != nil {
		t.Fatalf("archiving must clear snooze, got %+v", archivedSess)
	}
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sid,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("snoozing archived session err = %v, want ErrConflict", err)
	}

	// Restore and test validation errors.
	archivedFalse := false
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sid,
		Archived:  &archivedFalse,
	}); err != nil {
		t.Fatalf("PatchSession(unarchive): %v", err)
	}

	past := now.Add(-time.Minute)
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sid,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &past},
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("past timed snooze err = %v, want ErrBadRequest", err)
	}

	tooFar := now.Add(domain.MaxSessionSnoozeDuration + time.Hour)
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sid,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &tooFar},
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("too-far timed snooze err = %v, want ErrBadRequest", err)
	}
}

func TestSessionSnoozeAutoWakeAndExpiry(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	st, err := Open(ctx, ":memory:", WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	createAndSnooze := func(id string, status domain.SessionStatus) {
		t.Helper()
		if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: id,
			Title:     id,
			Harness:   "pi",
		}); err != nil {
			t.Fatalf("CreateSession(%s): %v", id, err)
		}
		if status != "" {
			if _, _, err := st.UpdateSessionRuntime(ctx, id, status, nil); err != nil {
				t.Fatalf("UpdateSessionRuntime(%s): %v", id, err)
			}
		}
		if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
			SessionID: id,
			Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
		}); err != nil {
			t.Fatalf("PatchSession(snooze %s): %v", id, err)
		}
	}

	// 1. Transition running -> waiting_input wakes snoozed session.
	createAndSnooze("s-wait", domain.SessionStatusRunning)
	sess, _, err := st.UpdateSessionRuntime(ctx, "s-wait", domain.SessionStatusWaitingInput, nil)
	if err != nil {
		t.Fatalf("UpdateSessionRuntime(waiting_input): %v", err)
	}
	if sess.SnoozeIndefinite || sess.SnoozedUntil != nil {
		t.Fatalf("expected running->waiting_input to auto-wake, got %+v", sess)
	}

	// 2. Session already in error when manually snoozed STAYS snoozed on redundant error update.
	createAndSnooze("s-already-err", domain.SessionStatusError)
	sess, _, err = st.UpdateSessionRuntime(ctx, "s-already-err", domain.SessionStatusError, nil)
	if err != nil {
		t.Fatalf("UpdateSessionRuntime(redundant error): %v", err)
	}
	if !sess.SnoozeIndefinite {
		t.Fatalf("expected already-error snoozed session to stay snoozed, got %+v", sess)
	}

	// 2b. Transition waiting_input -> error IS a new attention status and wakes the session.
	createAndSnooze("s-wait-to-err", domain.SessionStatusWaitingInput)
	sess, _, err = st.UpdateSessionRuntime(ctx, "s-wait-to-err", domain.SessionStatusError, nil)
	if err != nil {
		t.Fatalf("UpdateSessionRuntime(waiting_input->error): %v", err)
	}
	if sess.SnoozeIndefinite || sess.SnoozedUntil != nil {
		t.Fatalf("expected waiting_input->error to auto-wake, got %+v", sess)
	}

	// 2c. FinalizeRuntime crashing into error without a terminal turn event wakes the session.
	createAndSnooze("s-crash", domain.SessionStatusRunning)
	launch, err := st.ReserveLaunch(ctx, "s-crash")
	if err != nil {
		t.Fatalf("ReserveLaunch(s-crash): %v", err)
	}
	if _, err := st.FinalizeRuntime(ctx, domain.RuntimeFinalization{
		SessionID:       "s-crash",
		ConfirmedLaunch: launch.LaunchAttemptID,
		Status:          domain.SessionStatusError,
	}); err != nil {
		t.Fatalf("FinalizeRuntime(s-crash): %v", err)
	}
	crashSess, err := st.GetSession(ctx, "s-crash")
	if err != nil {
		t.Fatalf("GetSession(s-crash): %v", err)
	}
	if crashSess.SnoozeIndefinite || crashSess.SnoozedUntil != nil {
		t.Fatalf("expected FinalizeRuntime error transition to auto-wake, got %+v", crashSess)
	}

	// 2d. Live root TurnStatusFailed wakes a snoozed session even without status change.
	createAndSnooze("s-turn-fail", domain.SessionStatusRunning)
	rawTurnFail, err := json.Marshal(domain.TurnEventPayload{
		Kind:         domain.StreamEventKindTurn,
		Status:       domain.TurnStatusFailed,
		ErrorMessage: "boom",
	})
	if err != nil {
		t.Fatalf("json.Marshal(turn failed): %v", err)
	}
	if _, err := st.AppendEvents(ctx, "s-turn-fail", []domain.NewStreamEvent{{
		StreamID:    rootStreamID("s-turn-fail"),
		TurnID:      "turn-fail-1",
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: rawTurnFail,
	}}); err != nil {
		t.Fatalf("AppendEvents(turn failed): %v", err)
	}
	failTurnSess, err := st.GetSession(ctx, "s-turn-fail")
	if err != nil {
		t.Fatalf("GetSession(s-turn-fail): %v", err)
	}
	if failTurnSess.SnoozeIndefinite || failTurnSess.SnoozedUntil != nil {
		t.Fatalf("expected live failed root turn to auto-wake, got %+v", failTurnSess)
	}

	// 3. Opening a dialog wakes a snoozed session.
	createAndSnooze("s-dlg", domain.SessionStatusRunning)
	if _, err := st.OpenDialog(ctx, domain.Dialog{
		RequestID: "req-wake-snooze",
		SessionID: "s-dlg",
		Kind:      "confirm",
	}); err != nil {
		t.Fatalf("OpenDialog: %v", err)
	}
	dlgSess, err := st.GetSession(ctx, "s-dlg")
	if err != nil {
		t.Fatalf("GetSession(s-dlg): %v", err)
	}
	if dlgSess.SnoozeIndefinite || dlgSess.SnoozedUntil != nil {
		t.Fatalf("expected OpenDialog to wake snoozed session, got %+v", dlgSess)
	}

	// 4. Fixed-width UTC ordering & WakeExpiredSnoozes (10:00:00.500Z vs 10:00:01.000Z).
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "s-exp-1",
		Title:     "exp1",
		Harness:   "pi",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "s-exp-2",
		Title:     "exp2",
		Harness:   "pi",
	}); err != nil {
		t.Fatal(err)
	}
	t1 := now.Add(500 * time.Millisecond)
	t2 := now.Add(time.Second)
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-exp-1",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &t1},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-exp-2",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &t2},
	}); err != nil {
		t.Fatal(err)
	}

	next, err := st.NextSnoozeExpiry(ctx)
	if err != nil || next == nil || !next.Equal(t1) {
		t.Fatalf("NextSnoozeExpiry = (%v, %v), want %v", next, err, t1)
	}

	// Advance clock to t1 (500ms): GetSession already suppresses expired snooze before WakeExpiredSnoozes runs.
	now = t1
	s1BeforeWake, err := st.GetSession(ctx, "s-exp-1")
	if err != nil {
		t.Fatalf("GetSession(s-exp-1 before wake): %v", err)
	}
	if s1BeforeWake.SnoozedUntil != nil {
		t.Fatalf("expected GetSession to omit expired snooze, got %+v", s1BeforeWake)
	}

	evs, err := st.WakeExpiredSnoozes(ctx)
	if err != nil {
		t.Fatalf("WakeExpiredSnoozes: %v", err)
	}
	if len(evs) != 1 || evs[0].SessionID != "s-exp-1" {
		t.Fatalf("expected only s-exp-1 woken, got %+v", evs)
	}
	s1, _ := st.GetSession(ctx, "s-exp-1")
	s2, _ := st.GetSession(ctx, "s-exp-2")
	if s1.SnoozedUntil != nil || s2.SnoozedUntil == nil || !s2.SnoozedUntil.Equal(t2) {
		t.Fatalf("unexpected post-wake state: s1=%+v s2=%+v", s1, s2)
	}
}

func TestSessionSnoozeClearsOnAcceptedUserActivity(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	st, err := Open(ctx, ":memory:", WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	createAndSnooze := func(id string, timed bool) {
		t.Helper()
		if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: id,
			Title:     id,
			Harness:   "pi",
		}); err != nil {
			t.Fatalf("CreateSession(%s): %v", id, err)
		}
		patch := &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever}
		if timed {
			until := now.Add(2 * time.Hour)
			patch = &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &until}
		}
		if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
			SessionID: id,
			Snooze:    patch,
		}); err != nil {
			t.Fatalf("PatchSession(snooze %s): %v", id, err)
		}
	}

	assertUnsnoozed := func(id string) {
		t.Helper()
		sess, err := st.GetSession(ctx, id)
		if err != nil {
			t.Fatalf("GetSession(%s): %v", id, err)
		}
		if sess.SnoozeIndefinite || sess.SnoozedUntil != nil {
			t.Fatalf("expected %s to be unsnoozed, got %+v", id, sess)
		}
		summary, err := st.GetShellSession(ctx, "local", id)
		if err != nil {
			t.Fatalf("GetShellSession(%s): %v", id, err)
		}
		if summary.SnoozeIndefinite || summary.SnoozedUntil != nil {
			t.Fatalf("expected shell summary for %s to be unsnoozed, got %+v", id, summary)
		}
	}

	// 1. Direct input wakes an indefinitely snoozed session.
	createAndSnooze("s-direct-forever", false)
	if _, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		SessionID: "s-direct-forever",
		StreamID:  rootStreamID("s-direct-forever"),
		TurnID:    "turn-1",
		Mode:      domain.InputModeSend,
		Text:      "wake up",
		CommandID: "cmd-direct-1",
		BodyHash:  "hash-direct-1",
	}); err != nil {
		t.Fatalf("BeginDirectInput: %v", err)
	}
	assertUnsnoozed("s-direct-forever")

	// 2. Direct input wakes a timed-snoozed session too; rejected input leaves snooze intact.
	createAndSnooze("s-direct-timed", true)
	if _, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		SessionID: "s-direct-timed",
		StreamID:  rootStreamID("s-direct-timed"),
		TurnID:    "turn-bad",
		Mode:      domain.InputModeSend,
		QueuedMessage: &domain.SteerQueuedMessageRef{
			ID:      "missing",
			Version: 1,
		},
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("BeginDirectInput(invalid) err = %v, want ErrBadRequest", err)
	}
	stillSnoozed, err := st.GetSession(ctx, "s-direct-timed")
	if err != nil {
		t.Fatalf("GetSession(s-direct-timed): %v", err)
	}
	if stillSnoozed.SnoozedUntil == nil {
		t.Fatalf("rejected direct input must not clear snooze, got %+v", stillSnoozed)
	}
	if _, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		SessionID: "s-direct-timed",
		StreamID:  rootStreamID("s-direct-timed"),
		TurnID:    "turn-2",
		Mode:      domain.InputModeSend,
		Text:      "resume now",
		CommandID: "cmd-direct-2",
		BodyHash:  "hash-direct-2",
	}); err != nil {
		t.Fatalf("BeginDirectInput(timed): %v", err)
	}
	assertUnsnoozed("s-direct-timed")

	// 3. EnqueueMessage wakes a snoozed session.
	createAndSnooze("s-enqueue", false)
	if _, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		SessionID: "s-enqueue",
		Text:      "queued message",
		CommandID: "cmd-enq-1",
		BodyHash:  "hash-enq-1",
	}); err != nil {
		t.Fatalf("EnqueueMessage: %v", err)
	}
	assertUnsnoozed("s-enqueue")

	// 4. Resuming a paused queue with runnable messages wakes a snoozed session.
	createAndSnooze("s-resume-queue", false)
	if _, err := st.SetQueuePaused(ctx, "s-resume-queue", true); err != nil {
		t.Fatalf("SetQueuePaused(true): %v", err)
	}
	if _, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		SessionID: "s-resume-queue",
		Text:      "paused item",
	}); err != nil {
		t.Fatalf("EnqueueMessage(paused): %v", err)
	}
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-resume-queue",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
	}); err != nil {
		t.Fatalf("re-snooze s-resume-queue: %v", err)
	}
	if _, err := st.SetQueuePaused(ctx, "s-resume-queue", false); err != nil {
		t.Fatalf("SetQueuePaused(false): %v", err)
	}
	assertUnsnoozed("s-resume-queue")

	// 5. Answering a pending dialog wakes a manually re-snoozed session.
	createAndSnooze("s-dialog-answer", false)
	if _, err := st.OpenDialog(ctx, domain.Dialog{
		RequestID: "req-ans-1",
		SessionID: "s-dialog-answer",
		StreamID:  rootStreamID("s-dialog-answer"),
		Kind:      "confirm",
		State:     domain.DialogStatePending,
	}); err != nil {
		t.Fatalf("OpenDialog: %v", err)
	}
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-dialog-answer",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
	}); err != nil {
		t.Fatalf("re-snooze s-dialog-answer: %v", err)
	}
	if _, err := st.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		SessionID:  "s-dialog-answer",
		RequestID:  "req-ans-1",
		AnswerJSON: json.RawMessage(`{"decision":"allow"}`),
		CommandID:  "cmd-dlg-1",
		BodyHash:   "hash-dlg-1",
	}); err != nil {
		t.Fatalf("BeginDialogAnswer: %v", err)
	}
	assertUnsnoozed("s-dialog-answer")

	// 6. Editing a queued message (queued -> queued) and oversized -> queued both wake a snoozed session.
	createAndSnooze("s-edit-queue", false)
	qMsg, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		SessionID: "s-edit-queue",
		Text:      "initial queued",
	})
	if err != nil {
		t.Fatalf("EnqueueMessage(s-edit-queue): %v", err)
	}
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-edit-queue",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
	}); err != nil {
		t.Fatalf("re-snooze s-edit-queue: %v", err)
	}
	qMsg, _, err = st.UpdateQueuedMessage(ctx, "s-edit-queue", qMsg.ID, "edited queued")
	if err != nil {
		t.Fatalf("UpdateQueuedMessage(queued->queued): %v", err)
	}
	assertUnsnoozed("s-edit-queue")

	if _, err := st.writer.ExecContext(ctx, "UPDATE queued_messages SET state = 'oversized' WHERE id = ?", qMsg.ID); err != nil {
		t.Fatalf("mark queued message oversized: %v", err)
	}
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-edit-queue",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
	}); err != nil {
		t.Fatalf("re-snooze oversized s-edit-queue: %v", err)
	}
	if _, _, err := st.UpdateQueuedMessage(ctx, "s-edit-queue", qMsg.ID, "trimmed queued"); err != nil {
		t.Fatalf("UpdateQueuedMessage(oversized->queued): %v", err)
	}
	assertUnsnoozed("s-edit-queue")

	// 7. ClaimNextQueuedForDispatch wakes a snoozed session.
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-edit-queue",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
	}); err != nil {
		t.Fatalf("re-snooze before claim: %v", err)
	}
	claimed, err := st.ClaimNextQueuedForDispatch(ctx, "s-edit-queue")
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNextQueuedForDispatch = (%+v, %v), want lease", claimed, err)
	}
	assertUnsnoozed("s-edit-queue")

	// 8. Promoting a queued message via BeginDirectInput(steer) wakes a snoozed session.
	createAndSnooze("s-promote", false)
	promoMsg, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		SessionID: "s-promote",
		Text:      "promote me",
	})
	if err != nil {
		t.Fatalf("EnqueueMessage(s-promote): %v", err)
	}
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-promote",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
	}); err != nil {
		t.Fatalf("re-snooze s-promote: %v", err)
	}
	if _, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		SessionID: "s-promote",
		StreamID:  rootStreamID("s-promote"),
		TurnID:    "turn-promote",
		Mode:      domain.InputModeSteer,
		CommandID: "cmd-promote-1",
		BodyHash:  "hash-promote-1",
		QueuedMessage: &domain.SteerQueuedMessageRef{
			ID:      promoMsg.ID,
			Version: promoMsg.Version,
		},
	}); err != nil {
		t.Fatalf("BeginDirectInput(promote): %v", err)
	}
	assertUnsnoozed("s-promote")
}

func TestSnoozeWakeAfterRestart(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/node.sqlite"
	now := time.Date(2026, 12, 21, 16, 8, 31, 0, time.UTC)
	open := func() *Store {
		t.Helper()
		st, err := Open(ctx, path, WithClock(func() time.Time { return now }))
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := open()
	const id = "missed"
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{SessionID: id, Title: id, Harness: "pi"}); err != nil {
		t.Fatal(err)
	}
	until := time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)
	patch := func(mode domain.SessionSnoozeMode, at *time.Time) error {
		_, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, Snooze: &domain.SessionSnoozePatch{Mode: mode, Until: at}})
		return err
	}
	if err := patch(domain.SessionSnoozeModeTimed, &until); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	now = until.Add(67 * time.Minute)
	st = open()
	defer func() { _ = st.Close() }()
	check := func(want *time.Time) {
		t.Helper()
		snap, err := st.ListShellSnapshot(ctx)
		if err != nil || len(snap.Items) != 1 {
			t.Fatalf("snapshot: %+v, %v", snap, err)
		}
		item := snap.Items[0]
		if !item.SnoozeWakeSupported || item.SnoozedUntil != nil || (want == nil) != (item.SnoozeWokenAt == nil) || (want != nil && !item.SnoozeWokenAt.Equal(*want)) {
			t.Fatalf("want wake %v, got %+v", want, item)
		}
	}
	check(&until)
	for _, count := range []int{1, 0} {
		events, err := st.WakeExpiredSnoozes(ctx)
		if err != nil || len(events) != count {
			t.Fatalf("wake events: %v, %v", events, err)
		}
		check(&until)
	}
	if next, err := st.NextSnoozeExpiry(ctx); err != nil || next != nil {
		t.Fatalf("next timer: %v, %v", next, err)
	}
	if _, _, err := st.UpdateSessionRuntime(ctx, id, domain.SessionStatusWaitingInput, nil); err != nil {
		t.Fatal(err)
	}
	check(&until)
	if err := patch(domain.SessionSnoozeModeAck, &now); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("wrong deadline: %v", err)
	}
	check(&until)
	if err := patch(domain.SessionSnoozeModeAck, &until); err != nil {
		t.Fatal(err)
	}
	check(nil)
	if err := patch(domain.SessionSnoozeModeForever, nil); err != nil {
		t.Fatal(err)
	}
	if err := patch(domain.SessionSnoozeModeAck, &until); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale ack: %v", err)
	}
	if sess, err := st.GetSession(ctx, id); err != nil || !sess.SnoozeIndefinite {
		t.Fatalf("lost new snooze: %+v, %v", sess, err)
	}
}

func TestPatchSessionSnoozeAckPreservesUpdatedAt(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	st, err := Open(ctx, ":memory:", WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "s-ack",
		Title:     "Woken session",
		Harness:   "codex",
	}); err != nil {
		t.Fatal(err)
	}

	until := now.Add(time.Hour)
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-ack",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &until},
	}); err != nil {
		t.Fatal(err)
	}

	// Snooze expires at wakeTime and bumps updated_at once.
	wakeTime := until
	now = wakeTime
	if events, err := st.WakeExpiredSnoozes(ctx); err != nil || len(events) != 1 {
		t.Fatalf("WakeExpiredSnoozes = (%d, %v), want 1", len(events), err)
	}

	// Opening the card hours later acknowledges the wake without bumping updated_at.
	now = wakeTime.Add(2 * time.Hour)
	acked, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-ack",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeAck, Until: &until},
	})
	if err != nil {
		t.Fatalf("PatchSession(ack): %v", err)
	}
	if acked.SnoozeWokenAt != nil {
		t.Fatalf("expected SnoozeWokenAt cleared, got %v", acked.SnoozeWokenAt)
	}
	if !acked.UpdatedAt.Equal(wakeTime) {
		t.Fatalf("ack UpdatedAt = %v, want preserved %v", acked.UpdatedAt, wakeTime)
	}
	snap, err := st.ListShellSnapshot(ctx)
	if err != nil || len(snap.Items) != 1 {
		t.Fatalf("ListShellSnapshot: %+v, %v", snap, err)
	}
	if snap.Items[0].SnoozeWokenAt != nil || !snap.Items[0].UpdatedAt.Equal(wakeTime) {
		t.Fatalf("snapshot after ack = %+v, want woken=nil updatedAt=%v", snap.Items[0], wakeTime)
	}

	// Manual unsnooze (mode=none) is a state change and advances updated_at.
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-ack",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
	}); err != nil {
		t.Fatal(err)
	}
	unsnoozeTime := now.Add(30 * time.Minute)
	now = unsnoozeTime
	unsnoozed, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-ack",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeNone},
	})
	if err != nil {
		t.Fatalf("PatchSession(none): %v", err)
	}
	if !unsnoozed.UpdatedAt.Equal(unsnoozeTime) {
		t.Fatalf("manual unsnooze UpdatedAt = %v, want %v", unsnoozed.UpdatedAt, unsnoozeTime)
	}

	// Combining ack with a metadata mutation still advances updated_at.
	until2 := now.Add(time.Hour)
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-ack",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &until2},
	}); err != nil {
		t.Fatal(err)
	}
	now = until2
	if _, err := st.WakeExpiredSnoozes(ctx); err != nil {
		t.Fatal(err)
	}
	renameTime := until2.Add(45 * time.Minute)
	now = renameTime
	newTitle := "Renamed while acking"
	renamed, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-ack",
		Title:     &newTitle,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeAck, Until: &until2},
	})
	if err != nil {
		t.Fatalf("PatchSession(ack+title): %v", err)
	}
	if !renamed.UpdatedAt.Equal(renameTime) {
		t.Fatalf("ack+title UpdatedAt = %v, want %v", renamed.UpdatedAt, renameTime)
	}
}
