package engine

import (
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestPlaybookPositionAndBudget(t *testing.T) {
	var rule domain.Schedule
	first := domain.InboxItem{InboxRef: domain.InboxRef{ID: "A", Version: "1"}, Body: "first"}
	second, third := first, first
	second.ID, third.ID = "B", "C"
	now := time.Now()
	batch := []domain.InboxItem{first, second, first, third}
	check := func(free, newCount, duplicates, updated, unprocessed int) {
		t.Helper()
		runs := selectInbox(&rule, batch, free, now)
		c := rule.LastCheck
		if len(runs) != newCount || c.NewCount != newCount || c.Duplicates != duplicates || c.Updated != updated || c.Unprocessed != unprocessed {
			t.Fatalf("unexpected check: %+v", c)
		}
		for _, row := range runs {
			h := fingerprint(row)
			rule.Playback.Positions[row.ID] = domain.InboxPosition{Original: h, Fingerprint: h, Version: row.Version}
		}
	}
	check(0, 0, 1, 0, 3)
	check(5, 2, 1, 0, 1)
	batch[0].Body = "changed"
	batch[2] = batch[0]
	check(1, 1, 2, 1, 0)
	check(0, 0, 4, 0, 0)
	batch = nil
	check(1, 0, 0, 0, 0)
	batch = []domain.InboxItem{first}
	check(1, 0, 0, 1, 0)
}

func TestPlaybookPlanBindsOwnerAndRevision(t *testing.T) {
	s := domain.SessionSchedules{NodeID: "node", NodeEpoch: "epoch", SessionID: "owner"}
	b := domain.Playbook{ID: "instruction", Version: 1, Text: "Summarize"}
	r := domain.Schedule{ID: "rule", Revision: 1, Spec: domain.ScheduleSpec{BindingID: "project", PlaybookID: b.ID, PlaybookVersion: b.Version}}
	target := domain.AnalysisTarget{ModelID: "local/model"}
	plan := playPlan(s, r, b, target)
	for _, change := range []func(){func() { r.Revision++ }, func() { s.NodeEpoch = "other" }, func() { s.SessionID = "other" }, func() { r.Spec.BindingID = "other" }, func() { b.Text = "Updated" }, func() { target.ModelID = "other" }} {
		change()
		next := playPlan(s, r, b, target)
		if next == plan {
			t.Fatal("approval survived a material change")
		}
		plan = next
	}
}
