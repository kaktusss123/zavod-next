package store

import (
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func inboxInput(state domain.SessionSchedules, target string) *domain.BeginDirectInputReq {
	key := "input-" + target
	return &domain.BeginDirectInputReq{SessionID: target, AttemptID: "attempt-" + target, TurnID: "turn-" + target, Mode: domain.InputModeSend, CommandID: key, BodyHash: "hash", Text: "Test", Origin: domain.MessageOriginScheduleAnalysis, Intake: &domain.IntakeIdentity{Address: domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: key}, Operation: domain.IntakeInput, Fingerprint: "hash"}}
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
	target := &domain.AnalysisTarget{Fresh: true, ModelID: "test/local"}
	rule := &domain.Schedule{ID: "file", State: domain.ScheduleActive, Spec: domain.ScheduleSpec{PlaybookID: book.ID, PlaybookVersion: 1, BindingID: "project"}, Analysis: &domain.AnalysisGrant{Limit: 2, Remaining: 2}}
	req := inboxInput(state, child)
	seq := writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: rule, Runs: []domain.ScheduleRun{{
		Input: req, Create: &domain.CreateSessionCmd{SessionID: child, Harness: "pi", Kind: domain.SessionKindUser, Title: "Issue"}, Target: target,
		Result: domain.ScheduleResult{RuleID: rule.ID, Trigger: "inbox", TargetSessionID: child, Playbook: book, Object: &domain.InboxRef{ID: "item", Version: "1"}, Analysis: &domain.AnalysisRun{AttemptID: req.AttemptID, TurnID: req.TurnID}},
	}}})
	return state, req, seq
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
				g, run := view.Rules[0].Analysis, view.Results[0].Analysis
				if g.Reserved != 0 || g.Remaining != tc.left || run.Status != "deleted" || run.Reason != tc.reason || run.TurnID != "" {
					t.Fatalf("grant %+v, delivery %+v", g, run)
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
	book := &state.Playbooks[0]
	var err error
	if _, err = s.GetSession(domain.AgentContext(ctx), child); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("early read: %v", err)
	}
	if _, err = s.DeleteSession(domain.WithoutPlaybooks(ctx), child); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("legacy delete: %v", err)
	}
	if _, err = s.FinishDelivery(ctx, req.AttemptID, domain.DeliveryStateUncertain, ""); err != nil {
		t.Fatal(err)
	}
	manual := isolatedRun(inboxInput(state, "manual"), "")
	manual.Result.Trigger, manual.Result.Playbook = "manual", book
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Runs: []domain.ScheduleRun{manual}})
	assertAlert := func(sid, want string) {
		t.Helper()
		row, err := s.GetShellSession(ctx, "", sid)
		if err != nil || row.ScheduleAlert != want {
			t.Fatalf("session %s: alert %s want %s, err %v", sid, row.ScheduleAlert, want, err)
		}
		if sid == child && (row.Background == nil || row.Background.ResultSeq != seq || !row.AnalysisOnly) {
			t.Fatal("lost origin or protection")
		}
	}
	assertAlert(id, "")
	assertAlert(child, "analysis_uncertain")
	if _, err = s.ListShellSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := s.SessionSchedules(ctx, id)
	if err != nil || len(view.Results) != 2 || view.Results[1].Analysis.Status != "uncertain" || view.Rules[0].Analysis.Remaining != 1 {
		t.Fatalf("owner: %+v %v", view, err)
	}
	// An isolated watch must remain visible independently from the inbox.
	watch := inboxInput(state, "watch-child")
	writeInboxUpdate(t, s, id, isolatedObservation(watch))
	if _, err = s.FinishDelivery(ctx, watch.AttemptID, domain.DeliveryStateUncertain, ""); err != nil {
		t.Fatal(err)
	}
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Mark: &domain.ScheduleChange{Action: "dismiss", RuleID: "file", ResultSeq: seq}})
	assertAlert(id, "analysis_uncertain")
	assertAlert(child, "")
	view, err = s.SessionSchedules(ctx, id)
	if err != nil || view.Problem == nil || view.Problem.Analysis.TurnID != watch.TurnID || !view.Results[2].Hidden {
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

	t.Run("dismiss background first keeps local reminder until dismissed", func(t *testing.T) {
		s := openTestStore(t)
		state, req, seq := reserveInbox(t, s)
		ownerID, childID := state.SessionID, req.SessionID
		completeBackground(t, s, req)
		assertAlert(t, s, childID, "analysis_completed")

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
		assertAlert(t, s, childID, "analysis_completed")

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
		assertAlert(t, s, childID, "analysis_failed")

		reminder := domain.Schedule{
			ID: "rem-3", SessionID: childID, State: domain.ScheduleCompleted, Alert: domain.ScheduleReminder,
			Spec: domain.ScheduleSpec{Reason: "Reminder", At: "2027-01-01T10:00", Zone: "UTC"},
		}
		writeInboxUpdate(t, s, childID, domain.ScheduleUpdate{Enabled: true, Rule: &reminder})
		assertAlert(t, s, childID, "analysis_failed")

		broken := domain.Schedule{
			ID: "fail-1", SessionID: childID, State: domain.ScheduleCompleted, Alert: domain.ScheduleUnavailable,
			Spec: domain.ScheduleSpec{Reason: "Broken review", At: "2027-01-01T11:00", Zone: "UTC"},
		}
		writeInboxUpdate(t, s, childID, domain.ScheduleUpdate{Enabled: true, Rule: &broken})
		assertAlert(t, s, childID, domain.ScheduleUnavailable)

		broken.Alert = ""
		writeInboxUpdate(t, s, childID, domain.ScheduleUpdate{Enabled: true, Rule: &broken})
		assertAlert(t, s, childID, "analysis_failed")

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
	target := &domain.AnalysisTarget{Fresh: true, ModelID: "test/local"}
	req1 := inboxInput(state, "bg-1")
	rule := &domain.Schedule{
		ID: "file", State: domain.ScheduleActive,
		Spec:     domain.ScheduleSpec{PlaybookID: book.ID, PlaybookVersion: 1, BindingID: "project"},
		Analysis: &domain.AnalysisGrant{Limit: 1, Remaining: 1},
		Playback: domain.Playback{Positions: map[string]domain.InboxPosition{
			"A": {Original: "h1", Fingerprint: "h1", SessionID: "bg-1", Version: "1"},
		}},
	}
	seq1 := writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: rule, Runs: []domain.ScheduleRun{{
		Input:  req1,
		Create: &domain.CreateSessionCmd{SessionID: "bg-1", Harness: "pi", Kind: domain.SessionKindUser, Title: "A"},
		Target: target,
		Result: domain.ScheduleResult{RuleID: rule.ID, Trigger: "inbox", TargetSessionID: "bg-1", Playbook: book, Object: &domain.InboxRef{ID: "A", Version: "1"}, Analysis: &domain.AnalysisRun{AttemptID: req1.AttemptID, TurnID: req1.TurnID}},
	}}})
	if _, err := s.FinishDelivery(ctx, req1.AttemptID, domain.DeliveryStateNotSent, "source_changed"); err != nil {
		t.Fatal(err)
	}

	view, err := s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if g := view.Rules[0].Analysis; g == nil || g.Created != 1 || g.Remaining != 1 || g.Reserved != 0 {
		t.Fatalf("expected created=1 remaining=1 reserved=0, got %+v", g)
	}
	if view.Rules[0].State != domain.ScheduleActive {
		t.Fatalf("not_sent must not pause rule: %+v", view.Rules[0])
	}
	if run := view.Results[0].Analysis; run == nil || run.DeliveryState != string(domain.DeliveryStateNotSent) || run.Status != "blocked" {
		t.Fatalf("expected explicit not_sent projection, got %+v", run)
	}
	if pos := view.Rules[0].Playback.Positions["A"]; pos.LastResultSeq != seq1 {
		t.Fatalf("LastResultSeq = %d, want %d", pos.LastResultSeq, seq1)
	}

	// Store refuses creating a second background session beyond limit=1 even though Remaining=1.
	rule2 := view.Rules[0]
	rule2.Playback.Positions["B"] = domain.InboxPosition{Original: "hb", Fingerprint: "hb", SessionID: "bg-2", Version: "1"}
	reqB := inboxInput(view, "bg-2")
	if _, err := s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		return domain.ScheduleUpdate{Enabled: true, Rule: &rule2, Runs: []domain.ScheduleRun{{
			Input:  reqB,
			Create: &domain.CreateSessionCmd{SessionID: "bg-2", Harness: "pi", Kind: domain.SessionKindUser, Title: "B"},
			Target: target,
			Result: domain.ScheduleResult{RuleID: rule2.ID, Trigger: "inbox", TargetSessionID: "bg-2", Playbook: book, Object: &domain.InboxRef{ID: "B", Version: "1"}, Analysis: &domain.AnalysisRun{AttemptID: reqB.AttemptID, TurnID: reqB.TurnID}},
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
				Analysis: &domain.AnalysisRun{AttemptID: reqRetry.AttemptID, TurnID: reqRetry.TurnID},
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
			Analysis: &domain.AnalysisRun{AttemptID: reqRetry.AttemptID, TurnID: reqRetry.TurnID},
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
		Spec:     domain.ScheduleSpec{PlaybookID: book.ID, PlaybookVersion: 1, Daily: true, At: "09:00", Zone: "UTC", Reason: "Daily"},
		Analysis: &domain.AnalysisGrant{Limit: 2, Remaining: 2},
	}
	timed := func(req *domain.BeginDirectInputReq) domain.ScheduleRun {
		run := isolatedRun(req, rule.ID)
		run.Result.Trigger, run.Result.Playbook = "timer", book
		return run
	}
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: rule, Runs: []domain.ScheduleRun{timed(req1), timed(req2)}})

	// Attempt 1 delivered (spent=1, reserved=1) -> must NOT pause while attempt 2 is reserved.
	if _, err := s.FinishDelivery(ctx, req1.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	view, err := s.SessionSchedules(ctx, id)
	if err != nil || view.Rules[0].State != domain.ScheduleActive || view.Rules[0].Analysis.Remaining != 1 || view.Rules[0].Analysis.Reserved != 1 {
		t.Fatalf("rule paused early while reserve active: %+v, err=%v", view.Rules, err)
	}

	// Attempt 2 not_sent (spent=1, reserved=0) -> still 1 remaining, must remain active.
	if _, err := s.FinishDelivery(ctx, req2.AttemptID, domain.DeliveryStateNotSent, "busy"); err != nil {
		t.Fatal(err)
	}
	view, err = s.SessionSchedules(ctx, id)
	if err != nil || view.Rules[0].State != domain.ScheduleActive || view.Rules[0].Analysis.Remaining != 1 || view.Rules[0].Analysis.Reserved != 0 {
		t.Fatalf("not_sent wrongly paused rule: %+v, err=%v", view.Rules, err)
	}

	// Attempt 3 delivered (spent=2 == limit, reserved=0) -> pauses immediately with analysis_limit.
	req3 := inboxInput(view, req1.SessionID)
	req3.CommandID, req3.AttemptID, req3.TurnID = "cmd-3", "att-3", "turn-3"
	req3.Intake.Address.CommandID = "cmd-3"
	rule3 := view.Rules[0]
	run3 := timed(req3)
	run3.Create = nil
	seq3 := writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: &rule3, Runs: []domain.ScheduleRun{run3}})
	if _, err := s.FinishDelivery(ctx, req3.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	view, err = s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if r := view.Rules[0]; r.State != domain.SchedulePaused || r.NextAt != nil || r.Alert != "analysis_limit" || r.Analysis.Revoked || r.Analysis.Remaining != 0 {
		t.Fatalf("expected paused exhausted rule with analysis_limit, got %+v", r)
	}
	// While turn-3 is still running (delivered), shell alert stays analysis_running.
	row, err := s.GetShellSession(ctx, "", id)
	if err != nil || row.ScheduleAlert != "analysis_running" {
		t.Fatalf("while streaming, alert = %q (err=%v), want analysis_running", row.ScheduleAlert, err)
	}
	// Once turn-3 completes, shell alert surfaces single analysis_limit.
	if _, err := s.AppendEvents(ctx, req3.SessionID, []domain.NewStreamEvent{{
		StreamID: rootStreamID(req3.SessionID), TurnID: req3.TurnID, Kind: domain.StreamEventKindTurn,
		PayloadJSON: []byte(`{"kind":"turn","status":"completed"}`),
	}}); err != nil {
		t.Fatal(err)
	}
	row, err = s.GetShellSession(ctx, "", id)
	if err != nil || row.ScheduleAlert != "analysis_limit" {
		t.Fatalf("after completion, alert = %q (err=%v), want analysis_limit", row.ScheduleAlert, err)
	}
	// Dismissing the completed result keeps analysis_limit until dismissed separately.
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Mark: &domain.ScheduleChange{Action: "dismiss", RuleID: "daily", ResultSeq: seq3}})
	row, err = s.GetShellSession(ctx, "", id)
	if err != nil || row.ScheduleAlert != "analysis_limit" {
		t.Fatalf("dismissing result wiped analysis_limit: %q (err=%v)", row.ScheduleAlert, err)
	}
}

