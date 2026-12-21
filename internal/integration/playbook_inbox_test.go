package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func newGuardedScheduleDriver() *scriptedDriver {
	drv := newScriptedDriver("pi")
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

func TestPlaybookInboxDrainsDueRun(t *testing.T) {
	ctx := t.Context()
	drv := newGuardedScheduleDriver()
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()
	dir := t.TempDir()
	items := make([]domain.InboxItem, 5)
	for i := range items {
		items[i] = domain.InboxItem{InboxRef: domain.InboxRef{ID: string(rune('A' + i)), Version: "1"}, Title: "Task", Body: "Check"}
	}
	writeItems := func() {
		t.Helper()
		data, err := json.Marshal(items)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "zavod-inbox.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeItems()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Inbox", Harness: "pi", ModelID: "gpt-5.4", ProjectPaths: []string{dir}})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	read := func() domain.SessionSchedules {
		t.Helper()
		s, err := eng.SessionSchedules(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	change := func(c domain.ScheduleChange) {
		t.Helper()
		if err := acceptScheduleChangeErr(ctx, eng, id, c); err != nil {
			t.Fatalf("%s: %v", c.Action, err)
		}
	}
	send := func() {
		t.Helper()
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: uuid.NewString(), SessionID: id, Mode: domain.InputModeSend, Text: "Manual work"}); err != nil {
			t.Fatal(err)
		}
	}
	finish := func(target string) {
		t.Helper()
		if err := drv.latestSession(target).completeLatestTurn(ctx, "Done"); err != nil {
			t.Fatal(err)
		}
	}
	send()
	finish(id)
	change(domain.ScheduleChange{Action: "enable"})
	change(domain.ScheduleChange{Action: "save_playbook", Playbook: &domain.Playbook{Name: "Tasks", Text: "Summarize"}})
	s := read()
	at := time.Now().UTC().Add(4 * time.Second)
	change(domain.ScheduleChange{Action: "create", Spec: &domain.ScheduleSpec{
		Reason: "Morning", Zone: "UTC", Daily: true, At: at.Format("15:04:05"),
		PlaybookID: s.Playbooks[0].ID, PlaybookVersion: 1, BindingID: s.InboxTargets[0].BindingID,
	}})
	r := read().Rules[0]
	change(domain.ScheduleChange{Action: "approve_inbox", RuleID: r.ID, Plan: r.ApprovalPlan, Limit: 6})
	due := *read().Rules[0].NextAt
	send()
	time.Sleep(time.Until(due.Add(750 * time.Millisecond)))
	if s = read(); len(s.Results) != 0 || !s.Rules[0].NextAt.Equal(due) {
		t.Fatalf("busy owner must keep the due run: %+v", s.Rules[0])
	}
	finish(id)
	// Keep the first worker occupied. Each completion must free exactly one slot.
	var first string
	for count := 2; count <= 5; count++ {
		waitUntil(t, 18*time.Second, "inbox delivery", func() bool {
			s = read()
			return len(s.Results) >= count && s.Results[0].Execution.Status == "delivered" && s.Results[count-1].Execution.Status == "delivered"
		})
		if len(s.Results) != count || !s.Results[0].DueAt.Equal(due) || s.Results[0].Object.ID != items[count-1].ID {
			t.Fatalf("wrong batch at %d: %+v", count, s.Results)
		}
		if count == 2 {
			first = s.Results[1].TargetSessionID
			if s.Results[1].Object.ID != items[0].ID {
				t.Fatal("wrong first item")
			}
			// Simulate replacing the file as the next slot opens.
			if err := os.WriteFile(filepath.Join(dir, "zavod-inbox.json"), []byte("["), 0o644); err != nil {
				t.Fatal(err)
			}
		} else if offer := s.Results[count-2].FollowUp; offer == nil || offer.Plan != "" || offer.Reason != "inbox_busy" {
			t.Fatalf("offered a third simultaneous run: %+v", offer)
		}
		finish(s.Results[0].TargetSessionID)
		if count == 2 {
			waitUntil(t, 6*time.Second, "unavailable inbox", func() bool {
				s = read()
				return s.Rules[0].Alert == domain.ScheduleUnavailable
			})
			if len(s.Results) != 2 || !s.Rules[0].NextAt.Equal(due) || s.Rules[0].Grant.Remaining != 4 {
				t.Fatalf("read failure consumed a task or advanced the run: %+v", s.Rules[0])
			}
			items[1].Version = "2"
			writeItems()
		}
	}
	if offer := read().Results[3].FollowUp; offer == nil || offer.Plan == "" {
		t.Fatalf("update did not become available after a slot opened: %+v", offer)
	}
	finish(first)
	r = read().Rules[0]
	if r.LastCheck.Unprocessed != 0 || r.Grant.Remaining != 1 || r.Grant.Reserved != 0 || r.Grant.Created != 5 || !r.NextAt.Equal(due.Add(24*time.Hour)) {
		t.Fatalf("wrong final budget or deadline: %+v, %+v", r, r.Grant)
	}
}

