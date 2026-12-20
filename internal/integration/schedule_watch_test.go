package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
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
	beforeReview func()
	mu           sync.Mutex
	snap         domain.SourceSnapshot
	err          error
	reads        atomic.Int32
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
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.beforeReview != nil {
		m.beforeReview()
		m.beforeReview = nil
	}
	m.reads.Add(1)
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
			drv := newGuardedAnalysisDriver()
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
			work := drv.latestSession(id)
			tryChange := func(c domain.ScheduleChange) error {
				return acceptScheduleChangeErr(ctx, eng, id, c)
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
			target := read().Results[0].TargetSessionID
			child := drv.latestSession(target)
			if child == nil || child == work || len(child.projects) != 0 || len(work.inputs()) != 1 {
				t.Fatal("watch did not use a separate analysis session")
			}
			if err := child.completeLatestTurn(ctx, "Explained"); err != nil {
				t.Fatal(err)
			}
			afterNext := read()
			if afterNext.AnalysisOnly || afterNext.Results[0].Analysis.Status != "completed" || drv.latestSession(id) != work {
				t.Fatalf("wrong destination: %+v", afterNext.Results[0])
			}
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

func TestScheduleWatchDismissRequiresAnalysisOutcome(t *testing.T) {
	for _, tc := range []struct{ kind, outcome, action string }{
		{"analysis", "failed", ""}, {"analysis", "uncertain", ""}, {"analysis", "failed", "watch"},
		{"work", "failed", "run_agent"}, {"work", "uncertain", "run_agent"},
	} {
		outcome := tc.outcome
		t.Run(tc.kind+"_"+outcome, func(t *testing.T) {
			ctx := t.Context()
			drv := newGatedFreshSendDriver()
			st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
			defer func() { _ = eng.Shutdown(context.Background()); _ = st.Close() }()
			repo := t.TempDir()
			runGitWT(t, repo, "init", "-b", "main")
			runGitWT(t, repo, "commit", "--allow-empty", "-m", "base")
			created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
				Title: "Owner", Harness: "pi", ModelID: "local/fixture", ProjectPaths: []string{repo},
			})
			if err != nil {
				t.Fatal(err)
			}
			id := created.Session.ID
			if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Mode: domain.InputModeSend, Text: "seed"}); err != nil {
				t.Fatal(err)
			}
			read := func() domain.SessionSchedules {
				t.Helper()
				page, err := eng.SessionSchedules(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return page
			}
			change := func(c domain.ScheduleChange) {
				t.Helper()
				if err := acceptScheduleChangeErr(ctx, eng, id, c); err != nil {
					t.Fatalf("%s: %v", c.Action, err)
				}
			}
			state := read()
			spec := &domain.ScheduleSpec{BindingID: state.GitTargets[0].BindingID, Reason: "Track HEAD"}
			if tc.action != "" {
				state, err = eng.OwnSchedules(ctx, id, &domain.ScheduleChange{Action: tc.action, ExpectedSeq: state.Seq, Spec: spec})
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := drv.latestSession(id).completeLatestTurn(ctx, "Ready"); err != nil {
				t.Fatal(err)
			}
			if read().Seq != state.Seq {
				t.Fatal("manual turn invalidated the schedule revision")
			}
			if tc.action == "" {
				change(domain.ScheduleChange{Action: "enable"})
				spec.Zone, spec.At = "UTC", time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04")
				change(domain.ScheduleChange{Action: "watch", Spec: spec})
			} else if s, err := st.GetSession(ctx, id); err != nil || !s.SnoozeIndefinite {
				t.Fatalf("registered wait should snooze the owner: %v", err)
			}
			rule := read().Rules[0]
			if tc.kind == "analysis" {
				change(domain.ScheduleChange{Action: "approve_analysis", RuleID: rule.ID, Plan: rule.AnalysisPlan, Limit: 1})
			}
			if outcome == "uncertain" {
				drv.armUncertain()
			}
			held, release := drv.armHold()
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			runGitWT(t, repo, "commit", "--allow-empty", "-m", "trigger")
			change(domain.ScheduleChange{Action: "check", RuleID: rule.ID})
			select {
			case <-held:
			case <-time.After(5 * time.Second):
				t.Fatal("delivery did not reach the write gate")
			}
			if outcome == "failed" {
				resume()
				waitUntil(t, 5*time.Second, "Pi accepted the command", func() bool {
					return read().Results[0].Analysis.Status == "delivered"
				})
			}
			page := read()
			result := page.Results[0]
			if s, err := st.GetSession(ctx, id); err != nil || s.SnoozeIndefinite {
				t.Fatalf("observation should wake the owner: %v", err)
			}
			if row, err := st.GetShellSession(ctx, "", id); err != nil || row.ScheduleAlert != tc.kind+"_running" {
				t.Fatalf("expected running alert, got %q, %v", row.ScheduleAlert, err)
			}
			dismiss := domain.ScheduleChange{Action: "dismiss", RuleID: rule.ID, ResultSeq: result.Seq, ExpectedSeq: page.Seq}
			if err := acceptScheduleChangeErr(ctx, eng, id, dismiss); !errors.Is(err, domain.ErrConflict) {
				t.Errorf("dismiss during %s: %v, want conflict", result.Analysis.Status, err)
			}
			if p := read(); p.Seq != page.Seq || p.Results[0].Hidden {
				t.Errorf("early dismiss changed the pending result at seq %d", page.Seq)
			}
			if outcome == "uncertain" {
				resume()
			} else {
				payload, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusFailed, ErrorCode: "pi_turn_failed"})
				if err := drv.latestSession(result.TargetSessionID).sink.OnEvent(ctx, domain.NewStreamEvent{
					StreamID: "root", TurnID: result.Analysis.TurnID, Kind: domain.StreamEventKindTurn, PayloadJSON: payload,
				}); err != nil {
					t.Fatal(err)
				}
			}
			waitUntil(t, 5*time.Second, outcome, func() bool { return read().Results[0].Analysis.Status == outcome })
			if err := acceptScheduleChangeErr(ctx, eng, id, dismiss); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("stale dismiss after outcome: %v", err)
			}
			if p := read(); p.Problem == nil || p.Problem.Seq != result.Seq || p.Problem.Analysis == nil || p.Problem.Analysis.Status != outcome || p.Results[0].Hidden {
				t.Fatalf("missing %s signal for result %d: %+v", outcome, result.Seq, p.Problem)
			}
			if row, err := st.GetShellSession(ctx, "", id); err != nil || row.ScheduleAlert != tc.kind+"_"+outcome {
				t.Fatalf("owner alert: %q, %v", row.ScheduleAlert, err)
			}
			dismiss.ExpectedSeq = read().Seq
			change(dismiss)
			if p := read(); p.Problem != nil || !p.Results[0].Hidden || p.Results[0].Analysis.Status != outcome {
				t.Fatalf("dismiss changed history or kept problem: %+v", p)
			}
			if row, err := st.GetShellSession(ctx, "", id); err != nil || row.ScheduleAlert != "" {
				t.Fatalf("owner alert after dismiss: %q, %v", row.ScheduleAlert, err)
			}
		})
	}
}

