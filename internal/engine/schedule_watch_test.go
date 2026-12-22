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

func TestScheduleResultDismissValidation(t *testing.T) {
	state := domain.SessionSchedules{SessionID: "owner", Seq: 5, Enabled: false}
	now := time.Now().UTC()

	// MCP / non-operator is always forbidden from dismissing.
	if _, err := scheduleChange(state, domain.ScheduleChange{Action: "dismiss", ExpectedSeq: 5, ResultSeq: 12}, false, now); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("non-operator dismiss = %v, want ErrForbidden", err)
	}
	// Missing resultSeq, versionId on dismiss, or ack without ruleId are rejected.
	for _, bad := range []domain.ScheduleChange{
		{Action: "dismiss", ExpectedSeq: 5},
		{Action: "dismiss", ExpectedSeq: 5, ResultSeq: 12},
		{Action: "dismiss", ExpectedSeq: 5, ResultSeq: 12, VersionID: "v1"},
		{Action: "ack", ExpectedSeq: 5, ResultSeq: 12, VersionID: "v1"},
	} {
		if _, err := scheduleChange(state, bad, true, now); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("bad change %+v: got %v, want ErrBadRequest", bad, err)
		}
	}
}

func TestWorkScopeDetectsProjectAndDirectoryChanges(t *testing.T) {
	sess := domain.Session{ID: "s1", Harness: "codex", ModelID: "gpt-5.4", WorkspaceDir: "/tmp/s1"}
	emptyNil := workScope(sess, domain.SessionSchedules{})
	emptySlice := workScope(sess, domain.SessionSchedules{Projects: []domain.ProjectRef{}})
	if emptyNil != emptySlice {
		t.Fatalf("nil and empty project slices diverged: %q vs %q", emptyNil, emptySlice)
	}
	withDir := workScope(sess, domain.SessionSchedules{Projects: []domain.ProjectRef{
		{BindingID: "b1", Name: "notes", CanonicalPath: "/work/notes", Kind: domain.ProjectKindDir},
	}})
	withRepo := workScope(sess, domain.SessionSchedules{Projects: []domain.ProjectRef{
		{BindingID: "b1", Name: "notes", CanonicalPath: "/work/notes", Kind: domain.ProjectKindRepo},
	}})
	withOtherPath := workScope(sess, domain.SessionSchedules{Projects: []domain.ProjectRef{
		{BindingID: "b1", Name: "notes", CanonicalPath: "/work/other", Kind: domain.ProjectKindDir},
	}})
	if withDir == emptyNil || withDir == withRepo || withDir == withOtherPath {
		t.Fatalf("workScope failed to distinguish project changes: empty=%q dir=%q repo=%q other=%q", emptyNil, withDir, withRepo, withOtherPath)
	}
}

func TestObservationDeadline(t *testing.T) {
	const url = "https://github.com/acme/app/pull/42"
	due := time.Unix(200, 0).UTC()
	rule := domain.Schedule{
		Spec:   domain.ScheduleSpec{ReviewURL: url},
		Watch:  &domain.ScheduleWatch{Head: "A", Seen: []string{"old"}},
		NextAt: &due,
	}
	base := domain.SourceSnapshot{Head: "A", Published: []string{"old"}}
	review1 := domain.SourceSnapshot{Head: "B", Published: []string{"old", "r1"}, Versions: []domain.ScheduleVersion{{ID: "r1"}}}
	review2 := domain.SourceSnapshot{Head: "B", Published: []string{"old", "r1", "r2"}, Versions: []domain.ScheduleVersion{{ID: "r1"}, {ID: "r2"}}}

	first := observe(rule, base, true, due.Add(-time.Second), due.Add(time.Second))
	if !first.Quiet || !first.Rule.PollAt.Equal(due) || first.Result != nil {
		t.Fatal("a pre-deadline read settled the deadline")
	}
	failed := observe(*first.Rule, base, false, due, due)
	if failed.Result.Outcome != "unavailable" || failed.Rule.NextAt == nil || !failed.Rule.PollAt.After(due) {
		t.Fatal("failed read consumed the deadline or started a hot loop")
	}
	again := observe(*failed.Rule, base, false, due, due)
	if !again.Quiet || again.Result != nil {
		t.Fatal("repeated failure produced more noise")
	}
	changed := observe(*again.Rule, review1, true, due, due)
	if changed.Rule.NextAt != nil || changed.Result.Outcome != "changed" || len(changed.Result.Versions) != 1 || changed.Result.Versions[0].ID != "r1" {
		t.Fatal("change must win the deadline")
	}
	repeat := observe(*changed.Rule, review1, true, due, due)
	if !repeat.Quiet || repeat.Result != nil {
		t.Fatal("duplicate result")
	}
	second := observe(*repeat.Rule, review2, true, due, due)
	if second.Result == nil || len(second.Result.Versions) != 1 || second.Result.Versions[0].ID != "r2" {
		t.Fatal("subsequent review was ignored")
	}
	expired := observe(rule, base, true, due, due)
	if expired.Result.Outcome != "unchanged" || expired.Rule.NextAt != nil {
		t.Fatal("expected one timeout")
	}
	late := observe(*expired.Rule, review1, true, due, due)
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
