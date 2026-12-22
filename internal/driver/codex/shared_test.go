package codex_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
)

func TestHelperSharedServer(t *testing.T) {
	if os.Getenv("ZAVOD_SHARED_HELPER") != "1" {
		return
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 1<<20)
	out := json.NewEncoder(os.Stdout)
	emit := func(v any) {
		if err := out.Encode(v); err != nil {
			os.Exit(3)
		}
	}
	starts := 0
	for in.Scan() {
		var req fakeReq
		if !utf8.Valid(in.Bytes()) {
			os.Exit(10)
		}
		if err := json.Unmarshal(in.Bytes(), &req); err != nil {
			continue
		}
		var p struct {
			ThreadID string                     `json:"threadId"`
			TurnID   string                     `json:"turnId"`
			Cwd      string                     `json:"cwd"`
			Config   map[string]json.RawMessage `json:"config"`
			Input    []struct {
				Text string `json:"text"`
			} `json:"input"`
		}
		_ = json.Unmarshal(req.Params, &p)
		reply := func(v any) { emit(map[string]any{"id": req.ID, "result": v}) }
		id := p.ThreadID
		switch req.Method {
		case "initialize":
			reply(map[string]any{})
		case "thread/start", "thread/resume":
			starts++
			// Dedicated fallback threads also carry MCP config, but no unload delay.
			if delay, ok := p.Config["thread_unload_delay_secs"]; ok && string(delay) != "0" {
				os.Exit(4)
			}
			if dir := os.Getenv("CODEX_TEST_OPEN_DIR"); dir != "" {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", starts)), req.Params, 0600); err != nil {
					os.Exit(7)
				}
			}
			if id == "" {
				id = fmt.Sprintf("thread-%d", starts)
			}
			emit(map[string]any{"method": "thread/started", "params": map[string]any{"thread": map[string]any{"id": id}}})
			if id == "delayed" {
				if err := os.WriteFile(filepath.Join(p.Cwd, "requested"), nil, 0600); err != nil {
					os.Exit(5)
				}
				for {
					if _, err := os.Stat(filepath.Join(p.Cwd, "reply")); err == nil {
						break
					}
					time.Sleep(time.Millisecond)
				}
			}
			if id == "invalid-model" {
				reply(map[string]any{"thread": map[string]any{"id": id}, "model": 123})
				continue
			}
			reply(map[string]any{"thread": map[string]any{"id": id}})
		case "turn/start":
			input := p.Input[0].Text
			if input == "ask" {
				writeFakeTurnNotification(emit, "turn/started", id, "turn-"+id, "inProgress")
				emit(map[string]any{"id": "q-" + id, "method": "item/tool/requestUserInput", "params": map[string]any{
					"threadId": id, "turnId": "turn-" + id, "itemId": "q", "questions": []any{map[string]string{"id": "q", "question": "Describe the task"}},
				}})
				writeFakeTurnStartResult(emit, req.ID, "turn-"+id)
				continue
			}
			if input == "duplicate" {
				emit(map[string]any{"id": "dialog-thread-1", "method": "item/commandExecution/requestApproval", "params": map[string]any{"threadId": id, "turnId": "turn-" + id, "itemId": "cmd", "command": "echo duplicate"}})
				continue
			}
			if input == "crash" {
				os.Exit(13)
			}
			writeFakeTurnNotification(emit, "turn/started", id, "turn-"+id, "inProgress")
			emit(map[string]any{"method": "thread/started", "params": map[string]any{"thread": map[string]any{"id": "child-" + id, "parentThreadId": id}}})
			writeFakeTurnNotification(emit, "turn/started", "child-"+id, "child-turn-"+id, "inProgress")
			emit(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": "child-" + id, "turnId": "child-turn-" + id, "itemId": "msg", "delta": "child-" + input}})
			emit(map[string]any{"id": "dialog-" + id, "method": "item/commandExecution/requestApproval", "params": map[string]any{"threadId": id, "turnId": "turn-" + id, "itemId": "cmd", "command": "echo " + id}})
			emit(map[string]any{"method": "thread/tokenUsage/updated", "params": map[string]any{"threadId": id, "turnId": "turn-" + id, "tokenUsage": map[string]any{"last": map[string]int{"inputTokens": len(input)}}}})
			if input != "stalled" {
				writeFakeTurnStartResult(emit, req.ID, "turn-"+id)
			}
		case "turn/interrupt":
			reply(map[string]any{})
			writeFakeTurnNotification(emit, "turn/completed", id, p.TurnID, "interrupted")
		case "turn/steer":
			reply(map[string]any{"turnId": "turn-" + id})
		case "thread/unsubscribe":
			if id == "invalid-model" {
				if err := os.WriteFile(filepath.Join(os.Getenv("CODEX_HOME"), "unloaded"), nil, 0600); err != nil {
					os.Exit(6)
				}
			}
			if id == "unsupported" {
				emit(map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "unsupported"}})
				continue
			}
			reply(map[string]any{"status": "unsubscribed"})
			if id == "child-thread-1" {
				time.Sleep(80 * time.Millisecond)
			}
			emit(map[string]any{"method": "thread/closed", "params": map[string]any{"threadId": id}})
			emit(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": id, "turnId": "turn-" + id, "itemId": "msg", "delta": "late"}})
		}
	}
	os.Exit(0)
}

