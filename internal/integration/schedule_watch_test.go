package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/forge"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

type headProbe struct {
	*workspace.Inspector
	reads atomic.Int32
}

func (p *headProbe) ProjectHead(context.Context, domain.ProjectRef) (string, error) {
	switch p.reads.Add(1) {
	case 1:
		return "A", nil
	case 2, 3:
		return "B", nil
	case 4:
		return "", domain.ErrNotFound
	default:
		return "C", nil
	}
}

func TestUnchangedWatchesShareALaneWithoutWritingPollTimes(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{Title: "Watches", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	project, _, err := st.AttachProject(ctx, id, domain.ProjectRef{Name: "app", Kind: domain.ProjectKindRepo, CanonicalPath: t.TempDir()}, false)
	if err != nil {
		t.Fatal(err)
	}
	// Both are due on startup. The probe returns A for the first read and B for the second.
	for _, head := range []string{"A", "B"} {
		_, err = st.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
			return domain.ScheduleUpdate{Enabled: true, Rule: &domain.Schedule{
				ID: head, SessionID: id, State: domain.ScheduleActive,
				Spec:  domain.ScheduleSpec{Reason: head, BindingID: project.BindingID},
				Watch: &domain.ScheduleWatch{InitialHead: head, Head: head},
			}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	p := &headProbe{Inspector: workspace.New(dir)}
	eng, err := engine.New(engine.Config{Store: st, Workspace: p})
	if err != nil {
		t.Fatal(err)
	}
	if err = eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()
	end := time.Now().Add(3 * time.Second)
	for p.reads.Load() < 2 && time.Now().Before(end) {
		time.Sleep(10 * time.Millisecond)
	}
	view, err := eng.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if p.reads.Load() != 2 || len(view.Results) != 0 || len(view.Rules) != 2 {
		t.Fatalf("expected two quiet checks, got %d reads and %d results", p.reads.Load(), len(view.Results))
	}
	for _, rule := range view.Rules {
		if rule.PollAt.Unix() != 0 {
			t.Errorf("rewrote an unchanged observation %s for %v", rule.ID, rule.PollAt)
		}
	}
}

func TestScheduleWatch(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	p := &headProbe{Inspector: workspace.New(dir)}
	eng, err := engine.New(engine.Config{Store: st, Workspace: p})
	if err != nil {
		t.Fatal(err)
	}
	if err = eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()
	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{Title: "Observation", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	project, _, err := st.AttachProject(ctx, id, domain.ProjectRef{Name: "project", Kind: domain.ProjectKindRepo, CanonicalPath: t.TempDir()}, false)
	if err != nil {
		t.Fatal(err)
	}
	read := func() domain.SessionSchedules {
		t.Helper()
		state, err := eng.SessionSchedules(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	owner := func(change domain.ScheduleChange) {
		t.Helper()
		current := read()
		change.ExpectedSeq = current.Seq
		req, err := json.Marshal(map[string]any{"operation": "change_schedule", "sessionId": id, "body": change})
		if err != nil {
			t.Fatal(err)
		}
		cmd := domain.IntakeSubmission{Address: domain.IntakeAddress{NodeID: current.NodeID, NodeEpoch: current.NodeEpoch, CommandID: uuid.NewString()}, Request: req}
		receipt, err := eng.AcceptCommand(ctx, cmd)
		if err != nil {
			t.Fatal(err)
		}
		replay, err := eng.AcceptCommand(ctx, cmd)
		if err != nil || !replay.Replayed || replay.Seq != receipt.Seq {
			t.Fatalf("replay: %+v %v", replay, err)
		}
	}
	owner(domain.ScheduleChange{Action: "enable"})
	spec := domain.ScheduleSpec{Reason: "version", BindingID: "other", Zone: "UTC", At: time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04")}
	if _, err = eng.OwnSchedules(ctx, id, &domain.ScheduleChange{Action: "watch", Spec: &spec, ExpectedSeq: read().Seq}); !errors.Is(err, domain.ErrForbidden) || p.reads.Load() != 0 {
		t.Fatalf("foreign project: %v", err)
	}
	spec.BindingID = project.BindingID
	owner(domain.ScheduleChange{Action: "watch", Spec: &spec})
	end := time.Now().Add(3 * time.Second)
	for len(read().Results) == 0 && time.Now().Before(end) {
		time.Sleep(10 * time.Millisecond)
	}
	first := read()
	r := first.Rules[0]
	if r.Watch.InitialHead != "A" || r.Watch.Head != "B" || r.NextAt != nil || r.Alert != "changed" || len(first.Results) != 1 {
		t.Fatal(first)
	}
	check := domain.ScheduleChange{Action: "check", RuleID: r.ID}
	owner(check)
	if read().Seq != first.Seq || p.reads.Load() != 3 {
		t.Fatal("duplicate check made noise or replayed")
	}
	owner(check)
	if now := read(); now.Rules[0].Alert != "unavailable" || now.Rules[0].Watch.Head != "B" {
		t.Fatal(now)
	}
	owner(check)
	now := read()
	if len(now.Results) != 3 || now.Rules[0].Alert != "changed" || now.Results[0].Head != "C" || !now.Results[1].Hidden {
		t.Fatal(now)
	}
	mark := domain.ScheduleChange{Action: "ack", RuleID: r.ID, ResultSeq: first.Results[0].Seq, VersionID: "B", ExpectedSeq: now.Seq}
	if _, err = eng.OwnSchedules(ctx, id, &mark); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("MCP agent confirmed for operator: %v", err)
	}
	owner(domain.ScheduleChange{Action: "dismiss", RuleID: r.ID, ResultSeq: mark.ResultSeq})
	owner(domain.ScheduleChange{Action: "cancel", RuleID: r.ID})
	owner(mark)
	now = read()
	if !now.Results[2].Hidden || !now.Results[2].Versions[0].Acknowledged || now.Results[0].Versions[0].Acknowledged || now.Rules[0].Alert != "changed" || now.Rules[0].State != "cancelled" {
		t.Fatal(now)
	}
	older, err := eng.SchedulePage(ctx, id, now.Results[1].Seq)
	if err != nil || len(older.Results) != 1 || older.Results[0].Seq != mark.ResultSeq {
		t.Fatalf("history: %+v %v", older, err)
	}
}

type mutableWatchSources struct {
	*workspace.Inspector
	*forge.Client
	mu    sync.Mutex
	snap  domain.SourceSnapshot
	err   error
	reads atomic.Int32
}

func (m *mutableWatchSources) set(snap domain.SourceSnapshot, err error) {
	m.mu.Lock()
	m.snap = snap
	m.err = err
	m.mu.Unlock()
}

func (m *mutableWatchSources) ProjectHead(context.Context, domain.ProjectRef) (string, error) {
	m.reads.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snap.Head, m.err
}

func (m *mutableWatchSources) ReviewSnapshot(context.Context, string) (domain.SourceSnapshot, error) {
	m.reads.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snap, m.err
}

func TestScheduleWatchApproveVerifiesFreshSource(t *testing.T) {
	for _, kind := range []string{"git", "review", "unavailable"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			dataDir := t.TempDir()
			st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close() }()

			forgeClient, err := forge.NewClient(t.TempDir(), forge.WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
			if err != nil {
				t.Fatal(err)
			}
			sources := &mutableWatchSources{
				Inspector: workspace.New(dataDir),
				Client:    forgeClient,
				snap:      domain.SourceSnapshot{Head: "H1"},
			}
			drv := inboxDriver{newScriptedDriver("pi")}
			drv.onSend = func(s *scriptedSession, _ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				if err := guard.BeforeWrite(); err != nil {
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
				}
				if err := guard.WithWriteAttempt(func() {
					s.mu.Lock()
					defer s.mu.Unlock()
					s.sentInputs = append(s.sentInputs, input)
				}); err != nil {
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
				}
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}

			eng, err := engine.New(engine.Config{
				NodeName:      "test-node",
				NodeRole:      domain.NodeRoleLocal,
				Store:         st,
				Workspace:     sources,
				Forge:         sources,
				Drivers:       map[string]domain.HarnessDriver{"pi": drv},
				ProcessKiller: &recordingKiller{},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := eng.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = eng.Shutdown(context.Background()) }()

			created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
				Title: "Watch Approval", Harness: "pi", ModelID: "gpt-5.4",
			})
			if err != nil {
				t.Fatal(err)
			}
			id := created.Session.ID
			if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
				CommandID: uuid.NewString(), SessionID: id, Mode: domain.InputModeSend, Text: "seed history",
			}); err != nil {
				t.Fatal(err)
			}
			if err := drv.latestSession(id).completeLatestTurn(ctx, "Ready"); err != nil {
				t.Fatal(err)
			}

			spec := domain.ScheduleSpec{
				Reason: "Check updates",
				Zone:   "UTC",
				At:     time.Now().UTC().Add(2 * time.Hour).Format("2006-01-02T15:04"),
			}
			if kind == "review" {
				const prURL = "https://github.com/acme/app/pull/42"
				if _, _, err := st.SetSessionChangeRequestLink(ctx, id, domain.ChangeRequest{
					Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "acme/app", Number: 42, URL: prURL,
				}, true); err != nil {
					t.Fatal(err)
				}
				spec.ReviewURL = prURL
			} else {
				project, _, err := st.AttachProject(ctx, id, domain.ProjectRef{
					Name: "repo", Kind: domain.ProjectKindRepo, CanonicalPath: t.TempDir(),
				}, false)
				if err != nil {
					t.Fatal(err)
				}
				spec.BindingID = project.BindingID
			}

			read := func() domain.SessionSchedules {
				t.Helper()
				state, err := eng.SessionSchedules(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return state
			}
			tryChange := func(c domain.ScheduleChange) error {
				t.Helper()
				state := read()
				c.ExpectedSeq = state.Seq
				req, err := json.Marshal(map[string]any{"operation": "change_schedule", "sessionId": id, "body": c})
				if err != nil {
					t.Fatal(err)
				}
				_, err = eng.AcceptCommand(ctx, domain.IntakeSubmission{
					Address: domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: uuid.NewString()},
					Request: req,
				})
				return err
			}

			if err := tryChange(domain.ScheduleChange{Action: "enable"}); err != nil {
				t.Fatal(err)
			}
			if err := tryChange(domain.ScheduleChange{Action: "watch", Spec: &spec}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 3*time.Second, "initial quiet poll", func() bool {
				return sources.reads.Load() >= 2
			})

			state := read()
			if len(state.Rules) != 1 || state.Rules[0].AnalysisPlan == "" {
				t.Fatalf("expected active watch with analysis plan: %+v", state)
			}
			rule := state.Rules[0]

			// Mutate source BEFORE approving analysis.
			switch kind {
			case "git":
				sources.set(domain.SourceSnapshot{Head: "H2"}, nil)
			case "review":
				sources.set(domain.SourceSnapshot{
					Head:      "H1",
					Published: []string{"rev-1"},
					Versions:  []domain.ScheduleVersion{{ID: "rev-1", State: "COMMENTED"}},
				}, nil)
			case "unavailable":
				sources.set(domain.SourceSnapshot{}, domain.ErrNotFound)
			}

			err = tryChange(domain.ScheduleChange{
				Action: "approve_analysis", RuleID: rule.ID, Plan: rule.AnalysisPlan, Limit: 3,
			})
			if !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("approve_analysis on stale/unavailable source err = %v, want ErrConflict", err)
			}
			if drv.sendCount.Load() != 1 {
				t.Fatalf("sendCount after rejected approval = %d, want 1", drv.sendCount.Load())
			}

			afterReject := read()
			if afterReject.AnalysisOnly || afterReject.Rules[0].Analysis != nil {
				t.Fatalf("rejected approval must not grant analysis: %+v", afterReject)
			}
			if len(afterReject.Results) != 1 || afterReject.Results[0].Analysis != nil {
				t.Fatalf("expected one ordinary observation result: %+v", afterReject.Results)
			}
			if kind == "unavailable" {
				if !afterReject.Rules[0].Watch.Unavailable || afterReject.Rules[0].Alert != domain.ScheduleUnavailable {
					t.Fatalf("expected unavailable watch after failed approval check: %+v", afterReject.Rules[0])
				}
				return
			}
			if afterReject.Results[0].Outcome != domain.ScheduleChanged {
				t.Fatalf("expected changed observation before approval: %+v", afterReject.Results[0])
			}

			// Re-approving on the current state succeeds without spending any turns.
			freshRule := afterReject.Rules[0]
			if err := tryChange(domain.ScheduleChange{
				Action: "approve_analysis", RuleID: freshRule.ID, Plan: freshRule.AnalysisPlan, Limit: 3,
			}); err != nil {
				t.Fatalf("second approve_analysis on current state: %v", err)
			}
			if err := tryChange(domain.ScheduleChange{Action: "check", RuleID: freshRule.ID}); err != nil {
				t.Fatalf("manual check on unchanged state: %v", err)
			}
			if drv.sendCount.Load() != 1 {
				t.Fatalf("sendCount after unchanged check = %d, want 1", drv.sendCount.Load())
			}
			approved := read()
			if approved.Rules[0].Analysis == nil || approved.Rules[0].Analysis.Remaining != 3 {
				t.Fatalf("grant after unchanged check = %+v, want remaining=3", approved.Rules[0].Analysis)
			}

			// Only the NEXT change after approval consumes one analysis turn.
			if kind == "git" {
				sources.set(domain.SourceSnapshot{Head: "H3"}, nil)
			} else {
				sources.set(domain.SourceSnapshot{
					Head:      "H1",
					Published: []string{"rev-1", "rev-2"},
					Versions:  []domain.ScheduleVersion{{ID: "rev-1", State: "COMMENTED"}, {ID: "rev-2", State: "APPROVED"}},
				}, nil)
			}
			if err := tryChange(domain.ScheduleChange{Action: "check", RuleID: freshRule.ID}); err != nil {
				t.Fatalf("check after next change: %v", err)
			}
			waitUntil(t, 5*time.Second, "post-approval analysis delivered", func() bool {
				cur := read()
				return len(cur.Results) == 2 && cur.Results[0].Analysis != nil && cur.Results[0].Analysis.Status == "delivered"
			})
			if err := drv.latestSession(id).completeLatestTurn(ctx, "Explained"); err != nil {
				t.Fatal(err)
			}
			afterNext := read()
			if drv.sendCount.Load() != 2 || afterNext.Rules[0].Analysis.Remaining != 2 {
				t.Fatalf("after post-approval change: sendCount=%d grant=%+v", drv.sendCount.Load(), afterNext.Rules[0].Analysis)
			}
			// Re-polling the same version stays free.
			if err := tryChange(domain.ScheduleChange{Action: "check", RuleID: freshRule.ID}); err != nil {
				t.Fatalf("repeat check on same version: %v", err)
			}
			if drv.sendCount.Load() != 2 || read().Rules[0].Analysis.Remaining != 2 {
				t.Fatalf("repeat check spent extra turn: sendCount=%d", drv.sendCount.Load())
			}
		})
	}
}
