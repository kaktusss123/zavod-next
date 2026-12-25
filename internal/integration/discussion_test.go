package integration_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/pi"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/forge"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func (m *mutableWatchSources) DiscussionSnapshot(ctx context.Context, link domain.ChangeRequest) (domain.SourceSnapshot, error) {
	if !link.Source.AllowsDiscussion() {
		return domain.SourceSnapshot{}, domain.ErrForbidden
	}
	return m.ReviewSnapshot(ctx, link.URL)
}

type discussionDriver struct {
	*scriptedDriver
	wantModel       string
	wantThinking    string
	calls           atomic.Int32
	acceptAmbiguous atomic.Bool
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
	case d.acceptAmbiguous.Load() && strings.Contains(req.Prompt, `["ambiguous"]`):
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
			wantModel:      "example/luna",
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

		// Configure dedicated low-cost trigger model (pi example/luna low) on the node.
		if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings: domain.NodeSettings{
				TriggerModel: &domain.TriggerModel{Harness: "pi", ModelID: "example/luna", ThinkingLevel: "low"},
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
				TriggerModel: &domain.TriggerModel{Harness: "missing", ModelID: "example/luna"},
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

	t.Run("real_pi_trigger_model", func(t *testing.T) {
		ctx := t.Context()
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		tracePath := filepath.Join(t.TempDir(), "pi-rpc-trace.jsonl")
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
		realPi := pi.New(pi.Config{
			BinaryPath: exe,
			ExtraEnv: map[string]string{
				"ZAVOD_TEST_FAKE_PI_RPC":   "1",
				"ZAVOD_TEST_FAKE_PI_TRACE": tracePath,
			},
		})
		eng, err := engine.New(engine.Config{
			Store: st,
			Forge: source,
			Drivers: map[string]domain.HarnessDriver{
				"codex": chatModel,
				"pi":    realPi,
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

		if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings: domain.NodeSettings{
				TriggerModel: &domain.TriggerModel{Harness: "pi", ModelID: "example/luna", ThinkingLevel: "low"},
			},
		}); err != nil {
			t.Fatalf("UpdateNodeSettings: %v", err)
		}

		created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Real Pi Trigger", Harness: "codex", ModelID: "gpt-5.4"})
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

		// Noise comment -> real pi.Driver executes isolated one-shot RPC and returns [].
		source.set(domain.SourceSnapshot{
			Head:      "a",
			Published: []string{"old", "1"},
			Text:      map[string]string{"old": "private", "1": "later"},
			Versions:  []domain.ScheduleVersion{{ID: "old"}, {ID: "1"}},
		}, nil)
		if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{RuleID: rule.ID, Action: "check"}); err != nil {
			t.Fatal(err)
		}
		if chatModel.calls.Load() != 0 || len(chat.inputs()) != 1 {
			t.Fatalf("noise triggered owner or chat classifier: chat calls=%d inputs=%d", chatModel.calls.Load(), len(chat.inputs()))
		}

		// Substantive comment -> real pi.Driver returns [1] and wakes the codex owner chat.
		source.set(domain.SourceSnapshot{
			Head:      "a",
			Published: []string{"old", "1", "2"},
			Text:      map[string]string{"old": "private", "1": "later", "2": "fix tests"},
			Versions:  []domain.ScheduleVersion{{ID: "old"}, {ID: "1"}, {ID: "2"}},
		}, nil)
		if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{RuleID: rule.ID, Action: "check"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 4*time.Second, "owner woken by real pi trigger", func() bool { return len(chat.inputs()) == 2 })
		if err := chat.completeLatestTurn(ctx, "Done"); err != nil {
			t.Fatal(err)
		}

		traces := readFakePiTraces(t, tracePath)
		if len(traces) != 6 {
			t.Fatalf("pi RPC trace count = %d, want 6 (2 one-shots x 3 RPCs): %+v", len(traces), traces)
		}
		if !slices.Contains(traces[0].Args, "--no-tools") || !slices.Contains(traces[0].Args, "--system-prompt") {
			t.Fatalf("unexpected pi one-shot args: %v", traces[0].Args)
		}
		if traces[0].Type != "set_model" || traces[0].Provider != "example" || traces[0].ModelID != "luna" {
			t.Fatalf("unexpected set_model RPC: %+v", traces[0])
		}
		if traces[1].Type != "set_thinking_level" || traces[1].Level != "low" {
			t.Fatalf("unexpected set_thinking_level RPC: %+v", traces[1])
		}
		if traces[2].Type != "prompt" || !strings.Contains(traces[2].Message, "<trigger_data>") {
			t.Fatalf("unexpected prompt RPC: %+v", traces[2])
		}

		// Real pi.Driver rejects modelId without provider/model and fails closed without billing codex.
		if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 1,
			Settings: domain.NodeSettings{
				TriggerModel: &domain.TriggerModel{Harness: "pi", ModelID: "luna"},
			},
		}); err != nil {
			t.Fatalf("UpdateNodeSettings(no-provider): %v", err)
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
		if got := readFakePiTraces(t, tracePath); len(got) != 6 {
			t.Fatalf("invalid Pi modelId without provider/ should fail before spawning process, got %d traces", len(got))
		}
		if chatModel.calls.Load() != 0 || len(chat.inputs()) != 2 {
			t.Fatalf("invalid Pi modelId fell back to chat model: chat calls=%d inputs=%d", chatModel.calls.Load(), len(chat.inputs()))
		}
		view, err := eng.SessionSchedules(ctx, id)
		if err != nil || len(view.Results) == 0 || view.Results[0].Reason != "Не удалось отобрать важные ответы" {
			t.Fatalf("expected fail-closed notice on invalid Pi modelId: err=%v results=%+v", err, view.Results)
		}
	})

	t.Run("ci_failures", func(t *testing.T) {
		ctx := t.Context()
		model := &discussionDriver{scriptedDriver: newGuardedScheduleDriver()}
		st, e, d, source, id := reviewChat(t, model.scriptedDriver, model)
		if _, err := e.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: "ready", Mode: domain.InputModeSend}); err != nil {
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
		// Baseline already has a pre-existing red CI check; accepting must record it in Seen and NOT wake.
		source.set(domain.SourceSnapshot{
			Head:      "a",
			Published: []string{"old", "ci:gh:check:1"},
			Text:      map[string]string{"ci:gh:check:1": "CI_FAILED GitHub check old-check (FAILURE)"},
			Versions:  []domain.ScheduleVersion{{ID: "ci:gh:check:1", State: domain.ScheduleVersionCIFailed}},
		}, nil)
		proposal := domain.ScheduleChange{Action: "propose_discussion", Spec: &domain.ScheduleSpec{ReviewURL: reviewURL, Reason: "Разберу замечания и CI", Condition: "code feedback"}}
		saved, err := e.OwnSchedules(ctx, id, &proposal)
		if err != nil || len(saved.Rules) != 1 {
			t.Fatalf("proposal: %v %+v", err, saved)
		}
		if err := chat.completeLatestTurn(ctx, "Ready"); err != nil {
			t.Fatal(err)
		}
		rule := saved.Rules[0]
		if err := acceptScheduleChangeErr(ctx, e, id, domain.ScheduleChange{
			Action:      "accept_discussion",
			ExpectedSeq: saved.Seq,
			RuleID:      rule.ID,
			Spec:        &domain.ScheduleSpec{Discussion: "work", ReviewURL: reviewURL, Reason: "Разберу замечания и CI", Condition: "code feedback"},
		}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 3*time.Second, "baseline accepted", func() bool { return source.reads.Load() >= 2 && session().SnoozeIndefinite })
		if model.calls.Load() != 0 || len(chat.inputs()) != 1 {
			t.Fatalf("pre-existing CI failure triggered: calls=%d inputs=%d", model.calls.Load(), len(chat.inputs()))
		}

		// Transition RUNNING -> FAILED wakes the agent ONCE with 0 calls to TriggerModel.
		source.set(domain.SourceSnapshot{
			Head:      "a",
			Published: []string{"old", "ci:gh:check:1", "ci:gl:p1:2026-01-01T00:05:00Z"},
			Text: map[string]string{
				"ci:gh:check:1":                 "CI_FAILED GitHub check old-check (FAILURE)",
				"ci:gl:p1:2026-01-01T00:05:00Z": "CI_FAILED GitLab pipeline p1 (FAILED)",
			},
			Versions: []domain.ScheduleVersion{
				{ID: "ci:gh:check:1", State: domain.ScheduleVersionCIFailed},
				{ID: "ci:gl:p1:2026-01-01T00:05:00Z", State: domain.ScheduleVersionCIFailed},
			},
		}, nil)
		if err := acceptScheduleChangeErr(ctx, e, id, domain.ScheduleChange{RuleID: rule.ID, Action: "check"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 4*time.Second, "woken on CI failure", func() bool { return len(chat.inputs()) == 2 })
		if model.calls.Load() != 0 {
			t.Fatalf("CI-only wake called TriggerModel %d times, want 0", model.calls.Load())
		}
		gotCITurn := chat.inputs()[1].Text
		if !strings.Contains(gotCITurn, "CI failure event") ||
			!strings.Contains(gotCITurn, "Do not edit files, commit, push, or reply in the PR/MR") {
			t.Fatalf("unexpected CI wake message: %s", gotCITurn)
		}
		if err := chat.completeLatestTurn(ctx, "Analyzed CI"); err != nil {
			t.Fatal(err)
		}

		// Subsequent poll with unchanged FAILED pipeline must NOT re-trigger.
		if err := acceptScheduleChangeErr(ctx, e, id, domain.ScheduleChange{RuleID: rule.ID, Action: "check"}); err != nil {
			t.Fatal(err)
		}
		if len(chat.inputs()) != 2 || model.calls.Load() != 0 {
			t.Fatalf("unchanged FAILED pipeline re-triggered: inputs=%d calls=%d", len(chat.inputs()), model.calls.Load())
		}

		// Mixed batch (CI_FAILED + noisy comment) sends ONLY the comment to TriggerModel and still wakes with CI_FAILED.
		source.set(domain.SourceSnapshot{
			Head:      "a",
			Published: []string{"old", "ci:gh:check:1", "ci:gl:p1:2026-01-01T00:05:00Z", "ci:gh:check:2", "c-noise"},
			Text: map[string]string{
				"ci:gh:check:2": "CI_FAILED GitHub check lint (FAILURE)",
				"c-noise":       "later",
			},
			Versions: []domain.ScheduleVersion{
				{ID: "ci:gh:check:2", State: domain.ScheduleVersionCIFailed},
				{ID: "c-noise", State: "COMMENTED"},
			},
		}, nil)
		if err := acceptScheduleChangeErr(ctx, e, id, domain.ScheduleChange{RuleID: rule.ID, Action: "check"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 4*time.Second, "woken on mixed CI + noise", func() bool { return len(chat.inputs()) == 3 })
		if model.calls.Load() != 1 {
			t.Fatalf("mixed batch TriggerModel calls = %d, want 1", model.calls.Load())
		}
		view, err := e.SessionSchedules(ctx, id)
		if err != nil || len(view.Results) == 0 {
			t.Fatalf("SessionSchedules: %v %+v", err, view)
		}
		if got := view.Results[0].Versions; len(got) != 1 || got[0].ID != "ci:gh:check:2" {
			t.Fatalf("mixed batch kept wrong versions: %+v", got)
		}
		if err := chat.completeLatestTurn(ctx, "Analyzed lint"); err != nil {
			t.Fatal(err)
		}

		// Mixed batch where TriggerModel fails (returns ambiguous) must STILL wake with CI_FAILED
		// and leave the unclassified comment unseen so the next poll retries it once classification recovers.
		source.set(domain.SourceSnapshot{
			Head:      "a",
			Published: []string{"old", "ci:gh:check:1", "ci:gl:p1:2026-01-01T00:05:00Z", "ci:gh:check:2", "c-noise", "ci:gh:check:3", "c-ambig"},
			Text: map[string]string{
				"ci:gh:check:3": "CI_FAILED GitHub check integration (TIMED_OUT)",
				"c-ambig":       "ambiguous",
			},
			Versions: []domain.ScheduleVersion{
				{ID: "ci:gh:check:3", State: domain.ScheduleVersionCIFailed},
				{ID: "c-ambig", State: "COMMENTED"},
			},
		}, nil)
		if err := acceptScheduleChangeErr(ctx, e, id, domain.ScheduleChange{RuleID: rule.ID, Action: "check"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 4*time.Second, "woken on CI despite classifier failure", func() bool { return len(chat.inputs()) == 4 })
		if model.calls.Load() != 2 {
			t.Fatalf("expected 2 TriggerModel calls total, got %d", model.calls.Load())
		}
		view, err = e.SessionSchedules(ctx, id)
		if err != nil || len(view.Results) == 0 {
			t.Fatalf("SessionSchedules: %v %+v", err, view)
		}
		if got := view.Results[0].Versions; len(got) != 1 || got[0].ID != "ci:gh:check:3" {
			t.Fatalf("mixed failing-classifier batch delivered wrong versions: %+v", got)
		}
		if err := chat.completeLatestTurn(ctx, "Done"); err != nil {
			t.Fatal(err)
		}

		// Classifier recovers: the very next poll retries c-ambig and delivers it WITHOUT re-delivering ci:gh:check:3.
		model.acceptAmbiguous.Store(true)
		if err := acceptScheduleChangeErr(ctx, e, id, domain.ScheduleChange{RuleID: rule.ID, Action: "check"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 4*time.Second, "unclassified comment retried and delivered after recovery", func() bool { return len(chat.inputs()) == 5 })
		if model.calls.Load() != 3 {
			t.Fatalf("expected 3 TriggerModel calls total after retry, got %d", model.calls.Load())
		}
		view, err = e.SessionSchedules(ctx, id)
		if err != nil || len(view.Results) == 0 {
			t.Fatalf("SessionSchedules after retry: %v %+v", err, view)
		}
		if got := view.Results[0].Versions; len(got) != 1 || got[0].ID != "c-ambig" {
			t.Fatalf("recovered poll delivered wrong versions (must be only c-ambig, not ci:gh:check:3): %+v", got)
		}
		gotRecoveredTurn := chat.inputs()[4].Text
		if !strings.Contains(gotRecoveredTurn, "Review discussion event") || strings.Contains(gotRecoveredTurn, "ci:gh:check:3") {
			t.Fatalf("unexpected recovered comment wake message: %s", gotRecoveredTurn)
		}
		if err := chat.completeLatestTurn(ctx, "Done recovered"); err != nil {
			t.Fatal(err)
		}

		// Mixed batch (substantive comment + CI_FAILED) delivers both in original order with mixed prompt.
		source.set(domain.SourceSnapshot{
			Head:      "a",
			Published: []string{"old", "ci:gh:check:1", "ci:gl:p1:2026-01-01T00:05:00Z", "ci:gh:check:2", "c-noise", "ci:gh:check:3", "c-ambig", "c-sub", "ci:gh:check:4"},
			Text: map[string]string{
				"c-sub":         "fix tests",
				"ci:gh:check:4": "CI_FAILED GitHub check build (FAILURE)",
			},
			Versions: []domain.ScheduleVersion{
				{ID: "c-sub", State: "COMMENTED"},
				{ID: "ci:gh:check:4", State: domain.ScheduleVersionCIFailed},
			},
		}, nil)
		if err := acceptScheduleChangeErr(ctx, e, id, domain.ScheduleChange{RuleID: rule.ID, Action: "check"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 4*time.Second, "woken on substantive comment + CI", func() bool { return len(chat.inputs()) == 6 })
		if model.calls.Load() != 4 {
			t.Fatalf("expected 4 TriggerModel calls total, got %d", model.calls.Load())
		}
		view, err = e.SessionSchedules(ctx, id)
		if err != nil || len(view.Results) == 0 {
			t.Fatalf("SessionSchedules: %v %+v", err, view)
		}
		if got := view.Results[0].Versions; len(got) != 2 || got[0].ID != "c-sub" || got[1].ID != "ci:gh:check:4" {
			t.Fatalf("mixed substantive+CI wrong order/items: %+v", got)
		}
		gotMixedTurn := chat.inputs()[5].Text
		if !strings.Contains(gotMixedTurn, "Review discussion and CI failure event") {
			t.Fatalf("expected mixed guidance, got: %s", gotMixedTurn)
		}
		if err := chat.completeLatestTurn(ctx, "Done mixed"); err != nil {
			t.Fatal(err)
		}
	})
}

type fakePiTrace struct {
	Args     []string `json:"args,omitempty"`
	Type     string   `json:"type"`
	Provider string   `json:"provider,omitempty"`
	ModelID  string   `json:"modelId,omitempty"`
	Level    string   `json:"level,omitempty"`
	Message  string   `json:"message,omitempty"`
}

func readFakePiTraces(t *testing.T, path string) []fakePiTrace {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pi trace: %v", err)
	}
	var out []fakePiTrace
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var item fakePiTrace
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatalf("unmarshal pi trace %q: %v", line, err)
		}
		out = append(out, item)
	}
	return out
}

func runFakePiOneShotRPC() {
	tracePath := os.Getenv("ZAVOD_TEST_FAKE_PI_TRACE")
	record := func(entry fakePiTrace) {
		if tracePath == "" {
			return
		}
		f, err := os.OpenFile(tracePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		defer func() { _ = f.Close() }()
		raw, _ := json.Marshal(entry)
		_, _ = fmt.Fprintln(f, string(raw))
	}
	emit := func(v any) {
		raw, _ := json.Marshal(v)
		_, _ = fmt.Fprintln(os.Stdout, string(raw))
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var req struct {
			ID       string `json:"id"`
			Type     string `json:"type"`
			Provider string `json:"provider"`
			ModelID  string `json:"modelId"`
			Level    string `json:"level"`
			Message  string `json:"message"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			continue
		}
		record(fakePiTrace{
			Args:     os.Args[1:],
			Type:     req.Type,
			Provider: req.Provider,
			ModelID:  req.ModelID,
			Level:    req.Level,
			Message:  req.Message,
		})
		emit(map[string]any{"type": "response", "id": req.ID, "command": req.Type, "success": true})
		if req.Type == "prompt" {
			reply := "UNKNOWN"
			switch {
			case strings.Contains(req.Message, `["later"]`):
				reply = "[]"
			case strings.Contains(req.Message, `["fix tests"]`):
				reply = "[1]"
			}
			emit(map[string]any{
				"type": "message_end",
				"message": map[string]any{
					"role":       "assistant",
					"content":    []map[string]any{{"type": "text", "text": reply}},
					"stopReason": "stop",
				},
			})
			emit(map[string]any{"type": "agent_end", "messages": []any{}})
			return
		}
	}
}

func TestDiscussionFromUserMessage(t *testing.T) {
	ctx := t.Context()
	model := &discussionDriver{scriptedDriver: newGuardedScheduleDriver()}
	st, e, _, source, id := reviewChat(t, model.scriptedDriver, model)
	const target = "https://gitlab.com/org/app/-/merge_requests/531"
	if _, err := e.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: "Watch comments", Mode: domain.InputModeSend}); err != nil {
		t.Fatal(err)
	}
	links := []domain.ChangeRequest{
		{Provider: domain.ForgeProviderGitLab, Host: "gitlab.com", RepoPath: "org/app", Number: 530, Source: domain.ChangeRequestSourceBranch, State: domain.ChangeRequestStateClosed},
		{Provider: domain.ForgeProviderGitLab, Host: "gitlab.com", RepoPath: "org/app", Number: 531, Source: domain.ChangeRequestSourceMessage, State: domain.ChangeRequestStateOpen},
	}
	if _, _, err := st.UpsertSessionChangeRequests(ctx, id, links); err != nil {
		t.Fatal(err)
	}
	view, err := e.OwnSchedules(ctx, id, nil)
	if err != nil || !slices.Equal(view.DiscussionTargets, []string{reviewURL, target}) || !slices.Equal(view.ReviewTargets, []string{reviewURL}) {
		t.Fatalf("discussion targets %v, review targets %v, err %v", view.DiscussionTargets, view.ReviewTargets, err)
	}
	proposal := domain.ScheduleChange{Action: "propose_discussion", ExpectedSeq: view.Seq, Spec: &domain.ScheduleSpec{ReviewURL: target}}
	saved, err := e.OwnSchedules(ctx, id, &proposal)
	if err != nil || len(saved.Rules) != 1 || saved.Rules[0].State != domain.SchedulePaused || source.reads.Load() != 0 {
		t.Fatalf("proposal: %v %+v", err, saved.Rules)
	}
	accept := domain.ScheduleChange{Action: "accept_discussion", ExpectedSeq: saved.Seq, RuleID: saved.Rules[0].ID, Spec: &domain.ScheduleSpec{Discussion: "work", ReviewURL: target}}
	if err := acceptScheduleChangeErr(ctx, e, id, accept); err != nil || source.reads.Load() == 0 {
		t.Fatalf("accept discussion: %v, reads %d", err, source.reads.Load())
	}
}

func TestDiscussionFromBranchAndActionAndCleanCompletionOnMerge(t *testing.T) {
	ctx := t.Context()
	model := &discussionDriver{scriptedDriver: newGuardedScheduleDriver()}
	st, e, _, source, id := reviewChat(t, model.scriptedDriver, model)
	const (
		closedBranch = "https://gitlab.com/org/app/-/merge_requests/530"
		openBranch   = "https://gitlab.com/org/app/-/merge_requests/532"
		draftBranch  = "https://gitlab.com/org/app/-/merge_requests/533"
		actionMR     = "https://gitlab.com/org/app/-/merge_requests/534"
		legacyEvent  = "https://gitlab.com/org/app/-/merge_requests/535"
	)
	if _, err := e.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: "Watch MR", Mode: domain.InputModeSend}); err != nil {
		t.Fatal(err)
	}
	links := []domain.ChangeRequest{
		{Provider: domain.ForgeProviderGitLab, Host: "gitlab.com", RepoPath: "org/app", Number: 530, Source: domain.ChangeRequestSourceBranch, State: domain.ChangeRequestStateClosed},
		{Provider: domain.ForgeProviderGitLab, Host: "gitlab.com", RepoPath: "org/app", Number: 532, Source: domain.ChangeRequestSourceBranch, State: domain.ChangeRequestStateOpen},
		{Provider: domain.ForgeProviderGitLab, Host: "gitlab.com", RepoPath: "org/app", Number: 533, Source: domain.ChangeRequestSourceBranch, State: domain.ChangeRequestStateDraft},
		{Provider: domain.ForgeProviderGitLab, Host: "gitlab.com", RepoPath: "org/app", Number: 534, Source: domain.ChangeRequestSourceAction, State: domain.ChangeRequestStateUnknown},
		{Provider: domain.ForgeProviderGitLab, Host: "gitlab.com", RepoPath: "org/app", Number: 535, Source: domain.ChangeRequestSourceEvent, State: domain.ChangeRequestStateOpen},
	}
	if _, _, err := st.UpsertSessionChangeRequests(ctx, id, links); err != nil {
		t.Fatal(err)
	}
	view, err := e.OwnSchedules(ctx, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantTargets := []string{reviewURL, openBranch, draftBranch, actionMR}
	if !slices.Equal(view.DiscussionTargets, wantTargets) {
		t.Fatalf("discussion targets = %v, want %v", view.DiscussionTargets, wantTargets)
	}
	for _, rejected := range []string{closedBranch, legacyEvent} {
		prop := domain.ScheduleChange{Action: "propose_discussion", ExpectedSeq: view.Seq, Spec: &domain.ScheduleSpec{ReviewURL: rejected}}
		if _, err := e.OwnSchedules(ctx, id, &prop); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("expected ErrForbidden for %s, got %v", rejected, err)
		}
	}

	// Propose and accept an open branch MR, then ensure an action MR can also be proposed.
	proposal := domain.ScheduleChange{Action: "propose_discussion", ExpectedSeq: view.Seq, Spec: &domain.ScheduleSpec{ReviewURL: openBranch}}
	saved, err := e.OwnSchedules(ctx, id, &proposal)
	if err != nil || len(saved.Rules) != 1 || saved.Rules[0].State != domain.SchedulePaused || source.reads.Load() != 0 {
		t.Fatalf("branch proposal: %v %+v", err, saved.Rules)
	}
	accept := domain.ScheduleChange{Action: "accept_discussion", ExpectedSeq: saved.Seq, RuleID: saved.Rules[0].ID, Spec: &domain.ScheduleSpec{Discussion: "work", ReviewURL: openBranch}}
	if err := acceptScheduleChangeErr(ctx, e, id, accept); err != nil || source.reads.Load() == 0 {
		t.Fatalf("accept branch discussion: %v, reads %d", err, source.reads.Load())
	}

	afterAccept, err := e.OwnSchedules(ctx, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	actionProp := domain.ScheduleChange{Action: "propose_discussion", ExpectedSeq: afterAccept.Seq, Spec: &domain.ScheduleSpec{ReviewURL: actionMR}}
	if savedAction, err := e.OwnSchedules(ctx, id, &actionProp); err != nil || len(savedAction.Rules) != 2 {
		t.Fatalf("action proposal: %v %+v", err, savedAction.Rules)
	}

	// Even if CRQ refresh marks the watched branch MR as merged before the next
	// watch poll, the active watch must still query and transition to completed
	// rather than failing with unavailable.
	merged := domain.ChangeRequest{Provider: domain.ForgeProviderGitLab, Host: "gitlab.com", RepoPath: "org/app", Number: 532, Source: domain.ChangeRequestSourceBranch, State: domain.ChangeRequestStateMerged}
	if _, _, err := st.UpsertSessionChangeRequests(ctx, id, []domain.ChangeRequest{merged}); err != nil {
		t.Fatal(err)
	}
	source.set(domain.SourceSnapshot{Closed: true, Head: "deadbeef"}, nil)
	cur, err := e.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := acceptScheduleChangeErr(ctx, e, id, domain.ScheduleChange{Action: "check", ExpectedSeq: cur.Seq, RuleID: saved.Rules[0].ID}); err != nil {
		t.Fatalf("check merged branch watch: %v", err)
	}
	finalView, err := e.SessionSchedules(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	rule, ok := finalView.Rule(saved.Rules[0].ID)
	if !ok || rule.State != domain.ScheduleCompleted {
		t.Fatalf("expected watched branch MR to complete cleanly after merge, got %+v (ok=%v)", rule, ok)
	}
}
