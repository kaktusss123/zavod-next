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

func TestStopTurnBeforeTurnIDDoesNotBlockAndInterruptsImmediately(t *testing.T) {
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

	// Call StopTurn BEFORE turnId arrives: must NOT block on SendInput!
	stopStart := time.Now()
	if err := sess.StopTurn(context.Background()); err != nil {
		t.Fatalf("StopTurn failed: %v", err)
	}
	if elapsed := time.Since(stopStart); elapsed > 100*time.Millisecond {
		t.Fatalf("StopTurn blocked for %v while waiting for turnId", elapsed)
	}

	// Release fake-CLI so it emits turn/started + turn/start response with turn-delayed-1.
	if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
		t.Fatalf("write release file: %v", err)
	}

	select {
	case out := <-sendDone:
		if out.State != domain.DeliveryStateDelivered {
			t.Fatalf("expected SendInput Delivered, got %+v", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for SendInput completion")
	}

	// Verify turn/interrupt with turn-delayed-1 was immediately sent to fake-CLI.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ := os.ReadFile(logPath)
		if strings.Contains(string(raw), `"method":"turn/interrupt"`) &&
			strings.Contains(string(raw), `"turnId":"turn-delayed-1"`) {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	raw, _ := os.ReadFile(logPath)
	t.Fatalf("expected turn/interrupt for turn-delayed-1 immediately after turnId arrival; log:\n%s", string(raw))
}

func TestStopTurnEscalatesWhenTurnIDNeverArrives(t *testing.T) {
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

	if err := sess.StopTurn(context.Background()); err != nil {
		t.Fatalf("StopTurn failed: %v", err)
	}

	// Escalation timeout is 250ms in fakeDriver; process must be closed and SendInput unblocked.
	select {
	case out := <-sendDone:
		if out.State != domain.DeliveryStateUncertain {
			t.Fatalf("expected Uncertain after escalation kill, got %+v", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("escalation did not terminate wedged process in time")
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

	// Answer the open dialog request 901 (numeric JSON-RPC id).
	ansOut := sess.RespondDialog(context.Background(), "901", []byte(`{"approved":true}`), domain.DeliveryGuard{})
	if ansOut.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected RespondDialog Delivered, got %+v", ansOut)
	}

	// Verify canceled dialog was recorded via serverRequest/resolved.
	waitUntil(t, 2*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return len(sink.canceledDialogs) > 0 && sink.canceledDialogs[0] == "dlg-cancel-1"
	})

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
