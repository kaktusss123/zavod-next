package transport_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

func TestMain(m *testing.M) {
	transport.MaybeRunWatchdog()
	os.Exit(m.Run())
}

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
		// Ignore SIGTERM and never read stdin so only SIGKILL terminates this process.
		signal.Ignore(syscall.SIGTERM)
		if selfPIDFile := os.Getenv("ZAVOD_TEST_SELF_PID_FILE"); selfPIDFile != "" {
			_ = os.WriteFile(selfPIDFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
		}
		_, _ = os.Stdout.WriteString(`{"method":"helper/ready"}` + "\n")
		time.Sleep(60 * time.Second)
		os.Exit(0)

	case "leader_with_descendant":
		child := exec.Command(os.Args[0], "-test.run=^TestHelperTransportProcess$")
		child.Env = append(os.Environ(),
			"ZAVOD_TEST_HELPER_MODE=sleep_ignore_sigterm",
			"ZAVOD_TEST_SELF_PID_FILE="+os.Getenv("ZAVOD_TEST_GRANDCHILD_PID_FILE"),
		)
		// The descendant has no CLI pipes and is still in the leader's group.
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		release := os.Getenv("ZAVOD_TEST_RELEASE_FILE")
		for {
			if _, err := os.Stat(release); err == nil {
				os.Exit(0)
			}
			time.Sleep(10 * time.Millisecond)
		}

	case "echo_rpc":
		runEchoRPCHelper()
		os.Exit(0)

	case "delayed_rpc":
		runDelayedRPCHelper()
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
				for {
					time.Sleep(time.Hour)
				}
			},
		})
		os.Exit(0)

	case "owner_sigkill_race_with_descendant":
		// Stall lease persistence while the supervised CLI starts a descendant.
		childBin := os.Args[0]
		pidFile := os.Getenv("ZAVOD_TEST_CHILD_PID_FILE")
		grandchildPIDFile := os.Getenv("ZAVOD_TEST_GRANDCHILD_PID_FILE")
		identityFile := os.Getenv("ZAVOD_TEST_IDENTITY_FILE")
		_, _ = transport.Start(context.Background(), transport.Config{
			Binary: childBin,
			Args:   []string{"-test.run=^TestHelperTransportProcess$"},
			ExtraEnv: map[string]string{
				"ZAVOD_TEST_HELPER_MODE":         "leader_with_descendant",
				"ZAVOD_TEST_GRANDCHILD_PID_FILE": grandchildPIDFile,
			},
			OnSpawned: func(lease domain.RuntimeLease) error {
				if identityFile != "" {
					_ = os.WriteFile(identityFile, []byte(lease.ProcessIdentity), 0o600)
				}
				_ = os.WriteFile(pidFile, []byte(strconv.Itoa(lease.PID)), 0o600)
				for {
					time.Sleep(time.Hour)
				}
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

func runDelayedRPCHelper() {
	markerPath := os.Getenv("ZAVOD_TEST_MARKER_FILE")
	releasePath := os.Getenv("ZAVOD_TEST_RELEASE_FILE")
	reader := bufio.NewReaderSize(os.Stdin, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if json.Unmarshal(line, &req) == nil && len(req.ID) > 0 {
				if req.Method == "delay" {
					if markerPath != "" {
						_ = os.WriteFile(markerPath, []byte("seen"), 0o600)
					}
					if releasePath != "" {
						for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
							if _, statErr := os.Stat(releasePath); statErr == nil {
								break
							}
							time.Sleep(5 * time.Millisecond)
						}
					}
				}
				resp, _ := json.Marshal(map[string]any{
					"id":     req.ID,
					"result": map[string]any{"echoMethod": req.Method},
				})
				_, _ = os.Stdout.Write(append(resp, '\n'))
				if req.Method == "delay" && os.Getenv("ZAVOD_TEST_EXIT_AFTER_REPLY") == "1" {
					return
				}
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

func TestScrubEnvPreservesProxyAndCABundleVars(t *testing.T) {
	want := map[string]string{
		"HTTP_PROXY":          "http://proxy.corp:8080",
		"HTTPS_PROXY":         "http://proxy.corp:8443",
		"ALL_PROXY":           "socks5://proxy.corp:1080",
		"NO_PROXY":            "localhost,127.0.0.1,.corp.internal",
		"http_proxy":          "http://lower.corp:8080",
		"https_proxy":         "http://lower.corp:8443",
		"all_proxy":           "socks5://lower.corp:1080",
		"no_proxy":            "localhost,.lower.internal",
		"SSL_CERT_FILE":       "/etc/ssl/corp-root.pem",
		"SSL_CERT_DIR":        "/etc/ssl/corp-certs",
		"NODE_EXTRA_CA_CERTS": "/etc/ssl/node-corp.pem",
		"REQUESTS_CA_BUNDLE":  "/etc/ssl/requests-corp.pem",
		"CURL_CA_BUNDLE":      "/etc/ssl/curl-corp.pem",
	}
	base := make([]string, 0, len(want)+1)
	for k, v := range want {
		base = append(base, k+"="+v)
	}
	base = append(base, "UNLISTED_PROXY_SECRET=drop")

	got := transport.ScrubEnv(base, nil, nil)
	envMap := make(map[string]string, len(got))
	for _, entry := range got {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			t.Fatalf("malformed env entry %q", entry)
		}
		envMap[k] = v
	}
	for k, v := range want {
		if envMap[k] != v {
			t.Fatalf("expected %s=%q preserved, got %q", k, v, envMap[k])
		}
	}
	if _, exists := envMap["UNLISTED_PROXY_SECRET"]; exists {
		t.Fatalf("expected UNLISTED_PROXY_SECRET to be scrubbed")
	}
}

func TestResolveLaunch(t *testing.T) {
	t.Run("empty spec falls back to defaults", func(t *testing.T) {
		baseArgs := []string{"acp", "--add-dir", "/work"}
		bin, args, env := transport.ResolveLaunch("agy", baseArgs, nil, domain.HarnessLaunchSpec{})
		if bin != "agy" {
			t.Fatalf("binary = %q, want %q", bin, "agy")
		}
		if !slices.Equal(args, baseArgs) {
			t.Fatalf("args = %v, want %v", args, baseArgs)
		}
		if env != nil {
			t.Fatalf("env = %v, want nil", env)
		}
		args[0] = "mutated"
		if baseArgs[0] != "acp" {
			t.Fatalf("ResolveLaunch aliased baseArgs")
		}
	})

	t.Run("wrapper command prefixes args and spec env overrides base and inherited env", func(t *testing.T) {
		baseArgs := []string{"acp", "--add-dir", "/work"}
		baseEnv := map[string]string{
			"HTTPS_PROXY": "http://base.proxy:8080",
			"BASE_ONLY":   "1",
		}
		spec := domain.HarnessLaunchSpec{
			Command: []string{"proxychains4", "-q", "/usr/local/bin/agy"},
			Env: map[string]string{
				"HTTPS_PROXY":     "http://override.proxy:9090",
				"CUSTOM_CORP_VAR": "enabled",
			},
		}

		bin, args, env := transport.ResolveLaunch("agy", baseArgs, baseEnv, spec)
		if bin != "proxychains4" {
			t.Fatalf("binary = %q, want %q", bin, "proxychains4")
		}
		wantArgs := []string{"-q", "/usr/local/bin/agy", "acp", "--add-dir", "/work"}
		if !slices.Equal(args, wantArgs) {
			t.Fatalf("args = %v, want %v", args, wantArgs)
		}
		wantEnv := map[string]string{
			"HTTPS_PROXY":     "http://override.proxy:9090",
			"BASE_ONLY":       "1",
			"CUSTOM_CORP_VAR": "enabled",
		}
		if !reflect.DeepEqual(env, wantEnv) {
			t.Fatalf("env = %v, want %v", env, wantEnv)
		}

		scrubbed := transport.ScrubEnv([]string{"HTTPS_PROXY=http://inherited.proxy:3128"}, nil, env)
		if !slices.Contains(scrubbed, "HTTPS_PROXY=http://override.proxy:9090") {
			t.Fatalf("expected spec.Env to override inherited HTTPS_PROXY, got %v", scrubbed)
		}
		if !slices.Contains(scrubbed, "CUSTOM_CORP_VAR=enabled") {
			t.Fatalf("expected CUSTOM_CORP_VAR in scrubbed env, got %v", scrubbed)
		}

		env["BASE_ONLY"] = "mutated"
		if baseEnv["BASE_ONLY"] != "1" {
			t.Fatalf("ResolveLaunch aliased baseExtraEnv")
		}
	})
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
	if !processAlive(childPID) {
		t.Fatalf("expected child PID %d to be alive before owner SIGKILL", childPID)
	}

	// Simulate abrupt SIGKILL of the zavod owner before lease persistence completes.
	if err := ownerCmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL owner failed: %v", err)
	}
	_ = ownerCmd.Wait()

	// The watchdog pipe closes on owner death, even before a lease was recorded.
	killDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(killDeadline) {
		if !processAlive(childPID) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = syscall.Kill(childPID, syscall.SIGKILL)
	t.Fatalf("child PID %d survived owner SIGKILL", childPID)
}

func TestFrameExceeding4MiBRejectedOnReadAndSplitWriteLimit(t *testing.T) {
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

	// 3) Outgoing frame > 4 MiB (5 MiB) succeeds under the default 64 MiB write limit.
	largeCtx, largeCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer largeCancel()
	largeRes := tr.Call(largeCtx, "large_ping", map[string]string{
		"blob": strings.Repeat("a", transport.DefaultMaxFrameBytes+512*1024),
	}, nil)
	if largeRes.Err != nil {
		t.Fatalf("expected >4 MiB outgoing frame to succeed under default write limit, got %v", largeRes.Err)
	}

	// 4) Outgoing frame > 64 MiB must be rejected with ErrPayloadTooLarge and 0 bytes written.
	huge := bytes.Repeat([]byte("x"), transport.DefaultMaxWriteFrameBytes+16)
	written, err := tr.WriteFrame(context.Background(), huge, nil)
	if written {
		t.Fatalf("expected written=false for oversized outgoing frame")
	}
	if !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("expected ErrPayloadTooLarge for outgoing frame, got %v", err)
	}
}

func TestFrameLimitsResolveAndInherit(t *testing.T) {
	cases := []struct {
		name      string
		maxRead   int
		maxWrite  int
		wantRead  int
		wantWrite int
	}{
		{"defaults", 0, 0, transport.DefaultMaxFrameBytes, transport.DefaultMaxWriteFrameBytes},
		{"explicit_read_inherits_write", 4096, 0, 4096, 4096},
		{"explicit_write_only", 0, 8192, transport.DefaultMaxFrameBytes, 8192},
		{"explicit_split", 2048, 16384, 2048, 16384},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotRead, gotWrite := transport.ResolveFrameLimits(tc.maxRead, tc.maxWrite)
			if gotRead != tc.wantRead || gotWrite != tc.wantWrite {
				t.Fatalf("ResolveFrameLimits(%d, %d) = (%d, %d), want (%d, %d)",
					tc.maxRead, tc.maxWrite, gotRead, gotWrite, tc.wantRead, tc.wantWrite)
			}
		})
	}

	// Explicit MaxFrameBytes without MaxWriteFrameBytes bounds writes too.
	cfgInherit := helperConfig("echo_rpc", nil)
	cfgInherit.MaxFrameBytes = 4096
	trInherit, err := transport.Start(context.Background(), cfgInherit)
	if err != nil {
		t.Fatalf("Start inherit transport failed: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = trInherit.Close(ctx)
	}()
	written, err := trInherit.WriteFrame(context.Background(), bytes.Repeat([]byte("x"), 4096), nil)
	if written || !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("inherited write limit: written=%v err=%v, want false + ErrPayloadTooLarge", written, err)
	}

	// Explicit split allows write above read limit up to MaxWriteFrameBytes.
	cfgSplit := helperConfig("echo_rpc", nil)
	cfgSplit.MaxFrameBytes = 2048
	cfgSplit.MaxWriteFrameBytes = 16384
	trSplit, err := transport.Start(context.Background(), cfgSplit)
	if err != nil {
		t.Fatalf("Start split transport failed: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = trSplit.Close(ctx)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if res := trSplit.Call(ctx, "split_ok", map[string]string{"pad": strings.Repeat("b", 4096)}, nil); res.Err != nil {
		t.Fatalf("write within MaxWriteFrameBytes failed: %v", res.Err)
	}
	if res := trSplit.Call(ctx, "split_too_big", map[string]string{"pad": strings.Repeat("b", 16384)}, nil); res.Written || !errors.Is(res.Err, domain.ErrPayloadTooLarge) {
		t.Fatalf("write above MaxWriteFrameBytes = %+v, want Written=false + ErrPayloadTooLarge", res)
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

func TestCloseDoesNotBlockOnStalled1MiBWrite(t *testing.T) {
	readyCh := make(chan struct{}, 1)
	cfg := helperConfig("sleep_ignore_sigterm", nil)
	cfg.CloseGrace = 60 * time.Millisecond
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
		t.Fatalf("timed out waiting for helper readiness")
	}

	pid := tr.PID()
	bigFrame := []byte(`{"jsonrpc":"2.0","method":"big","params":{"blob":"` + strings.Repeat("a", 1024*1024) + `"}}`)

	type writeResult struct {
		written bool
		err     error
	}
	writeDone := make(chan writeResult, 1)
	go func() {
		w, wErr := tr.WriteFrame(context.Background(), bigFrame, nil)
		writeDone <- writeResult{written: w, err: wErr}
	}()

	// Let WriteFrame fill the kernel pipe buffer and block in stdin.Write.
	time.Sleep(50 * time.Millisecond)

	closeStart := time.Now()
	closeCtx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	if err := tr.Close(closeCtx); err != nil {
		t.Fatalf("Close(250ms) failed (blocked on writeMu?): %v", err)
	}
	if elapsed := time.Since(closeStart); elapsed >= 250*time.Millisecond {
		t.Fatalf("Close took %v, expected < 250ms", elapsed)
	}

	if processAlive(pid) {
		t.Fatalf("expected child PID %d to be dead after Close", pid)
	}

	select {
	case res := <-writeDone:
		if res.err == nil {
			t.Fatalf("expected WriteFrame to return error after Close interrupted stalled write")
		}
		if !res.written {
			t.Fatalf("expected WriteFrame to report written=true (uncertain) after partial/interrupted write, got written=false err=%v", res.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("WriteFrame hung after Close")
	}
}

func TestWriteFrameContextDeadlineInterruptsStalledWrite(t *testing.T) {
	readyCh := make(chan struct{}, 1)
	cfg := helperConfig("sleep_ignore_sigterm", nil)
	cfg.CloseGrace = 60 * time.Millisecond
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
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = tr.Close(ctx)
	}()

	select {
	case <-readyCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for helper readiness")
	}

	bigFrame := []byte(`{"jsonrpc":"2.0","method":"big","params":{"blob":"` + strings.Repeat("b", 1024*1024) + `"}}`)
	writeCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	written, err := tr.WriteFrame(writeCtx, bigFrame, nil)
	elapsed := time.Since(start)
	if elapsed > time.Second {
		t.Fatalf("WriteFrame did not respect ctx deadline promptly; took %v", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded error, got %v", err)
	}
	if !written {
		t.Fatalf("expected written=true (uncertain) when write deadline expires mid-write")
	}
}

func TestOwnerSIGKILLKillsCLIDescendantAndPopulatesProcessIdentity(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "watchdog.pid")
	grandchildPIDFile := filepath.Join(dir, "grandchild.pid")
	identityFile := filepath.Join(dir, "identity.txt")

	ownerCmd := exec.Command(os.Args[0], "-test.run=^TestHelperTransportProcess$")
	ownerCmd.Env = append(os.Environ(),
		"ZAVOD_TEST_HELPER_MODE=owner_sigkill_race_with_descendant",
		"ZAVOD_TEST_CHILD_PID_FILE="+pidFile,
		"ZAVOD_TEST_GRANDCHILD_PID_FILE="+grandchildPIDFile,
		"ZAVOD_TEST_IDENTITY_FILE="+identityFile,
	)
	if err := ownerCmd.Start(); err != nil {
		t.Fatalf("start owner helper: %v", err)
	}
	defer func() {
		_ = ownerCmd.Process.Kill()
		_ = ownerCmd.Wait()
	}()

	waitPID := func(path string) int {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			data, err := os.ReadFile(path)
			if err == nil && len(bytes.TrimSpace(data)) > 0 {
				parsed, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
				if parseErr == nil && parsed > 0 {
					return parsed
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for PID file %s", path)
		return 0
	}

	watchdogPID := waitPID(pidFile)
	grandchildPID := waitPID(grandchildPIDFile)

	identityBytes, err := os.ReadFile(identityFile)
	if err != nil {
		t.Fatalf("read identity file: %v", err)
	}
	identity := strings.TrimSpace(string(identityBytes))
	if identity == "" {
		t.Fatalf("expected non-empty RuntimeLease.ProcessIdentity")
	}
	if runtime.GOOS == "linux" {
		raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		if err != nil {
			t.Fatal(err)
		}
		want := "linux-boot-v1:" + strings.TrimSpace(string(raw)) + ":" + transport.ProcessIdentity(watchdogPID)
		if identity != want {
			t.Fatalf("runtime lease identity = %q, want %q", identity, want)
		}
	}

	// Confirm both watchdog and the CLI's descendant are alive before owner SIGKILL.
	if !processAlive(watchdogPID) {
		t.Fatalf("expected watchdog PID %d to be alive", watchdogPID)
	}
	if !processAlive(grandchildPID) {
		t.Fatalf("expected grandchild PID %d to be alive", grandchildPID)
	}

	// Abruptly SIGKILL the owner process before lease write completes.
	if err := ownerCmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL owner failed: %v", err)
	}
	_ = ownerCmd.Wait()

	killDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(killDeadline) {
		if !processAlive(watchdogPID) && !processAlive(grandchildPID) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = syscall.Kill(watchdogPID, syscall.SIGKILL)
	_ = syscall.Kill(grandchildPID, syscall.SIGKILL)
	t.Fatalf("watchdog (%d alive=%v) or grandchild (%d alive=%v) survived owner SIGKILL",
		watchdogPID, processAlive(watchdogPID), grandchildPID, processAlive(grandchildPID))
}

func TestProcessIdentityNonEmptyAndWellFormed(t *testing.T) {
	id := transport.ProcessIdentity(os.Getpid())
	if id == "" {
		t.Fatalf("ProcessIdentity(self) returned empty string")
	}
	if runtime.GOOS == "linux" {
		parts := strings.SplitN(id, ":", 3)
		if len(parts) != 3 || parts[0] != "linux" || parts[1] == "" || parts[2] == "" {
			t.Fatalf("unexpected linux ProcessIdentity format: %q", id)
		}
		if _, err := strconv.ParseUint(parts[1], 10, 64); err != nil {
			t.Fatalf("expected numeric starttime in %q: %v", id, err)
		}
	}
	if transport.ProcessIdentity(0) != "" || transport.ProcessIdentity(-1) != "" {
		t.Fatalf("expected empty ProcessIdentity for invalid pid")
	}
}

func TestInspectProcessIdentityReportsNotExistForMissingPID(t *testing.T) {
	id, err := transport.InspectProcessIdentity(os.Getpid())
	if err != nil || id == "" {
		t.Fatalf("InspectProcessIdentity(self) = (%q, %v), want non-empty nil err", id, err)
	}

	if _, err := transport.InspectProcessIdentity(0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("InspectProcessIdentity(0) err = %v, want os.ErrNotExist", err)
	}
	if _, err := transport.InspectProcessIdentity(-42); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("InspectProcessIdentity(-42) err = %v, want os.ErrNotExist", err)
	}

	// Spawn a short-lived process, reap it, and confirm InspectProcessIdentity returns os.ErrNotExist.
	cfg := helperConfig("record_stdin", map[string]string{
		"ZAVOD_TEST_STDIN_LOG": filepath.Join(t.TempDir(), "stdin.log"),
	})
	tr, err := transport.Start(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	deadPID := tr.PID()
	closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := tr.Close(closeCtx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	if _, err := transport.InspectProcessIdentity(deadPID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("InspectProcessIdentity(dead=%d) err = %v, want os.ErrNotExist", deadPID, err)
	}
}

func TestConcurrentWriteCancelsPromptlyWhenWriteSemHeld(t *testing.T) {
	readyCh := make(chan struct{}, 1)
	cfg := helperConfig("sleep_ignore_sigterm", nil)
	cfg.CloseGrace = 60 * time.Millisecond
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
		t.Fatalf("timed out waiting for helper readiness")
	}

	bigFrame := []byte(`{"jsonrpc":"2.0","method":"big","params":{"blob":"` + strings.Repeat("z", 1024*1024) + `"}}`)
	writeDone := make(chan error, 1)
	go func() {
		_, wErr := tr.WriteFrame(context.Background(), bigFrame, nil)
		writeDone <- wErr
	}()

	// Allow the 1 MiB write to acquire writeSem and block on the full stdin pipe.
	time.Sleep(50 * time.Millisecond)

	// A second writer (like turn/interrupt) must NOT block indefinitely on writeSem;
	// it must exit on its context deadline with written=false.
	start := time.Now()
	secondCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	written, err := tr.WriteFrame(secondCtx, []byte(`{"jsonrpc":"2.0","method":"turn/interrupt"}`), nil)
	elapsed := time.Since(start)
	if written {
		t.Fatalf("expected written=false when writeSem acquisition times out")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if elapsed < 70*time.Millisecond || elapsed > 500*time.Millisecond {
		t.Fatalf("expected second WriteFrame to exit in ~100ms, took %v", elapsed)
	}

	// Close must still immediately terminate the process and unblock the first write.
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer closeCancel()
	if err := tr.Close(closeCtx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	select {
	case wErr := <-writeDone:
		if wErr == nil {
			t.Fatalf("expected stalled 1 MiB write to fail on Close")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("stalled 1 MiB write did not unblock after Close")
	}
}

func TestRespondErrorWritesJSONRPCErrorFrame(t *testing.T) {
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
		t.Fatalf("timed out waiting for helper readiness")
	}

	written, err := tr.RespondError(context.Background(), json.RawMessage(`42`), -32000, "secret blocked", nil)
	if !written || err != nil {
		t.Fatalf("RespondError failed: written=%v err=%v", written, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if raw, rErr := os.ReadFile(stdinLog); rErr == nil && strings.Contains(string(raw), `"id":42`) {
			break
		}
		time.Sleep(10 * time.Millisecond)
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
	s := string(raw)
	if !strings.Contains(s, `"id":42`) || !strings.Contains(s, `"code":-32000`) || !strings.Contains(s, `"message":"secret blocked"`) {
		t.Fatalf("unexpected RespondError frame: %s", s)
	}
}

func TestCloseAndOnExitWaitForDescendantsWithoutCLIPipes(t *testing.T) {
	for _, spontaneous := range []bool{false, true} {
		name := "close"
		if spontaneous {
			name = "natural_exit"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "descendant.pid")
			release := filepath.Join(dir, "leader.exit")
			processExit := make(chan struct{})
			cfg := helperConfig("leader_with_descendant", map[string]string{
				"ZAVOD_TEST_GRANDCHILD_PID_FILE": pidFile,
				"ZAVOD_TEST_RELEASE_FILE":        release,
			})
			cfg.CloseGrace = 80 * time.Millisecond
			cfg.OnExit = func(error) { close(processExit) }
			tr, err := transport.Start(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			t.Cleanup(func() {
				closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				_ = tr.Close(closeCtx)
			})

			var pid int
			for pid == 0 {
				raw, err := os.ReadFile(pidFile)
				if err == nil {
					pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
				}
				if ctx.Err() != nil {
					t.Fatal("descendant did not start")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !processAlive(pid) {
				t.Fatalf("descendant %d must be live before termination", pid)
			}

			if spontaneous {
				if err := os.WriteFile(release, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := tr.Close(ctx); err != nil {
				t.Fatal(err)
			} else if processAlive(pid) {
				t.Fatalf("Close returned before descendant %d exited", pid)
			}

			select {
			case <-processExit:
				if processAlive(pid) {
					t.Fatalf("OnExit ran before descendant %d exited", pid)
				}
			case <-ctx.Done():
				t.Fatal("OnExit did not confirm group termination")
			}
		})
	}
}
