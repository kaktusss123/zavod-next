package codex_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
)

func TestCapabilitiesHonest(t *testing.T) {
	d := dynamicFakeDriver("model_list_paginated", nil, nil)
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
	if len(caps.Models) == 0 || !slices.Equal(caps.PermissionModes, []string{"read-only", "on-request", "auto", "never"}) {
		t.Fatalf("unexpected discovered models/permissionModes: %+v", caps)
	}
	wantKinds := map[string]domain.PermissionModeKind{
		"read-only":  domain.PermissionModeKindReadOnly,
		"on-request": domain.PermissionModeKindWorkspaceOnRequest,
		"auto":       domain.PermissionModeKindAutomatic,
		"never":      domain.PermissionModeKindUnrestricted,
	}
	if len(caps.PermissionModeKinds) != len(wantKinds) {
		t.Fatalf("permissionModeKinds = %+v, want %+v", caps.PermissionModeKinds, wantKinds)
	}
	for mode, want := range wantKinds {
		if got := caps.PermissionModeKinds[mode]; got != want {
			t.Fatalf("permissionModeKinds[%q] = %q, want %q", mode, got, want)
		}
	}
	caps.PermissionModeKinds["never"] = domain.PermissionModeKindManual
	caps2, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("second Capabilities failed: %v", err)
	}
	if caps2.PermissionModeKinds["never"] != domain.PermissionModeKindUnrestricted {
		t.Fatalf("expected fresh permissionModeKinds map per call, got %+v", caps2.PermissionModeKinds)
	}
}

