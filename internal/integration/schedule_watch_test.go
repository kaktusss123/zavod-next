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
)

func newGuardedScheduleDriver() *scriptedDriver {
	drv := newScriptedDriver("pi")
	// Exercise both the source recheck and the final consent check at write time.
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
	return drv
}

type gatedFreshSendDriver struct {
	*scriptedDriver
	mu          sync.Mutex
	holdNext    bool
	uncertain   bool
	beforeWrite chan struct{}
	release     chan struct{}
}

func newGatedFreshSendDriver() *gatedFreshSendDriver {
	d := &gatedFreshSendDriver{scriptedDriver: newScriptedDriver("pi")}
	d.onSend = func(s *scriptedSession, ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
		d.mu.Lock()
		hold := d.holdNext
		if hold {
			d.holdNext = false
		}
		unc := d.uncertain
		if unc {
			d.uncertain = false
		}
		bw, rel := d.beforeWrite, d.release
		d.mu.Unlock()
		if hold {
			select {
			case <-bw:
			default:
				close(bw)
			}
			select {
			case <-rel:
			case <-ctx.Done():
				return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: ctx.Err()}
			}
		}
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
		if unc {
			return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain}
		}
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}
	return d
}

func (d *gatedFreshSendDriver) armHold() (beforeWrite, release chan struct{}) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.holdNext = true
	d.beforeWrite = make(chan struct{})
	d.release = make(chan struct{})
	return d.beforeWrite, d.release
}

func (d *gatedFreshSendDriver) armUncertain() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.uncertain = true
}

func acceptScheduleChangeErr(ctx context.Context, eng *engine.Engine, sessionID string, c domain.ScheduleChange) error {
	state, err := eng.SessionSchedules(ctx, sessionID)
	if err != nil {
		return err
	}
	if c.ExpectedSeq == 0 {
		c.ExpectedSeq = state.Seq
	}
	body, err := json.Marshal(map[string]any{"operation": "change_schedule", "sessionId": sessionID, "body": c})
	if err != nil {
		return err
	}
	_, err = eng.AcceptCommand(ctx, domain.IntakeSubmission{
		Address: domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: uuid.NewString()},
		Request: body,
	})
	return err
}

type reviewWatchProbe struct {
	*forge.Client
	reads atomic.Int32
}