func sharingDriver(t *testing.T) *codex.Driver {
	t.Helper()
	return codex.New(codex.Config{
		BinaryPath: os.Args[0], BaseArgs: []string{"-test.run=^TestHelperSharedServer$"},
		ExtraEnv:       map[string]string{"ZAVOD_SHARED_HELPER": "1", "CODEX_HOME": t.TempDir()},
		ShareAppServer: true, CloseGrace: 100 * time.Millisecond, InitTimeout: 4 * time.Second,
	})
}

func sharedSpec(t *testing.T, project string, id int) domain.LaunchSpec {
	t.Helper()
	return domain.LaunchSpec{
		SessionID: fmt.Sprint(id), LaunchAttemptID: int64(id), WorkspaceDir: t.TempDir(),
		PermissionMode: "on-request", Projects: []domain.ProjectRef{{CanonicalPath: project}},
	}
}

func startShared(t *testing.T, d *codex.Driver, spec domain.LaunchSpec, sink *recordingSink) domain.DriverSession {
	t.Helper()
	var lease domain.RuntimeLease
	s, err := d.Start(t.Context(), spec, func(l domain.RuntimeLease) error { lease = l; return nil }, sink)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		_ = s.Close(ctx)
	})
	if lease.PID != s.PID() || lease.SessionID != spec.SessionID || lease.LaunchAttemptID != spec.LaunchAttemptID || lease.ProcessIdentity == "" {
		t.Fatalf("lease: %+v", lease)
	}
	return s
}

func TestSharedServerKeepsMCPPerThread(t *testing.T) {
	dir, project := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_TEST_OPEN_DIR", dir)
	d := sharingDriver(t)
	first, second := sharedSpec(t, project, 1), sharedSpec(t, project, 2)
	second.NativeSessionID = "existing"
	a := startShared(t, d, first, newRecordingSink())
	b := startShared(t, d, second, newRecordingSink())
	if a.PID() != b.PID() || a.NativeSessionID() == b.NativeSessionID() {
		t.Fatal("expected distinct threads on one process")
	}
	for i, spec := range []domain.LaunchSpec{first, second} {
		raw, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%d.json", i+1)))
		if err != nil {
			t.Fatal(err)
		}
		checkSessionConfig(t, raw, project, spec.WorkspaceDir, true)
	}
}

