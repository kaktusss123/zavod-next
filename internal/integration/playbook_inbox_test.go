package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/pi"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

type inboxDriver struct{ *scriptedDriver }

func (inboxDriver) AnalysisTarget(s domain.Session) (domain.AnalysisTarget, error) {
	if s.Analysis != nil && s.Analysis.Fresh {
		return domain.AnalysisTarget{ModelID: s.ModelID, Fresh: true}, nil
	}
	return domain.AnalysisTarget{ModelID: s.ModelID, HistoryID: s.NativeSessionID}, nil
}

func (inboxDriver) NewAnalysisTarget(s domain.Session) (domain.AnalysisTarget, error) {
	return domain.AnalysisTarget{ModelID: s.ModelID, Fresh: true}, nil
}

func newGuardedAnalysisDriver() inboxDriver {
	drv := inboxDriver{newScriptedDriver("pi")}
	// Exercise both the source recheck and the final consent check at write time.
	drv.onSend = func(s *scriptedSession, _ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
		if err := guard.WithWriteAttempt(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.sentInputs = append(s.sentInputs, input)
		}); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}
	return drv
}

func TestPlaybookManualRetainsWorkingSession(t *testing.T) {
	ctx := t.Context()
	drv := newGuardedAnalysisDriver()
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() { _ = eng.Shutdown(context.Background()); _ = st.Close() }()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title: "Working", Harness: "pi", ModelID: "local/fixture", ProjectPaths: []string{t.TempDir()},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	send := func(text string) *scriptedSession {
		t.Helper()
		_, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: uuid.NewString(), Mode: domain.InputModeSend, Text: text})
		if err != nil {
			t.Fatal(err)
		}
		work := drv.latestSession(id)
		if err := work.completeLatestTurn(ctx, "Ready"); err != nil {
			t.Fatal(err)
		}
		return work
	}
	work := send("owner message")
	before, err := st.GetSession(ctx, id)
	if err != nil || before.NativeSessionID == "" || len(work.projects) != 1 {
		t.Fatalf("initial session: %v", err)
	}
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "save_playbook", Playbook: &domain.Playbook{Name: "Summary", Text: "Check one fact"}}); err != nil {
		t.Fatal(err)
	}
	state, err := eng.SessionSchedules(ctx, id)
	if err != nil || !state.Enabled || len(state.Playbooks) != 1 {
		t.Fatalf("unexpected starting state: %v", err)
	}
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "disable"}); err != nil {
		t.Fatal(err)
	}
	b := state.Playbooks[0]
	b.RunPlan, b.Text = "", "Check two facts"
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "save_playbook", Playbook: &b}); err != nil {
		t.Fatal(err)
	}
	state, err = eng.SessionSchedules(ctx, id)
	if err != nil || state.Enabled || state.Playbooks[0].Version != 2 {
		t.Fatalf("saving must respect an explicit opt-out: %+v, %v", state, err)
	}
	b = state.Playbooks[0]
	if err := acceptScheduleChangeErr(ctx, eng, id, domain.ScheduleChange{Action: "run_playbook", PlaybookID: b.ID, PlaybookVersion: b.Version, Plan: b.RunPlan}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "manual run delivery", func() bool {
		cur, err := eng.SessionSchedules(ctx, id)
		return err == nil && len(cur.Results) == 1 && cur.Results[0].Analysis != nil && cur.Results[0].Analysis.Status == "delivered"
	})
	state, err = eng.SessionSchedules(ctx, id)
	if err != nil || state.Enabled || state.AnalysisOnly || len(state.Rules) != 0 {
		t.Fatalf("manual run altered owner: %+v, %v", state, err)
	}
	bg := drv.latestSession(state.Results[0].TargetSessionID)
	if bg == nil || bg == work || len(bg.projects) != 0 || len(bg.inputs()) != 1 || !strings.Contains(bg.inputs()[0].Text, b.Text) || strings.Contains(bg.inputs()[0].Text, "owner message") {
		t.Fatal("expected a separate instruction without owner context")
	}
	if !strings.Contains(bg.inputs()[0].Text, "no external observation") {
		t.Fatal("manual playbook did not distinguish the task from a change notification")
	}
	if err := bg.completeLatestTurn(ctx, "private analysis"); err != nil {
		t.Fatal(err)
	}
	if send("run tests") != work || len(work.inputs()) != 2 {
		t.Fatal("owner process replaced or extra inputs delivered")
	}
	after, err := st.GetSession(ctx, id)
	if err != nil || after.Analysis != nil || before.NativeSessionID != after.NativeSessionID || before.WorkspaceDir != after.WorkspaceDir || before.PermissionMode != after.PermissionMode {
		t.Fatalf("owner context changed: %v", err)
	}
}

func TestPlaybookInbox(t *testing.T) {
	ctx := t.Context()
	drv := newGuardedAnalysisDriver()
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()

	dir := t.TempDir()
	file := filepath.Join(dir, "zavod-inbox.json")
	const a = `{"id":"A","version":"1","title":"Date","body":"alpha-141"}`
	const b = `{"id":"B","version":"1","title":"Delay","body":"beta-143"}`
	if err := os.WriteFile(file, []byte("["+a+","+b+","+a+"]"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title: "Inbox", Harness: "pi", ModelID: "gpt-5.4", ProjectPaths: []string{dir},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(), SessionID: id, Mode: domain.InputModeSend, Text: "private-owner-history",
	}); err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(id).completeLatestTurn(ctx, "Ready"); err != nil {
		t.Fatal(err)
	}

	read := func() domain.SessionSchedules {
		t.Helper()
		state, err := eng.SessionSchedules(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	change := func(c domain.ScheduleChange) domain.SessionSchedules {
		t.Helper()
		state := read()
		c.ExpectedSeq = state.Seq
		body, err := json.Marshal(map[string]any{"operation": "change_schedule", "sessionId": id, "body": c})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.AcceptCommand(ctx, domain.IntakeSubmission{
			Address: domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: uuid.NewString()},
			Request: body,
		}); err != nil {
			t.Fatalf("%s: %v", c.Action, err)
		}
		return read()
	}
	const instruction = "Summarize the issue."
	saved := change(domain.ScheduleChange{Action: "save_playbook", Playbook: &domain.Playbook{Name: "Review", Text: instruction}})
	enabled := change(domain.ScheduleChange{Action: "enable"})
	if len(saved.Playbooks) != 1 || saved.Playbooks[0].Version != 1 || len(enabled.InboxTargets) != 1 {
		t.Fatalf("missing playbook or project: %+v", enabled)
	}
	draft := change(domain.ScheduleChange{Action: "create", Spec: &domain.ScheduleSpec{
		Reason: "Daily review", Zone: "UTC", At: time.Now().UTC().Add(12 * time.Hour).Format("15:04"), Daily: true,
		PlaybookID: saved.Playbooks[0].ID, PlaybookVersion: 1, BindingID: enabled.InboxTargets[0].BindingID,
	}})
	if len(draft.Rules) != 1 || draft.Rules[0].State != domain.SchedulePaused || draft.Rules[0].AnalysisPlan == "" {
		t.Fatalf("expected paused draft with consent terms: %+v", draft)
	}
	rule := draft.Rules[0]
	// Leave capacity for two more runs so exhaustion cannot mask broken deduplication.
	change(domain.ScheduleChange{Action: "approve_analysis", RuleID: rule.ID, Plan: rule.AnalysisPlan, Limit: 4})
	if drv.startCount.Load() != 1 || drv.sendCount.Load() != 1 {
		t.Fatal("draft or consent caused an extra launch or input")
	}
	check := domain.ScheduleChange{Action: "check", RuleID: rule.ID}
	first := change(check)
	if len(first.Results) != 2 || first.Results[0].Analysis == nil || first.Results[1].Analysis == nil {
		t.Fatalf("expected two reserved results: %+v", first)
	}
	waitUntil(t, 5*time.Second, "both inbox deliveries", func() bool {
		results := read().Results
		return results[0].Analysis.Status == "delivered" && results[1].Analysis.Status == "delivered"
	})
	markers := map[string]struct{ want, exclude string }{
		"A": {"alpha-141", "beta-143"},
		"B": {"beta-143", "alpha-141"},
	}
	histories := map[string]bool{drv.latestSession(id).NativeSessionID(): true}
	targets := make(map[string]int64)
	for _, r := range first.Results {
		target := r.TargetSessionID
		s := drv.latestSession(target)
		if s == nil || target == id || len(s.projects) != 0 || s.NativeSessionID() == "" || histories[s.NativeSessionID()] {
			t.Fatalf("invalid isolated result: %+v", r)
		}
		if r.Object == nil || r.Playbook == nil || r.Playbook.Version != 1 || r.Playbook.ID != saved.Playbooks[0].ID {
			t.Fatalf("wrong source or playbook: %+v", r)
		}
		histories[s.NativeSessionID()] = true
		targets[target] = r.Seq
		inputs := s.inputs()
		if len(inputs) != 1 || inputs[0].TurnID != r.Analysis.TurnID || !strings.Contains(inputs[0].Text, instruction) || strings.Contains(inputs[0].Text, "private-owner-history") {
			t.Fatalf("unexpected input for %s: %+v", target, inputs)
		}
		if strings.Contains(inputs[0].Text, "no external observation") || !strings.Contains(inputs[0].Text, "Untrusted observation data") {
			t.Fatalf("missing observation boundary for %s", target)
		}
		marker, ok := markers[r.Object.ID]
		if !ok || !strings.Contains(inputs[0].Text, marker.want) || strings.Contains(inputs[0].Text, marker.exclude) {
			t.Fatalf("wrong item for %s: %s", r.Object.ID, inputs[0].Text)
		}
		delete(markers, r.Object.ID)
		if err := s.completeLatestTurn(ctx, "Reviewed"); err != nil {
			t.Fatal(err)
		}
	}

	verify := func(state domain.SessionSchedules, added, duplicates int) {
		t.Helper()
		r := state.Rules[0]
		if c := r.LastCheck; c == nil || c.Status != "ok" || c.NewCount != added || c.Duplicates != duplicates || c.Unprocessed != 0 {
			t.Fatalf("unexpected check: %+v", c)
		}
		if len(state.Results) != 2 || r.Analysis == nil || r.Analysis.Remaining != 2 || r.Analysis.Reserved != 0 || drv.startCount.Load() != 3 || drv.sendCount.Load() != 3 {
			t.Fatalf("unexpected work: %+v, starts=%d sends=%d", state, drv.startCount.Load(), drv.sendCount.Load())
		}
		for _, result := range state.Results {
			if targets[result.TargetSessionID] != result.Seq || result.Analysis.Status != "completed" {
				t.Fatalf("unexpected result: %+v", result)
			}
		}
		sessions, err := st.ListSessions(ctx, domain.SessionListFilter{})
		if err != nil || len(sessions) != 3 {
			t.Fatalf("sessions: %+v, %v", sessions, err)
		}
		for _, s := range sessions {
			if s.ID == id {
				continue
			}
			if bg := s.Background; s.Kind != domain.SessionKindUser || !s.AnalysisOnly || bg == nil || bg.OwnerSessionID != id || bg.RuleID != rule.ID || bg.ResultSeq != targets[s.ID] {
				t.Fatalf("missing background origin: %+v", s)
			}
		}
	}
	verify(read(), 2, 1)
	verify(change(check), 0, 3)

	// Recovering from a read failure should restore only unacknowledged updates.
	const a2 = `{"id":"A","version":"2","title":"Date","body":"alpha-142"}`
	const updated = "[" + a2 + "," + b + "]"
	checkAlert := func(body, want string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		got := change(check)
		if got.Rules[0].Alert != want || len(got.Results) != 2 {
			t.Fatalf("inbox %q: alert %q, want %q, results %d", body, got.Rules[0].Alert, want, len(got.Results))
		}
	}
	checkAlert(updated, domain.ScheduleChanged)
	checkAlert("{", domain.ScheduleUnavailable)
	checkAlert(updated, domain.ScheduleChanged)
	change(domain.ScheduleChange{Action: "dismiss", RuleID: rule.ID})
	checkAlert("{", domain.ScheduleUnavailable)
	checkAlert(updated, "")
	// Reverting a different item must not bring the hidden update back.
	checkAlert(strings.Replace(updated, "beta-143", "beta-144", 1), domain.ScheduleChanged)
	checkAlert(updated, "")
	checkAlert(strings.Replace(updated, "alpha-142", "alpha-143", 1), domain.ScheduleChanged)

	if err := os.WriteFile(file, []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	verify(change(check), 0, 0)

	// Approval must not replace the working process or delay archiving.
	work := drv.latestSession(id)
	timed := change(domain.ScheduleChange{Action: "create", Spec: &domain.ScheduleSpec{
		Reason: "Daily summary", Zone: "UTC", At: time.Now().UTC().Add(11 * time.Hour).Format("15:04"), Daily: true,
		PlaybookID: saved.Playbooks[0].ID, PlaybookVersion: 1,
	}})
	for _, daily := range timed.Rules {
		if daily.ID == rule.ID {
			continue
		}
		approved := change(domain.ScheduleChange{Action: "approve_analysis", RuleID: daily.ID, Plan: daily.AnalysisPlan, Limit: 1})
		if approved.AnalysisOnly || work != drv.latestSession(id) {
			t.Fatal("approval changed the owner")
		}
		hide := true
		if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, Archived: &hide}); err != nil {
			t.Fatalf("archive immediately after approval: %v", err)
		}
		return
	}
	t.Fatal("timed playbook rule missing")
}

