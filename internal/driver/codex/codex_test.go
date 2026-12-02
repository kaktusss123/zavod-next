package codex_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

func TestCapabilitiesHonest(t *testing.T) {
	d := codex.New(codex.Config{})
	if d.Name() != "codex" {
		t.Fatalf("expected harness name codex, got %q", d.Name())
	}

	caps, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("Capabilities failed: %v", err)
	}
	if caps.Harness != "codex" {
		t.Fatalf("unexpected harness %q", caps.Harness)
	}
	if caps.DialogAnswerMode != domain.DialogAckModeWrittenToStdin {
		t.Fatalf("expected DialogAckModeWrittenToStdin, got %q", caps.DialogAnswerMode)
	}
	if !caps.SupportsSteer || !caps.SupportsThinking || !caps.SupportsNativeResume || !caps.SupportsSubagents {
		t.Fatalf("expected codex capability flags true, got %+v", caps)
	}
	if len(caps.Models) == 0 || len(caps.PermissionModes) == 0 {
		t.Fatalf("expected non-empty models and permissionModes, got %+v", caps)
	}
}

func TestStartOnSpawnedErrorKillsBeforeInitialize(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "codex.log")

	d := fakeDriver("standard", map[string]string{
		"ZAVOD_CODEX_LOG_FILE": logPath,
	})
	sink := newRecordingSink()

	var spawnedPID int
	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID:       "s-1",
		LaunchAttemptID: 7,
		WorkspaceDir:    dir,
	}, func(lease domain.RuntimeLease) error {
		spawnedPID = lease.PID
		return domain.ErrLaunchSuperseded
	}, sink)

	if sess != nil {
		t.Fatalf("expected nil session when onSpawned returns error")
	}
	if !errors.Is(err, domain.ErrLaunchSuperseded) {
		t.Fatalf("expected ErrLaunchSuperseded, got %v", err)
	}
	if spawnedPID <= 0 {
		t.Fatalf("expected valid spawned PID")
	}
	if killErr := syscall.Kill(spawnedPID, 0); !errors.Is(killErr, syscall.ESRCH) {
		t.Fatalf("expected spawned PID %d terminated, got %v", spawnedPID, killErr)
	}
	if raw, readErr := os.ReadFile(logPath); readErr == nil && strings.Contains(string(raw), "initialize") {
		t.Fatalf("initialize must NEVER be sent when onSpawned fails, log=%q", string(raw))
	}
}

func TestSendInputBeforeWriteErrorWritesZeroBytesAndReturnsNotSent(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "codex.log")

	d := fakeDriver("standard", map[string]string{
		"ZAVOD_CODEX_LOG_FILE": logPath,
	})
	sink := newRecordingSink()

	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID:       "s-bw",
		LaunchAttemptID: 1,
		WorkspaceDir:    dir,
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() {
		_ = sess.Close(context.Background())
	}()

	beforeBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log before SendInput: %v", err)
	}

	outcome := sess.SendInput(context.Background(), domain.TurnInput{
		TurnID: "turn-client-1",
		Text:   "never send this",
	}, domain.DeliveryGuard{
		LaunchAttemptID:   1,
		DeliveryAttemptID: "att-1",
		BeforeWrite: func() error {
			return domain.ErrLaunchSuperseded
		},
	})

	if outcome.State != domain.DeliveryStateNotSent {
		t.Fatalf("expected DeliveryStateNotSent, got %+v", outcome)
	}
	if !errors.Is(outcome.Err, domain.ErrLaunchSuperseded) {
		t.Fatalf("expected ErrLaunchSuperseded, got %v", outcome.Err)
	}

	_ = sess.Close(context.Background())

	afterBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log after SendInput: %v", err)
	}
	if len(afterBytes) != len(beforeBytes) {
		t.Fatalf("expected 0 additional bytes in fake-CLI stdin; before=%d after=%d diff=%q",
			len(beforeBytes), len(afterBytes), string(afterBytes[len(beforeBytes):]))
	}
	if strings.Contains(string(afterBytes), "turn/start") {
		t.Fatalf("turn/start must not appear in stdin log")
	}
}

