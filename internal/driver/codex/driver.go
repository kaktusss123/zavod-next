package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

var (
	_ domain.HarnessDriver             = (*Driver)(nil)
	_ domain.ConfigurableHarnessDriver = (*Driver)(nil)
	_ domain.LiveCapabilitiesDriver    = (*Driver)(nil)
)

// Driver implements domain.HarnessDriver for the Codex CLI app-server protocol.
type Driver struct {
	cfg            Config
	launchMu       sync.RWMutex
	shareAppServer bool
	servers        map[serverKey]*appServer
	launchSpec     domain.HarnessLaunchSpec
	closeTransport func(context.Context, *transport.JsonRpcStdioTransport) error
	catalogCache   *transport.CatalogCache[modelCatalog]
}

func (d *Driver) closeTr(ctx context.Context, tr *transport.JsonRpcStdioTransport) error {
	if d.closeTransport != nil {
		return d.closeTransport(ctx, tr)
	}
	return tr.Close(ctx)
}

// New constructs a Codex HarnessDriver with the provided configuration.
func New(cfg Config) *Driver {
	cfg = cfg.withDefaults()
	cfg.ExtraEnv = maps.Clone(cfg.ExtraEnv)
	cfg.BaseArgs = slices.Clone(cfg.BaseArgs)
	cfg.ExtraArgs = slices.Clone(cfg.ExtraArgs)
	d := &Driver{cfg: cfg, shareAppServer: cfg.ShareAppServer}
	d.catalogCache = d.newCatalogCache()
	return d
}

// Name returns the canonical harness identifier ("codex").
func (*Driver) Name() string {
	return HarnessName
}

// DefaultBinary returns the configured default Codex executable path.
func (d *Driver) DefaultBinary() string {
	return d.cfg.BinaryPath
}

// ApplyLaunchSpec updates the runtime launch wrapper/env spec and invalidates the model cache.
func (d *Driver) ApplyLaunchSpec(spec domain.HarnessLaunchSpec) {
	d.launchMu.Lock()
	d.launchSpec = spec.Clone()
	clear(d.servers)
	d.launchMu.Unlock()
	d.catalogCache.Invalidate()
}

// SetShareAppServer toggles shared Codex app-server reuse for future session launches.
// When disabled, pooled servers are removed from the registry so new sessions start
// isolated while already-running shared sessions drain safely.
func (d *Driver) SetShareAppServer(enabled bool) {
	d.launchMu.Lock()
	prev := d.shareAppServer
	d.shareAppServer = enabled
	if prev && !enabled {
		clear(d.servers)
	}
	d.launchMu.Unlock()
}

// SetCapabilitiesObserver registers a callback invoked whenever visible capabilities change.
func (d *Driver) SetCapabilitiesObserver(fn func()) {
	d.catalogCache.SetOnChange(fn)
}

// Close stops background capability recovery timers and probes cleanly.
func (d *Driver) Close() {
	d.catalogCache.Close()
}

func (d *Driver) currentLaunchSpec() domain.HarnessLaunchSpec {
	d.launchMu.RLock()
	spec := d.launchSpec.Clone()
	d.launchMu.RUnlock()
	return spec
}

func (d *Driver) currentLaunchState() (domain.HarnessLaunchSpec, bool) {
	d.launchMu.RLock()
	spec := d.launchSpec.Clone()
	share := d.shareAppServer
	d.launchMu.RUnlock()
	return spec, share
}

func (d *Driver) baseTransportConfig() transport.Config {
	return d.transportConfig(d.currentLaunchSpec())
}

func (d *Driver) transportConfig(launch domain.HarnessLaunchSpec) transport.Config {
	binary, args, extraEnv := transport.ResolveLaunch(d.cfg.BinaryPath, d.cfg.commandArgs(), d.cfg.ExtraEnv, launch)
	return transport.Config{
		Binary:             binary,
		Args:               args,
		AllowedEnvPrefixes: []string{"CODEX_", "OPENAI_"},
		ExtraEnv:           extraEnv,
		MaxFrameBytes:      d.cfg.MaxFrameBytes,
		MaxWriteFrameBytes: d.cfg.MaxWriteFrameBytes,
		CloseOnFrameError:  true,
		CloseGrace:         d.cfg.CloseGrace,
	}
}

// Capabilities reports the real capabilities of the Codex app-server driver.
func (d *Driver) Capabilities(ctx context.Context) (domain.Capabilities, error) {
	return d.buildCapabilities(d.resolveCatalog(ctx, false)), nil
}

// RefreshCapabilities bypasses cache TTL and probes codex app-server live.
func (d *Driver) RefreshCapabilities(ctx context.Context) (domain.Capabilities, error) {
	return d.buildCapabilities(d.resolveCatalog(ctx, true)), nil
}

