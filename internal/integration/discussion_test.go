package integration_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/forge"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func (m *mutableWatchSources) DiscussionSnapshot(ctx context.Context, link domain.ChangeRequest) (domain.SourceSnapshot, error) {
	if link.Source != domain.ChangeRequestSourceManual {
		return domain.SourceSnapshot{}, domain.ErrForbidden
	}
	return m.ReviewSnapshot(ctx, link.URL)
}

type discussionDriver struct {
	*scriptedDriver
	wantModel    string
	wantThinking string
	calls        atomic.Int32
}

func (d *discussionDriver) CompleteOnce(_ context.Context, req domain.OneShotRequest) (string, error) {
	d.calls.Add(1)
	wantModel := d.wantModel
	if wantModel == "" {
		wantModel = "gpt-5.4"
	}
	if req.ModelID != wantModel || req.ThinkingLevel != d.wantThinking ||
		!strings.Contains(req.SystemPrompt, "code feedback") ||
		!strings.Contains(req.Prompt, "<trigger_data>") ||
		strings.Contains(req.Prompt, "private") {
		return "", errors.New("wrong selection or leaked context")
	}
	switch {
	case strings.Contains(req.Prompt, `["later"]`):
		return "[]", nil
	case strings.Contains(req.Prompt, `["fix tests","later"]`), strings.Contains(req.Prompt, `["fix tests"]`):
		return "[1]", nil
	}
	return "not sure", nil
}

