package store

import (
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func scheduleInputReq(state domain.SessionSchedules, target string) *domain.BeginDirectInputReq {
	key := "input-" + target
	return &domain.BeginDirectInputReq{
		SessionID: target, AttemptID: "attempt-" + target, TurnID: "turn-" + target,
		Mode: domain.InputModeSend, CommandID: key, BodyHash: "hash", Text: "Test",
		Origin: domain.MessageOriginSchedule,
		Intake: &domain.IntakeIdentity{
			Address:     domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: key},
			Operation:   domain.IntakeInput,
			Fingerprint: "hash",
		},
	}
}

func writeScheduleUpdate(t *testing.T, s *Store, id string, change domain.ScheduleUpdate) int64 {
	t.Helper()
	events, err := s.UpdateSchedule(t.Context(), id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) { return change, nil })
	if err != nil {
		t.Fatal(err)
	}
	return events[0].Seq
}

func reviewTurn(req *domain.BeginDirectInputReq) domain.ScheduleUpdate {
	rule := &domain.Schedule{ID: "watch", State: domain.ScheduleActive, Spec: domain.ScheduleSpec{ReviewURL: "https://github.com/acme/app/pull/1"},
		Watch: &domain.ScheduleWatch{InitialHead: "A", Head: "B"}, Work: &domain.ScheduleWork{}}
	res := &domain.ScheduleResult{RuleID: rule.ID, Outcome: domain.ScheduleChanged, Head: "B",
		Execution: &domain.ScheduleExecution{Status: "preparing", AttemptID: req.AttemptID, TurnID: req.TurnID}}
	return domain.ScheduleUpdate{Enabled: true, Rule: rule, Result: res, Input: req}
}

func TestScheduleObservationSharesInputTransaction(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "pi", Title: "Review"})
	if err != nil {
		t.Fatal(err)
	}
	id := c.Session.ID
	writeScheduleUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true})
	before, err := s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	key := func(command string, operation domain.IntakeOperation) *domain.IntakeIdentity {
		return &domain.IntakeIdentity{
			Address:   domain.IntakeAddress{NodeID: before.NodeID, NodeEpoch: before.NodeEpoch, CommandID: command},
			Operation: operation, Fingerprint: "hash",
		}
	}
	check := key("check", domain.IntakeSchedule)
	input := key("input", domain.IntakeInput)
	save := func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		return reviewTurn(&domain.BeginDirectInputReq{CommandID: "input", BodyHash: "hash", SessionID: id, TurnID: "turn", AttemptID: "attempt",
			Mode: domain.InputModeSend, Origin: domain.MessageOriginSchedule, Text: "New review", Intake: input}), nil
	}

	// A reserved result without a matching input would be an orphan on restart.
	_, err = s.UpdateSchedule(ctx, id, check, func(view domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		u, err := save(view)
		u.Input = nil
		return u, err
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("missing input: %v", err)
	}

	// A refused input must roll back the watch position and the outer check receipt.
	input.Address.NodeEpoch = "stale"
	if _, err = s.UpdateSchedule(ctx, id, check, save); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale epoch: %v", err)
	}
	if view, err := s.SessionSchedules(ctx, id); err != nil || view.Seq != before.Seq || len(view.Results) != 0 || len(view.Rules) != 0 {
		t.Fatalf("partially committed observation: %+v, %v", view, err)
	}
	input.Address.NodeEpoch = before.NodeEpoch
	events, err := s.UpdateSchedule(ctx, id, check, save)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[1].Seq != events[0].Seq+1 ||
		events[0].Kind != domain.StreamEventKindSession || events[1].Kind != domain.StreamEventKindMessage ||
		events[0].SessionID != id || events[1].SessionID != id {
		t.Fatalf("missing or unordered events: %+v", events)
	}
	view, err := s.SessionSchedules(ctx, id)
	if err != nil || len(view.Results) != 1 || view.Results[0].Execution == nil || view.Results[0].Execution.Status != string(domain.DeliveryStateDispatching) {
		t.Fatalf("first visible outcome: %+v, %v", view, err)
	}
	if _, _, err = s.GetIntakeReceipt(ctx, check.Address); err != nil {
		t.Fatal(err)
	}
	pending, err := s.PendingIntakeWork(ctx)
	if err != nil || len(pending) != 1 || pending[0].Address != input.Address || pending[0].AttemptID != "attempt" || pending[0].ResultID != "" || pending[0].WritePossible || !pending[0].TargetCurrent {
		t.Fatalf("unexpected input recovery: %+v, %v", pending, err)
	}
}

