package store

import (
	"errors"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"testing"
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
	seq := writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: rule, Runs: []domain.PlaybookRun{{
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
	manual := inboxInput(state, id)
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Target: &domain.AnalysisTarget{ModelID: "test/local"}, Runs: []domain.PlaybookRun{{
		Input: manual, Result: domain.ScheduleResult{Playbook: book, Trigger: "manual", TargetSessionID: id, Analysis: &domain.AnalysisRun{TurnID: manual.TurnID, AttemptID: manual.AttemptID}},
	}}})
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
	// An older watch has no explicit target and must remain visible independently.
	watch := inboxInput(state, id+"-watch")
	watch.SessionID = id
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: &domain.Schedule{ID: "watch", State: domain.ScheduleActive, Watch: &domain.ScheduleWatch{Head: "B"}, Analysis: &domain.AnalysisGrant{Limit: 1, Remaining: 1, Pending: watch.AttemptID}}, Input: watch, Result: &domain.ScheduleResult{RuleID: "watch", Outcome: domain.ScheduleChanged, Analysis: &domain.AnalysisRun{TurnID: watch.TurnID, AttemptID: watch.AttemptID}}})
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