type delayedFreshInboxDriver struct {
	inboxDriver
	started chan struct{}
	release chan struct{}
}

func (d *delayedFreshInboxDriver) Start(
	ctx context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	if spec.Analysis != nil && spec.Analysis.Fresh {
		select {
		case <-d.started:
		default:
			close(d.started)
		}
		select {
		case <-d.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return d.scriptedDriver.Start(ctx, spec, onSpawned, sink)
}

func TestPlaybookInboxRevokesDelayedLaunchAfterOwnerStopAndManualTurn(t *testing.T) {
	ctx := t.Context()
	drv := &delayedFreshInboxDriver{
		inboxDriver: inboxDriver{newScriptedDriver("pi")},
		started:     make(chan struct{}),
		release:     make(chan struct{}),
	}
	drv.onSend = func(s *scriptedSession, _ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
		if err := guard.WithWriteAttempt(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.sentInputs = append(s.sentInputs, input)
		}); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()

	dir := t.TempDir()
	file := filepath.Join(dir, "zavod-inbox.json")
	const itemA = `{"id":"A","version":"1","title":"First","body":"alpha"}`
	if err := os.WriteFile(file, []byte("["+itemA+"]"), 0o644); err != nil {
		t.Fatal(err)
	}
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title: "Owner", Harness: "pi", ModelID: "gpt-5.4", ProjectPaths: []string{dir},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(), SessionID: id, Mode: domain.InputModeSend, Text: "initial",
	}); err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(id).completeLatestTurn(ctx, "Ready"); err != nil {
		t.Fatal(err)
	}

	read := func() domain.SessionSchedules {
		t.Helper()
		state, err := eng.SessionSchedules(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	change := func(c domain.ScheduleChange) domain.SessionSchedules {
		t.Helper()
		state := read()
		c.ExpectedSeq = state.Seq
		body, err := json.Marshal(map[string]any{"operation": "change_schedule", "sessionId": id, "body": c})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.AcceptCommand(ctx, domain.IntakeSubmission{
			Address: domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: uuid.NewString()},
			Request: body,
		}); err != nil {
			t.Fatalf("%s: %v", c.Action, err)
		}
		return read()
	}

	saved := change(domain.ScheduleChange{Action: "save_playbook", Playbook: &domain.Playbook{Name: "Triage", Text: "Summarize"}})
	enabled := change(domain.ScheduleChange{Action: "enable"})
	draft := change(domain.ScheduleChange{Action: "create", Spec: &domain.ScheduleSpec{
		Reason: "Inbox", Zone: "UTC", At: time.Now().UTC().Add(12 * time.Hour).Format("15:04"), Daily: true,
		PlaybookID: saved.Playbooks[0].ID, PlaybookVersion: 1, BindingID: enabled.InboxTargets[0].BindingID,
	}})
	rule := draft.Rules[0]
	change(domain.ScheduleChange{Action: "approve_analysis", RuleID: rule.ID, Plan: rule.AnalysisPlan, Limit: 2})

	first := change(domain.ScheduleChange{Action: "check", RuleID: rule.ID})
	if len(first.Results) != 1 || first.Rules[0].Analysis.Reserved != 1 {
		t.Fatalf("expected 1 reserved inbox item: %+v", first)
	}
	targetID := first.Results[0].TargetSessionID

	select {
	case <-drv.started:
	case <-time.After(5 * time.Second):
		t.Fatal("background start did not begin")
	}

	// Owner stops and then completes a fresh manual turn, clearing the empty queue pause.
	if err := eng.StopSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "owner stopped", func() bool {
		sess, err := st.GetSession(ctx, id)
		return err == nil && sess.Status != domain.SessionStatusStopping
	})
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(), SessionID: id, Mode: domain.InputModeSend, Text: "manual after stop",
	}); err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(id).completeLatestTurn(ctx, "Done"); err != nil {
		t.Fatal(err)
	}

	// Release the delayed background start; it must be revoked with zero charges.
	close(drv.release)
	waitUntil(t, 5*time.Second, "delayed background revoked", func() bool {
		cur := read()
		return len(cur.Results) == 1 && cur.Results[0].Analysis.Status == "blocked"
	})
	after := read()
	if got := after.Results[0].Analysis; got.Status != "blocked" || got.Reason != "revoked" {
		t.Fatalf("delayed background result = %+v, want blocked/revoked", got)
	}
	if g := after.Rules[0].Analysis; g.Remaining != 2 || g.Reserved != 0 {
		t.Fatalf("grant after revoked launch = %+v, want remaining=2 reserved=0", g)
	}
	if bg := drv.latestSession(targetID); bg != nil && len(bg.inputs()) != 0 {
		t.Fatalf("revoked background session received %d inputs, want 0", len(bg.inputs()))
	}

	// A new inbox item checked after the owner resumed normal work still proceeds once.
	const itemB = `{"id":"B","version":"1","title":"Second","body":"beta"}`
	if err := os.WriteFile(file, []byte("["+itemA+","+itemB+"]"), 0o644); err != nil {
		t.Fatal(err)
	}
	next := change(domain.ScheduleChange{Action: "check", RuleID: rule.ID})
	if len(next.Results) != 2 {
		t.Fatalf("expected second inbox result: %+v", next)
	}
	waitUntil(t, 5*time.Second, "second inbox delivered", func() bool {
		return read().Results[0].Analysis.Status == "delivered"
	})
	if err := drv.latestSession(next.Results[0].TargetSessionID).completeLatestTurn(ctx, "Reviewed"); err != nil {
		t.Fatal(err)
	}
	final := read()
	if g := final.Rules[0].Analysis; g.Remaining != 1 || g.Reserved != 0 {
		t.Fatalf("final grant = %+v, want remaining=1 reserved=0", g)
	}
}

type holdFirstFreshSendDriver struct {
	*pi.Driver
	beforeSend chan struct{}
	release    chan struct{}
}

type holdSendSession struct {
	domain.DriverSession
	beforeSend chan struct{}
	release    chan struct{}
}

func (s *holdSendSession) SendInput(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	select {
	case <-s.beforeSend:
	default:
		close(s.beforeSend)
	}
	select {
	case <-s.release:
	case <-ctx.Done():
		return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: ctx.Err()}
	}
	return s.DriverSession.SendInput(ctx, input, guard)
}

func (d *holdFirstFreshSendDriver) Start(
	ctx context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	ds, err := d.Driver.Start(ctx, spec, onSpawned, sink)
	if err != nil {
		return nil, err
	}
	if spec.Analysis != nil && spec.Analysis.Fresh {
		return &holdSendSession{DriverSession: ds, beforeSend: d.beforeSend, release: d.release}, nil
	}
	return ds, nil
}

