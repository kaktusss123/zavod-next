package store

import (
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func isolatedRun(req *domain.BeginDirectInputReq, ruleID string) domain.ScheduleRun {
	return domain.ScheduleRun{
		Create: &domain.CreateSessionCmd{SessionID: req.SessionID, Title: "Analysis", Harness: "pi", Kind: domain.SessionKindUser},
		Target: &domain.AnalysisTarget{Fresh: true, ModelID: "test/local"}, Input: req,
		Result: domain.ScheduleResult{RuleID: ruleID, TargetSessionID: req.SessionID, Outcome: domain.ScheduleChanged, Head: "B",
			Analysis: &domain.AnalysisRun{Status: "preparing", AttemptID: req.AttemptID, TurnID: req.TurnID}},
	}
}

func isolatedObservation(req *domain.BeginDirectInputReq) domain.ScheduleUpdate {
	rule := &domain.Schedule{ID: "watch", State: domain.ScheduleActive, Watch: &domain.ScheduleWatch{InitialHead: "A", Head: "B"},
		Playback: domain.Playback{SessionID: req.SessionID}, Analysis: &domain.AnalysisGrant{Plan: "plan", Limit: 1, Remaining: 1, Pending: req.AttemptID}}
	return domain.ScheduleUpdate{Enabled: true, Rule: rule, Runs: []domain.ScheduleRun{isolatedRun(req, rule.ID)}}
}

// Upgraded installations may still contain histories marked read-only by
// a previous version. New schedule mutations must not create this state.
func seedRestrictedHistory(t *testing.T, s *Store, id string) {
	t.Helper()
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true})
	if _, err := s.writer.ExecContext(t.Context(), `UPDATE session_schedule_access SET analysis='{"modelId":"local/model"}' WHERE session_id=?`, id); err != nil {
		t.Fatal(err)
	}
}

func TestAnalysisNeverRestrictsWorkingSession(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "pi", Title: "Work"})
	if err != nil {
		t.Fatal(err)
	}
	id := c.Session.ID
	state, err := s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		return domain.ScheduleUpdate{Enabled: true, Replacement: &domain.AnalysisTarget{ModelID: "test/local"}}, nil
	})
	if !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("replacing an ordinary profile: %v", err)
	}
	_, err = s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		u := isolatedObservation(inboxInput(state, id))
		u.Runs[0].Create = nil
		return u, nil
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("delivery to working session: %v", err)
	}
	view, err := s.SessionSchedules(ctx, id)
	if err != nil || view.Seq != state.Seq || view.AnalysisOnly || len(view.Results) > 0 {
		t.Fatalf("working session modified: %+v %v", view, err)
	}
}