func checkSessionConfig(t *testing.T, raw json.RawMessage, project, workspace string, shared bool) {
	t.Helper()
	var params struct {
		Cwd    string
		Config struct {
			UserInput                bool  `json:"features.default_mode_request_user_input"`
			InAppLocalAutomation     *bool `json:"features.in_app_local_automation"`
			OpenAIAutomationsEnabled *bool `json:"apps.connector_openai_automations.enabled"`
			UnloadDelay              *int  `json:"thread_unload_delay_secs"`
			Servers                  map[string]struct {
				Command string
				Args    []string
			} `json:"mcp_servers"`
		}
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatal(err)
	}
	if params.Cwd != project {
		t.Fatalf("cwd = %q, want %q", params.Cwd, project)
	}
	if !params.Config.UserInput {
		t.Fatal("request_user_input not enabled in Default mode")
	}
	if params.Config.InAppLocalAutomation == nil || *params.Config.InAppLocalAutomation {
		t.Fatalf("expected features.in_app_local_automation=false, got %s", raw)
	}
	if params.Config.OpenAIAutomationsEnabled == nil || *params.Config.OpenAIAutomationsEnabled {
		t.Fatalf("expected apps.connector_openai_automations.enabled=false, got %s", raw)
	}
	if delay := params.Config.UnloadDelay; (delay != nil) != shared || (delay != nil && *delay != 0) {
		t.Fatalf("unexpected unload delay for shared=%t: %s", shared, raw)
	}
	if workspace == "" {
		if params.Config.Servers != nil {
			t.Fatal("unexpected MCP override without a session directory")
		}
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	server := params.Config.Servers["zavod"]
	if server.Command != executable || !slices.Equal(server.Args, []string{"mcp", "--session-dir", workspace}) {
		t.Fatalf("wrong session MCP settings for %q: %+v", workspace, server)
	}
}

func TestSessionConfigOnStartAndResume(t *testing.T) {
	workspace, project := t.TempDir(), t.TempDir()
	for _, tc := range []struct{ native, method, dir string }{
		{"", "thread/start", workspace},
		{"thread-fake-1", "thread/resume", workspace},
		{"", "thread/start", ""},
	} {
		log := filepath.Join(t.TempDir(), "stdin.log")
		d := fakeDriver("standard", map[string]string{"ZAVOD_CODEX_LOG_FILE": log})
		session, err := d.Start(t.Context(), domain.LaunchSpec{
			SessionID: "session", WorkspaceDir: tc.dir, NativeSessionID: tc.native,
			Projects: []domain.ProjectRef{{CanonicalPath: project}},
		}, nil, newRecordingSink())
		if err != nil {
			t.Fatal(err)
		}
		out := session.SendInput(t.Context(), domain.TurnInput{TurnID: "turn-1", Text: "hello"}, domain.DeliveryGuard{})
		if err := session.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if out.Err != nil {
			t.Fatal(out.Err)
		}
		data, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		var params json.RawMessage
		var turn struct {
			AdditionalContext map[string]struct{ Kind, Value string }
		}
		for line := range strings.Lines(string(data)) {
			var request fakeReq
			if err := json.Unmarshal([]byte(line), &request); err != nil {
				t.Fatal(err)
			}
			if request.Method == tc.method {
				params = request.Params
			}
			if request.Method == "turn/start" {
				if err := json.Unmarshal(request.Params, &turn); err != nil {
					t.Fatal(err)
				}
			}
		}
		checkSessionConfig(t, params, project, tc.dir, false)
		guide := turn.AdditionalContext["zavod"]
		if guide.Kind != "application" ||
			!strings.Contains(guide.Value, "message_user__request_user_input") ||
			!strings.Contains(guide.Value, "request_user_input_async") ||
			strings.Contains(guide.Value, "ask in chat") ||
			!strings.Contains(guide.Value, "zavod_schedules") ||
			!strings.Contains(guide.Value, "Codex automations") ||
			!strings.Contains(guide.Value, "genui") {
			t.Fatalf("missing ZAVOD guidance after %s: %+v", tc.method, guide)
		}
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
		const writeLimit = 4096
		d := codex.New(codex.Config{
			BinaryPath:         os.Args[0],
			BaseArgs:           []string{"-test.run=^TestHelperCodexProcess$"},
			ExtraEnv:           map[string]string{"ZAVOD_CODEX_HELPER_SCENARIO": "standard"},
			MaxWriteFrameBytes: writeLimit,
			CloseGrace:         100 * time.Millisecond,
			InitTimeout:        5 * time.Second,
			InterruptTimeout:   250 * time.Millisecond,
			Models:             testCodexModels(),
		})
		sess, err := d.Start(context.Background(), domain.LaunchSpec{
			SessionID: "s-big", LaunchAttemptID: 1, WorkspaceDir: dir,
		}, nil, newRecordingSink())
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		defer func() { _ = sess.Close(context.Background()) }()

		out := sess.SendInput(context.Background(), domain.TurnInput{
			Text: strings.Repeat("x", writeLimit+64),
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

func TestDialogResolvedDuringBeforeWriteIsNotSent(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	releasePath := filepath.Join(dir, "resolve-dialog")
	d := fakeDriver("rich_events", map[string]string{"ZAVOD_CODEX_RELEASE_FILE": releasePath})
	sink := newRecordingSink()
	sess, err := d.Start(ctx, domain.LaunchSpec{SessionID: "s-resolved", WorkspaceDir: dir}, nil, sink)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()
	if out := sess.SendInput(ctx, domain.TurnInput{Text: "open dialog"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("SendInput: %+v", out)
	}
	waitUntil(t, 3*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return len(sink.dialogs) == 2
	})
	sink.mu.Lock()
	requestID := sink.dialogs[0].RequestID
	sink.mu.Unlock()

	out := sess.RespondDialog(ctx, requestID, []byte(`{"decision":"accept"}`), domain.DeliveryGuard{
		BeforeWrite: func() error {
			if err := os.WriteFile(releasePath, []byte("resolve"), 0o600); err != nil {
				t.Fatalf("signal resolution: %v", err)
			}
			waitUntil(t, 3*time.Second, func() bool {
				sink.mu.Lock()
				defer sink.mu.Unlock()
				return len(sink.canceledDialogs) == 2 && sink.canceledDialogs[1] == requestID
			})
			return nil
		},
	})
	if out.State != domain.DeliveryStateNotSent || out.ErrorCode != "dialog_not_found" {
		t.Fatalf("expected the resolved request to reject the write, got %+v", out)
	}
}

func TestAsyncQuestionDeliveryAndTurnEnd(t *testing.T) {
	ctx := t.Context()
	sink := newRecordingSink()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "async.log")
	drv := fakeDriver("async_questions", map[string]string{"ZAVOD_CODEX_LOG_FILE": logPath})
	sess, err := drv.Start(ctx, domain.LaunchSpec{SessionID: "s-async", WorkspaceDir: dir}, nil, sink)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close(ctx) }()
	if out := sess.SendInput(ctx, domain.TurnInput{Text: "ask"}, domain.DeliveryGuard{}); out.Err != nil {
		t.Fatal(out.Err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return len(sink.dialogs) >= 4
	})
	sink.mu.Lock()
	dialogs := slices.Clone(sink.dialogs)
	sink.mu.Unlock()
	if len(dialogs) != 4 || !strings.Contains(string(dialogs[3].PayloadJSON), "Question d") {
		t.Fatalf("repeated item opened another form: %s", dialogs[3].PayloadJSON)
	}
	answer := func(i int, text string) domain.DeliveryOutcome {
		body := []byte(`{"answers":{"question_1":{"answers":["` + text + `"]}}}`)
		return sess.RespondDialog(ctx, dialogs[i].RequestID, body, domain.DeliveryGuard{})
	}
	if out := answer(0, "reject"); out.State != domain.DeliveryStateNotSent || out.ErrorCode != "rpc_error_-32602" {
		t.Fatalf("rejected answer: %+v", out)
	}
	for _, i := range []int{1, 0} {
		if out := answer(i, "yes"); out.State != domain.DeliveryStateDelivered {
			t.Fatalf("answer %d: %+v", i, out)
		}
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	first := strings.Index(string(log), `call_id=\"b\")\n[[\"yes\"]]`)
	second := strings.Index(string(log), `call_id=\"a\")\n[[\"yes\"]]`)
	if first < 0 || second <= first {
		t.Fatalf("answers did not identify their calls in order: %s", log)
	}
	if out := answer(2, "no-reply"); out.State != domain.DeliveryStateUncertain || out.ErrorCode != "rpc_timeout" {
		t.Fatalf("missing ack: %+v", out)
	}
	if err := sess.StopTurn(ctx); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return slices.Equal(sink.canceledDialogs, []string{dialogs[3].RequestID})
	})
	for i := range dialogs {
		if out := answer(i, "late"); out.ErrorCode != "dialog_not_found" {
			t.Fatalf("late answer %d: %+v", i, out)
		}
	}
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

	// 1. Concurrent server requests must receive distinct UUID RequestIDs.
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
		t.Fatalf("two dialogs collided on RequestID %q", dlgCmd.RequestID)
	}

	// Verify default availableDecisions injected on dlgFile when omitted.
	if !strings.Contains(string(dlgFile.PayloadJSON), `"availableDecisions":["accept","acceptForSession","decline","cancel"]`) {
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

	// File approval has four native decisions even though the request has no list.
	if res := sess.RespondDialog(context.Background(), dlgFile.RequestID, []byte(`{"decision":"cancel"}`), domain.DeliveryGuard{}); res.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected cancel Delivered, got %+v", res)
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
			strings.Contains(s, `"result":{"decision":"cancel"}`) &&
			strings.Contains(s, `"result":{"permissions":{"network":{"enabled":true}},"scope":"session"}`) &&
			strings.Contains(s, `"result":{"answers":{"q1":{"answers":["fast"]},"q2":{"answers":["ship it"]}}}`)
	})
}