func (d *Driver) buildCapabilities(cat modelCatalog) domain.Capabilities {
	return domain.Capabilities{
		Availability:          cat.availability,
		Harness:               HarnessName,
		SupportsSteer:         true,
		SupportsThinking:      true,
		SupportsNativeResume:  true,
		SupportsSubagents:     true,
		DialogAnswerMode:      domain.DialogAckModeWrittenToStdin,
		Models:                cat.models,
		PermissionModes:       cat.modes,
		PermissionModeKinds:   permissionModeKinds(cat.modes),
		DefaultModelID:        cat.defaultModelID,
		DefaultThinkingLevel:  cat.defaultThinkingLevel,
		DefaultServiceTier:    cat.defaultServiceTier,
		DefaultPermissionMode: cat.defaultPermissionMode,
	}
}

// Codex thread, model and turn IDs read from the CLI are limited independently
// of the configured model and native session ID, which can be sized as-is.
const maxNativeInputIDBytes = 256

// CheckInputSize returns a per-attachment check to run on trusted metadata
// before reading any inline bytes.
func (d *Driver) CheckInputSize(text string, hasAttachments bool, spec domain.LaunchSpec, mode domain.InputMode) (func(domain.AttachmentRef) error, error) {
	// The CLI can assign these IDs when launch or a turn starts. '<' encodes
	// as six bytes in a JSON string and is a worst case per raw byte.
	nativeID := strings.Repeat("<", maxNativeInputIDBytes)
	items := []userInput{}
	var params any
	method := "turn/start"
	if mode == domain.InputModeSteer {
		method = "turn/steer"
		params = turnSteerParams{
			ThreadID: nativeID, ClientUserMessageID: nativeID, Input: items, ExpectedTurnID: nativeID,
		}
	} else {
		params = newTurnStartParams(spec, items, nativeID, nativeID, nativeID)
	}
	budget, err := newInputFrameBudget(method, params, d.cfg.MaxWriteFrameBytes)
	if err != nil {
		return nil, err
	}
	if text != "" || !hasAttachments {
		if err := budget.add(textUserInput(text), 0, 0); err != nil {
			return nil, err
		}
	}
	return func(att domain.AttachmentRef) error {
		item, encodedSize, err := attachmentUserInput(att, spec.WorkspaceDir)
		if err != nil || item.Type == "" {
			return err
		}
		var rawImageBytes int64
		if att.IsImage() {
			rawImageBytes = att.SizeBytes
		}
		return budget.add(item, encodedSize, rawImageBytes)
	}, nil
}

// Start records the process lease before opening or resuming a native thread.
func (d *Driver) Start(
	ctx context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	sess := newSession(d.cfg, spec, sink)

	launch, shareAppServer := d.currentLaunchState()
	trCfg := d.transportConfig(launch)
	trCfg.Dir = spec.WorkspaceDir
	trCfg.SessionID = spec.SessionID
	trCfg.LaunchAttemptID = spec.LaunchAttemptID
	if shareAppServer && len(launch.Command) == 0 && len(launch.Env) == 0 {
		if key, ok := d.compatibleServer(spec, &trCfg); ok {
			return d.startShared(ctx, key, trCfg, sess, onSpawned)
		}
	}
	return d.startDedicated(ctx, trCfg, sess, onSpawned)
}

func (d *Driver) startDedicated(ctx context.Context, trCfg transport.Config, sess *Session, onSpawned func(domain.RuntimeLease) error) (domain.DriverSession, error) {
	trCfg.OnSpawned = onSpawned
	trCfg.OnNotification = sess.handleNotification
	trCfg.OnServerRequest = sess.handleServerRequest
	trCfg.OnExit = sess.handleProcessExit

	tr, err := transport.Start(ctx, trCfg)
	if tr != nil {
		sess.tr.Store(tr)
	}
	if err != nil {
		if tr != nil {
			return sess, err
		}
		return nil, err
	}

	initCtx, cancel := context.WithTimeout(ctx, d.cfg.InitTimeout)
	defer cancel()

	if err = d.initialize(initCtx, tr); err == nil {
		err = openThread(initCtx, tr, sess, sess.spec)
	}
	if err != nil {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), d.cfg.CloseGrace+time.Second)
		closeErr := d.closeTr(closeCtx, tr)
		closeCancel()
		if closeErr != nil {
			return sess, fmt.Errorf("codex handshake (%w); %w: %w", err, domain.ErrCloseFailed, closeErr)
		}
		if startErr := tr.ProcessStartError(); startErr != nil {
			return nil, startErr
		}
		return nil, err
	}

	return sess, nil
}

func (d *Driver) initialize(ctx context.Context, tr *transport.JsonRpcStdioTransport) error {
	initRes := tr.Call(ctx, "initialize", initializeParams{
		ClientInfo: clientInfo{
			Name:    d.cfg.ClientName,
			Title:   d.cfg.ClientTitle,
			Version: d.cfg.ClientVersion,
		},
		Capabilities: initializeCapabilities{
			ExperimentalAPI:    true,
			RequestAttestation: false,
		},
	}, nil)
	if initRes.Err != nil {
		return fmt.Errorf("codex initialize: %w", initRes.Err)
	}

	var initResp initializeResponse
	if len(initRes.Result) > 0 {
		_ = json.Unmarshal(initRes.Result, &initResp)
	}

	if _, err := tr.Notify(ctx, "initialized", nil, nil); err != nil {
		return fmt.Errorf("codex initialized notification: %w", err)
	}
	return nil
}

