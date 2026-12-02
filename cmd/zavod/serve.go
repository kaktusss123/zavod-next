package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
	"github.com/kaktusss123/zavod-next/internal/workspace"
	"github.com/kaktusss123/zavod-next/web"
)

const (
	serveReadHeaderTimeout = 10 * time.Second
	serveShutdownTimeout   = 10 * time.Second
)

type serveOptions struct {
	listen     string
	dataDir    string
	name       string
	role       domain.NodeRole
	hubURL     string
	peerToken  string
	trustedLAN bool
	codexBin   string
}

func runServe(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		listen     = fs.String("listen", defaultListenAddr, "HTTP listen address")
		dataDir    = fs.String("data-dir", defaultDataDir(), "Directory for SQLite database, workspaces, and peer.json")
		name       = fs.String("name", defaultHostname(), "Display name of this node")
		roleRaw    = fs.String("role", string(domain.NodeRoleLocal), "Node role: local, hub, or node")
		hubURL     = fs.String("hub", "", "Hub URL to connect outbound peer tunnel (overrides peer.json)")
		peerToken  = fs.String("peer-token", "", "Peer credential token for Hub tunnel (overrides peer.json)")
		trustedLAN = fs.Bool("trusted-lan", false, "Allow non-loopback LAN/VPN access without operator login cookie")
		codexBin   = fs.String("codex-bin", "codex", "Path to codex CLI binary")
	)

	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: zavod serve [flags]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	roleExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "role" {
			roleExplicit = true
		}
	})

	dir, err := expandDataDir(*dataDir)
	if err != nil {
		return err
	}

	resolvedHub := strings.TrimSpace(*hubURL)
	resolvedToken := strings.TrimSpace(*peerToken)
	if saved, err := loadPeerConfig(dir); err != nil {
		return err
	} else if saved != nil {
		if resolvedHub == "" {
			resolvedHub = strings.TrimSpace(saved.HubURL)
		}
		if resolvedToken == "" {
			resolvedToken = strings.TrimSpace(saved.Credential)
		}
	}

	if (resolvedHub == "") != (resolvedToken == "") {
		return errors.New("both --hub and --peer-token (or saved peer.json) are required to connect to a hub")
	}

	role, err := resolveNodeRole(*roleRaw, roleExplicit, resolvedHub != "")
	if err != nil {
		return err
	}

	opts := serveOptions{
		listen:     strings.TrimSpace(*listen),
		dataDir:    dir,
		name:       strings.TrimSpace(*name),
		role:       role,
		hubURL:     resolvedHub,
		peerToken:  resolvedToken,
		trustedLAN: *trustedLAN,
		codexBin:   strings.TrimSpace(*codexBin),
	}
	return serve(ctx, opts, stdout, stderr, nil)
}

func resolveNodeRole(raw string, explicit bool, hasHub bool) (domain.NodeRole, error) {
	if !explicit && hasHub {
		return domain.NodeRoleNode, nil
	}
	switch domain.NodeRole(strings.TrimSpace(raw)) {
	case domain.NodeRoleLocal:
		return domain.NodeRoleLocal, nil
	case domain.NodeRoleHub:
		return domain.NodeRoleHub, nil
	case domain.NodeRoleNode:
		return domain.NodeRoleNode, nil
	default:
		return "", fmt.Errorf("invalid --role %q (expected local, hub, or node)", raw)
	}
}

func serve(
	ctx context.Context,
	opts serveOptions,
	stdout, stderr io.Writer,
	onReady func(addr string),
) error {
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	st, err := store.Open(ctx, filepath.Join(opts.dataDir, sqliteDBFile))
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() {
		_ = st.Close()
	}()

	wsInspector := workspace.New(opts.dataDir)
	reg := driver.NewDefaultRegistry(codex.Config{
		BinaryPath: opts.codexBin,
	})
	drivers := make(map[string]domain.HarnessDriver, len(reg.Names()))
	for _, harness := range reg.Names() {
		if drv, gErr := reg.Get(harness); gErr == nil {
			drivers[harness] = drv
		}
	}

	eng, err := engine.New(engine.Config{
		NodeName:  opts.name,
		NodeRole:  opts.role,
		Store:     st,
		Workspace: wsInspector,
		Drivers:   drivers,
		Logger:    logger,
	})
	if err != nil {
		return fmt.Errorf("create engine: %w", err)
	}
	if err := eng.Start(ctx); err != nil {
		return fmt.Errorf("start engine: %w", err)
	}

	srv, err := transport.NewServer(transport.Config{
		Engine:     eng,
		AuthStore:  st,
		StaticFS:   web.DistFS(),
		TrustedLAN: opts.trustedLAN,
		Logger:     logger,
	})
	if err != nil {
		_ = eng.Shutdown(context.Background())
		return fmt.Errorf("create transport server: %w", err)
	}

	var peerClient *peer.Client
	if opts.hubURL != "" && opts.peerToken != "" {
		peerClient, err = peer.NewClient(peer.ClientConfig{
			HubURL:     opts.hubURL,
			Credential: opts.peerToken,
			Engine:     eng,
			Logger:     logger,
		})
		if err != nil {
			_ = srv.Close()
			_ = eng.Shutdown(context.Background())
			return fmt.Errorf("create peer client: %w", err)
		}
	}

	ln, err := net.Listen("tcp", opts.listen)
	if err != nil {
		_ = srv.Close()
		_ = eng.Shutdown(context.Background())
		return fmt.Errorf("listen %q: %w", opts.listen, err)
	}

	httpServer := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: serveReadHeaderTimeout,
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	var peerWG sync.WaitGroup
	if peerClient != nil {
		peerWG.Add(1)
		go func() {
			defer peerWG.Done()
			if runErr := peerClient.Run(runCtx); runErr != nil && !errors.Is(runErr, context.Canceled) {
				logger.Warn("peer client stopped", "error", runErr)
			}
		}()
	}

	info, _ := eng.NodeInfo(ctx)
	_, _ = fmt.Fprintf(stdout, "zavod listening on http://%s (node=%s name=%s role=%s)\n",
		ln.Addr().String(), info.NodeID, info.Name, info.Role)
	if opts.hubURL != "" {
		_, _ = fmt.Fprintf(stdout, "peer tunnel target: %s\n", opts.hubURL)
	}
	if onReady != nil {
		onReady(ln.Addr().String())
	}

	serveErrCh := make(chan error, 1)
	go func() {
		if err := httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErrCh <- err
			return
		}
		serveErrCh <- nil
	}()

	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-serveErrCh:
	}

	cancelRun()
	peerWG.Wait()

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), serveShutdownTimeout)
	defer cancelShutdown()

	var shutdownErrs []error
	if serveErr != nil {
		shutdownErrs = append(shutdownErrs, serveErr)
	}
	if err := httpServer.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		shutdownErrs = append(shutdownErrs, fmt.Errorf("http shutdown: %w", err))
	}
	if err := srv.Close(); err != nil {
		shutdownErrs = append(shutdownErrs, fmt.Errorf("transport close: %w", err))
	}
	if err := eng.Shutdown(shutdownCtx); err != nil {
		shutdownErrs = append(shutdownErrs, fmt.Errorf("engine shutdown: %w", err))
	}
	if serveErr == nil {
		if err := <-serveErrCh; err != nil {
			shutdownErrs = append(shutdownErrs, err)
		}
	}

	return errors.Join(shutdownErrs...)
}
