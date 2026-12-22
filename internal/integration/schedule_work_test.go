package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/forge"
	"github.com/kaktusss123/zavod-next/internal/store"
)

const reviewURL = "https://github.com/acme/app/pull/42"

func newReviewChat(t *testing.T) (*store.Store, *engine.Engine, *scriptedDriver, *mutableWatchSources, string) {
	t.Helper()
	return reviewChat(t, newGuardedScheduleDriver(), nil)
}

func reviewChat(t *testing.T, drv *scriptedDriver, model domain.HarnessDriver) (*store.Store, *engine.Engine, *scriptedDriver, *mutableWatchSources, string) {
	t.Helper()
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
	source := &mutableWatchSources{Client: client, snap: domain.SourceSnapshot{Head: "a"}}
	if model == nil {
		model = drv
	}
	drv.name = "codex"
	eng, err := engine.New(engine.Config{Store: st, Forge: source, Drivers: map[string]domain.HarnessDriver{"codex": model}, ProcessKiller: &recordingKiller{}})
	if err != nil {
		t.Fatal(err)
	}
	if err = eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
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
	return st, eng, drv, source, id
}

func TestAgentCannotResumeOnLocalGit(t *testing.T) {
	ctx := t.Context()
	st, eng, _, _, id := newReviewChat(t)
	project, _, err := st.AttachProject(ctx, id, domain.ProjectRef{Name: "app", Kind: domain.ProjectKindRepo, CanonicalPath: t.TempDir()}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: "Watch this branch", Mode: domain.InputModeSend}); err != nil {
		t.Fatal(err)
	}
	before, err := eng.OwnSchedules(ctx, id, nil)
	if err != nil || len(before.GitTargets) != 1 {
		t.Fatalf("Git target: %v, %v", before.GitTargets, err)
	}
	for _, spec := range []domain.ScheduleSpec{
		{BindingID: project.BindingID},
		{BindingID: project.BindingID, ReviewURL: reviewURL},
		{BindingID: project.BindingID, Daily: true, Zone: "UTC", At: "12:00"},
	} {
		change := domain.ScheduleChange{Action: "run_agent", ExpectedSeq: before.Seq, Spec: &spec}
		if _, err := eng.OwnSchedules(ctx, id, &change); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("unexpected result for %+v: %v", spec, err)
		}
	}
	after, err := eng.SessionSchedules(ctx, id)
	if err != nil || after.Seq != before.Seq || len(after.Rules) != 0 || !after.Unconfigured {
		t.Fatalf("rejected request changed the session: %+v, %v", after, err)
	}
}

