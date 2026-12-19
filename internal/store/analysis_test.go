package store

import (
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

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
