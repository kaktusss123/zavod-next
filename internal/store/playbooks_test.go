package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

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
	// Older databases may still have a stale copy of the counters.
	if _, err = s.writer.ExecContext(ctx, `UPDATE session_schedules SET playback=json_set(playback,
 '$.Grant.created',9,'$.Grant.reserved',0,'$.Grant.remaining',0) WHERE session_id=?`, state.SessionID); err != nil {
		t.Fatal(err)
	}
	view, err := s.SessionSchedules(ctx, state.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	r := view.Rules[0]
	if g := r.Analysis; g == nil || g.Remaining != 2 || g.Reserved != 1 || g.Created != len(r.Playback.Positions) {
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
				g, run := view.Rules[0].Analysis, view.Results[0].Analysis
				if g.Reserved != 0 || g.Remaining != tc.left || run.Status != "deleted" || run.Reason != tc.reason || run.TurnID != "" {
					t.Fatalf("grant %+v, delivery %+v", g, run)
				}
				if tc.reason == "uncertain" {
					if view.Problem == nil || view.Problem.Seq != view.Results[0].Seq || view.Problem.Analysis.Reason != tc.reason {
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
		watch := inboxInput(state, "watch-child")
		writeInboxUpdate(t, s, id, isolatedObservation(watch))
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
		check("", "analysis_completed")
	})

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

func TestRestoreEpochRevokesGrantsAndKeepsSameEpochEnable(t *testing.T) {
	ctx := t.Context()
	setup := func(t *testing.T) (*Store, string, *domain.Playbook) {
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
			Spec:     domain.ScheduleSpec{PlaybookID: book.ID, PlaybookVersion: 1, Daily: true, At: "09:00", Zone: "UTC", Reason: "Daily"},
			Analysis: &domain.AnalysisGrant{Limit: 2, Remaining: 2, Plan: "plan-daily"},
		}
		watch := &domain.Schedule{
			ID: "watch", State: domain.ScheduleActive, NextAt: &future, PollAt: future,
			Spec:     domain.ScheduleSpec{BindingID: "repo", At: future.Format("2006-01-02T15:04"), Zone: "UTC", Reason: "Watch"},
			Watch:    &domain.ScheduleWatch{InitialHead: "A", Head: "A", ProjectName: "repo"},
			Analysis: &domain.AnalysisGrant{Limit: 2, Remaining: 2, Plan: "plan-watch"},
		}
		writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: daily})
		writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: watch})
		return s, id, book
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
		{"new-epoch manual run then enable revokes grants", true, "manual", false, false},
		{"new-epoch double enable keeps grants revoked", true, "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, id, book := setup(t)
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
					if d := findRule(t, afterDisable, "daily"); d.State != domain.SchedulePaused || !d.Analysis.Revoked {
						t.Fatalf("standalone disable on new epoch must revoke daily rule immediately: %+v", d)
					}
				}
			case "save":
				writeInboxUpdate(t, s, id, domain.ScheduleUpdate{
					Enabled: false,
					Book:    &domain.Playbook{ID: "b2", Name: "Second", Text: "Other", Version: 1},
				})
			case "manual":
				st, err := s.SessionSchedules(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				req := inboxInput(st, "manual-after-restore")
				run := isolatedRun(req, "")
				run.Result.Trigger, run.Result.Playbook = "manual", book
				writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: false, Runs: []domain.ScheduleRun{run}})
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
				if daily.State != domain.ScheduleActive || daily.Analysis.Revoked || watch.State != domain.ScheduleActive || watch.Analysis.Revoked {
					t.Fatalf("expected active unrevoked grants, got daily=%+v watch=%+v", daily, watch)
				}
				return
			}
			if daily.State != domain.SchedulePaused || daily.NextAt != nil || !daily.Analysis.Revoked || daily.Analysis.Remaining != 2 {
				t.Fatalf("expected paused revoked daily rule preserving budget, got %+v", daily)
			}
			if watch.State != domain.ScheduleActive || !watch.Analysis.Revoked || watch.Analysis.Remaining != 2 {
				t.Fatalf("expected active free watch with revoked paid grant, got %+v", watch)
			}
			if !watch.PollAt.Equal(time.Unix(0, 0).UTC()) {
				t.Fatalf("expected watch woken (due_at=0) on enable, got pollAt=%v", watch.PollAt)
			}
		})
	}
}