func TestBranchReviewNeedsConfirmation(t *testing.T) {
	ctx := t.Context()
	st, eng, _, _, _ := newReviewChat(t)
	sess, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Branch", Harness: "codex", ModelID: "gpt-5.4"})
	if err != nil {
		t.Fatal(err)
	}
	id := sess.Session.ID
	if _, err = eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: "Watch this PR", Mode: domain.InputModeSend}); err != nil {
		t.Fatal(err)
	}
	remember := func(number int, source domain.ChangeRequestSource, state domain.ChangeRequestState) {
		t.Helper()
		item := domain.ChangeRequest{Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "acme/app",
			Number: number, Branch: "feature", Source: source, State: state, URL: "https://github.com/unrelated/example/pull/9"}
		if _, _, err := st.UpsertSessionChangeRequests(ctx, id, []domain.ChangeRequest{item}); err != nil {
			t.Fatal(err)
		}
	}
	read := func() domain.SessionSchedules {
		t.Helper()
		v, err := eng.OwnSchedules(ctx, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	remember(40, domain.ChangeRequestSourceMessage, domain.ChangeRequestStateOpen)
	remember(41, domain.ChangeRequestSourceBranch, domain.ChangeRequestStateMerged)
	remember(42, domain.ChangeRequestSourceBranch, domain.ChangeRequestStateOpen)
	v := read()
	if !slices.Equal(v.ReviewCandidates, []string{reviewURL}) || len(v.ReviewTargets) != 0 {
		t.Fatalf("single candidate: %v, targets: %v", v.ReviewCandidates, v.ReviewTargets)
	}
	register := &domain.ScheduleChange{Action: "run_agent", ExpectedSeq: v.Seq, Spec: &domain.ScheduleSpec{Reason: "Run tests", ReviewURL: reviewURL}}
	if _, err := eng.OwnSchedules(ctx, id, register); err == nil {
		t.Fatal("unconfirmed candidate accepted")
	}
	remember(43, domain.ChangeRequestSourceBranch, domain.ChangeRequestStateDraft)
	v = read()
	if len(v.ReviewCandidates) != 2 || len(v.ReviewTargets) != 0 || len(v.Rules) != 0 {
		t.Fatalf("ambiguous choice: %+v", v)
	}
	if _, err := eng.SetSessionChangeRequestLink(ctx, id, reviewURL, true); err != nil {
		t.Fatal(err)
	}
	v = read()
	if !slices.Equal(v.ReviewCandidates, []string{"https://github.com/acme/app/pull/43"}) || !slices.Equal(v.ReviewTargets, []string{reviewURL}) {
		t.Fatalf("after selection: %v, targets: %v", v.ReviewCandidates, v.ReviewTargets)
	}
	register.ExpectedSeq = v.Seq
	if v, err = eng.OwnSchedules(ctx, id, register); err != nil || len(v.Rules) != 1 || v.Rules[0].Spec.ReviewURL != reviewURL {
		t.Fatalf("confirmed review registration: %v, %v", v.Rules, err)
	}
}

func TestReviewNotificationAfterRegistration(t *testing.T) {
	for _, mode := range []string{"normal", "early", "two", "disabled", "queued", "unavailable", "operator", "reviewed", "missing"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			st, eng, drv, source, id := newReviewChat(t)
			send := func(mode domain.InputMode) {
				t.Helper()
				if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: "Remind me", Mode: mode}); err != nil {
					t.Fatal(err)
				}
			}
			send(domain.InputModeSend)
			chat := drv.latestSession(id)
			session := func() domain.Session {
				t.Helper()
				s, err := st.GetSession(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			req := domain.ScheduleChange{Action: "watch", Spec: &domain.ScheduleSpec{Reason: "Remind me", ReviewURL: reviewURL}}
			at := time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04:05")
			conditional := mode == "reviewed" || mode == "missing"
			if conditional {
				req.Action, req.Spec.At, req.Spec.Zone = "create", time.Now().UTC().Add(3*time.Second).Format("2006-01-02T15:04:05"), "UTC"
				if mode == "reviewed" {
					source.set(domain.SourceSnapshot{Head: "a", Versions: []domain.ScheduleVersion{{ID: "existing"}}}, nil)
				}
			}
			if mode == "unavailable" {
				source.set(domain.SourceSnapshot{}, domain.ErrNotFound)
			}
			if mode == "operator" {
				if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "enable"}); err != nil {
					t.Fatal(err)
				}
				if err := acceptScheduleChangeErr(ctx, eng, id, req); err != nil {
					t.Fatal(err)
				}
			} else {
				req.Spec.Reason = ""
				saved, err := eng.OwnSchedules(ctx, id, &req)
				if (err != nil) != (mode == "unavailable") {
					t.Fatalf("registration: %v", err)
				}
				if err == nil && (len(saved.Rules) != 1 || saved.Rules[0].Spec.Reason != "Remind me") {
					t.Fatalf("reminder did not retain the user message: %+v", saved.Rules)
				}
			}
			publish := func() {
				t.Helper()
				waitUntil(t, 4*time.Second, "initial poll before publishing a review", func() bool { return source.reads.Load() >= 2 })
				info, err := eng.SessionSchedules(ctx, id)
				if err != nil || len(info.Rules) != 1 || info.Rules[0].Work != nil {
					t.Fatalf("notification: %+v, %v", info.Rules, err)
				}
				source.set(domain.SourceSnapshot{Head: "a", Published: []string{"r1"}, Versions: []domain.ScheduleVersion{{ID: "r1"}}}, nil)
				if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "check", RuleID: info.Rules[0].ID}); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "early" || mode == "two" {
				publish()
			}
			if mode == "two" {
				// A second reminder must not hide a result that arrived during registration.
				info, err := eng.OwnSchedules(ctx, id, nil)
				if err != nil {
					t.Fatal(err)
				}
				_, err = eng.OwnSchedules(ctx, id, &domain.ScheduleChange{Action: "create", ExpectedSeq: info.Seq,
					Spec: &domain.ScheduleSpec{Reason: "Later", Zone: "UTC", At: at}})
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode == "queued" {
				send(domain.InputModeQueue)
			}
			before := session()
			if before.SnoozeIndefinite {
				t.Fatal("registration hid the active turn")
			}
			if err := chat.completeLatestTurn(ctx, "Done"); err != nil {
				t.Fatal(err)
			}
			if session().SnoozeIndefinite != (mode == "normal" || mode == "disabled" || conditional) {
				t.Fatal("wrong visibility after the registration turn")
			}
			if conditional {
				waitUntil(t, 6*time.Second, "conditional review check", func() bool { return !session().SnoozeIndefinite })
				info, err := eng.SessionSchedules(ctx, id)
				card, cardErr := st.GetShellSession(ctx, "", id)
				want := ""
				if mode == "missing" {
					want = domain.ScheduleMissing
				}
				if err != nil || cardErr != nil || len(info.Results) != 1 || info.Results[0].Outcome != mode ||
					info.Rules[0].State != domain.ScheduleCompleted || info.Rules[0].Watch != nil ||
					card.ScheduleAlert != want || source.reads.Load() != 1 || len(chat.inputs()) != 1 {
					t.Fatalf("conditional review: %+v, card=%q, %v / %v", info, card.ScheduleAlert, err, cardErr)
				}
			}
			if mode == "disabled" {
				if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "disable"}); err != nil {
					t.Fatal(err)
				}
				if session().SnoozeIndefinite {
					t.Fatal("disabling the only reminder stranded the chat")
				}
			}
			if mode == "normal" {
				publish()
			}
			if mode == "normal" || mode == "early" {
				s := session()
				info, err := eng.SessionSchedules(ctx, id)
				if err != nil || s.SnoozeIndefinite || s.NativeSessionID != before.NativeSessionID || len(chat.inputs()) != 1 ||
					len(info.Results) != 1 || info.Results[0].Execution != nil || info.Results[0].Outcome != domain.ScheduleChanged {
					t.Fatalf("expected a free signal in the original chat: %+v, %v", info.Results, err)
				}
			}
		})
	}
}