func TestOnDialogOpenFailureSendsNativeRefusalWithoutFalseTurnFailed(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "refusals.log")
	d := fakeDriver("dialog_open_refusals", map[string]string{
		"ZAVOD_CODEX_LOG_FILE": logPath,
	})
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

	// All server requests must receive safe native refusals on stdin without hanging Codex.
	waitUntil(t, 2*time.Second, func() bool {
		raw, _ := os.ReadFile(logPath)
		s := string(raw)
		return strings.Contains(s, `"id":201,"result":{"decision":"decline"}`) &&
			strings.Contains(s, `"id":202,"result":{"decision":"abort"}`) &&
			strings.Contains(s, `"id":203,"result":{"permissions":{},"scope":"turn"}`) &&
			strings.Contains(s, `"id":"204","error":{"code":-32000`) &&
			strings.Contains(s, `"id":"205","result":{"action":"decline"}`)
	})

	// Must NOT emit a false TurnStatusFailed while the process is still alive.
	sink.mu.Lock()
	events := append([]domain.NewStreamEvent(nil), sink.events...)
	sink.mu.Unlock()
	for _, ev := range events {
		if ev.Kind == domain.StreamEventKindTurn && strings.Contains(string(ev.PayloadJSON), `"status":"failed"`) {
			t.Fatalf("unexpected false TurnStatusFailed on OnDialogOpen error: %s", string(ev.PayloadJSON))
		}
	}
}

