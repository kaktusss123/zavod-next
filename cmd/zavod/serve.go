package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/atlassian"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver"
	"github.com/kaktusss123/zavod-next/internal/driver/agy"
	"github.com/kaktusss123/zavod-next/internal/driver/claude"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/driver/pi"
	drivertransport "github.com/kaktusss123/zavod-next/internal/driver/transport"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/forge"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
	"github.com/kaktusss123/zavod-next/internal/transport/peertls"
	"github.com/kaktusss123/zavod-next/internal/updater"
	"github.com/kaktusss123/zavod-next/internal/workspace"
	"github.com/kaktusss123/zavod-next/internal/zavodmcp"
	"github.com/kaktusss123/zavod-next/web"
)

const (
	serveReadHeaderTimeout = 10 * time.Second
	serveShutdownTimeout   = 10 * time.Second
)

type serveOptions struct {
	peerListen        string
	tlsListen         string
	tlsCert           string
	tlsKey            string
	publicURL         string
	listen            string
	dataDir           string
	name              string
	role              domain.NodeRole
	hubURL            string
	peerToken         string
	trustedLAN        bool
	allowedOrigins    []string
	codexBin          string
	agyBin            string
	piBin             string
	claudeBin         string
	idleTimeout       time.Duration
	coldArchiveAge    time.Duration
	coldArchiveAgeSet bool
	shareCodex        bool
	updateRepo        string
	execPath          string
	updaterConfig     func(*updater.Config)
	beforeEngineStart func(dataDir string)
}

