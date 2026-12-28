package store

import (
	"encoding/json"
	"errors"
	"strings"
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
	for _, tc := range []struct {
		state          domain.DeliveryState
		terminal, want string
	}{
		{domain.DeliveryStateUncertain, "", "work_uncertain"},
		{domain.DeliveryStateNotSent, "", "work_blocked"},
		{"", "session_changed", "work_blocked"},
		{domain.DeliveryStateDelivered, "failed", "work_failed"},
		{domain.DeliveryStateDelivered, "interrupted", "work_interrupted"},
	} {
		t.Run(tc.want, func(t *testing.T) {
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
				update := reviewTurn(req)
				if tc.state == "" {
					update.Input = nil
					update.Result.Execution = &domain.ScheduleExecution{Status: "blocked", Reason: tc.terminal}
				}
				return update, nil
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
			if tc.state != "" {
				if err := dismiss(); !errors.Is(err, domain.ErrConflict) {
					t.Fatalf("dismissed a pending turn: %v", err)
				}
				if _, err = s.FinishDelivery(ctx, "attempt", tc.state, ""); err != nil {
					t.Fatal(err)
				}
			}
			if tc.state != "" && tc.terminal != "" {
				if err := dismiss(); !errors.Is(err, domain.ErrConflict) {
					t.Fatalf("dismissed a running turn: %v", err)
				}
				if _, err = s.AppendEvents(ctx, id, []domain.NewStreamEvent{{
					Kind: domain.StreamEventKindTurn, TurnID: "turn",
					PayloadJSON: []byte(`{"kind":"turn","status":"` + tc.terminal + `"}`),
				}}); err != nil {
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
			check(tc.want)
			if _, err = s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
				return domain.ScheduleUpdate{Enabled: true,
					Rule:   &domain.Schedule{ID: "two", State: domain.ScheduleActive, Watch: &domain.ScheduleWatch{Head: "C"}},
					Result: &domain.ScheduleResult{RuleID: "two", Outcome: domain.ScheduleChanged}}, nil
			}); err != nil {
				t.Fatal(err)
			}
			check(tc.want)
			if page, err := s.SessionSchedules(ctx, id); err != nil || page.Problem == nil || page.Problem.Seq != events[0].Seq {
				t.Fatalf("missing original problem: %+v, %v", page.Problem, err)
			}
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

func TestScheduleResultsAndFailedRunsSurviveHistoryCompaction(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "pi", Title: "Compacted schedules"})
	if err != nil {
		t.Fatal(err)
	}
	id := c.Session.ID
	writeScheduleUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true})

	// 1. Plain watch notification (no execution).
	plainSeq := writeScheduleUpdate(t, s, id, domain.ScheduleUpdate{
		Enabled: true,
		Rule: &domain.Schedule{
			ID: "watch-plain", State: domain.ScheduleActive,
			Spec:  domain.ScheduleSpec{ReviewURL: "https://github.com/acme/app/pull/10", Reason: "Watch plain"},
			Watch: &domain.ScheduleWatch{InitialHead: "A", Head: "B"},
		},
		Result: &domain.ScheduleResult{RuleID: "watch-plain", Outcome: domain.ScheduleChanged, Reason: "Plain update", Head: "B"},
	})

	// 2. Completed run_agent execution.
	startRun := func(ruleID, attemptID, turnID, reason string) int64 {
		t.Helper()
		events, err := s.UpdateSchedule(ctx, id, nil, func(v domain.SessionSchedules) (domain.ScheduleUpdate, error) {
			req := scheduleInputReq(v, id)
			req.CommandID = "cmd-" + attemptID
			req.Intake.Address.CommandID = req.CommandID
			req.AttemptID = attemptID
			req.TurnID = turnID
			rule := &domain.Schedule{
				ID: ruleID, State: domain.ScheduleActive,
				Spec:  domain.ScheduleSpec{ReviewURL: "https://github.com/acme/app/pull/11", Reason: reason},
				Watch: &domain.ScheduleWatch{InitialHead: "A", Head: "B"},
				Work:  &domain.ScheduleWork{},
			}
			res := &domain.ScheduleResult{
				RuleID: ruleID, Outcome: domain.ScheduleChanged, Reason: reason, Head: "B",
				Execution: &domain.ScheduleExecution{Status: "preparing", AttemptID: attemptID, TurnID: turnID},
			}
			return domain.ScheduleUpdate{Enabled: true, Rule: rule, Result: res, Input: req}, nil
		})
		if err != nil {
			t.Fatalf("startRun(%s): %v", ruleID, err)
		}
		return events[0].Seq
	}

	okSeq := startRun("watch-ok", "attempt-ok", "turn-ok", "Completed run")
	if _, err := s.FinishDelivery(ctx, "attempt-ok", domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{{
		Kind: domain.StreamEventKindTurn, TurnID: "turn-ok",
		PayloadJSON: []byte(`{"kind":"turn","status":"completed"}`),
	}}); err != nil {
		t.Fatal(err)
	}

	// 3. Unread failed run_agent execution.
	failSeq := startRun("watch-fail", "attempt-fail", "turn-fail", "Failed run")
	if _, err := s.FinishDelivery(ctx, "attempt-fail", domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{{
		Kind: domain.StreamEventKindTurn, TurnID: "turn-fail",
		PayloadJSON: []byte(`{"kind":"turn","status":"failed","errorCode":"turn_failed"}`),
	}}); err != nil {
		t.Fatal(err)
	}

	// A later explicit stop on the same watch must preserve its older failure.
	stopSeq := startRun("watch-fail", "attempt-stop", "turn-stop", "Stopped run")
	if _, err := s.FinishDelivery(ctx, "attempt-stop", domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{{
		Kind: domain.StreamEventKindTurn, TurnID: "turn-stop",
		PayloadJSON: []byte(`{"kind":"turn","status":"interrupted","errorCode":"stopped"}`),
	}}); err != nil {
		t.Fatal(err)
	}
	if page, err := s.SessionSchedules(ctx, id); err != nil || page.Problem == nil || page.Problem.Seq != failSeq {
		t.Fatalf("stop shadowed another failure: %+v, %v", page.Problem, err)
	}

	// 4. Unread interrupted run_agent execution (e.g. crash recovery).
	intSeq := startRun("watch-int", "attempt-int", "turn-int", "Interrupted run")
	if _, err := s.FinishDelivery(ctx, "attempt-int", domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{{
		Kind: domain.StreamEventKindTurn, TurnID: "turn-int",
		PayloadJSON: []byte(`{"kind":"turn","status":"interrupted","errorCode":"process_restarted"}`),
	}}); err != nil {
		t.Fatal(err)
	}

	// 5. Unread uncertain delivery execution.
	uncSeq := startRun("watch-unc", "attempt-unc", "turn-unc", "Uncertain run")
	if _, err := s.FinishDelivery(ctx, "attempt-unc", domain.DeliveryStateUncertain, "transport_lost"); err != nil {
		t.Fatal(err)
	}

	// Push enough raw payload bytes (> 64 KiB) so CompactSessionHistory seals
	// and prunes raw stream_events on this active (unarchived) session.
	padding, err := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant",
		Text: strings.Repeat("x", 80<<10),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{{
		Kind: domain.StreamEventKindMessage, TurnID: "turn-ok", PayloadJSON: padding,
	}}); err != nil {
		t.Fatal(err)
	}

	chunks, err := s.CompactSessionHistory(ctx, id)
	if err != nil {
		t.Fatalf("CompactSessionHistory: %v", err)
	}
	if chunks == 0 {
		t.Fatalf("expected history compaction to write chunks, got %d", chunks)
	}

	var rawEventsCount, compactedThrough, scheduleResultsCount int64
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM stream_events WHERE session_id = ?`, id).Scan(&rawEventsCount); err != nil {
		t.Fatal(err)
	}
	if err := s.readers.QueryRowContext(ctx, `SELECT compacted_through_seq FROM sessions WHERE id = ?`, id).Scan(&compactedThrough); err != nil {
		t.Fatal(err)
	}
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_schedule_results WHERE session_id = ?`, id).Scan(&scheduleResultsCount); err != nil {
		t.Fatal(err)
	}
	if rawEventsCount != 0 || compactedThrough == 0 {
		t.Fatalf("compaction did not prune stream_events: rawEventsCount=%d compactedThrough=%d", rawEventsCount, compactedThrough)
	}
	if scheduleResultsCount != 6 {
		t.Fatalf("session_schedule_results count after compaction = %d, want 6 (plain=%d ok=%d fail=%d stop=%d int=%d unc=%d)",
			scheduleResultsCount, plainSeq, okSeq, failSeq, stopSeq, intSeq, uncSeq)
	}

	// Verify shell summary, shell snapshot, schedule page, and single result reads
	// all surface exact projected execution statuses after stream_events are gone.
	checkAlert := func(want string) {
		t.Helper()
		summary, err := s.GetShellSession(ctx, "", id)
		if err != nil {
			t.Fatalf("GetShellSession: %v", err)
		}
		if summary.ScheduleAlert != want {
			t.Fatalf("GetShellSession ScheduleAlert = %q, want %q", summary.ScheduleAlert, want)
		}
		snap, err := s.ListShellSnapshot(ctx)
		if err != nil {
			t.Fatalf("ListShellSnapshot: %v", err)
		}
		var found bool
		for _, item := range snap.Items {
			if item.ID == id {
				found = true
				if item.ScheduleAlert != want {
					t.Fatalf("ListShellSnapshot ScheduleAlert = %q, want %q", item.ScheduleAlert, want)
				}
			}
		}
		if !found {
			t.Fatalf("session %q missing from shell snapshot", id)
		}
	}

	// Latest unread problem is watch-unc (uncertain delivery).
	checkAlert("work_uncertain")
	page, err := s.SchedulePage(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Results) != 6 {
		t.Fatalf("SchedulePage results = %d, want 6", len(page.Results))
	}
	if result := page.Results[2]; result.Seq != stopSeq || !result.Hidden || result.Execution.Reason != "stopped" {
		t.Fatalf("stop missing in history: %+v", result)
	}
	if page.Problem == nil || page.Problem.Seq != uncSeq || page.Problem.Execution == nil || page.Problem.Execution.Status != "uncertain" {
		t.Fatalf("SchedulePage Problem = %+v, want uncertain seq=%d", page.Problem, uncSeq)
	}

	resOK, err := s.ScheduleResult(ctx, id, "watch-ok", okSeq)
	if err != nil || resOK.Execution == nil || resOK.Execution.Status != "completed" {
		t.Fatalf("ScheduleResult(watch-ok) = %+v, err=%v, want status=completed", resOK, err)
	}
	resFail, err := s.ScheduleResult(ctx, id, "watch-fail", failSeq)
	if err != nil || resFail.Execution == nil || resFail.Execution.Status != "failed" || resFail.Execution.Reason != "turn_failed" {
		t.Fatalf("ScheduleResult(watch-fail) = %+v, err=%v, want status=failed reason=turn_failed", resFail, err)
	}
	resInt, err := s.ScheduleResult(ctx, id, "watch-int", intSeq)
	if err != nil || resInt.Execution == nil || resInt.Execution.Status != "interrupted" || resInt.Execution.Reason != "process_restarted" {
		t.Fatalf("ScheduleResult(watch-int) = %+v, err=%v, want status=interrupted reason=process_restarted", resInt, err)
	}

	dismiss := func(ruleID string, seq int64) {
		t.Helper()
		writeScheduleUpdate(t, s, id, domain.ScheduleUpdate{
			Enabled: true,
			Mark:    &domain.ScheduleChange{Action: "dismiss", RuleID: ruleID, ResultSeq: seq},
		})
	}

	// Dismissing uncertain reveals interrupted, dismissing interrupted reveals failed,
	// dismissing failed reveals completed, dismissing completed reveals plain watch signal.
	dismiss("watch-unc", uncSeq)
	checkAlert("work_failed")
	page, err = s.SchedulePage(ctx, id, 0)
	if err != nil || page.Problem == nil || page.Problem.Seq != intSeq || page.Problem.Execution.Status != "interrupted" {
		t.Fatalf("after dismissing uncertain: Problem=%+v err=%v, want interrupted seq=%d", page.Problem, err, intSeq)
	}

	dismiss("watch-int", intSeq)
	checkAlert("work_failed")
	page, err = s.SchedulePage(ctx, id, 0)
	if err != nil || page.Problem == nil || page.Problem.Seq != failSeq || page.Problem.Execution.Status != "failed" || page.Problem.Execution.Reason != "turn_failed" {
		t.Fatalf("after dismissing interrupted: Problem=%+v err=%v, want failed seq=%d", page.Problem, err, failSeq)
	}

	dismiss("watch-fail", failSeq)
	checkAlert("work_completed")
	dismiss("watch-ok", okSeq)
	checkAlert(domain.ScheduleChanged)

	// Deleting the session must still cascade and remove session_schedule_results.
	if _, err := s.DeleteSession(ctx, id); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_schedule_results WHERE session_id = ?`, id).Scan(&scheduleResultsCount); err != nil {
		t.Fatal(err)
	}
	if scheduleResultsCount != 0 {
		t.Fatalf("session_schedule_results after DeleteSession = %d, want 0", scheduleResultsCount)
	}
}

func TestScheduleOutcomePrecedesReceipt(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Quick response"})
	if err != nil {
		t.Fatal(err)
	}
	id := c.Session.ID
	writeScheduleUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true})
	view, err := s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	req := scheduleInputReq(view, id)
	writeScheduleUpdate(t, s, id, reviewTurn(req))
	if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{{
		Kind: domain.StreamEventKindTurn, TurnID: req.TurnID,
		PayloadJSON: []byte(`{"kind":"turn","status":"completed","outcomeConfidence":"confirmed"}`),
	}}); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"dispatching", "delivered"} {
		if state == "delivered" {
			if _, err := s.FinishDelivery(ctx, req.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
				t.Fatal(err)
			}
		}
		page, err := s.SessionSchedules(ctx, id)
		if err != nil || len(page.Results) != 1 {
			t.Fatalf("schedule results: %+v, %v", page, err)
		}
		if run := page.Results[0].Execution; run.Status != "completed" || run.DeliveryState != state {
			t.Fatalf("expected known outcome with %s receipt, got %+v", state, run)
		}
	}
}

func TestScheduleLateOutcomePreservesDeliveryAndDismissal(t *testing.T) {
	for _, name := range []string{"visible", "dismissed"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			s := openTestStore(t)
			c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Late response"})
			if err != nil {
				t.Fatal(err)
			}
			id := c.Session.ID
			writeScheduleUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true})
			view, err := s.SessionSchedules(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			req := scheduleInputReq(view, id)
			seq := writeScheduleUpdate(t, s, id, reviewTurn(req))
			if _, err := s.FinishDelivery(ctx, req.AttemptID, domain.DeliveryStateUncertain, "transport_lost"); err != nil {
				t.Fatal(err)
			}
			emit := func(turn, raw string) {
				t.Helper()
				if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{{
					Kind: domain.StreamEventKindTurn, TurnID: turn, PayloadJSON: []byte(raw),
				}}); err != nil {
					t.Fatal(err)
				}
			}
			const confirmed = `{"kind":"turn","status":"completed","outcomeConfidence":"confirmed"}`
			emit("another-turn", confirmed)
			emit(req.TurnID, `{"kind":"turn","status":"completed","outcomeConfidence":"observed"}`)
			emit(req.TurnID, `{"kind":"turn","status":"started","deliveryEvidence":"acknowledged","deliveryAttemptId":"`+req.AttemptID+`"}`)
			pre, err := s.SessionSchedules(ctx, id)
			if err != nil || pre.Problem == nil || pre.Problem.Execution.Status != "uncertain" {
				t.Fatalf("unrelated outcome or receipt cleared uncertainty: %+v, %v", pre.Problem, err)
			}
			hidden := name == "dismissed"
			want := "work_completed"
			if hidden {
				pre.Seq = writeScheduleUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Mark: &domain.ScheduleChange{
					Action: "dismiss", RuleID: "watch", ResultSeq: seq,
				}})
				want = ""
			}
			emit(req.TurnID, confirmed)
			page, err := s.SessionSchedules(ctx, id)
			if err != nil || page.Seq <= pre.Seq || page.Problem != nil || len(page.Results) != 1 || page.Results[0].Hidden != hidden {
				t.Fatalf("late result: %+v, %v", page, err)
			}
			if run := page.Results[0].Execution; run.Status != "completed" || run.DeliveryState != "uncertain" {
				t.Fatalf("late response lost a fact: %+v", run)
			}
			if row, err := s.GetShellSession(ctx, "", id); err != nil || row.ScheduleAlert != want || !row.HasUncertain {
				t.Fatalf("alert = %q, hasUncertain = %v, want %q and true, err=%v", row.ScheduleAlert, row.HasUncertain, want, err)
			}
		})
	}
}
