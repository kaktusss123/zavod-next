package store

import (
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func inboxInput(state domain.SessionSchedules, target string) *domain.BeginDirectInputReq {
	key := "input-" + target
	return &domain.BeginDirectInputReq{SessionID: target, AttemptID: "attempt-" + target, TurnID: "turn-" + target, Mode: domain.InputModeSend, CommandID: key, BodyHash: "hash", Text: "Test", Origin: domain.MessageOriginSchedule, Intake: &domain.IntakeIdentity{Address: domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: key}, Operation: domain.IntakeInput, Fingerprint: "hash"}}
}

func writeInboxUpdate(t *testing.T, s *Store, id string, change domain.ScheduleUpdate) int64 {
	t.Helper()
	events, err := s.UpdateSchedule(t.Context(), id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) { return change, nil })
	if err != nil {
		t.Fatal(err)
	}
	return events[0].Seq
}

func reserveInbox(t *testing.T, s *Store) (domain.SessionSchedules, *domain.BeginDirectInputReq, int64) {
	t.Helper()
	ctx := t.Context()
	c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Title: "Owner", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	id := c.Session.ID
	const child = "child"
	book := &domain.Playbook{ID: "book", Name: "Summarize", Text: "Summarize the issue", Version: 1}
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Book: book})
	state, err := s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	rule := &domain.Schedule{ID: "file", State: domain.ScheduleActive, Spec: domain.ScheduleSpec{PlaybookID: book.ID, PlaybookVersion: 1, BindingID: "project"}, Grant: &domain.InboxGrant{Limit: 2, Remaining: 2}}
	rule.Playback.Positions = map[string]domain.InboxPosition{"item": {SessionID: child, Version: "1"}}
	req := inboxInput(state, child)
	seq := writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: rule, Runs: []domain.ScheduleRun{{
		Input: req, Create: &domain.CreateSessionCmd{SessionID: child, Harness: "pi", Kind: domain.SessionKindUser, Title: "Issue"},
		Result: domain.ScheduleResult{RuleID: rule.ID, Trigger: "inbox", TargetSessionID: child, Playbook: book, Object: &domain.InboxRef{ID: "item", Version: "1"}, Execution: &domain.ScheduleExecution{AttemptID: req.AttemptID, TurnID: req.TurnID}},
	}}})
	return state, req, seq
}

func TestPlaybookCountsComeFromAttemptsAndPositions(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	state, _, _ := reserveInbox(t, s)
	var counters int
	err := s.writer.QueryRowContext(ctx, `SELECT count(*) FROM session_schedules, json_each(playback,'$.Grant')
 WHERE session_id=? AND key IN ('created','reserved','remaining')`, state.SessionID).Scan(&counters)
	if err != nil || counters != 0 {
		t.Fatalf("stored derived counters: %d, %v", counters, err)
	}
	view, err := s.SessionSchedules(ctx, state.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	r := view.Rules[0]
	if g := r.Grant; g == nil || g.Remaining != 2 || g.Reserved != 1 || g.Created != len(r.Playback.Positions) {
		t.Fatalf("stale counts after reading rule: %+v", g)
	}
}

func TestDeletedInboxDelivery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		write  bool
		finish domain.DeliveryState
		reason string
		left   int
	}{
		{"before write", false, "", "not_sent", 2},
		{"unconfirmed write", true, "", "uncertain", 1},
		{"lost acknowledgement", true, domain.DeliveryStateUncertain, "uncertain", 1},
		{"confirmed", true, domain.DeliveryStateDelivered, "delivered", 1},
		{"rejected", true, domain.DeliveryStateNotSent, "not_sent", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s := openTestStore(t)
			state, req, _ := reserveInbox(t, s)
			if tc.write {
				if ok, err := s.MarkIntakeWritePossible(ctx, req.Intake.Address); err != nil || !ok {
					t.Fatalf("mark write: %v %v", ok, err)
				}
			}
			if tc.finish != "" {
				if _, err := s.FinishDelivery(ctx, req.AttemptID, tc.finish, ""); err != nil {
					t.Fatal(err)
				}
			}
			res, err := s.DeleteSession(ctx, req.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			check := func() {
				t.Helper()
				view, err := s.SessionSchedules(ctx, state.SessionID)
				if err != nil || len(view.Results) != 1 || view.Seq != res.Seq {
					t.Fatalf("owner after deletion: %+v, %v", view, err)
				}
				g, run := view.Rules[0].Grant, view.Results[0].Execution
				if g.Reserved != 0 || g.Remaining != tc.left || run.Status != "deleted" || run.Reason != tc.reason || run.TurnID != "" {
					t.Fatalf("grant %+v, delivery %+v", g, run)
				}
				if tc.reason == "uncertain" {
					if view.Problem == nil || view.Problem.Seq != view.Results[0].Seq || view.Problem.Execution.Reason != tc.reason {
						t.Fatalf("lost the deleted item's warning: %+v", view.Problem)
					}
				} else if view.Problem != nil {
					t.Fatalf("definitive receipt needs no warning: %+v", view.Problem)
				}
			}
			check()
			// Simulate an older database whose target was deleted mid-dispatch.
			if _, err := s.writer.ExecContext(ctx, "UPDATE playbook_attempts SET charge=NULL WHERE attempt_id=?", req.AttemptID); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, err := s.MarkInflightUncertain(ctx); err != nil {
					t.Fatal(err)
				}
				check()
			}
		})
	}
}

