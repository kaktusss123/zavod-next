package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type sourceCheck struct {
	scheduleStore
	domain.WorkspaceInspector
	domain.ForgeClient
	snap domain.SourceSnapshot
	err  error
}

func (p *sourceCheck) ScheduleState(context.Context, string) (domain.SessionSchedules, error) {
	return domain.SessionSchedules{Enabled: true, GitTargets: []domain.GitTarget{{BindingID: "repo"}}, ReviewTargets: []string{"pr"}}, nil
}
func (p *sourceCheck) ProjectHead(context.Context, domain.ProjectRef) (string, error) {
	return p.snap.Head, p.err
}
func (p *sourceCheck) ReviewSnapshot(context.Context, string) (domain.SourceSnapshot, error) {
	return p.snap, p.err
}

func TestAnalysisChecksCurrentSourceAfterStartup(t *testing.T) {
	s := &sourceCheck{snap: domain.SourceSnapshot{Head: "B"}}
	e := &Engine{schedules: s, workspace: s, forge: s, scheduleLanes: newScheduleLanes()}
	r := domain.Schedule{Spec: domain.ScheduleSpec{BindingID: "repo"}, Watch: &domain.ScheduleWatch{Head: "B"}}
	work := directSendWork{analysisRule: &r}
	check := func(allowed bool) {
		t.Helper()
		err := e.verifyObservation(t.Context(), work)
		if (allowed && err != nil) || (!allowed && !errors.Is(err, errObservationChanged)) {
			t.Fatalf("allowed=%v: %v", allowed, err)
		}
	}
	check(true)
	s.snap.Head = "C"
	check(false)
	s.snap.Head = "B"
	s.err = errors.New("incomplete source")
	check(false)
	s.err = nil
	r.Spec = domain.ScheduleSpec{ReviewURL: "pr"}
	work.versions = []domain.ScheduleVersion{{ID: "1", State: "approved"}}
	check(false)
	s.snap.Versions = []domain.ScheduleVersion{{ID: "1", State: "approved"}}
	check(true)
	s.snap.Versions[0].State = "dismissed"
	check(false)
}

type analysisHistoryStore struct {
	domain.Store
	child domain.Session
}

func (s analysisHistoryStore) GetSession(context.Context, string) (domain.Session, error) {
	return s.child, nil
}

func TestAnalysisIssueDistinguishesProfileFromInstallation(t *testing.T) {
	bound := domain.AnalysisTarget{Fresh: true, ModelID: "lab/first", Endpoint: "local", Identity: "old"}
	child := domain.Session{ID: "child", Harness: "pi", Analysis: &bound}
	e := &Engine{store: analysisHistoryStore{child: child}}
	rule := domain.Schedule{State: domain.SchedulePaused, Analysis: &domain.AnalysisGrant{}, Playback: domain.Playback{SessionID: "child"}}
	check := func(target domain.AnalysisTarget, reason string) {
		t.Helper()
		issue := e.ruleAnalysisIssue(context.Background(), domain.SessionSchedules{}, rule, target, "")
		if issue == nil || issue.Reason != reason || issue.TargetSessionID != "child" {
			t.Fatalf("expected %q for child, got %+v", reason, issue)
		}
	}
	next := bound
	next.ModelID = "lab/second"
	check(next, "analysis_profile_changed")
	next.Identity = "other"
	check(next, "analysis_profile_changed")
	next.ModelID = bound.ModelID
	check(next, domain.DeliveryErrorAnalysisTargetChanged)
}

func TestAnalysisReplacementIsBoundToHistory(t *testing.T) {
	old := domain.AnalysisTarget{ModelID: "lab/model", Endpoint: "local", HistoryID: "one", Identity: "old"}
	state := domain.SessionSchedules{NodeID: "work", NodeEpoch: "v1", SessionID: "id", AnalysisOnly: true, AnalysisTarget: &old}
	if replacementPlan(state, old) != "" {
		t.Fatal("unchanged process got a replacement offer")
	}
	next := old
	next.Identity = "updated"
	plan := replacementPlan(state, next)
	if plan == "" {
		t.Fatal("missing replacement")
	}
	for _, edit := range []func(*domain.AnalysisTarget){
		func(p *domain.AnalysisTarget) { p.ModelID = "different" },
		func(p *domain.AnalysisTarget) { p.ThinkingLevel = "high" },
		func(p *domain.AnalysisTarget) { p.Endpoint = "other" },
		func(p *domain.AnalysisTarget) { p.HistoryID = "two" },
		func(p *domain.AnalysisTarget) { p.Instruction = "different" },
		func(p *domain.AnalysisTarget) { p.Fresh = true },
	} {
		p := next
		edit(&p)
		if replacementPlan(state, p) != "" {
			t.Fatal("incompatible replacement")
		}
	}
	next.Identity = "updated-again"
	if replacementPlan(state, next) == plan {
		t.Fatal("reused an earlier offer")
	}
}

func TestAnalysisConsentScope(t *testing.T) {
	state := domain.SessionSchedules{NodeID: "node", NodeEpoch: "epoch", SessionID: "session", Enabled: true}
	r := domain.Schedule{ID: "rule", Spec: domain.ScheduleSpec{BindingID: "project", Reason: "question"}}
	target := domain.AnalysisTarget{Instruction: "inspect", ModelID: "provider/model", HistoryID: "history"}
	plan := analysisPlan(state, r, target, "scope")
	if plan == analysisPlan(state, r, target, "other") || plan == "60c1be7e1f53606626a3eff3d0b02143d78c9765e02c20da165d7dea0229ad2d" {
		t.Fatal("a legacy grant or different working session could authorize this launch")
	}
	for _, edit := range []func(*domain.SessionSchedules, *domain.Schedule, *domain.AnalysisTarget){
		func(s *domain.SessionSchedules, _ *domain.Schedule, _ *domain.AnalysisTarget) { s.SessionID = "other" },
		func(s *domain.SessionSchedules, _ *domain.Schedule, _ *domain.AnalysisTarget) { s.NodeEpoch = "other" },
		func(_ *domain.SessionSchedules, r *domain.Schedule, _ *domain.AnalysisTarget) {
			r.Spec.BindingID = "other"
		},
		func(_ *domain.SessionSchedules, _ *domain.Schedule, t *domain.AnalysisTarget) {
			t.Instruction = "other"
		},
		func(_ *domain.SessionSchedules, _ *domain.Schedule, t *domain.AnalysisTarget) { t.ModelID = "other" },
		func(_ *domain.SessionSchedules, _ *domain.Schedule, t *domain.AnalysisTarget) { t.HistoryID = "other" },
	} {
		a, b, c := state, r, target
		edit(&a, &b, &c)
		if analysisPlan(a, b, c, "scope") == plan {
			t.Fatal("consent survived scope change")
		}
	}
	e := &Engine{}
	if err := e.changeAnalysis(domain.AgentContext(t.Context()), "session", domain.ScheduleChange{Action: "approve_analysis", Plan: plan}, &domain.IntakeIdentity{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatal(err)
	}
}