func TestSharedServerIsolationAndResume(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	d, project := sharingDriver(t), t.TempDir()
	a, b := newRecordingSink(), newRecordingSink()
	first := startShared(t, d, sharedSpec(t, project, 1), a)
	second := startShared(t, d, sharedSpec(t, project, 2), b)
	if first.PID() != second.PID() || first.NativeSessionID() == second.NativeSessionID() {
		t.Fatal("expected distinct threads on one process")
	}
	var wg sync.WaitGroup
	for i, s := range []domain.DriverSession{first, second} {
		wg.Go(func() {
			input := domain.TurnInput{TurnID: fmt.Sprintf("local-%d", i), Text: fmt.Sprintf("input-%d", i)}
			if out := s.SendInput(ctx, input, domain.DeliveryGuard{}); out.Err != nil {
				t.Error(out.Err)
			}
		})
	}
	wg.Wait()
	for i, sink := range []*recordingSink{a, b} {
		sink.mu.Lock()
		if len(sink.dialogs) != 1 || sink.dialogs[0].SessionID != fmt.Sprint(i+1) || len(sink.streams) != 2 || sink.streams[1].ID != fmt.Sprintf("child-thread-%d", i+1) {
			t.Errorf("cross-thread events: %+v %+v", sink.dialogs, sink.streams)
		}
		sink.mu.Unlock()
	}
	a.mu.Lock()
	dialogID := a.dialogs[0].RequestID
	a.mu.Unlock()
	if err := first.StopTurn(ctx); err != nil {
		t.Fatal(err)
	}
	short, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	if err := first.Close(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unconfirmed child unload: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.exitCalled })
	if out := second.Steer(ctx, domain.TurnInput{Text: "continue"}, domain.DeliveryGuard{}); out.Err != nil {
		t.Fatal(out.Err)
	}
	b.mu.Lock()
	if b.exitCalled || len(b.dialogs) != 1 || len(b.canceledDialogs) != 0 {
		t.Error("sibling stopped")
	}
	b.mu.Unlock()
	resume := sharedSpec(t, project, 3)
	resume.NativeSessionID = first.NativeSessionID()
	reopened := startShared(t, d, resume, newRecordingSink())
	if reopened.PID() != second.PID() || reopened.NativeSessionID() != first.NativeSessionID() {
		t.Fatal("wrong resumed attachment")
	}
	if _, err := d.Start(ctx, resume, nil, newRecordingSink()); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate thread: %v", err)
	}
	if out := first.RespondDialog(ctx, dialogID, []byte(`{"decision":"accept"}`), domain.DeliveryGuard{}); out.State != domain.DeliveryStateNotSent {
		t.Fatalf("closed session wrote a response on a reused connection: %+v", out)
	}
	if err := second.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestSharedServerCompatibilityAndLoss(t *testing.T) {
	d, project := sharingDriver(t), t.TempDir()
	a, b := newRecordingSink(), newRecordingSink()
	first := startShared(t, d, sharedSpec(t, project, 1), a)
	rejected := errors.New("lease rejected")
	if _, err := d.Start(t.Context(), sharedSpec(t, project, 2), func(domain.RuntimeLease) error { return rejected }, newRecordingSink()); !errors.Is(err, rejected) {
		t.Fatal(err)
	}
	second := startShared(t, d, sharedSpec(t, project, 3), b)
	if second.PID() != first.PID() {
		t.Fatal("lost existing process")
	}
	other := sharedSpec(t, project, 4)
	other.PermissionMode = "untrusted"
	if startShared(t, d, other, newRecordingSink()).PID() == first.PID() {
		t.Fatal("shared different policies")
	}
	if startShared(t, d, sharedSpec(t, t.TempDir(), 5), newRecordingSink()).PID() == first.PID() {
		t.Fatal("shared across projects")
	}
	if err := os.Mkdir(filepath.Join(project, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".codex", "config.toml"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if startShared(t, d, sharedSpec(t, project, 6), newRecordingSink()).PID() == first.PID() {
		t.Fatal("shared changed configuration")
	}
	if out := first.SendInput(t.Context(), domain.TurnInput{TurnID: "run", Text: "crash"}, domain.DeliveryGuard{}); out.Err == nil {
		t.Fatal("missing process failure")
	}
	for _, sink := range []*recordingSink{a, b} {
		waitUntil(t, 3*time.Second, func() bool { sink.mu.Lock(); defer sink.mu.Unlock(); return sink.exitCalled && sink.exitErr != nil })
	}
}

func TestSharedServerLateOpenAndInterruptedCall(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	d, project := sharingDriver(t), t.TempDir()
	first := startShared(t, d, sharedSpec(t, project, 1), newRecordingSink())
	spec := sharedSpec(t, project, 2)
	spec.NativeSessionID = "delayed"
	openCtx, stop := context.WithCancel(ctx)
	defer stop()
	result := make(chan error, 1)
	go func() {
		_, err := d.Start(openCtx, spec, nil, newRecordingSink())
		result <- err
	}()
	waitUntil(t, 2*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(project, "requested"))
		return err == nil
	})
	stop()
	if _, err := d.Start(ctx, spec, nil, newRecordingSink()); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("concurrent resume: %v", err)
	}
	if err := os.WriteFile(filepath.Join(project, "reply"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, context.Canceled) || errors.Is(err, domain.ErrCloseFailed) {
		t.Fatalf("late resume: %v", err)
	}
	sink := newRecordingSink()
	second := startShared(t, d, spec, sink)
	if first.PID() != second.PID() {
		t.Fatal("unrelated session lost when opening was canceled")
	}
	go func() {
		result <- second.SendInput(ctx, domain.TurnInput{TurnID: "stalled", Text: "stalled"}, domain.DeliveryGuard{}).Err
	}()
	waitUntil(t, 2*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return len(sink.dialogs) == 1
	})
	if err := second.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err == nil || ctx.Err() != nil {
		t.Fatalf("pending call not interrupted: %v", err)
	}
	if out := first.SendInput(ctx, domain.TurnInput{TurnID: "alive", Text: "alive"}, domain.DeliveryGuard{}); out.Err != nil {
		t.Fatal(out.Err)
	}
}

