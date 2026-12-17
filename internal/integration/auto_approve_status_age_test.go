package integration_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func waitForDialogAnsweredSeq(
	t *testing.T,
	sub domain.SessionSubscription,
	requestID string,
) int64 {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatalf("session subscription closed while waiting for dialog %q answered", requestID)
			}
			if ev.Kind != domain.StreamEventKindDialog {
				continue
			}
			var payload domain.DialogEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
				continue
			}
			if payload.Dialog.RequestID == requestID && payload.Dialog.State == domain.DialogStateAnswered {
				return ev.Seq
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for dialog %q to reach answered state", requestID)
		}
	}
}

func collectShellUpsertsThroughSeq(
	t *testing.T,
	sub domain.ShellSubscription,
	sessionID string,
	minSeq int64,
) []domain.SessionSummary {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	var upserts []domain.SessionSummary
	for {
		select {
		case delta, ok := <-sub.Events():
			if !ok {
				t.Fatalf("shell subscription closed before seq %d", minSeq)
			}
			for _, item := range delta.Upserts {
				if item.ID == sessionID {
					upserts = append(upserts, item)
				}
			}
			if delta.Seq >= minSeq {
				return upserts
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for shell delta seq >= %d (collected %d upserts)", minSeq, len(upserts))
		}
	}
}

func TestAutoApprovedDialogPreservesRunningStatusChangedAt(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	setNow := func(ts time.Time) {
		clockMu.Lock()
		now = ts
		clockMu.Unlock()
	}

	st, err := store.Open(ctx, filepath.Join(base, "zavod.sqlite"), store.WithClock(getNow))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	drv := newScriptedDriver("codex")
	var lastAnsweredMu sync.Mutex
	var lastAnsweredReq string
	var lastAnsweredBody string
	drv.onRespond = func(_ *scriptedSession, _ context.Context, requestID string, answer []byte, _ domain.DeliveryGuard) domain.DeliveryOutcome {
		lastAnsweredMu.Lock()
		lastAnsweredReq = requestID
		lastAnsweredBody = string(answer)
		lastAnsweredMu.Unlock()
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}

	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     workspace.New(filepath.Join(base, "data")),
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
		ProcessKiller: &recordingKiller{},
		NodeName:      "AutoPermAgeNode",
		NodeRole:      domain.NodeRoleLocal,
		DataDir:       filepath.Join(base, "data"),
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	// Configure an allow rule for `git status*` on codex.
	if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
		ExpectedVersion: 0,
		Settings: domain.NodeSettings{
			PermissionRules: map[string]domain.HarnessPermissionRules{
				"codex": {Allow: []string{"git status*"}},
			},
		},
	}); err != nil {
		t.Fatalf("UpdateNodeSettings: %v", err)
	}

	nodeInfo, err := eng.NodeInfo(ctx)
	if err != nil {
		t.Fatalf("NodeInfo: %v", err)
	}
	nodeID := nodeInfo.NodeID

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Auto approve age test",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID

	// 1. Start a turn at T+1m -> status enters running with status_changed_at = runningAt.
	runningAt := now.Add(1 * time.Minute)
	setNow(runningAt)
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-start-turn",
		SessionID: sessID,
		Mode:      domain.InputModeSend,
		Text:      "inspect git status",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}

	waitUntil(t, 3*time.Second, "driver session started", func() bool {
		drv.mu.Lock()
		defer drv.mu.Unlock()
		return len(drv.sessions[sessID]) > 0
	})
	drv.mu.Lock()
	ds := drv.sessions[sessID][0]
	drv.mu.Unlock()

	sum, err := st.GetShellSession(ctx, nodeID, sessID)
	if err != nil {
		t.Fatalf("GetShellSession after start: %v", err)
	}
	if sum.Status != domain.SessionStatusRunning {
		t.Fatalf("status after start = %s, want running", sum.Status)
	}
	if sum.StatusChangedAt == nil || !sum.StatusChangedAt.Equal(runningAt) {
		t.Fatalf("statusChangedAt after start = %v, want %v", sum.StatusChangedAt, runningAt)
	}

	// Subscribe strictly after entering running so only post-start deltas are observed.
	sessSub, err := eng.SubscribeSession(ctx, sessID, "", 0)
	if err != nil {
		t.Fatalf("SubscribeSession: %v", err)
	}
	defer sessSub.Close()

	shellSub, err := eng.SubscribeShell(ctx)
	if err != nil {
		t.Fatalf("SubscribeShell: %v", err)
	}
	defer shellSub.Close()

	// 2. Five minutes later, open an auto-approved permission dialog.
	autoAt := runningAt.Add(5 * time.Minute)
	setNow(autoAt)
	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID: "dlg-auto-1",
		Kind:      "confirm",
		PayloadJSON: json.RawMessage(`{
			"command": "git status --short",
			"availableDecisions": ["accept", "decline"]
		}`),
	}); err != nil {
		t.Fatalf("OnDialogOpen auto: %v", err)
	}

	// Wait for FinishDialogAnswer to commit and clear rt.openDialogs.
	answeredSeq := waitForDialogAnsweredSeq(t, sessSub, "dlg-auto-1")

	lastAnsweredMu.Lock()
	gotReq, gotBody := lastAnsweredReq, lastAnsweredBody
	lastAnsweredMu.Unlock()
	if gotReq != "dlg-auto-1" || gotBody != `{"decision":"accept"}` {
		t.Fatalf("auto answer = (%q, %q), want (dlg-auto-1, {\"decision\":\"accept\"})", gotReq, gotBody)
	}

	// Verify every ShellDelta emitted through FinishDialogAnswer stayed running with preserved statusChangedAt.
	autoFrames := collectShellUpsertsThroughSeq(t, shellSub, sessID, answeredSeq)
	if len(autoFrames) == 0 {
		t.Fatalf("expected at least one shell delta through answered seq %d", answeredSeq)
	}
	for i, frame := range autoFrames {
		if frame.Status == domain.SessionStatusWaitingInput || frame.PendingDialogsCount > 0 {
			t.Fatalf("shell delta #%d flashed waiting state during auto-approve: status=%s pending=%d", i, frame.Status, frame.PendingDialogsCount)
		}
		if frame.StatusChangedAt == nil || !frame.StatusChangedAt.Equal(runningAt) {
			t.Fatalf("shell delta #%d mutated statusChangedAt during auto-approve: got %v, want %v", i, frame.StatusChangedAt, runningAt)
		}
	}

	sumAfterAuto, err := st.GetShellSession(ctx, nodeID, sessID)
	if err != nil {
		t.Fatalf("GetShellSession after auto-approve: %v", err)
	}
	if sumAfterAuto.Status != domain.SessionStatusRunning {
		t.Fatalf("status after auto-approve = %s, want running", sumAfterAuto.Status)
	}
	if sumAfterAuto.PendingDialogsCount != 0 {
		t.Fatalf("pendingDialogsCount after auto-approve = %d, want 0", sumAfterAuto.PendingDialogsCount)
	}
	if sumAfterAuto.StatusChangedAt == nil || !sumAfterAuto.StatusChangedAt.Equal(runningAt) {
		t.Fatalf("statusChangedAt after auto-approve = %v, want preserved %v", sumAfterAuto.StatusChangedAt, runningAt)
	}

	// 3. Positive control: 10 minutes later, a manual (non-matching) dialog MUST enter waiting_input
	// and advance status_changed_at to waitAt.
	waitAt := runningAt.Add(10 * time.Minute)
	setNow(waitAt)
	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID: "dlg-manual-1",
		Kind:      "confirm",
		PayloadJSON: json.RawMessage(`{
			"command": "rm -rf /tmp/foo",
			"availableDecisions": ["accept", "decline"]
		}`),
	}); err != nil {
		t.Fatalf("OnDialogOpen manual: %v", err)
	}

	sumWaiting, err := st.GetShellSession(ctx, nodeID, sessID)
	if err != nil {
		t.Fatalf("GetShellSession while waiting: %v", err)
	}
	if sumWaiting.Status != domain.SessionStatusWaitingInput || sumWaiting.PendingDialogsCount != 1 {
		t.Fatalf("waiting summary = (status=%s, pending=%d), want (waiting_input, 1)", sumWaiting.Status, sumWaiting.PendingDialogsCount)
	}
	if sumWaiting.StatusChangedAt == nil || !sumWaiting.StatusChangedAt.Equal(waitAt) {
		t.Fatalf("waiting statusChangedAt = %v, want %v", sumWaiting.StatusChangedAt, waitAt)
	}

	// 4. An auto-approved dialog arriving while a manual dialog is still pending must auto-answer
	// without leaving waiting_input or altering the manual dialog's statusChangedAt.
	setNow(waitAt.Add(3 * time.Minute))
	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID: "dlg-auto-while-waiting",
		Kind:      "confirm",
		PayloadJSON: json.RawMessage(`{
			"command": "git status",
			"availableDecisions": ["accept", "decline"]
		}`),
	}); err != nil {
		t.Fatalf("OnDialogOpen auto while waiting: %v", err)
	}
	// Wait for FinishDialogAnswer and rt.openDialogs cleanup before answering dlg-manual-1.
	waitForDialogAnsweredSeq(t, sessSub, "dlg-auto-while-waiting")

	sumStillWaiting, err := st.GetShellSession(ctx, nodeID, sessID)
	if err != nil {
		t.Fatalf("GetShellSession still waiting: %v", err)
	}
	if sumStillWaiting.Status != domain.SessionStatusWaitingInput || sumStillWaiting.PendingDialogsCount != 1 {
		t.Fatalf("still waiting summary = (status=%s, pending=%d), want (waiting_input, 1)", sumStillWaiting.Status, sumStillWaiting.PendingDialogsCount)
	}
	if sumStillWaiting.StatusChangedAt == nil || !sumStillWaiting.StatusChangedAt.Equal(waitAt) {
		t.Fatalf("still waiting statusChangedAt = %v, want preserved %v", sumStillWaiting.StatusChangedAt, waitAt)
	}

	// 5. Manually answering the pending dialog at T+25m resumes running and advances statusChangedAt to resumeAt.
	resumeAt := runningAt.Add(25 * time.Minute)
	setNow(resumeAt)
	res, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID:  "cmd-answer-manual-1",
		SessionID:  sessID,
		RequestID:  "dlg-manual-1",
		AnswerJSON: json.RawMessage(`{"decision":"decline"}`),
	})
	if err != nil {
		t.Fatalf("RespondDialog manual: %v", err)
	}
	if res.State != domain.DialogStateAnswered {
		t.Fatalf("manual dialog state = %s, want answered", res.State)
	}

	sumResumed, err := st.GetShellSession(ctx, nodeID, sessID)
	if err != nil {
		t.Fatalf("GetShellSession resumed: %v", err)
	}
	if sumResumed.Status != domain.SessionStatusRunning || sumResumed.PendingDialogsCount != 0 {
		t.Fatalf("resumed summary = (status=%s, pending=%d), want (running, 0)", sumResumed.Status, sumResumed.PendingDialogsCount)
	}
	if sumResumed.StatusChangedAt == nil || !sumResumed.StatusChangedAt.Equal(resumeAt) {
		t.Fatalf("resumed statusChangedAt = %v, want %v", sumResumed.StatusChangedAt, resumeAt)
	}
}