func TestScheduleCardWaitIsIndependentOfSubscriptions(t *testing.T) {
	ctx := t.Context()
	st, eng, drv, _, id := newReviewChat(t)
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(),
		Mode: domain.InputModeSend, Text: "Two tasks"}); err != nil {
		t.Fatal(err)
	}
	card := func() domain.SessionSummary {
		t.Helper()
		c, err := st.GetShellSession(ctx, "", id)
		if err != nil || c.Schedule == nil {
			t.Fatalf("missing schedule summary: %+v, %v", c, err)
		}
		return c
	}
	now := time.Now().UTC().Truncate(time.Second)
	deadline := now.Add(2 * time.Hour)
	first, err := eng.OwnSchedules(ctx, id, &domain.ScheduleChange{Action: "watch", Spec: &domain.ScheduleSpec{
		ReviewURL: reviewURL, Reason: "Watch", Zone: "UTC", At: deadline.Format("2006-01-02T15:04:05"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.OwnSchedules(ctx, id, &domain.ScheduleChange{Action: "run_agent", ExpectedSeq: first.Seq,
		Spec: &domain.ScheduleSpec{Reason: "Check the build", Zone: "UTC", At: now.Add(time.Hour).Format("15:04:05"), Daily: true}})
	if err != nil {
		t.Fatal(err)
	}
	if card().Schedule.Waiting {
		t.Fatal("a subscription hid an active turn")
	}
	if err := drv.latestSession(id).completeLatestTurn(ctx, "Done"); err != nil {
		t.Fatal(err)
	}
	if c := card().Schedule; c.Count != 2 || c.Automatic != 1 || c.Kind != "review" ||
		c.Target != "42" || !c.Waiting || c.NextAt == nil || !c.NextAt.Equal(deadline) {
		t.Fatalf("wrong condition or exposed poll time: %+v", c)
	}
	// The registrations above stay active, but they do not describe a new wait.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(),
		Mode: domain.InputModeSend, Text: "Report each morning"}); err != nil {
		t.Fatal(err)
	}
	state, err := eng.OwnSchedules(ctx, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	morning := now.Add(30 * time.Minute).Format("15:04:05")
	if _, err := eng.OwnSchedules(ctx, id, &domain.ScheduleChange{Action: "create", ExpectedSeq: state.Seq,
		Spec: &domain.ScheduleSpec{Reason: "Morning", Zone: "UTC", At: morning, Daily: true}}); err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(id).completeLatestTurn(ctx, "Scheduled"); err != nil {
		t.Fatal(err)
	}
	if c := card().Schedule; !c.Waiting || c.Count != 3 || c.Kind != "timer" || c.DailyAt != morning ||
		c.NextAt == nil || !c.NextAt.Equal(now.Add(30*time.Minute)) {
		t.Fatalf("an older watch masked the current wait: %+v", c)
	}
	ruleID := first.Rules[0].ID
	for _, mode := range []domain.SessionSnoozeMode{domain.SessionSnoozeModeNone, domain.SessionSnoozeModeForever} {
		if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, Snooze: &domain.SessionSnoozePatch{Mode: mode}}); err != nil {
			t.Fatal(err)
		}
		if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "check", RuleID: ruleID}); err != nil {
			t.Fatal(err)
		}
		c := card()
		if c.Schedule.Waiting || c.Schedule.Count != 3 || c.SnoozeIndefinite != (mode == domain.SessionSnoozeModeForever) {
			t.Fatalf("a silent poll overrode %s: %+v", mode, c)
		}
	}
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "pause", RuleID: ruleID}); err != nil {
		t.Fatal(err)
	}
	if c := card(); !c.SnoozeIndefinite || c.Schedule.Count != 2 || c.Schedule.Kind != "timer" || c.Schedule.DailyAt != morning {
		t.Fatalf("pausing a subscription changed a manual snooze: %+v", c)
	}
}

func TestReviewRegistrationRechecksInputAfterSourceRead(t *testing.T) {
	ctx := t.Context()
	_, eng, drv, source, id := newReviewChat(t)
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(),
		Text: "Fix the review and commit", Mode: domain.InputModeSend}); err != nil {
		t.Fatal(err)
	}
	turn := drv.latestSession(id).inputs()[0].TurnID
	source.beforeReview = func() {
		text := "Only run tests. Do not commit."
		if _, err := eng.SteerSession(ctx, domain.SteerSessionCmd{SessionID: id, CommandID: uuid.NewString(),
			ExpectedTurnID: turn, Text: &text}); err != nil {
			t.Fatal(err)
		}
	}
	req := &domain.ScheduleChange{Action: "run_agent", Spec: &domain.ScheduleSpec{ReviewURL: reviewURL}}
	if _, err := eng.OwnSchedules(ctx, id, req); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected explicit text after a follow-up, got %v", err)
	}
	info, err := eng.OwnSchedules(ctx, id, nil)
	if err != nil || len(info.Rules) != 0 || len(drv.latestSession(id).inputs()) != 2 {
		t.Fatalf("unexpected registration: %+v, %v", info.Rules, err)
	}
}