func TestProtectedWatchMCPCheckAndFreeSignalsAfterExhaustionOrRevoke(t *testing.T) {
	sameStamp := time.Date(2026, 12, 19, 21, 0, 0, 0, time.UTC)
	for _, kind := range []string{"git", "review"} {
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
			sources := &mutableWatchSources{Inspector: workspace.New(dataDir), Client: forgeClient, snap: domain.SourceSnapshot{Head: "H1"}}
			drv := &replaceableInboxDriver{scriptedDriver: newGuardedAnalysisDriver().scriptedDriver}
			profile := "approved-profile"
			drv.identity.Store(&profile)
			eng, err := engine.New(engine.Config{
				NodeName: "watch-node", NodeRole: domain.NodeRoleLocal, Store: st,
				Workspace: sources, Forge: sources, Drivers: map[string]domain.HarnessDriver{"pi": drv},
				ProcessKiller: &recordingKiller{},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := eng.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = eng.Shutdown(context.Background()) }()

			created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Watch", Harness: "pi", ModelID: "gpt-5.4"})
			if err != nil {
				t.Fatal(err)
			}
			id := created.Session.ID
			if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: uuid.NewString(), SessionID: id, Mode: domain.InputModeSend, Text: "seed"}); err != nil {
				t.Fatal(err)
			}
			if err := drv.latestSession(id).completeLatestTurn(ctx, "Ready"); err != nil {
				t.Fatal(err)
			}

			spec := domain.ScheduleSpec{Reason: "Track updates", Zone: "UTC", At: time.Now().UTC().Add(2 * time.Hour).Format("2006-01-02T15:04")}
			if kind == "review" {
				const prURL = "https://github.com/acme/app/pull/77"
				if _, _, err := st.SetSessionChangeRequestLink(ctx, id, domain.ChangeRequest{
					Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "acme/app", Number: 77, URL: prURL,
				}, true); err != nil {
					t.Fatal(err)
				}
				spec.ReviewURL = prURL
			} else {
				project, _, err := st.AttachProject(ctx, id, domain.ProjectRef{Name: "repo", Kind: domain.ProjectKindRepo, CanonicalPath: t.TempDir()}, false)
				if err != nil {
					t.Fatal(err)
				}
				spec.BindingID = project.BindingID
			}

			read := func() domain.SessionSchedules {
				t.Helper()
				s, err := eng.SessionSchedules(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			op := func(c domain.ScheduleChange) {
				t.Helper()
				if err := acceptScheduleChangeErr(ctx, eng, id, c); err != nil {
					t.Fatalf("operator %s: %v", c.Action, err)
				}
			}
			agentCheck := func(ruleID string) (domain.SessionSchedules, error) {
				return eng.OwnSchedules(ctx, id, &domain.ScheduleChange{Action: "check", RuleID: ruleID, ExpectedSeq: read().Seq})
			}
			var seenReviews []string
			var versions []domain.ScheduleVersion
			advance := func(tag, state string) {
				if kind == "git" {
					sources.set(domain.SourceSnapshot{Head: "H-" + tag}, nil)
					return
				}
				seenReviews = append(seenReviews, "rev-"+tag)
				versions = append(versions, domain.ScheduleVersion{ID: "rev-" + tag, State: state, SubmittedAt: &sameStamp})
				sources.set(domain.SourceSnapshot{Head: "H1", Published: append([]string(nil), seenReviews...), Versions: append([]domain.ScheduleVersion(nil), versions...)}, nil)
			}
			assertAlert := func(stage, want string) {
				t.Helper()
				if row, err := st.GetShellSession(ctx, "", id); err != nil || row.ScheduleAlert != want {
					t.Fatalf("%s: alert=%q err=%v, want %q", stage, row.ScheduleAlert, err, want)
				}
			}

			op(domain.ScheduleChange{Action: "enable"})
			op(domain.ScheduleChange{Action: "watch", Spec: &spec})
			waitUntil(t, 3*time.Second, "initial quiet poll", func() bool { return sources.reads.Load() >= 2 })
			ruleID := read().Rules[0].ID

			// 1. Ordinary free watch allows agent MCP check.
			advance("free", "COMMENTED")
			if _, err := agentCheck(ruleID); err != nil {
				t.Fatalf("free watch agent check: %v", err)
			}
			if cur := read(); len(cur.Results) != 1 || cur.Results[0].Analysis != nil {
				t.Fatalf("expected free changed result: %+v", cur.Results)
			}

			// 2. Approve limit=2; unchanged MCP check stays quiet.
			op(domain.ScheduleChange{Action: "approve_analysis", RuleID: ruleID, Plan: read().Rules[0].AnalysisPlan, Limit: 2})
			beforeSame := read()
			if _, err := agentCheck(ruleID); err != nil || read().Seq != beforeSame.Seq || drv.sendCount.Load() != 1 {
				t.Fatalf("unchanged agent check: err=%v sends=%d", err, drv.sendCount.Load())
			}

			// 3. First and second separate versions (same submittedAt for reviews): MCP check returns explained ErrForbidden
			// without moving position or spending, while operator check analyzes both in the same protected target.
			var targetID string
			for step, tag := range []string{"v1", "v2"} {
				advance(tag, map[int]string{0: "COMMENTED", 1: "APPROVED"}[step])
				before := read()
				if _, err := agentCheck(ruleID); !errors.Is(err, domain.ErrForbidden) || !strings.Contains(err.Error(), "MCP") || !strings.Contains(err.Error(), "next poll") {
					t.Fatalf("%s agent check err = %v, want explained ErrForbidden", tag, err)
				}
				if after := read(); after.Seq != before.Seq || after.Rules[0].Watch.Head != before.Rules[0].Watch.Head ||
					len(after.Results) != len(before.Results) || after.Rules[0].Analysis.Remaining != 2-step {
					t.Fatalf("%s rejected agent check mutated state: %+v", tag, after)
				}
				op(domain.ScheduleChange{Action: "check", RuleID: ruleID})
				wantResults := len(before.Results) + 1
				waitUntil(t, 5*time.Second, tag+" delivered", func() bool {
					cur := read()
					return len(cur.Results) == wantResults && cur.Results[0].Analysis != nil && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
				})
				cur := read()
				if step == 0 {
					targetID = cur.Results[0].TargetSessionID
				} else if cur.Results[0].TargetSessionID != targetID {
					t.Fatalf("second version used target %q, want %q", cur.Results[0].TargetSessionID, targetID)
				}
				if err := drv.latestSession(targetID).completeLatestTurn(ctx, "Explained "+tag); err != nil {
					t.Fatal(err)
				}
				if _, err := agentCheck(ruleID); err != nil {
					t.Fatalf("unchanged check after %s: %v", tag, err)
				}
			}

			// 4. Exhausted (2/2): next version is an ordinary free changed notification (no blocked/limit noise),
			// works via MCP check, keeps exhausted status + new consent offer, and preserves ack/dismiss/history.
			advance("v3-exhausted", "COMMENTED")
			if _, err := agentCheck(ruleID); err != nil {
				t.Fatalf("exhausted watch agent check: %v", err)
			}
			afterExhausted := read()
			if afterExhausted.Results[0].Outcome != domain.ScheduleChanged || afterExhausted.Results[0].Analysis != nil {
				t.Fatalf("post-exhaustion change must be ordinary changed: %+v", afterExhausted.Results[0])
			}
			if r := afterExhausted.Rules[0]; r.Analysis == nil || r.Analysis.Remaining != 0 || r.Analysis.Revoked || r.AnalysisPlan == "" {
				t.Fatalf("card lost exhausted status or re-approval offer: %+v", r)
			}
			assertAlert("post-exhaustion", domain.ScheduleChanged)
			op(domain.ScheduleChange{Action: "ack", RuleID: ruleID, ResultSeq: afterExhausted.Results[0].Seq, VersionID: afterExhausted.Results[0].Versions[0].ID})
			op(domain.ScheduleChange{Action: "dismiss", RuleID: ruleID, ResultSeq: afterExhausted.Results[0].Seq})
			if cur := read(); !cur.Results[0].Versions[0].Acknowledged || !cur.Results[0].Hidden || cur.Results[1].Analysis.Status != "completed" {
				t.Fatalf("ack/dismiss broke history: %+v", cur.Results)
			}

			// 5. Re-approve limit=2: real blocks (busy working turn T06 and plan_changed) stay distinguishable.
			op(domain.ScheduleChange{Action: "approve_analysis", RuleID: ruleID, Plan: read().Rules[0].AnalysisPlan, Limit: 2})
			if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: uuid.NewString(), SessionID: id, Mode: domain.InputModeSend, Text: "working turn"}); err != nil {
				t.Fatal(err)
			}
			advance("v4-busy", "COMMENTED")
			if _, err := agentCheck(ruleID); err != nil {
				t.Fatalf("busy owner agent check: %v", err)
			}
			if cur := read(); cur.Results[0].Analysis == nil || cur.Results[0].Analysis.Status != "blocked" || cur.Results[0].Analysis.Reason != "busy" || cur.Rules[0].Analysis.Remaining != 2 {
				t.Fatalf("expected T06 blocked/busy: %+v", cur.Results[0])
			}
			if err := drv.latestSession(id).completeLatestTurn(ctx, "Work done"); err != nil {
				t.Fatal(err)
			}
			nextModel := "gpt-5.5"
			if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, ModelID: &nextModel}); err != nil {
				t.Fatal(err)
			}
			advance("v5-profile", "COMMENTED")
			op(domain.ScheduleChange{Action: "check", RuleID: ruleID})
			if cur := read(); cur.Results[0].Analysis == nil || cur.Results[0].Analysis.Status != "blocked" || cur.Results[0].Analysis.Reason != "plan_changed" {
				t.Fatalf("expected blocked/plan_changed: %+v", cur.Results[0])
			}
			assertAlert("real block", "analysis_blocked")

			// 6. Explicit revoke: next version is ordinary free changed (no blocked/revoked noise) with re-approval intact.
			origModel := "gpt-5.4"
			if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, ModelID: &origModel}); err != nil {
				t.Fatal(err)
			}
			op(domain.ScheduleChange{Action: "revoke_analysis", RuleID: ruleID})
			advance("v6-revoked", "APPROVED")
			if _, err := agentCheck(ruleID); err != nil {
				t.Fatalf("revoked watch agent check: %v", err)
			}
			if cur := read(); cur.Results[0].Outcome != domain.ScheduleChanged || cur.Results[0].Analysis != nil || !cur.Rules[0].Analysis.Revoked || cur.Rules[0].AnalysisPlan == "" {
				t.Fatalf("post-revoke change: result=%+v rule=%+v", cur.Results[0], cur.Rules[0])
			}
			assertAlert("post-revoke", domain.ScheduleChanged)

			// 7. Unread failed analysis on exhausted 1/1 still outranks subsequent free changed until dismissed.
			op(domain.ScheduleChange{Action: "approve_analysis", RuleID: ruleID, Plan: read().Rules[0].AnalysisPlan, Limit: 1})
			advance("v7-fail", "COMMENTED")
			op(domain.ScheduleChange{Action: "check", RuleID: ruleID})
			waitUntil(t, 5*time.Second, "v7 delivered", func() bool {
				cur := read()
				return cur.Results[0].Analysis != nil && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
			})
			v7 := read().Results[0]
			failRaw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusFailed, ErrorCode: "pi_turn_failed"})
			if err := drv.latestSession(v7.TargetSessionID).sink.OnEvent(ctx, domain.NewStreamEvent{
				StreamID: "root", TurnID: v7.Analysis.TurnID, Kind: domain.StreamEventKindTurn, PayloadJSON: failRaw, CreatedAt: time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}
			advance("v8-after-fail", "APPROVED")
			op(domain.ScheduleChange{Action: "check", RuleID: ruleID})
			if cur := read(); cur.Results[0].Analysis != nil || cur.Problem == nil || cur.Problem.Seq != v7.Seq {
				t.Fatalf("v8 or problem mismatch: result=%+v problem=%+v", cur.Results[0], cur.Problem)
			}
			assertAlert("unread failure beats free changed", "analysis_failed")
			op(domain.ScheduleChange{Action: "dismiss", RuleID: ruleID, ResultSeq: v7.Seq})
			assertAlert("dismissing failure reveals free changed", domain.ScheduleChanged)

			// Without its configured profile, a protected watch must pause visibly.
			op(domain.ScheduleChange{Action: "approve_analysis", RuleID: ruleID, Plan: read().Rules[0].AnalysisPlan, Limit: 1})
			drv.identity.Store(new(string))
			advance("missing-profile", "COMMENTED")
			op(domain.ScheduleChange{Action: "check", RuleID: ruleID})
			if cur := read(); cur.Rules[0].State != domain.SchedulePaused || !cur.Rules[0].Analysis.Revoked ||
				cur.Rules[0].Analysis.Remaining != 1 || cur.Results[0].Analysis == nil || cur.Results[0].Analysis.Reason != "configuration" {
				t.Fatalf("unconfigured watch: %+v", cur.Rules[0])
			}
			assertAlert("missing profile", "analysis_blocked")
		})
	}
}