// Both rows belong to the owner, but only the target owns the inbox turn.
func TestPlaybookMixedSignals(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	state, req, seq := reserveInbox(t, s)
	id, child := state.SessionID, req.SessionID
	var err error
	if _, err = s.FinishDelivery(ctx, req.AttemptID, domain.DeliveryStateUncertain, ""); err != nil {
		t.Fatal(err)
	}
	assertAlert := func(sid, want string) {
		t.Helper()
		row, err := s.GetShellSession(ctx, "", sid)
		if err != nil || row.ScheduleAlert != want {
			t.Fatalf("session %s: alert %s want %s, err %v", sid, row.ScheduleAlert, want, err)
		}
		if sid == child && (row.Background == nil || row.Background.ResultSeq != seq) {
			t.Fatal("lost origin")
		}
	}
	assertAlert(id, "")
	assertAlert(child, "work_uncertain")
	if _, err = s.ListShellSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := s.SessionSchedules(ctx, id)
	if err != nil || len(view.Results) != 1 || view.Results[0].Execution.Status != "uncertain" || view.Rules[0].Grant.Remaining != 1 {
		t.Fatalf("owner: %+v %v", view, err)
	}
	// A review task must remain visible independently from the inbox.
	watch := inboxInput(state, id)
	writeInboxUpdate(t, s, id, reviewTurn(watch))
	if _, err = s.FinishDelivery(ctx, watch.AttemptID, domain.DeliveryStateUncertain, ""); err != nil {
		t.Fatal(err)
	}
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Mark: &domain.ScheduleChange{Action: "dismiss", RuleID: "file", ResultSeq: seq}})
	assertAlert(id, "work_uncertain")
	assertAlert(child, "")
	view, err = s.SessionSchedules(ctx, id)
	if err != nil || view.Problem == nil || view.Problem.Execution.TurnID != watch.TurnID || !view.Results[1].Hidden {
		t.Fatalf("mixed history: %+v, err %v", view, err)
	}
}