func TestAnalysisDeletedTargetSettlesWatch(t *testing.T) {
	for _, possible := range []bool{false, true} {
		t.Run(map[bool]string{false: "not sent", true: "uncertain"}[possible], func(t *testing.T) {
			ctx := t.Context()
			s := openTestStore(t)
			c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Owner"})
			if err != nil {
				t.Fatal(err)
			}
			state, err := s.SessionSchedules(ctx, c.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			req := inboxInput(state, "isolated")
			writeInboxUpdate(t, s, state.SessionID, isolatedObservation(req))
			want := 1
			if possible {
				ok, err := s.MarkIntakeWritePossible(ctx, req.Intake.Address)
				if err != nil || !ok {
					t.Fatalf("mark: %v %v", ok, err)
				}
				want = 0
			}
			if _, err := s.DeleteSession(ctx, req.SessionID); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				view, err := s.SessionSchedules(ctx, state.SessionID)
				if err != nil {
					t.Fatal(err)
				}
				grant := view.Rules[0].Analysis
				if !grant.Revoked || grant.Pending != "" || grant.Remaining != want || view.Rules[0].Playback.SessionID != "" || view.Results[0].Analysis.Status != "deleted" {
					t.Fatalf("grant=%+v, delivery=%+v", grant, view.Results[0].Analysis)
				}
				summary, err := s.GetShellSession(ctx, "", state.SessionID)
				if err != nil || summary.ScheduleAlert == "analysis_running" {
					t.Fatalf("deleted analysis still running: %+v, %v", summary.ScheduleAlert, err)
				}
				if _, err := s.MarkInflightUncertain(ctx); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestAnalysisDeletingDailyTargetPausesSingleRule(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "pi", Title: "Owner"})
	if err != nil {
		t.Fatal(err)
	}
	id := c.Session.ID
	b := &domain.Playbook{ID: "b", Name: "Daily", Text: "Text", Version: 1}
	writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Book: b})
	state, err := s.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", "two"} {
		target := "child-" + name
		r := &domain.Schedule{ID: name, State: domain.ScheduleActive, Spec: domain.ScheduleSpec{PlaybookID: b.ID, PlaybookVersion: 1, Daily: true},
			Analysis: &domain.AnalysisGrant{Limit: 3, Remaining: 3}, Playback: domain.Playback{SessionID: target}}
		run := isolatedRun(inboxInput(state, target), name)
		run.Result.Trigger, run.Result.Playbook = "timer", b
		writeInboxUpdate(t, s, id, domain.ScheduleUpdate{Enabled: true, Rule: r, Runs: []domain.ScheduleRun{run}})
	}
	if _, err := s.DeleteSession(ctx, "child-one"); err != nil {
		t.Fatal(err)
	}
	state, err = s.SessionSchedules(ctx, id)
	if err != nil || len(state.Rules) != 2 {
		t.Fatalf("state: %v %v", state, err)
	}
	for _, r := range state.Rules {
		deleted := r.ID == "one"
		if deleted != r.Analysis.Revoked || deleted != (r.Playback.SessionID == "") || deleted != (r.State == domain.SchedulePaused) {
			t.Fatalf("wrong grant after deletion: %+v", r)
		}
	}
}