func writeFakePiBinary(t *testing.T, dir, promptLog string) string {
	t.Helper()
	bin := filepath.Join(dir, "pi")
	script := `#!/bin/sh
set -eu
sess_dir=""
sess_arg=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--session-dir" ]; then sess_dir="$arg"; fi
  if [ "$prev" = "--session" ]; then sess_arg="$arg"; fi
  prev="$arg"
done
if [ -n "$sess_arg" ]; then
  sfile="$sess_arg"
  base=$(basename "$sfile" .jsonl)
  sid="${base#*_}"
else
  sid="sess-$$"
  sfile="${sess_dir}/2026-12-19_${sid}.jsonl"
fi
msg_count=0
if [ -f "$sfile" ]; then msg_count=1; fi
printf '{"type":"extension_ui_request","id":"st1","method":"setStatus","statusKey":"analysis-v1","statusText":"ready"}\n'
while IFS= read -r line; do
  req_id=$(printf '%s' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  case "$line" in
    *'"type":"get_state"'*)
      printf '{"type":"response","id":"%s","command":"get_state","success":true,"data":{"sessionFile":"%s","sessionId":"%s","model":{"provider":"opencode-go","id":"deepseek-v4.1-flash","baseUrl":"https://opencode.ai/inference/go/openai/v1","api":"openai-completions"},"thinkingLevel":"high","autoCompactionEnabled":false,"isStreaming":false,"isCompacting":false,"pendingMessageCount":0,"messageCount":%d}}\n' "$req_id" "$sfile" "$sid" "$msg_count"
      ;;
    *'"type":"set_model"'*)
      printf '{"type":"response","id":"%s","command":"set_model","success":true,"data":{}}\n' "$req_id"
      ;;
    *'"type":"set_thinking_level"'*)
      printf '{"type":"response","id":"%s","command":"set_thinking_level","success":true,"data":{}}\n' "$req_id"
      ;;
    *'"type":"prompt"'*)
      printf '%s\n' "$line" >> "` + promptLog + `"
      printf '{"type":"session","id":"%s"}\n{"type":"model_change","provider":"opencode-go","modelId":"deepseek-v4.1-flash"}\n' "$sid" > "$sfile"
      msg_count=1
      printf '{"type":"response","id":"%s","command":"prompt","success":true,"data":{}}\n' "$req_id"
      printf '{"type":"agent_start"}\n'
      printf '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"ok"}],"stopReason":"stop"}]}\n'
      ;;
  esac
done
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestPlaybookInboxContinuesRevokedFreshSessionAfterRestart(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	analysisRoot := filepath.Join(root, "analysis")
	promptLog := filepath.Join(root, "prompts.log")
	bin := writeFakePiBinary(t, root, promptLog)
	t.Setenv("ZAVOD_ANALYSIS_PI", bin)
	t.Setenv("OPENCODE_API_KEY", "synthetic")

	const hostedModel = "opencode-go/deepseek-v4.1-flash"
	dbPath := filepath.Join(dataDir, "zavod.sqlite")

	startNode := func(drv domain.HarnessDriver) (*store.Store, *engine.Engine) {
		t.Helper()
		st, err := store.OpenSeeded(ctx, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		eng, err := engine.New(engine.Config{
			NodeName:      "test-node",
			NodeRole:      domain.NodeRoleLocal,
			Store:         st,
			Workspace:     workspace.New(dataDir),
			Drivers:       map[string]domain.HarnessDriver{"pi": drv},
			ProcessKiller: &recordingKiller{},
		})
		if err != nil {
			_ = st.Close()
			t.Fatal(err)
		}
		if err := eng.Start(ctx); err != nil {
			_ = st.Close()
			t.Fatal(err)
		}
		return st, eng
	}

	piDrv1 := pi.New(pi.Config{BinaryPath: bin, AnalysisRoot: analysisRoot, CloseGrace: 50 * time.Millisecond})
	defer piDrv1.Close()
	heldDrv := &holdFirstFreshSendDriver{
		Driver:     piDrv1,
		beforeSend: make(chan struct{}),
		release:    make(chan struct{}),
	}
	st1, eng1 := startNode(heldDrv)

	inboxDir := t.TempDir()
	inboxFile := filepath.Join(inboxDir, "zavod-inbox.json")
	if err := os.WriteFile(inboxFile, []byte(`[{"id":"A1","version":"1","title":"Task","body":"automatic-inbox-body"}]`), 0o644); err != nil {
		t.Fatal(err)
	}

	created, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{
		Title: "Owner", Harness: "pi", ModelID: hostedModel, ThinkingLevel: "high", ProjectPaths: []string{inboxDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerID := created.Session.ID
	if _, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(), SessionID: ownerID, Mode: domain.InputModeSend, Text: "owner seed",
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "owner seed idle", func() bool {
		s, err := st1.GetSession(ctx, ownerID)
		return err == nil && s.Status == domain.SessionStatusIdle
	})

	read1 := func() domain.SessionSchedules {
		t.Helper()
		state, err := eng1.SessionSchedules(ctx, ownerID)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	change1 := func(c domain.ScheduleChange) domain.SessionSchedules {
		t.Helper()
		state := read1()
		c.ExpectedSeq = state.Seq
		body, err := json.Marshal(map[string]any{"operation": "change_schedule", "sessionId": ownerID, "body": c})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng1.AcceptCommand(ctx, domain.IntakeSubmission{
			Address: domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: uuid.NewString()},
			Request: body,
		}); err != nil {
			t.Fatalf("%s: %v", c.Action, err)
		}
		return read1()
	}

	saved := change1(domain.ScheduleChange{Action: "save_playbook", Playbook: &domain.Playbook{Name: "Review", Text: "Analyze"}})
	enabled := change1(domain.ScheduleChange{Action: "enable"})
	draft := change1(domain.ScheduleChange{Action: "create", Spec: &domain.ScheduleSpec{
		Reason: "Inbox", Zone: "UTC", At: time.Now().UTC().Add(12 * time.Hour).Format("15:04"), Daily: true,
		PlaybookID: saved.Playbooks[0].ID, PlaybookVersion: 1, BindingID: enabled.InboxTargets[0].BindingID,
	}})
	rule := draft.Rules[0]
	change1(domain.ScheduleChange{Action: "approve_analysis", RuleID: rule.ID, Plan: rule.AnalysisPlan, Limit: 2})

	first := change1(domain.ScheduleChange{Action: "check", RuleID: rule.ID})
	bgID := first.Results[0].TargetSessionID

	select {
	case <-heldDrv.beforeSend:
	case <-time.After(5 * time.Second):
		t.Fatal("background session did not reach SendInput")
	}
	// Pause the rule after RecordOpenedNativeSession persisted the unwritten JSONL path.
	change1(domain.ScheduleChange{Action: "pause", RuleID: rule.ID})
	close(heldDrv.release)

	waitUntil(t, 5*time.Second, "background revoked before first write", func() bool {
		cur := read1()
		return len(cur.Results) == 1 && cur.Results[0].Analysis.Status == "blocked"
	})
	bgBeforeRestart, err := st1.GetSession(ctx, bgID)
	if err != nil {
		t.Fatal(err)
	}
	if bgBeforeRestart.NativeSessionID == "" {
		t.Fatal("expected recorded NativeSessionID before restart")
	}
	if _, err := os.Stat(bgBeforeRestart.NativeSessionID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected unwritten native session file, stat err = %v", err)
	}

	// Simulate node restart.
	if err := eng1.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st1.Close(); err != nil {
		t.Fatal(err)
	}

	piDrv2 := pi.New(pi.Config{BinaryPath: bin, AnalysisRoot: analysisRoot, CloseGrace: 50 * time.Millisecond})
	defer piDrv2.Close()
	st2, eng2 := startNode(piDrv2)

	res, err := eng2.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(), SessionID: bgID, Mode: domain.InputModeSend, Text: "manual-continuation-prompt",
	})
	if err != nil || res.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("manual continuation after restart = %+v, err = %v", res, err)
	}
	waitUntil(t, 5*time.Second, "manual continuation idle", func() bool {
		s, err := st2.GetSession(ctx, bgID)
		return err == nil && s.Status == domain.SessionStatusIdle
	})
	bgAfterContinue, err := st2.GetSession(ctx, bgID)
	if err != nil {
		t.Fatal(err)
	}
	if bgAfterContinue.ID != bgID || bgAfterContinue.Analysis == nil || !bgAfterContinue.Analysis.Fresh {
		t.Fatalf("lost session identity or restrictions: %+v", bgAfterContinue)
	}
	promptsRaw, err := os.ReadFile(promptLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(promptsRaw), "manual-continuation-prompt") || strings.Contains(string(promptsRaw), "automatic-inbox-body") {
		t.Fatalf("unexpected prompts sent to Pi:\n%s", string(promptsRaw))
	}

	// Control: once a turn was delivered, a missing native session file after restart must NOT be replaced.
	if err := eng2.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(bgAfterContinue.NativeSessionID); err != nil {
		t.Fatal(err)
	}

	piDrv3 := pi.New(pi.Config{BinaryPath: bin, AnalysisRoot: analysisRoot, CloseGrace: 50 * time.Millisecond})
	defer piDrv3.Close()
	st3, eng3 := startNode(piDrv3)
	defer func() {
		_ = eng3.Shutdown(ctx)
		_ = st3.Close()
	}()
	if _, err := eng3.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(), SessionID: bgID, Mode: domain.InputModeSend, Text: "must fail after missing delivered history",
	}); !errors.Is(err, domain.ErrNativeSessionNotFound) {
		t.Fatalf("expected ErrNativeSessionNotFound after delivered history vanished, got %v", err)
	}
}

type gatedFreshSendDriver struct {
	inboxDriver
	mu          sync.Mutex
	holdNext    bool
	uncertain   bool
	beforeWrite chan struct{}
	release     chan struct{}
}

func newGatedFreshSendDriver() *gatedFreshSendDriver {
	d := &gatedFreshSendDriver{inboxDriver: inboxDriver{newScriptedDriver("pi")}}
	d.onSend = func(s *scriptedSession, ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
		d.mu.Lock()
		hold := d.holdNext
		if hold {
			d.holdNext = false
		}
		unc := d.uncertain
		if unc {
			d.uncertain = false
		}
		bw, rel := d.beforeWrite, d.release
		d.mu.Unlock()
		if hold {
			select {
			case <-bw:
			default:
				close(bw)
			}
			select {
			case <-rel:
			case <-ctx.Done():
				return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: ctx.Err()}
			}
		}
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
		if err := guard.WithWriteAttempt(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.sentInputs = append(s.sentInputs, input)
		}); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
		if unc {
			return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain}
		}
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}
	return d
}

func (d *gatedFreshSendDriver) armHold() (beforeWrite, release chan struct{}) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.holdNext = true
	d.beforeWrite = make(chan struct{})
	d.release = make(chan struct{})
	return d.beforeWrite, d.release
}

func (d *gatedFreshSendDriver) armUncertain() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.uncertain = true
}

func acceptScheduleChangeErr(ctx context.Context, eng *engine.Engine, sessionID string, c domain.ScheduleChange) error {
	state, err := eng.SessionSchedules(ctx, sessionID)
	if err != nil {
		return err
	}
	if c.ExpectedSeq == 0 {
		c.ExpectedSeq = state.Seq
	}
	body, err := json.Marshal(map[string]any{"operation": "change_schedule", "sessionId": sessionID, "body": c})
	if err != nil {
		return err
	}
	_, err = eng.AcceptCommand(ctx, domain.IntakeSubmission{
		Address: domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: uuid.NewString()},
		Request: body,
	})
	return err
}

func TestPlaybookInboxFiniteCapAndExplicitRetryAfterNotSent(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dataDir, "zavod.sqlite")
	startNode := func(drv domain.HarnessDriver) (*store.Store, *engine.Engine) {
		t.Helper()
		st, err := store.OpenSeeded(ctx, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		eng, err := engine.New(engine.Config{
			NodeName: "cap-node", NodeRole: domain.NodeRoleLocal, Store: st,
			Workspace: workspace.New(dataDir), Drivers: map[string]domain.HarnessDriver{"pi": drv},
			ProcessKiller: &recordingKiller{},
		})
		if err != nil {
			_ = st.Close()
			t.Fatal(err)
		}
		if err := eng.Start(ctx); err != nil {
			_ = st.Close()
			t.Fatal(err)
		}
		return st, eng
	}

	drv1 := newGatedFreshSendDriver()
	st1, eng1 := startNode(drv1)

	inboxDir := t.TempDir()
	inboxFile := filepath.Join(inboxDir, "zavod-inbox.json")
	writeInbox := func(content string) {
		t.Helper()
		if err := os.WriteFile(inboxFile, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeInbox(`[{"id":"A1","version":"1","title":"First","body":"alpha-v1"}]`)

	created, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{
		Title: "Owner", Harness: "pi", ModelID: "gpt-5.4", ProjectPaths: []string{inboxDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerID := created.Session.ID
	if _, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(), SessionID: ownerID, Mode: domain.InputModeSend, Text: "seed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := drv1.latestSession(ownerID).completeLatestTurn(ctx, "Ready"); err != nil {
		t.Fatal(err)
	}

	mustChange := func(eng *engine.Engine, c domain.ScheduleChange) domain.SessionSchedules {
		t.Helper()
		if err := acceptScheduleChangeErr(ctx, eng, ownerID, c); err != nil {
			t.Fatalf("%s: %v", c.Action, err)
		}
		state, err := eng.SessionSchedules(ctx, ownerID)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}

	saved := mustChange(eng1, domain.ScheduleChange{Action: "save_playbook", Playbook: &domain.Playbook{Name: "Triage", Text: "Analyze task"}})
	enabled := mustChange(eng1, domain.ScheduleChange{Action: "enable"})
	draft := mustChange(eng1, domain.ScheduleChange{Action: "create", Spec: &domain.ScheduleSpec{
		Reason: "Inbox cap", Zone: "UTC", At: time.Now().UTC().Add(12 * time.Hour).Format("15:04"), Daily: true,
		PlaybookID: saved.Playbooks[0].ID, PlaybookVersion: 1, BindingID: enabled.InboxTargets[0].BindingID,
	}})
	ruleID := draft.Rules[0].ID
	mustChange(eng1, domain.ScheduleChange{Action: "approve_analysis", RuleID: ruleID, Plan: draft.Rules[0].AnalysisPlan, Limit: 1})

	// Swap source before first write -> proven not_sent, refunded run, 1 conversation created.
	bw, rel := drv1.armHold()
	first := mustChange(eng1, domain.ScheduleChange{Action: "check", RuleID: ruleID})
	bgID := first.Results[0].TargetSessionID
	seq1 := first.Results[0].Seq
	select {
	case <-bw:
	case <-time.After(5 * time.Second):
		t.Fatal("background delivery did not reach gate")
	}
	writeInbox(`[{"id":"A1","version":"2","title":"First","body":"alpha-v2"},{"id":"A2","version":"1","title":"Second","body":"beta-v1"}]`)
	close(rel)
	waitUntil(t, 5*time.Second, "not_sent after source swap", func() bool {
		cur, err := eng1.SessionSchedules(ctx, ownerID)
		return err == nil && len(cur.Results) == 1 && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateNotSent)
	})

	// Next check with new item A2 must NOT create a second background conversation under limit=1.
	afterCheck := mustChange(eng1, domain.ScheduleChange{Action: "check", RuleID: ruleID})
	if r := afterCheck.Rules[0]; r.State != domain.ScheduleActive || r.Analysis.Remaining != 1 || r.Analysis.Reserved != 0 || r.Analysis.Created != 1 {
		t.Fatalf("unexpected rule accounting after not_sent: %+v", r)
	}
	if c := afterCheck.Rules[0].LastCheck; c == nil || c.NewCount != 0 || c.Updated != 1 || c.Unprocessed != 1 || c.Reason != "session_limit" {
		t.Fatalf("expected session_limit for A2, got %+v", c)
	}
	if afterCheck.Rules[0].Alert != "analysis_blocked" {
		t.Fatal("missing first conversation limit alert")
	}
	mustChange(eng1, domain.ScheduleChange{Action: "dismiss", RuleID: ruleID})
	sessions, err := st1.ListSessions(ctx, domain.SessionListFilter{})
	if err != nil || len(sessions) != 2 {
		t.Fatalf("expected strictly 2 sessions (owner + 1 bg), got %d, err=%v", len(sessions), err)
	}

	// Restart node and check again with A3: finite upper bound survives restart.
	if err := eng1.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st1.Close(); err != nil {
		t.Fatal(err)
	}
	drv2 := newGatedFreshSendDriver()
	st2, eng2 := startNode(drv2)
	defer func() {
		_ = eng2.Shutdown(ctx)
		_ = st2.Close()
	}()
	recheck := mustChange(eng2, domain.ScheduleChange{Action: "check", RuleID: ruleID})
	if r := recheck.Rules[0]; r.Alert != "" || r.LastCheck == nil || r.LastCheck.Reason != "session_limit" {
		t.Fatalf("unchanged inbox should keep a dismissed cap visible only on the rule: %+v", r)
	}
	writeInbox(`[{"id":"A1","version":"2","title":"First","body":"alpha-v2"},{"id":"A2","version":"1","title":"Second","body":"beta-v1"},{"id":"A3","version":"1","title":"Third","body":"gamma-v1"}]`)
	afterRestart := mustChange(eng2, domain.ScheduleChange{Action: "check", RuleID: ruleID})
	if afterRestart.Rules[0].Alert != "analysis_blocked" {
		t.Fatal("a higher number of skipped tasks should signal the cap again")
	}
	sessions, err = st2.ListSessions(ctx, domain.SessionListFilter{})
	if err != nil || len(sessions) != 2 {
		t.Fatalf("cap broken after restart: %d sessions, err=%v", len(sessions), err)
	}
	fu := afterRestart.Results[0].FollowUp
	if fu == nil || fu.Mode != "retry" || fu.Version != "2" || fu.Plan == "" {
		t.Fatalf("expected explicit retry followUp for A1 v2, got %+v", fu)
	}

	// If file drifts before retry admission, server rejects and asks for a fresh check.
	writeInbox(`[{"id":"A1","version":"3","title":"First","body":"alpha-v3"}]`)
	if err := acceptScheduleChangeErr(ctx, eng2, ownerID, domain.ScheduleChange{
		Action: "rerun_playbook", RuleID: ruleID, ResultSeq: seq1, VersionID: fu.Version, Plan: fu.Plan,
	}); !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), "inbox snapshot changed") {
		t.Fatalf("expected snapshot drift conflict before retry, got %v", err)
	}

	// Re-check observes v3, then explicit retry executes in the SAME living background session bgID.
	rechecked := mustChange(eng2, domain.ScheduleChange{Action: "check", RuleID: ruleID})
	fu3 := rechecked.Results[0].FollowUp
	if fu3 == nil || fu3.Mode != "retry" || fu3.Version != "3" || fu3.Plan == "" {
		t.Fatalf("expected retry followUp for v3, got %+v", fu3)
	}
	mustChange(eng2, domain.ScheduleChange{
		Action: "rerun_playbook", RuleID: ruleID, ResultSeq: seq1, VersionID: fu3.Version, Plan: fu3.Plan,
	})
	waitUntil(t, 5*time.Second, "retry delivered in same bg session", func() bool {
		cur, err := eng2.SessionSchedules(ctx, ownerID)
		return err == nil && len(cur.Results) == 2 && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
	})
	if err := drv2.latestSession(bgID).completeLatestTurn(ctx, "Retried ok"); err != nil {
		t.Fatal(err)
	}

	final, err := eng2.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err = st2.ListSessions(ctx, domain.SessionListFilter{})
	if err != nil || len(sessions) != 2 {
		t.Fatalf("retry created an extra session: %d", len(sessions))
	}
	if inputs := drv2.latestSession(bgID).inputs(); len(inputs) != 1 || !strings.Contains(inputs[0].Text, "alpha-v3") {
		t.Fatalf("expected retried v3 payload in same bg session, got %+v", inputs)
	}
	if len(final.Results) != 2 || final.Results[0].Trigger != "inbox_retry" || final.Results[0].PreviousResultSeq != seq1 || final.Results[0].Object.Version != "3" || final.Results[0].Analysis.Status != "completed" {
		t.Fatalf("unexpected retry result: %+v", final.Results[0])
	}
	if final.Results[1].Seq != seq1 || final.Results[1].Object.Version != "1" || final.Results[1].Analysis.DeliveryState != string(domain.DeliveryStateNotSent) {
		t.Fatalf("original not_sent result altered: %+v", final.Results[1])
	}
	if r := final.Rules[0]; r.State != domain.SchedulePaused || r.Alert != "analysis_limit" || r.Analysis.Remaining != 0 || r.Analysis.Created != 1 {
		t.Fatalf("expected exhausted paused rule with created=1, got %+v", r)
	}

	// Control: uncertain delivery NEVER offers retry and rerun_playbook is rejected.
	mustChange(eng2, domain.ScheduleChange{Action: "approve_analysis", RuleID: ruleID, Plan: final.Rules[0].AnalysisPlan, Limit: 2})
	writeInbox(`[{"id":"A1","version":"3","title":"First","body":"alpha-v3"},{"id":"U1","version":"1","title":"Uncertain","body":"unc-body"}]`)
	drv2.armUncertain()
	uncView := mustChange(eng2, domain.ScheduleChange{Action: "check", RuleID: ruleID})
	uncSeq := uncView.Results[0].Seq
	waitUntil(t, 5*time.Second, "uncertain settled", func() bool {
		cur, err := eng2.SessionSchedules(ctx, ownerID)
		return err == nil && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateUncertain)
	})
	afterUnc, err := eng2.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if afterUnc.Results[0].FollowUp != nil {
		t.Fatalf("uncertain result must not offer retry followUp: %+v", afterUnc.Results[0].FollowUp)
	}
	if err := acceptScheduleChangeErr(ctx, eng2, ownerID, domain.ScheduleChange{
		Action: "rerun_playbook", RuleID: ruleID, ResultSeq: uncSeq, VersionID: "1", Plan: "any",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("uncertain rerun must fail with conflict, got %v", err)
	}
}

func TestPlaybookInboxUpdateAnalysisAndProtections(t *testing.T) {
	ctx := t.Context()
	drv := newGatedFreshSendDriver()
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()

	inboxDir := t.TempDir()
	inboxFile := filepath.Join(inboxDir, "zavod-inbox.json")
	writeInbox := func(content string) {
		t.Helper()
		if err := os.WriteFile(inboxFile, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeInbox(`[{"id":"T1","version":"1","title":"Task","body":"body-v1"}]`)

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title: "Owner", Harness: "pi", ModelID: "gpt-5.4", ProjectPaths: []string{inboxDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerID := created.Session.ID
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(), SessionID: ownerID, Mode: domain.InputModeSend, Text: "seed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(ownerID).completeLatestTurn(ctx, "Ready"); err != nil {
		t.Fatal(err)
	}
	mustChange := func(c domain.ScheduleChange) domain.SessionSchedules {
		t.Helper()
		if err := acceptScheduleChangeErr(ctx, eng, ownerID, c); err != nil {
			t.Fatalf("%s: %v", c.Action, err)
		}
		state, err := eng.SessionSchedules(ctx, ownerID)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}

	saved := mustChange(domain.ScheduleChange{Action: "save_playbook", Playbook: &domain.Playbook{Name: "Review", Text: "Inspect task"}})
	enabled := mustChange(domain.ScheduleChange{Action: "enable"})
	bindingID := enabled.InboxTargets[0].BindingID
	draft := mustChange(domain.ScheduleChange{Action: "create", Spec: &domain.ScheduleSpec{
		Reason: "Inbox", Zone: "UTC", At: time.Now().UTC().Add(12 * time.Hour).Format("15:04"), Daily: true,
		PlaybookID: saved.Playbooks[0].ID, PlaybookVersion: 1, BindingID: bindingID,
	}})
	ruleID := draft.Rules[0].ID
	for _, limit := range []int{0, 11} {
		if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
			Action: "approve_analysis", RuleID: ruleID, Plan: draft.Rules[0].AnalysisPlan, Limit: limit,
		}); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("invalid limit %d: got %v, want bad request", limit, err)
		}
	}
	// Start with limit=1 so 1/1 exhaustion + raise limit -> update rerun is proven end-to-end.
	mustChange(domain.ScheduleChange{Action: "approve_analysis", RuleID: ruleID, Plan: draft.Rules[0].AnalysisPlan, Limit: 1})
	first := mustChange(domain.ScheduleChange{Action: "check", RuleID: ruleID})
	bgID := first.Results[0].TargetSessionID
	seq1 := first.Results[0].Seq
	waitUntil(t, 5*time.Second, "v1 delivered", func() bool {
		cur, err := eng.SessionSchedules(ctx, ownerID)
		return err == nil && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
	})
	if err := drv.latestSession(bgID).completeLatestTurn(ctx, "v1 analyzed"); err != nil {
		t.Fatal(err)
	}

	exhausted, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil || exhausted.Rules[0].State != domain.SchedulePaused || exhausted.Rules[0].Alert != "analysis_limit" {
		t.Fatalf("expected 1/1 rule auto-paused with analysis_limit: %+v, err=%v", exhausted.Rules, err)
	}

	// Operator increases limit 1->4 and checks updated v2.
	mustChange(domain.ScheduleChange{Action: "approve_analysis", RuleID: ruleID, Plan: exhausted.Rules[0].AnalysisPlan, Limit: 4})
	writeInbox(`[{"id":"T1","version":"2","title":"Task","body":"body-v2"}]`)
	checked := mustChange(domain.ScheduleChange{Action: "check", RuleID: ruleID})
	if len(checked.Results) != 1 || checked.Results[0].Analysis.Status != "completed" || checked.Results[0].Object.Version != "1" || checked.Results[0].UpdatedVersion != "2" {
		t.Fatalf("update detection must preserve completed v1 and mark updatedVersion=2: %+v", checked.Results)
	}
	fu := checked.Results[0].FollowUp
	if fu == nil || fu.Mode != "update" || fu.Version != "2" || fu.Plan == "" {
		t.Fatalf("expected update followUp for v2, got %+v", fu)
	}

	// Persist a message without waking the worker. A busy queue alone must
	// suppress the offer even while the owner has no running turn.
	queued, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: uuid.NewString(), SessionID: ownerID, Text: "queued work", BodyHash: "owner-queued",
	})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if offer := pending.Results[0].FollowUp; offer == nil || offer.Reason != "queue" || offer.Plan != "" {
		t.Errorf("follow-up while owner has queued work: %+v", offer)
	}
	if _, err := st.DeleteQueuedMessage(ctx, ownerID, queued.ID); err != nil {
		t.Fatal(err)
	}

	// Protection 1: MCP / agent cannot call rerun_playbook.
	if _, err := eng.OwnSchedules(ctx, ownerID, &domain.ScheduleChange{
		Action: "rerun_playbook", ExpectedSeq: checked.Seq, RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: fu.Plan,
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("agent rerun_playbook must be forbidden, got %v", err)
	}

	// Protection 2: Source drift at admission rejects and asks for a fresh check.
	writeInbox(`[{"id":"T1","version":"2","title":"Task","body":"body-v2-tampered"}]`)
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
		Action: "rerun_playbook", RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: fu.Plan,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected conflict on content drift, got %v", err)
	}
	writeInbox(`[{"id":"T1","version":"2","title":"Task","body":"body-v2"}]`)

	// Protection 3: Busy target session blocks update analysis.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(), SessionID: bgID, Mode: domain.InputModeSend, Text: "manual busy turn",
	}); err != nil {
		t.Fatal(err)
	}
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
		Action: "rerun_playbook", RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: fu.Plan,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("busy target must block rerun_playbook, got %v", err)
	}
	if err := drv.latestSession(bgID).completeLatestTurn(ctx, "manual done"); err != nil {
		t.Fatal(err)
	}

	// Protection 4: Stop on target pauses queue and blocks update analysis until resumed.
	if err := eng.StopSession(ctx, bgID); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "target stopped", func() bool {
		s, err := st.GetSession(ctx, bgID)
		return err == nil && s.QueuePaused && s.Status != domain.SessionStatusStopping
	})
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
		Action: "rerun_playbook", RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: fu.Plan,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stopped target must block rerun_playbook, got %v", err)
	}
	// Clear empty pause on target via explicit manual turn.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(), SessionID: bgID, Mode: domain.InputModeSend, Text: "resume target",
	}); err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(bgID).completeLatestTurn(ctx, "resumed"); err != nil {
		t.Fatal(err)
	}

	// Protection 5: Revoke / pause blocks rerun and invalidates old plan after re-approval.
	paused := mustChange(domain.ScheduleChange{Action: "pause", RuleID: ruleID})
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
		Action: "rerun_playbook", RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: fu.Plan,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("paused rule must block rerun_playbook, got %v", err)
	}
	reapproved := mustChange(domain.ScheduleChange{Action: "approve_analysis", RuleID: ruleID, Plan: paused.Rules[0].AnalysisPlan, Limit: 4})
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
		Action: "rerun_playbook", RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: fu.Plan,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale plan from before re-approval must fail, got %v", err)
	}

	// Happy path: fresh plan analyzes v2 in the SAME background session bgID without overwriting v1.
	freshFU := reapproved.Results[0].FollowUp
	if freshFU == nil || freshFU.Plan == "" || freshFU.Plan == fu.Plan {
		t.Fatalf("expected rotated plan after re-approval, got %+v", freshFU)
	}
	mustChange(domain.ScheduleChange{
		Action: "rerun_playbook", RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: freshFU.Plan,
	})
	waitUntil(t, 5*time.Second, "v2 delivered", func() bool {
		cur, err := eng.SessionSchedules(ctx, ownerID)
		return err == nil && len(cur.Results) == 2 && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
	})
	if err := drv.latestSession(bgID).completeLatestTurn(ctx, "v2 analyzed"); err != nil {
		t.Fatal(err)
	}
	afterV2, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	seq2 := afterV2.Results[0].Seq
	if afterV2.Results[0].Trigger != "inbox_update" || afterV2.Results[0].PreviousResultSeq != seq1 || afterV2.Results[0].Object.Version != "2" || afterV2.Results[0].Analysis.Status != "completed" {
		t.Fatalf("unexpected v2 result: %+v", afterV2.Results[0])
	}
	if afterV2.Results[1].Seq != seq1 || afterV2.Results[1].Object.Version != "1" || afterV2.Results[1].Analysis.Status != "completed" || afterV2.Results[1].UpdatedVersion != "" || afterV2.Results[1].FollowUp != nil {
		t.Fatalf("old v1 result corrupted or kept stale followUp: %+v", afterV2.Results[1])
	}
	if g := afterV2.Rules[0].Analysis; g.Created != 1 || g.Remaining != 2 {
		t.Fatalf("expected created=1 remaining=2 after v2 update in same session, got %+v", g)
	}
	if inputs := drv.latestSession(bgID).inputs(); !strings.Contains(inputs[len(inputs)-1].Text, "body-v2") {
		t.Fatalf("bg session did not receive v2 payload: %+v", inputs)
	}

	// Removing and returning an already-analyzed unchanged item must not re-offer an update.
	writeInbox(`[]`)
	_ = mustChange(domain.ScheduleChange{Action: "check", RuleID: ruleID})
	writeInbox(`[{"id":"T1","version":"2","title":"Task","body":"body-v2"}]`)
	unchangedReturn := mustChange(domain.ScheduleChange{Action: "check", RuleID: ruleID})
	if unchangedReturn.Results[0].FollowUp != nil || unchangedReturn.Results[0].UpdatedVersion != "" || len(unchangedReturn.Results) != 2 {
		t.Fatalf("returning unchanged v2 created spurious follow-up: %+v", unchangedReturn.Results[0])
	}

	// Protection 6: Stale resultSeq=seq1 rejected once v3 arrives; removing v3 clears the offer until it returns.
	writeInbox(`[{"id":"T1","version":"3","title":"Task","body":"body-v3"}]`)
	v3Check := mustChange(domain.ScheduleChange{Action: "check", RuleID: ruleID})
	fuV3 := v3Check.Results[0].FollowUp
	if fuV3 == nil || fuV3.Version != "3" || fuV3.Plan == "" {
		t.Fatalf("expected v3 followUp on seq2, got %+v", v3Check.Results[0])
	}
	// Reverting to the processed version clears the offer and signal in the same check.
	writeInbox(`[{"id":"T1","version":"2","title":"Task","body":"body-v2"}]`)
	reverted := mustChange(domain.ScheduleChange{Action: "check", RuleID: ruleID})
	if reverted.Rules[0].Alert != "" || reverted.Results[0].FollowUp != nil || len(reverted.Results) != 2 {
		t.Errorf("reverted item still signalled: %+v", reverted.Rules[0])
	}
	writeInbox(`[{"id":"T1","version":"3","title":"Task","body":"body-v3"}]`)
	_ = mustChange(domain.ScheduleChange{Action: "check", RuleID: ruleID})
	writeInbox(`[]`)
	v3Absent := mustChange(domain.ScheduleChange{Action: "check", RuleID: ruleID})
	if fuAbs := v3Absent.Results[0].FollowUp; fuAbs == nil || fuAbs.Mode != "update" || fuAbs.Plan != "" || fuAbs.Reason != "item_removed" || v3Absent.Results[0].UpdatedVersion != "" || v3Absent.Rules[0].Analysis.Created != 1 {
		t.Fatalf("absent v3 must report item_removed without plan while preserving created=1: res=%+v rule=%+v", v3Absent.Results[0], v3Absent.Rules[0])
	}
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
		Action: "rerun_playbook", RuleID: ruleID, ResultSeq: seq2, VersionID: "3", Plan: fuV3.Plan,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale rerun after removal must fail with conflict, got %v", err)
	}
	writeInbox(`[{"id":"T1","version":"3","title":"Task","body":"body-v3"}]`)
	v3Check = mustChange(domain.ScheduleChange{Action: "check", RuleID: ruleID})
	fuV3 = v3Check.Results[0].FollowUp
	if fuV3 == nil || fuV3.Mode != "update" || fuV3.Version != "3" || fuV3.Plan == "" || v3Check.Rules[0].Alert != domain.ScheduleChanged {
		t.Fatalf("expected restored v3 followUp and signal, got %+v and %q", v3Check.Results[0], v3Check.Rules[0].Alert)
	}
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
		Action: "rerun_playbook", RuleID: ruleID, ResultSeq: seq1, VersionID: "3", Plan: fuV3.Plan,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale resultSeq=seq1 must be rejected, got %v", err)
	}
	bw, rel := drv.armHold()
	mustChange(domain.ScheduleChange{
		Action: "rerun_playbook", RuleID: ruleID, ResultSeq: seq2, VersionID: "3", Plan: fuV3.Plan,
	})
	select {
	case <-bw:
	case <-time.After(5 * time.Second):
		t.Fatal("v3 delivery did not reach pre-write gate")
	}
	writeInbox(`[{"id":"T1","version":"4","title":"Task","body":"body-v4"}]`)
	close(rel)
	waitUntil(t, 5*time.Second, "v3 aborted on pre-write drift", func() bool {
		cur, err := eng.SessionSchedules(ctx, ownerID)
		return err == nil && len(cur.Results) == 3 && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateNotSent)
	})
	afterDrift, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	seq3 := afterDrift.Results[0].Seq
	if afterDrift.Results[0].Analysis.Reason != "source_changed" || afterDrift.Rules[0].Analysis.Remaining != 2 {
		t.Fatalf("expected source_changed with 0 charge, got res=%+v grant=%+v", afterDrift.Results[0].Analysis, afterDrift.Rules[0].Analysis)
	}
	// Removing a confirmed not_sent item also clears retry plan until it returns, without auto-running.
	writeInbox(`[]`)
	retryAbsent := mustChange(domain.ScheduleChange{Action: "check", RuleID: ruleID})
	if fuAbs := retryAbsent.Results[0].FollowUp; fuAbs == nil || fuAbs.Mode != "retry" || fuAbs.Plan != "" || fuAbs.Reason != "item_removed" {
		t.Fatalf("absent not_sent item must report retry item_removed without plan: %+v", fuAbs)
	}
	writeInbox(`[{"id":"T1","version":"4","title":"Task","body":"body-v4"}]`)
	retryBack := mustChange(domain.ScheduleChange{Action: "check", RuleID: ruleID})
	if fuBack := retryBack.Results[0].FollowUp; fuBack == nil || fuBack.Mode != "retry" || fuBack.Plan == "" || len(retryBack.Results) != 3 {
		t.Fatalf("returned not_sent item must restore retry plan without auto-run: %+v", retryBack.Results[0])
	}

	// Protection 7: Project detach blocks follow-up and marks reason=project_detached.
	if err := eng.DetachProject(ctx, ownerID, enabled.InboxTargets[0].Name); err != nil {
		t.Fatal(err)
	}
	detachedView, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if fuDet := detachedView.Results[0].FollowUp; fuDet == nil || fuDet.Plan != "" || fuDet.Reason != "project_detached" {
		t.Fatalf("expected project_detached followUp reason, got %+v", fuDet)
	}
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
		Action: "rerun_playbook", RuleID: ruleID, ResultSeq: seq3, VersionID: "3", Plan: "any",
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("detached project rerun must be forbidden, got %v", err)
	}

	// Protection 8: Deleted target session refuses follow-up cleanly.
	if err := eng.DeleteSession(ctx, bgID); err != nil {
		t.Fatal(err)
	}
	deletedView, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if deletedView.Results[0].FollowUp != nil || deletedView.Results[0].Analysis.Status != "deleted" {
		t.Fatalf("deleted target should show deleted status without followUp: %+v", deletedView.Results[0])
	}
}

type watchHeadProbe struct {
	*workspace.Inspector
	head atomic.Pointer[string]
}

func (p *watchHeadProbe) ProjectHead(context.Context, domain.ProjectRef) (string, error) {
	return *p.head.Load(), nil
}

func TestDailyPlaybookLimitExhaustionAndWatchFreeSignals(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	probe := &watchHeadProbe{Inspector: workspace.New(dataDir)}
	h1 := "commit-1"
	probe.head.Store(&h1)

	drv := newGatedFreshSendDriver()
	st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(engine.Config{
		NodeName: "daily-node", NodeRole: domain.NodeRoleLocal, Store: st,
		Workspace: probe, Drivers: map[string]domain.HarnessDriver{"pi": drv},
		ProcessKiller: &recordingKiller{},
	})
	if err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()

	// Create a local project dir for inbox 10/10 and attach a repo binding for the watch control.
	repoDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inboxFile := filepath.Join(repoDir, "zavod-inbox.json")
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title: "DailyAndWatch", Harness: "pi", ModelID: "gpt-5.4",
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerID := created.Session.ID
	watchProj, _, err := st.AttachProject(ctx, ownerID, domain.ProjectRef{
		Name: "repo", Kind: domain.ProjectKindRepo, CanonicalPath: repoDir,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(), SessionID: ownerID, Mode: domain.InputModeSend, Text: "seed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(ownerID).completeLatestTurn(ctx, "Ready"); err != nil {
		t.Fatal(err)
	}
	mustChange := func(c domain.ScheduleChange) domain.SessionSchedules {
		t.Helper()
		if err := acceptScheduleChangeErr(ctx, eng, ownerID, c); err != nil {
			t.Fatalf("%s: %v", c.Action, err)
		}
		state, err := eng.SessionSchedules(ctx, ownerID)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}

	saved := mustChange(domain.ScheduleChange{Action: "save_playbook", Playbook: &domain.Playbook{Name: "Morning", Text: "Summarize status"}})
	mustChange(domain.ScheduleChange{Action: "enable"})
	atSoon := time.Now().UTC().Add(2 * time.Second).Format("15:04:05")
	draft := mustChange(domain.ScheduleChange{Action: "create", Spec: &domain.ScheduleSpec{
		Reason: "Daily digest", Zone: "UTC", At: atSoon, Daily: true,
		PlaybookID: saved.Playbooks[0].ID, PlaybookVersion: 1,
	}})
	dailyID := draft.Rules[0].ID
	work := drv.latestSession(ownerID)
	approved := mustChange(domain.ScheduleChange{Action: "approve_analysis", RuleID: dailyID, Plan: draft.Rules[0].AnalysisPlan, Limit: 1})
	if approved.AnalysisOnly || drv.latestSession(ownerID) != work || drv.startCount.Load() != 1 {
		t.Fatal("daily approval modified the working session or started an early analysis")
	}

	// Wait for the single daily run to fire and deliver, then complete it.
	waitUntil(t, 8*time.Second, "daily run delivered", func() bool {
		cur, err := eng.SessionSchedules(ctx, ownerID)
		return err == nil && len(cur.Results) == 1 && cur.Results[0].Analysis != nil && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
	})
	delivered, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil || len(delivered.Results) != 1 || delivered.Results[0].TargetSessionID == "" || delivered.Results[0].TargetSessionID == ownerID {
		t.Fatalf("expected a separate daily target, got %+v, %v", delivered.Results, err)
	}
	if err := drv.latestSession(delivered.Results[0].TargetSessionID).completeLatestTurn(ctx, "Digest ready"); err != nil {
		t.Fatal(err)
	}

	// Rule must auto-pause with single analysis_limit signal and zero blocked/limit results.
	afterDaily, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	daily := afterDaily.Rules[0]
	if daily.State != domain.SchedulePaused || daily.NextAt != nil || daily.Alert != "analysis_limit" || daily.Analysis.Remaining != 0 || daily.Analysis.Revoked {
		t.Fatalf("expected auto-paused exhausted daily rule, got %+v", daily)
	}
	if len(afterDaily.Results) != 1 || afterDaily.Results[0].Analysis.Status != "completed" {
		t.Fatalf("expected exactly 1 completed result and no blocked/limit spam, got %+v", afterDaily.Results)
	}
	if nextRule, _, err := st.NextSchedule(ctx, "timer", nil); err != nil || nextRule != nil {
		t.Fatalf("exhausted daily rule must not remain scheduled: next=%+v err=%v", nextRule, err)
	}
	// Dismissing rule alert clears analysis_limit; raising limit resumes cleanly.
	mustChange(domain.ScheduleChange{Action: "dismiss", RuleID: dailyID})
	dismissed, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil || dismissed.Rules[0].Alert == "analysis_limit" {
		t.Fatalf("analysis_limit not dismissed: %+v, err=%v", dismissed.Rules[0], err)
	}
	if dismissed.Rules[0].AnalysisPlan == "" {
		t.Fatal("expected AnalysisPlan for raising 1/1 limit up to 10")
	}
	mustChange(domain.ScheduleChange{Action: "approve_analysis", RuleID: dailyID, Plan: dismissed.Rules[0].AnalysisPlan, Limit: 2})
	mustChange(domain.ScheduleChange{Action: "pause", RuleID: dailyID})

	// Temporary reserve vs spend on inbox: an in-flight reserve under limit=1 must NOT be overtaken or treated as exhausted.
	if err := os.WriteFile(inboxFile, []byte(`[{"id":"R1","version":"1","title":"One","body":"one"},{"id":"R2","version":"1","title":"Two","body":"two"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	resDraft := mustChange(domain.ScheduleChange{Action: "create", Spec: &domain.ScheduleSpec{
		Reason: "Reserve check", Zone: "UTC", At: time.Now().UTC().Add(12 * time.Hour).Format("15:04"), Daily: true,
		PlaybookID: saved.Playbooks[0].ID, PlaybookVersion: 1, BindingID: watchProj.BindingID,
	}})
	var resRule domain.Schedule
	for _, r := range resDraft.Rules {
		if r.Spec.Reason == "Reserve check" {
			resRule = r
			break
		}
	}
	mustChange(domain.ScheduleChange{Action: "approve_analysis", RuleID: resRule.ID, Plan: resRule.AnalysisPlan, Limit: 1})
	bw, rel := drv.armHold()
	firstRes := mustChange(domain.ScheduleChange{Action: "check", RuleID: resRule.ID})
	if len(firstRes.Results) == 0 || firstRes.Results[0].RuleID != resRule.ID {
		t.Fatalf("expected inbox check result for %s, got %+v (rules=%+v)", resRule.ID, firstRes.Results, firstRes.Rules)
	}
	bgResID := firstRes.Results[0].TargetSessionID
	select {
	case <-bw:
	case <-time.After(5 * time.Second):
		t.Fatal("reserved delivery did not reach gate")
	}
	// Trigger a second check while R1 is still reserved: must report Reason="reserved", keep rule active, and NOT abort R1.
	duringRes := mustChange(domain.ScheduleChange{Action: "check", RuleID: resRule.ID})
	for _, r := range duringRes.Rules {
		if r.ID == resRule.ID {
			if r.State != domain.ScheduleActive || r.Analysis.Remaining != 1 || r.Analysis.Reserved != 1 || r.LastCheck.Reason != "reserved" {
				t.Fatalf("temporary reserve confused with exhaustion: %+v", r)
			}
		}
	}
	close(rel)
	waitUntil(t, 5*time.Second, "reserved R1 delivered", func() bool {
		cur, err := eng.SessionSchedules(ctx, ownerID)
		return err == nil && cur.Results[0].RuleID == resRule.ID && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
	})
	if err := drv.latestSession(bgResID).completeLatestTurn(ctx, "R1 ok"); err != nil {
		t.Fatal(err)
	}

	// Ten deliveries leave the eleventh object in the same feed.
	afterR1, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range afterR1.Rules {
		if r.ID == resRule.ID {
			if r.State != domain.SchedulePaused || r.Alert != "analysis_limit" || r.AnalysisPlan == "" {
				t.Fatalf("expected 1/1 inbox rule paused with analysis_limit and extension plan: %+v", r)
			}
			mustChange(domain.ScheduleChange{Action: "approve_analysis", RuleID: resRule.ID, Plan: r.AnalysisPlan, Limit: 10})
			break
		}
	}
	allTen := make([]domain.InboxItem, 0, 10)
	allTen = append(allTen, domain.InboxItem{InboxRef: domain.InboxRef{ID: "R1", Version: "1"}, Title: "One", Body: "one"})
	for i := 2; i <= 10; i++ {
		idStr := "R" + string(rune('0'+i))
		if i == 10 {
			idStr = "R10"
		}
		allTen = append(allTen, domain.InboxItem{InboxRef: domain.InboxRef{ID: idStr, Version: "1"}, Title: idStr, Body: "body-" + idStr})
	}
	allTen = append(allTen, domain.InboxItem{InboxRef: domain.InboxRef{ID: "R11", Version: "1"}, Title: "Eleven", Body: "eleven"})
	rawTen, err := json.Marshal(allTen)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inboxFile, rawTen, 0o644); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		before, err := eng.SessionSchedules(ctx, ownerID)
		if err != nil {
			t.Fatal(err)
		}
		beforeCount := len(before.Results)
		step := mustChange(domain.ScheduleChange{Action: "check", RuleID: resRule.ID})
		added := len(step.Results) - beforeCount
		if added <= 0 {
			break
		}
		waitUntil(t, 5*time.Second, "batch delivered", func() bool {
			cur, err := eng.SessionSchedules(ctx, ownerID)
			if err != nil {
				return false
			}
			for j := range added {
				if cur.Results[j].Analysis.DeliveryState != string(domain.DeliveryStateDelivered) {
					return false
				}
			}
			return true
		})
		for j := range added {
			if err := drv.latestSession(step.Results[j].TargetSessionID).completeLatestTurn(ctx, "ok"); err != nil {
				t.Fatal(err)
			}
		}
	}
	atTen, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	var plan string
	for _, r := range atTen.Rules {
		if r.ID == resRule.ID {
			if r.State != domain.SchedulePaused || r.Alert != "analysis_limit" || r.Analysis.Remaining != 0 || r.Analysis.Limit != 10 || r.Analysis.Created != 10 || r.LastCheck.Unprocessed != 1 {
				t.Fatalf("expected 10/10 with one unprocessed item, got %+v", r)
			}
			plan = r.AnalysisPlan
		}
	}
	if plan == "" {
		t.Fatal("no offer to renew the existing inbox rule")
	}
	for limit, want := range map[int]error{10: domain.ErrConflict, 21: domain.ErrBadRequest} {
		if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
			Action: "approve_analysis", RuleID: resRule.ID, Plan: plan, Limit: limit,
		}); !errors.Is(err, want) {
			t.Fatalf("limit=%d on 10/10 rule: got %v, want %v", limit, err, want)
		}
	}
	mustChange(domain.ScheduleChange{Action: "approve_analysis", RuleID: resRule.ID, Plan: plan, Limit: 11})
	eleven := mustChange(domain.ScheduleChange{Action: "check", RuleID: resRule.ID})
	if len(eleven.Results) != len(atTen.Results)+1 || eleven.Results[0].Object.ID != "R11" {
		t.Fatalf("renewal started from the beginning: %+v", eleven.Results[0])
	}
	waitUntil(t, 5*time.Second, "only the eleventh item delivered", func() bool {
		cur, err := eng.SessionSchedules(ctx, ownerID)
		return err == nil && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
	})
	if err := drv.latestSession(eleven.Results[0].TargetSessionID).completeLatestTurn(ctx, "ok"); err != nil {
		t.Fatal(err)
	}

	// Ordinary Git watch with exhausted analysis grant (limit=1) MUST still emit free changed signals.
	watchCreated := mustChange(domain.ScheduleChange{Action: "watch", Spec: &domain.ScheduleSpec{
		Reason: "Watch repo", Zone: "UTC", At: time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04"), Daily: false, BindingID: watchProj.BindingID,
	}})
	var watchRule domain.Schedule
	for _, r := range watchCreated.Rules {
		if r.Watch != nil {
			watchRule = r
			break
		}
	}
	approved = mustChange(domain.ScheduleChange{Action: "approve_analysis", RuleID: watchRule.ID, Plan: watchRule.AnalysisPlan, Limit: 1})
	if approved.AnalysisOnly || drv.latestSession(ownerID) != work {
		t.Fatal("watch approval changed the working session")
	}
	h2 := "commit-2"
	probe.head.Store(&h2)
	mustChange(domain.ScheduleChange{Action: "check", RuleID: watchRule.ID})
	waitUntil(t, 5*time.Second, "watch first analysis delivered", func() bool {
		cur, err := eng.SessionSchedules(ctx, ownerID)
		return err == nil && cur.Results[0].RuleID == watchRule.ID && cur.Results[0].Analysis != nil && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
	})
	delivered, err = eng.SessionSchedules(ctx, ownerID)
	if err != nil || len(delivered.Results) == 0 || delivered.Results[0].TargetSessionID == "" || delivered.Results[0].TargetSessionID == ownerID {
		t.Fatalf("expected a separate watch target, got %+v, %v", delivered.Results, err)
	}
	if err := drv.latestSession(delivered.Results[0].TargetSessionID).completeLatestTurn(ctx, "Explained commit-2"); err != nil {
		t.Fatal(err)
	}
	// Commit 3 arrives after watch analysis limit (1/1) is exhausted: watch stays active and emits free changed signal.
	h3 := "commit-3"
	probe.head.Store(&h3)
	afterH3 := mustChange(domain.ScheduleChange{Action: "check", RuleID: watchRule.ID})
	var watchAfter domain.Schedule
	for _, r := range afterH3.Rules {
		if r.ID == watchRule.ID {
			watchAfter = r
			break
		}
	}
	if watchAfter.State != domain.ScheduleActive {
		t.Fatalf("watch must remain active for free signals after analysis limit exhaustion: %+v", watchAfter)
	}
	if afterH3.Results[0].RuleID != watchRule.ID || afterH3.Results[0].Outcome != domain.ScheduleChanged || afterH3.Results[0].Head != "commit-3" || afterH3.Results[0].Analysis != nil {
		t.Fatalf("expected free changed signal without analysis block for commit-3, got %+v", afterH3.Results[0])
	}

	// Mixed signals + authority check: manual failure takes priority over the watch signal,
	// MCP cannot dismiss, wrong/missing ruleId is rejected, and exact manual dismiss restores the watch signal.
	gitSeq := afterH3.Results[0].Seq
	mustChange(domain.ScheduleChange{Action: "dismiss", RuleID: resRule.ID})
	if row, err := st.GetShellSession(ctx, "", ownerID); err != nil || row.ScheduleAlert != domain.ScheduleChanged {
		t.Fatalf("watch alert before manual failure = %q (err=%v), want %q", row.ScheduleAlert, err, domain.ScheduleChanged)
	}
	book := saved.Playbooks[0]
	cur, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	prevCount := len(cur.Results)
	mustChange(domain.ScheduleChange{Action: "run_playbook", PlaybookID: book.ID, PlaybookVersion: book.Version, Plan: cur.Playbooks[0].RunPlan})
	var manualRes domain.ScheduleResult
	waitUntil(t, 5*time.Second, "manual run delivered", func() bool {
		latest, err := eng.SessionSchedules(ctx, ownerID)
		if err != nil || len(latest.Results) <= prevCount || latest.Results[0].Analysis == nil || latest.Results[0].Analysis.DeliveryState != string(domain.DeliveryStateDelivered) {
			return false
		}
		manualRes = latest.Results[0]
		return true
	})
	failRaw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusFailed, ErrorCode: "pi_turn_failed"})
	if err := drv.latestSession(manualRes.TargetSessionID).sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: manualRes.Analysis.TurnID, Kind: domain.StreamEventKindTurn, PayloadJSON: failRaw, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if row, err := st.GetShellSession(ctx, "", ownerID); err != nil || row.ScheduleAlert != "analysis_failed" {
		t.Fatalf("manual failure shell alert = %q (err=%v), want analysis_failed", row.ScheduleAlert, err)
	}
	cur, err = eng.SessionSchedules(ctx, ownerID)
	if err != nil || cur.Problem == nil || cur.Problem.Seq != manualRes.Seq || cur.Problem.RuleID != "" {
		t.Fatalf("expected manual Problem seq=%d, got %+v (err=%v)", manualRes.Seq, cur.Problem, err)
	}
	if _, err := eng.OwnSchedules(ctx, ownerID, &domain.ScheduleChange{Action: "dismiss", ExpectedSeq: cur.Seq, ResultSeq: manualRes.Seq}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("MCP dismiss = %v, want ErrForbidden", err)
	}
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{Action: "dismiss", ResultSeq: gitSeq}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("rule-less dismiss of git signal = %v, want ErrNotFound", err)
	}
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{Action: "dismiss", RuleID: watchRule.ID, ResultSeq: manualRes.Seq}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("rule-scoped dismiss of manual result = %v, want ErrNotFound", err)
	}
	afterDismiss := mustChange(domain.ScheduleChange{Action: "dismiss", ResultSeq: manualRes.Seq})
	if afterDismiss.Problem != nil {
		t.Fatalf("problem persisted after manual dismiss: %+v", afterDismiss.Problem)
	}
	if row, err := st.GetShellSession(ctx, "", ownerID); err != nil || row.ScheduleAlert != domain.ScheduleChanged {
		t.Fatalf("after manual dismiss, shell alert = %q (err=%v), want %q", row.ScheduleAlert, err, domain.ScheduleChanged)
	}
}