func TestBackgroundSessionOwnScheduleSignals(t *testing.T) {
	ctx := t.Context()

	assertAlert := func(t *testing.T, s *Store, sid, want string) {
		t.Helper()
		row, err := s.GetShellSession(ctx, "", sid)
		if err != nil {
			t.Fatalf("GetShellSession(%s): %v", sid, err)
		}
		if row.ScheduleAlert != want {
			t.Fatalf("session %s: ScheduleAlert = %q, want %q", sid, row.ScheduleAlert, want)
		}
		if row.Background == nil {
			t.Fatalf("session %s: lost background metadata", sid)
		}
	}

	completeBackground := func(t *testing.T, s *Store, req *domain.BeginDirectInputReq) {
		t.Helper()
		if _, err := s.FinishDelivery(ctx, req.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AppendEvents(ctx, req.SessionID, []domain.NewStreamEvent{{
			StreamID:    rootStreamID(req.SessionID),
			TurnID:      req.TurnID,
			Kind:        domain.StreamEventKindTurn,
			PayloadJSON: []byte(`{"kind":"turn","status":"completed"}`),
		}}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("older watch result cannot relabel a newer inbox update", func(t *testing.T) {
		s := openTestStore(t)
		state, req, _ := reserveInbox(t, s)
		completeBackground(t, s, req)
		id := state.SessionID
		view, err := s.SessionSchedules(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		inbox := view.Rules[0]
		watch := inboxInput(state, id)
		writeInboxUpdate(t, s, id, reviewTurn(watch))
		completeBackground(t, s, watch)
		check := func(alert, want string) {
			t.Helper()
			inbox.Alert = alert
			writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: &inbox})
			if row, err := s.GetShellSession(ctx, "", id); err != nil || row.ScheduleAlert != want {
				t.Fatalf("inbox %q: alert %q, want %q, err %v", alert, row.ScheduleAlert, want, err)
			}
		}
		check(domain.ScheduleChanged, domain.ScheduleChanged)
		check("", "work_completed")
	})

	t.Run("dismiss background first keeps local reminder until dismissed", func(t *testing.T) {
		s := openTestStore(t)
		state, req, seq := reserveInbox(t, s)
		ownerID, childID := state.SessionID, req.SessionID
		completeBackground(t, s, req)
		assertAlert(t, s, childID, "work_completed")

		reminder := domain.Schedule{
			ID: "rem-1", SessionID: childID, State: domain.ScheduleCompleted, Alert: domain.ScheduleReminder,
			Spec: domain.ScheduleSpec{Reason: "Check report", At: "2027-01-01T10:00", Zone: "UTC"},
		}
		writeInboxUpdate(t, s, childID, domain.ScheduleUpdate{Enabled: true, Rule: &reminder})
		assertAlert(t, s, childID, domain.ScheduleReminder)

		writeInboxUpdate(t, s, ownerID, domain.ScheduleUpdate{
			Enabled: true, Mark: &domain.ScheduleChange{Action: "dismiss", RuleID: "file", ResultSeq: seq},
		})
		assertAlert(t, s, childID, domain.ScheduleReminder)

		reminder.Alert = ""
		writeInboxUpdate(t, s, childID, domain.ScheduleUpdate{Enabled: true, Rule: &reminder})
		assertAlert(t, s, childID, "")
	})

	t.Run("dismiss local reminder first keeps background signal until dismissed", func(t *testing.T) {
		s := openTestStore(t)
		state, req, seq := reserveInbox(t, s)
		ownerID, childID := state.SessionID, req.SessionID
		completeBackground(t, s, req)

		reminder := domain.Schedule{
			ID: "rem-2", SessionID: childID, State: domain.ScheduleCompleted, Alert: domain.ScheduleReminder,
			Spec: domain.ScheduleSpec{Reason: "Follow up", At: "2027-01-01T10:00", Zone: "UTC"},
		}
		writeInboxUpdate(t, s, childID, domain.ScheduleUpdate{Enabled: true, Rule: &reminder})
		assertAlert(t, s, childID, domain.ScheduleReminder)

		reminder.Alert = ""
		writeInboxUpdate(t, s, childID, domain.ScheduleUpdate{Enabled: true, Rule: &reminder})
		assertAlert(t, s, childID, "work_completed")

		writeInboxUpdate(t, s, ownerID, domain.ScheduleUpdate{
			Enabled: true, Mark: &domain.ScheduleChange{Action: "dismiss", RuleID: "file", ResultSeq: seq},
		})
		assertAlert(t, s, childID, "")
	})

	t.Run("background failure outranks ordinary local reminder while local unavailable keeps top priority", func(t *testing.T) {
		s := openTestStore(t)
		state, req, seq := reserveInbox(t, s)
		ownerID, childID := state.SessionID, req.SessionID
		if _, err := s.FinishDelivery(ctx, req.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AppendEvents(ctx, childID, []domain.NewStreamEvent{{
			StreamID:    rootStreamID(childID),
			TurnID:      req.TurnID,
			Kind:        domain.StreamEventKindTurn,
			PayloadJSON: []byte(`{"kind":"turn","status":"failed"}`),
		}}); err != nil {
			t.Fatal(err)
		}
		assertAlert(t, s, childID, "work_failed")

		reminder := domain.Schedule{
			ID: "rem-3", SessionID: childID, State: domain.ScheduleCompleted, Alert: domain.ScheduleReminder,
			Spec: domain.ScheduleSpec{Reason: "Reminder", At: "2027-01-01T10:00", Zone: "UTC"},
		}
		writeInboxUpdate(t, s, childID, domain.ScheduleUpdate{Enabled: true, Rule: &reminder})
		assertAlert(t, s, childID, "work_failed")

		broken := domain.Schedule{
			ID: "fail-1", SessionID: childID, State: domain.ScheduleCompleted, Alert: domain.ScheduleUnavailable,
			Spec: domain.ScheduleSpec{Reason: "Broken review", At: "2027-01-01T11:00", Zone: "UTC"},
		}
		writeInboxUpdate(t, s, childID, domain.ScheduleUpdate{Enabled: true, Rule: &broken})
		assertAlert(t, s, childID, domain.ScheduleUnavailable)

		broken.Alert = ""
		writeInboxUpdate(t, s, childID, domain.ScheduleUpdate{Enabled: true, Rule: &broken})
		assertAlert(t, s, childID, "work_failed")

		writeInboxUpdate(t, s, ownerID, domain.ScheduleUpdate{
			Enabled: true, Mark: &domain.ScheduleChange{Action: "dismiss", RuleID: "file", ResultSeq: seq},
		})
		assertAlert(t, s, childID, domain.ScheduleReminder)

		reminder.Alert = ""
		writeInboxUpdate(t, s, childID, domain.ScheduleUpdate{Enabled: true, Rule: &reminder})
		assertAlert(t, s, childID, "")
	})
}

func TestPlaybookCreatedCapReuseAndLatestProjection(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Title: "Owner", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	id := c.Session.ID
	book := &domain.Playbook{ID: "book", Name: "Review", Text: "Summarize", Version: 1}
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Book: book})
	state, err := s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}

	// Create 1 background session under limit=1; then mark it not_sent (charge=0).
	req1 := inboxInput(state, "bg-1")
	rule := &domain.Schedule{
		ID: "file", State: domain.ScheduleActive,
		Spec:  domain.ScheduleSpec{PlaybookID: book.ID, PlaybookVersion: 1, BindingID: "project"},
		Grant: &domain.InboxGrant{Limit: 1, Remaining: 1},
		Playback: domain.Playback{Positions: map[string]domain.InboxPosition{
			"A": {Original: "h1", Fingerprint: "h1", SessionID: "bg-1", Version: "1"},
		}},
	}
	seq1 := writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: rule, Runs: []domain.ScheduleRun{{
		Input:  req1,
		Create: &domain.CreateSessionCmd{SessionID: "bg-1", Harness: "pi", Kind: domain.SessionKindUser, Title: "A"},
		Result: domain.ScheduleResult{RuleID: rule.ID, Trigger: "inbox", TargetSessionID: "bg-1", Playbook: book, Object: &domain.InboxRef{ID: "A", Version: "1"}, Execution: &domain.ScheduleExecution{AttemptID: req1.AttemptID, TurnID: req1.TurnID}},
	}}})
	if _, err := s.FinishDelivery(ctx, req1.AttemptID, domain.DeliveryStateNotSent, "source_changed"); err != nil {
		t.Fatal(err)
	}

	view, err := s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if g := view.Rules[0].Grant; g == nil || g.Created != 1 || g.Remaining != 1 || g.Reserved != 0 {
		t.Fatalf("expected created=1 remaining=1 reserved=0, got %+v", g)
	}
	if view.Rules[0].State != domain.ScheduleActive {
		t.Fatalf("not_sent must not pause rule: %+v", view.Rules[0])
	}
	if run := view.Results[0].Execution; run == nil || run.DeliveryState != string(domain.DeliveryStateNotSent) || run.Status != "blocked" {
		t.Fatalf("expected explicit not_sent projection, got %+v", run)
	}
	if pos := view.Rules[0].Playback.Positions["A"]; pos.LastResultSeq != seq1 {
		t.Fatalf("LastResultSeq = %d, want %d", pos.LastResultSeq, seq1)
	}

	// Store refuses creating a second background session beyond limit=1 even though Remaining=1.
	rule2 := view.Rules[0]
	rule2.Playback.Positions = maps.Clone(rule2.Playback.Positions)
	rule2.Playback.Positions["B"] = domain.InboxPosition{Original: "hb", Fingerprint: "hb", SessionID: "bg-2", Version: "1"}
	reqB := inboxInput(view, "bg-2")
	if _, err := s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		return domain.ScheduleUpdate{Enabled: true, Rule: &rule2, Runs: []domain.ScheduleRun{{
			Input:  reqB,
			Create: &domain.CreateSessionCmd{SessionID: "bg-2", Harness: "pi", Kind: domain.SessionKindUser, Title: "B"},
			Result: domain.ScheduleResult{RuleID: rule2.ID, Trigger: "inbox", TargetSessionID: "bg-2", Playbook: book, Object: &domain.InboxRef{ID: "B", Version: "1"}, Execution: &domain.ScheduleExecution{AttemptID: reqB.AttemptID, TurnID: reqB.TurnID}},
		}}}, nil
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected conflict creating 2nd session over limit=1, got %v", err)
	}

	// Reuse existing bg-1 with stale PreviousResultSeq fails atomically.
	reqRetry := inboxInput(view, "bg-1")
	reqRetry.CommandID = "retry-1"
	reqRetry.AttemptID = "attempt-retry-1"
	reqRetry.TurnID = "turn-retry-1"
	reqRetry.Intake.Address.CommandID = "retry-1"
	ruleReuse := view.Rules[0]
	if _, err := s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		return domain.ScheduleUpdate{Enabled: true, Rule: &ruleReuse, Runs: []domain.ScheduleRun{{
			Input: reqRetry,
			Result: domain.ScheduleResult{
				RuleID: ruleReuse.ID, Trigger: "inbox_retry", PreviousResultSeq: seq1 + 99,
				TargetSessionID: "bg-1", Playbook: book, Object: &domain.InboxRef{ID: "A", Version: "2"},
				Execution: &domain.ScheduleExecution{AttemptID: reqRetry.AttemptID, TurnID: reqRetry.TurnID},
			},
		}}}, nil
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected conflict for stale PreviousResultSeq, got %v", err)
	}

	// Valid reuse succeeds, preserves Result #1, updates Background & LastResultSeq, and marks UpdatedVersion only on latest.
	posA := ruleReuse.Playback.Positions["A"]
	posA.Original, posA.Fingerprint, posA.Version = "h2", "h2", "2"
	ruleReuse.Playback.Positions["A"] = posA
	seq2 := writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: &ruleReuse, Runs: []domain.ScheduleRun{{
		Input: reqRetry,
		Result: domain.ScheduleResult{
			RuleID: ruleReuse.ID, Trigger: "inbox_retry", PreviousResultSeq: seq1,
			TargetSessionID: "bg-1", Playbook: book, Object: &domain.InboxRef{ID: "A", Version: "2"},
			Execution: &domain.ScheduleExecution{AttemptID: reqRetry.AttemptID, TurnID: reqRetry.TurnID},
		},
	}}})
	// Simulate a later check observing v3 so UpdatedVersion appears only on seq2, never on seq1.
	view, err = s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	ruleV3 := view.Rules[0]
	posA = ruleV3.Playback.Positions["A"]
	if posA.LastResultSeq != seq2 {
		t.Fatalf("LastResultSeq after reuse = %d, want %d", posA.LastResultSeq, seq2)
	}
	posA.Fingerprint, posA.Version = "h3", "3"
	ruleV3.Playback.Positions["A"] = posA
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: &ruleV3})

	view, err = s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(view.Results))
	}
	if view.Results[0].Seq != seq2 || view.Results[0].UpdatedVersion != "3" || view.Results[0].PreviousResultSeq != seq1 {
		t.Fatalf("latest result mismatch: %+v", view.Results[0])
	}
	if view.Results[1].Seq != seq1 || view.Results[1].UpdatedVersion != "" || view.Results[1].Object.Version != "1" {
		t.Fatalf("old result was overwritten or got stale UpdatedVersion: %+v", view.Results[1])
	}
	bgRow, err := s.GetShellSession(ctx, "", "bg-1")
	if err != nil || bgRow.Background == nil || bgRow.Background.ResultSeq != seq2 || bgRow.Background.ObjectVersion != "2" {
		t.Fatalf("background metadata not updated: %+v, err=%v", bgRow.Background, err)
	}
}