func TestScheduleWorkInOriginalSession(t *testing.T) {
	ctx := t.Context()
	st, eng, drv, source, id := newReviewChat(t)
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
	instruction := "Only run tests when the review arrives.\n" + strings.Repeat("Check the full suite. ", 16) + "\nDo not commit or publish."
	req := domain.ScheduleChange{Action: "run_agent", Spec: &domain.ScheduleSpec{ReviewURL: reviewURL}}
	if _, err := eng.OwnSchedules(ctx, id, &req); !errors.Is(err, domain.ErrForbidden) {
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
	if err != nil || !info.Enabled || len(info.ReviewTargets) != 1 {
		t.Fatalf("initial targets: %+v, %v", info, err)
	}
	if op, err := eng.SessionSchedules(ctx, id); err != nil || op.Enabled || !op.Unconfigured || op.Seq != info.Seq {
		t.Fatalf("listing tools changed operator settings: %+v, %v", op, err)
	}
	req.ExpectedSeq = info.Seq
	oversized := req
	oversized.Spec = &domain.ScheduleSpec{Reason: strings.Repeat("a", 4001), ReviewURL: reviewURL}
	if _, err := eng.OwnSchedules(ctx, id, &oversized); !errors.Is(err, domain.ErrBadRequest) || !strings.Contains(err.Error(), "4000") {
		t.Errorf("expected an explicit size error before registration, got %v", err)
	}
	resp, err := eng.OwnSchedules(ctx, id, &req)
	if err != nil || len(resp.Rules) != 1 {
		t.Fatalf("registration: %+v, %v", resp, err)
	}
	rule := resp.Rules[0]
	if rule.Spec.Reason != instruction || req.Spec.Reason != "" {
		t.Fatalf("registration did not return the full instruction: %q", rule.Spec.Reason)
	}
	req.Spec.Reason = instruction
	req.ExpectedSeq = resp.Seq
	if _, err = eng.OwnSchedules(ctx, id, &req); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate wait: %v", err)
	}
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
	if strings.Contains(text, "Explain the impact") || strings.Contains(text, "inline comments") {
		t.Fatalf("delivery imposed work beyond the instruction: %q", text)
	}
	for _, want := range []string{instruction, reviewURL, "review-1"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
	state, err := eng.OwnSchedules(ctx, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The scheduled delivery is a user-role event but not a new user request.
	again := domain.ScheduleChange{Action: "run_agent", ExpectedSeq: state.Seq,
		Spec: &domain.ScheduleSpec{Zone: "UTC", At: "12:00", Daily: true}}
	if _, err := eng.OwnSchedules(ctx, id, &again); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("scheduled input became a new task: %v", err)
	}
	edit := domain.ScheduleChange{Action: "edit", RuleID: rule.ID, ExpectedSeq: state.Seq,
		Spec: &domain.ScheduleSpec{Reason: "Summarize the next review", ReviewURL: reviewURL}}
	if _, err := eng.OwnSchedules(ctx, id, &edit); err != nil {
		t.Errorf("edit while preserving the last result: %v", err)
	}
	state, err = eng.OwnSchedules(ctx, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	next := domain.ScheduleChange{Action: "run_agent", ExpectedSeq: state.Seq,
		Spec: &domain.ScheduleSpec{At: time.Now().UTC().Add(time.Hour).Format("15:04"), Zone: "UTC", Daily: true, Reason: "Check the invoice"}}
	if _, err = eng.OwnSchedules(ctx, id, &next); err != nil {
		t.Fatal(err)
	}
	finish()
	if !current().SnoozeIndefinite {
		t.Error("an earlier result prevented the new wait from snoozing")
	}
	if _, err = eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, Snooze: &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeNone}}); err != nil {
		t.Fatal(err)
	}
	change("check")
	if after := current(); after.SnoozeIndefinite || after.NativeSessionID != before.NativeSessionID || drv.startCount.Load() != 1 || len(chat.inputs()) != 3 {
		t.Fatalf("did not reuse the conversation exactly once: %+v", after)
	}
	send("Manual turn before cancellation")
	publish("review-2")
	change("cancel")
	finish()
	page, err := eng.SessionSchedules(ctx, id)
	if err != nil || len(page.Results) != 1 || page.Results[0].Hidden || page.Results[0].TargetSessionID != id || page.Results[0].Execution == nil || page.Results[0].Execution.Status != "completed" || len(chat.inputs()) != 4 {
		t.Fatalf("unexpected delivery after cancel: %+v, %v", page, err)
	}
	for _, r := range page.Rules {
		if r.ID == rule.ID && r.State != domain.ScheduleCancelled {
			t.Fatalf("cancelled rule state: %v", r.State)
		}
	}
}

func TestScheduleTimerPreservesManualChoices(t *testing.T) {
	t.Run("scheduled turn first", func(t *testing.T) { runTimerWithQueue(t, false) })
	t.Run("revoke before write", func(t *testing.T) { runTimerWithQueue(t, false, "disable") })
	t.Run("re-enable before write", func(t *testing.T) { runTimerWithQueue(t, false, "disable", "enable") })
	t.Run("resume before write", func(t *testing.T) { runTimerWithQueue(t, true, "pause", "resume") })
}

// Hold the reserved turn immediately before the actual driver write.
func holdScheduledWrite(drv *scriptedDriver, prefix string) (<-chan struct{}, chan<- struct{}) {
	reserved := make(chan struct{})
	release := make(chan struct{})
	original := drv.onSend
	drv.onSend = func(s *scriptedSession, ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
		if strings.HasPrefix(input.Text, prefix) {
			close(reserved)
			select {
			case <-release:
			case <-ctx.Done():
				return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: ctx.Err()}
			}
		}
		return original(s, ctx, input, guard)
	}
	return reserved, release
}