func TestDeliveryOutcomeClassification(t *testing.T) {
	t.Run("Delivered", func(t *testing.T) {
		dir := t.TempDir()
		d := fakeDriver("standard", nil)
		sess, err := d.Start(context.Background(), domain.LaunchSpec{
			SessionID: "s-ok", LaunchAttemptID: 1, WorkspaceDir: dir,
		}, nil, newRecordingSink())
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		defer func() { _ = sess.Close(context.Background()) }()

		out := sess.SendInput(context.Background(), domain.TurnInput{Text: "hello"}, domain.DeliveryGuard{})
		if out.State != domain.DeliveryStateDelivered || out.Err != nil {
			t.Fatalf("expected Delivered, got %+v", out)
		}
	})

	t.Run("NotSentOnClosedTransport", func(t *testing.T) {
		dir := t.TempDir()
		d := fakeDriver("standard", nil)
		sess, err := d.Start(context.Background(), domain.LaunchSpec{
			SessionID: "s-closed", LaunchAttemptID: 1, WorkspaceDir: dir,
		}, nil, newRecordingSink())
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		_ = sess.Close(context.Background())

		out := sess.SendInput(context.Background(), domain.TurnInput{Text: "after close"}, domain.DeliveryGuard{})
		if out.State != domain.DeliveryStateNotSent {
			t.Fatalf("expected NotSent on closed transport, got %+v", out)
		}
	})

	t.Run("NotSentOnPayloadTooLarge", func(t *testing.T) {
		dir := t.TempDir()
		d := fakeDriver("standard", nil)
		sess, err := d.Start(context.Background(), domain.LaunchSpec{
			SessionID: "s-big", LaunchAttemptID: 1, WorkspaceDir: dir,
		}, nil, newRecordingSink())
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		defer func() { _ = sess.Close(context.Background()) }()

		out := sess.SendInput(context.Background(), domain.TurnInput{
			Text: strings.Repeat("x", transport.DefaultMaxFrameBytes+64),
		}, domain.DeliveryGuard{})
		if out.State != domain.DeliveryStateNotSent || !errors.Is(out.Err, domain.ErrPayloadTooLarge) {
			t.Fatalf("expected NotSent+ErrPayloadTooLarge, got %+v", out)
		}
	})

	t.Run("NotSentOnRPCError", func(t *testing.T) {
		dir := t.TempDir()
		d := fakeDriver("reject_steer", nil)
		sess, err := d.Start(context.Background(), domain.LaunchSpec{
			SessionID: "s-steer-err", LaunchAttemptID: 1, WorkspaceDir: dir,
		}, nil, newRecordingSink())
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		defer func() { _ = sess.Close(context.Background()) }()

		startOut := sess.SendInput(context.Background(), domain.TurnInput{Text: "start"}, domain.DeliveryGuard{})
		if startOut.State != domain.DeliveryStateDelivered {
			t.Fatalf("expected initial turn Delivered, got %+v", startOut)
		}
		steerOut := sess.Steer(context.Background(), domain.TurnInput{Text: "steer"}, domain.DeliveryGuard{})
		if steerOut.State != domain.DeliveryStateNotSent {
			t.Fatalf("expected NotSent on explicit JSON-RPC error, got %+v", steerOut)
		}
	})

	t.Run("UncertainOnCrashAfterStdinWrite", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "crash.marker")
		d := fakeDriver("crash_after_turn_start", map[string]string{
			"ZAVOD_CODEX_MARKER_FILE": marker,
		})
		sess, err := d.Start(context.Background(), domain.LaunchSpec{
			SessionID: "s-crash", LaunchAttemptID: 1, WorkspaceDir: dir,
		}, nil, newRecordingSink())
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		defer func() { _ = sess.Close(context.Background()) }()

		out := sess.SendInput(context.Background(), domain.TurnInput{Text: "trigger crash"}, domain.DeliveryGuard{})
		if out.State != domain.DeliveryStateUncertain {
			t.Fatalf("expected Uncertain when process crashes after stdin write, got %+v", out)
		}
		if _, statErr := os.Stat(marker); statErr != nil {
			t.Fatalf("expected fake-CLI to have received turn/start before crashing: %v", statErr)
		}
	})

	t.Run("UncertainOnTimeoutAfterStdinWrite", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "hang.marker")
		d := fakeDriver("hang_turn_start", map[string]string{
			"ZAVOD_CODEX_MARKER_FILE": marker,
		})
		sess, err := d.Start(context.Background(), domain.LaunchSpec{
			SessionID: "s-timeout", LaunchAttemptID: 1, WorkspaceDir: dir,
		}, nil, newRecordingSink())
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		defer func() { _ = sess.Close(context.Background()) }()

		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		out := sess.SendInput(ctx, domain.TurnInput{Text: "trigger hang"}, domain.DeliveryGuard{})
		if out.State != domain.DeliveryStateUncertain || !errors.Is(out.Err, context.DeadlineExceeded) {
			t.Fatalf("expected Uncertain+DeadlineExceeded, got %+v", out)
		}
	})
}

