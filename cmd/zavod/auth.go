package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

func runAuth(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printAuthUsage(stdout)
		return nil
	}
	switch args[0] {
	case "-h", "--help", "help":
		printAuthUsage(stdout)
		return nil
	case "link":
		return runAuthLink(ctx, args[1:], stdout, stderr)
	case "revoke":
		return runAuthRevoke(ctx, args[1:], stdout, stderr)
	default:
		printAuthUsage(stderr)
		return fmt.Errorf("unknown auth subcommand %q", args[0])
	}
}

func printAuthUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  zavod auth <subcommand> [flags]

Subcommands:
  link      Create a one-time operator login link (valid 5m)
  revoke    Revoke an operator auth session or pending login link in SQLite
`)
}

func runAuthLink(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("auth link", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		dataDir = fs.String("data-dir", defaultDataDir(), "Data directory containing zavod.sqlite")
		label   = fs.String("label", "operator", "Human-readable label for the auth session")
		baseURL = fs.String("url", defaultHubHintURL, "Server base URL for the redeem link")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: zavod auth link [--data-dir ~/.zavod-next] [--label phone] [--url http://127.0.0.1:7420]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	base, err := peer.ValidateHubHTTPURL(*baseURL)
	if err != nil {
		return fmt.Errorf("invalid --url: %w", err)
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("invalid --url %q", *baseURL)
	}

	st, err := openStore(ctx, *dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	svc := auth.NewService(auth.Config{Store: st})
	sess, rawCode, err := svc.CreateAuthLink(ctx, strings.TrimSpace(*label), auth.DefaultAuthLinkTTL)
	if err != nil {
		return err
	}

	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/"
	q := url.Values{
		"id":   {sess.ID},
		"code": {rawCode},
	}
	parsed.Fragment = "/auth/redeem?" + q.Encode()

	_, _ = fmt.Fprintf(stdout, "Session ID: %s\n", sess.ID)
	_, _ = fmt.Fprintf(stdout, "Label:      %s\n", sess.Label)
	if sess.ExchangeExpiresAt != nil {
		_, _ = fmt.Fprintf(stdout, "Expires At: %s\n", sess.ExchangeExpiresAt.UTC().Format(time.RFC3339))
	}
	_, _ = fmt.Fprintf(stdout, "Login URL:  %s\n", parsed.String())
	return nil
}

func runAuthRevoke(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("auth revoke", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		dataDir   = fs.String("data-dir", defaultDataDir(), "Data directory containing zavod.sqlite")
		sessionID = fs.String("id", "", "Auth session ID to revoke (can also be passed as positional argument)")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: zavod auth revoke [--data-dir ~/.zavod-next] [--id <session-id> | <session-id>]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	targetID := strings.TrimSpace(*sessionID)
	if targetID == "" && fs.NArg() > 0 {
		targetID = strings.TrimSpace(fs.Arg(0))
	}
	if targetID == "" {
		return errors.New("session ID is required (--id or positional argument)")
	}

	dir, err := expandDataDir(*dataDir)
	if err != nil {
		return err
	}
	st, err := openStore(ctx, dir)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	if err := st.RevokeAuthSession(ctx, targetID); err != nil {
		return err
	}
	// Persist first so even an unreachable process cannot allow a new login.
	locked, err := isDataDirLocked(dir)
	if err != nil {
		return fmt.Errorf("session revoked in SQLite, cannot check for a running server: %w", err)
	}
	if locked {
		meta, err := st.NodeMeta(ctx)
		if err == nil {
			err = notifyAuthRevoked(ctx, dir, meta.NodeID, targetID)
		}
		if err != nil {
			return fmt.Errorf("session revoked in SQLite, cannot confirm live WebSocket disconnect: %w (retry or restart the server)", err)
		}
	}
	_, _ = fmt.Fprintf(stdout, "Revoked auth session %s\n", targetID)
	return nil
}

// notifyAuthRevoked repeats the idempotent revoke on the running local server
// so it can also stop existing connections. A stale runtime file may name a
// different instance which would otherwise route this operation to a peer.
func notifyAuthRevoked(ctx context.Context, dir, nodeID, sessionID string) error {
	rt, err := loadRuntimeInfo(dir)
	if err != nil {
		return err
	}
	if rt == nil {
		return fmt.Errorf("missing %s", runtimeInfoFile)
	}
	addr, err := netip.ParseAddrPort(rt.ListenAddr)
	if err != nil || !addr.Addr().IsLoopback() || rt.BaseURL != "http://"+rt.ListenAddr {
		return errors.New("expected local loopback runtime address")
	}
	ctx, cancel := context.WithTimeout(ctx, cliHTTPTimeout)
	defer cancel()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rt.BaseURL+"/api/health", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	var info struct {
		NodeID string `json:"nodeId"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&info) != nil || info.NodeID != nodeID || nodeID == "" {
		return errors.New("cannot verify local server identity")
	}
	endpoint := rt.BaseURL + "/api/auth/devices/" + url.PathEscape(nodeID) + "/" + url.PathEscape(sessionID)
	req, err = http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Zavod-Devices", "1")
	req.Header.Set("Origin", rt.BaseURL)
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("local revoke returned %s", response.Status)
	}
	return nil
}