func TestOnDialogOpenRefusalFailureClosesWedgedSession(t *testing.T) {
	dir := t.TempDir()
	stdinMarker := filepath.Join(dir, "partial-stdin")
	releasePath := filepath.Join(dir, "emit_dialog.go")
	d := fakeDriver("stall_stdin_after_turn_start", map[string]string{
		"ZAVOD_CODEX_RELEASE_FILE": releasePath,
		"ZAVOD_CODEX_MARKER_FILE":  stdinMarker,
	})
	sink := newRecordingSink()
	sink.dialogOpenErr = errors.New("sqlite locked")

	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID: "s-refuse-close", LaunchAttemptID: 11, WorkspaceDir: dir,
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	if out := sess.SendInput(context.Background(), domain.TurnInput{Text: "start"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("SendInput failed: %+v", out)
	}

	// Stall stdin with a 1 MiB steer so the native dialog refusal cannot be written.
	steerDone := make(chan domain.DeliveryOutcome, 1)
	go func() {
		steerDone <- sess.Steer(context.Background(), domain.TurnInput{Text: strings.Repeat("s", 1024*1024)}, domain.DeliveryGuard{})
	}()
	waitUntil(t, 3*time.Second, func() bool {
		_, err := os.Stat(stdinMarker)
		return err == nil
	})

	// Trigger the fake server to emit an approval request while stdin is wedged.
	if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
		t.Fatalf("write release file: %v", err)
	}

	// Background Close must terminate the process and surface the failure via OnProcessExit.
	waitUntil(t, 3*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return sink.exitCalled
	})

	sink.mu.Lock()
	exitErr := sink.exitErr
	events := append([]domain.NewStreamEvent(nil), sink.events...)
	sink.mu.Unlock()

	if exitErr == nil || !strings.Contains(exitErr.Error(), "native refusal failed") {
		t.Fatalf("expected OnProcessExit to receive refusal failure error, got %v", exitErr)
	}
	for _, ev := range events {
		if ev.Kind == domain.StreamEventKindTurn && strings.Contains(string(ev.PayloadJSON), `"status":"failed"`) {
			t.Fatalf("unexpected false TurnStatusFailed while closing wedged session: %s", string(ev.PayloadJSON))
		}
	}

	select {
	case out := <-steerDone:
		if out.State != domain.DeliveryStateUncertain {
			t.Fatalf("expected wedged Steer to unblock as Uncertain, got %+v", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("wedged Steer did not unblock after background Close")
	}
}

func TestLegacyReviewDecisionsPermissionsSubsetAndSecretBlocking(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "legacy_secret.log")
	d := fakeDriver("legacy_and_secret_dialogs", map[string]string{
		"ZAVOD_CODEX_LOG_FILE": logPath,
	})
	sink := newRecordingSink()

	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID: "s-legacy-secret", LaunchAttemptID: 1, WorkspaceDir: dir,
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	out := sess.SendInput(context.Background(), domain.TurnInput{Text: "trigger dialogs"}, domain.DeliveryGuard{})
	if out.State != domain.DeliveryStateDelivered {
		t.Fatalf("SendInput failed: %+v", out)
	}

	// 6 non-secret dialogs should open; the 7th (isSecret:true) must be rejected natively without OnDialogOpen.
	waitUntil(t, 3*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		if len(sink.dialogs) < 6 {
			return false
		}
		for _, ev := range sink.events {
			if ev.Kind == domain.StreamEventKindMessage && strings.Contains(string(ev.PayloadJSON), "protected input surface") {
				return true
			}
		}
		return false
	})

	sink.mu.Lock()
	dlgs := append([]domain.Dialog(nil), sink.dialogs...)
	sink.mu.Unlock()

	if len(dlgs) != 6 {
		t.Fatalf("expected exactly 6 dialogs (isSecret must not call OnDialogOpen), got %d", len(dlgs))
	}

	dlgExec1 := dlgs[0]
	dlgPatch := dlgs[1]
	dlgExec2 := dlgs[2]
	dlgPermSub := dlgs[3]
	dlgPermDeny := dlgs[4]

	// Legacy execCommandApproval must NOT advertise v2 accept/decline and must reject v2 decisions.
	if strings.Contains(string(dlgExec1.PayloadJSON), `"accept"`) {
		t.Fatalf("legacy dialog must not inject v2 accept decision: %s", string(dlgExec1.PayloadJSON))
	}
	for _, bad := range []string{
		`{"decision":"accept"}`,
		`{"decision":"decline"}`,
		`{"decision":"acceptForSession"}`,
		`{"decision":{"denied":{}}}`,
		`{"decision":{"denied":{"rejection":123}}}`,
		`{"decision":{"denied":{"rejection":"no","extra":true}}}`,
	} {
		res := sess.RespondDialog(context.Background(), dlgExec1.RequestID, []byte(bad), domain.DeliveryGuard{})
		if res.State != domain.DeliveryStateNotSent || !errors.Is(res.Err, domain.ErrBadRequest) {
			t.Fatalf("expected NotSent+ErrBadRequest for legacy decision %s, got %+v", bad, res)
		}
	}
	if res := sess.RespondDialog(context.Background(), dlgExec1.RequestID, []byte(`{"decision":"approved"}`), domain.DeliveryGuard{}); res.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected legacy approved Delivered, got %+v", res)
	}
	if res := sess.RespondDialog(context.Background(), dlgPatch.RequestID, []byte(`{"decision":{"denied":{"rejection":"unsafe patch"}}}`), domain.DeliveryGuard{}); res.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected legacy denied object Delivered, got %+v", res)
	}
	if res := sess.RespondDialog(context.Background(), dlgExec2.RequestID, []byte(`{"decision":"abort"}`), domain.DeliveryGuard{}); res.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected legacy abort Delivered, got %+v", res)
	}

	// Permissions validation: reject unknown keys, unrequested categories, or supersets.
	for _, bad := range []string{
		`{"permissions":{"other":{"enabled":true}},"scope":"turn"}`,
		`{"permissions":{"fileSystem":{"read":["/repo/a","/etc/passwd"]}},"scope":"turn"}`,
		`{"permissions":{"fileSystem":{"write":["/repo/a"]}},"scope":"turn"}`,
		`{"permissions":{"network":{"enabled":true,"extra":true}},"scope":"turn"}`,
	} {
		res := sess.RespondDialog(context.Background(), dlgPermSub.RequestID, []byte(bad), domain.DeliveryGuard{})
		if res.State != domain.DeliveryStateNotSent || !errors.Is(res.Err, domain.ErrBadRequest) {
			t.Fatalf("expected NotSent+ErrBadRequest for excessive permissions %s, got %+v", bad, res)
		}
	}
	// Strict subset of requested permissions must succeed.
	if res := sess.RespondDialog(context.Background(), dlgPermSub.RequestID, []byte(`{"permissions":{"fileSystem":{"read":["/repo/a"]}},"scope":"turn"}`), domain.DeliveryGuard{}); res.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected subset permissions Delivered, got %+v", res)
	}
	// Empty {} permissions object (explicit deny) must succeed.
	if res := sess.RespondDialog(context.Background(), dlgPermDeny.RequestID, []byte(`{"permissions":{},"scope":"turn"}`), domain.DeliveryGuard{}); res.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected empty permissions deny Delivered, got %+v", res)
	}

	for _, bad := range []string{
		`{"permissions":{"fileSystem":{"globScanMaxDepth":2,"entries":[{"access":"read","path":{"type":"path","path":"/repo/a"}},{"access":"deny","path":{"type":"glob_pattern","pattern":"/repo/a/**/.env"}}]}},"scope":"turn"}`,
		`{"permissions":{"fileSystem":{"globScanMaxDepth":3,"entries":[{"access":"read","path":{"type":"path","path":"/repo/a"}}]}},"scope":"turn"}`,
	} {
		if out := sess.RespondDialog(context.Background(), dlgs[5].RequestID, []byte(bad), domain.DeliveryGuard{}); out.State != domain.DeliveryStateNotSent || !errors.Is(out.Err, domain.ErrBadRequest) {
			t.Fatalf("expanded permissions reached the wire: %+v", out)
		}
	}
	grant := []byte(`{"permissions":{"fileSystem":{"globScanMaxDepth":3,"entries":[{"access":"read","path":{"type":"path","path":"/repo/a"}},{"access":"deny","path":{"type":"glob_pattern","pattern":"/repo/a/**/.env"}}]}},"scope":"turn"}`)
	if out := sess.RespondDialog(context.Background(), dlgs[5].RequestID, grant, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("exact file system rules rejected: %+v", out)
	}

	// Verify exact wire frames including native -32000 error for secret requestUserInput (id 106).
	waitUntil(t, 2*time.Second, func() bool {
		raw, _ := os.ReadFile(logPath)
		s := string(raw)
		return strings.Contains(s, `"id":101,"result":{"decision":"approved"}`) &&
			strings.Contains(s, `"id":102,"result":{"decision":{"denied":{"rejection":"unsafe patch"}}}`) &&
			strings.Contains(s, `"id":103,"result":{"decision":"abort"}`) &&
			strings.Contains(s, `"id":104,"result":{"permissions":{"fileSystem":{"read":["/repo/a"]}},"scope":"turn"}`) &&
			strings.Contains(s, `"id":105,"result":{"permissions":{},"scope":"turn"}`) &&
			strings.Contains(s, `"id":107,"result":{"permissions":{"fileSystem":{"entries":`) &&
			strings.Contains(s, `"globScanMaxDepth":3}}`) &&
			strings.Contains(s, `"id":106,"error":{"code":-32000,"message":"secret Codex questions require a protected input surface"}`)
	})
}