func TestStopTurnBeforeTurnIDWaitsAndInterruptsBeforeReturning(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "delayed.log")
	markerPath := filepath.Join(dir, "turn_start.seen")
	releasePath := filepath.Join(dir, "release.go")

	d := fakeDriver("delayed_turn_id", map[string]string{
		"ZAVOD_CODEX_LOG_FILE":     logPath,
		"ZAVOD_CODEX_MARKER_FILE":  markerPath,
		"ZAVOD_CODEX_RELEASE_FILE": releasePath,
	})
	sink := newRecordingSink()

	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID: "s-stop-race", LaunchAttemptID: 1, WorkspaceDir: dir,
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	sendDone := make(chan domain.DeliveryOutcome, 1)
	go func() {
		sendDone <- sess.SendInput(context.Background(), domain.TurnInput{Text: "long start"}, domain.DeliveryGuard{})
	}()

	// Wait until fake-CLI has received turn/start and is holding back the turnId.
	waitForFile(t, markerPath, 3*time.Second)

	// Call StopTurn BEFORE turnId arrives: it must wait for turnId rather than returning nil immediately.
	stopDone := make(chan error, 1)
	go func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		stopDone <- sess.StopTurn(stopCtx)
	}()

	select {
	case stopErr := <-stopDone:
		t.Fatalf("StopTurn returned prematurely (%v) before turnId arrived", stopErr)
	case <-time.After(80 * time.Millisecond):
		// Expected: still waiting for turnId.
	}

	// Release fake-CLI so it emits turn/started + turn/start response with turn-delayed-1.
	if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
		t.Fatalf("write release file: %v", err)
	}

	select {
	case stopErr := <-stopDone:
		if stopErr != nil {
			t.Fatalf("StopTurn returned error after turnId arrived: %v", stopErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for StopTurn to finish after turnId arrived")
	}

	// By the time StopTurn returns nil, turn/interrupt for turn-delayed-1 MUST already have been sent.
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if !strings.Contains(string(raw), `"method":"turn/interrupt"`) ||
		!strings.Contains(string(raw), `"turnId":"turn-delayed-1"`) {
		t.Fatalf("expected turn/interrupt for turn-delayed-1 before StopTurn returned; log:\n%s", string(raw))
	}

	select {
	case out := <-sendDone:
		if out.State != domain.DeliveryStateDelivered {
			t.Fatalf("expected SendInput Delivered, got %+v", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for SendInput completion")
	}
}

func TestStopTurnTimesOutWhenTurnIDNeverArrives(t *testing.T) {
	dir := t.TempDir()
	markerPath := filepath.Join(dir, "hang.seen")

	d := fakeDriver("hang_turn_start", map[string]string{
		"ZAVOD_CODEX_MARKER_FILE": markerPath,
	})
	sink := newRecordingSink()

	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID: "s-escalate", LaunchAttemptID: 9, WorkspaceDir: dir,
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	sendDone := make(chan domain.DeliveryOutcome, 1)
	go func() {
		sendDone <- sess.SendInput(context.Background(), domain.TurnInput{Text: "wedged"}, domain.DeliveryGuard{})
	}()
	waitForFile(t, markerPath, 3*time.Second)

	// StopTurn must wait until InterruptTimeout (250ms in fakeDriver) and return DeadlineExceeded.
	start := time.Now()
	stopErr := sess.StopTurn(context.Background())
	elapsed := time.Since(start)
	if !errors.Is(stopErr, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded from StopTurn when turnId never arrives, got %v", stopErr)
	}
	if elapsed < 150*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("expected StopTurn to wait ~InterruptTimeout (250ms), waited %v", elapsed)
	}

	// Engine escalates to Close(); SendInput must unblock as Uncertain.
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := sess.Close(closeCtx); err != nil {
		t.Fatalf("Close after StopTurn timeout failed: %v", err)
	}

	select {
	case out := <-sendDone:
		if out.State != domain.DeliveryStateUncertain {
			t.Fatalf("expected Uncertain after Close escalation, got %+v", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Close did not unblock wedged SendInput in time")
	}
}

func TestFullEventMappingDialogsSteerSubagentsAndResume(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "rich.log")
	d := fakeDriver("rich_events", map[string]string{
		"ZAVOD_CODEX_LOG_FILE": logPath,
	})
	sink := newRecordingSink()

	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID:       "s-rich",
		LaunchAttemptID: 3,
		NativeSessionID: "thread-resumed-42",
		WorkspaceDir:    dir,
		ModelID:         "gpt-5.3-codex",
		ThinkingLevel:   "high",
		PermissionMode:  "on-request",
		Projects: []domain.ProjectRef{
			{Name: "proj-a", CanonicalPath: "/tmp/proj-a", Kind: domain.ProjectKindRepo},
		},
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start(resume) failed: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	if sess.NativeSessionID() != "thread-resumed-42" {
		t.Fatalf("expected resumed native thread ID, got %q", sess.NativeSessionID())
	}

	out := sess.SendInput(context.Background(), domain.TurnInput{
		TurnID: "client-turn-1",
		Text:   "inspect repo",
	}, domain.DeliveryGuard{})
	if out.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected Delivered, got %+v", out)
	}

	// Wait until turn/completed event arrives.
	waitUntil(t, 3*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		for _, ev := range sink.events {
			if ev.Kind == domain.StreamEventKindTurn && strings.Contains(string(ev.PayloadJSON), `"status":"completed"`) {
				return true
			}
		}
		return false
	})

	// Wait until both dialogs have opened and the second one was canceled via serverRequest/resolved.
	waitUntil(t, 2*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return len(sink.dialogs) >= 2 && len(sink.canceledDialogs) > 0
	})

	sink.mu.Lock()
	firstDialogID := sink.dialogs[0].RequestID
	secondDialogID := sink.dialogs[1].RequestID
	canceledID := sink.canceledDialogs[0]
	sink.mu.Unlock()

	if _, err := uuid.Parse(firstDialogID); err != nil {
		t.Fatalf("expected UUID for first dialog RequestID, got %q: %v", firstDialogID, err)
	}
	if _, err := uuid.Parse(secondDialogID); err != nil {
		t.Fatalf("expected UUID for second dialog RequestID, got %q: %v", secondDialogID, err)
	}
	if canceledID != secondDialogID {
		t.Fatalf("expected canceled dialog ID %q to match second dialog UUID %q", canceledID, secondDialogID)
	}

	// Answer the open dialog request using its generated UUID and strict Codex decision payload.
	ansOut := sess.RespondDialog(context.Background(), firstDialogID, []byte(`{"decision":"accept"}`), domain.DeliveryGuard{})
	if ansOut.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected RespondDialog Delivered, got %+v", ansOut)
	}

	sink.mu.Lock()
	events := append([]domain.NewStreamEvent(nil), sink.events...)
	streams := append([]domain.Stream(nil), sink.streams...)
	dialogs := append([]domain.Dialog(nil), sink.dialogs...)
	sink.mu.Unlock()

	var sawThinking, sawAssistantDelta, sawToolCompleted, sawSubagentMsg, sawTurnUsage bool
	for _, ev := range events {
		switch ev.Kind {
		case domain.StreamEventKindThinking:
			sawThinking = true
		case domain.StreamEventKindMessage:
			var p domain.MessageEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil {
				if ev.StreamID == "root" && p.Role == "assistant" && p.Delta && p.Text == "Done!" {
					sawAssistantDelta = true
				}
				if ev.StreamID == "sub-thread-1" && p.Text == "subagent output" {
					sawSubagentMsg = true
				}
			}
		case domain.StreamEventKindToolCall:
			var p domain.ToolCallEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil && p.ToolCallID == "cmd-1" && p.Status == domain.ToolCallStatusCompleted {
				if p.Cwd == "/repo" && p.ExitCode != nil && *p.ExitCode == 0 && p.Category == domain.ToolCallCategoryBash && strings.Contains(p.RawArguments, "ls -la") {
					sawToolCompleted = true
				}
			}
		case domain.StreamEventKindTurn:
			var p domain.TurnEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil && p.Status == domain.TurnStatusCompleted && p.Usage != nil && p.Usage.InputTokens == 120 && p.Usage.OutputTokens == 55 {
				sawTurnUsage = true
			}
		}
	}

	if !sawThinking || !sawAssistantDelta || !sawToolCompleted || !sawSubagentMsg || !sawTurnUsage {
		t.Fatalf("missing mapped events: thinking=%v assistant=%v tool=%v subagent=%v usage=%v",
			sawThinking, sawAssistantDelta, sawToolCompleted, sawSubagentMsg, sawTurnUsage)
	}

	var sawSubagentStream bool
	for _, st := range streams {
		if st.ID == "sub-thread-1" && st.Role == domain.StreamRoleSubagent {
			sawSubagentStream = true
		}
	}
	if !sawSubagentStream {
		t.Fatalf("expected subagent stream upsert, got %+v", streams)
	}
	if len(dialogs) < 2 {
		t.Fatalf("expected 2 dialog opens, got %d", len(dialogs))
	}

	// Verify thread/resume, writableRoots, and JSON-RPC approval response were written.
	waitUntil(t, 2*time.Second, func() bool {
		raw, _ := os.ReadFile(logPath)
		s := string(raw)
		return strings.Contains(s, `"method":"thread/resume"`) &&
			strings.Contains(s, `"/tmp/proj-a"`) &&
			strings.Contains(s, `"id":901`) &&
			strings.Contains(s, `"decision":"accept"`)
	})
}

