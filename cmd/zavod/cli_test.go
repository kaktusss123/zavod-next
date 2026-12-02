package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
)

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
	if sessionID == "" || !strings.Contains(loginURL, "https://home.example:7420/api/auth/redeem?token=") {
		t.Fatalf("unexpected auth link output:\n%s", out)
	}

	token := strings.TrimPrefix(loginURL, "https://home.example:7420/api/auth/redeem?token=")
	st, err := openStore(ctx, dataDir)
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	svc := auth.NewService(auth.Config{Store: st})
	if sess, err := svc.VerifyAuthToken(ctx, token); err != nil || sess.ID != sessionID {
		_ = st.Close()
		t.Fatalf("VerifyAuthToken before revoke: sess=%+v err=%v", sess, err)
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
	defer func() { _ = st.Close() }()
	svc = auth.NewService(auth.Config{Store: st})
	if _, err := svc.VerifyAuthToken(ctx, token); err == nil {
		t.Fatalf("expected revoked auth token to fail verification")
	}
}

func TestCLIPeerPairingServeAndRevoke(t *testing.T) {
	hubDir := t.TempDir()
	nodeDir := t.TempDir()

	serveCtx, cancelServe := context.WithCancel(context.Background())
	defer cancelServe()

	readyCh := make(chan string, 1)
	doneCh := make(chan error, 1)
	var srvOut, srvErr bytes.Buffer

	go func() {
		doneCh <- serve(serveCtx, serveOptions{
			listen:  "127.0.0.1:0",
			dataDir: hubDir,
			name:    "home-vm",
			role:    domain.NodeRoleHub,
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
