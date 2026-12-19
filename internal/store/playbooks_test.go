package store

import (
	"errors"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"testing"
)

// Both rows belong to the owner, but only the target owns the inbox turn.
func TestPlaybookMixedSignals(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Title: "Owner", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	id := c.Session.ID
	const child = "child"
	book := &domain.Playbook{ID: "book", Name: "Summarize", Text: "Summarize the issue", Version: 1}
	update := func(change domain.ScheduleUpdate) int64 {
		t.Helper()
		events, err := s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) { return change, nil })
		if err != nil {
			t.Fatal(err)
		}
		return events[0].Seq
	}
	update(domain.ScheduleUpdate{Enabled: true, Book: book})
	state, err := s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	input := func(target string) *domain.BeginDirectInputReq {
		key := "input-" + target
		return &domain.BeginDirectInputReq{SessionID: target, AttemptID: "attempt-" + target, TurnID: "turn-" + target, Mode: domain.InputModeSend, CommandID: key, BodyHash: "hash", Text: "Test", Origin: domain.MessageOriginScheduleAnalysis, Intake: &domain.IntakeIdentity{Address: domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: key}, Operation: domain.IntakeInput, Fingerprint: "hash"}}
	}
	target := &domain.AnalysisTarget{Fresh: true, ModelID: "test/local"}
	rule := &domain.Schedule{ID: "file", State: domain.ScheduleActive, Spec: domain.ScheduleSpec{PlaybookID: book.ID, PlaybookVersion: 1, BindingID: "project"}, Analysis: &domain.AnalysisGrant{Limit: 2, Remaining: 2}}
	req := input(child)
	seq := update(domain.ScheduleUpdate{Enabled: true, Rule: rule, Runs: []domain.PlaybookRun{{
		Input: req, Create: &domain.CreateSessionCmd{SessionID: child, Harness: "pi", Kind: domain.SessionKindUser, Title: "Issue"}, Target: target,
		Result: domain.ScheduleResult{RuleID: rule.ID, Trigger: "inbox", TargetSessionID: child, Playbook: book, Object: &domain.InboxRef{ID: "item", Version: "1"}, Analysis: &domain.AnalysisRun{AttemptID: req.AttemptID, TurnID: req.TurnID}},
	}}})
	if _, err = s.GetSession(domain.AgentContext(ctx), child); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("early read: %v", err)
	}
	if _, err = s.DeleteSession(domain.WithoutPlaybooks(ctx), child); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("legacy delete: %v", err)
	}
	if _, err = s.FinishDelivery(ctx, req.AttemptID, domain.DeliveryStateUncertain, ""); err != nil {
		t.Fatal(err)
	}
	manual := input(id)
	update(domain.ScheduleUpdate{Enabled: true, Target: &domain.AnalysisTarget{ModelID: "test/local"}, Runs: []domain.PlaybookRun{{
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
	watch := input(id + "-watch")
	watch.SessionID = id
	update(domain.ScheduleUpdate{Enabled: true, Rule: &domain.Schedule{ID: "watch", State: domain.ScheduleActive, Watch: &domain.ScheduleWatch{Head: "B"}, Analysis: &domain.AnalysisGrant{Limit: 1, Remaining: 1, Pending: watch.AttemptID}}, Input: watch, Result: &domain.ScheduleResult{RuleID: "watch", Outcome: domain.ScheduleChanged, Analysis: &domain.AnalysisRun{TurnID: watch.TurnID, AttemptID: watch.AttemptID}}})
	if _, err = s.FinishDelivery(ctx, watch.AttemptID, domain.DeliveryStateUncertain, ""); err != nil {
		t.Fatal(err)
	}
	update(domain.ScheduleUpdate{Enabled: true, Mark: &domain.ScheduleChange{Action: "dismiss", RuleID: rule.ID, ResultSeq: seq}})
	assertAlert(id, "analysis_uncertain")
	assertAlert(child, "")
	view, err = s.SessionSchedules(ctx, id)
	if err != nil || view.Problem == nil || view.Problem.Analysis.TurnID != watch.TurnID || !view.Results[2].Hidden {
		t.Fatalf("mixed history: %+v, err %v", view, err)
	}
}
