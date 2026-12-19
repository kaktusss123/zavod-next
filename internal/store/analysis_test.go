package store

import (
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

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
		return domain.ScheduleUpdate{
			Enabled: true, Target: &domain.AnalysisTarget{ModelID: "local/model"},
			Rule: &domain.Schedule{ID: "rule", SessionID: id, State: domain.ScheduleActive,
				Watch:    &domain.ScheduleWatch{InitialHead: "A", Head: "B"},
				Analysis: &domain.AnalysisGrant{Plan: "plan", Limit: 1, Remaining: 1, Pending: "attempt"}},
			Runs: []domain.ScheduleRun{{Result: domain.ScheduleResult{RuleID: "rule", Outcome: domain.ScheduleChanged, Head: "B",
				Analysis: &domain.AnalysisRun{Status: "preparing", AttemptID: "attempt", TurnID: "turn", Plan: "plan"}},
				Input: &domain.BeginDirectInputReq{CommandID: "input", BodyHash: "hash", SessionID: id, TurnID: "turn", AttemptID: "attempt", Mode: domain.InputModeSend,
					Origin: domain.MessageOriginScheduleAnalysis, Text: "Git HEAD changed", Intake: input}}},
		}, nil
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
	if len(events) != 2 || events[1].Seq != events[0].Seq+1 || events[0].Kind != domain.StreamEventKindSession || events[1].Kind != domain.StreamEventKindMessage {
		t.Fatalf("missing or unordered events: %+v", events)
	}
	view, err := s.SessionSchedules(ctx, id)
	if err != nil || len(view.Results) != 1 || view.Results[0].Analysis == nil || view.Results[0].Analysis.Status != string(domain.DeliveryStateDispatching) {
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
				identity := &domain.IntakeIdentity{Address: domain.IntakeAddress{NodeID: v.NodeID, NodeEpoch: v.NodeEpoch, CommandID: "input"}, Operation: domain.IntakeInput, Fingerprint: "hash"}
				return domain.ScheduleUpdate{
					Enabled: true, Target: &domain.AnalysisTarget{ModelID: "local/model"},
					Rule: &domain.Schedule{ID: "one", State: domain.ScheduleActive, Watch: &domain.ScheduleWatch{Head: "B"}, Analysis: &domain.AnalysisGrant{Limit: 1, Remaining: 1, Pending: "attempt"}},
					Runs: []domain.ScheduleRun{{Result: domain.ScheduleResult{RuleID: "one", Outcome: domain.ScheduleChanged, Analysis: &domain.AnalysisRun{TurnID: "turn", AttemptID: "attempt"}},
						Input: &domain.BeginDirectInputReq{CommandID: "input", BodyHash: "hash", SessionID: id, TurnID: "turn", AttemptID: "attempt", Mode: domain.InputModeSend, Origin: domain.MessageOriginScheduleAnalysis, Text: "New change", Intake: identity}}},
				}, nil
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
			if _, err = s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
				return domain.ScheduleUpdate{Enabled: true, Mark: &domain.ScheduleChange{Action: "dismiss", RuleID: "one", ResultSeq: events[0].Seq}}, nil
			}); err != nil {
				t.Fatal(err)
			}
			check(domain.ScheduleChanged)
		})
	}
}

func TestAnalysisDeliveryBudget(t *testing.T) {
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
			_, err = s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
				return domain.ScheduleUpdate{Enabled: true, Target: &domain.AnalysisTarget{ModelID: "local/model"},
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