func TestPlaybookInbox(t *testing.T) {
	ctx := t.Context()
	drv := newGuardedScheduleDriver()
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
	if len(draft.Rules) != 1 || draft.Rules[0].State != domain.SchedulePaused || draft.Rules[0].ApprovalPlan == "" {
		t.Fatalf("expected paused draft with consent terms: %+v", draft)
	}
	rule := draft.Rules[0]
	// Leave capacity for two more runs so exhaustion cannot mask broken deduplication.
	change(domain.ScheduleChange{Action: "approve_inbox", RuleID: rule.ID, Plan: rule.ApprovalPlan, Limit: 4})
	if drv.startCount.Load() != 1 || drv.sendCount.Load() != 1 {
		t.Fatal("draft or consent caused an extra launch or input")
	}
	check := domain.ScheduleChange{Action: "check", RuleID: rule.ID}
	first := change(check)
	if len(first.Results) != 2 || first.Results[0].Execution == nil || first.Results[1].Execution == nil {
		t.Fatalf("expected two reserved results: %+v", first)
	}
	waitUntil(t, 5*time.Second, "both inbox deliveries", func() bool {
		results := read().Results
		return results[0].Execution.Status == "delivered" && results[1].Execution.Status == "delivered"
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
		if len(inputs) != 1 || inputs[0].TurnID != r.Execution.TurnID || !strings.Contains(inputs[0].Text, instruction) || strings.Contains(inputs[0].Text, "private-owner-history") {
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
		if len(state.Results) != 2 || r.Grant == nil || r.Grant.Remaining != 2 || r.Grant.Reserved != 0 || drv.startCount.Load() != 3 || drv.sendCount.Load() != 3 {
			t.Fatalf("unexpected work: %+v, starts=%d sends=%d", state, drv.startCount.Load(), drv.sendCount.Load())
		}
		for _, result := range state.Results {
			if targets[result.TargetSessionID] != result.Seq || result.Execution.Status != "completed" {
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
			if bg := s.Background; s.Kind != domain.SessionKindUser || bg == nil || bg.OwnerSessionID != id || bg.RuleID != rule.ID || bg.ResultSeq != targets[s.ID] {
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

}

type delayedFreshInboxDriver struct {
	*scriptedDriver
	started chan struct{}
	release chan struct{}
}

func (d *delayedFreshInboxDriver) Start(
	ctx context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	if len(spec.Projects) == 0 {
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
		scriptedDriver: newScriptedDriver("pi"),
		started:        make(chan struct{}),
		release:        make(chan struct{}),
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
	change(domain.ScheduleChange{Action: "approve_inbox", RuleID: rule.ID, Plan: rule.ApprovalPlan, Limit: 2})

	first := change(domain.ScheduleChange{Action: "check", RuleID: rule.ID})
	if len(first.Results) != 1 || first.Rules[0].Grant.Reserved != 1 {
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
		return len(cur.Results) == 1 && cur.Results[0].Execution.Status == "blocked"
	})
	after := read()
	if got := after.Results[0].Execution; got.Status != "blocked" || got.Reason != "revoked" {
		t.Fatalf("delayed background result = %+v, want blocked/revoked", got)
	}
	if g := after.Rules[0].Grant; g.Remaining != 2 || g.Reserved != 0 {
		t.Fatalf("grant after revoked launch = %+v, want remaining=2 reserved=0", g)
	}
	if bg := drv.latestSession(targetID); bg != nil && len(bg.inputs()) != 0 {
		t.Fatalf("revoked background session received %d inputs, want 0", len(bg.inputs()))
	}

	// A manual turn does not rearm automation after Stop.
	if after.Rules[0].State != domain.SchedulePaused || !after.Rules[0].Grant.Revoked {
		t.Fatalf("Stop did not revoke the inbox: %+v", after.Rules[0])
	}
	change(domain.ScheduleChange{Action: "approve_inbox", RuleID: rule.ID, Plan: after.Rules[0].ApprovalPlan, Limit: 2})

	const itemB = `{"id":"B","version":"1","title":"Second","body":"beta"}`
	if err := os.WriteFile(file, []byte("["+itemA+","+itemB+"]"), 0o644); err != nil {
		t.Fatal(err)
	}
	next := change(domain.ScheduleChange{Action: "check", RuleID: rule.ID})
	if len(next.Results) != 2 {
		t.Fatalf("expected second inbox result: %+v", next)
	}
	waitUntil(t, 5*time.Second, "second inbox delivered", func() bool {
		return read().Results[0].Execution.Status == "delivered"
	})
	if err := drv.latestSession(next.Results[0].TargetSessionID).completeLatestTurn(ctx, "Reviewed"); err != nil {
		t.Fatal(err)
	}
	final := read()
	if g := final.Rules[0].Grant; g.Remaining != 1 || g.Reserved != 0 {
		t.Fatalf("final grant = %+v, want remaining=1 reserved=0", g)
	}
}

type gatedFreshSendDriver struct {
	*scriptedDriver
	mu          sync.Mutex
	holdNext    bool
	uncertain   bool
	beforeWrite chan struct{}
	release     chan struct{}
}

func newGatedFreshSendDriver() *gatedFreshSendDriver {
	d := &gatedFreshSendDriver{scriptedDriver: newScriptedDriver("pi")}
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
	mustChange(eng1, domain.ScheduleChange{Action: "approve_inbox", RuleID: ruleID, Plan: draft.Rules[0].ApprovalPlan, Limit: 1})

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
		return err == nil && len(cur.Results) == 1 && cur.Results[0].Execution.DeliveryState == string(domain.DeliveryStateNotSent)
	})

	// Next check with new item A2 must NOT create a second background conversation under limit=1.
	afterCheck := mustChange(eng1, domain.ScheduleChange{Action: "check", RuleID: ruleID})
	if r := afterCheck.Rules[0]; r.State != domain.ScheduleActive || r.Grant.Remaining != 1 || r.Grant.Reserved != 0 || r.Grant.Created != 1 {
		t.Fatalf("unexpected rule accounting after not_sent: %+v", r)
	}
	if c := afterCheck.Rules[0].LastCheck; c == nil || c.NewCount != 0 || c.Updated != 1 || c.Unprocessed != 1 || c.Reason != "session_limit" {
		t.Fatalf("expected session_limit for A2, got %+v", c)
	}
	if afterCheck.Rules[0].Alert != "inbox_blocked" {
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
	if afterRestart.Rules[0].Alert != "inbox_blocked" {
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
		Action: "rerun_inbox", RuleID: ruleID, ResultSeq: seq1, VersionID: fu.Version, Plan: fu.Plan,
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
		Action: "rerun_inbox", RuleID: ruleID, ResultSeq: seq1, VersionID: fu3.Version, Plan: fu3.Plan,
	})
	waitUntil(t, 5*time.Second, "retry delivered in same bg session", func() bool {
		cur, err := eng2.SessionSchedules(ctx, ownerID)
		return err == nil && len(cur.Results) == 2 && cur.Results[0].Execution.DeliveryState == string(domain.DeliveryStateDelivered)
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
	if len(final.Results) != 2 || final.Results[0].Trigger != "inbox_retry" || final.Results[0].PreviousResultSeq != seq1 || final.Results[0].Object.Version != "3" || final.Results[0].Execution.Status != "completed" {
		t.Fatalf("unexpected retry result: %+v", final.Results[0])
	}
	if final.Results[1].Seq != seq1 || final.Results[1].Object.Version != "1" || final.Results[1].Execution.DeliveryState != string(domain.DeliveryStateNotSent) {
		t.Fatalf("original not_sent result altered: %+v", final.Results[1])
	}
	if r := final.Rules[0]; r.State != domain.SchedulePaused || r.Alert != "inbox_limit" || r.Grant.Remaining != 0 || r.Grant.Created != 1 {
		t.Fatalf("expected exhausted paused rule with created=1, got %+v", r)
	}

	// Control: uncertain delivery NEVER offers retry and rerun_inbox is rejected.
	mustChange(eng2, domain.ScheduleChange{Action: "approve_inbox", RuleID: ruleID, Plan: final.Rules[0].ApprovalPlan, Limit: 2})
	writeInbox(`[{"id":"A1","version":"3","title":"First","body":"alpha-v3"},{"id":"U1","version":"1","title":"Uncertain","body":"unc-body"}]`)
	drv2.armUncertain()
	uncView := mustChange(eng2, domain.ScheduleChange{Action: "check", RuleID: ruleID})
	uncSeq := uncView.Results[0].Seq
	waitUntil(t, 5*time.Second, "uncertain settled", func() bool {
		cur, err := eng2.SessionSchedules(ctx, ownerID)
		return err == nil && cur.Results[0].Execution.DeliveryState == string(domain.DeliveryStateUncertain)
	})
	afterUnc, err := eng2.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if afterUnc.Results[0].FollowUp != nil {
		t.Fatalf("uncertain result must not offer retry followUp: %+v", afterUnc.Results[0].FollowUp)
	}
	if err := acceptScheduleChangeErr(ctx, eng2, ownerID, domain.ScheduleChange{
		Action: "rerun_inbox", RuleID: ruleID, ResultSeq: uncSeq, VersionID: "1", Plan: "any",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("uncertain rerun must fail with conflict, got %v", err)
	}
}

func TestPlaybookInboxUpdateAndProtections(t *testing.T) {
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
			Action: "approve_inbox", RuleID: ruleID, Plan: draft.Rules[0].ApprovalPlan, Limit: limit,
		}); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("invalid limit %d: got %v, want bad request", limit, err)
		}
	}
	// Start with limit=1 so 1/1 exhaustion + raise limit -> update rerun is proven end-to-end.
	mustChange(domain.ScheduleChange{Action: "approve_inbox", RuleID: ruleID, Plan: draft.Rules[0].ApprovalPlan, Limit: 1})
	first := mustChange(domain.ScheduleChange{Action: "check", RuleID: ruleID})
	bgID := first.Results[0].TargetSessionID
	seq1 := first.Results[0].Seq
	waitUntil(t, 5*time.Second, "v1 delivered", func() bool {
		cur, err := eng.SessionSchedules(ctx, ownerID)
		return err == nil && cur.Results[0].Execution.DeliveryState == string(domain.DeliveryStateDelivered)
	})
	if err := drv.latestSession(bgID).completeLatestTurn(ctx, "v1 analyzed"); err != nil {
		t.Fatal(err)
	}

	exhausted, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil || exhausted.Rules[0].State != domain.SchedulePaused || exhausted.Rules[0].Alert != "inbox_limit" {
		t.Fatalf("expected 1/1 rule auto-paused with inbox_limit: %+v, err=%v", exhausted.Rules, err)
	}

	// Operator increases limit 1->4 and checks updated v2.
	mustChange(domain.ScheduleChange{Action: "approve_inbox", RuleID: ruleID, Plan: exhausted.Rules[0].ApprovalPlan, Limit: 4})
	writeInbox(`[{"id":"T1","version":"2","title":"Task","body":"body-v2"}]`)
	checked := mustChange(domain.ScheduleChange{Action: "check", RuleID: ruleID})
	if len(checked.Results) != 1 || checked.Results[0].Execution.Status != "completed" || checked.Results[0].Object.Version != "1" || checked.Results[0].UpdatedVersion != "2" {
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

	// Protection 1: MCP / agent cannot call rerun_inbox.
	if _, err := eng.OwnSchedules(ctx, ownerID, &domain.ScheduleChange{
		Action: "rerun_inbox", ExpectedSeq: checked.Seq, RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: fu.Plan,
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("agent rerun_inbox must be forbidden, got %v", err)
	}

	// Protection 2: Source drift at admission rejects and asks for a fresh check.
	writeInbox(`[{"id":"T1","version":"2","title":"Task","body":"body-v2-tampered"}]`)
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
		Action: "rerun_inbox", RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: fu.Plan,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected conflict on content drift, got %v", err)
	}
	writeInbox(`[{"id":"T1","version":"2","title":"Task","body":"body-v2"}]`)

	// Protection 3: Busy target session blocks update.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(), SessionID: bgID, Mode: domain.InputModeSend, Text: "manual busy turn",
	}); err != nil {
		t.Fatal(err)
	}
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
		Action: "rerun_inbox", RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: fu.Plan,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("busy target must block rerun_inbox, got %v", err)
	}
	if err := drv.latestSession(bgID).completeLatestTurn(ctx, "manual done"); err != nil {
		t.Fatal(err)
	}

	// Protection 4: Stop on target pauses queue and blocks update until resumed.
	if err := eng.StopSession(ctx, bgID); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "target stopped", func() bool {
		s, err := st.GetSession(ctx, bgID)
		return err == nil && s.QueuePaused && s.Status != domain.SessionStatusStopping
	})
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
		Action: "rerun_inbox", RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: fu.Plan,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stopped target must block rerun_inbox, got %v", err)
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
		Action: "rerun_inbox", RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: fu.Plan,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("paused rule must block rerun_inbox, got %v", err)
	}
	reapproved := mustChange(domain.ScheduleChange{Action: "approve_inbox", RuleID: ruleID, Plan: paused.Rules[0].ApprovalPlan, Limit: 4})
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
		Action: "rerun_inbox", RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: fu.Plan,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale plan from before re-approval must fail, got %v", err)
	}

	// Happy path: fresh plan runs v2 in the SAME background session bgID without overwriting v1.
	freshFU := reapproved.Results[0].FollowUp
	if freshFU == nil || freshFU.Plan == "" || freshFU.Plan == fu.Plan {
		t.Fatalf("expected rotated plan after re-approval, got %+v", freshFU)
	}
	mustChange(domain.ScheduleChange{
		Action: "rerun_inbox", RuleID: ruleID, ResultSeq: seq1, VersionID: "2", Plan: freshFU.Plan,
	})
	waitUntil(t, 5*time.Second, "v2 delivered", func() bool {
		cur, err := eng.SessionSchedules(ctx, ownerID)
		return err == nil && len(cur.Results) == 2 && cur.Results[0].Execution.DeliveryState == string(domain.DeliveryStateDelivered)
	})
	if err := drv.latestSession(bgID).completeLatestTurn(ctx, "v2 analyzed"); err != nil {
		t.Fatal(err)
	}
	afterV2, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	seq2 := afterV2.Results[0].Seq
	if afterV2.Results[0].Trigger != "inbox_update" || afterV2.Results[0].PreviousResultSeq != seq1 || afterV2.Results[0].Object.Version != "2" || afterV2.Results[0].Execution.Status != "completed" {
		t.Fatalf("unexpected v2 result: %+v", afterV2.Results[0])
	}
	if afterV2.Results[1].Seq != seq1 || afterV2.Results[1].Object.Version != "1" || afterV2.Results[1].Execution.Status != "completed" || afterV2.Results[1].UpdatedVersion != "" || afterV2.Results[1].FollowUp != nil {
		t.Fatalf("old v1 result corrupted or kept stale followUp: %+v", afterV2.Results[1])
	}
	if g := afterV2.Rules[0].Grant; g.Created != 1 || g.Remaining != 2 {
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
	if fuAbs := v3Absent.Results[0].FollowUp; fuAbs == nil || fuAbs.Mode != "update" || fuAbs.Plan != "" || fuAbs.Reason != "item_removed" || v3Absent.Results[0].UpdatedVersion != "" || v3Absent.Rules[0].Grant.Created != 1 {
		t.Fatalf("absent v3 must report item_removed without plan while preserving created=1: res=%+v rule=%+v", v3Absent.Results[0], v3Absent.Rules[0])
	}
	if err := acceptScheduleChangeErr(ctx, eng, ownerID, domain.ScheduleChange{
		Action: "rerun_inbox", RuleID: ruleID, ResultSeq: seq2, VersionID: "3", Plan: fuV3.Plan,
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
		Action: "rerun_inbox", RuleID: ruleID, ResultSeq: seq1, VersionID: "3", Plan: fuV3.Plan,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale resultSeq=seq1 must be rejected, got %v", err)
	}
	bw, rel := drv.armHold()
	mustChange(domain.ScheduleChange{
		Action: "rerun_inbox", RuleID: ruleID, ResultSeq: seq2, VersionID: "3", Plan: fuV3.Plan,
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
		return err == nil && len(cur.Results) == 3 && cur.Results[0].Execution.DeliveryState == string(domain.DeliveryStateNotSent)
	})
	afterDrift, err := eng.SessionSchedules(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	seq3 := afterDrift.Results[0].Seq
	if afterDrift.Results[0].Execution.Reason != "source_changed" || afterDrift.Rules[0].Grant.Remaining != 2 {
		t.Fatalf("expected source_changed with 0 charge, got res=%+v grant=%+v", afterDrift.Results[0].Execution, afterDrift.Rules[0].Grant)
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
		Action: "rerun_inbox", RuleID: ruleID, ResultSeq: seq3, VersionID: "3", Plan: "any",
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
	if deletedView.Results[0].FollowUp != nil || deletedView.Results[0].Execution.Status != "deleted" {
		t.Fatalf("deleted target should show deleted status without followUp: %+v", deletedView.Results[0])
	}
}