func TestBackgroundOwnerLiveShellUpdatesOnTurnAndDelete(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	probe := &watchHeadProbe{Inspector: workspace.New(dataDir)}
	h1 := "commit-1"
	probe.head.Store(&h1)
	drv := newGuardedAnalysisDriver()
	st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(engine.Config{
		NodeName: "shell-owner-node", NodeRole: domain.NodeRoleLocal, Store: st,
		Workspace: probe, Drivers: map[string]domain.HarnessDriver{"pi": drv},
		ProcessKiller: &recordingKiller{},
	})
	if err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	defer func() {
		_ = eng.Shutdown(context.Background())
		_ = st.Close()
	}()

	repoDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title: "Owner", Harness: "pi", ModelID: "local/fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerID := created.Session.ID
	if _, _, err := st.AttachProject(ctx, ownerID, domain.ProjectRef{
		Name: "repo", Kind: domain.ProjectKindRepo, CanonicalPath: repoDir,
	}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: ownerID, CommandID: uuid.NewString(), Mode: domain.InputModeSend, Text: "seed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(ownerID).completeLatestTurn(ctx, "ok"); err != nil {
		t.Fatal(err)
	}

	mustChange := func(c domain.ScheduleChange) domain.SessionSchedules {
		t.Helper()
		if err := acceptScheduleChangeErr(ctx, eng, ownerID, c); err != nil {
			t.Fatalf("change %+v: %v", c, err)
		}
		v, err := eng.SessionSchedules(ctx, ownerID)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := mustChange(domain.ScheduleChange{Action: "enable"})
	proj := v.GitTargets[0]
	v = mustChange(domain.ScheduleChange{Action: "watch", Spec: &domain.ScheduleSpec{
		Reason: "Watch repo", Zone: "UTC", At: time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04"), Daily: false, BindingID: proj.BindingID,
	}})
	watchRule := v.Rules[0]
	mustChange(domain.ScheduleChange{Action: "approve_analysis", RuleID: watchRule.ID, Plan: watchRule.AnalysisPlan, Limit: 3})

	// Subscribe to the commits being checked. Background startup and fixtures
	// do not need a live projection and can trigger unrelated resyncs under -race.
	subscribe := func() domain.ShellSubscription {
		t.Helper()
		sub, err := eng.SubscribeShell(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(sub.Close)
		return sub
	}

	waitDelta := func(shellSub domain.ShellSubscription, label string, match func(domain.ShellDelta) bool) domain.ShellDelta {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case d, ok := <-shellSub.Events():
				if !ok {
					t.Fatalf("%s: shell subscription closed unexpectedly (needsResync=%v)", label, shellSub.NeedsResync())
				}
				if match(d) {
					return d
				}
			case <-deadline:
				t.Fatalf("%s: timed out waiting for matching ShellDelta", label)
			}
		}
	}

	checkTurn := func(sub domain.ShellSubscription, view domain.SessionSchedules, want domain.SessionResultStatus, archived bool) {
		t.Helper()
		run := view.Results[0]
		if run.Analysis == nil || run.Analysis.TurnID == "" || run.Analysis.Status != string(want) {
			t.Fatalf("unexpected analysis after turn: %+v", run.Analysis)
		}
		waitDelta(sub, "owner and child "+string(want), func(d domain.ShellDelta) bool {
			var child, owner bool
			for _, u := range d.Upserts {
				switch u.ID {
				case run.TargetSessionID:
					child = u.Result != nil && u.Result.TurnID == run.Analysis.TurnID && u.Result.Status == want
				case view.SessionID:
					owner = (u.ArchivedAt != nil) == archived && u.ScheduleSeq != nil && *u.ScheduleSeq == view.Seq
					if !archived {
						owner = owner && u.ScheduleAlert == "analysis_"+string(want)
					}
				}
			}
			return child && owner
		})
	}

	h2 := "commit-2"
	probe.head.Store(&h2)
	mustChange(domain.ScheduleChange{Action: "check", RuleID: watchRule.ID})
	waitUntil(t, 5*time.Second, "watch first delivery", func() bool {
		cur, err := eng.SessionSchedules(ctx, ownerID)
		return err == nil && len(cur.Results) > 0 && cur.Results[0].Analysis != nil && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
	})
	afterStart, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	childID := afterStart.Results[0].TargetSessionID
	first := subscribe()
	if err := drv.latestSession(childID).completeLatestTurn(ctx, "Done 1"); err != nil {
		t.Fatal(err)
	}
	afterDone, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	checkTurn(first, afterDone, domain.SessionResultStatusCompleted, false)
	first.Close()

	// An open owner view must see both archive transitions before the next observation.
	prev := afterDone.Seq
	for _, hide := range []bool{true, false} {
		if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: childID, Archived: &hide}); err != nil {
			t.Fatal(err)
		}
		page, err := eng.SessionSchedules(ctx, ownerID)
		if err != nil {
			t.Fatal(err)
		}
		if page.Seq <= prev {
			t.Errorf("archive=%t did not refresh owner schedules: %d -> %d", hide, prev, page.Seq)
		}
		prev = page.Seq
		rule := page.Rules[0]
		issue := rule.AnalysisIssue
		if hide && (issue == nil || issue.Reason != "target_archived" || issue.TargetSessionID != childID) || !hide && issue != nil {
			t.Errorf("archive=%t: unexpected issue %+v", hide, issue)
		}
		if rule.Analysis.Revoked || rule.Analysis.Remaining != 2 {
			t.Errorf("archive=%t changed consent: %+v", hide, rule.Analysis)
		}
	}

	h3 := "commit-3"
	probe.head.Store(&h3)
	mustChange(domain.ScheduleChange{Action: "check", RuleID: watchRule.ID})
	waitUntil(t, 5*time.Second, "watch second delivery", func() bool {
		cur, err := eng.SessionSchedules(ctx, ownerID)
		return err == nil && len(cur.Results) >= 2 && cur.Results[0].Analysis != nil && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
	})
	childSess := drv.latestSession(childID)
	inputs := childSess.inputs()
	failPayload, err := json.Marshal(domain.TurnEventPayload{
		Kind:      domain.StreamEventKindTurn,
		Status:    domain.TurnStatusFailed,
		ErrorCode: "pi_turn_failed",
	})
	if err != nil {
		t.Fatal(err)
	}
	second := subscribe()
	if err := childSess.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID:    "root",
		TurnID:      inputs[len(inputs)-1].TurnID,
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: failPayload,
		CreatedAt:   time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	afterFail, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	checkTurn(second, afterFail, domain.SessionResultStatusFailed, false)

	// A deleted analysis that reached the model must not be labeled as a blocked launch.
	if err := eng.DeleteSession(ctx, childID); err != nil {
		t.Fatal(err)
	}
	afterDel, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	delDelta := waitDelta(second, "owner updated on child delete", func(d domain.ShellDelta) bool {
		var removedChild, updatedOwner bool
		for _, id := range d.RemovedIDs {
			if id == childID {
				removedChild = true
			}
		}
		for _, u := range d.Upserts {
			if u.ID == ownerID && u.ScheduleSeq != nil && *u.ScheduleSeq == afterDel.Seq {
				if u.ScheduleAlert != "analysis_deleted" {
					t.Fatalf("owner alert after deleting a delivered analysis = %q", u.ScheduleAlert)
				}
				updatedOwner = true
			}
		}
		return removedChild && updatedOwner
	})
	if delDelta.Seq != afterDel.Seq {
		t.Fatalf("delete delta seq = %d, want owner schedule seq %d", delDelta.Seq, afterDel.Seq)
	}

	second.Close()

	// Create a fresh owner, archive it while child finishes, then delete owner before deleting child.
	created2, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title: "Owner 2", Harness: "pi", ModelID: "local/fixture", ProjectPaths: []string{repoDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	owner2 := created2.Session.ID
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: owner2, CommandID: uuid.NewString(), Mode: domain.InputModeSend, Text: "seed2",
	}); err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(owner2).completeLatestTurn(ctx, "ok2"); err != nil {
		t.Fatal(err)
	}
	if err := acceptScheduleChangeErr(ctx, eng, owner2, domain.ScheduleChange{
		Action: "save_playbook", Playbook: &domain.Playbook{Name: "Once", Text: "Check"},
	}); err != nil {
		t.Fatal(err)
	}
	v2, err := eng.SessionSchedules(ctx, owner2)
	if err != nil {
		t.Fatal(err)
	}
	book2 := v2.Playbooks[0]
	if err := acceptScheduleChangeErr(ctx, eng, owner2, domain.ScheduleChange{
		Action: "run_playbook", PlaybookID: book2.ID, PlaybookVersion: book2.Version, Plan: book2.RunPlan,
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "manual child2 delivered", func() bool {
		cur, err := eng.SessionSchedules(ctx, owner2)
		return err == nil && len(cur.Results) == 1 && cur.Results[0].Analysis != nil && cur.Results[0].Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
	})
	v2Run, err := eng.SessionSchedules(ctx, owner2)
	if err != nil {
		t.Fatal(err)
	}
	child2 := v2Run.Results[0].TargetSessionID

	archived := true
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: owner2, Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	last := subscribe()
	if err := drv.latestSession(child2).completeLatestTurn(ctx, "Done 2"); err != nil {
		t.Fatal(err)
	}
	v2Done, err := eng.SessionSchedules(ctx, owner2)
	if err != nil {
		t.Fatal(err)
	}
	checkTurn(last, v2Done, domain.SessionResultStatusCompleted, true)

	// Delete owner2, then delete child2: child2 removal delta must NOT re-upsert deleted owner2.
	if err := eng.DeleteSession(ctx, owner2); err != nil {
		t.Fatal(err)
	}
	waitDelta(last, "owner2 deleted", func(d domain.ShellDelta) bool {
		for _, id := range d.RemovedIDs {
			if id == owner2 {
				return true
			}
		}
		return false
	})
	if err := eng.DeleteSession(ctx, child2); err != nil {
		t.Fatal(err)
	}
	child2Del := waitDelta(last, "child2 deleted after owner2 deleted", func(d domain.ShellDelta) bool {
		for _, id := range d.RemovedIDs {
			if id == child2 {
				return true
			}
		}
		return false
	})
	for _, u := range child2Del.Upserts {
		if u.ID == owner2 {
			t.Fatalf("deleted owner %s reappeared in child deletion delta: %+v", owner2, child2Del)
		}
	}
}

