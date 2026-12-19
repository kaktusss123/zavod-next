package integration_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/forge"
	"github.com/kaktusss123/zavod-next/internal/store"
)

type scheduleReviewProbe struct {
	*forge.Client
	started chan struct{}
	release chan struct{}
}

func (p *scheduleReviewProbe) CheckReview(ctx context.Context, _ string) (string, bool, error) {
	close(p.started)
	select {
	case <-ctx.Done():
		return "", false, ctx.Err()
	case <-p.release:
		return "0123456789012345678901234567890123456789", true, nil
	}
}

func TestScheduleReviewAlert(t *testing.T) {
	for _, action := range []string{"reviewed", "reschedule", "cancel", "disable"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			st, err := store.Open(ctx, ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close() }()
			client, err := forge.NewClient(t.TempDir(), forge.WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
			if err != nil {
				t.Fatal(err)
			}
			probe := &scheduleReviewProbe{Client: client, started: make(chan struct{}), release: make(chan struct{})}
			eng, err := engine.New(engine.Config{Store: st, Forge: probe})
			if err != nil {
				t.Fatal(err)
			}
			created, err := st.CreateSession(ctx, domain.CreateSessionCmd{Title: "Review", Harness: "pi"})
			if err != nil {
				t.Fatal(err)
			}
			id := created.Session.ID
			const url = "https://github.com/acme/app/pull/17"
			if _, _, err = st.SetSessionChangeRequestLink(ctx, id, domain.ChangeRequest{Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "acme/app", Number: 17, URL: url}, true); err != nil {
				t.Fatal(err)
			}
			due := time.Now().UTC().Add(-time.Hour)
			spec := domain.ScheduleSpec{Reason: "review", At: "09:00", Zone: "UTC", Daily: true, ReviewURL: url}
			rule := domain.Schedule{ID: "rule", SessionID: id, Spec: spec, State: domain.ScheduleActive, NextAt: &due, Alert: "missing"}
			first := domain.ScheduleResult{RuleID: rule.ID, Reason: spec.Reason, ReviewURL: url, Outcome: "missing", DueAt: due.Add(-24 * time.Hour), CheckedAt: due.Add(-24 * time.Hour)}
			if _, err = st.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
				return domain.ScheduleUpdate{Enabled: true, Rule: &rule, Result: &first}, nil
			}); err != nil {
				t.Fatal(err)
			}
			if err = eng.Start(ctx); err != nil {
				t.Fatal(err)
			}
			stopped := false
			defer func() {
				if !stopped {
					_ = eng.Shutdown(context.Background())
				}
			}()
			select {
			case <-probe.started:
			case <-time.After(3 * time.Second):
				t.Fatal("no source check")
			}
			read := func() domain.SessionSchedules {
				state, err := eng.SessionSchedules(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return state
			}
			state := read()
			switch action {
			case "reviewed":
				checkReminderDuringReview(t, st, eng)
			case "reschedule", "cancel":
				c := domain.ScheduleChange{Action: action, RuleID: rule.ID, ExpectedSeq: state.Seq}
				if action == "reschedule" {
					c.Action = "edit"
					c.Spec = &domain.ScheduleSpec{Reason: "report", At: time.Now().UTC().Add(time.Hour).Format("15:04"), Zone: "UTC", Daily: true}
					if _, err = eng.OwnSchedules(ctx, id, &c); !errors.Is(err, domain.ErrForbidden) {
						t.Fatalf("agent replaced unread alert: %v", err)
					}
					c.Spec.ReviewURL = url
					c.Spec.Reason = spec.Reason
				}
				if _, err = eng.OwnSchedules(ctx, id, &c); err != nil {
					t.Fatal(err)
				}
			case "disable":
				if _, err = st.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
					return domain.ScheduleUpdate{Enabled: false}, nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			close(probe.release)
			if action == "reviewed" {
				end := time.Now().Add(3 * time.Second)
				for len(read().Results) < 2 && time.Now().Before(end) {
					time.Sleep(10 * time.Millisecond)
				}
			}
			if err = eng.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			stopped = true
			state = read()
			if action == "reviewed" {
				if len(state.Results) != 2 || state.Results[0].Outcome != "reviewed" {
					t.Fatal(state)
				}
			} else if len(state.Results) != 1 {
				t.Fatalf("stale completion %+v", state)
			}
			if action == "reviewed" && state.Rules[0].Alert != "" {
				t.Fatalf("stale alert after %s: %+v", action, state.Rules[0])
			}
			if action != "reviewed" && state.Rules[0].Alert != "missing" {
				t.Fatalf("lost alert after %s: %+v", action, state.Rules[0])
			}
			if state.Results[len(state.Results)-1].Outcome != "missing" {
				t.Fatal("lost history")
			}
		})
	}
}

// The review remains blocked until this helper returns. A scheduler that
// serializes all sources would never deliver the other session's reminder.
func checkReminderDuringReview(t *testing.T, st *store.Store, eng *engine.Engine) {
	t.Helper()
	ctx := t.Context()
	other, err := st.CreateSession(ctx, domain.CreateSessionCmd{Title: "Timer", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	id := other.Session.ID
	grant, err := st.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		return domain.ScheduleUpdate{Enabled: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(grant) != 1 {
		t.Fatalf("expected one permission change, got %d events", len(grant))
	}
	due := time.Now().UTC().Add(2 * time.Second).Truncate(time.Second)
	_, err = eng.OwnSchedules(ctx, id, &domain.ScheduleChange{
		Action: "create", ExpectedSeq: grant[0].Seq,
		Spec: &domain.ScheduleSpec{Reason: "independent", At: due.Format("2006-01-02T15:04:05"), Zone: "UTC"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for time.Now().Before(due.Add(2 * time.Second)) {
		state, err := eng.SessionSchedules(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(state.Results) == 1 && state.Results[0].Outcome == domain.ScheduleReminder {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("local reminder stalled during external check")
}
