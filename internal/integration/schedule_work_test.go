package integration_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/forge"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func TestScheduleWorkInOriginalSession(t *testing.T) {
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
	source := &mutableWatchSources{Client: client, snap: domain.SourceSnapshot{Head: "a"}}
	drv := newGuardedAnalysisDriver().scriptedDriver
	drv.name = "codex"
	eng, err := engine.New(engine.Config{Store: st, Forge: source, Drivers: map[string]domain.HarnessDriver{"codex": drv}, ProcessKiller: &recordingKiller{}})
	if err != nil {
		t.Fatal(err)
	}
	if err = eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Review", Harness: "codex", ModelID: "gpt-5.4"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	const url = "https://github.com/acme/app/pull/42"
	if _, _, err = st.SetSessionChangeRequestLink(ctx, id, domain.ChangeRequest{
		Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "acme/app", Number: 42, URL: url,
	}, true); err != nil {
		t.Fatal(err)
	}
	send := func(text string) {
		t.Helper()
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: text, Mode: domain.InputModeSend}); err != nil {
			t.Fatal(err)
		}
	}
	current := func() domain.Session {
		t.Helper()
		s, err := st.GetSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	const instruction = "Explain the review using our billing agreement."
	req := domain.ScheduleChange{Action: "wait", Spec: &domain.ScheduleSpec{Reason: instruction, ReviewURL: url}}
	if _, err = eng.OwnSchedules(ctx, id, &req); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("idle agent: %v", err)
	}
	send(instruction)
	chat := drv.latestSession(id)
	finish := func() {
		t.Helper()
		if err := chat.completeLatestTurn(ctx, "Done"); err != nil {
			t.Fatal(err)
		}
	}
	info, err := eng.OwnSchedules(ctx, id, nil)
	if err != nil || len(info.ReviewTargets) != 1 {
		t.Fatalf("initial targets: %+v, %v", info, err)
	}
	req.ExpectedSeq = info.Seq
	resp, err := eng.OwnSchedules(ctx, id, &req)
	if err != nil || len(resp.Rules) != 1 {
		t.Fatalf("registration: %+v, %v", resp, err)
	}
	rule := resp.Rules[0]
	if current().SnoozeIndefinite || rule.NextAt != nil {
		t.Fatal("premature snooze or synthetic deadline")
	}
	finish()
	before := current()
	if !before.SnoozeIndefinite || before.NativeSessionID == "" {
		t.Fatalf("missing snooze or history: %+v", before)
	}
	change := func(action string) {
		t.Helper()
		if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: action, RuleID: rule.ID}); err != nil {
			t.Fatal(action, err)
		}
	}
	publish := func(key string) {
		source.set(domain.SourceSnapshot{Head: "a", Published: []string{key}, Versions: []domain.ScheduleVersion{{ID: key, State: "COMMENTED"}}}, nil)
		change("check")
	}
	send("My own turn")
	publish("review-1")
	if len(chat.inputs()) != 2 {
		t.Fatal("steered a busy turn")
	}
	finish()
	waitUntil(t, 6*time.Second, "review after manual turn", func() bool { return len(chat.inputs()) == 3 })
	text := chat.inputs()[2].Text
	for _, want := range []string{instruction, url, "review-1"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
	finish()
	change("check")
	if after := current(); after.SnoozeIndefinite || after.NativeSessionID != before.NativeSessionID || after.Analysis != nil || drv.startCount.Load() != 1 || len(chat.inputs()) != 3 {
		t.Fatalf("did not reuse the conversation exactly once: %+v", after)
	}
	send("Manual turn before cancellation")
	publish("review-2")
	change("cancel")
	finish()
	page, err := eng.SessionSchedules(ctx, id)
	if err != nil || len(page.Results) != 1 || page.Results[0].TargetSessionID != id || page.Results[0].Analysis == nil || page.Results[0].Analysis.Status != "completed" || len(chat.inputs()) != 4 || page.Rules[0].State != domain.ScheduleCancelled {
		t.Fatalf("unexpected delivery after cancel: %+v, %v", page, err)
	}

	// The same agent can schedule a timed follow-up. Only the registered
	// turn may put the chat to sleep. Completion is distinct from delivery.
	send("Run the tests later")
	timer, err := eng.OwnSchedules(ctx, id, &domain.ScheduleChange{Action: "wait", ExpectedSeq: page.Seq, Spec: &domain.ScheduleSpec{
		At: time.Now().UTC().Add(3 * time.Second).Format("2006-01-02T15:04:05"), Zone: "UTC", Reason: "Run the tests",
	}})
	if err != nil || len(timer.Rules) == 0 || timer.Rules[0].Continuation != "here" {
		t.Fatalf("register timer: %+v, %v", timer, err)
	}
	finish()
	waitUntil(t, 7*time.Second, "timer in original session", func() bool { return len(chat.inputs()) == 6 })
	if !strings.Contains(chat.inputs()[5].Text, "Run the tests") || current().SnoozeIndefinite {
		t.Fatal("timer did not wake the original conversation")
	}
	page, err = eng.SessionSchedules(ctx, id)
	if err != nil || len(page.Results) != 2 || page.Results[0].Trigger != "continuation" || page.Rules[0].State != domain.ScheduleCompleted {
		t.Fatalf("timer receipt: %+v, %v", page, err)
	}
	dismiss := domain.ScheduleChange{Action: "dismiss", RuleID: timer.Rules[0].ID, ResultSeq: page.Results[0].Seq}
	if err = acceptScheduleChangeErr(ctx, eng, id, dismiss); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("dismiss before completion: %v", err)
	}
	finish()
	if err = acceptScheduleChangeErr(ctx, eng, id, dismiss); err != nil {
		t.Fatal(err)
	}
	if s := current(); s.SnoozeIndefinite || s.NativeSessionID != before.NativeSessionID || len(chat.inputs()) != 6 {
		t.Fatalf("unexpected re-snooze or duplicate delivery: %+v", s)
	}
}

func TestReminderWakesWithoutStartingAgent(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	drv := newScriptedDriver("agy")
	eng, err := engine.New(engine.Config{Store: st, Drivers: map[string]domain.HarnessDriver{"agy": drv}})
	if err != nil {
		t.Fatal(err)
	}
	if err = eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Reminder", Harness: "agy"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	if _, err = eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, Snooze: &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever}}); err != nil {
		t.Fatal(err)
	}
	if err = acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "enable"}); err != nil {
		t.Fatal(err)
	}
	if err = acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "create", Spec: &domain.ScheduleSpec{
		At: time.Now().UTC().Add(2 * time.Second).Format("2006-01-02T15:04:05"), Zone: "UTC", Reason: "Remind me",
	}}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "reminder", func() bool {
		s, err := st.GetShellSession(ctx, "", id)
		return err == nil && s.ScheduleAlert == domain.ScheduleReminder
	})
	s, err := st.GetSession(ctx, id)
	if err != nil || s.SnoozeIndefinite || drv.startCount.Load() != 0 {
		t.Fatalf("reminder did not just wake its owner: %+v, %v", s, err)
	}
}