func TestStopTurnDoesNotHangOnStalled1MiBWriteWithKnownTurnID(t *testing.T) {
	dir := t.TempDir()
	stdinMarker := filepath.Join(dir, "partial-stdin")
	d := fakeDriver("stall_stdin_after_turn_start", map[string]string{"ZAVOD_CODEX_MARKER_FILE": stdinMarker})
	sink := newRecordingSink()

	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID: "s-write-sem", LaunchAttemptID: 1, WorkspaceDir: dir,
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	// Establish active turnId ("turn-known-1") before stdin stalls.
	if out := sess.SendInput(context.Background(), domain.TurnInput{Text: "begin"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("initial SendInput failed: %+v", out)
	}

	// Stall stdin write with a 1 MiB Steer frame holding writeSem.
	steerDone := make(chan domain.DeliveryOutcome, 1)
	go func() {
		steerDone <- sess.Steer(context.Background(), domain.TurnInput{
			Text: strings.Repeat("a", 1024*1024),
		}, domain.DeliveryGuard{})
	}()
	waitUntil(t, 3*time.Second, func() bool {
		_, err := os.Stat(stdinMarker)
		return err == nil
	})

	// StopTurn(100ms) attempts turn/interrupt for turn-known-1; it must exit at ~100ms
	// rather than blocking forever on writeSem.
	stopStart := time.Now()
	stopCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	stopErr := sess.StopTurn(stopCtx)
	elapsed := time.Since(stopStart)
	if !errors.Is(stopErr, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded from StopTurn(100ms), got %v", stopErr)
	}
	if elapsed < 70*time.Millisecond || elapsed > 500*time.Millisecond {
		t.Fatalf("expected StopTurn(100ms) to finish in ~100ms, took %v", elapsed)
	}

	// Escalating to Close must immediately kill the process and unblock the stalled Steer.
	closeStart := time.Now()
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer closeCancel()
	if err := sess.Close(closeCtx); err != nil {
		t.Fatalf("Close failed after StopTurn timeout: %v", err)
	}
	if closeElapsed := time.Since(closeStart); closeElapsed > 500*time.Millisecond {
		t.Fatalf("Close took too long: %v", closeElapsed)
	}

	select {
	case out := <-steerDone:
		if out.State != domain.DeliveryStateUncertain {
			t.Fatalf("expected stalled Steer to unblock as Uncertain, got %+v", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("stalled Steer hung after Close")
	}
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

func TestImageAttachmentsUseVerifiedDataURLAndRejectInvalid(t *testing.T) {
	dir := t.TempDir()
	outsideDir := t.TempDir()
	logPath := filepath.Join(dir, "att.log")

	uploadsDir := filepath.Join(dir, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o700); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	validPNG := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 'I', 'H', 'D', 'R',
	}
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	symlinkFile := filepath.Join(uploadsDir, "escape.txt")
	if err := os.Symlink(outsideFile, symlinkFile); err != nil {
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

	badAttachments := []domain.AttachmentRef{
		// Image without verified bytes in Data.
		{RelativePath: "uploads/ok.png", MimeType: "image/png"},
		// Image with non-image text bytes in Data.
		{RelativePath: "uploads/fake.png", MimeType: "image/png", Data: []byte("plain text pretending to be png")},
		// Image with path traversal even when bytes are valid PNG.
		{RelativePath: "../secret.png", MimeType: "image/png", Data: validPNG},
		// Non-image invalid paths & symlink escape.
		{RelativePath: "/etc/passwd", MimeType: "text/plain"},
		{RelativePath: "../secret.txt", MimeType: "text/plain"},
		{RelativePath: "uploads/../secret.txt", MimeType: "text/plain"},
		{RelativePath: "other/ok.txt", MimeType: "text/plain"},
		{RelativePath: "uploads/does-not-exist.txt", MimeType: "text/plain"},
		{RelativePath: "uploads/escape.txt", MimeType: "text/plain"},
	}

	for _, badAtt := range badAttachments {
		out := sess.SendInput(context.Background(), domain.TurnInput{
			TurnID:      "t-bad",
			Text:        "check attachment",
			Attachments: []domain.AttachmentRef{badAtt},
		}, domain.DeliveryGuard{})
		if out.State != domain.DeliveryStateNotSent {
			t.Fatalf("att %+v: expected DeliveryStateNotSent, got %+v", badAtt, out)
		}
		if !errors.Is(out.Err, domain.ErrForbidden) {
			t.Fatalf("att %+v: expected ErrForbidden, got %v", badAtt, out.Err)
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

	// Valid image/png with verified bytes in Data succeeds and emits type="image" data URL (NO localImage).
	okOut := sess.SendInput(context.Background(), domain.TurnInput{
		TurnID: "t-ok",
		Text:   "check valid image",
		Attachments: []domain.AttachmentRef{
			{RelativePath: "uploads/ok.png", MimeType: "image/png", Data: validPNG},
		},
	}, domain.DeliveryGuard{})
	if okOut.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected valid image attachment Delivered, got %+v", okOut)
	}

	// Steer must also enforce verified image byte validation before writing to stdin.
	steerBad := sess.Steer(context.Background(), domain.TurnInput{
		TurnID: "t-steer-bad",
		Text:   "steer with unverified image",
		Attachments: []domain.AttachmentRef{
			{RelativePath: "uploads/ok.png", MimeType: "image/png", Data: []byte("not an image")},
		},
	}, domain.DeliveryGuard{})
	if steerBad.State != domain.DeliveryStateNotSent || !errors.Is(steerBad.Err, domain.ErrForbidden) {
		t.Fatalf("expected Steer to reject invalid image attachment with NotSent+ErrForbidden, got %+v", steerBad)
	}

	wantURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(validPNG)
	waitUntil(t, 2*time.Second, func() bool {
		raw, _ := os.ReadFile(logPath)
		s := string(raw)
		return strings.Contains(s, `"type":"image"`) &&
			strings.Contains(s, `"url":"`+wantURL+`"`) &&
			!strings.Contains(s, `"localImage"`)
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

func TestMissingNativeThreadRequiresStoreAuthorization(t *testing.T) {
	driver := fakeDriver("missing_native_thread", nil)
	spec := domain.LaunchSpec{
		SessionID: "s-no-rollout", LaunchAttemptID: 1, WorkspaceDir: t.TempDir(), NativeSessionID: "missing-native-id",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if sess, err := driver.Start(ctx, spec, nil, nil); sess != nil || !errors.Is(err, domain.ErrNativeSessionNotFound) || !strings.Contains(err.Error(), "no rollout found") {
		t.Fatalf("resume without history evidence: session=%v err=%v", sess, err)
	}

	spec.AllowMissingNativeSession = true
	sess, err := driver.Start(ctx, spec, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close(ctx) }()
	if got := sess.NativeSessionID(); got != "thread-fake-1" {
		t.Fatalf("replacement native ID = %q", got)
	}
}

func TestLateStartAckAndNotificationsDoNotRetargetSteer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	dir := t.TempDir()
	logFile := filepath.Join(dir, "stdin.log")
	driver := fakeDriver("complete_before_start_ack", map[string]string{"ZAVOD_CODEX_LOG_FILE": logFile})
	sink := newRecordingSink()
	sess, err := driver.Start(ctx, domain.LaunchSpec{SessionID: "s-turn-gen", LaunchAttemptID: 1, WorkspaceDir: dir}, nil, sink)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close(ctx) }()

	oldAck := make(chan domain.DeliveryOutcome, 1)
	go func() {
		oldAck <- sess.SendInput(ctx, domain.TurnInput{TurnID: "local-old", Text: "first"}, domain.DeliveryGuard{})
	}()
	waitUntil(t, time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		for _, event := range sink.events {
			if event.TurnID == "local-old" && strings.Contains(string(event.PayloadJSON), `"status":"completed"`) {
				return true
			}
		}
		return false
	})

	if out := sess.SendInput(ctx, domain.TurnInput{TurnID: "local-new", Text: "second"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("second send: %+v", out)
	}
	if out := <-oldAck; out.State != domain.DeliveryStateDelivered {
		t.Fatalf("delayed first acknowledgement: %+v", out)
	}
	if out := sess.Steer(ctx, domain.TurnInput{TurnID: "local-new", Text: "steer"}, domain.DeliveryGuard{DeliveryAttemptID: "steer-attempt"}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("steer: %+v", out)
	}
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, frame := range strings.Split(string(raw), "\n") {
		if strings.Contains(frame, `"method":"turn/steer"`) {
			if !strings.Contains(frame, `"expectedTurnId":"turn-new"`) || !strings.Contains(frame, `"clientUserMessageId":"steer-attempt"`) {
				t.Fatalf("steer misrouted: %s", frame)
			}
			return
		}
	}
	t.Fatal("no turn/steer was written")
}

func TestSteerRequiresMatchingNativeAcknowledgement(t *testing.T) {
	for _, scenario := range []string{"mismatched_steer_ack", "empty_steer_ack"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			dir := t.TempDir()
			logFile := filepath.Join(dir, "stdin.log")
			driver := fakeDriver(scenario, map[string]string{"ZAVOD_CODEX_LOG_FILE": logFile})
			sess, err := driver.Start(ctx, domain.LaunchSpec{SessionID: "s-steer", LaunchAttemptID: 1, WorkspaceDir: dir}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sess.Close(ctx) }()
			if out := sess.SendInput(ctx, domain.TurnInput{TurnID: "local", Text: "start"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
				t.Fatalf("start: %+v", out)
			}
			if out := sess.Steer(ctx, domain.TurnInput{TurnID: "local", Text: "steer"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateUncertain || out.ErrorCode != "invalid_response" {
				t.Fatalf("steer acknowledgement = %+v", out)
			}
			raw, err := os.ReadFile(logFile)
			if err != nil || !strings.Contains(string(raw), `"method":"turn/steer"`) {
				t.Fatalf("steer never reached stdin: %q, %v", raw, err)
			}
		})
	}
}
