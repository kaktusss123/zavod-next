package engine

import (
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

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