func TestTripleConcurrentSessionClose(t *testing.T) {
	dir := t.TempDir()
	d := fakeDriver("standard", nil)
	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID: "s-close3", LaunchAttemptID: 1, WorkspaceDir: dir,
	}, nil, newRecordingSink())
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if closeErr := sess.Close(ctx); closeErr != nil {
				t.Errorf("Close returned error: %v", closeErr)
			}
		}()
	}
	wg.Wait()
}

func TestDialogsUUIDUniquenessAndStrictCodexProtocolValidation(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "dialogs.log")
	d := fakeDriver("dialogs_protocol", map[string]string{
		"ZAVOD_CODEX_LOG_FILE": logPath,
	})
	sink := newRecordingSink()

	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID: "s-dlg-proto", LaunchAttemptID: 1, WorkspaceDir: dir,
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	out := sess.SendInput(context.Background(), domain.TurnInput{
		TurnID: "local-dlg-turn",
		Text:   "trigger dialogs",
	}, domain.DeliveryGuard{})
	if out.State != domain.DeliveryStateDelivered {
		t.Fatalf("SendInput failed: %+v", out)
	}

	waitUntil(t, 3*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return len(sink.dialogs) == 4
	})

	sink.mu.Lock()
	dlgs := append([]domain.Dialog(nil), sink.dialogs...)
	sink.mu.Unlock()

	// 1. Two server requests with identical JSON-RPC id: 1 must receive distinct UUID RequestIDs.
	dlgCmd := dlgs[0]
	dlgFile := dlgs[1]
	dlgPerm := dlgs[2]
	dlgInput := dlgs[3]

	for i, dlg := range dlgs {
		if _, err := uuid.Parse(dlg.RequestID); err != nil {
			t.Fatalf("dialog[%d] RequestID %q is not a valid UUID: %v", i, dlg.RequestID, err)
		}
	}
	if dlgCmd.RequestID == dlgFile.RequestID {
		t.Fatalf("two dialogs with same JSON-RPC id:1 collided on RequestID %q", dlgCmd.RequestID)
	}

	// Verify default availableDecisions injected on dlgFile when omitted.
	if !strings.Contains(string(dlgFile.PayloadJSON), `"availableDecisions":["accept","decline"]`) {
		t.Fatalf("expected default availableDecisions in payload_json, got %s", string(dlgFile.PayloadJSON))
	}
	if !strings.Contains(string(dlgFile.SchemaJSON), `"required":["decision"]`) {
		t.Fatalf("expected required decision in confirm schema_json, got %s", string(dlgFile.SchemaJSON))
	}

	// 2. Command approval with availableDecisions including execpolicy amendment:
	// Reject invalid answers (arbitrary object, legacy approved without decision, unknown decision, mismatched policy).
	for _, bad := range []string{
		`{}`,
		`{"approved":true}`,
		`{"decision":"approve"}`,
		`{"decision":{"arbitrary":"payload"}}`,
		`{"decision":{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["rm","-rf","/"]}}}`,
	} {
		res := sess.RespondDialog(context.Background(), dlgCmd.RequestID, []byte(bad), domain.DeliveryGuard{})
		if res.State != domain.DeliveryStateNotSent || !errors.Is(res.Err, domain.ErrBadRequest) {
			t.Fatalf("expected NotSent+ErrBadRequest for cmd dialog answer %s, got %+v", bad, res)
		}
	}
	// Accept valid policy object matching availableDecisions.
	validPolicyAns := `{"decision":{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["git","status"]}}}`
	if res := sess.RespondDialog(context.Background(), dlgCmd.RequestID, []byte(validPolicyAns), domain.DeliveryGuard{}); res.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected policy amendment decision Delivered, got %+v", res)
	}

	// 3. File approval with default availableDecisions ["accept","decline"]:
	// "acceptForSession" is not in availableDecisions -> must be rejected.
	if res := sess.RespondDialog(context.Background(), dlgFile.RequestID, []byte(`{"decision":"acceptForSession"}`), domain.DeliveryGuard{}); res.State != domain.DeliveryStateNotSent {
		t.Fatalf("expected acceptForSession rejected when not in availableDecisions, got %+v", res)
	}
	if res := sess.RespondDialog(context.Background(), dlgFile.RequestID, []byte(`{"decision":"decline"}`), domain.DeliveryGuard{}); res.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected decline Delivered, got %+v", res)
	}

	// 4. Permissions approval: kind="permissions", requires permissions object and scope in ["turn","session"].
	if dlgPerm.Kind != "permissions" {
		t.Fatalf("expected kind=permissions, got %q", dlgPerm.Kind)
	}
	for _, bad := range []string{
		`{}`,
		`{"permissions":{"network":{"enabled":true}}}`,
		`{"scope":"session"}`,
		`{"permissions":{"network":{"enabled":true}},"scope":"forever"}`,
	} {
		res := sess.RespondDialog(context.Background(), dlgPerm.RequestID, []byte(bad), domain.DeliveryGuard{})
		if res.State != domain.DeliveryStateNotSent || !errors.Is(res.Err, domain.ErrBadRequest) {
			t.Fatalf("expected NotSent+ErrBadRequest for permissions answer %s, got %+v", bad, res)
		}
	}
	validPermAns := `{"permissions":{"network":{"enabled":true}},"scope":"session","extra":"ignored"}`
	if res := sess.RespondDialog(context.Background(), dlgPerm.RequestID, []byte(validPermAns), domain.DeliveryGuard{}); res.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected valid permissions answer Delivered, got %+v", res)
	}

	// 5. Tool requestUserInput: kind="user_input", requires answers[q.id].answers = [string...].
	if dlgInput.Kind != "user_input" {
		t.Fatalf("expected kind=user_input, got %q", dlgInput.Kind)
	}
	for _, bad := range []string{
		`{}`,
		`{"answers":{"q1":{"answers":["fast"]}}}`, // missing q2
		`{"answers":{"q1":"fast","q2":"note"}}`,   // wrong shape
		`{"answers":{"q1":{"answers":[123]},"q2":{"answers":["note"]}}}`,
		`{"answers":{"q1":{"answers":["fast"]},"q2":{"answers":["note"]},"q3":{"answers":["extra"]}}}`,
	} {
		res := sess.RespondDialog(context.Background(), dlgInput.RequestID, []byte(bad), domain.DeliveryGuard{})
		if res.State != domain.DeliveryStateNotSent || !errors.Is(res.Err, domain.ErrBadRequest) {
			t.Fatalf("expected NotSent+ErrBadRequest for user_input answer %s, got %+v", bad, res)
		}
	}
	validInputAns := `{"answers":{"q1":{"answers":["fast"]},"q2":{"answers":["ship it"]}}}`
	if res := sess.RespondDialog(context.Background(), dlgInput.RequestID, []byte(validInputAns), domain.DeliveryGuard{}); res.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected valid user_input answer Delivered, got %+v", res)
	}

	// Verify exact JSON-RPC result frames written to fake-CLI stdin.
	waitUntil(t, 2*time.Second, func() bool {
		raw, _ := os.ReadFile(logPath)
		s := string(raw)
		return strings.Contains(s, `"result":{"decision":{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["git","status"]}}}`) &&
			strings.Contains(s, `"result":{"decision":"decline"}`) &&
			strings.Contains(s, `"result":{"permissions":{"network":{"enabled":true}},"scope":"session"}`) &&
			strings.Contains(s, `"result":{"answers":{"q1":{"answers":["fast"]},"q2":{"answers":["ship it"]}}}`)
	})
}