func TestPlaybookExhaustionSettlesOnceAndDistinguishesReserve(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Title: "Daily", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	id := c.Session.ID
	book := &domain.Playbook{ID: "book", Name: "Daily", Text: "Summary", Version: 1}
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Book: book})
	state, err := s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}

	// Reserve two runs under limit=2.
	req1 := inboxInput(state, "target")
	req1.CommandID, req1.AttemptID, req1.TurnID = "cmd-1", "att-1", "turn-1"
	req1.Intake.Address.CommandID = "cmd-1"
	req2 := inboxInput(state, "second")
	req2.CommandID, req2.AttemptID, req2.TurnID = "cmd-2", "att-2", "turn-2"
	req2.Intake.Address.CommandID = "cmd-2"
	rule := &domain.Schedule{
		ID: "daily", State: domain.ScheduleActive, Alert: domain.ScheduleChanged,
		Spec:  domain.ScheduleSpec{BindingID: "repo", PlaybookID: book.ID, PlaybookVersion: 1, Daily: true, At: "09:00", Zone: "UTC", Reason: "Daily"},
		Grant: &domain.InboxGrant{Limit: 2, Remaining: 2},
	}
	rule.Playback.Positions = map[string]domain.InboxPosition{}
	timed := func(req *domain.BeginDirectInputReq) domain.ScheduleRun {
		id := req.SessionID
		rule.Playback.Positions[id] = domain.InboxPosition{SessionID: id, Version: "1"}
		return domain.ScheduleRun{Input: req, Create: &domain.CreateSessionCmd{SessionID: id, Harness: "pi", Title: id, Kind: domain.SessionKindUser},
			Result: domain.ScheduleResult{RuleID: rule.ID, TargetSessionID: id, Playbook: book, Object: &domain.InboxRef{ID: id, Version: "1"}, Trigger: "inbox", Execution: &domain.ScheduleExecution{AttemptID: req.AttemptID, TurnID: req.TurnID}}}
	}
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: rule, Runs: []domain.ScheduleRun{timed(req1), timed(req2)}})

	// Attempt 1 delivered (spent=1, reserved=1) -> must NOT pause while attempt 2 is reserved.
	if _, err := s.FinishDelivery(ctx, req1.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	view, err := s.SessionSchedules(ctx, id)
	if err != nil || view.Rules[0].State != domain.ScheduleActive || view.Rules[0].Grant.Remaining != 1 || view.Rules[0].Grant.Reserved != 1 {
		t.Fatalf("rule paused early while reserve active: %+v, err=%v", view.Rules, err)
	}

	// Attempt 2 not_sent (spent=1, reserved=0) -> still 1 remaining, must remain active.
	if _, err := s.FinishDelivery(ctx, req2.AttemptID, domain.DeliveryStateNotSent, "busy"); err != nil {
		t.Fatal(err)
	}
	view, err = s.SessionSchedules(ctx, id)
	if err != nil || view.Rules[0].State != domain.ScheduleActive || view.Rules[0].Grant.Remaining != 1 || view.Rules[0].Grant.Reserved != 0 {
		t.Fatalf("not_sent wrongly paused rule: %+v, err=%v", view.Rules, err)
	}

	// Attempt 3 delivered (spent=2 == limit, reserved=0) -> pauses immediately with inbox_limit.
	req3 := inboxInput(view, req2.SessionID)
	req3.CommandID, req3.AttemptID, req3.TurnID = "cmd-3", "att-3", "turn-3"
	req3.Intake.Address.CommandID = "cmd-3"
	rule3 := view.Rules[0]
	run3 := timed(req3)
	run3.Create = nil
	run3.Result.PreviousResultSeq = rule3.Playback.Positions[req3.SessionID].LastResultSeq
	seq3 := writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: &rule3, Runs: []domain.ScheduleRun{run3}})
	if _, err := s.FinishDelivery(ctx, req3.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	view, err = s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if r := view.Rules[0]; r.State != domain.SchedulePaused || r.NextAt != nil || r.Alert != "inbox_limit" || r.Grant.Revoked || r.Grant.Remaining != 0 {
		t.Fatalf("expected paused exhausted rule with inbox_limit, got %+v", r)
	}
	// The child shows its own running turn while the owner reports exhaustion.
	row, err := s.GetShellSession(ctx, "", req3.SessionID)
	if err != nil || row.ScheduleAlert != "work_running" {
		t.Fatalf("while streaming, alert = %q (err=%v), want work_running", row.ScheduleAlert, err)
	}
	// Once turn-3 completes, shell alert surfaces single inbox_limit.
	if _, err := s.AppendEvents(ctx, req3.SessionID, []domain.NewStreamEvent{{
		StreamID: rootStreamID(req3.SessionID), TurnID: req3.TurnID, Kind: domain.StreamEventKindTurn,
		PayloadJSON: []byte(`{"kind":"turn","status":"completed"}`),
	}}); err != nil {
		t.Fatal(err)
	}
	row, err = s.GetShellSession(ctx, "", id)
	if err != nil || row.ScheduleAlert != "inbox_limit" {
		t.Fatalf("after completion, alert = %q (err=%v), want inbox_limit", row.ScheduleAlert, err)
	}
	// Dismissing the completed result keeps inbox_limit until dismissed separately.
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Mark: &domain.ScheduleChange{Action: "dismiss", RuleID: "daily", ResultSeq: seq3}})
	row, err = s.GetShellSession(ctx, "", id)
	if err != nil || row.ScheduleAlert != "inbox_limit" {
		t.Fatalf("dismissing result wiped inbox_limit: %q (err=%v)", row.ScheduleAlert, err)
	}
}