func TestDeletedManualPlaybookDelivery(t *testing.T) {
	for _, tc := range []struct {
		name      string
		write     bool
		finish    domain.DeliveryState
		complete  bool
		wantStat  string
		wantReas  string
		wantState string
	}{
		{"before write", false, "", false, "deleted", "not_sent", "not_sent"},
		{"unconfirmed write", true, "", false, "deleted", "uncertain", "uncertain"},
		{"delivered and completed", true, domain.DeliveryStateDelivered, true, "deleted", "delivered", "delivered"},
		{"rejected not_sent", true, domain.DeliveryStateNotSent, false, "deleted", "not_sent", "not_sent"},
		{"uncertain delivery", true, domain.DeliveryStateUncertain, false, "deleted", "uncertain", "uncertain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s := openTestStore(t)
			c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Title: "Owner", Harness: "pi"})
			if err != nil {
				t.Fatal(err)
			}
			ownerID := c.Session.ID
			book := &domain.Playbook{ID: "b1", Name: "OneShot", Text: "Check once", Version: 1}
			// Keep schedules disabled (Enabled: false) just like operator manual run_playbook.
			writeInboxUpdate(t, s, ownerID, domain.ScheduleUpdate{Enabled: false, Book: book})
			state, err := s.SessionSchedules(ctx, ownerID)
			if err != nil {
				t.Fatal(err)
			}
			req := inboxInput(state, "manual-child")
			run := isolatedRun(req, "")
			run.Result.Trigger, run.Result.Playbook = "manual", book
			writeInboxUpdate(t, s, ownerID, domain.ScheduleUpdate{Enabled: false, Runs: []domain.ScheduleRun{run}})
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
			if tc.complete {
				if _, err := s.AppendEvents(ctx, req.SessionID, []domain.NewStreamEvent{{
					StreamID: rootStreamID(req.SessionID), TurnID: req.TurnID, Kind: domain.StreamEventKindTurn,
					PayloadJSON: []byte(`{"kind":"turn","status":"completed"}`),
				}}); err != nil {
					t.Fatal(err)
				}
			}
			delRes, err := s.DeleteSession(ctx, req.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			if delRes.OwnerSessionID != ownerID {
				t.Fatalf("DeleteResult.OwnerSessionID = %q, want %q", delRes.OwnerSessionID, ownerID)
			}
			view, err := s.SessionSchedules(ctx, ownerID)
			if err != nil || len(view.Results) != 1 || view.Results[0].Analysis == nil {
				t.Fatalf("owner view after manual child delete: %+v, err=%v", view, err)
			}
			got := view.Results[0].Analysis
			if got.Status != tc.wantStat || got.Reason != tc.wantReas || got.DeliveryState != tc.wantState || got.TurnID != "" {
				t.Fatalf("manual deleted analysis = %+v, want status=%q reason=%q deliveryState=%q turnId=''", got, tc.wantStat, tc.wantReas, tc.wantState)
			}
		})
	}

	t.Run("missing intake stays interrupted before_intake", func(t *testing.T) {
		ctx := t.Context()
		s := openTestStore(t)
		c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Title: "Owner", Harness: "pi"})
		if err != nil {
			t.Fatal(err)
		}
		ownerID := c.Session.ID
		writeInboxUpdate(t, s, ownerID, domain.ScheduleUpdate{
			Enabled: false,
			Runs: []domain.ScheduleRun{{
				Result: domain.ScheduleResult{
					Outcome: "playbook", Trigger: "manual", TargetSessionID: "ghost",
					Analysis: &domain.AnalysisRun{Status: "blocked", AttemptID: "missing-attempt", TurnID: "t1"},
				},
			}},
		})
		view, err := s.SessionSchedules(ctx, ownerID)
		if err != nil || len(view.Results) != 1 || view.Results[0].Analysis == nil {
			t.Fatalf("owner view: %+v, err=%v", view, err)
		}
		got := view.Results[0].Analysis
		if got.Status != "interrupted" || got.Reason != "before_intake" || got.TurnID != "" {
			t.Fatalf("missing intake = %+v, want interrupted/before_intake", got)
		}
	})
}
