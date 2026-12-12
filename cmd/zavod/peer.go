package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

const cliHTTPTimeout = 15 * time.Second

func runPeer(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printPeerUsage(stdout)
		return nil
	}
	switch args[0] {
	case "-h", "--help", "help":
		printPeerUsage(stdout)
		return nil
	case "invite":
		return runPeerInvite(ctx, args[1:], stdout, stderr)
	case "join":
		return runPeerJoin(ctx, args[1:], stdout, stderr)
	case "list":
		return runPeerList(ctx, args[1:], stdout, stderr)
	case "revoke":
		return runPeerRevoke(ctx, args[1:], stdout, stderr)
	default:
		printPeerUsage(stderr)
		return fmt.Errorf("unknown peer subcommand %q", args[0])
	}
}

func printPeerUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  zavod peer <subcommand> [flags]

Subcommands:
  invite    Create a one-time peer pairing invite in SQLite
  join      Redeem an invite on a Hub and store peer credentials in peer.json
  list      List paired peers from local SQLite
  revoke    Revoke a paired peer (in SQLite or via Hub HTTP API)
`)
}

func runPeerInvite(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("peer invite", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		name    = fs.String("name", "", "Display name for the remote peer node (required)")
		ttl     = fs.Duration("ttl", auth.DefaultInviteTTL, "Invite time-to-live")
		dataDir = fs.String("data-dir", defaultDataDir(), "Hub data directory containing zavod.sqlite")
		hubURL  = fs.String("hub-url", "", "Optional Hub URL to include in the printed join command")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: zavod peer invite --name <node-name> [--ttl 15m] [--data-dir ~/.zavod-next] [--hub-url https://hub:7420]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if strings.TrimSpace(*name) == "" {
		return errors.New("--name is required")
	}

	if *hubURL != "" {
		if _, err := peer.ValidateHubHTTPURL(*hubURL); err != nil {
			return err
		}
	}
	st, err := openStore(ctx, *dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	svc := auth.NewService(auth.Config{Store: st})
	inv, rawToken, err := svc.CreatePeerInvite(ctx, strings.TrimSpace(*name), *ttl)
	if err != nil {
		return err
	}

	targetHub := strings.TrimSpace(*hubURL)
	if targetHub == "" {
		targetHub = "<hub-url>"
	}

	_, _ = fmt.Fprintf(stdout, "Invite ID:  %s\n", inv.ID)
	_, _ = fmt.Fprintf(stdout, "Peer Name:  %s\n", inv.Name)
	_, _ = fmt.Fprintf(stdout, "Expires At: %s\n", inv.ExpiresAt.UTC().Format(time.RFC3339))
	_, _ = fmt.Fprintf(stdout, "Token:      %s\n", rawToken)
	_, _ = fmt.Fprintf(stdout, "\nJoin command:\n  zavod peer join --hub %s --token %s --name %s\n",
		targetHub, rawToken, inv.Name)
	return nil
}

func runPeerJoin(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("peer join", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		hubURL  = fs.String("hub", "", "Hub base URL (required, e.g. https://home-vm:7443)")
		token   = fs.String("token", "", "One-time invite token from zavod peer invite (required)")
		name    = fs.String("name", defaultHostname(), "Display name for this node")
		dataDir = fs.String("data-dir", defaultDataDir(), "Local node data directory")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: zavod peer join --hub <url> --token <token> [--name <node-name>] [--data-dir ~/.zavod-next]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	cleanHub := strings.TrimRight(strings.TrimSpace(*hubURL), "/")
	if cleanHub == "" {
		return errors.New("--hub is required")
	}
	if strings.TrimSpace(*token) == "" {
		return errors.New("--token is required")
	}
	if _, err := peer.ValidateHubHTTPURL(cleanHub); err != nil {
		return fmt.Errorf("invalid --hub URL: %w", err)
	}

	dir, err := expandDataDir(*dataDir)
	if err != nil {
		return err
	}

	// Ensure local node_meta exists so Hub registers this peer under the same stable node_id.
	st, err := openStore(ctx, dir)
	if err != nil {
		return err
	}
	meta, err := st.NodeMeta(ctx)
	_ = st.Close()
	if err != nil {
		return fmt.Errorf("read local node meta: %w", err)
	}

	reqBody, err := json.Marshal(auth.PeerJoinRequest{
		Token:  strings.TrimSpace(*token),
		NodeID: meta.NodeID,
		Name:   strings.TrimSpace(*name),
	})
	if err != nil {
		return fmt.Errorf("marshal join request: %w", err)
	}

	joinEndpoint := cleanHub + "/api/peer/join"
	httpCtx, cancel := context.WithTimeout(ctx, cliHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(httpCtx, http.MethodPost, joinEndpoint, bytes.NewReader(reqBody))
	if err != nil {
		return fmt.Errorf("build join request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := peer.WithoutRedirects(nil).Do(req)
	if err != nil {
		return fmt.Errorf("post %s: %w", joinEndpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read join response: %w", err)
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("hub rejected peer join (%s): %s", resp.Status, strings.TrimSpace(string(respBytes)))
	}

	var joinResp auth.PeerJoinResponse
	if err := json.Unmarshal(respBytes, &joinResp); err != nil {
		return fmt.Errorf("decode join response: %w", err)
	}
	if joinResp.Credential == "" || joinResp.PeerID == "" {
		return errors.New("hub returned incomplete peer join credentials")
	}

	cfgPath, err := savePeerConfig(dir, peerConfig{
		HubURL:     cleanHub,
		PeerID:     joinResp.PeerID,
		HubNodeID:  joinResp.HubNodeID,
		Name:       strings.TrimSpace(joinResp.HubName),
		Credential: joinResp.Credential,
	})
	if err != nil {
		return err
	}

	_, _ = fmt.Fprintf(stdout, "Paired with Hub %s\n", cleanHub)
	_, _ = fmt.Fprintf(stdout, "Peer ID:     %s\n", joinResp.PeerID)
	_, _ = fmt.Fprintf(stdout, "Peer Name:   %s\n", joinResp.Name)
	_, _ = fmt.Fprintf(stdout, "Credentials: %s (mode 0600)\n", cfgPath)
	return nil
}

func runPeerList(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("peer list", flag.ContinueOnError)
	fs.SetOutput(stderr)

	dataDir := fs.String("data-dir", defaultDataDir(), "Data directory containing zavod.sqlite")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: zavod peer list [--data-dir ~/.zavod-next]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	st, err := openStore(ctx, *dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	peers, err := st.ListPeers(ctx)
	if err != nil {
		return err
	}

	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "PEER_ID\tNAME\tROLE\tLAST_SEEN\tREVOKED")
	for _, p := range peers {
		lastSeen := "-"
		if p.LastSeenAt != nil {
			lastSeen = p.LastSeenAt.UTC().Format(time.RFC3339)
		}
		revoked := "-"
		if p.RevokedAt != nil {
			revoked = p.RevokedAt.UTC().Format(time.RFC3339)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", p.PeerID, p.Name, p.Role, lastSeen, revoked)
	}
	return tw.Flush()
}

func runPeerRevoke(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("peer revoke", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		dataDir   = fs.String("data-dir", defaultDataDir(), "Data directory containing zavod.sqlite")
		peerID    = fs.String("id", "", "Peer ID to revoke (can also be passed as positional argument)")
		hubURL    = fs.String("hub", "", "Optional running Hub URL to revoke via HTTP and drop live tunnel")
		serverURL = fs.String("server", "", "Alias for --hub")
		authToken = fs.String("auth-token", "", "Optional operator auth token for non-loopback Hub HTTP revoke")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: zavod peer revoke [--data-dir ~/.zavod-next] [--hub <url>] [--id <peer-id> | <peer-id>]")
		fs.PrintDefaults()
	}
	posArgs, err := parseInterspersedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	targetID := strings.TrimSpace(*peerID)
	if targetID == "" && len(posArgs) > 0 {
		targetID = strings.TrimSpace(posArgs[0])
	}
	if targetID == "" {
		return errors.New("peer ID is required (--id or positional argument)")
	}

	remoteURL := strings.TrimSpace(*hubURL)
	if remoteURL == "" {
		remoteURL = strings.TrimSpace(*serverURL)
	}
	if remoteURL != "" {
		if err := revokePeerViaHTTP(ctx, remoteURL, targetID, strings.TrimSpace(*authToken)); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "Revoked peer %s via %s\n", targetID, remoteURL)
		return nil
	}

	dir, err := expandDataDir(*dataDir)
	if err != nil {
		return err
	}
	var runtimeErr error
	if rt, rtErr := loadRuntimeInfo(dir); rtErr != nil {
		runtimeErr = rtErr
	} else if rt != nil && strings.TrimSpace(rt.BaseURL) != "" {
		if httpErr := revokePeerViaHTTP(ctx, rt.BaseURL, targetID, strings.TrimSpace(*authToken)); httpErr == nil {
			_, _ = fmt.Fprintf(stdout, "Revoked peer %s via %s\n", targetID, rt.BaseURL)
			return nil
		} else {
			var statusErr *httpStatusError
			if errors.As(httpErr, &statusErr) {
				return httpErr
			}
			runtimeErr = httpErr
		}
	}

	st, err := openStore(ctx, dir)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	if err := st.RevokePeer(ctx, targetID); err != nil {
		return err
	}

	locked, lockErr := isDataDirLocked(dir)
	if lockErr != nil {
		return fmt.Errorf("revoked peer %s in SQLite, but could not verify whether a live Hub is running: %w (pass --hub <url> or restart the Hub to terminate any active tunnel)", targetID, lockErr)
	}
	if locked {
		if runtimeErr != nil {
			return fmt.Errorf("revoked peer %s in SQLite, but could not reach the running Hub to immediately drop any live tunnel (%w); pass --hub <url> or restart the Hub", targetID, runtimeErr)
		}
		return fmt.Errorf("revoked peer %s in SQLite, but could not reach the running Hub (missing %s) to immediately drop any live tunnel; pass --hub <url> or restart the Hub", targetID, runtimeInfoFile)
	}

	_, _ = fmt.Fprintf(stdout, "Revoked peer %s\n", targetID)
	return nil
}

type httpStatusError struct {
	statusCode int
	status     string
	body       string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("hub rejected peer revoke (%s): %s", e.status, e.body)
}

func revokePeerViaHTTP(ctx context.Context, baseURL, peerID, authToken string) error {
	cleanBase, err := peer.ValidateHubHTTPURL(baseURL)
	if err != nil {
		return err
	}
	endpoint := cleanBase + "/api/peers/" + url.PathEscape(peerID)

	httpCtx, cancel := context.WithTimeout(ctx, cliHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(httpCtx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return fmt.Errorf("build revoke request: %w", err)
	}
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}

	resp, err := peer.WithoutRedirects(nil).Do(req)
	if err != nil {
		return fmt.Errorf("delete %s: %w", endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return &httpStatusError{
			statusCode: resp.StatusCode,
			status:     resp.Status,
			body:       strings.TrimSpace(string(body)),
		}
	}
	return nil
}

func parseInterspersedFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	cur := args
	for len(cur) > 0 {
		if cur[0] == "--" {
			positional = append(positional, cur[1:]...)
			break
		}
		if err := fs.Parse(cur); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		if len(cur) > len(rest) && cur[len(cur)-len(rest)-1] == "--" {
			positional = append(positional, rest...)
			break
		}
		positional = append(positional, rest[0])
		cur = rest[1:]
	}
	return positional, nil
}