type runtimeInfo struct {
	MCPSocket  string                        `json:"mcpSocket,omitempty"`
	Direct     *transport.DirectPeerEndpoint `json:"direct,omitempty"`
	BaseURL    string                        `json:"baseURL"`
	ListenAddr string                        `json:"listenAddr"`
	PID        int                           `json:"pid"`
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

	defaultUpdateRepo := strings.TrimSpace(os.Getenv("ZAVOD_REPO"))
	if defaultUpdateRepo == "" {
		defaultUpdateRepo = updater.DefaultRepo
	}

	var (
		listen         = fs.String("listen", defaultListenAddr, "HTTP loopback listen address")
		peerListen     = fs.String("peer-listen", "", "Optional node-only TLS listener on a reachable IP:port, e.g. 192.168.1.10:7444")
		tlsListen      = fs.String("tls-listen", "", "Optional HTTPS listen address (host:port)")
		tlsCert        = fs.String("tls-cert", "", "HTTPS certificate chain (PEM)")
		tlsKey         = fs.String("tls-key", "", "HTTPS private key (PEM)")
		publicURL      = fs.String("public-url", "", "HTTPS origin used for browser pairing, e.g. https://zavod.example")
		dataDir        = fs.String("data-dir", defaultDataDir(), "Directory for SQLite database, workspaces, and peer.json")
		name           = fs.String("name", defaultHostname(), "Display name of this node")
		roleRaw        = fs.String("role", string(domain.NodeRoleLocal), "Node role: local, hub, or node")
		hubURL         = fs.String("hub", "", "Hub URL to connect outbound peer tunnel (overrides peer.json)")
		peerToken      = fs.String("peer-token", "", "Peer credential token for Hub tunnel (overrides peer.json)")
		trustedLAN     = fs.Bool("trusted-lan", false, "Deprecated: has no effect on HTTPS")
		codexBin       = fs.String("codex-bin", "codex", "Path to codex CLI binary")
		agyBin         = fs.String("agy-bin", "agy", "Path to Antigravity CLI binary")
		shareCodex     = fs.Bool("share-codex-app-server", false, "Share a Codex app-server across compatible sessions of a single project")
		idleTimeout    = fs.Duration("harness-idle-timeout", engine.DefaultHarnessIdleTimeout, "Release idle harnesses after this duration (0 disables timeout, archive still releases)")
		coldArchiveAge = fs.Duration("cold-archive-age", store.DefaultColdArchiveAge, "Compact archived sessions' read/bash tool outputs after this duration (0 disables)")
		piBin          = fs.String("pi-bin", "pi", "Path to Pi CLI binary")
		claudeBin      = fs.String("claude-bin", "claude", "Path to Claude Code CLI binary")
		updateRepo     = fs.String("update-repo", defaultUpdateRepo, "GitHub repository (owner/name) for update checks and self-updates")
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
	if *idleTimeout < 0 {
		return fmt.Errorf("--harness-idle-timeout cannot be negative")
	}
	if *coldArchiveAge < 0 {
		return fmt.Errorf("--cold-archive-age cannot be negative")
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
				if saved.Pin != "" && strings.TrimRight(resolvedHub, "/") != strings.TrimRight(saved.HubURL, "/") {
					return errors.New("cannot reuse a direct peer credential at another address; pair again with a new invitation")
				}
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

	execPath, _ := os.Executable()

	opts := serveOptions{
		peerListen:        strings.TrimSpace(*peerListen),
		tlsListen:         strings.TrimSpace(*tlsListen),
		tlsCert:           *tlsCert,
		tlsKey:            *tlsKey,
		publicURL:         strings.TrimSpace(*publicURL),
		listen:            strings.TrimSpace(*listen),
		dataDir:           dir,
		name:              strings.TrimSpace(*name),
		role:              role,
		hubURL:            resolvedHub,
		peerToken:         resolvedToken,
		trustedLAN:        *trustedLAN,
		allowedOrigins:    append([]string(nil), allowedOrigins...),
		codexBin:          strings.TrimSpace(*codexBin),
		agyBin:            strings.TrimSpace(*agyBin),
		piBin:             strings.TrimSpace(*piBin),
		claudeBin:         strings.TrimSpace(*claudeBin),
		idleTimeout:       *idleTimeout,
		coldArchiveAge:    *coldArchiveAge,
		coldArchiveAgeSet: true,
		shareCodex:        *shareCodex,
		updateRepo:        strings.TrimSpace(*updateRepo),
		execPath:          execPath,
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

func (opts serveOptions) directListener() (net.Listener, *transport.DirectPeerEndpoint, error) {
	cfg, pin, err := peertls.Server(opts.dataDir)
	if err != nil {
		return nil, nil, err
	}
	listener, err := tls.Listen("tcp", opts.peerListen, cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("listen for direct peers: %w", err)
	}
	return listener, &transport.DirectPeerEndpoint{URL: "https://" + listener.Addr().String(), Pin: pin}, nil
}

func (opts serveOptions) listeners() ([]net.Listener, error) {
	if opts.peerListen != "" {
		addr, err := netip.ParseAddrPort(opts.peerListen)
		ip := addr.Addr().Unmap()
		if err != nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Zone() != "" {
			return nil, errors.New("--peer-listen requires a specific IP and port reachable by the other node")
		}
	}
	host, _, err := net.SplitHostPort(opts.listen)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("--listen requires a loopback IP and port; migrate network access to --tls-listen, --tls-cert and --tls-key")
	}
	if opts.tlsListen == "" && (opts.tlsCert != "" || opts.tlsKey != "" || opts.publicURL != "") {
		return nil, errors.New("--tls-listen is required for HTTPS and --public-url")
	}
	if opts.publicURL != "" {
		u, err := url.Parse(opts.publicURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.EscapedPath() != "/") || strings.ContainsAny(opts.publicURL, "?#") {
			return nil, errors.New("--public-url must be an HTTPS origin without credentials, path, query or fragment")
		}
	}
	var cert tls.Certificate
	if opts.tlsListen != "" {
		if opts.tlsCert == "" || opts.tlsKey == "" {
			return nil, errors.New("--tls-listen requires --tls-cert and --tls-key")
		}
		cert, err = tls.LoadX509KeyPair(opts.tlsCert, opts.tlsKey)
		if err != nil {
			return nil, fmt.Errorf("load HTTPS certificate: %w", err)
		}
	}
	local, err := net.Listen("tcp", opts.listen)
	if err != nil {
		return nil, fmt.Errorf("listen %q: %w", opts.listen, err)
	}
	if opts.tlsListen == "" {
		return []net.Listener{local}, nil
	}
	secure, err := tls.Listen("tcp", opts.tlsListen, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		_ = local.Close()
		return nil, fmt.Errorf("listen HTTPS %q: %w", opts.tlsListen, err)
	}
	return []net.Listener{local, secure}, nil
}

func serve(
	ctx context.Context,
	opts serveOptions,
	stdout, stderr io.Writer,
	onReady func(addr string),
) error {
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	// Reject incompatible service flags before touching the database so an
	// unattended updater can restore the old binary and unit together.
	listeners, err := opts.listeners()
	if err != nil {
		return err
	}
	for _, ln := range listeners {
		defer func() { _ = ln.Close() }()
	}
	ln := listeners[0]

	dirLock, err := acquireDataDirLock(opts.dataDir)
	if err != nil {
		return err
	}
	defer func() {
		_ = dirLock.Release()
	}()

	var direct *transport.DirectPeerEndpoint
	var directLn net.Listener
	if opts.peerListen != "" {
		directLn, direct, err = opts.directListener()
		if err != nil {
			return err
		}
		defer func() { _ = directLn.Close() }()
	}

	st, err := store.Open(ctx, filepath.Join(opts.dataDir, sqliteDBFile))
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() {
		_ = st.Close()
	}()

	wsInspector := workspace.New(opts.dataDir)
	forgeClient, err := forge.NewClient(opts.dataDir, forge.WithLogger(logger))
	if err != nil {
		return fmt.Errorf("init forge client: %w", err)
	}
	reg := driver.NewDefaultRegistry(codex.Config{
		BinaryPath:     opts.codexBin,
		ShareAppServer: opts.shareCodex,
	}, agy.Config{BinaryPath: opts.agyBin}, pi.Config{BinaryPath: opts.piBin}, claude.Config{BinaryPath: opts.claudeBin})
	drivers := make(map[string]domain.HarnessDriver, len(reg.Names()))
	for _, harness := range reg.Names() {
		if drv, gErr := reg.Get(harness); gErr == nil {
			drivers[harness] = drv
		}
	}

	execPath := strings.TrimSpace(opts.execPath)
	if execPath == "" {
		execPath, _ = os.Executable()
	}
	updCfg := updater.Config{
		Repo:              opts.updateRepo,
		DataDir:           opts.dataDir,
		ExecPath:          execPath,
		ActivityFunc:      st.CountUpdateActivity,
		SchemaVersionFunc: st.CurrentSchemaVersion,
		Logger:            logger,
	}
	if opts.updaterConfig != nil {
		opts.updaterConfig(&updCfg)
	}
	upd := updater.New(updCfg)
	defer func() {
		_ = upd.Close()
	}()

	atlassianService := atlassian.New(opts.dataDir, nil)
	var atlassianSettings domain.AtlassianSettings = atlassianService

	coldAge := opts.coldArchiveAge
	if !opts.coldArchiveAgeSet && coldAge == 0 {
		coldAge = store.DefaultColdArchiveAge
	}
	codexDrv, _ := drivers[codex.HarnessName].(*codex.Driver)

	eng, err := engine.New(engine.Config{
		Atlassian:     atlassianSettings,
		DataDir:       opts.dataDir,
		NodeName:      opts.name,
		NodeRole:      opts.role,
		Store:         st,
		Workspace:     wsInspector,
		Forge:         forgeClient,
		Updater:       upd,
		Drivers:       drivers,
		ProcessKiller: &engine.UnixProcessKiller{IdentityFunc: drivertransport.InspectProcessIdentity},
		Logger:        logger,

		HarnessIdleTimeout:         opts.idleTimeout,
		DefaultShareCodexAppServer: opts.shareCodex,
		DefaultColdArchiveAge:      coldAge,
		DefaultColdArchiveAgeSet:   true,
		OnNodeSettingsApplied: func(s domain.NodeSettings) {
			shareCodex := opts.shareCodex
			if s.Runtime != nil && s.Runtime.ShareCodexAppServer != nil {
				shareCodex = *s.Runtime.ShareCodexAppServer
			}
			if codexDrv != nil {
				codexDrv.SetShareAppServer(shareCodex)
			}

			effectiveColdAge := coldAge
			if s.Runtime != nil && s.Runtime.ColdArchiveAgeDays != nil {
				effectiveColdAge = time.Duration(*s.Runtime.ColdArchiveAgeDays) * 24 * time.Hour
			}
			st.SetColdArchiveAge(effectiveColdAge)

			var projectRoots []string
			var cloneTargetDir string
			if s.Workspace != nil {
				projectRoots = s.Workspace.ProjectRoots
				cloneTargetDir = s.Workspace.CloneTargetDir
			}
			wsInspector.SetProjectSettings(projectRoots, cloneTargetDir)

			autoCheck := true
			if s.Updates != nil && s.Updates.AutoCheck != nil {
				autoCheck = *s.Updates.AutoCheck
			}
			upd.SetAutoCheckEnabled(autoCheck)
		},
	})
	if err != nil {
		return fmt.Errorf("create engine: %w", err)
	}
	upd.SetActivityFunc(eng.CountUpdateActivity)

	srv, err := transport.NewServer(transport.Config{
		Engine:         eng,
		AuthStore:      st,
		StaticFS:       web.DistFS(),
		PublicURL:      strings.TrimSuffix(opts.publicURL, "/"),
		DirectPeer:     direct,
		TrustedLAN:     opts.trustedLAN,
		AllowedOrigins: opts.allowedOrigins,
		Logger:         logger,
	})
	if err != nil {
		return fmt.Errorf("create transport server: %w", err)
	}

	var socket string
	bridge, err := zavodmcp.Listen(atlassianService, st.GetSession)
	if err != nil {
		logger.Warn("Zavod MCP bridge unavailable", "err", err)
	} else {
		bridge.SetRouter(srv.NodeRouter)
		bridge.SetSubagentCoordinator(srv.Subagents)
		bridge.SetSessionAccessModeFunc(eng.MCPSessionAccessMode)
		defer bridge.Close()
		socket = bridge.Path
	}

	// Engine startup may resume a session and launch its MCP process, so the MCP bridge
	// (with PeerHub and NodeRouter attached) and runtime.json must be ready first.
	rtPath, err := saveRuntimeInfo(opts.dataDir, runtimeInfo{
		MCPSocket:  socket,
		Direct:     direct,
		BaseURL:    runtimeBaseURL(ln.Addr().String()),
		ListenAddr: ln.Addr().String(),
		PID:        os.Getpid(),
	})
	if err != nil {
		_ = srv.Close()
		return fmt.Errorf("write runtime info: %w", err)
	}
	defer func() {
		_ = os.Remove(rtPath)
	}()

	if opts.beforeEngineStart != nil {
		opts.beforeEngineStart(opts.dataDir)
	}

	if err := eng.Start(ctx); err != nil {
		_ = srv.Close()
		return fmt.Errorf("start engine: %w", err)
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

	httpServer := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: serveReadHeaderTimeout,
	}

	serveCtx, cancelServe := context.WithCancel(ctx)
	defer cancelServe()

	var (
		restartPlanMu      sync.Mutex
		pendingRestartPlan *updater.RestartPlan
	)
	upd.SetOnRestartReady(func(rCtx context.Context, plan *updater.RestartPlan) error {
		if prepErr := eng.PrepareUpdateRestart(rCtx, plan.TargetRelease.Commit); prepErr != nil {
			logger.Warn("prepare update restart failed", "err", prepErr)
			return prepErr
		}
		restartPlanMu.Lock()
		pendingRestartPlan = plan
		restartPlanMu.Unlock()
		cancelServe()
		return nil
	})

	runCtx, cancelRun := context.WithCancel(serveCtx)
	defer cancelRun()

	if err := outboundMgr.Start(runCtx); err != nil {
		_ = outboundMgr.Close()
		_ = srv.Close()
		_ = eng.Shutdown(context.Background())
		return fmt.Errorf("start outbound peer manager: %w", err)
	}

	if err := srv.RecoverPeerCommands(runCtx); err != nil {
		_ = outboundMgr.Close()
		_ = srv.Close()
		_ = eng.Shutdown(context.Background())
		return fmt.Errorf("recover peer commands: %w", err)
	}

	if err := srv.StartSubagents(runCtx); err != nil {
		_ = outboundMgr.Close()
		_ = srv.Close()
		_ = eng.Shutdown(context.Background())
		return fmt.Errorf("start subagent coordinator: %w", err)
	}

	upd.Start(runCtx)

	st.StartBackgroundStorageMaintenance(runCtx, store.StorageMaintenanceConfig{
		ColdArchiveAge:  coldAge,
		IdleVacuumDelay: store.DefaultIdleVacuumDelay,
		NodeIdleCheck:   eng.IsIdleForStorageMaintenance,
	})

	info, _ := eng.NodeActivity(ctx)
	_, _ = fmt.Fprintf(stdout, "zavod listening on http://%s (node=%s name=%s role=%s)\n",
		ln.Addr().String(), info.NodeID, info.Name, opts.role)
	if len(listeners) > 1 {
		_, _ = fmt.Fprintf(stdout, "zavod listening on https://%s\n", listeners[1].Addr())
	}
	if direct != nil {
		_, _ = fmt.Fprintf(stdout, "zavod direct peers listening on %s\n", direct.URL)
	}
	if opts.hubURL != "" {
		_, _ = fmt.Fprintf(stdout, "peer tunnel target: %s\n", opts.hubURL)
	}
	if onReady != nil {
		onReady(ln.Addr().String())
	}

	// Warm driver model catalogs asynchronously so initial /api/nodes does not wait on cold CLI probes.
	go func() {
		_, _ = eng.NodeInfo(runCtx)
	}()

	serveErrCh := make(chan error, len(listeners)+1)
	remaining := len(listeners)
	var peerServer *http.Server
	if directLn != nil {
		peerServer = &http.Server{Handler: srv.PeerOnly, ReadHeaderTimeout: serveReadHeaderTimeout}
		remaining++
		go func() { serveErrCh <- peerServer.Serve(directLn) }()
	}
	for _, listener := range listeners {
		go func() { serveErrCh <- httpServer.Serve(listener) }()
	}

	var shutdownErrs []error
	select {
	case <-serveCtx.Done():
	case serveErr := <-serveErrCh:
		remaining--
		if !errors.Is(serveErr, http.ErrServerClosed) {
			shutdownErrs = append(shutdownErrs, serveErr)
		}
	}

	cancelRun()
	_ = upd.Close()
	_ = outboundMgr.Close()

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), serveShutdownTimeout)
	defer cancelShutdown()

	if peerServer != nil {
		if err := peerServer.Shutdown(shutdownCtx); err != nil {
			shutdownErrs = append(shutdownErrs, fmt.Errorf("direct peer shutdown: %w", err))
		}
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
	for range remaining {
		if err := <-serveErrCh; !errors.Is(err, http.ErrServerClosed) {
			shutdownErrs = append(shutdownErrs, err)
		}
	}

	restartPlanMu.Lock()
	plan := pendingRestartPlan
	restartPlanMu.Unlock()
	if plan != nil {
		if ctx.Err() != nil {
			plan.Cleanup()
			return errors.Join(shutdownErrs...)
		}
		if len(shutdownErrs) > 0 {
			logger.Warn("errors during update restart teardown", "err", errors.Join(shutdownErrs...))
		}
		return &restartForUpdateError{plan: plan}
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
