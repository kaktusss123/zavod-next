package transport_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

// TestHelperTransportProcess acts as a deterministic fake CLI subprocess for transport tests.
func TestHelperTransportProcess(t *testing.T) {
	mode := os.Getenv("ZAVOD_TEST_HELPER_MODE")
	if mode == "" {
		return
	}

	switch mode {
	case "record_stdin":
		outPath := os.Getenv("ZAVOD_TEST_STDIN_LOG")
		f, err := os.Create(outPath)
		if err != nil {
			os.Exit(2)
		}
		_, _ = os.Stdout.WriteString(`{"method":"helper/ready"}` + "\n")
		_, _ = io.Copy(f, os.Stdin)
		_ = f.Close()
		os.Exit(0)

	case "sleep_ignore_sigterm":
		// Ignore SIGTERM and never read stdin so only SIGKILL/Pdeathsig terminates this process.
		signal.Ignore(syscall.SIGTERM)
		_, _ = os.Stdout.WriteString(`{"method":"helper/ready"}` + "\n")
		time.Sleep(60 * time.Second)
		os.Exit(0)

	case "echo_rpc":
		runEchoRPCHelper()
		os.Exit(0)

	case "oversized_stdout":
		// Emit a >4 MiB line followed by a valid JSON-RPC response to prove recovery without OOM.
		big := bytes.Repeat([]byte("a"), transport.DefaultMaxFrameBytes+1024)
		big = append(big, '\n')
		_, _ = os.Stdout.Write(big)
		runEchoRPCHelper()
		os.Exit(0)

	case "owner_sigkill_race":
		// Simulates a zavod owner process that spawns a child via JsonRpcStdioTransport
		// and stalls inside onSpawned BEFORE recording the runtime lease.
		childBin := os.Args[0]
		pidFile := os.Getenv("ZAVOD_TEST_CHILD_PID_FILE")
		_, _ = transport.Start(context.Background(), transport.Config{
			Binary: childBin,
			Args:   []string{"-test.run=^TestHelperTransportProcess$"},
			ExtraEnv: map[string]string{
				"ZAVOD_TEST_HELPER_MODE": "sleep_ignore_sigterm",
			},
			OnSpawned: func(lease domain.RuntimeLease) error {
				_ = os.WriteFile(pidFile, []byte(strconv.Itoa(lease.PID)), 0o600)
				// Block indefinitely simulating a stall between cmd.Start() and DB lease write.
				select {}
			},
		})
		os.Exit(0)
	}
}

func runEchoRPCHelper() {
	reader := bufio.NewReaderSize(os.Stdin, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(line, &req) == nil && len(req.ID) > 0 {
				resp, _ := json.Marshal(map[string]any{
					"id":     req.ID,
					"result": map[string]any{"echoMethod": req.Method},
				})
				_, _ = os.Stdout.Write(append(resp, '\n'))
			}
		}
		if err != nil {
			return
		}
	}
}

func helperConfig(mode string, extraEnv map[string]string) transport.Config {
	env := map[string]string{
		"ZAVOD_TEST_HELPER_MODE": mode,
	}
	for k, v := range extraEnv {
		env[k] = v
	}
	return transport.Config{
		Binary:   os.Args[0],
		Args:     []string{"-test.run=^TestHelperTransportProcess$"},
		ExtraEnv: env,
	}
}

func TestScrubEnvRemovesSecretsAndKeepsAllowed(t *testing.T) {
	base := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/home/dev",
		"LANG=en_US.UTF-8",
		"LC_ALL=C",
		"CODEX_HOME=/home/dev/.codex",
		"OPENAI_API_KEY=sk-test",
		"AWS_SECRET_ACCESS_KEY=super-secret",
		"GITHUB_TOKEN=ghp_secret",
		"ZAVOD_PEER_TOKEN=peer-secret",
		"CUSTOM_PASSWORD=hunter2",
		"RANDOM_UNLISTED=drop-me",
	}

	got := transport.ScrubEnv(base, []string{"CODEX_", "OPENAI_"}, map[string]string{
		"EXTRA_FLAG": "1",
		"HOME":       "/override/home",
	})

	envMap := make(map[string]string, len(got))
	for _, entry := range got {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			t.Fatalf("malformed env entry %q", entry)
		}
		envMap[k] = v
	}

	if envMap["PATH"] != "/usr/bin:/bin" {
		t.Fatalf("expected PATH preserved, got %q", envMap["PATH"])
	}
	if envMap["HOME"] != "/override/home" {
		t.Fatalf("expected extra HOME override, got %q", envMap["HOME"])
	}
	if envMap["CODEX_HOME"] != "/home/dev/.codex" {
		t.Fatalf("expected allowed prefix CODEX_HOME preserved, got %q", envMap["CODEX_HOME"])
	}
	if envMap["OPENAI_API_KEY"] != "sk-test" {
		t.Fatalf("expected allowed prefix OPENAI_API_KEY preserved, got %q", envMap["OPENAI_API_KEY"])
	}
	if envMap["EXTRA_FLAG"] != "1" {
		t.Fatalf("expected EXTRA_FLAG set, got %q", envMap["EXTRA_FLAG"])
	}

	for _, forbidden := range []string{
		"AWS_SECRET_ACCESS_KEY",
		"GITHUB_TOKEN",
		"ZAVOD_PEER_TOKEN",
		"CUSTOM_PASSWORD",
		"RANDOM_UNLISTED",
	} {
		if _, exists := envMap[forbidden]; exists {
			t.Fatalf("expected secret/unlisted env %q to be scrubbed", forbidden)
		}
	}
}