func TestSharedServerRejectsAmbiguousDialog(t *testing.T) {
	d, project := sharingDriver(t), t.TempDir()
	a := newRecordingSink()
	first := startShared(t, d, sharedSpec(t, project, 1), a)
	second := startShared(t, d, sharedSpec(t, project, 2), newRecordingSink())
	if out := first.SendInput(t.Context(), domain.TurnInput{TurnID: "first", Text: "first"}, domain.DeliveryGuard{}); out.Err != nil {
		t.Fatal(out.Err)
	}
	_ = second.SendInput(t.Context(), domain.TurnInput{TurnID: "second", Text: "duplicate"}, domain.DeliveryGuard{})
	waitUntil(t, 3*time.Second, func() bool { a.mu.Lock(); defer a.mu.Unlock(); return len(a.canceledDialogs) == 1 })
}

func TestSharedServerAbortsPartialFrame(t *testing.T) {
	d, project := sharingDriver(t), t.TempDir()
	first := startShared(t, d, sharedSpec(t, project, 1), newRecordingSink())
	second := startShared(t, d, sharedSpec(t, project, 2), newRecordingSink())
	if out := second.SendInput(t.Context(), domain.TurnInput{TurnID: "active", Text: "active"}, domain.DeliveryGuard{}); out.Err != nil {
		t.Fatal(out.Err)
	}
	started := false
	out := first.SendInput(t.Context(), domain.TurnInput{TurnID: "revoked", Text: strings.Repeat("界", 30000)}, domain.DeliveryGuard{
		OnWriteStart: func() { started = true }, WithWriteAttempt: func(write func()) error {
			if started {
				return domain.ErrLaunchSuperseded
			}
			write()
			return nil
		},
	})
	if !started || out.Err == nil {
		t.Fatalf("expected partial revoke: %+v", out)
	}
	if err := first.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if out := second.Steer(t.Context(), domain.TurnInput{Text: "continue"}, domain.DeliveryGuard{}); out.Err != nil {
		t.Fatal(out.Err)
	}
}