func TestRestoreEpochRevokesGrantsAndKeepsSameEpochEnable(t *testing.T) {
	ctx := t.Context()
	setup := func(t *testing.T) (*Store, string) {
		t.Helper()
		s := openTestStore(t)
		c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Title: "Owner", Harness: "pi"})
		if err != nil {
			t.Fatal(err)
		}
		id := c.Session.ID
		book := &domain.Playbook{ID: "b1", Name: "Daily", Text: "Check daily", Version: 1}
		writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Book: book})
		future := time.Now().UTC().Add(time.Hour)
		daily := &domain.Schedule{
			ID: "daily", State: domain.ScheduleActive, NextAt: &future,
			Spec:  domain.ScheduleSpec{BindingID: "repo", PlaybookID: book.ID, PlaybookVersion: 1, Daily: true, At: "09:00", Zone: "UTC", Reason: "Daily"},
			Grant: &domain.InboxGrant{Limit: 2, Remaining: 2},
		}
		watch := &domain.Schedule{
			ID: "watch", State: domain.ScheduleActive, NextAt: &future, PollAt: future,
			Spec:  domain.ScheduleSpec{BindingID: "repo", At: future.Format("2006-01-02T15:04"), Zone: "UTC", Reason: "Watch"},
			Watch: &domain.ScheduleWatch{InitialHead: "A", Head: "A", ProjectName: "repo"},
		}
		writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: daily})
		writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: watch})
		return s, id
	}
	rotateEpoch := func(t *testing.T, s *Store, nextEpoch string) {
		t.Helper()
		res, err := s.writer.ExecContext(ctx, "UPDATE node_meta SET node_epoch=?", nextEpoch)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			t.Fatalf("expected 1 node_meta row updated, got %d", n)
		}
	}
	findRule := func(t *testing.T, view domain.SessionSchedules, ruleID string) domain.Schedule {
		t.Helper()
		for _, r := range view.Rules {
			if r.ID == ruleID {
				return r
			}
		}
		t.Fatalf("rule %s not found in %+v", ruleID, view.Rules)
		return domain.Schedule{}
	}

	for _, tc := range []struct {
		name      string
		newEpoch  bool
		preStep   string
		wantKept  bool
		enableTwo bool
	}{
		{"same-epoch repeated enable keeps grants", false, "", true, false},
		{"same-epoch disable then enable revokes grants", false, "disable", false, false},
		{"new-epoch enable revokes grants and wakes watches", true, "", false, false},
		{"new-epoch disable then enable revokes grants", true, "disable", false, false},
		{"new-epoch save playbook then enable revokes grants", true, "save", false, false},
		{"new-epoch double enable keeps grants revoked", true, "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, id := setup(t)
			if tc.newEpoch {
				rotateEpoch(t, s, "restored-epoch-2")
				reopened, err := s.SessionSchedules(ctx, id)
				if err != nil || reopened.Enabled {
					t.Fatalf("reopened after new epoch must be disabled: %+v, err=%v", reopened, err)
				}
			}
			switch tc.preStep {
			case "disable":
				writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: false})
				if tc.newEpoch {
					afterDisable, err := s.SessionSchedules(ctx, id)
					if err != nil {
						t.Fatal(err)
					}
					if d := findRule(t, afterDisable, "daily"); d.State != domain.SchedulePaused || !d.Grant.Revoked {
						t.Fatalf("standalone disable on new epoch must revoke daily rule immediately: %+v", d)
					}
				}
			case "save":
				writeInboxUpdate(t, s, id, domain.ScheduleUpdate{
					Enabled: false,
					Book:    &domain.Playbook{ID: "b2", Name: "Second", Text: "Other", Version: 1},
				})
			}
			writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true})
			if tc.enableTwo {
				writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true})
			}
			view, err := s.SessionSchedules(ctx, id)
			if err != nil || !view.Enabled {
				t.Fatalf("after enable: enabled=%v, err=%v", view.Enabled, err)
			}
			daily := findRule(t, view, "daily")
			watch := findRule(t, view, "watch")
			if tc.wantKept {
				if daily.State != domain.ScheduleActive || daily.Grant.Revoked || watch.State != domain.ScheduleActive {
					t.Fatalf("expected active unrevoked grants, got daily=%+v watch=%+v", daily, watch)
				}
				return
			}
			if daily.State != domain.SchedulePaused || daily.NextAt != nil || !daily.Grant.Revoked || daily.Grant.Remaining != 2 {
				t.Fatalf("expected paused revoked daily rule preserving budget, got %+v", daily)
			}
			if watch.State != domain.ScheduleActive {
				t.Fatalf("expected active free watch, got %+v", watch)
			}
			if !watch.PollAt.Equal(time.Unix(0, 0).UTC()) {
				t.Fatalf("expected watch woken (due_at=0) on enable, got pollAt=%v", watch.PollAt)
			}
		})
	}
}