func (p *reviewWatchProbe) ReviewSnapshot(_ context.Context, target string) (domain.SourceSnapshot, error) {
	if target == "https://github.com/acme/app/pull/1" {
		p.reads.Add(1)
		return domain.SourceSnapshot{Head: "A", Published: []string{"old-1"}}, nil
	}
	if target == "https://github.com/acme/app/pull/2" {
		p.reads.Add(1)
		return domain.SourceSnapshot{Head: "B", Published: []string{"old-2"}}, nil
	}
	switch p.reads.Add(1) {
	case 1:
		return domain.SourceSnapshot{Head: "A", Published: []string{"old"}}, nil
	case 2, 3:
		return domain.SourceSnapshot{Head: "B", Published: []string{"old", "r1"}, Versions: []domain.ScheduleVersion{{ID: "r1", State: "COMMENTED"}}}, nil
	case 4:
		return domain.SourceSnapshot{}, domain.ErrNotFound
	default:
		return domain.SourceSnapshot{Head: "C", Published: []string{"old", "r1", "r2"}, Versions: []domain.ScheduleVersion{{ID: "r1"}, {ID: "r2", State: "APPROVED"}}}, nil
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
	for _, tc := range []struct {
		id   string
		num  int
		head string
		seen string
	}{
		{"A", 1, "A", "old-1"},
		{"B", 2, "B", "old-2"},
	} {
		url := "https://github.com/acme/app/pull/" + string(rune('0'+tc.num))
		if _, _, err := st.SetSessionChangeRequestLink(ctx, id, domain.ChangeRequest{
			Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "acme/app", Number: tc.num, URL: url,
		}, true); err != nil {
			t.Fatal(err)
		}
		_, err = st.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
			return domain.ScheduleUpdate{Enabled: true, Rule: &domain.Schedule{
				ID: tc.id, SessionID: id, State: domain.ScheduleActive,
				Spec:  domain.ScheduleSpec{Reason: tc.id, ReviewURL: url},
				Watch: &domain.ScheduleWatch{InitialHead: tc.head, Head: tc.head, Seen: []string{tc.seen}},
			}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	client, err := forge.NewClient(t.TempDir(), forge.WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
	if err != nil {
		t.Fatal(err)
	}
	p := &reviewWatchProbe{Client: client}
	eng, err := engine.New(engine.Config{Store: st, Forge: p})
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
	client, err := forge.NewClient(t.TempDir(), forge.WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
	if err != nil {
		t.Fatal(err)
	}
	p := &reviewWatchProbe{Client: client}
	eng, err := engine.New(engine.Config{Store: st, Forge: p})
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
	if _, _, err := st.SetSessionChangeRequestLink(ctx, id, domain.ChangeRequest{
		Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "acme/app", Number: 42, URL: reviewURL,
	}, true); err != nil {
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
	spec := domain.ScheduleSpec{Reason: "version", ReviewURL: "https://github.com/acme/app/pull/999", Zone: "UTC", At: time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04")}
	if _, err = eng.OwnSchedules(ctx, id, &domain.ScheduleChange{Action: "watch", Spec: &spec, ExpectedSeq: read().Seq}); !errors.Is(err, domain.ErrForbidden) || p.reads.Load() != 0 {
		t.Fatalf("foreign review: %v", err)
	}
	spec.ReviewURL = reviewURL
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
	if r.Work != nil || r.Continuation != "" || first.Results[0].Execution != nil {
		t.Fatalf("notification scheduled a turn: %+v", first)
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
	mark := domain.ScheduleChange{Action: "ack", RuleID: r.ID, ResultSeq: first.Results[0].Seq, VersionID: "r1", ExpectedSeq: now.Seq}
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

func (m *mutableWatchSources) CheckReview(ctx context.Context, target string) (string, bool, error) {
	snap, err := m.ReviewSnapshot(ctx, target)
	return snap.Head, len(snap.Versions) > 0, err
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

func TestScheduleWatchDismissRequiresOutcome(t *testing.T) {
	for _, outcome := range []string{"failed", "uncertain"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := t.Context()
			st, eng, drv, source, id := newReviewChat(t)
			gate := newGatedFreshSendDriver()
			drv.onSend = gate.onSend
			if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
				SessionID: id, CommandID: uuid.NewString(), Text: "Explain the review", Mode: domain.InputModeSend,
			}); err != nil {
				t.Fatal(err)
			}
			read := func() domain.SessionSchedules {
				t.Helper()
				v, err := eng.SessionSchedules(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			change := func(c domain.ScheduleChange) {
				t.Helper()
				if err := acceptScheduleChangeErr(ctx, eng, id, c); err != nil {
					t.Fatal(err)
				}
			}
			state, err := eng.OwnSchedules(ctx, id, &domain.ScheduleChange{
				Action: "run_agent", ExpectedSeq: read().Seq, Spec: &domain.ScheduleSpec{ReviewURL: reviewURL},
			})
			if err != nil {
				t.Fatal(err)
			}
			rule := state.Rules[0]
			if err := drv.latestSession(id).completeLatestTurn(ctx, "Ready"); err != nil {
				t.Fatal(err)
			}
			if outcome == "uncertain" {
				gate.armUncertain()
			}
			held, release := gate.armHold()
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			source.set(domain.SourceSnapshot{Head: "a", Published: []string{"review"}, Versions: []domain.ScheduleVersion{{ID: "review", State: "COMMENTED"}}}, nil)
			change(domain.ScheduleChange{Action: "check", RuleID: rule.ID})
			select {
			case <-held:
			case <-time.After(5 * time.Second):
				t.Fatal("delivery did not reach the write gate")
			}
			if outcome == "failed" {
				resume()
				waitUntil(t, 5*time.Second, "driver accepted the command", func() bool {
					return read().Results[0].Execution.Status == "delivered"
				})
			}
			page := read()
			result := page.Results[0]
			if s, err := st.GetSession(ctx, id); err != nil || s.SnoozeIndefinite {
				t.Fatalf("observation should wake the owner: %v", err)
			}
			if row, err := st.GetShellSession(ctx, "", id); err != nil || row.ScheduleAlert != "work"+"_running" {
				t.Fatalf("expected running alert, got %q, %v", row.ScheduleAlert, err)
			}
			dismiss := domain.ScheduleChange{Action: "dismiss", RuleID: rule.ID, ResultSeq: result.Seq, ExpectedSeq: page.Seq}
			if err := acceptScheduleChangeErr(ctx, eng, id, dismiss); !errors.Is(err, domain.ErrConflict) {
				t.Errorf("dismiss during %s: %v, want conflict", result.Execution.Status, err)
			}
			if p := read(); p.Seq != page.Seq || p.Results[0].Hidden {
				t.Errorf("early dismiss changed the pending result at seq %d", page.Seq)
			}
			if outcome == "uncertain" {
				resume()
			} else {
				payload, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusFailed, ErrorCode: "turn_failed"})
				if err := drv.latestSession(id).sink.OnEvent(ctx, domain.NewStreamEvent{
					StreamID: "root", TurnID: result.Execution.TurnID, Kind: domain.StreamEventKindTurn, PayloadJSON: payload,
				}); err != nil {
					t.Fatal(err)
				}
			}
			waitUntil(t, 5*time.Second, outcome, func() bool { return read().Results[0].Execution.Status == outcome })
			if err := acceptScheduleChangeErr(ctx, eng, id, dismiss); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("stale dismiss after outcome: %v", err)
			}
			if p := read(); p.Problem == nil || p.Problem.Seq != result.Seq || p.Problem.Execution == nil || p.Problem.Execution.Status != outcome || p.Results[0].Hidden {
				t.Fatalf("missing %s signal for result %d: %+v", outcome, result.Seq, p.Problem)
			}
			if row, err := st.GetShellSession(ctx, "", id); err != nil || row.ScheduleAlert != "work"+"_"+outcome {
				t.Fatalf("owner alert: %q, %v", row.ScheduleAlert, err)
			}
			dismiss.ExpectedSeq = read().Seq
			change(dismiss)
			if p := read(); p.Problem != nil || !p.Results[0].Hidden || p.Results[0].Execution.Status != outcome {
				t.Fatalf("dismiss changed history or kept problem: %+v", p)
			}
			if row, err := st.GetShellSession(ctx, "", id); err != nil || row.ScheduleAlert != "" {
				t.Fatalf("owner alert after dismiss: %q, %v", row.ScheduleAlert, err)
			}
		})
	}
}
