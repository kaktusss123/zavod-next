package integration_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kaktusss123/zavod-next/internal/domain"
)

type inboxDriver struct{ *scriptedDriver }

func (inboxDriver) AnalysisTarget(s domain.Session) (domain.AnalysisTarget, error) {
	return domain.AnalysisTarget{ModelID: s.ModelID, HistoryID: s.NativeSessionID}, nil
}

func (inboxDriver) NewAnalysisTarget(s domain.Session) (domain.AnalysisTarget, error) {
	return domain.AnalysisTarget{ModelID: s.ModelID, Fresh: true}, nil
}

func TestPlaybookInbox(t *testing.T) {
	ctx := t.Context()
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
	if err := os.WriteFile(file, []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	verify(change(check), 0, 0)

	// A same-session rule retires the owner's ordinary Pi process. Its
	// acknowledgement must leave an idle session ready for archiving.
	same := change(domain.ScheduleChange{Action: "create", Spec: &domain.ScheduleSpec{
		Reason: "Daily summary", Zone: "UTC", At: time.Now().UTC().Add(11 * time.Hour).Format("15:04"), Daily: true,
		PlaybookID: saved.Playbooks[0].ID, PlaybookVersion: 1,
	}})
	for _, daily := range same.Rules {
		if daily.ID == rule.ID {
			continue
		}
		drv.mu.Lock()
		drv.onClose = func(_ *scriptedSession, _ context.Context) error {
			time.Sleep(50 * time.Millisecond)
			return nil
		}
		drv.mu.Unlock()
		change(domain.ScheduleChange{Action: "approve_analysis", RuleID: daily.ID, Plan: daily.AnalysisPlan, Limit: 1})
		hide := true
		if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, Archived: &hide}); err != nil {
			t.Fatalf("archive immediately after approval: %v", err)
		}
		return
	}
	t.Fatal("same-session playbook rule missing")
}
