package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver"
	"github.com/kaktusss123/zavod-next/internal/driver/agy"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/driver/pi"
	drivertransport "github.com/kaktusss123/zavod-next/internal/driver/transport"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/forge"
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
	listen         string
	dataDir        string
	name           string
	role           domain.NodeRole
	hubURL         string
	peerToken      string
	trustedLAN     bool
	allowedOrigins []string
	codexBin       string
	agyBin         string
	piBin          string
}

type runtimeInfo struct {
	BaseURL    string `json:"baseURL"`
	ListenAddr string `json:"listenAddr"`
	PID        int    `json:"pid"`
}

type stringListFlag []string

func (f *stringListFlag) String() string {
	return strings.Join(*f, ",")
}

func (f *stringListFlag) Set(val string) error {
	for _, part := range strings.Split(val, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			*f = append(*f, trimmed)
		}
	}
	return nil
}

func runServe(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		listen         = fs.String("listen", defaultListenAddr, "HTTP listen address")
		dataDir        = fs.String("data-dir", defaultDataDir(), "Directory for SQLite database, workspaces, and peer.json")
		name           = fs.String("name", defaultHostname(), "Display name of this node")
		roleRaw        = fs.String("role", string(domain.NodeRoleLocal), "Node role: local, hub, or node")
		hubURL         = fs.String("hub", "", "Hub URL to connect outbound peer tunnel (overrides peer.json)")
		peerToken      = fs.String("peer-token", "", "Peer credential token for Hub tunnel (overrides peer.json)")
		trustedLAN     = fs.Bool("trusted-lan", false, "Allow non-loopback LAN/VPN access without operator login cookie")
		codexBin       = fs.String("codex-bin", "codex", "Path to codex CLI binary")
		agyBin         = fs.String("agy-bin", "agy", "Path to Antigravity CLI binary")
		piBin          = fs.String("pi-bin", "pi", "Path to Pi CLI binary")
		allowedOrigins stringListFlag
	)
	fs.Var(&allowedOrigins, "allowed-origin", "Additional allowed browser WebSocket origin (repeatable or comma-separated)")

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

	explicitHub := strings.TrimSpace(*hubURL)
	explicitToken := strings.TrimSpace(*peerToken)
	resolvedHub := explicitHub
	resolvedToken := explicitToken
	hasSavedPeer := false
	if saved, err := loadPeerConfig(dir); err != nil {
		return err
	} else if saved != nil {
		if strings.TrimSpace(saved.HubURL) != "" && strings.TrimSpace(saved.Credential) != "" {
			hasSavedPeer = true
		}
		if explicitHub != "" || explicitToken != "" {
			if resolvedHub == "" {
				resolvedHub = strings.TrimSpace(saved.HubURL)
			}
			if resolvedToken == "" {
				resolvedToken = strings.TrimSpace(saved.Credential)
			}
		}
	}

	if (resolvedHub == "") != (resolvedToken == "") {
		return errors.New("both --hub and --peer-token (or saved peer.json) are required to connect to a hub")
	}

	role, err := resolveNodeRole(*roleRaw, roleExplicit, resolvedHub != "" || hasSavedPeer)
	if err != nil {
		return err
	}

	opts := serveOptions{
		listen:         strings.TrimSpace(*listen),
		dataDir:        dir,
		name:           strings.TrimSpace(*name),
		role:           role,
		hubURL:         resolvedHub,
		peerToken:      resolvedToken,
		trustedLAN:     *trustedLAN,
		allowedOrigins: append([]string(nil), allowedOrigins...),
		codexBin:       strings.TrimSpace(*codexBin),
		agyBin:         strings.TrimSpace(*agyBin),
		piBin:          strings.TrimSpace(*piBin),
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

	dirLock, err := acquireDataDirLock(opts.dataDir)
	if err != nil {
		return err
	}
	defer func() {
		_ = dirLock.Release()
	}()

	st, err := store.Open(ctx, filepath.Join(opts.dataDir, sqliteDBFile))
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() {
		_ = st.Close()
	}()

	wsInspector := workspace.New(opts.dataDir)
	forgeClient, err := forge.NewClient(opts.dataDir)
	if err != nil {
		return fmt.Errorf("init forge client: %w", err)
	}
	reg := driver.NewDefaultRegistry(codex.Config{
		BinaryPath: opts.codexBin,
	}, agy.Config{BinaryPath: opts.agyBin}, pi.Config{BinaryPath: opts.piBin})
	drivers := make(map[string]domain.HarnessDriver, len(reg.Names()))
	for _, harness := range reg.Names() {
		if drv, gErr := reg.Get(harness); gErr == nil {
			drivers[harness] = drv
		}
	}

	eng, err := engine.New(engine.Config{
		DataDir:       opts.dataDir,
		NodeName:      opts.name,
		NodeRole:      opts.role,
		Store:         st,
		Workspace:     wsInspector,
		Forge:         forgeClient,
		Drivers:       drivers,
		ProcessKiller: &engine.UnixProcessKiller{IdentityFunc: drivertransport.InspectProcessIdentity},
		Logger:        logger,
	})
	if err != nil {
		return fmt.Errorf("create engine: %w", err)
	}
	if err := eng.Start(ctx); err != nil {
		return fmt.Errorf("start engine: %w", err)
	}

	srv, err := transport.NewServer(transport.Config{
		Engine:         eng,
		AuthStore:      st,
		StaticFS:       web.DistFS(),
		TrustedLAN:     opts.trustedLAN,
		AllowedOrigins: opts.allowedOrigins,
		Logger:         logger,
	})
	if err != nil {
		_ = eng.Shutdown(context.Background())
		return fmt.Errorf("create transport server: %w", err)
	}

	var cliOverride *peer.OutboundPeerConfig
	if opts.hubURL != "" && opts.peerToken != "" {
		cliOverride = &peer.OutboundPeerConfig{
			HubURL:     opts.hubURL,
			Credential: opts.peerToken,
		}
	}
	outboundMgr, err := peer.NewOutboundManager(peer.OutboundManagerConfig{
		DataDir:     opts.dataDir,
		Engine:      eng,
		Hub:         srv.PeerHub,
		CLIOverride: cliOverride,
		Logger:      logger,
	})
	if err != nil {
		_ = srv.Close()
		_ = eng.Shutdown(context.Background())
		return fmt.Errorf("create outbound peer manager: %w", err)
	}
	srv.SetOutboundManager(outboundMgr)

	ln, err := net.Listen("tcp", opts.listen)
	if err != nil {
		_ = outboundMgr.Close()
		_ = srv.Close()
		_ = eng.Shutdown(context.Background())
		return fmt.Errorf("listen %q: %w", opts.listen, err)
	}

	rtPath, err := saveRuntimeInfo(opts.dataDir, runtimeInfo{
		BaseURL:    runtimeBaseURL(ln.Addr().String()),
		ListenAddr: ln.Addr().String(),
		PID:        os.Getpid(),
	})
	if err != nil {
		_ = ln.Close()
		_ = outboundMgr.Close()
		_ = srv.Close()
		_ = eng.Shutdown(context.Background())
		return fmt.Errorf("write runtime info: %w", err)
	}
	defer func() {
		_ = os.Remove(rtPath)
	}()

	httpServer := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: serveReadHeaderTimeout,
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	if err := outboundMgr.Start(runCtx); err != nil {
		_ = ln.Close()
		_ = outboundMgr.Close()
		_ = srv.Close()
		_ = eng.Shutdown(context.Background())
		return fmt.Errorf("start outbound peer manager: %w", err)
	}

	if err := srv.RecoverPeerCommands(runCtx); err != nil {
		_ = ln.Close()
		_ = outboundMgr.Close()
		_ = srv.Close()
		_ = eng.Shutdown(context.Background())
		return fmt.Errorf("recover peer commands: %w", err)
	}

	info, _ := eng.NodeActivity(ctx)
	_, _ = fmt.Fprintf(stdout, "zavod listening on http://%s (node=%s name=%s role=%s)\n",
		ln.Addr().String(), info.NodeID, info.Name, opts.role)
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
	_ = outboundMgr.Close()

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

func runtimeBaseURL(listenAddr string) string {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "http://" + listenAddr
	}
	ip := net.ParseIP(host)
	if host == "" || host == "0.0.0.0" || host == "::" || (ip != nil && ip.IsUnspecified()) {
		return "http://" + net.JoinHostPort("127.0.0.1", port)
	}
	return "http://" + listenAddr
}

func saveRuntimeInfo(dataDir string, info runtimeInfo) (string, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", fmt.Errorf("create data directory %q: %w", dataDir, err)
	}
	raw, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal runtime info: %w", err)
	}
	raw = append(raw, '\n')

	target := filepath.Join(dataDir, runtimeInfoFile)
	tmp, err := os.CreateTemp(dataDir, ".runtime-*.json")
	if err != nil {
		return "", fmt.Errorf("create temp runtime info: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("chmod temp runtime info: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write temp runtime info: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close temp runtime info: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return "", fmt.Errorf("rename runtime info to %s: %w", target, err)
	}
	cleanup = false
	if err := os.Chmod(target, 0o600); err != nil {
		return "", fmt.Errorf("chmod %s: %w", target, err)
	}
	return target, nil
}

func loadRuntimeInfo(dataDir string) (*runtimeInfo, error) {
	path := filepath.Join(dataDir, runtimeInfoFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var info runtimeInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &info, nil
}