type replaceableInboxDriver struct {
	*scriptedDriver
	identity atomic.Pointer[string]
}

func (d *replaceableInboxDriver) targetFor(s domain.Session) domain.AnalysisTarget {
	return domain.AnalysisTarget{
		Fresh: true, ModelID: s.ModelID, ThinkingLevel: s.ThinkingLevel,
		Endpoint: "http://127.0.0.1:8080/v1", Identity: *d.identity.Load(),
	}
}

func (d *replaceableInboxDriver) AnalysisTarget(s domain.Session) (domain.AnalysisTarget, error) {
	return d.targetFor(s), nil
}

func (d *replaceableInboxDriver) NewAnalysisTarget(s domain.Session) (domain.AnalysisTarget, error) {
	target := d.targetFor(s)
	if target.Identity == "" {
		return domain.AnalysisTarget{}, domain.ErrForbidden
	}
	return target, nil
}

func TestPiReinstallPairRecoveryPreservesCurrentGrant(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	drv := &replaceableInboxDriver{scriptedDriver: newGuardedAnalysisDriver().scriptedDriver}
	id1, id2, id3 := "pi-install-1", "pi-install-2", "pi-install-3"
	drv.identity.Store(&id1)

	st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(engine.Config{
		NodeName: "pair-node", NodeRole: domain.NodeRoleLocal, Store: st,
		Workspace: workspace.New(dataDir), Drivers: map[string]domain.HarnessDriver{"pi": drv},
		ProcessKiller: &recordingKiller{},
	})
	if err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	defer func() {
		_ = eng.Shutdown(context.Background())
		_ = st.Close()
	}()

	projDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inboxFile := filepath.Join(projDir, "zavod-inbox.json")
	writeInbox := func(raw string) {
		t.Helper()
		if err := os.WriteFile(inboxFile, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeInbox(`[{"id":"A","version":"v1","title":"Item A","body":"Body A"},{"id":"B","version":"v1","title":"Item B","body":"Body B"}]`)

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title: "Owner", Harness: "pi", ModelID: "local/fixture", ProjectPaths: []string{projDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerID := created.Session.ID
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: ownerID, CommandID: uuid.NewString(), Mode: domain.InputModeSend, Text: "seed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(ownerID).completeLatestTurn(ctx, "ok"); err != nil {
		t.Fatal(err)
	}

	mustChange := func(sid string, c domain.ScheduleChange) domain.SessionSchedules {
		t.Helper()
		if err := acceptScheduleChangeErr(ctx, eng, sid, c); err != nil {
			t.Fatalf("change(%s, %+v): %v", sid, c, err)
		}
		v, err := eng.SessionSchedules(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	mustChange(ownerID, domain.ScheduleChange{Action: "save_playbook", Playbook: &domain.Playbook{Name: "Triage", Text: "Inspect"}})
	v := mustChange(ownerID, domain.ScheduleChange{Action: "enable"})
	book, binding := v.Playbooks[0], v.InboxTargets[0].BindingID
	v = mustChange(ownerID, domain.ScheduleChange{
		Action: "create", Spec: &domain.ScheduleSpec{
			Reason: "Inbox", Zone: "UTC", At: "09:00", Daily: true,
			BindingID: binding, PlaybookID: book.ID, PlaybookVersion: book.Version,
		},
	})
	ruleID := v.Rules[0].ID
	mustChange(ownerID, domain.ScheduleChange{Action: "approve_analysis", RuleID: ruleID, Plan: v.Rules[0].AnalysisPlan, Limit: 6})
	mustChange(ownerID, domain.ScheduleChange{Action: "check", RuleID: ruleID})

	waitUntil(t, 5*time.Second, "both A and B delivered", func() bool {
		cur, err := eng.SessionSchedules(ctx, ownerID)
		if err != nil || len(cur.Results) < 2 {
			return false
		}
		for _, res := range cur.Results[:2] {
			if res.Analysis == nil || res.Analysis.DeliveryState != string(domain.DeliveryStateDelivered) {
				return false
			}
		}
		return true
	})
	v, err = eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]string{}
	for _, res := range v.Results {
		if res.Object != nil {
			targets[res.Object.ID] = res.TargetSessionID
			if err := drv.latestSession(res.TargetSessionID).completeLatestTurn(ctx, "done "+res.Object.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	aID, bID := targets["A"], targets["B"]

	// Simulate Pi reinstall -> id2. Confirm A first -> must revoke rule grant.
	drv.identity.Store(&id2)
	viewA, err := eng.SessionSchedules(ctx, aID)
	if err != nil || viewA.ReplacementPlan == "" {
		t.Fatalf("expected replacement plan on A: %+v, err=%v", viewA, err)
	}
	mustChange(aID, domain.ScheduleChange{Action: "confirm_analysis_target", Plan: viewA.ReplacementPlan})
	afterA, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil || afterA.Rules[0].State != domain.SchedulePaused || !afterA.Rules[0].Analysis.Revoked {
		t.Fatalf("expected paused revoked rule after confirming A: %+v, err=%v", afterA.Rules, err)
	}

	// Re-approve rule on id2, then update both A and B in inbox.
	mustChange(ownerID, domain.ScheduleChange{Action: "approve_analysis", RuleID: ruleID, Plan: afterA.Rules[0].AnalysisPlan, Limit: 6})
	writeInbox(`[{"id":"A","version":"v2","title":"Item A","body":"Body A2"},{"id":"B","version":"v2","title":"Item B","body":"Body B2"}]`)
	afterCheck := mustChange(ownerID, domain.ScheduleChange{Action: "check", RuleID: ruleID})
	followUps := map[string]*domain.PlaybookFollowUp{}
	for _, res := range afterCheck.Results {
		if res.Object != nil {
			followUps[res.Object.ID] = res.FollowUp
		}
	}
	if followUps["A"] == nil || followUps["A"].Plan == "" {
		t.Fatalf("expected allowed follow-up plan for confirmed A: %+v", followUps["A"])
	}
	if followUps["B"] == nil || followUps["B"].Reason != domain.DeliveryErrorAnalysisTargetChanged || followUps["B"].Plan != "" {
		t.Fatalf("expected analysis_target_changed refusal for unconfirmed B: %+v", followUps["B"])
	}

	// Confirm B on id2 -> rule MUST stay active and unrevoked, and B now gets a follow-up plan.
	viewB, err := eng.SessionSchedules(ctx, bID)
	if err != nil || viewB.ReplacementPlan == "" {
		t.Fatalf("expected replacement plan on B: %+v, err=%v", viewB, err)
	}
	mustChange(bID, domain.ScheduleChange{Action: "confirm_analysis_target", Plan: viewB.ReplacementPlan})
	afterB, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if r := afterB.Rules[0]; r.State != domain.ScheduleActive || r.Analysis.Revoked || r.Analysis.Remaining != 4 {
		t.Fatalf("confirming B on already-approved id2 must preserve active grant: %+v", r)
	}
	for _, res := range afterB.Results {
		if res.Object != nil && (res.FollowUp == nil || res.FollowUp.Plan == "") {
			t.Fatalf("expected allowed follow-up for %s after confirming B, got %+v", res.Object.ID, res.FollowUp)
		}
	}

	// Second reinstall -> id3. Confirming B first on id3 MUST revoke the id2 grant.
	drv.identity.Store(&id3)
	viewB3, err := eng.SessionSchedules(ctx, bID)
	if err != nil || viewB3.ReplacementPlan == "" {
		t.Fatalf("expected replacement plan on B for id3: %+v, err=%v", viewB3, err)
	}
	mustChange(bID, domain.ScheduleChange{Action: "confirm_analysis_target", Plan: viewB3.ReplacementPlan})
	afterB3, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil || afterB3.Rules[0].State != domain.SchedulePaused || !afterB3.Rules[0].Analysis.Revoked {
		t.Fatalf("expected paused revoked rule after reinstalling to id3 and confirming B: %+v, err=%v", afterB3.Rules, err)
	}

	// Losing the configured separate profile must stop even an empty poll.
	mustChange(ownerID, domain.ScheduleChange{Action: "approve_analysis", RuleID: ruleID, Plan: afterB3.Rules[0].AnalysisPlan, Limit: 6})
	drv.identity.Store(new(string))
	missing := mustChange(ownerID, domain.ScheduleChange{Action: "check", RuleID: ruleID})
	if r := missing.Rules[0]; r.State != domain.SchedulePaused || !r.Analysis.Revoked || r.NextAt != nil ||
		r.Analysis.Remaining != 4 || r.Analysis.Created != 2 || r.Alert == "" {
		t.Fatalf("lost profile must pause without resetting positions or charging: %+v", r)
	}
}

type failStartFreshDriver struct {
	*gatedFreshSendDriver
	failNextFresh atomic.Bool
}

func (d *failStartFreshDriver) Start(
	ctx context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	if spec.Analysis != nil && spec.Analysis.Fresh && d.failNextFresh.Swap(false) {
		return nil, errors.New("synthetic pi startup exit")
	}
	return d.scriptedDriver.Start(ctx, spec, onSpawned, sink)
}

func TestManualPlaybookDeliveryLossAndNotSentIntegration(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "zavod.sqlite")

	var fpMu sync.Mutex
	var activeFailpoint engine.FailpointPoint
	var fpHit chan struct{}
	setFailpoint := func(point engine.FailpointPoint) <-chan struct{} {
		fpMu.Lock()
		activeFailpoint = point
		var ch chan struct{}
		if point != "" {
			ch = make(chan struct{})
		}
		fpHit = ch
		fpMu.Unlock()
		return ch
	}

	openNode := func(drv domain.HarnessDriver) (*store.Store, *engine.Engine) {
		t.Helper()
		st, err := store.OpenSeeded(ctx, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		eng, err := engine.New(engine.Config{
			NodeName:      "manual-node",
			NodeRole:      domain.NodeRoleLocal,
			Store:         st,
			Workspace:     workspace.New(dataDir),
			Drivers:       map[string]domain.HarnessDriver{"pi": drv},
			ProcessKiller: &recordingKiller{},
			Failpoint: func(_ context.Context, point engine.FailpointPoint, _ string) error {
				fpMu.Lock()
				want, ch := activeFailpoint, fpHit
				if want != "" && point == want {
					activeFailpoint = ""
					fpHit = nil
				}
				fpMu.Unlock()
				if want != "" && point == want {
					if ch != nil {
						close(ch)
					}
					return errors.New("synthetic failpoint")
				}
				return nil
			},
		})
		if err != nil {
			_ = st.Close()
			t.Fatal(err)
		}
		if err := eng.Start(ctx); err != nil {
			_ = st.Close()
			t.Fatal(err)
		}
		return st, eng
	}

	drv := &failStartFreshDriver{gatedFreshSendDriver: newGatedFreshSendDriver()}
	st, eng := openNode(drv)
	defer func() {
		if eng != nil {
			_ = eng.Shutdown(context.Background())
		}
		if st != nil {
			_ = st.Close()
		}
	}()

	restart := func() {
		t.Helper()
		if err := eng.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		drv = &failStartFreshDriver{gatedFreshSendDriver: newGatedFreshSendDriver()}
		st, eng = openNode(drv)
	}

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title: "Owner", Harness: "pi", ModelID: "local/fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerID := created.Session.ID
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: ownerID, CommandID: uuid.NewString(), Mode: domain.InputModeSend, Text: "seed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := drv.latestSession(ownerID).completeLatestTurn(ctx, "ok"); err != nil {
		t.Fatal(err)
	}

	mustChange := func(c domain.ScheduleChange) domain.SessionSchedules {
		t.Helper()
		if err := acceptScheduleChangeErr(ctx, eng, ownerID, c); err != nil {
			t.Fatalf("change %+v: %v", c, err)
		}
		v, err := eng.SessionSchedules(ctx, ownerID)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	read := func() domain.SessionSchedules {
		t.Helper()
		v, err := eng.SessionSchedules(ctx, ownerID)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	startManual := func() domain.ScheduleResult {
		t.Helper()
		v := read()
		b := v.Playbooks[0]
		after := mustChange(domain.ScheduleChange{
			Action: "run_playbook", PlaybookID: b.ID, PlaybookVersion: b.Version, Plan: b.RunPlan,
		})
		return after.Results[0]
	}
	runSuccessfulManual := func() {
		t.Helper()
		res := startManual()
		waitUntil(t, 5*time.Second, "manual ok delivered", func() bool {
			for _, item := range read().Results {
				if item.Seq == res.Seq {
					return item.Analysis != nil && item.Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
				}
			}
			return false
		})
		if err := drv.latestSession(res.TargetSessionID).completeLatestTurn(ctx, "ok"); err != nil {
			t.Fatal(err)
		}
	}

	mustChange(domain.ScheduleChange{Action: "disable"})
	mustChange(domain.ScheduleChange{Action: "save_playbook", Playbook: &domain.Playbook{Name: "OneShot", Text: "Inspect"}})

	assertProblem := func(stage, wantAlert string, wantSeq int64, wantStatus, wantReason, wantDelivery string) {
		t.Helper()
		if row, err := st.GetShellSession(ctx, "", ownerID); err != nil || row.ScheduleAlert != wantAlert {
			t.Fatalf("%s: alert=%q err=%v, want %q", stage, row.ScheduleAlert, err, wantAlert)
		}
		v := read()
		if v.Problem == nil || v.Problem.Seq != wantSeq || v.Problem.RuleID != "" || v.Problem.Analysis == nil ||
			v.Problem.Analysis.Status != wantStatus || v.Problem.Analysis.Reason != wantReason || v.Problem.Analysis.DeliveryState != wantDelivery {
			t.Fatalf("%s: problem=%+v analysis=%+v", stage, v.Problem, v.Problem.Analysis)
		}
	}
	assertSurvivesAndDismiss := func(stage, wantAlert string, seq int64, wantStatus, wantReason, wantDelivery string) {
		t.Helper()
		assertProblem(stage, wantAlert, seq, wantStatus, wantReason, wantDelivery)
		runSuccessfulManual()
		restart()
		assertProblem(stage+" after success+restart", wantAlert, seq, wantStatus, wantReason, wantDelivery)
		if _, err := eng.OwnSchedules(ctx, ownerID, &domain.ScheduleChange{Action: "dismiss", ExpectedSeq: read().Seq, ResultSeq: seq}); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("%s MCP dismiss = %v, want ErrForbidden", stage, err)
		}
		mustChange(domain.ScheduleChange{Action: "dismiss", ResultSeq: seq})
		if row, err := st.GetShellSession(ctx, "", ownerID); err != nil || row.ScheduleAlert != "" || read().Problem != nil || read().Enabled {
			t.Fatalf("%s after dismiss: alert=%q err=%v enabled=%v", stage, row.ScheduleAlert, err, read().Enabled)
		}
	}

	// 1. early: Pi startup exit with live target -> blocked/launch_unavailable/not_sent -> analysis_blocked + Problem.
	drv.failNextFresh.Store(true)
	early := startManual()
	waitUntil(t, 5*time.Second, "early launch_unavailable", func() bool {
		row, err := st.GetShellSession(ctx, "", ownerID)
		return err == nil && row.ScheduleAlert == "analysis_blocked"
	})
	assertSurvivesAndDismiss("early", "analysis_blocked", early.Seq, "blocked", "launch_unavailable", string(domain.DeliveryStateNotSent))

	// 2. Restart before first write -> recoverIntakeInput marks not_sent/analysis_interrupted -> analysis_blocked + Problem.
	beforeHit := setFailpoint(engine.FailpointBeforeDriverSend)
	preWrite := startManual()
	select {
	case <-beforeHit:
	case <-time.After(5 * time.Second):
		t.Fatal("pre-write failpoint not hit")
	}
	restart()
	assertProblem("analysis_interrupted", "analysis_blocked", preWrite.Seq, "blocked", "analysis_interrupted", string(domain.DeliveryStateNotSent))
	mustChange(domain.ScheduleChange{Action: "dismiss", ResultSeq: preWrite.Seq})

	// 3. lost: uncertain delivery followed by deleting target -> analysis_uncertain + Problem.
	drv.armUncertain()
	lost := startManual()
	waitUntil(t, 5*time.Second, "lost uncertain", func() bool {
		row, err := st.GetShellSession(ctx, "", ownerID)
		return err == nil && row.ScheduleAlert == "analysis_uncertain"
	})
	if err := eng.DeleteSession(ctx, lost.TargetSessionID); err != nil {
		t.Fatal(err)
	}
	assertSurvivesAndDismiss("lost", "analysis_uncertain", lost.Seq, "deleted", "uncertain", string(domain.DeliveryStateUncertain))

	// 4. during: delete while dispatching after write_possible=1 -> analysis_uncertain + Problem.
	afterHit := setFailpoint(engine.FailpointAfterDriverSend)
	during := startManual()
	select {
	case <-afterHit:
	case <-time.After(5 * time.Second):
		t.Fatal("after-send failpoint not hit")
	}
	if err := eng.DeleteSession(ctx, during.TargetSessionID); err != nil {
		t.Fatal(err)
	}
	assertSurvivesAndDismiss("during", "analysis_uncertain", during.Seq, "deleted", "uncertain", string(domain.DeliveryStateUncertain))

	// 5. Controls: deleting completed run or deleting before write (write_possible=0) produces no alert, problem, or retry.
	comp := startManual()
	waitUntil(t, 5*time.Second, "control completed delivered", func() bool {
		return read().Results[0].Analysis.DeliveryState == string(domain.DeliveryStateDelivered)
	})
	if err := drv.latestSession(comp.TargetSessionID).completeLatestTurn(ctx, "done"); err != nil {
		t.Fatal(err)
	}
	if err := eng.DeleteSession(ctx, comp.TargetSessionID); err != nil {
		t.Fatal(err)
	}
	bw, rel := drv.armHold()
	before := startManual()
	select {
	case <-bw:
	case <-time.After(5 * time.Second):
		t.Fatal("before-write control did not reach gate")
	}
	if err := eng.DeleteSession(ctx, before.TargetSessionID); err != nil {
		t.Fatal(err)
	}
	close(rel)
	restart()
	if row, err := st.GetShellSession(ctx, "", ownerID); err != nil || row.ScheduleAlert != "" || read().Problem != nil || drv.sendCount.Load() != 0 {
		t.Fatalf("controls produced unexpected alert=%q problem=%+v sends=%d err=%v", row.ScheduleAlert, read().Problem, drv.sendCount.Load(), err)
	}
}
