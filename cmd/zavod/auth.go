package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/transport/auth"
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

	parsed, err := url.Parse(strings.TrimSpace(*baseURL))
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

	st, err := openStore(ctx, *dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	if err := st.RevokeAuthSession(ctx, targetID); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "Revoked auth session %s\n", targetID)
	return nil
}