func TestOnDialogOpenFailureCleansUpPendingAndEmitsError(t *testing.T) {
	dir := t.TempDir()
	d := fakeDriver("dialogs_protocol", nil)
	sink := newRecordingSink()
	sink.dialogOpenErr = errors.New("db disk full")

	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID: "s-dlg-err", LaunchAttemptID: 1, WorkspaceDir: dir,
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	out := sess.SendInput(context.Background(), domain.TurnInput{Text: "trigger"}, domain.DeliveryGuard{})
	if out.State != domain.DeliveryStateDelivered {
		t.Fatalf("SendInput failed: %+v", out)
	}

	waitUntil(t, 2*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		for _, ev := range sink.events {
			if ev.Kind == domain.StreamEventKindTurn && strings.Contains(string(ev.PayloadJSON), `"dialog_open_failed"`) {
				return true
			}
		}
		return false
	})
}

func TestCanonicalTurnIDMappingAcrossAllEvents(t *testing.T) {
	dir := t.TempDir()
	d := fakeDriver("native_turn_mapping", nil)
	sink := newRecordingSink()

	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID: "s-turn-map", LaunchAttemptID: 1, WorkspaceDir: dir,
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	out := sess.SendInput(context.Background(), domain.TurnInput{
		TurnID: "local-turn-1",
		Text:   "inspect",
	}, domain.DeliveryGuard{})
	if out.State != domain.DeliveryStateDelivered {
		t.Fatalf("SendInput failed: %+v", out)
	}

	waitUntil(t, 3*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		for _, ev := range sink.events {
			if ev.StreamID == "root" && ev.Kind == domain.StreamEventKindTurn && strings.Contains(string(ev.PayloadJSON), `"status":"completed"`) {
				return true
			}
		}
		return false
	})

	sink.mu.Lock()
	events := append([]domain.NewStreamEvent(nil), sink.events...)
	sink.mu.Unlock()

	var sawThinking, sawTool, sawMessage, sawTurn bool
	for _, ev := range events {
		if ev.StreamID != "root" {
			continue
		}
		if ev.TurnID != "local-turn-1" {
			t.Fatalf("root event kind=%s had TurnID=%q, want canonical %q (payload=%s)",
				ev.Kind, ev.TurnID, "local-turn-1", string(ev.PayloadJSON))
		}
		switch ev.Kind {
		case domain.StreamEventKindThinking:
			sawThinking = true
		case domain.StreamEventKindToolCall:
			sawTool = true
		case domain.StreamEventKindMessage:
			sawMessage = true
		case domain.StreamEventKindTurn:
			sawTurn = true
		}
	}
	if !sawThinking || !sawTool || !sawMessage || !sawTurn {
		t.Fatalf("expected all root event kinds mapped to local-turn-1: thinking=%v tool=%v message=%v turn=%v",
			sawThinking, sawTool, sawMessage, sawTurn)
	}
}

