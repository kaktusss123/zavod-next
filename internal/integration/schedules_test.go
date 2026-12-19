package integration_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func TestSessionSchedulesRestart(t *testing.T) {
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "node.sqlite")
	var eng *engine.Engine
	var st *store.Store
	open := func() {
		var err error
		st, err = store.Open(ctx, file)
		if err != nil {
			t.Fatal(err)
		}
		eng, err = engine.New(engine.Config{Store: st})
		if err != nil {
			t.Fatal(err)
		}
		if err = eng.Start(ctx); err != nil {
			t.Fatal(err)
		}
	}
	closeNode := func() {
		if err := eng.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
	open()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Manual", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	read := func() domain.SessionSchedules {
		t.Helper()
		state, err := eng.SessionSchedules(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	state := read()
	if state.Enabled || state.Seq != 0 {
		t.Fatal(state)
	}
	if _, err := eng.OwnSchedules(ctx, id, &domain.ScheduleChange{Action: "enable"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("self grant %v", err)
	}
	owner := func(action string) {
		t.Helper()
		state := read()
		body, err := json.Marshal(map[string]any{"operation": "change_schedule", "sessionId": id, "body": domain.ScheduleChange{Action: action, ExpectedSeq: state.Seq}})
		if err != nil {
			t.Fatal(err)
		}
		req := domain.IntakeSubmission{Address: domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: uuid.NewString()}, Request: body}
		first, err := eng.AcceptCommand(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		replay, err := eng.AcceptCommand(ctx, req)
		if err != nil || !replay.Replayed || replay.Seq != first.Seq {
			t.Fatalf("replay %+v %v", replay, err)
		}
	}
	owner("enable")
	change := func(action, rule string, spec *domain.ScheduleSpec) domain.SessionSchedules {
		t.Helper()
		current := read()
		out, err := eng.OwnSchedules(ctx, id, &domain.ScheduleChange{Action: action, ExpectedSeq: current.Seq, RuleID: rule, Spec: spec})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	daily := domain.ScheduleSpec{Reason: "private-reason", Zone: "Asia/Tokyo", Daily: true, At: time.Now().UTC().Add(15 * time.Hour).Format("15:04")}
	state = change("create", "", &daily)
	rid := state.Rules[0].ID
	change("pause", rid, nil)
	daily.At = time.Now().UTC().Add(16 * time.Hour).Format("15:04")
	edited := change("edit", rid, &daily)
	if edited.Rules[0].State != "paused" {
		t.Fatal(edited)
	}
	change("resume", rid, nil)
	if _, err := eng.OwnSchedules(ctx, id, &domain.ScheduleChange{Action: "cancel", RuleID: rid, ExpectedSeq: edited.Seq}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale cancel %v", err)
	}
	once := domain.ScheduleSpec{Reason: "once", Zone: "UTC", At: time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04")}
	state = change("create", "", &once)
	change("cancel", state.Rules[0].ID, nil)
	change("create", "", &once)
	owner("disable")
	closeNode()
	// Model a stopped server missing several days without waiting on wall time.
	raw, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec("UPDATE session_schedules SET due_at=? WHERE state='active'", time.Now().Add(-96*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if err = raw.Close(); err != nil {
		t.Fatal(err)
	}
	open()
	if r, _, err := st.NextSchedule(ctx, "timer", nil); err != nil || r != nil {
		t.Fatalf("disabled: %+v %v", r, err)
	}
	if _, err := eng.OwnSchedules(ctx, id, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("revoked %v", err)
	}
	owner("enable")
	deadline := time.Now().Add(5 * time.Second)
	for state = read(); len(state.Results) < 2 && time.Now().Before(deadline); state = read() {
		time.Sleep(10 * time.Millisecond)
	}
	if len(state.Results) != 2 || len(state.Rules) != 3 || state.Results[0].RuleID == state.Results[1].RuleID {
		t.Fatalf("recovery %+v", state)
	}
	r, _, err := st.NextSchedule(ctx, "timer", nil)
	if err != nil || r == nil || r.ID != rid || !r.NextAt.After(time.Now()) {
		t.Fatalf("next %+v %v", r, err)
	}
	summary, err := st.GetShellSession(ctx, state.NodeID, id)
	if err != nil || summary.ScheduleAlert != "reminder" || summary.ScheduleSeq == nil || *summary.ScheduleSeq != state.Seq {
		t.Fatalf("signal %+v %v", summary, err)
	}
	snap, err := st.ListShellSnapshot(ctx)
	data, _ := json.Marshal(snap)
	if err != nil || strings.Contains(string(data), "private-reason") {
		t.Fatalf("snapshot %s %v", data, err)
	}
	closeNode()
	open()
	defer closeNode()
	if len(read().Results) != 2 {
		t.Fatal("duplicate after restart")
	}
}