func TestAnalysisObservationSharesInputTransaction(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "pi", Title: "Watch Git"})
	if err != nil {
		t.Fatal(err)
	}
	id := c.Session.ID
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
		return isolatedObservation(&domain.BeginDirectInputReq{CommandID: "input", BodyHash: "hash", SessionID: "child", TurnID: "turn", AttemptID: "attempt",
			Mode: domain.InputModeSend, Origin: domain.MessageOriginScheduleAnalysis, Text: "Git HEAD changed", Intake: input}), nil
	}

	// A reserved result without a matching input would be an orphan on restart.
	_, err = s.UpdateSchedule(ctx, id, check, func(view domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		u, err := save(view)
		u.Runs[0].Input = nil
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
	if view, err := s.SessionSchedules(ctx, id); err != nil || view.Seq != before.Seq || view.AnalysisOnly || len(view.Results) != 0 || len(view.Rules) != 0 {
		t.Fatalf("partially committed observation: %+v, %v", view, err)
	}
	input.Address.NodeEpoch = before.NodeEpoch
	events, err := s.UpdateSchedule(ctx, id, check, save)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[1].Seq != events[0].Seq+1 || events[2].Seq != events[1].Seq+1 ||
		events[0].Kind != domain.StreamEventKindSession || events[1].Kind != domain.StreamEventKindSession || events[2].Kind != domain.StreamEventKindMessage ||
		events[0].SessionID != id || events[1].SessionID != "child" || events[2].SessionID != "child" {
		t.Fatalf("missing or unordered events: %+v", events)
	}
	view, err := s.SessionSchedules(ctx, id)
	if err != nil || view.AnalysisOnly || len(view.Results) != 1 || view.Results[0].TargetSessionID != "child" || view.Results[0].Analysis == nil || view.Results[0].Analysis.Status != string(domain.DeliveryStateDispatching) {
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

func TestAnalysisProblemOutranksNewerUpdateUntilDismissed(t *testing.T) {
	for _, state := range []domain.DeliveryState{domain.DeliveryStateUncertain, domain.DeliveryStateDelivered} {
		t.Run(string(state), func(t *testing.T) {
			ctx := t.Context()
			s := openTestStore(t)
			c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "pi", Title: "Repository changes"})
			if err != nil {
				t.Fatal(err)
			}
			id := c.Session.ID
			events, err := s.UpdateSchedule(ctx, id, nil, func(v domain.SessionSchedules) (domain.ScheduleUpdate, error) {
				req := inboxInput(v, "child")
				req.AttemptID = "attempt"
				req.TurnID = "turn"
				return isolatedObservation(req), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.FinishDelivery(ctx, "attempt", state, ""); err != nil {
				t.Fatal(err)
			}
			want := "analysis_uncertain"
			if state == domain.DeliveryStateDelivered {
				want = "analysis_failed"
				if _, err = s.AppendEvents(ctx, "child", []domain.NewStreamEvent{{Kind: domain.StreamEventKindTurn, TurnID: "turn", PayloadJSON: []byte(`{"kind":"turn","status":"failed"}`)}}); err != nil {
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
			if _, err = s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
				return domain.ScheduleUpdate{Enabled: true, Mark: &domain.ScheduleChange{Action: "dismiss", RuleID: "watch", ResultSeq: events[0].Seq}}, nil
			}); err != nil {
				t.Fatal(err)
			}
			check(domain.ScheduleChanged)
		})
	}
}

func TestAnalysisLegacyDeliveryBudget(t *testing.T) {
	for _, tc := range []struct {
		name      string
		state     domain.DeliveryState
		pending   string
		remaining int
	}{
		{"preflight refused", domain.DeliveryStateNotSent, "attempt", 2},
		{"delivered", domain.DeliveryStateDelivered, "attempt", 1},
		{"uncertain", domain.DeliveryStateUncertain, "attempt", 1},
		{"recovery", "", "attempt", 1},
		{"new approval", domain.DeliveryStateDelivered, "other", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s := openTestStore(t)
			c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "pi", Title: "protectedmarker"})
			if err != nil {
				t.Fatal(err)
			}
			id := c.Session.ID
			seedRestrictedHistory(t, s, id)
			_, err = s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
				return domain.ScheduleUpdate{Enabled: true,
					Rule: &domain.Schedule{ID: "rule", SessionID: id, State: domain.ScheduleActive, Watch: &domain.ScheduleWatch{Head: "B"},
						Analysis: &domain.AnalysisGrant{Plan: "same", Limit: 2, Remaining: 2, Pending: tc.pending}}}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			req := domain.BeginDirectInputReq{CommandID: "cmd", BodyHash: "hash", SessionID: id, TurnID: "turn", AttemptID: "attempt", Mode: domain.InputModeSend, Origin: domain.MessageOriginScheduleAnalysis, Text: "protectedmarker"}
			if _, err = s.BeginDirectInput(ctx, req); err != nil {
				t.Fatal(err)
			}
			if tc.state != "" {
				if _, err = s.FinishDelivery(ctx, "attempt", tc.state, ""); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if _, err = s.MarkInflightUncertain(ctx); err != nil {
					t.Fatal(err)
				}
				view, err := s.SessionSchedules(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				grant := view.Rules[0].Analysis
				if grant.Remaining != tc.remaining || grant.Pending == "attempt" {
					t.Fatalf("unexpected grant: %+v", grant)
				}
			}
			_, err = s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
				return domain.ScheduleUpdate{Enabled: false}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			agent := domain.AgentContext(ctx)
			if _, err = s.GetSession(agent, id); !errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("agent detail after withdrawal: %v", err)
			}
			if _, err = s.ReadSessionMessages(agent, id, domain.ReadSessionMessagesOpts{}); !errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("agent history: %v", err)
			}
			if _, err = s.SessionSchedules(agent, id); !errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("agent results: %v", err)
			}
			if rows, err := s.ListSessions(agent, domain.SessionListFilter{Query: "protectedmarker"}); err != nil || len(rows) != 0 {
				t.Fatalf("agent list: %+v %v", rows, err)
			}
			if result, err := s.SearchSessions(agent, "node", "protectedmarker", 10, true); err != nil || len(result.Hits) != 0 {
				t.Fatalf("agent search: %+v %v", result, err)
			}
			if view, err := s.SessionSchedules(ctx, id); err != nil || !view.AnalysisOnly || !view.Rules[0].Analysis.Revoked {
				t.Fatalf("operator view: %+v %v", view, err)
			}
		})
	}
}
