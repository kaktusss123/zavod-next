package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type sourceCheck struct {
	scheduleStore
	domain.WorkspaceInspector
	domain.ForgeClient
	snap           domain.SourceSnapshot
	err            error
	reviewDeadline time.Time
}

func (p *sourceCheck) ScheduleState(context.Context, string) (domain.SessionSchedules, error) {
	return domain.SessionSchedules{Enabled: true, GitTargets: []domain.GitTarget{{BindingID: "repo"}}, ReviewTargets: []string{"pr"}}, nil
}
func (p *sourceCheck) ProjectHead(context.Context, domain.ProjectRef) (string, error) {
	return p.snap.Head, p.err
}
func (p *sourceCheck) ReviewSnapshot(ctx context.Context, _ string) (domain.SourceSnapshot, error) {
	p.reviewDeadline, _ = ctx.Deadline()
	return p.snap, p.err
}

func TestAnalysisChecksCurrentSourceAfterStartup(t *testing.T) {
	s := &sourceCheck{snap: domain.SourceSnapshot{Head: "B"}}
	e := &Engine{schedules: s, workspace: s, forge: s, scheduleLanes: newScheduleLanes()}
	r := domain.Schedule{Spec: domain.ScheduleSpec{BindingID: "repo"}, Watch: &domain.ScheduleWatch{Head: "B"}}
	work := directSendWork{analysisRule: &r}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	check := func(allowed bool) {
		t.Helper()
		err := e.verifyObservation(ctx, work)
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
	if want, _ := ctx.Deadline(); !s.reviewDeadline.Equal(want) {
		t.Fatalf("shortened review deadline: got %v, want %v", s.reviewDeadline, want)
	}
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

type shellOwnerStubStore struct {
	domain.Store
	meta      domain.NodeMeta
	cards     map[string][]domain.SessionSummary
	errs      map[string]error
	deadlines []time.Time
}

func (s *shellOwnerStubStore) NodeMeta(context.Context) (domain.NodeMeta, error) {
	return s.meta, nil
}

func (s *shellOwnerStubStore) GetShellSession(_ context.Context, _, sessionID string) (domain.SessionSummary, error) {
	return s.cards[sessionID][0], nil
}

func (s *shellOwnerStubStore) ListShellUpserts(ctx context.Context, _, sessionID string) ([]domain.SessionSummary, error) {
	deadline, _ := ctx.Deadline()
	s.deadlines = append(s.deadlines, deadline)
	if err := s.errs[sessionID]; err != nil {
		return nil, err
	}
	rows, ok := s.cards[sessionID]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return rows, nil
}

func TestPublishShellIncludesBackgroundOwnerTitleAndErrors(t *testing.T) {
	child := domain.SessionSummary{ID: "child", Kind: domain.SessionKindUser, Background: &domain.Background{OwnerSessionID: "owner"}}
	owner := domain.SessionSummary{ID: "owner", Kind: domain.SessionKindUser, ScheduleAlert: "analysis_completed"}
	st := &shellOwnerStubStore{
		meta: domain.NodeMeta{NodeID: "node-1", NodeEpoch: "ep-1"},
		cards: map[string][]domain.SessionSummary{
			"child": {child, owner},
			"owner": {owner},
		},
		errs: map[string]error{},
	}
	broker := NewEventBroker(8, 8)
	e := &Engine{
		cfg:      Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
		store:    st,
		broker:   broker,
		sessions: map[string]*sessionRuntime{},
	}
	// Mark both child and owner as generating titles to prove each card gets its own flag.
	e.sessions["child"] = &sessionRuntime{sessionID: "child", autoRenameInFlight: true}
	e.sessions["owner"] = &sessionRuntime{sessionID: "owner", manualRenameInFlight: true}

	sub := broker.prepareShellSub()
	broker.activateShellSub(sub, domain.ShellSnapshot{NodeID: "node-1", NodeEpoch: "ep-1", Seq: 0})
	defer sub.Close()
	nextDelta := func() domain.ShellDelta {
		t.Helper()
		select {
		case d, ok := <-sub.Events():
			if !ok {
				t.Fatal("unexpected shell invalidation")
			}
			return d
		default:
			t.Fatal("no delta published")
			return domain.ShellDelta{}
		}
	}

	// Ordinary sessions still cost a single read. Both cards of an analysis
	// must share one deadline while the publisher holds commitPublishMu.
	e.publishShellUpsert("owner", 1)
	if delta := nextDelta(); len(delta.Upserts) != 1 || len(st.deadlines) != 1 {
		t.Fatalf("ordinary session: %+v, reads=%d", delta, len(st.deadlines))
	}
	st.deadlines = nil

	// 1. Upsert child includes both child and owner in a single delta with independent TitleGenerating flags.
	e.publishShellUpsert("child", 2)
	delta := nextDelta()
	if len(st.deadlines) != 1 || st.deadlines[0].IsZero() {
		t.Fatalf("expected a single bounded read for child and owner: %v", st.deadlines)
	}
	if delta.Seq != 2 || len(delta.Upserts) != 2 ||
		delta.Upserts[0].ID != "child" || !delta.Upserts[0].TitleGenerating ||
		delta.Upserts[1].ID != "owner" || !delta.Upserts[1].TitleGenerating {
		t.Fatalf("unexpected combined upsert delta: %+v", delta)
	}

	// 2. Deleted owner (ErrNotFound) omits owner without invalidating the subscription.
	delete(st.cards, "owner")
	st.cards["child"] = []domain.SessionSummary{child}
	e.publishShellUpsert("child", 3)
	delta = nextDelta()
	if delta.Seq != 3 || len(delta.Upserts) != 1 || delta.Upserts[0].ID != "child" || sub.NeedsResync() {
		t.Fatalf("deleted owner upsert delta: %+v (resync=%v)", delta, sub.NeedsResync())
	}

	// 3. Removal with deleted owner omits owner without invalidating the subscription.
	e.publishShellRemoval("child", 4, "owner")
	delta = nextDelta()
	if delta.Seq != 4 || len(delta.Upserts) != 0 || len(delta.RemovedIDs) != 1 || delta.RemovedIDs[0] != "child" || sub.NeedsResync() {
		t.Fatalf("deleted owner removal delta: %+v (resync=%v)", delta, sub.NeedsResync())
	}

	// 4. Removal with live owner puts both RemovedIDs and owner Upsert in one delta with owner's TitleGenerating.
	owner.ScheduleAlert = "analysis_blocked"
	st.cards["owner"] = []domain.SessionSummary{owner}
	e.publishShellRemoval("child", 5, "owner")
	delta = nextDelta()
	if delta.Seq != 5 || len(delta.RemovedIDs) != 1 || delta.RemovedIDs[0] != "child" ||
		len(delta.Upserts) != 1 || delta.Upserts[0].ID != "owner" || !delta.Upserts[0].TitleGenerating {
		t.Fatalf("live owner removal delta: %+v", delta)
	}

	// 5. A failed read of the pair forces a resync.
	st.errs["child"] = context.DeadlineExceeded
	e.publishShellUpsert("child", 6)
	if _, ok := <-sub.Events(); ok || !sub.NeedsResync() {
		t.Fatalf("expected resync on owner read error during upsert (ok=%v resync=%v)", ok, sub.NeedsResync())
	}

	// 6. A failed owner read on removal also forces a resync.
	st.errs["owner"] = context.DeadlineExceeded
	sub2 := broker.prepareShellSub()
	broker.activateShellSub(sub2, domain.ShellSnapshot{NodeID: "node-1", NodeEpoch: "ep-1", Seq: 6})
	defer sub2.Close()
	e.publishShellRemoval("child", 7, "owner")
	if _, ok := <-sub2.Events(); ok || !sub2.NeedsResync() {
		t.Fatalf("expected resync on owner read error during removal (ok=%v resync=%v)", ok, sub2.NeedsResync())
	}
}

type pendingActivityStub struct {
	domain.UpdateActivityStore
	pending bool
	err     error
}

func (p pendingActivityStub) SessionHasPendingOrUncertainDelivery(context.Context, string) (bool, error) {
	return p.pending, p.err
}

func TestAnalysisBlockIgnoresEmptyQueueProbe(t *testing.T) {
	sess := domain.Session{ID: "work", Kind: domain.SessionKindUser, Status: domain.SessionStatusIdle}
	store := &shellOwnerStubStore{
		cards: map[string][]domain.SessionSummary{sess.ID: {{ID: sess.ID, Status: sess.Status}}},
	}
	e := &Engine{
		store:               store,
		updateActivityStore: pendingActivityStub{},
		sessions:            map[string]*sessionRuntime{},
	}
	rt := e.getOrCreateRuntime(sess.ID)
	rt.dispatching = true
	rt.queuePending = true
	if got := e.analysisBlock(t.Context(), sess); got != "" {
		t.Fatalf("empty queue probe blocked analysis: %q", got)
	}
	store.cards[sess.ID][0].QueuedCount = 1
	if got := e.analysisBlock(t.Context(), sess); got != "queue" {
		t.Fatalf("pending message: got %q, want queue", got)
	}
	store.cards[sess.ID][0].QueuedCount = 0
	rt.turnActive = true
	if got := e.analysisBlock(t.Context(), sess); got != "busy" {
		t.Fatalf("claimed message: got %q, want busy", got)
	}
}

func TestAnalysisBlockColdPersistedStatusesAndPriority(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()

	run := func(sess domain.Session, summary domain.SessionSummary, pending bool) string {
		st := &shellOwnerStubStore{
			cards: map[string][]domain.SessionSummary{sess.ID: {summary}},
		}
		e := &Engine{
			store:               st,
			updateActivityStore: pendingActivityStub{pending: pending},
			sessions:            map[string]*sessionRuntime{}, // Cold state: no in-memory runtime.
		}
		return e.analysisBlock(ctx, sess)
	}

	baseSess := domain.Session{ID: "s1", Kind: domain.SessionKindUser, Status: domain.SessionStatusIdle}
	baseSummary := domain.SessionSummary{ID: "s1", Kind: domain.SessionKindUser, Status: domain.SessionStatusIdle}

	// Ordinary cold sessions (idle / error / interrupted) must NOT be falsely blocked.
	for _, st := range []domain.SessionStatus{domain.SessionStatusIdle, domain.SessionStatusError, domain.SessionStatusInterrupted} {
		s, sum := baseSess, baseSummary
		s.Status, sum.Status = st, st
		if got := run(s, sum, false); got != "" {
			t.Fatalf("cold ordinary status %q got blocked with %q", st, got)
		}
	}

	// Cold persisted active statuses (running / stopping / waiting_input) MUST block with "busy".
	for _, st := range []domain.SessionStatus{domain.SessionStatusRunning, domain.SessionStatusStopping, domain.SessionStatusWaitingInput} {
		s, sum := baseSess, baseSummary
		s.Status, sum.Status = st, st
		if got := run(s, sum, false); got != "busy" {
			t.Fatalf("cold persisted status %q = %q, want %q", st, got, "busy")
		}
	}

	// Priorities: session_changed > paused > uncertain > dialog > queue > busy.
	archivedSess := baseSess
	archivedSess.ArchivedAt = &now
	archivedSess.Status = domain.SessionStatusRunning
	runningSummary := baseSummary
	runningSummary.Status = domain.SessionStatusRunning
	if got := run(archivedSess, runningSummary, true); got != "session_changed" {
		t.Fatalf("archived + running = %q, want session_changed", got)
	}

	uncSess := baseSess
	uncSess.HasUncertain = true
	uncSummary := runningSummary
	uncSummary.PendingDialogsCount = 1
	uncSummary.QueuedCount = 1
	if got := run(uncSess, uncSummary, false); got != "uncertain" {
		t.Fatalf("hasUncertain + dialog + queue + running = %q, want uncertain", got)
	}

	dlgSummary := runningSummary
	dlgSummary.PendingDialogsCount = 1
	dlgSummary.QueuedCount = 1
	if got := run(baseSess, dlgSummary, false); got != "dialog" {
		t.Fatalf("dialog + queue + running = %q, want dialog", got)
	}

	qSummary := runningSummary
	qSummary.QueuedCount = 1
	if got := run(baseSess, qSummary, false); got != "queue" {
		t.Fatalf("queue + running = %q, want queue", got)
	}

	// Out-of-snapshot pending/uncertain delivery check still fires on an idle cold session.
	if got := run(baseSess, baseSummary, true); got != "uncertain" {
		t.Fatalf("idle + pending delivery = %q, want uncertain", got)
	}
}