func runTimerWithQueue(t *testing.T, daily bool, actions ...string) {
	ctx := t.Context()
	drv := newGuardedScheduleDriver()
	reserved, release := holdScheduledWrite(drv, "Session task: ")
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() { _ = eng.Shutdown(context.Background()); _ = st.Close() }()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Timer", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	if _, err = eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: "Run the tests later", Mode: domain.InputModeSend}); err != nil {
		t.Fatal(err)
	}
	chat := drv.latestSession(id)
	req := domain.ScheduleChange{Action: "run_agent", Spec: &domain.ScheduleSpec{
		At: time.Now().UTC().Add(3 * time.Second).Format("2006-01-02T15:04:05"), Zone: "UTC", Reason: "Run the tests",
	}}
	if daily {
		req.Spec.At = req.Spec.At[11:]
		req.Spec.Daily = true
	}
	timer, err := eng.OwnSchedules(ctx, id, &req)
	if err != nil || len(timer.Rules) == 0 || timer.Rules[0].Continuation != "here" {
		t.Fatalf("register timer: %+v, %v", timer, err)
	}
	until := time.Now().UTC().Add(15 * time.Minute).Truncate(time.Second)
	if _, err = eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, Snooze: &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &until}}); err != nil {
		t.Fatal(err)
	}
	if err = chat.completeLatestTurn(ctx, "Registered"); err != nil {
		t.Fatal(err)
	}
	if s, err := st.GetSession(ctx, id); err != nil || s.SnoozedUntil == nil || !s.SnoozedUntil.Equal(until) {
		t.Errorf("overwrote user snooze: %v, %v", s.SnoozedUntil, err)
	}
	select {
	case <-reserved:
	case <-time.After(7 * time.Second):
		t.Fatal("timer not admitted")
	}
	_, err = eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Mode: domain.InputModeQueue, Text: "Next manual task"})
	for _, action := range actions {
		if err != nil {
			break
		}
		change := domain.ScheduleChange{Action: action}
		if action == "pause" || action == "resume" {
			change.RuleID = timer.Rules[0].ID
		}
		err = acceptScheduleChangeErr(ctx, eng, id, change)
	}
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) > 0 {
		waitUntil(t, 3*time.Second, "manual queue after revoked timer", func() bool { return len(chat.inputs()) == 2 })
		if chat.inputs()[1].Text != "Next manual task" {
			t.Fatal("revoked turn reached the driver")
		}
		return
	}
	waitUntil(t, 3*time.Second, "reserved timer delivery", func() bool { return len(chat.inputs()) == 2 })
	if !strings.Contains(chat.inputs()[1].Text, "Run the tests") {
		t.Fatal("later queue entry overtook timer")
	}
	page, err := eng.SessionSchedules(ctx, id)
	if err != nil || len(page.Results) != 1 || page.Results[0].Trigger != "continuation" || page.Rules[0].State != domain.ScheduleCompleted {
		t.Fatalf("timer receipt: %+v, %v", page, err)
	}
	dismiss := domain.ScheduleChange{Action: "dismiss", RuleID: timer.Rules[0].ID, ResultSeq: page.Results[0].Seq}
	if err = acceptScheduleChangeErr(ctx, eng, id, dismiss); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("dismiss before completion: %v", err)
	}
	if err = chat.completeLatestTurn(ctx, "Done"); err != nil {
		t.Fatal(err)
	}
	if err = acceptScheduleChangeErr(ctx, eng, id, dismiss); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, "manual queue after timer", func() bool { return len(chat.inputs()) == 3 })
	if s, err := st.GetSession(ctx, id); err != nil || s.SnoozeIndefinite || s.SnoozedUntil != nil || chat.inputs()[2].Text != "Next manual task" {
		t.Fatalf("unexpected re-snooze or duplicate delivery: %+v, %v", s, err)
	}
}

func TestWorkingInboxWithoutPi(t *testing.T) {
	for _, action := range []string{"update", "stop", "queue", "revoke", "launch failure", "change model"} {
		t.Run(action, func(t *testing.T) { runWorkingInbox(t, action) })
	}
}

