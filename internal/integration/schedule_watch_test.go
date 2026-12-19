package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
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
