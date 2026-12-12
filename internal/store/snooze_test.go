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