func TestManualPlaybookFailureSignalsAndDismiss(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	c1, err := s.CreateSession(ctx, domain.CreateSessionCmd{Title: "Owner1", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	c2, err := s.CreateSession(ctx, domain.CreateSessionCmd{Title: "Owner2", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	owner1, owner2 := c1.Session.ID, c2.Session.ID
	book := &domain.Playbook{ID: "b1", Name: "Manual", Text: "Check once", Version: 1}
	writeInboxUpdate(t, s, owner1, domain.ScheduleUpdate{Enabled: false, Book: book})
	writeInboxUpdate(t, s, owner2, domain.ScheduleUpdate{Enabled: false, Book: book})

	runManual := func(owner, child string) (int64, *domain.BeginDirectInputReq) {
		t.Helper()
		st, err := s.SessionSchedules(ctx, owner)
		if err != nil {
			t.Fatal(err)
		}
		req := inboxInput(st, child)
		run := isolatedRun(req, "")
		run.Result.Trigger, run.Result.Playbook = "manual", book
		run.Result.Reason = book.Name
		seq := writeInboxUpdate(t, s, owner, domain.ScheduleUpdate{Enabled: st.Enabled, Runs: []domain.ScheduleRun{run}})
		return seq, req
	}
	finishTurn := func(req *domain.BeginDirectInputReq, status string) {
		t.Helper()
		if _, err := s.FinishDelivery(ctx, req.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AppendEvents(ctx, req.SessionID, []domain.NewStreamEvent{{
			StreamID: rootStreamID(req.SessionID), TurnID: req.TurnID, Kind: domain.StreamEventKindTurn,
			PayloadJSON: []byte(`{"kind":"turn","status":"` + status + `"}`),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	checkOwner := func(owner, wantAlert string, wantProblemSeq int64) {
		t.Helper()
		row, err := s.GetShellSession(ctx, "", owner)
		if err != nil || row.ScheduleAlert != wantAlert {
			t.Fatalf("owner %s shell alert = %q, want %q (err=%v)", owner, row.ScheduleAlert, wantAlert, err)
		}
		view, err := s.SessionSchedules(ctx, owner)
		if err != nil {
			t.Fatal(err)
		}
		if wantProblemSeq == 0 {
			if view.Problem != nil {
				t.Fatalf("owner %s unexpected problem: %+v", owner, view.Problem)
			}
		} else if view.Problem == nil || view.Problem.Seq != wantProblemSeq || view.Problem.RuleID != "" {
			t.Fatalf("owner %s problem = %+v, want seq=%d ruleId=''", owner, view.Problem, wantProblemSeq)
		}
	}

	// 1. Successful manual run on disabled owner produces no signal.
	_, okReq1 := runManual(owner1, "m-ok-1")
	finishTurn(okReq1, "completed")
	checkOwner(owner1, "", 0)

	// 2. Failed manual run on disabled owner surfaces analysis_failed and Problem even with zero rules.
	failSeq, failReq := runManual(owner1, "m-fail")
	finishTurn(failReq, "failed")
	checkOwner(owner1, "analysis_failed", failSeq)

	// 3. Another session's manual failure is isolated.
	otherSeq, otherReq := runManual(owner2, "m-other-fail")
	finishTurn(otherReq, "failed")
	checkOwner(owner2, "analysis_failed", otherSeq)

	// 4. Subsequent successful manual run does not hide the failed one.
	_, okReq2 := runManual(owner1, "m-ok-2")
	finishTurn(okReq2, "completed")
	checkOwner(owner1, "analysis_failed", failSeq)

	// 5. Uncertain manual run takes priority over the earlier failed one.
	uncSeq, uncReq := runManual(owner1, "m-unc")
	if _, err := s.FinishDelivery(ctx, uncReq.AttemptID, domain.DeliveryStateUncertain, "drop"); err != nil {
		t.Fatal(err)
	}
	checkOwner(owner1, "analysis_uncertain", uncSeq)

	// 6. Agent view must not expose manual results or Problem.
	agentView, err := s.SessionSchedules(domain.AgentContext(ctx), owner1)
	if err != nil || len(agentView.Results) != 0 || agentView.Problem != nil {
		t.Fatalf("agent view leaked manual playbook state: %+v, err=%v", agentView, err)
	}

	// 7. Mismatched ruleId dismiss is rejected; exact manual dismiss reveals previous failure without enabling automation.
	if _, err := s.UpdateSchedule(ctx, owner1, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		return domain.ScheduleUpdate{Enabled: false, Mark: &domain.ScheduleChange{Action: "dismiss", RuleID: "other-rule", ResultSeq: uncSeq}}, nil
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("dismiss manual result with ruleId: got %v, want ErrNotFound", err)
	}
	writeInboxUpdate(t, s, owner1, domain.ScheduleUpdate{Enabled: false, Mark: &domain.ScheduleChange{Action: "dismiss", ResultSeq: uncSeq}})
	checkOwner(owner1, "analysis_failed", failSeq)

	// 8. Dismissing failSeq clears owner1 without disturbing owner2 or erasing history.
	writeInboxUpdate(t, s, owner1, domain.ScheduleUpdate{Enabled: false, Mark: &domain.ScheduleChange{Action: "dismiss", ResultSeq: failSeq}})
	checkOwner(owner1, "", 0)
	checkOwner(owner2, "analysis_failed", otherSeq)
	finalView, err := s.SessionSchedules(ctx, owner1)
	if err != nil || finalView.Enabled || len(finalView.Results) != 4 {
		t.Fatalf("owner1 final view = %+v, err=%v", finalView, err)
	}

	// 9. Unrelated Git changed observation is not shadowed by a later completed manual run.
	watchRule := &domain.Schedule{
		ID: "git-watch", State: domain.ScheduleActive,
		Spec:  domain.ScheduleSpec{BindingID: "repo", At: "2027-01-01T10:00", Zone: "UTC", Reason: "Git"},
		Watch: &domain.ScheduleWatch{InitialHead: "A", Head: "B", ProjectName: "repo"},
	}
	gitSeq := writeInboxUpdate(t, s, owner1, domain.ScheduleUpdate{
		Enabled: true, Rule: watchRule,
		Result: &domain.ScheduleResult{RuleID: "git-watch", Reason: "Git", Outcome: domain.ScheduleChanged, Head: "B"},
	})
	checkOwner(owner1, domain.ScheduleChanged, 0)
	_, okReq3 := runManual(owner1, "m-ok-3")
	finishTurn(okReq3, "completed")
	checkOwner(owner1, domain.ScheduleChanged, 0)
	if _, err := s.UpdateSchedule(ctx, owner1, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		return domain.ScheduleUpdate{Enabled: true, Mark: &domain.ScheduleChange{Action: "dismiss", ResultSeq: gitSeq}}, nil
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("rule-less dismiss of git observation: got %v, want ErrNotFound", err)
	}
}

func TestManualPlaybookSignalPriorityAndPrivacy(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Title: "Owner", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	owner := c.Session.ID
	book := &domain.Playbook{ID: "b1", Name: "SecretPlaybookName", Text: "SECRET_PLAYBOOK_BODY", Version: 1}
	writeInboxUpdate(t, s, owner, domain.ScheduleUpdate{Enabled: true, Book: book})
	writeInboxUpdate(t, s, owner, domain.ScheduleUpdate{
		Enabled: true,
		Rule: &domain.Schedule{
			ID: "git-watch", State: domain.ScheduleActive,
			Spec:  domain.ScheduleSpec{BindingID: "repo", At: "2027-01-01T10:00", Zone: "UTC", Reason: "Git"},
			Watch: &domain.ScheduleWatch{InitialHead: "A", Head: "B", ProjectName: "repo"},
		},
		Result: &domain.ScheduleResult{RuleID: "git-watch", Reason: "Git", Outcome: domain.ScheduleChanged, Head: "B"},
	})

	runManual := func(child string) (int64, *domain.BeginDirectInputReq) {
		t.Helper()
		st, err := s.SessionSchedules(ctx, owner)
		if err != nil {
			t.Fatal(err)
		}
		req := inboxInput(st, child)
		run := isolatedRun(req, "")
		run.Result.Trigger, run.Result.Playbook, run.Result.Reason = "manual", book, book.Name
		return writeInboxUpdate(t, s, owner, domain.ScheduleUpdate{Enabled: true, Runs: []domain.ScheduleRun{run}}), req
	}
	check := func(stage, wantAlert string, wantProblemSeq int64) {
		t.Helper()
		row, err := s.GetShellSession(ctx, "", owner)
		if err != nil || row.ScheduleAlert != wantAlert {
			t.Fatalf("%s: alert=%q err=%v, want %q", stage, row.ScheduleAlert, err, wantAlert)
		}
		view, err := s.SessionSchedules(ctx, owner)
		if err != nil {
			t.Fatal(err)
		}
		if wantProblemSeq == 0 {
			if view.Problem != nil {
				t.Fatalf("%s: unexpected problem %+v", stage, view.Problem)
			}
		} else if view.Problem == nil || view.Problem.Seq != wantProblemSeq || view.Problem.RuleID != "" {
			t.Fatalf("%s: problem=%+v, want seq=%d", stage, view.Problem, wantProblemSeq)
		}
	}

	// Order: unavailable > deleted uncertain > newer proven not_sent > underlying Git changed.
	lostSeq, lostReq := runManual("bg-lost")
	if ok, err := s.MarkIntakeWritePossible(ctx, lostReq.Intake.Address); err != nil || !ok {
		t.Fatalf("mark write: %v %v", ok, err)
	}
	if _, err := s.DeleteSession(ctx, lostReq.SessionID); err != nil {
		t.Fatal(err)
	}
	earlySeq, earlyReq := runManual("bg-early")
	if _, err := s.FinishDelivery(ctx, earlyReq.AttemptID, domain.DeliveryStateNotSent, "launch_unavailable"); err != nil {
		t.Fatal(err)
	}
	check("deleted uncertain outranks newer not_sent", "analysis_uncertain", lostSeq)

	// Shell snapshot exposes no playbook name/body; MCP agent view exposes neither manual results nor Problem.
	snap, err := s.ListShellSnapshot(ctx)
	rawSnap, _ := json.Marshal(snap)
	if err != nil || strings.Contains(string(rawSnap), "SECRET_PLAYBOOK_BODY") || strings.Contains(string(rawSnap), "SecretPlaybookName") {
		t.Fatalf("shell snapshot leaked playbook content: %s (err=%v)", rawSnap, err)
	}
	agentView, err := s.SessionSchedules(domain.AgentContext(ctx), owner)
	if err != nil || agentView.Problem != nil || len(agentView.Results) != 1 || agentView.Results[0].RuleID != "git-watch" {
		t.Fatalf("agent view leaked manual state: %+v (err=%v)", agentView, err)
	}

	broken := &domain.Schedule{
		ID: "broken", State: domain.ScheduleCompleted, Alert: domain.ScheduleUnavailable,
		Spec: domain.ScheduleSpec{Reason: "Broken", At: "2027-01-01T10:00", Zone: "UTC"},
	}
	writeInboxUpdate(t, s, owner, domain.ScheduleUpdate{Enabled: true, Rule: broken})
	check("rule unavailable keeps top priority", domain.ScheduleUnavailable, 0)
	broken.Alert = ""
	writeInboxUpdate(t, s, owner, domain.ScheduleUpdate{Enabled: true, Rule: broken})
	check("restored deleted uncertain", "analysis_uncertain", lostSeq)

	writeInboxUpdate(t, s, owner, domain.ScheduleUpdate{Enabled: true, Mark: &domain.ScheduleChange{Action: "dismiss", ResultSeq: lostSeq}})
	check("dismissing severe problem reveals proven not_sent", "analysis_blocked", earlySeq)

	// Deleting a proven not_sent target leaves no delivery uncertainty and restores the underlying watch signal.
	if _, err := s.DeleteSession(ctx, earlyReq.SessionID); err != nil {
		t.Fatal(err)
	}
	check("deleting not_sent target restores Git changed signal", domain.ScheduleChanged, 0)
}