func runWorkingInbox(t *testing.T, action string) {
	ctx := t.Context()
	drv := newGuardedScheduleDriver()
	drv.name = "codex"
	var reserved <-chan struct{}
	var release chan<- struct{}
	var fail engine.FailpointFunc
	if action == "launch failure" {
		started, proceed := make(chan struct{}), make(chan struct{})
		reserved, release = started, proceed
		fail = func(ctx context.Context, point engine.FailpointPoint, _ string) error {
			if point == engine.FailpointAfterRecordLease && drv.startCount.Load() == 2 {
				close(started)
				select {
				case <-proceed:
					return errors.New("item failed to start")
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}
	} else if action != "update" && action != "stop" {
		reserved, release = holdScheduledWrite(drv, "Playbook ")
	}
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, fail)
	defer func() { _ = eng.Shutdown(context.Background()); _ = st.Close() }()
	dir := t.TempDir()
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "zavod-inbox.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title: "Inbox", Harness: "codex", ModelID: "local", PermissionMode: "on-request", ProjectPaths: []string{dir},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	if _, err = eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: "Private history", Mode: domain.InputModeSend}); err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(id).completeLatestTurn(ctx, "Ready"); err != nil {
		t.Fatal(err)
	}
	change := func(c domain.ScheduleChange) domain.SessionSchedules {
		t.Helper()
		if err := acceptScheduleChangeErr(ctx, eng, id, c); err != nil {
			t.Fatal(c.Action, err)
		}
		s, err := eng.SessionSchedules(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := change(domain.ScheduleChange{Action: "save_playbook", Playbook: &domain.Playbook{Name: "Check", Text: "Explain the task."}})
	spec := domain.ScheduleSpec{Daily: true, At: time.Now().UTC().Add(12 * time.Hour).Format("15:04"), Zone: "UTC", Reason: "New tasks",
		PlaybookID: s.Playbooks[0].ID, PlaybookVersion: 1, BindingID: s.InboxTargets[0].BindingID}
	r := change(domain.ScheduleChange{Action: "create", Spec: &spec}).Rules[0]
	if r.State != domain.SchedulePaused || r.ApprovalPlan == "" || drv.startCount.Load() != 1 {
		t.Fatalf("expected an explicit offer without Pi: %+v", r)
	}
	approve := domain.ScheduleChange{Action: "approve_inbox", RuleID: r.ID, Plan: r.ApprovalPlan, Limit: 4}
	stale := approve
	stale.Action = "approve_analysis"
	if err := acceptScheduleChangeErr(ctx, eng, id, stale); err == nil {
		t.Fatal("unexpected approval action created a budget")
	}
	change(approve)
	check := domain.ScheduleChange{Action: "check", RuleID: r.ID}
	const a = `{"id":"A","version":"1","title":"Price","body":"alpha"}`
	const b = `{"id":"B","version":"1","title":"Date","body":"beta"}`
	if action == "stop" {
		if err := eng.StopSession(ctx, id); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Mode: domain.InputModeSend, Text: "Continue manually"}); err != nil {
			t.Fatal(err)
		}
		if err := drv.latestSession(id).completeLatestTurn(ctx, "Ready"); err != nil {
			t.Fatal(err)
		}
		after, err := eng.SessionSchedules(ctx, id)
		if err != nil || after.Rules[0].State != domain.SchedulePaused || !after.Rules[0].Grant.Revoked || after.Rules[0].ApprovalPlan == "" {
			t.Fatalf("manual work resumed an inbox after Stop: %+v, %v", after.Rules, err)
		}
		return
	}
	if reserved != nil {
		write("[" + a + "]")
		target := change(check).Results[0].TargetSessionID
		select {
		case <-reserved:
		case <-time.After(5 * time.Second):
			t.Fatal("item not admitted")
		}
		chat := drv.latestSession(target)
		if action == "change model" {
			model := "other"
			_, err = eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: target, ModelID: &model})
		} else {
			_, err = eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: target, CommandID: uuid.NewString(), Mode: domain.InputModeQueue, Text: "Manual task"})
			if err == nil && action == "revoke" {
				err = acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "pause", RuleID: r.ID})
			}
		}
		close(release)
		if err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 3*time.Second, "item delivery decision", func() bool {
			view, err := eng.SessionSchedules(ctx, id)
			if err != nil || view.Rules[0].Grant.Reserved != 0 {
				return false
			}
			if (view.Results[0].Execution.DeliveryState == "not_sent") != (action != "queue") {
				t.Fatalf("unexpected delivery: %+v", view.Results[0].Execution)
			}
			return true
		})
		if action == "change model" {
			if len(chat.inputs()) != 0 {
				t.Fatal("item delivered with unapproved settings")
			}
			return
		}
		if action == "queue" {
			if err := chat.completeLatestTurn(ctx, "Checked"); err != nil {
				t.Fatal(err)
			}
		}
		waitUntil(t, 3*time.Second, "manual task", func() bool {
			s := drv.latestSession(target)
			if s == nil {
				return false
			}
			inputs := s.inputs()
			return len(inputs) > 0 && inputs[len(inputs)-1].Text == "Manual task"
		})
		if action == "launch failure" && len(drv.latestSession(target).inputs()) != 1 {
			t.Fatal("the failed item must not be retried with the queued message")
		}
		return
	}
	write("[" + a + "," + b + "," + a + "]")
	two := change(check)
	if len(two.Results) != 2 {
		t.Fatal(two.Results)
	}
	var old *scriptedSession
	for _, result := range two.Results {
		target := result.TargetSessionID
		waitUntil(t, 5*time.Second, "working inbox", func() bool {
			s := drv.latestSession(target)
			return s != nil && len(s.inputs()) == 1
		})
		chat := drv.latestSession(target)
		session, err := st.GetSession(ctx, target)
		if err != nil || target == id || session.Harness != "codex" || session.PermissionMode != "on-request" ||
			len(chat.projects) != 0 || session.ModelID != "local" || session.WorkspaceDir == created.Session.WorkspaceDir {
			t.Fatalf("wrong receiving session: %+v, %v", session, err)
		}
		if _, err := os.Stat(session.WorkspaceDir); err != nil {
			t.Fatal(err)
		}
		if err := chat.completeLatestTurn(ctx, "Checked"); err != nil {
			t.Fatal(err)
		}
		if result.Object.ID == "A" {
			old = chat
			if err := acceptScheduleChangeErr(ctx, eng, target, domain.ScheduleChange{Action: "save_playbook", Playbook: &domain.Playbook{Name: "Review", Text: "Double check the price."}}); err != nil {
				t.Errorf("save an instruction in the item conversation: %v", err)
			}
		}
	}
	change(check)
	write("[]")
	change(check)
	write("[" + strings.Replace(a, `"1"`, `"2"`, 1) + "," + b + "]")
	updated := change(check)
	if len(updated.Results) != 2 || drv.sendCount.Load() != 3 || drv.startCount.Load() != 3 {
		t.Fatal("duplicate or unsolicited delivery")
	}
	for _, result := range updated.Results {
		if result.Object.ID == "A" {
			if result.FollowUp == nil || result.FollowUp.Plan == "" {
				t.Fatalf("missing offer: %+v", result.FollowUp)
			}
			retry := domain.ScheduleChange{Action: "rerun_inbox", RuleID: r.ID, ResultSeq: result.Seq, VersionID: "2", Plan: result.FollowUp.Plan}
			change(retry)
		}
	}
	waitUntil(t, 5*time.Second, "same inbox conversation", func() bool { return old != nil && len(old.inputs()) == 2 })
	if drv.startCount.Load() != 3 || !strings.Contains(old.inputs()[1].Text, `"version":"2"`) {
		t.Fatal("update did not reach the original chat")
	}
}