func TestLocalImageAttachmentPathValidation(t *testing.T) {
	dir := t.TempDir()
	outsideDir := t.TempDir()
	logPath := filepath.Join(dir, "att.log")

	uploadsDir := filepath.Join(dir, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o700); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	validImg := filepath.Join(uploadsDir, "ok.png")
	if err := os.WriteFile(validImg, []byte("pngdata"), 0o600); err != nil {
		t.Fatalf("write valid image: %v", err)
	}
	outsideFile := filepath.Join(outsideDir, "secret.png")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	symlinkImg := filepath.Join(uploadsDir, "escape.png")
	if err := os.Symlink(outsideFile, symlinkImg); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	d := fakeDriver("standard", map[string]string{
		"ZAVOD_CODEX_LOG_FILE": logPath,
	})
	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID: "s-att", LaunchAttemptID: 1, WorkspaceDir: dir,
	}, nil, newRecordingSink())
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	beforeBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log before invalid attachments: %v", err)
	}

	for _, badPath := range []string{
		"/etc/passwd",
		"../secret.png",
		"uploads/../secret.png",
		"other/ok.png",
		"uploads/does-not-exist.png",
		"uploads/escape.png",
	} {
		out := sess.SendInput(context.Background(), domain.TurnInput{
			TurnID: "t-bad",
			Text:   "check image",
			Attachments: []domain.AttachmentRef{
				{RelativePath: badPath, MimeType: "image/png"},
			},
		}, domain.DeliveryGuard{})
		if out.State != domain.DeliveryStateNotSent {
			t.Fatalf("path %q: expected DeliveryStateNotSent, got %+v", badPath, out)
		}
		if !errors.Is(out.Err, domain.ErrForbidden) {
			t.Fatalf("path %q: expected ErrForbidden, got %v", badPath, out.Err)
		}
	}

	// Zero bytes must have been written to stdin for all rejected attachments.
	afterBadBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log after invalid attachments: %v", err)
	}
	if len(afterBadBytes) != len(beforeBytes) {
		t.Fatalf("rejected attachment wrote bytes to stdin: %q", string(afterBadBytes[len(beforeBytes):]))
	}

	// Valid upload inside workspaceDir/uploads/ succeeds and emits localImage.
	okOut := sess.SendInput(context.Background(), domain.TurnInput{
		TurnID: "t-ok",
		Text:   "check valid image",
		Attachments: []domain.AttachmentRef{
			{RelativePath: "uploads/ok.png", MimeType: "image/png"},
		},
	}, domain.DeliveryGuard{})
	if okOut.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected valid upload Delivered, got %+v", okOut)
	}

	// Steer must also enforce F16 validation before writing to stdin.
	steerBad := sess.Steer(context.Background(), domain.TurnInput{
		TurnID: "t-steer-bad",
		Text:   "steer with traversal",
		Attachments: []domain.AttachmentRef{
			{RelativePath: "../secret.png", MimeType: "image/png"},
		},
	}, domain.DeliveryGuard{})
	if steerBad.State != domain.DeliveryStateNotSent || !errors.Is(steerBad.Err, domain.ErrForbidden) {
		t.Fatalf("expected Steer to reject invalid attachment with NotSent+ErrForbidden, got %+v", steerBad)
	}

	waitUntil(t, 2*time.Second, func() bool {
		raw, _ := os.ReadFile(logPath)
		return strings.Contains(string(raw), `"type":"localImage"`) &&
			strings.Contains(string(raw), validImg)
	})
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for marker file %s", path)
}

func waitUntil(t *testing.T, timeout time.Duration, pred func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pred() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("condition not satisfied within %v", timeout)
}
