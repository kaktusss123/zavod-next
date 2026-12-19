package engine

import (
	"errors"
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
	plan := playPlan(s, r, b, target, "scope")
	for _, change := range []func(){func() { r.Revision++ }, func() { s.NodeEpoch = "other" }, func() { s.SessionID = "other" }, func() { r.Spec.BindingID = "other" }, func() { b.Text = "Updated" }, func() { target.ModelID = "other" }} {
		change()
		next := playPlan(s, r, b, target, "scope")
		if next == plan {
			t.Fatal("approval survived a material change")
		}
		plan = next
	}
}

func TestPlaybookFollowUpPlanBindsAllSafetyInputs(t *testing.T) {
	s := domain.SessionSchedules{NodeID: "node", NodeEpoch: "epoch", SessionID: "owner"}
	b := domain.Playbook{ID: "book", Version: 1, Name: "Review", Text: "Summarize"}
	r := domain.Schedule{
		ID: "rule", Revision: 2,
		Spec:        domain.ScheduleSpec{BindingID: "bind-1", PlaybookID: b.ID, PlaybookVersion: 1},
		Instruction: &b,
		Playback:    domain.Playback{Generation: "gen-1"},
	}
	proj := domain.ProjectRef{BindingID: "bind-1", CanonicalPath: "/tmp/proj", Kind: domain.ProjectKindDir}
	target := domain.Session{ID: "bg-1", Analysis: &domain.AnalysisTarget{Fresh: true, ModelID: "local/model", Identity: "id-1"}}
	prevSeq := int64(42)
	objID, ver, hash, mode := "A1", "2", "hash-2", "update"

	base := followUpPlan(s, r, proj, target, prevSeq, objID, ver, hash, mode)
	for name, mutate := range map[string]func(){
		"nodeEpoch":  func() { s.NodeEpoch = "epoch-2" },
		"owner":      func() { s.SessionID = "owner-2" },
		"target":     func() { target.ID = "bg-2" },
		"revision":   func() { r.Revision++ },
		"generation": func() { r.Playback.Generation = "gen-2" },
		"projPath":   func() { proj.CanonicalPath = "/tmp/other" },
		"projKind":   func() { proj.Kind = domain.ProjectKindRepo },
		"bookText":   func() { b.Text = "Changed" },
		"targetID":   func() { target.Analysis.Identity = "id-2" },
		"prevSeq":    func() { prevSeq = 43 },
		"objectID":   func() { objID = "A2" },
		"version":    func() { ver = "3" },
		"hash":       func() { hash = "hash-3" },
		"mode":       func() { mode = "retry" },
	} {
		mutate()
		next := followUpPlan(s, r, proj, target, prevSeq, objID, ver, hash, mode)
		if next == base {
			t.Fatalf("followUpPlan ignored %s mutation", name)
		}
		base = next
	}
}

func TestPlaybookFollowUpModeRejectsUncertainAndDeleted(t *testing.T) {
	posSame := domain.InboxPosition{Original: "h1", Fingerprint: "h1", SessionID: "bg", Version: "1"}
	posChanged := domain.InboxPosition{Original: "h1", Fingerprint: "h2", SessionID: "bg", Version: "2"}
	for _, tc := range []struct {
		name string
		res  domain.ScheduleResult
		pos  domain.InboxPosition
		want string
		ok   bool
	}{
		{"proven not_sent", domain.ScheduleResult{Object: &domain.InboxRef{ID: "A", Version: "1"}, Analysis: &domain.AnalysisRun{AttemptID: "a", Status: "blocked", DeliveryState: string(domain.DeliveryStateNotSent)}}, posSame, "retry", true},
		{"uncertain never retryable", domain.ScheduleResult{Object: &domain.InboxRef{ID: "A", Version: "1"}, Analysis: &domain.AnalysisRun{AttemptID: "a", Status: "uncertain", DeliveryState: string(domain.DeliveryStateUncertain)}}, posChanged, "", false},
		{"dispatching never retryable", domain.ScheduleResult{Object: &domain.InboxRef{ID: "A", Version: "1"}, Analysis: &domain.AnalysisRun{AttemptID: "a", Status: "dispatching", DeliveryState: string(domain.DeliveryStateDispatching)}}, posChanged, "", false},
		{"deleted never retryable", domain.ScheduleResult{Object: &domain.InboxRef{ID: "A", Version: "1"}, Analysis: &domain.AnalysisRun{AttemptID: "a", Status: "deleted", DeliveryState: string(domain.DeliveryStateNotSent)}}, posSame, "", false},
		{"completed unchanged", domain.ScheduleResult{Object: &domain.InboxRef{ID: "A", Version: "1"}, Analysis: &domain.AnalysisRun{AttemptID: "a", Status: "completed", DeliveryState: string(domain.DeliveryStateDelivered)}}, posSame, "", false},
		{"completed updated", domain.ScheduleResult{Object: &domain.InboxRef{ID: "A", Version: "1"}, Analysis: &domain.AnalysisRun{AttemptID: "a", Status: "completed", DeliveryState: string(domain.DeliveryStateDelivered)}}, posChanged, "update", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := followUpMode(tc.res, tc.pos)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("followUpMode = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestScheduleChangeManualDismissValidation(t *testing.T) {
	state := domain.SessionSchedules{SessionID: "owner", Seq: 5, Enabled: false}
	now := time.Now().UTC()

	// Operator may dismiss a rule-less manual result by exact resultSeq even when disabled.
	upd, err := scheduleChange(state, domain.ScheduleChange{Action: "dismiss", ExpectedSeq: 5, ResultSeq: 12}, true, now)
	if err != nil || upd.Mark == nil || upd.Mark.ResultSeq != 12 || upd.Mark.RuleID != "" || upd.Enabled {
		t.Fatalf("operator manual dismiss = (%+v, %v), want mark seq=12 enabled=false", upd, err)
	}
	// MCP / non-operator is always forbidden from dismissing.
	if _, err := scheduleChange(state, domain.ScheduleChange{Action: "dismiss", ExpectedSeq: 5, ResultSeq: 12}, false, now); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("non-operator dismiss = %v, want ErrForbidden", err)
	}
	// Missing resultSeq, versionId on dismiss, or ack without ruleId are rejected.
	for _, bad := range []domain.ScheduleChange{
		{Action: "dismiss", ExpectedSeq: 5},
		{Action: "dismiss", ExpectedSeq: 5, ResultSeq: 12, VersionID: "v1"},
		{Action: "ack", ExpectedSeq: 5, ResultSeq: 12, VersionID: "v1"},
	} {
		if _, err := scheduleChange(state, bad, true, now); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("bad change %+v: got %v, want ErrBadRequest", bad, err)
		}
	}
}