func TestScheduleProblemOutranksNewerUpdateUntilDismissed(t *testing.T) {
	for _, state := range []domain.DeliveryState{domain.DeliveryStateUncertain, domain.DeliveryStateDelivered} {
		t.Run(string(state), func(t *testing.T) {
			ctx := t.Context()
			s := openTestStore(t)
			c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "pi", Title: "Repository changes"})
			if err != nil {
				t.Fatal(err)
			}
			id := c.Session.ID
			writeScheduleUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true})
			events, err := s.UpdateSchedule(ctx, id, nil, func(v domain.SessionSchedules) (domain.ScheduleUpdate, error) {
				req := scheduleInputReq(v, id)
				req.AttemptID = "attempt"
				req.TurnID = "turn"
				return reviewTurn(req), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			dismiss := func() error {
				_, err := s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
					return domain.ScheduleUpdate{Enabled: true, Mark: &domain.ScheduleChange{Action: "dismiss", RuleID: "watch", ResultSeq: events[0].Seq}}, nil
				})
				return err
			}
			if err := dismiss(); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("dismissed a pending turn: %v", err)
			}
			if _, err = s.FinishDelivery(ctx, "attempt", state, ""); err != nil {
				t.Fatal(err)
			}
			want := "work_uncertain"
			if state == domain.DeliveryStateDelivered {
				if err := dismiss(); !errors.Is(err, domain.ErrConflict) {
					t.Fatalf("dismissed a running turn: %v", err)
				}
				want = "work_failed"
				if _, err = s.AppendEvents(ctx, id, []domain.NewStreamEvent{{Kind: domain.StreamEventKindTurn, TurnID: "turn", PayloadJSON: []byte(`{"kind":"turn","status":"failed"}`)}}); err != nil {
					t.Fatal(err)
				}
			}
			check := func(want string) {
				t.Helper()
				summary, err := s.GetShellSession(ctx, "", id)
				if err != nil || summary.ScheduleAlert != want {
					t.Fatalf("alert = %q, err = %v, want %q", summary.ScheduleAlert, err, want)
				}
			}
			check(want)
			if _, err = s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
				return domain.ScheduleUpdate{Enabled: true,
					Rule:   &domain.Schedule{ID: "two", State: domain.ScheduleActive, Watch: &domain.ScheduleWatch{Head: "C"}},
					Result: &domain.ScheduleResult{RuleID: "two", Outcome: domain.ScheduleChanged}}, nil
			}); err != nil {
				t.Fatal(err)
			}
			check(want)
			if err := dismiss(); err != nil {
				t.Fatal(err)
			}
			check(domain.ScheduleChanged)
		})
	}
}

func TestRestoreEpochPausesWorkAndWakesWatches(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Title: "Owner", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	id := c.Session.ID
	const url = "https://github.com/acme/app/pull/42"
	future := time.Now().UTC().Add(time.Hour)
	workRule := &domain.Schedule{
		ID: "work", State: domain.ScheduleActive, NextAt: &future,
		Spec: domain.ScheduleSpec{Daily: true, At: "09:00", Zone: "UTC", Reason: "Daily work"},
		Work: &domain.ScheduleWork{Scope: "scope-1"},
	}
	watchRule := &domain.Schedule{
		ID: "watch", State: domain.ScheduleActive, NextAt: &future, PollAt: future,
		Spec:  domain.ScheduleSpec{ReviewURL: url, At: future.Format("2006-01-02T15:04"), Zone: "UTC", Reason: "Watch"},
		Watch: &domain.ScheduleWatch{InitialHead: "A", Head: "A"},
	}
	writeScheduleUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: workRule})
	writeScheduleUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: watchRule})

	if _, err := s.writer.ExecContext(ctx, "UPDATE node_meta SET node_epoch=?", "restored-epoch-2"); err != nil {
		t.Fatal(err)
	}
	reopened, err := s.SessionSchedules(ctx, id)
	if err != nil || reopened.Enabled {
		t.Fatalf("reopened after new epoch must be disabled: %+v, err=%v", reopened, err)
	}
	writeScheduleUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true})
	view, err := s.SessionSchedules(ctx, id)
	if err != nil || !view.Enabled {
		t.Fatalf("after enable: enabled=%v, err=%v", view.Enabled, err)
	}
	work, ok := view.Rule("work")
	if !ok || work.State != domain.SchedulePaused {
		t.Fatalf("expected paused work rule after epoch change, got %+v (ok=%v)", work, ok)
	}
	watch, ok := view.Rule("watch")
	if !ok || watch.State != domain.ScheduleActive || !watch.PollAt.Equal(time.Unix(0, 0).UTC()) {
		t.Fatalf("expected active woken watch after enable, got %+v (ok=%v)", watch, ok)
	}
}