func TestWorkingPlaybookKeepsTheChosenRevision(t *testing.T) {
	ctx := t.Context()
	drv := newGuardedScheduleDriver()
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() { _ = eng.Shutdown(context.Background()); _ = st.Close() }()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Daily work", Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	first := strings.Repeat("Check item. ", 50) + "Report the total."
	book := domain.Playbook{Name: "Inventory", Text: first}
	save := domain.ScheduleChange{Action: "save_playbook", Playbook: &book}
	if _, err = eng.OwnSchedules(ctx, id, &save); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("outside a turn: %v", err)
	}
	if _, err = eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Text: "Save my instructions", Mode: domain.InputModeSend}); err != nil {
		t.Fatal(err)
	}
	chat := drv.latestSession(id)
	var seq int64
	change := func(c domain.ScheduleChange) domain.SessionSchedules {
		t.Helper()
		c.ExpectedSeq = seq
		s, err := eng.OwnSchedules(ctx, id, &c)
		if err != nil {
			t.Fatal(c.Action, err)
		}
		seq = s.Seq
		return s
	}
	one := change(save).Playbooks[0]
	timer := domain.ScheduleSpec{At: time.Now().UTC().Add(3 * time.Second).Format("2006-01-02T15:04:05"), Zone: "UTC",
		Reason: "Count stock", PlaybookID: one.ID, PlaybookVersion: one.Version}
	task := change(domain.ScheduleChange{Action: "run_agent", Spec: &timer}).Rules[0]
	one.Text = "Use a different instruction."
	if two := change(domain.ScheduleChange{Action: "save_playbook", Playbook: &one}).Playbooks[0]; two.Version != 2 {
		t.Fatal(two)
	}
	if err = chat.completeLatestTurn(ctx, "Saved"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 7*time.Second, "pinned timer", func() bool { return len(chat.inputs()) == 2 })
	body := chat.inputs()[1].Text
	if !strings.Contains(body, first) || strings.Contains(body, one.Text) {
		t.Fatalf("unexpected scheduled instruction: %s", body)
	}
	if err = chat.completeLatestTurn(ctx, "Done"); err != nil {
		t.Fatal(err)
	}
	state, err := eng.SessionSchedules(ctx, id)
	if err != nil || len(state.Results) != 1 || state.Results[0].RuleID != task.ID || state.Results[0].TargetSessionID != id ||
		state.Results[0].Playbook == nil || state.Results[0].Playbook.Version != 1 || state.Results[0].Playbook.Text != first {
		t.Fatalf("missing original revision: %+v, %v", state, err)
	}
	agent, err := eng.OwnSchedules(ctx, id, nil)
	if err != nil || len(agent.Results) != 1 || agent.Results[0].Playbook == nil || agent.Results[0].Playbook.Version != 1 ||
		agent.Results[0].Playbook.Text != "" || agent.Playbooks[0].Text != "" {
		t.Fatalf("expected a receipt without template bodies: %+v, %v", agent, err)
	}
}

func TestReminderWakesWithoutStartingAgent(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "zavod.sqlite"))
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

func TestManualSnoozeSurvivesRunAgentPauseCancelAndDisable(t *testing.T) {
	ctx := t.Context()
	st, eng, drv, source, id := newReviewChat(t)
	source.set(domain.SourceSnapshot{Head: "a"}, nil)
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: id, CommandID: uuid.NewString(), Text: "When reviewed, fix comments", Mode: domain.InputModeSend,
	}); err != nil {
		t.Fatal(err)
	}
	first, err := eng.OwnSchedules(ctx, id, &domain.ScheduleChange{
		Action: "run_agent",
		Spec:   &domain.ScheduleSpec{ReviewURL: reviewURL, Reason: "When reviewed, fix comments"},
	})
	if err != nil || len(first.Rules) != 1 {
		t.Fatalf("register run_agent: %v %+v", err, first)
	}
	if err := drv.latestSession(id).completeLatestTurn(ctx, "Scheduled"); err != nil {
		t.Fatal(err)
	}
	session := func() domain.Session {
		t.Helper()
		s, err := st.GetSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if !session().SnoozeIndefinite {
		t.Fatal("expected run_agent registration turn to snooze session")
	}

	// Manually snooze until tomorrow: pausing, cancelling, or disabling run_agent must preserve it.
	until := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Millisecond)
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: id,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &until},
	}); err != nil {
		t.Fatal(err)
	}
	ruleID := first.Rules[0].ID
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "pause", RuleID: ruleID}); err != nil {
		t.Fatal(err)
	}
	if s := session(); s.SnoozedUntil == nil || !s.SnoozedUntil.Equal(until) || s.SnoozeIndefinite {
		t.Fatalf("pausing run_agent cleared manual timed snooze: %+v", s)
	}
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "resume", RuleID: ruleID}); err != nil {
		t.Fatal(err)
	}
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "cancel", RuleID: ruleID}); err != nil {
		t.Fatal(err)
	}
	if s := session(); s.SnoozedUntil == nil || !s.SnoozedUntil.Equal(until) || s.SnoozeIndefinite {
		t.Fatalf("cancelling run_agent cleared manual timed snooze: %+v", s)
	}

	// Register a second run_agent, manually snooze forever, and verify disable preserves manual snooze.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: id, CommandID: uuid.NewString(), Text: "Check tomorrow", Mode: domain.InputModeSend,
	}); err != nil {
		t.Fatal(err)
	}
	cur, err := eng.OwnSchedules(ctx, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := eng.OwnSchedules(ctx, id, &domain.ScheduleChange{
		Action:      "run_agent",
		ExpectedSeq: cur.Seq,
		Spec:        &domain.ScheduleSpec{At: time.Now().UTC().Add(2 * time.Hour).Format("2006-01-02T15:04:05"), Zone: "UTC", Reason: "Check tomorrow"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(id).completeLatestTurn(ctx, "Scheduled"); err != nil {
		t.Fatal(err)
	}
	if !session().SnoozeIndefinite {
		t.Fatal("expected second run_agent to auto-snooze")
	}
	// Contrast: while still auto-snoozed by run_agent (AfterTurn set), pause must wake the session.
	var secondID string
	for _, r := range second.Rules {
		if r.State == domain.ScheduleActive {
			secondID = r.ID
		}
	}
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "pause", RuleID: secondID}); err != nil {
		t.Fatal(err)
	}
	if s := session(); s.SnoozeIndefinite {
		t.Fatalf("pausing an auto-waiting run_agent did not wake session: %+v", s)
	}

	// Resume, apply manual forever snooze, then disable schedules -> manual snooze must remain.
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "resume", RuleID: secondID}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: id,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
	}); err != nil {
		t.Fatal(err)
	}
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "disable"}); err != nil {
		t.Fatal(err)
	}
	if s := session(); !s.SnoozeIndefinite {
		t.Fatalf("disabling schedules cleared manual forever snooze: %+v", s)
	}
}