func TestAutoApprovedDialogPreWriteFailureReturnsToManualWithoutLoop(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()

	st, err := store.Open(ctx, filepath.Join(base, "zavod.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	drv := newScriptedDriver("codex")
	var respondCalls atomic.Int32
	drv.onRespond = func(_ *scriptedSession, _ context.Context, _ string, _ []byte, _ domain.DeliveryGuard) domain.DeliveryOutcome {
		if respondCalls.Add(1) == 1 {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "write_failed"}
		}
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}

	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     workspace.New(filepath.Join(base, "data")),
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
		ProcessKiller: &recordingKiller{},
		NodeName:      "AutoPermRetryNode",
		NodeRole:      domain.NodeRoleLocal,
		DataDir:       filepath.Join(base, "data"),
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
		ExpectedVersion: 0,
		Settings: domain.NodeSettings{
			PermissionRules: map[string]domain.HarnessPermissionRules{
				"codex": {Allow: []string{"git status*"}},
			},
		},
	}); err != nil {
		t.Fatalf("UpdateNodeSettings: %v", err)
	}

	nodeInfo, err := eng.NodeInfo(ctx)
	if err != nil {
		t.Fatalf("NodeInfo: %v", err)
	}
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Auto fail fallback", Harness: "codex"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-start-auto-fail", SessionID: sessID, Mode: domain.InputModeSend, Text: "check status",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	waitUntil(t, 3*time.Second, "driver session started", func() bool {
		drv.mu.Lock()
		defer drv.mu.Unlock()
		return len(drv.sessions[sessID]) > 0
	})
	drv.mu.Lock()
	ds := drv.sessions[sessID][0]
	drv.mu.Unlock()

	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID: "dlg-auto-fail-1",
		Kind:      "confirm",
		PayloadJSON: json.RawMessage(`{
			"command": "git status --short",
			"availableDecisions": ["accept", "decline"]
		}`),
	}); err != nil {
		t.Fatalf("OnDialogOpen: %v", err)
	}

	// Failed pre-byte auto-permission must reopen to pending and transition to waiting_input
	// without looping automatic approvals.
	waitUntil(t, 3*time.Second, "auto-approve pre-byte failure returns dialog to user", func() bool {
		sum, gErr := st.GetShellSession(ctx, nodeInfo.NodeID, sessID)
		return gErr == nil && sum.Status == domain.SessionStatusWaitingInput && sum.PendingDialogsCount == 1
	})
	time.Sleep(40 * time.Millisecond)
	if calls := respondCalls.Load(); calls != 1 {
		t.Fatalf("auto-permission looped after pre-byte failure: driver respondCalls=%d, want 1", calls)
	}

	// Operator can now answer manually and resume running.
	res, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID:  "cmd-manual-after-auto-fail",
		SessionID:  sessID,
		RequestID:  "dlg-auto-fail-1",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	})
	if err != nil || res.State != domain.DialogStateAnswered || res.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("manual answer after failed auto-permission = (%+v, %v), want answered/delivered", res, err)
	}
	if calls := respondCalls.Load(); calls != 2 {
		t.Fatalf("driver respondCalls after manual answer = %d, want 2", calls)
	}
	sumAfter, err := st.GetShellSession(ctx, nodeInfo.NodeID, sessID)
	if err != nil {
		t.Fatalf("GetShellSession after manual answer: %v", err)
	}
	if sumAfter.Status != domain.SessionStatusRunning || sumAfter.PendingDialogsCount != 0 {
		t.Fatalf("session after manual answer = (status=%s, pending=%d), want (running, 0)", sumAfter.Status, sumAfter.PendingDialogsCount)
	}
}