func TestDiscussionOffer(t *testing.T) {
	for _, mode := range []string{"cancel", "work", "unknown", "early", "busy-closed", "multiple"} {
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
			if mode == "work" {
				for _, removed := range []string{"all", "notify"} {
					bad := accept
					spec := *accept.Spec
					spec.Discussion = removed
					bad.Spec = &spec
					if err := acceptScheduleChangeErr(ctx, e, id, bad); !errors.Is(err, domain.ErrBadRequest) {
						t.Fatalf("removed discussion mode %q: err=%v, want ErrBadRequest", removed, err)
					}
				}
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
			view, err := e.SessionSchedules(ctx, id)
			if err != nil || len(view.Results) != 1 || session().SnoozeIndefinite {
				t.Fatalf("notification: %+v %v", view.Results, err)
			}
			if mode == "work" || mode == "multiple" || mode == "early" {
				if got := view.Results[0].Versions; len(got) != 1 || got[0].ID != "2" {
					t.Fatalf("wrong replies: %+v", got)
				}
				waitUntil(t, 4*time.Second, "same chat", func() bool { return len(chat.inputs()) == 2 })
				gotTurn := chat.inputs()[1].Text
				if !strings.Contains(gotTurn, "check code") ||
					!strings.Contains(gotTurn, "Critically evaluate each finding") ||
					!strings.Contains(gotTurn, "Do not edit files, commit, push, or reply in the PR/MR") ||
					strings.Contains(gotTurn, "Unless the user explicitly asked") {
					t.Fatalf("unexpected review assessment guidance: %s", gotTurn)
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

	t.Run("configured_trigger_model", func(t *testing.T) {
		ctx := t.Context()
		st, err := store.Open(ctx, filepath.Join(t.TempDir(), "zavod.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		client, err := forge.NewClient(t.TempDir(), forge.WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
		if err != nil {
			t.Fatal(err)
		}
		source := &mutableWatchSources{Client: client, snap: domain.SourceSnapshot{Head: "a", Published: []string{"old"}}}
		chatModel := &discussionDriver{scriptedDriver: newGuardedScheduleDriver()}
		chatModel.name = "codex"
		triggerModel := &discussionDriver{
			scriptedDriver: newGuardedScheduleDriver(),
			wantModel:      "luna",
			wantThinking:   "low",
		}
		triggerModel.name = "pi"
		eng, err := engine.New(engine.Config{
			Store: st,
			Forge: source,
			Drivers: map[string]domain.HarnessDriver{
				"codex": chatModel,
				"pi":    triggerModel,
			},
			ProcessKiller: &recordingKiller{},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err = eng.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

		// Configure dedicated low-cost trigger model (pi/luna/low) on the node.
		if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings: domain.NodeSettings{
				TriggerModel: &domain.TriggerModel{Harness: "pi", ModelID: "luna", ThinkingLevel: "low"},
			},
		}); err != nil {
			t.Fatalf("UpdateNodeSettings: %v", err)
		}

		created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Review", Harness: "codex", ModelID: "gpt-5.4"})
		if err != nil {
			t.Fatal(err)
		}
		id := created.Session.ID
		if _, _, err = st.SetSessionChangeRequestLink(ctx, id, domain.ChangeRequest{
			Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "acme/app", Number: 42, URL: reviewURL,
		}, true); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: "ready", Mode: domain.InputModeSend}); err != nil {
			t.Fatal(err)
		}
		chat := chatModel.latestSession(id)
		proposal := domain.ScheduleChange{Action: "propose_discussion", Spec: &domain.ScheduleSpec{ReviewURL: reviewURL, Reason: "Разберу новые замечания", Condition: "code feedback"}}
		saved, err := eng.OwnSchedules(ctx, id, &proposal)
		if err != nil {
			t.Fatal(err)
		}
		if err := chat.completeLatestTurn(ctx, "Ready"); err != nil {
			t.Fatal(err)
		}
		rule := saved.Rules[0]
		if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{
			Action:      "accept_discussion",
			ExpectedSeq: saved.Seq,
			RuleID:      rule.ID,
			Spec:        &domain.ScheduleSpec{Discussion: "work", ReviewURL: reviewURL, Reason: "Разберу новые замечания", Condition: "code feedback"},
		}); err != nil {
			t.Fatal(err)
		}

		// Noise reply must invoke the configured pi/luna model, never the chat's codex model.
		source.set(domain.SourceSnapshot{
			Head:      "a",
			Published: []string{"old", "1"},
			Text:      map[string]string{"old": "private", "1": "later"},
			Versions:  []domain.ScheduleVersion{{ID: "old"}, {ID: "1"}},
		}, nil)
		if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{RuleID: rule.ID, Action: "check"}); err != nil {
			t.Fatal(err)
		}
		if triggerModel.calls.Load() != 1 || chatModel.calls.Load() != 0 {
			t.Fatalf("trigger calls = %d, chat model calls = %d; want 1 and 0", triggerModel.calls.Load(), chatModel.calls.Load())
		}

		// Substantive reply is classified by pi/luna and wakes the codex owner chat.
		source.set(domain.SourceSnapshot{
			Head:      "a",
			Published: []string{"old", "1", "2"},
			Text:      map[string]string{"old": "private", "1": "later", "2": "fix tests"},
			Versions:  []domain.ScheduleVersion{{ID: "old"}, {ID: "1"}, {ID: "2"}},
		}, nil)
		if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{RuleID: rule.ID, Action: "check"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 4*time.Second, "owner woken after trigger model match", func() bool { return len(chat.inputs()) == 2 })
		if triggerModel.calls.Load() != 2 || chatModel.calls.Load() != 0 {
			t.Fatalf("after match: trigger calls = %d, chat model calls = %d; want 2 and 0", triggerModel.calls.Load(), chatModel.calls.Load())
		}
		if err := chat.completeLatestTurn(ctx, "Done"); err != nil {
			t.Fatal(err)
		}

		// Pointing TriggerModel at an unavailable harness must fail closed without billing codex.
		if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 1,
			Settings: domain.NodeSettings{
				TriggerModel: &domain.TriggerModel{Harness: "missing", ModelID: "luna"},
			},
		}); err != nil {
			t.Fatalf("UpdateNodeSettings(missing): %v", err)
		}
		source.set(domain.SourceSnapshot{
			Head:      "a",
			Published: []string{"old", "1", "2", "3"},
			Text:      map[string]string{"old": "private", "1": "later", "2": "fix tests", "3": "fix tests"},
			Versions:  []domain.ScheduleVersion{{ID: "old"}, {ID: "1"}, {ID: "2"}, {ID: "3"}},
		}, nil)
		if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{RuleID: rule.ID, Action: "check"}); err != nil {
			t.Fatal(err)
		}
		if chatModel.calls.Load() != 0 || len(chat.inputs()) != 2 {
			t.Fatalf("unavailable trigger harness fell back to chat model: chat calls=%d inputs=%d", chatModel.calls.Load(), len(chat.inputs()))
		}
	})
}