func effectiveCodexCwd(spec domain.LaunchSpec) string {
	if len(spec.Projects) == 1 {
		if p := strings.TrimSpace(spec.Projects[0].CanonicalPath); p != "" && filepath.IsAbs(p) {
			clean := filepath.Clean(p)
			if info, err := os.Stat(clean); err == nil && info.IsDir() {
				return clean
			}
		}
	}
	return spec.WorkspaceDir
}

func openThread(
	ctx context.Context,
	tr *transport.JsonRpcStdioTransport,
	sess *Session,
	spec domain.LaunchSpec,
) error {
	config := map[string]any{
		"features.default_mode_request_user_input":  true,
		"features.in_app_local_automation":          false,
		"apps.connector_openai_automations.enabled": false,
	}
	if sess.server != nil {
		config["thread_unload_delay_secs"] = 0
	}
	// Threads on the same app-server can have different session directories.
	if spec.WorkspaceDir != "" {
		mcp, err := transport.SessionMCP(spec.WorkspaceDir)
		if err != nil {
			return err
		}
		config["mcp_servers"] = map[string]transport.MCPCommand{"zavod": mcp}
	}

	cwd := effectiveCodexCwd(spec)
	approvalPolicy, sandboxMode, approvalsReviewer, _ := resolveApprovalAndSandbox(spec.PermissionMode, cwd, spec.WorkspaceDir, spec.Projects)
	var openRes transport.CallResult
	if spec.NativeSessionID != "" {
		openRes = sess.callOpen(ctx, tr, "thread/resume", threadResumeParams{
			Config:            config,
			ThreadID:          spec.NativeSessionID,
			Model:             spec.ModelID,
			ServiceTier:       spec.ServiceTier,
			Cwd:               cwd,
			ApprovalPolicy:    approvalPolicy,
			ApprovalsReviewer: approvalsReviewer,
			Sandbox:           sandboxMode,
			ExcludeTurns:      true,
		})
		if openRes.Err != nil {
			if !missingThread(spec.NativeSessionID, openRes.RPCError) {
				return fmt.Errorf("codex thread/resume: %w", openRes.Err)
			}
			if !spec.AllowMissingNativeSession {
				return fmt.Errorf("codex thread/resume: %w: %w", domain.ErrNativeSessionNotFound, openRes.Err)
			}
		}
	}
	resuming := spec.NativeSessionID != "" && openRes.Err == nil
	if !resuming {
		openRes = sess.callOpen(ctx, tr, "thread/start", threadStartParams{
			Config:            config,
			Model:             spec.ModelID,
			ServiceTier:       spec.ServiceTier,
			Cwd:               cwd,
			ApprovalPolicy:    approvalPolicy,
			ApprovalsReviewer: approvalsReviewer,
			Sandbox:           sandboxMode,
		})
		if openRes.Err != nil {
			return fmt.Errorf("codex thread/start: %w", openRes.Err)
		}
	}

	var opened threadOpenResponse
	if err := json.Unmarshal(openRes.Result, &opened); err != nil {
		return fmt.Errorf("decode codex thread open response: %w", err)
	}
	threadID := opened.Thread.ID
	if threadID == "" && resuming {
		threadID = spec.NativeSessionID
	}
	if threadID == "" {
		return fmt.Errorf("codex thread open response missing thread.id")
	}
	if sess.server != nil && !sess.server.claim(sess, threadID) {
		return fmt.Errorf("codex: native thread ownership conflict")
	}
	if resuming && threadID != spec.NativeSessionID {
		return fmt.Errorf("codex thread/resume returned thread %q, want %q", threadID, spec.NativeSessionID)
	}

	confirmedModel := strings.TrimSpace(opened.Model)
	if confirmedModel == "" && opened.Thread.Model != nil {
		confirmedModel = strings.TrimSpace(*opened.Thread.Model)
	}
	modelID := opened.Model
	if modelID == "" {
		modelID = spec.ModelID
	}

	if len(threadID) > maxNativeInputIDBytes || len(modelID) > maxNativeInputIDBytes {
		return fmt.Errorf("codex thread or model ID exceeds %d bytes", maxNativeInputIDBytes)
	}

	sess.setNativeThread(threadID, modelID)
	sess.seedObservedThreadModel(threadID, confirmedModel)
	sess.emitRootStream(ctx, modelID)
	return nil
}

func missingThread(id string, rpcErr *transport.RPCError) bool {
	return rpcErr != nil && rpcErr.Code == -32600 && rpcErr.Message == "no rollout found for thread id "+id
}