func TestBeforeWriteErrorWritesZeroBytes(t *testing.T) {
	dir := t.TempDir()
	stdinLog := filepath.Join(dir, "stdin.log")
	readyCh := make(chan struct{}, 1)

	cfg := helperConfig("record_stdin", map[string]string{
		"ZAVOD_TEST_STDIN_LOG": stdinLog,
	})
	cfg.OnNotification = func(method string, _ json.RawMessage) {
		if method == "helper/ready" {
			select {
			case readyCh <- struct{}{}:
			default:
			}
		}
	}
	tr, err := transport.Start(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	select {
	case <-readyCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for record_stdin helper readiness")
	}

	written, err := tr.WriteFrame(context.Background(), []byte(`{"jsonrpc":"2.0","method":"ping"}`), func() error {
		return domain.ErrQueuePaused
	})
	if written {
		t.Fatalf("expected written=false when BeforeWrite fails")
	}
	if !errors.Is(err, domain.ErrQueuePaused) {
		t.Fatalf("expected ErrQueuePaused, got %v", err)
	}

	closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := tr.Close(closeCtx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	raw, err := os.ReadFile(stdinLog)
	if err != nil {
		t.Fatalf("read stdin log: %v", err)
	}
	if len(raw) != 0 {
		t.Fatalf("expected 0 bytes written to stdin, got %d bytes: %q", len(raw), string(raw))
	}
}

func TestOnSpawnedErrorKillsProcessBeforeAnyStdinWrite(t *testing.T) {
	dir := t.TempDir()
	stdinLog := filepath.Join(dir, "stdin.log")

	var spawnedPID int
	cfg := helperConfig("record_stdin", map[string]string{
		"ZAVOD_TEST_STDIN_LOG": stdinLog,
	})
	cfg.SessionID = "sess-1"
	cfg.LaunchAttemptID = 42
	cfg.OnSpawned = func(lease domain.RuntimeLease) error {
		spawnedPID = lease.PID
		if lease.SessionID != "sess-1" || lease.LaunchAttemptID != 42 {
			t.Errorf("unexpected lease metadata: %+v", lease)
		}
		if lease.PID <= 0 || lease.PGID <= 0 {
			t.Errorf("expected positive PID/PGID, got %+v", lease)
		}
		return domain.ErrLaunchSuperseded
	}

	tr, err := transport.Start(context.Background(), cfg)
	if tr != nil {
		t.Fatalf("expected nil transport when onSpawned fails")
	}
	if !errors.Is(err, domain.ErrLaunchSuperseded) {
		t.Fatalf("expected ErrLaunchSuperseded, got %v", err)
	}
	if spawnedPID <= 0 {
		t.Fatalf("expected onSpawned to receive valid PID")
	}

	// Process must already be reaped and dead.
	if err := syscall.Kill(spawnedPID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("expected spawned PID %d to be dead (ESRCH), got %v", spawnedPID, err)
	}

	if raw, readErr := os.ReadFile(stdinLog); readErr == nil && len(raw) != 0 {
		t.Fatalf("expected 0 bytes written to stdin before onSpawned abort, got %d", len(raw))
	}
}

func TestOwnerSIGKILLBetweenSpawnAndLeaseKillsChild(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Pdeathsig kernel guarantee test runs on Linux")
	}

	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")

	ownerCmd := exec.Command(os.Args[0], "-test.run=^TestHelperTransportProcess$")
	ownerCmd.Env = append(os.Environ(),
		"ZAVOD_TEST_HELPER_MODE=owner_sigkill_race",
		"ZAVOD_TEST_CHILD_PID_FILE="+pidFile,
	)
	if err := ownerCmd.Start(); err != nil {
		t.Fatalf("start owner helper: %v", err)
	}
	defer func() {
		_ = ownerCmd.Process.Kill()
		_ = ownerCmd.Wait()
	}()

	// Wait until the owner spawned the child and stalled inside onSpawned (before recording lease).
	var childPID int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(pidFile)
		if err == nil && len(bytes.TrimSpace(data)) > 0 {
			parsed, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
			if parseErr == nil && parsed > 0 {
				childPID = parsed
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if childPID <= 0 {
		t.Fatalf("owner helper did not write child PID before timeout")
	}

	// Confirm the child process is currently alive.
	if err := syscall.Kill(childPID, 0); err != nil {
		t.Fatalf("expected child PID %d to be alive before owner SIGKILL, got %v", childPID, err)
	}

	// Simulate abrupt SIGKILL of the zavod owner before lease persistence completes.
	if err := ownerCmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL owner failed: %v", err)
	}
	_ = ownerCmd.Wait()

	// Child must terminate automatically via Pdeathsig: SIGKILL and not linger.
	killDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(killDeadline) {
		if !processAlive(childPID) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = syscall.Kill(childPID, syscall.SIGKILL)
	t.Fatalf("child PID %d survived owner SIGKILL (Pdeathsig did not terminate orphan)", childPID)
}

func processAlive(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return false
	}
	// On Linux, a zombie awaiting reap by PID 1 may briefly answer kill(0); treat 'Z' state as dead.
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	idx := bytes.LastIndexByte(stat, ')')
	if idx > 0 && idx+2 < len(stat) && stat[idx+2] == 'Z' {
		return false
	}
	return true
}

func TestFrameExceeding4MiBRejectedOnWriteAndRead(t *testing.T) {
	frameErrCh := make(chan error, 4)

	cfg := helperConfig("oversized_stdout", nil)
	cfg.OnFrameError = func(err error) {
		frameErrCh <- err
	}

	tr, err := transport.Start(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = tr.Close(ctx)
	}()

	// 1) Incoming frame > 4 MiB must surface domain.ErrPayloadTooLarge without panic/OOM.
	select {
	case frameErr := <-frameErrCh:
		if !errors.Is(frameErr, domain.ErrPayloadTooLarge) {
			t.Fatalf("expected ErrPayloadTooLarge for oversized stdout frame, got %v", frameErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for oversized incoming frame error")
	}

	// 2) Transport must still handle subsequent valid frames after rejecting oversized line.
	callCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res := tr.Call(callCtx, "ping", map[string]string{"ok": "yes"}, nil)
	if res.Err != nil {
		t.Fatalf("expected valid call after oversized incoming frame to succeed, got %v", res.Err)
	}

	// 3) Outgoing frame > 4 MiB must be rejected with ErrPayloadTooLarge and 0 bytes written.
	huge := bytes.Repeat([]byte("x"), transport.DefaultMaxFrameBytes+16)
	written, err := tr.WriteFrame(context.Background(), huge, nil)
	if written {
		t.Fatalf("expected written=false for oversized outgoing frame")
	}
	if !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("expected ErrPayloadTooLarge for outgoing frame, got %v", err)
	}
}

func TestTripleConcurrentCloseIsIdempotent(t *testing.T) {
	readyCh := make(chan struct{}, 1)
	cfg := helperConfig("sleep_ignore_sigterm", nil)
	cfg.CloseGrace = 120 * time.Millisecond
	cfg.OnNotification = func(method string, _ json.RawMessage) {
		if method == "helper/ready" {
			select {
			case readyCh <- struct{}{}:
			default:
			}
		}
	}

	tr, err := transport.Start(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	select {
	case <-readyCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for sleep_ignore_sigterm helper readiness")
	}
	pid := tr.PID()

	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range 3 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			errs[idx] = tr.Close(ctx)
		}(i)
	}
	wg.Wait()

	for i, closeErr := range errs {
		if closeErr != nil {
			t.Fatalf("concurrent Close #%d returned error: %v", i, closeErr)
		}
	}

	// Calling Close a fourth time after completion must also be a clean no-op.
	if err := tr.Close(context.Background()); err != nil {
		t.Fatalf("post-close Close returned error: %v", err)
	}

	if processAlive(pid) {
		t.Fatalf("expected child PID %d to be terminated after Close", pid)
	}
}
