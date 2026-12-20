package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	drivertransport "github.com/kaktusss123/zavod-next/internal/driver/transport"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/peertls"
)

func TestMain(m *testing.M) {
	drivertransport.MaybeRunWatchdog()
	os.Exit(m.Run())
}

func TestServeHelpExplainsOptionalAnalysis(t *testing.T) {
	var help bytes.Buffer
	if err := run(context.Background(), []string{"serve", "--help"}, &help, &help); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"ZAVOD_ANALYSIS_PI",
		"--pi-bin",
		"without tools",
		"PI_CODING_AGENT_DIR",
		"~/.pi/agent/models.json",
		"opencode-go/deepseek-v4.1-flash high",
		"OPENCODE_API_KEY",
		"ZAVOD_ANALYSIS_URL",
		"explicitly set ZAVOD_ANALYSIS_MODEL=provider/model",
	} {
		if !strings.Contains(help.String(), name) {
			t.Errorf("serve --help does not mention %s", name)
		}
	}
}

func TestCLIHelpAndAuthLifecycle(t *testing.T) {
	ctx := context.Background()

	var stdout, stderr bytes.Buffer
	if err := run(ctx, []string{"--help"}, &stdout, &stderr); err != nil {
		t.Fatalf("run --help: %v", err)
	}
	if !strings.Contains(stdout.String(), "zavod <command>") {
		t.Fatalf("unexpected help output: %s", stdout.String())
	}

	dataDir := t.TempDir()
	stdout.Reset()
	stderr.Reset()
	if err := run(ctx, []string{"auth", "link", "--data-dir", dataDir, "--label", "phone", "--url", "https://home.example:7420"}, &stdout, &stderr); err != nil {
		t.Fatalf("auth link: %v (stderr=%s)", err, stderr.String())
	}
	out := stdout.String()
	sessionID := extractField(out, "Session ID:")
	loginURL := extractField(out, "Login URL:")
	if sessionID == "" || !strings.HasPrefix(loginURL, "https://home.example:7420/#/auth/redeem?") {
		t.Fatalf("unexpected auth link output:\n%s", out)
	}
	if strings.Contains(loginURL, "token=") {
		t.Fatalf("new auth link must not emit legacy token= parameter:\n%s", out)
	}
	fragQuery := strings.TrimPrefix(loginURL, "https://home.example:7420/#/auth/redeem?")
	linkID, linkCode := extractQueryPair(t, fragQuery, "id", "code")
	if linkID != sessionID || linkCode == "" {
		t.Fatalf("unexpected link params: id=%q sessionID=%q codeLen=%d", linkID, sessionID, len(linkCode))
	}

	st, err := openStore(ctx, dataDir)
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	svc := auth.NewService(auth.Config{Store: st})
	if _, err := svc.VerifyAuthToken(ctx, linkCode); err == nil {
		_ = st.Close()
		t.Fatalf("exchange code must not pass VerifyAuthToken before redeem")
	}
	sess, cookieToken, err := svc.RedeemAuthLink(ctx, linkID, linkCode)
	if err != nil || sess.ID != sessionID || cookieToken == "" || cookieToken == linkCode {
		_ = st.Close()
		t.Fatalf("RedeemAuthLink: sess=%+v cookieLen=%d err=%v", sess, len(cookieToken), err)
	}
	if _, err := svc.VerifyAuthToken(ctx, linkCode); err == nil {
		_ = st.Close()
		t.Fatalf("exchange code must not pass VerifyAuthToken after redeem")
	}
	if verified, err := svc.VerifyAuthToken(ctx, cookieToken); err != nil || verified.ID != sessionID {
		_ = st.Close()
		t.Fatalf("VerifyAuthToken(cookieToken) before revoke: sess=%+v err=%v", verified, err)
	}
	_ = st.Close()

	stdout.Reset()
	stderr.Reset()
	if err := run(ctx, []string{"auth", "revoke", "--data-dir", dataDir, sessionID}, &stdout, &stderr); err != nil {
		t.Fatalf("auth revoke: %v (stderr=%s)", err, stderr.String())
	}

	st, err = openStore(ctx, dataDir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	svc = auth.NewService(auth.Config{Store: st})
	if _, err := svc.VerifyAuthToken(ctx, cookieToken); err == nil {
		_ = st.Close()
		t.Fatalf("expected revoked cookie token to fail verification")
	}
	if _, _, err := svc.RedeemAuthLink(ctx, linkID, linkCode); err == nil {
		_ = st.Close()
		t.Fatalf("expected replay after reopen and revoke to fail")
	}
	_ = st.Close()

	// Second link revoked BEFORE redemption via CLI must fail RedeemAuthLink.
	stdout.Reset()
	stderr.Reset()
	if err := run(ctx, []string{"auth", "link", "--data-dir", dataDir, "--label", "tablet", "--url", "https://home.example:7420"}, &stdout, &stderr); err != nil {
		t.Fatalf("auth link #2: %v (stderr=%s)", err, stderr.String())
	}
	out2 := stdout.String()
	sessionID2 := extractField(out2, "Session ID:")
	loginURL2 := extractField(out2, "Login URL:")
	linkID2, linkCode2 := extractQueryPair(t, strings.TrimPrefix(loginURL2, "https://home.example:7420/#/auth/redeem?"), "id", "code")
	stdout.Reset()
	stderr.Reset()
	if err := run(ctx, []string{"auth", "revoke", "--data-dir", dataDir, sessionID2}, &stdout, &stderr); err != nil {
		t.Fatalf("auth revoke #2 before redeem: %v (stderr=%s)", err, stderr.String())
	}
	st, err = openStore(ctx, dataDir)
	if err != nil {
		t.Fatalf("reopen store #2: %v", err)
	}
	defer func() { _ = st.Close() }()
	svc = auth.NewService(auth.Config{Store: st})
	if _, _, err := svc.RedeemAuthLink(ctx, linkID2, linkCode2); err == nil {
		t.Fatalf("expected pre-revoked link to fail RedeemAuthLink")
	}
}

func TestCLIPeerPairingServeAndRevoke(t *testing.T) {
	hubDir := t.TempDir()
	nodeDir := t.TempDir()
	piProbe := filepath.Join(hubDir, "pi-probe")
	if err := os.WriteFile(piProbe, []byte("#!/bin/sh\n: > \"$0.invoked\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	serveCtx, cancelServe := context.WithCancel(context.Background())
	defer cancelServe()

	readyCh := make(chan string, 1)
	doneCh := make(chan error, 1)
	var srvOut, srvErr bytes.Buffer

	go func() {
		doneCh <- serve(serveCtx, serveOptions{
			listen:   "127.0.0.1:0",
			dataDir:  hubDir,
			name:     "home-vm",
			role:     domain.NodeRoleHub,
			codexBin: filepath.Join(hubDir, "no-codex"),
			agyBin:   filepath.Join(hubDir, "no-agy"),
			piBin:    piProbe,
		}, &srvOut, &srvErr, func(addr string) {
			readyCh <- addr
		})
	}()

	var hubAddr string
	select {
	case hubAddr = <-readyCh:
	case err := <-doneCh:
		t.Fatalf("hub exited early: %v (stderr=%s)", err, srvErr.String())
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for hub to listen")
	}
	if _, err := os.Stat(piProbe + ".invoked"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("readiness must not probe Pi: %v", err)
	}
	hubURL := "http://" + hubAddr

	// Verify /api/nodes responds on loopback without auth.
	resp, err := http.Get(hubURL + "/api/nodes")
	if err != nil {
		t.Fatalf("GET /api/nodes: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/nodes status = %d, want 200", resp.StatusCode)
	}
	if _, err := os.Stat(piProbe + ".invoked"); err != nil {
		t.Fatalf("GET /api/nodes did not probe Pi: %v", err)
	}

	// Create peer invite via CLI against Hub SQLite.
	var out, errBuf bytes.Buffer
	if err := run(context.Background(), []string{"peer", "invite", "--name", "work-mac", "--data-dir", hubDir, "--hub-url", hubURL}, &out, &errBuf); err != nil {
		t.Fatalf("peer invite: %v (stderr=%s)", err, errBuf.String())
	}
	inviteToken := extractField(out.String(), "Token:")
	if inviteToken == "" {
		t.Fatalf("missing invite token in output:\n%s", out.String())
	}

	// Join from work-mac node via CLI against live Hub HTTP endpoint.
	out.Reset()
	errBuf.Reset()
	if err := run(context.Background(), []string{"peer", "join", "--hub", hubURL, "--token", inviteToken, "--name", "work-mac", "--data-dir", nodeDir}, &out, &errBuf); err != nil {
		t.Fatalf("peer join: %v (stderr=%s)", err, errBuf.String())
	}
	peerID := extractField(out.String(), "Peer ID:")
	if peerID == "" {
		t.Fatalf("missing peer ID in output:\n%s", out.String())
	}

	// Verify peer.json mode is 0600 and contains expected fields.
	peerCfgPath := filepath.Join(nodeDir, peerConfigFile)
	info, err := os.Stat(peerCfgPath)
	if err != nil {
		t.Fatalf("stat peer.json: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("peer.json permissions = %#o, want 0600", perm)
	}
	rawCfg, err := os.ReadFile(peerCfgPath)
	if err != nil {
		t.Fatalf("read peer.json: %v", err)
	}
	var cfg peerConfig
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatalf("unmarshal peer.json: %v", err)
	}
	if cfg.HubURL != hubURL || cfg.PeerID != peerID || cfg.Credential == "" {
		t.Fatalf("unexpected peer.json contents: %+v", cfg)
	}

	// List peers via CLI.
	out.Reset()
	errBuf.Reset()
	if err := run(context.Background(), []string{"peer", "list", "--data-dir", hubDir}, &out, &errBuf); err != nil {
		t.Fatalf("peer list: %v (stderr=%s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), peerID) || !strings.Contains(out.String(), "work-mac") {
		t.Fatalf("peer list missing paired peer:\n%s", out.String())
	}

	// Revoke peer via live Hub HTTP API.
	out.Reset()
	errBuf.Reset()
	if err := run(context.Background(), []string{"peer", "revoke", "--hub", hubURL, peerID}, &out, &errBuf); err != nil {
		t.Fatalf("peer revoke via hub: %v (stderr=%s)", err, errBuf.String())
	}

	// Verify peer is marked revoked in peer list.
	out.Reset()
	errBuf.Reset()
	if err := run(context.Background(), []string{"peer", "list", "--data-dir", hubDir}, &out, &errBuf); err != nil {
		t.Fatalf("peer list after revoke: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 2 || strings.HasSuffix(strings.TrimSpace(lines[1]), "-") {
		t.Fatalf("expected revoked timestamp in peer list:\n%s", out.String())
	}

	cancelServe()
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("hub graceful shutdown error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for hub graceful shutdown")
	}
}

func TestResolveNodeRole(t *testing.T) {
	if role, err := resolveNodeRole("local", false, true); err != nil || role != domain.NodeRoleNode {
		t.Fatalf("auto-node role = %q, err = %v", role, err)
	}
	if role, err := resolveNodeRole("hub", true, true); err != nil || role != domain.NodeRoleHub {
		t.Fatalf("explicit hub role = %q, err = %v", role, err)
	}
	if _, err := resolveNodeRole("invalid", true, false); err == nil {
		t.Fatalf("expected error for invalid role")
	}
}

func extractField(output, prefix string) string {
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}

func TestRuntimeBaseURLAndAllowedOriginFlag(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:7420": "http://127.0.0.1:7420",
		"0.0.0.0:7420":   "http://127.0.0.1:7420",
		"[::]:7420":      "http://127.0.0.1:7420",
		":7420":          "http://127.0.0.1:7420",
		"[::1]:7420":     "http://[::1]:7420",
	}
	for in, want := range cases {
		if got := runtimeBaseURL(in); got != want {
			t.Fatalf("runtimeBaseURL(%q) = %q, want %q", in, got, want)
		}
	}

	var f stringListFlag
	if err := f.Set(" https://a.example , https://b.example "); err != nil {
		t.Fatalf("Set comma list: %v", err)
	}
	if err := f.Set("https://c.example"); err != nil {
		t.Fatalf("Set second value: %v", err)
	}
	want := []string{"https://a.example", "https://b.example", "https://c.example"}
	if len(f) != len(want) {
		t.Fatalf("stringListFlag = %v, want %v", []string(f), want)
	}
	for i := range want {
		if f[i] != want[i] {
			t.Fatalf("stringListFlag[%d] = %q, want %q", i, f[i], want[i])
		}
	}
}

func TestCLIServeDataDirExclusiveLock(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	serveCtx1, cancel1 := context.WithCancel(ctx)
	defer cancel1()

	readyCh := make(chan string, 1)
	doneCh1 := make(chan error, 1)
	var out1, err1 bytes.Buffer
	go func() {
		doneCh1 <- serve(serveCtx1, serveOptions{
			listen:   "127.0.0.1:0",
			dataDir:  dataDir,
			name:     "instance-1",
			role:     domain.NodeRoleLocal,
			codexBin: filepath.Join(dataDir, "no-codex"),
			agyBin:   filepath.Join(dataDir, "no-agy"),
			piBin:    filepath.Join(dataDir, "no-pi"),
		}, &out1, &err1, func(addr string) {
			readyCh <- addr
		})
	}()

	select {
	case <-readyCh:
	case err := <-doneCh1:
		t.Fatalf("serve #1 exited early: %v (stderr=%s)", err, err1.String())
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for serve #1")
	}

	info, err := loadRuntimeInfo(dataDir)
	if err != nil || info == nil || info.MCPSocket == "" {
		t.Fatalf("missing MCP endpoint in runtime info: %+v %v", info, err)
	}
	dir, err := os.Stat(filepath.Dir(info.MCPSocket))
	if err != nil || dir.Mode().Perm() != 0o700 {
		t.Fatalf("MCP directory must be private: %v %v", dir, err)
	}
	if socket, err := os.Stat(info.MCPSocket); err != nil || socket.Mode()&os.ModeSocket == 0 {
		t.Fatalf("missing local MCP socket: %v %v", socket, err)
	}

	// Simulate an active delivery attempt + live child process held by serve #1.
	child := exec.Command("sleep", "30")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Fatalf("start child sleep: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
		_ = child.Wait()
	})
	childPID := child.Process.Pid
	childIdentity := drivertransport.ProcessIdentity(childPID)

	st, err := openStore(ctx, dataDir)
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-lock-sess",
		SessionID: "sess-lock",
		Title:     "Active Session",
		Harness:   "codex",
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("CreateSession: %v", err)
	}
	res, err := st.ReserveLaunch(ctx, created.Session.ID)
	if err != nil {
		_ = st.Close()
		t.Fatalf("ReserveLaunch: %v", err)
	}
	ok, err := st.RecordRuntimeLease(ctx, res, domain.RuntimeLease{
		SessionID:       created.Session.ID,
		LaunchAttemptID: res.LaunchAttemptID,
		PID:             childPID,
		PGID:            childPID,
		ProcessIdentity: childIdentity,
		StartedAt:       time.Now().UTC(),
	})
	if err != nil || !ok {
		_ = st.Close()
		t.Fatalf("RecordRuntimeLease: ok=%v err=%v", ok, err)
	}
	if _, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-lock-inflight",
		BodyHash:  "hash-lock",
		SessionID: created.Session.ID,
		StreamID:  created.Session.ID + ":root",
		TurnID:    "turn-lock",
		AttemptID: "att-lock",
		Mode:      domain.InputModeSend,
		Text:      "active work",
	}); err != nil {
		_ = st.Close()
		t.Fatalf("BeginDirectInput: %v", err)
	}
	_ = st.Close()

	// Start serve #2 on the SAME dataDir -> must fail immediately on flock without touching SQLite or child PID.
	start := time.Now()
	var out2, err2 bytes.Buffer
	secondErr := run(ctx, []string{"serve", "--data-dir", dataDir, "--listen", "127.0.0.1:0"}, &out2, &err2)
	elapsed := time.Since(start)
	if secondErr == nil {
		t.Fatalf("expected serve #2 on locked data-dir to fail")
	}
	if !strings.Contains(strings.ToLower(secondErr.Error()), "lock") {
		t.Fatalf("expected clear lock error from serve #2, got: %v", secondErr)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("serve #2 took %v to fail on lock, expected immediate failure", elapsed)
	}

	// Verify serve #2 did NOT kill serve #1's child process.
	if killErr := syscall.Kill(childPID, 0); killErr != nil {
		t.Fatalf("serve #2 killed serve #1 child pid %d: %v", childPID, killErr)
	}

	// Verify serve #2 did NOT touch SQLite (lease still intact and session NOT marked HasUncertain).
	stCheck, err := openStore(ctx, dataDir)
	if err != nil {
		t.Fatalf("openStore check: %v", err)
	}
	leases, err := stCheck.ListStaleLeases(ctx)
	if err != nil {
		_ = stCheck.Close()
		t.Fatalf("ListStaleLeases: %v", err)
	}
	if len(leases) != 1 || leases[0].PID != childPID {
		_ = stCheck.Close()
		t.Fatalf("expected serve #1 runtime lease intact, got %+v", leases)
	}
	sessAfter, err := stCheck.GetSession(ctx, created.Session.ID)
	_ = stCheck.Close()
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if sessAfter.HasUncertain {
		t.Fatalf("serve #2 must not run MarkInflightUncertain on locked SQLite (HasUncertain=true)")
	}

	// Shut down serve #1 cleanly -> runtime.json removed and lock released.
	cancel1()
	select {
	case err := <-doneCh1:
		if err != nil {
			t.Fatalf("serve #1 shutdown error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for serve #1 shutdown")
	}

	if _, err := os.Stat(filepath.Dir(info.MCPSocket)); !os.IsNotExist(err) {
		t.Fatalf("expected private MCP directory to be removed, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, runtimeInfoFile)); !os.IsNotExist(err) {
		t.Fatalf("expected runtime.json to be removed after serve #1 exit, stat err=%v", err)
	}
}

func TestCLIServeAllowedOriginAndWSOriginCheck(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	serveCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	readyCh := make(chan string, 1)
	doneCh := make(chan error, 1)
	var out, errBuf bytes.Buffer
	go func() {
		doneCh <- serve(serveCtx, serveOptions{
			listen:         "127.0.0.1:0",
			dataDir:        dataDir,
			name:           "origin-check",
			role:           domain.NodeRoleLocal,
			codexBin:       filepath.Join(dataDir, "no-codex"),
			agyBin:         filepath.Join(dataDir, "no-agy"),
			piBin:          filepath.Join(dataDir, "no-pi"),
			trustedLAN:     true,
			allowedOrigins: []string{"https://trusted.example"},
		}, &out, &errBuf, func(addr string) {
			readyCh <- addr
		})
	}()

	var addr string
	select {
	case addr = <-readyCh:
	case err := <-doneCh:
		t.Fatalf("serve exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for serve")
	}

	wsURL := "ws://" + addr + "/api/ws"
	dialOrigin := func(origin string) (*websocket.Conn, *http.Response, error) {
		dCtx, dCancel := context.WithTimeout(ctx, 5*time.Second)
		defer dCancel()
		hdr := http.Header{}
		if origin != "" {
			hdr.Set("Origin", origin)
		}
		return websocket.Dial(dCtx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	}

	// Foreign evil origin MUST get 403 even on loopback + --trusted-lan.
	conn, resp, err := dialOrigin("https://evil.example")
	if err == nil {
		_ = conn.Close(websocket.StatusNormalClosure, "unexpected")
		t.Fatalf("expected evil origin to be rejected")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("evil origin response=%v err=%v, want 403 Forbidden", resp, err)
	}

	// Explicitly allowed origin via --allowed-origin MUST succeed.
	conn, _, err = dialOrigin("https://trusted.example")
	if err != nil {
		t.Fatalf("allowed origin dial failed: %v", err)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "ok")

	cancel()
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("serve shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for serve shutdown")
	}
}

func TestCLIPeerRevokeWithoutHubFlagDropsLiveTunnel(t *testing.T) {
	t.Run("loopback", func(t *testing.T) { testCLIPeerRevoke(t, "") })
	t.Run("direct", func(t *testing.T) { testCLIPeerRevoke(t, "127.0.0.1:0") })
}

func testCLIPeerRevoke(t *testing.T, peerListen string) {
	ctx := context.Background()
	hubDir := t.TempDir()
	nodeDir := t.TempDir()

	hubCtx, cancelHub := context.WithCancel(ctx)
	defer cancelHub()

	hubReady := make(chan string, 1)
	hubDone := make(chan error, 1)
	var hubOut, hubErr bytes.Buffer
	go func() {
		hubDone <- serve(hubCtx, serveOptions{
			peerListen: peerListen,
			listen:     "127.0.0.1:0",
			dataDir:    hubDir,
			name:       "home-hub",
			role:       domain.NodeRoleHub,
			codexBin:   filepath.Join(hubDir, "no-codex"),
			agyBin:     filepath.Join(hubDir, "no-agy"),
			piBin:      filepath.Join(hubDir, "no-pi"),
		}, &hubOut, &hubErr, func(addr string) {
			hubReady <- addr
		})
	}()

	var hubAddr string
	select {
	case hubAddr = <-hubReady:
	case err := <-hubDone:
		t.Fatalf("hub exited early: %v (stderr=%s)", err, hubErr.String())
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for hub")
	}
	hubURL := "http://" + hubAddr

	// Verify runtime.json exists with mode 0600 and expected fields.
	rtPath := filepath.Join(hubDir, runtimeInfoFile)
	rtStat, err := os.Stat(rtPath)
	if err != nil {
		t.Fatalf("stat runtime.json: %v", err)
	}
	if perm := rtStat.Mode().Perm(); perm != 0o600 {
		t.Fatalf("runtime.json perm = %#o, want 0600", perm)
	}
	rtInfo, err := loadRuntimeInfo(hubDir)
	if err != nil || rtInfo == nil || rtInfo.BaseURL != hubURL || rtInfo.ListenAddr != hubAddr || rtInfo.PID != os.Getpid() {
		t.Fatalf("unexpected runtime.json: info=%+v err=%v", rtInfo, err)
	}

	// Pair work-mac with hub via CLI.
	var out, errBuf bytes.Buffer
	inviteArgs := []string{"peer", "invite", "--name", "work-mac", "--data-dir", hubDir}
	target, pin := hubURL, ""
	if peerListen != "" {
		if rtInfo.Direct == nil || rtInfo.Direct.Pin == "" {
			t.Fatal("missing direct endpoint")
		}
		target, pin = rtInfo.Direct.URL, rtInfo.Direct.Pin
	} else {
		if rtInfo.Direct != nil {
			t.Fatal("unexpected direct endpoint")
		}
		inviteArgs = append(inviteArgs, "--hub-url", hubURL)
	}
	if err := run(ctx, inviteArgs, &out, &errBuf); err != nil {
		t.Fatalf("peer invite: %v", err)
	}
	if !strings.Contains(out.String(), "--hub '"+target+"'") || (pin != "" && !strings.Contains(out.String(), "--pin "+pin)) {
		t.Fatal("join command did not use the advertised endpoint")
	}
	token := extractField(out.String(), "Token:")

	out.Reset()
	errBuf.Reset()
	joinArgs := []string{"peer", "join", "--hub", target, "--token", token, "--name", "work-mac", "--data-dir", nodeDir}
	if pin != "" {
		joinArgs = append(joinArgs, "--pin", pin)
	}
	if err := run(ctx, joinArgs, &out, &errBuf); err != nil {
		t.Fatalf("peer join: %v (stderr=%s)", err, errBuf.String())
	}
	peerID := extractField(out.String(), "Peer ID:")
	peerCfg, err := loadPeerConfig(nodeDir)
	if err != nil || peerCfg == nil || peerCfg.Pin != pin || peerCfg.PairedAt == 0 {
		t.Fatalf("missing peer config or pin: %v", err)
	}

	// Start real work-mac serve instance so a live peer tunnel connects to Hub.
	nodeCtx, cancelNode := context.WithCancel(ctx)
	defer cancelNode()
	nodeReady := make(chan string, 1)
	nodeDone := make(chan error, 1)
	var nodeOut, nodeErr bytes.Buffer
	go func() {
		nodeDone <- serve(nodeCtx, serveOptions{
			listen:    "127.0.0.1:0",
			dataDir:   nodeDir,
			name:      "work-mac",
			role:      domain.NodeRoleNode,
			codexBin:  filepath.Join(nodeDir, "no-codex"),
			agyBin:    filepath.Join(nodeDir, "no-agy"),
			piBin:     filepath.Join(nodeDir, "no-pi"),
			hubURL:    peerCfg.HubURL,
			peerToken: peerCfg.Credential,
		}, &nodeOut, &nodeErr, func(addr string) {
			nodeReady <- addr
		})
	}()
	select {
	case <-nodeReady:
	case err := <-nodeDone:
		t.Fatalf("node exited early: %v (stderr=%s)", err, nodeErr.String())
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for node")
	}

	checkPeerState := func() (api.NodeState, bool) {
		resp, err := http.Get(hubURL + "/api/nodes")
		if err != nil {
			return "", false
		}
		defer func() { _ = resp.Body.Close() }()
		var list api.ListNodesResponse
		if json.NewDecoder(resp.Body).Decode(&list) != nil {
			return "", false
		}
		for _, n := range list.Nodes {
			if n.NodeId == peerID {
				return n.State, true
			}
		}
		return "", false
	}

	// Wait until Hub reports work-mac online.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st, ok := checkPeerState(); ok && st == api.NodeStateOnline {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st, ok := checkPeerState(); !ok || st != api.NodeStateOnline {
		t.Fatalf("expected peer online before revoke, ok=%v state=%q", ok, st)
	}

	// Revoke using plain `zavod peer revoke <id> --data-dir <hubDir>` WITHOUT --hub!
	out.Reset()
	errBuf.Reset()
	if err := run(ctx, []string{"peer", "revoke", peerID, "--data-dir", hubDir}, &out, &errBuf); err != nil {
		t.Fatalf("peer revoke without --hub: %v (stderr=%s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), hubURL) {
		t.Fatalf("expected revoke to go via runtime.json %s, got output: %s", hubURL, out.String())
	}

	// Live tunnel MUST be dropped immediately (peer is no longer online on Hub).
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, ok := checkPeerState()
		if !ok || st != api.NodeStateOnline {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st, ok := checkPeerState(); ok && st == api.NodeStateOnline {
		t.Fatalf("expected live tunnel to drop after revoke without --hub, still online")
	}

	// Subsequent reconnect with revoked credential MUST fail with HTTP 401 Unauthorized.
	reqCtx, reqCancel := context.WithTimeout(ctx, 5*time.Second)
	defer reqCancel()
	wsURL := "ws://" + hubAddr + "/api/peer/connect"
	hdr := http.Header{"Authorization": {"Bearer " + peerCfg.Credential}}
	opts := &websocket.DialOptions{HTTPHeader: hdr}
	if pin != "" {
		wsURL = "wss://" + strings.TrimPrefix(target, "https://") + "/api/peer/connect"
		opts.HTTPClient, err = peertls.Client(nodeDir, target, pin)
		if err != nil {
			t.Fatal(err)
		}
	}
	conn, resp, err := websocket.Dial(reqCtx, wsURL, opts)
	if err == nil {
		_ = conn.Close(websocket.StatusNormalClosure, "unexpected")
		t.Fatalf("expected revoked peer reconnect to fail with 401")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked peer reconnect status: resp=%v err=%v, want 401 Unauthorized", resp, err)
	}

	// Stop node & hub cleanly.
	cancelNode()
	if err := <-nodeDone; err != nil {
		t.Fatalf("node shutdown error: %v", err)
	}
	cancelHub()
	if err := <-hubDone; err != nil {
		t.Fatalf("hub shutdown error: %v", err)
	}

	// Verify offline fallback: with a stale runtime.json pointing to a closed port, revoke falls back to SQLite!
	if _, err := saveRuntimeInfo(hubDir, runtimeInfo{
		BaseURL:    hubURL, // hub is now stopped
		ListenAddr: hubAddr,
		PID:        999999,
	}); err != nil {
		t.Fatalf("write stale runtime.json: %v", err)
	}
	out.Reset()
	errBuf.Reset()
	if err := run(ctx, []string{"peer", "revoke", peerID, "--data-dir", hubDir}, &out, &errBuf); err != nil {
		t.Fatalf("peer revoke offline fallback: %v (stderr=%s)", err, errBuf.String())
	}
}

func TestCLIPeerRevokeLocalErrorsWhenHubRunningWithoutReachableRuntimeInfo(t *testing.T) {
	ctx := context.Background()
	hubDir := t.TempDir()
	nodeDir1 := t.TempDir()
	nodeDir2 := t.TempDir()

	hubCtx, cancelHub := context.WithCancel(ctx)
	defer cancelHub()

	hubReady := make(chan string, 1)
	hubDone := make(chan error, 1)
	var hubOut, hubErr bytes.Buffer
	go func() {
		hubDone <- serve(hubCtx, serveOptions{
			listen:   "127.0.0.1:0",
			dataDir:  hubDir,
			name:     "home-hub",
			role:     domain.NodeRoleHub,
			codexBin: filepath.Join(hubDir, "no-codex"),
			agyBin:   filepath.Join(hubDir, "no-agy"),
			piBin:    filepath.Join(hubDir, "no-pi"),
		}, &hubOut, &hubErr, func(addr string) {
			hubReady <- addr
		})
	}()

	var hubAddr string
	select {
	case hubAddr = <-hubReady:
	case err := <-hubDone:
		t.Fatalf("hub exited early: %v (stderr=%s)", err, hubErr.String())
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for hub")
	}
	hubURL := "http://" + hubAddr

	pairPeer := func(name, nodeDir string) (peerID, cred string) {
		var out, errBuf bytes.Buffer
		if err := run(ctx, []string{"peer", "invite", "--name", name, "--data-dir", hubDir, "--hub-url", hubURL}, &out, &errBuf); err != nil {
			t.Fatalf("peer invite %s: %v", name, err)
		}
		tok := extractField(out.String(), "Token:")
		out.Reset()
		errBuf.Reset()
		if err := run(ctx, []string{"peer", "join", "--hub", hubURL, "--token", tok, "--name", name, "--data-dir", nodeDir}, &out, &errBuf); err != nil {
			t.Fatalf("peer join %s: %v (stderr=%s)", name, err, errBuf.String())
		}
		id := extractField(out.String(), "Peer ID:")
		cfg, err := loadPeerConfig(nodeDir)
		if err != nil || cfg == nil {
			t.Fatalf("loadPeerConfig %s: %+v err=%v", name, cfg, err)
		}
		return id, cfg.Credential
	}

	peer1ID, _ := pairPeer("work-mac-1", nodeDir1)
	peer2ID, _ := pairPeer("work-mac-2", nodeDir2)

	rtPath := filepath.Join(hubDir, runtimeInfoFile)

	// 1) Missing runtime.json while Hub is running -> revokes in SQLite AND returns clear error.
	if err := os.Remove(rtPath); err != nil {
		t.Fatalf("remove runtime.json: %v", err)
	}
	var out, errBuf bytes.Buffer
	err := run(ctx, []string{"peer", "revoke", peer1ID, "--data-dir", hubDir}, &out, &errBuf)
	if err == nil {
		t.Fatalf("expected error when revoking peer1 with running Hub and missing runtime.json")
	}
	if !strings.Contains(err.Error(), "SQLite") || !strings.Contains(err.Error(), "--hub") {
		t.Fatalf("expected error explaining SQLite revoke and --hub/restart, got: %v", err)
	}

	// Verify peer1 IS revoked in SQLite despite the non-zero error.
	stCheck, err := openStore(ctx, hubDir)
	if err != nil {
		t.Fatalf("openStore check: %v", err)
	}
	peers, err := stCheck.ListPeers(ctx)
	_ = stCheck.Close()
	if err != nil {
		t.Fatalf("ListPeers: %v", err)
	}
	var peer1Revoked bool
	for _, p := range peers {
		if p.PeerID == peer1ID && p.RevokedAt != nil {
			peer1Revoked = true
		}
	}
	if !peer1Revoked {
		t.Fatalf("expected peer1 %s to be revoked in SQLite, peers=%+v", peer1ID, peers)
	}

	// 2) Corrupt runtime.json while Hub is running -> revokes peer2 in SQLite AND returns clear error.
	if err := os.WriteFile(rtPath, []byte("{corrupt json"), 0o600); err != nil {
		t.Fatalf("write corrupt runtime.json: %v", err)
	}
	out.Reset()
	errBuf.Reset()
	err = run(ctx, []string{"peer", "revoke", peer2ID, "--data-dir", hubDir}, &out, &errBuf)
	if err == nil {
		t.Fatalf("expected error when revoking peer2 with running Hub and corrupt runtime.json")
	}
	if !strings.Contains(err.Error(), "SQLite") || !strings.Contains(err.Error(), "--hub") {
		t.Fatalf("expected error explaining SQLite revoke and --hub/restart, got: %v", err)
	}

	stCheck, err = openStore(ctx, hubDir)
	if err != nil {
		t.Fatalf("openStore check 2: %v", err)
	}
	peers, err = stCheck.ListPeers(ctx)
	_ = stCheck.Close()
	if err != nil {
		t.Fatalf("ListPeers 2: %v", err)
	}
	var peer2Revoked bool
	for _, p := range peers {
		if p.PeerID == peer2ID && p.RevokedAt != nil {
			peer2Revoked = true
		}
	}
	if !peer2Revoked {
		t.Fatalf("expected peer2 %s to be revoked in SQLite, peers=%+v", peer2ID, peers)
	}

	// 3) Stop Hub -> local revoke with missing runtime.json succeeds with exit 0.
	cancelHub()
	select {
	case err := <-hubDone:
		if err != nil {
			t.Fatalf("hub shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for hub shutdown")
	}

	_ = os.Remove(rtPath)
	out.Reset()
	errBuf.Reset()
	if err := run(ctx, []string{"peer", "revoke", peer1ID, "--data-dir", hubDir}, &out, &errBuf); err != nil {
		t.Fatalf("expected local peer revoke to succeed when Hub is stopped, got: %v", err)
	}
}

func extractQueryPair(t *testing.T, rawQuery, k1, k2 string) (string, string) {
	t.Helper()
	vals, err := url.ParseQuery(rawQuery)
	if err != nil {
		t.Fatalf("parse query %q: %v", rawQuery, err)
	}
	return vals.Get(k1), vals.Get(k2)
}
