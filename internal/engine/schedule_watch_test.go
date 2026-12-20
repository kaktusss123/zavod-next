package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestContinuationChanges(t *testing.T) {
	const url = "https://github.com/acme/app/pull/42"
	now := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	active := domain.Schedule{
		ID: "first", State: domain.ScheduleActive, Work: &domain.ScheduleWork{}, Watch: &domain.ScheduleWatch{},
		Spec: domain.ScheduleSpec{Reason: "Explain the review", ReviewURL: url, At: "2026-07-01T11:00", Zone: "UTC"},
	}
	state := domain.SessionSchedules{Enabled: true, ReviewTargets: []string{url}, Rules: []domain.Schedule{active}}
	edit := active.Spec
	edit.Reason = "Explain and check the tests"
	res, err := scheduleChange(state, domain.ScheduleChange{Action: "edit", RuleID: active.ID, Spec: &edit}, false, now)
	if err != nil || res.Rule.NextAt != nil {
		t.Errorf("editing the instruction restored a spent deadline: %+v %v", res.Rule, err)
	}
	edit.At = "2026-07-01T12:00"
	res, err = scheduleChange(state, domain.ScheduleChange{Action: "edit", RuleID: active.ID, Spec: &edit}, false, now)
	if err != nil || res.Rule.NextAt == nil || !res.Rule.NextAt.Equal(now.Add(2*time.Hour)) {
		t.Errorf("explicit new deadline: %+v %v", res.Rule, err)
	}
	other := active
	other.ID = "second"
	other.State = domain.SchedulePaused
	state.Rules = append(state.Rules, other)
	if _, err := scheduleChange(state, domain.ScheduleChange{Action: "resume", RuleID: other.ID}, false, now); !errors.Is(err, domain.ErrConflict) {
		t.Errorf("resumed duplicate: %v", err)
	}
	state.Rules[1].State = domain.ScheduleActive
	state.Rules[1].Spec.Reason = edit.Reason
	if _, err := scheduleChange(state, domain.ScheduleChange{Action: "edit", RuleID: other.ID, Spec: &active.Spec}, false, now); !errors.Is(err, domain.ErrConflict) {
		t.Errorf("edited duplicate: %v", err)
	}
	s := domain.ScheduleSpec{Reason: "Report", Daily: true, Zone: "UTC", At: "11:00"}
	due := now.Add(time.Hour)
	state.Rules = []domain.Schedule{{ID: "daily", State: domain.ScheduleActive, Work: active.Work, Spec: s, NextAt: &due}}
	s.At = "11:00:00"
	if _, err := scheduleChange(state, domain.ScheduleChange{Action: "run_agent", Spec: &s, OriginTurn: "t"}, false, now); !errors.Is(err, domain.ErrConflict) {
		t.Errorf("equivalent timer: %v", err)
	}
}

func TestLocalHeadOnlyNotifies(t *testing.T) {
	state := domain.SessionSchedules{Enabled: true, GitTargets: []domain.GitTarget{{BindingID: "app"}}}
	spec := domain.ScheduleSpec{Reason: "Check the commit", BindingID: "app"}
	req := domain.ScheduleChange{Action: "run_agent", OriginTurn: "turn", Spec: &spec}
	if _, err := scheduleChange(state, req, false, time.Now()); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("a Git watch cannot start a turn: %v", err)
	}
	req.Action = "watch"
	u, err := scheduleChange(state, req, false, time.Now())
	if err != nil || u.Rule.Watch == nil || u.Rule.Work != nil {
		t.Fatalf("notification: %+v, %v", u.Rule, err)
	}
}

func TestObservationDeadline(t *testing.T) {
	due := time.Unix(200, 0).UTC()
	rule := domain.Schedule{Spec: domain.ScheduleSpec{BindingID: "project"}, Watch: &domain.ScheduleWatch{Head: "A"}, NextAt: &due}
	a := domain.SourceSnapshot{Head: "A"}
	b := domain.SourceSnapshot{Head: "B"}
	first := observe(rule, a, true, due.Add(-time.Second), due.Add(time.Second))
	if !first.Quiet || !first.Rule.PollAt.Equal(due) || first.Result != nil {
		t.Fatal("a pre-deadline read settled the deadline")
	}
	failed := observe(*first.Rule, a, false, due, due)
	if failed.Result.Outcome != "unavailable" || failed.Rule.NextAt == nil || !failed.Rule.PollAt.After(due) {
		t.Fatal("failed read consumed the deadline or started a hot loop")
	}
	again := observe(*failed.Rule, a, false, due, due)
	if !again.Quiet || again.Result != nil {
		t.Fatal("repeated failure produced more noise")
	}
	changed := observe(*again.Rule, b, true, due, due)
	if changed.Rule.NextAt != nil || changed.Result.Outcome != "changed" || changed.Result.Versions[0].ID != "B" {
		t.Fatal("change must win the deadline")
	}
	repeat := observe(*changed.Rule, b, true, due, due)
	if !repeat.Quiet || repeat.Result != nil {
		t.Fatal("duplicate result")
	}
	reset := observe(*repeat.Rule, a, true, due, due)
	if reset.Result.Versions[0].ID != "A" {
		t.Fatal("a verified return to A was ignored")
	}
	expired := observe(rule, a, true, due, due)
	if expired.Result.Outcome != "unchanged" || expired.Rule.NextAt != nil {
		t.Fatal("expected one timeout")
	}
	late := observe(*expired.Rule, b, true, due, due)
	if late.Result.Outcome != "changed" {
		t.Fatal("lost late change")
	}
}

func TestPublishedReviewPosition(t *testing.T) {
	now := time.Now()
	r := domain.Schedule{Watch: &domain.ScheduleWatch{Head: "A", Seen: []string{"old"}}}
	snapshot := domain.SourceSnapshot{Head: "B", Published: []string{"old", "2", "3", "other"}, Versions: []domain.ScheduleVersion{{ID: "2"}, {ID: "old"}, {ID: "3"}}}
	update := observe(r, snapshot, true, now, now)
	versions := update.Result.Versions
	if len(versions) != 2 || versions[0].ID != "2" || versions[1].ID != "3" {
		t.Fatal(versions)
	}
	snapshot.Head = "A"
	snapshot.Versions = []domain.ScheduleVersion{{ID: "other"}}
	if !observe(*update.Rule, snapshot, true, now, now).Quiet {
		t.Fatal("head change resurrected an old review")
	}
}