func TestSharedServerRetainsOwnershipUntilUnload(t *testing.T) {
	project, home := t.TempDir(), t.TempDir()
	d := codex.New(codex.Config{BinaryPath: os.Args[0], BaseArgs: []string{"-test.run=^TestHelperSharedServer$"}, ExtraEnv: map[string]string{"ZAVOD_SHARED_HELPER": "1", "CODEX_HOME": home}, ShareAppServer: true})
	first := startShared(t, d, sharedSpec(t, project, 1), newRecordingSink())
	bad := sharedSpec(t, project, 2)
	bad.NativeSessionID = "invalid-model"
	if _, err := d.Start(t.Context(), bad, nil, newRecordingSink()); err == nil {
		t.Fatal("accepted malformed model")
	}
	if _, err := os.Stat(filepath.Join(home, "unloaded")); err != nil {
		t.Fatal("malformed response orphaned thread", err)
	}
	bad.NativeSessionID = "unsupported"
	s := startShared(t, d, bad, newRecordingSink())
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := s.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unconfirmed close: %v", err)
	}
	if _, err := d.Start(t.Context(), bad, nil, newRecordingSink()); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("lost reservation: %v", err)
	}
	other := startShared(t, d, sharedSpec(t, project, 3), newRecordingSink())
	if first.PID() == other.PID() {
		t.Fatal("reused server with unconfirmed unload")
	}
	if err := first.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestSharedServerCanceledInputCanRetryWithoutClose(t *testing.T) {
	d, project := sharingDriver(t), t.TempDir()
	sink := newRecordingSink()
	a := startShared(t, d, sharedSpec(t, project, 1), sink)
	b := startShared(t, d, sharedSpec(t, project, 2), newRecordingSink())
	large := strings.Repeat("a", 90*1024)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := a.SendInput(ctx, domain.TurnInput{TurnID: "canceled", Text: large}, domain.DeliveryGuard{OnWriteStart: cancel})
	if !errors.Is(out.Err, context.Canceled) || out.State != domain.DeliveryStateNotSent {
		t.Errorf("canceled start: %+v", out)
	}
	if out = a.SendInput(t.Context(), domain.TurnInput{TurnID: "next", Text: "ask"}, domain.DeliveryGuard{}); out.Err != nil {
		t.Fatalf("retry blocked: %+v", out)
	}
	sink.mu.Lock()
	if len(sink.dialogs) != 1 {
		sink.mu.Unlock()
		t.Fatal("no question received")
	}
	id := sink.dialogs[0].RequestID
	sink.mu.Unlock()
	answer := []byte(`{"answers":{"q":{"answers":["` + large + `"]}}}`)
	ctx, cancelAnswer := context.WithCancel(t.Context())
	defer cancelAnswer()
	out = a.RespondDialog(ctx, id, answer, domain.DeliveryGuard{OnWriteStart: cancelAnswer})
	if !errors.Is(out.Err, context.Canceled) || out.State != domain.DeliveryStateNotSent {
		t.Fatalf("canceled dialog: %+v", out)
	}
	waitUntil(t, 3*time.Second, func() bool { sink.mu.Lock(); defer sink.mu.Unlock(); return sink.exitCalled })
	if out = b.SendInput(t.Context(), domain.TurnInput{Text: "alive", TurnID: "sibling"}, domain.DeliveryGuard{}); out.Err != nil {
		t.Fatal(out.Err)
	}
}

func TestSetShareAppServerRuntimeToggle(t *testing.T) {
	d, project := sharingDriver(t), t.TempDir()

	// 1. Starts enabled: two compatible sessions share one PID.
	a := startShared(t, d, sharedSpec(t, project, 1), newRecordingSink())
	b := startShared(t, d, sharedSpec(t, project, 2), newRecordingSink())
	if a.PID() != b.PID() {
		t.Fatalf("expected shared PIDs when enabled, got %d vs %d", a.PID(), b.PID())
	}

	// 2. Disable sharing: pooled servers are forgotten so new session gets a fresh dedicated PID,
	// while existing shared sessions stay alive and functional.
	d.SetShareAppServer(false)
	isolated := startShared(t, d, sharedSpec(t, project, 3), newRecordingSink())
	if isolated.PID() == a.PID() {
		t.Fatalf("expected isolated PID after SetShareAppServer(false), still got shared PID %d", isolated.PID())
	}
	if out := a.SendInput(t.Context(), domain.TurnInput{TurnID: "drain-a", Text: "still alive"}, domain.DeliveryGuard{}); out.Err != nil {
		t.Fatalf("existing shared session failed while draining: %+v", out)
	}
	if err := a.Close(t.Context()); err != nil {
		t.Fatalf("close shared a: %v", err)
	}
	if err := b.Close(t.Context()); err != nil {
		t.Fatalf("close shared b: %v", err)
	}
	if err := isolated.Close(t.Context()); err != nil {
		t.Fatalf("close isolated: %v", err)
	}

	// 3. Re-enable sharing: subsequent compatible sessions share a new app-server again.
	d.SetShareAppServer(true)
	c1 := startShared(t, d, sharedSpec(t, project, 4), newRecordingSink())
	c2 := startShared(t, d, sharedSpec(t, project, 5), newRecordingSink())
	if c1.PID() != c2.PID() {
		t.Fatalf("expected shared PIDs after re-enabling, got %d vs %d", c1.PID(), c2.PID())
	}
}