func TestScheduleEventsPreserveWokenSnoozeReminder(t *testing.T) {
	ctx := t.Context()
	st, eng, drv, source, id := newReviewChat(t)
	source.set(domain.SourceSnapshot{Head: "a"}, nil)

	// Set a short manual timed snooze and let it expire into the persistent woken=1 state.
	until := time.Now().UTC().Add(200 * time.Millisecond).Truncate(time.Millisecond)
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: id,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &until},
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)
	if _, err := st.WakeExpiredSnoozes(ctx); err != nil {
		t.Fatal(err)
	}
	assertWoken := func(step string) {
		t.Helper()
		s, err := st.GetSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if s.SnoozeWokenAt == nil || !s.SnoozeWokenAt.Equal(until) || s.SnoozeIndefinite || s.SnoozedUntil != nil {
			t.Fatalf("%s altered woken reminder: %+v (want SnoozeWokenAt=%v)", step, s, until)
		}
		sh, err := st.GetShellSession(ctx, "", id)
		if err != nil {
			t.Fatal(err)
		}
		if sh.SnoozeWokenAt == nil || !sh.SnoozeWokenAt.Equal(until) {
			t.Fatalf("%s altered shell SnoozeWokenAt: %+v", step, sh)
		}
	}
	assertWoken("after expiry")

	// 1. Firing a schedule reminder must not erase the unacknowledged manual woken reminder.
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "enable"}); err != nil {
		t.Fatal(err)
	}
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{
		Action: "create",
		Spec: &domain.ScheduleSpec{
			At: time.Now().UTC().Add(1 * time.Second).Format("2006-01-02T15:04:05"), Zone: "UTC", Reason: "Schedule ping",
		},
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "schedule reminder fired", func() bool {
		sh, err := st.GetShellSession(ctx, "", id)
		return err == nil && sh.ScheduleAlert == domain.ScheduleReminder
	})
	assertWoken("after schedule reminder")

	// 2. Registering a run_agent wait (snoozeAfterRegistration), pausing, and disabling must keep woken=1 intact.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: id, CommandID: uuid.NewString(), Text: "Watch PR", Mode: domain.InputModeSend,
	}); err != nil {
		t.Fatal(err)
	}
	// Note: SubmitInput is explicit user activity; re-establish woken=1 to test schedule-only transitions cleanly.
	until = time.Now().UTC().Add(200 * time.Millisecond).Truncate(time.Millisecond)
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: id,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &until},
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)
	if _, err := st.WakeExpiredSnoozes(ctx); err != nil {
		t.Fatal(err)
	}
	assertWoken("before run_agent registration")

	cur, err := eng.OwnSchedules(ctx, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := eng.OwnSchedules(ctx, id, &domain.ScheduleChange{
		Action:      "run_agent",
		ExpectedSeq: cur.Seq,
		Spec:        &domain.ScheduleSpec{ReviewURL: reviewURL, Reason: "Watch PR"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(id).completeLatestTurn(ctx, "Scheduled"); err != nil {
		t.Fatal(err)
	}
	assertWoken("after snoozeAfterRegistration")

	var workID string
	for _, r := range reg.Rules {
		if r.State == domain.ScheduleActive && r.Work != nil {
			workID = r.ID
		}
	}
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "pause", RuleID: workID}); err != nil {
		t.Fatal(err)
	}
	assertWoken("after pausing run_agent")

	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "resume", RuleID: workID}); err != nil {
		t.Fatal(err)
	}
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "disable"}); err != nil {
		t.Fatal(err)
	}
	assertWoken("after disabling schedules (pauseWorkTx)")

	// 3. Explicit user acknowledgement still clears woken cleanly.
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: id,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeAck, Until: &until},
	}); err != nil {
		t.Fatal(err)
	}
	if s, err := st.GetSession(ctx, id); err != nil || s.SnoozeWokenAt != nil {
		t.Fatalf("ack did not clear woken: %+v, %v", s, err)
	}
}
