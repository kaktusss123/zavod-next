package integration_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (m *mutableWatchSources) DiscussionSnapshot(ctx context.Context, link domain.ChangeRequest) (domain.SourceSnapshot, error) {
	if link.Source != domain.ChangeRequestSourceManual {
		return domain.SourceSnapshot{}, domain.ErrForbidden
	}
	return m.ReviewSnapshot(ctx, link.URL)
}

type discussionDriver struct {
	*scriptedDriver
	calls atomic.Int32
}

func (d *discussionDriver) CompleteOnce(_ context.Context, req domain.OneShotRequest) (string, error) {
	d.calls.Add(1)
	if req.ModelID != "gpt-5.4" || !strings.Contains(req.SystemPrompt, "code feedback") || strings.Contains(req.Prompt, "private") {
		return "", errors.New("wrong selection or leaked context")
	}
	switch req.Prompt {
	case `["later"]`:
		return "[]", nil
	case `["fix tests","later"]`:
		return "[1]", nil
	case `["fix tests"]`:
		return "[1]", nil
	}
	return "not sure", nil
}

func TestDiscussionOffer(t *testing.T) {
	for _, mode := range []string{"cancel", "all", "notify", "work", "unknown", "early", "busy-closed", "multiple"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			model := &discussionDriver{scriptedDriver: newGuardedScheduleDriver()}
			st, e, d, source, id := reviewChat(t, model.scriptedDriver, model)
			if _, err := e.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: "private", Mode: domain.InputModeSend}); err != nil {
				t.Fatal(err)
			}
			chat := d.latestSession(id)
			session := func() domain.Session {
				s, err := st.GetSession(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			source.set(domain.SourceSnapshot{Head: "a", Published: []string{"old"}}, nil)
			proposal := domain.ScheduleChange{Action: "propose_discussion", Spec: &domain.ScheduleSpec{ReviewURL: reviewURL, Reason: "suggest changes", Condition: "code feedback"}}
			saved, err := e.OwnSchedules(ctx, id, &proposal)
			if err != nil || len(saved.Rules) != 1 {
				t.Fatalf("proposal: %v %+v", err, saved)
			}
			rule := saved.Rules[0]
			if rule.State != "paused" || rule.Watch != nil || rule.Work != nil || source.reads.Load() != 0 || session().SnoozeIndefinite {
				t.Fatal("proposal activated")
			}
			accept := domain.ScheduleChange{Action: "accept_discussion", ExpectedSeq: saved.Seq, RuleID: rule.ID, Spec: &domain.ScheduleSpec{Discussion: "work", ReviewURL: reviewURL, Reason: "check code", Condition: "code feedback"}}
			if _, err = e.OwnSchedules(ctx, id, &accept); !errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("self approval: %v", err)
			}
			change := func(action string) {
				t.Helper()
				if err := acceptScheduleChangeErr(ctx, e, id, domain.ScheduleChange{RuleID: rule.ID, Action: action}); err != nil {
					t.Fatal(action, err)
				}
			}
			if err := acceptScheduleChangeErr(ctx, e, id, domain.ScheduleChange{RuleID: rule.ID, Action: "resume"}); err == nil {
				t.Fatal("approved via resume")
			}
			if mode != "early" {
				if err = chat.completeLatestTurn(ctx, "Ready"); err != nil {
					t.Fatal(err)
				}
				if session().SnoozeIndefinite {
					t.Fatal("proposal hid chat")
				}
			}
			if mode == "cancel" {
				change("cancel")
				if err = acceptScheduleChangeErr(ctx, e, id, accept); err == nil || source.reads.Load() != 0 {
					t.Fatal("stale approval")
				}
				return
			}
			if mode == "all" || mode == "early" {
				accept.Spec.Discussion = "all"
				accept.Spec.Condition = ""
			}
			if mode == "notify" {
				accept.Spec.Discussion = mode
			}
			if err = acceptScheduleChangeErr(ctx, e, id, accept); err != nil {
				t.Fatal(err)
			}
			if mode == "early" {
				if err = chat.completeLatestTurn(ctx, "Ready"); err != nil {
					t.Fatal(err)
				}
			}
			waitUntil(t, 3*time.Second, "accepted discussion", func() bool { return source.reads.Load() >= 2 && session().SnoozeIndefinite })
			if model.calls.Load() != 0 {
				t.Fatal("evaluated baseline")
			}
			publish := func(text string) {
				t.Helper()
				snap := domain.SourceSnapshot{Head: "a", Published: []string{"old", "1"}, Text: map[string]string{"old": "private", "1": "later"}, Versions: []domain.ScheduleVersion{{ID: "old"}, {ID: "1"}}}
				if text != "" {
					snap.Published = append(snap.Published, "2")
					snap.Text["2"] = text
					snap.Versions = append(snap.Versions, domain.ScheduleVersion{ID: "2"})
				}
				if mode == "multiple" && text != "" {
					snap.Published = append(snap.Published, "3")
					snap.Text["3"] = "later"
					snap.Versions = append(snap.Versions, domain.ScheduleVersion{ID: "3"})
				}
				source.set(snap, nil)
				change("check")
			}
			publish("")
			if accept.Spec.Discussion != "all" {
				change("check")
				if !session().SnoozeIndefinite || model.calls.Load() != 1 || len(chat.inputs()) != 1 {
					t.Fatalf("ignored reply: %+v calls=%v", session(), model.calls.Load())
				}
				if mode == "busy-closed" {
					if _, err := e.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: "Another task", Mode: domain.InputModeSend}); err != nil {
						t.Fatal(err)
					}
					publish("fix tests")
					v, err := e.SessionSchedules(ctx, id)
					if err != nil || v.Rules[0].Work.Pending == nil {
						t.Fatal("did not retain pending task", err)
					}
					source.set(domain.SourceSnapshot{Closed: true, Head: "a"}, nil)
					if err := chat.completeLatestTurn(ctx, "Done"); err != nil {
						t.Fatal(err)
					}
					change("check")
					v, err = e.SessionSchedules(ctx, id)
					if err != nil || v.Rules[0].Work.Pending != nil || v.Rules[0].State != "completed" || len(chat.inputs()) != 2 || v.Results[0].Execution != nil {
						t.Fatalf("closed while busy: %v %+v", err, v)
					}
					return
				}
				if mode == "unknown" {
					publish("ambiguous")
				} else {
					publish("fix tests")
				}
			} else if model.calls.Load() != 0 {
				t.Fatal("unfiltered mode invoked model")
			}
			view, err := e.SessionSchedules(ctx, id)
			if err != nil || len(view.Results) != 1 || session().SnoozeIndefinite {
				t.Fatalf("notification: %+v %v", view.Results, err)
			}
			if mode == "work" || mode == "multiple" {
				if got := view.Results[0].Versions; len(got) != 1 || got[0].ID != "2" {
					t.Fatalf("wrong replies: %+v", got)
				}
				waitUntil(t, 4*time.Second, "same chat", func() bool { return len(chat.inputs()) == 2 })
				if !strings.Contains(chat.inputs()[1].Text, "check code") || !strings.Contains(chat.inputs()[1].Text, "Critically evaluate each finding") {
					t.Fatalf("missing edited instruction or review guidance: %s", chat.inputs()[1].Text)
				}
				if err = chat.completeLatestTurn(ctx, "Done"); err != nil {
					t.Fatal(err)
				}
			} else if view.Results[0].Execution != nil || len(chat.inputs()) != 1 {
				t.Fatal("unexpected work")
			}
			source.set(domain.SourceSnapshot{Closed: true, Head: "a"}, nil)
			change("check")
			view, err = e.SessionSchedules(ctx, id)
			if err != nil || view.Rules[0].State != "completed" || len(view.Results) != 2 || view.Results[0].Execution != nil {
				t.Fatalf("closed: %+v %v", view, err)
			}
			if view.Results[0].StartedAt == nil {
				t.Fatal("missing closure observation")
			}
			if err := acceptScheduleChangeErr(ctx, e, id, domain.ScheduleChange{RuleID: rule.ID, Action: "dismiss", ResultSeq: view.Results[0].Seq}); err != nil {
				t.Fatal(err)
			}
		})
	}

	t.Run("defaults", func(t *testing.T) {
		ctx := t.Context()
		model := &discussionDriver{scriptedDriver: newGuardedScheduleDriver()}
		_, e, d, source, id := reviewChat(t, model.scriptedDriver, model)
		if _, err := e.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: "ready", Mode: domain.InputModeSend}); err != nil {
			t.Fatal(err)
		}
		chat := d.latestSession(id)
		source.set(domain.SourceSnapshot{Head: "a", Published: []string{"old"}}, nil)
		// Agent may omit condition and reason; server fills safe review-assessment defaults.
		proposal := domain.ScheduleChange{Action: "propose_discussion", Spec: &domain.ScheduleSpec{ReviewURL: reviewURL}}
		saved, err := e.OwnSchedules(ctx, id, &proposal)
		if err != nil || len(saved.Rules) != 1 {
			t.Fatalf("default proposal: %v %+v", err, saved)
		}
		rule := saved.Rules[0]
		if rule.Spec.Condition == "" || rule.Spec.Reason == "" {
			t.Fatalf("defaults not filled: %+v", rule.Spec)
		}
		if err := chat.completeLatestTurn(ctx, "Ready"); err != nil {
			t.Fatal(err)
		}
		accept := domain.ScheduleChange{
			Action:      "accept_discussion",
			ExpectedSeq: saved.Seq,
			RuleID:      rule.ID,
			Spec:        &domain.ScheduleSpec{Discussion: "work", ReviewURL: reviewURL},
		}
		if err := acceptScheduleChangeErr(ctx, e, id, accept); err != nil {
			t.Fatalf("accept defaults: %v", err)
		}
		view, err := e.SessionSchedules(ctx, id)
		if err != nil || len(view.Rules) != 1 || view.Rules[0].Work == nil || view.Rules[0].Spec.Condition == "" || view.Rules[0].Spec.Reason == "" {
			t.Fatalf("accepted default watch: %v %+v", err, view)
		}
	})
}
