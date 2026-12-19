package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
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

const maxSessionIDBytes = 256

// Driver adapts the Antigravity Agent Client Protocol to the harness port.
type Driver struct {
	cfg          Config
	launchMu     sync.RWMutex
	launchSpec   domain.HarnessLaunchSpec
	catalogCache *transport.CatalogCache[catalog]
}

func New(cfg Config) *Driver {
	cfg = cfg.withDefaults()
	cfg.ExtraEnv = maps.Clone(cfg.ExtraEnv)
	if cfg.Models != nil {
		models := cloneModels(cfg.Models)
		if models == nil {
			models = []domain.ModelInfo{}
		}
		cfg.Models = models
	}
	if cfg.EnableJournalObserver != nil {
		enabled := *cfg.EnableJournalObserver
		cfg.EnableJournalObserver = &enabled
	}
	d := &Driver{cfg: cfg}
	d.catalogCache = d.newCatalogCache()
	return d
}

func (*Driver) Name() string { return HarnessName }

func (d *Driver) DefaultBinary() string { return d.cfg.BinaryPath }

func (d *Driver) ApplyLaunchSpec(spec domain.HarnessLaunchSpec) {
	d.launchMu.Lock()
	d.launchSpec = spec.Clone()
	d.launchMu.Unlock()
	d.catalogCache.Invalidate()
}

func (d *Driver) SetCapabilitiesObserver(fn func()) {
	d.catalogCache.SetOnChange(fn)
}

func (d *Driver) Close() {
	d.catalogCache.Close()
}

func (d *Driver) currentLaunchSpec() domain.HarnessLaunchSpec {
	d.launchMu.RLock()
	spec := d.launchSpec.Clone()
	d.launchMu.RUnlock()
	return spec
}

func (d *Driver) Capabilities(ctx context.Context) (domain.Capabilities, error) {
	return d.buildCapabilities(d.resolveCatalog(ctx, false)), nil
}

func (d *Driver) RefreshCapabilities(ctx context.Context) (domain.Capabilities, error) {
	return d.buildCapabilities(d.resolveCatalog(ctx, true)), nil
}

func (d *Driver) buildCapabilities(cat catalog) domain.Capabilities {
	defaultMode := cat.defaultPermissionMode
	if len(cat.modes) == 0 {
		defaultMode = ""
	} else {
		launchEnv := d.currentLaunchSpec().Env
		if d.cfg.Models == nil || hasExplicitAppDataDir(d.cfg, launchEnv) {
			defaultMode = resolveDefaultPermissionMode(cat.modes, defaultMode, d.readUserConfig(launchEnv))
		}
	}
	if len(cat.modes) > 0 && autoApproveBase(cat.modes) != "" {
		cat.modes = append(cat.modes, domain.PermissionModeZavodAutoApprove)
	}
	return domain.Capabilities{
		Availability:          cat.availability,
		Harness:               HarnessName,
		SupportsThinking:      true,
		SupportsSteer:         true,
		SupportsNativeResume:  true,
		SupportsSubagents:     d.cfg.EnableJournalObserver == nil || *d.cfg.EnableJournalObserver,
		DialogAnswerMode:      domain.DialogAckModeWrittenToStdin,
		PermissionModes:       cat.modes,
		PermissionModeKinds:   permissionModeKinds(cat.modes),
		Models:                cat.models,
		DefaultModelID:        cat.defaultModelID,
		DefaultThinkingLevel:  cat.defaultThinkingLevel,
		DefaultPermissionMode: defaultMode,
	}
}

type sessionRef struct {
	SessionID string `json:"sessionId"`
}

type sessionOpenParams struct {
	SessionID  string      `json:"sessionId,omitempty"`
	Cwd        string      `json:"cwd"`
	MCPServers []mcpServer `json:"mcpServers"`
}

type mcpServer struct {
	transport.MCPCommand
	Name string     `json:"name"`
	Env  []struct{} `json:"env"`
}

func newSessionParams(cwd, sessionID string) sessionOpenParams {
	return sessionOpenParams{SessionID: sessionID, Cwd: cwd, MCPServers: []mcpServer{}}
}

func effectiveAgyCwd(spec domain.LaunchSpec) string {
	if len(spec.Projects) == 1 {
		if path := strings.TrimSpace(spec.Projects[0].CanonicalPath); path != "" && filepath.IsAbs(path) {
			clean := filepath.Clean(path)
			if info, err := os.Stat(clean); err == nil && info.IsDir() {
				return clean
			}
		}
	}
	return spec.WorkspaceDir
}

func (d *Driver) startTransport(ctx context.Context, cwd string, workspaceDir string, projects []domain.ProjectRef, s *Session, onSpawned func(domain.RuntimeLease) error) (*transport.JsonRpcStdioTransport, error) {
	return d.startTransportWithLaunchSpec(ctx, cwd, workspaceDir, projects, s, onSpawned, d.currentLaunchSpec())
}

func (d *Driver) startTransportWithLaunchSpec(ctx context.Context, cwd string, workspaceDir string, projects []domain.ProjectRef, s *Session, onSpawned func(domain.RuntimeLease) error, launchSpec domain.HarnessLaunchSpec) (*transport.JsonRpcStdioTransport, error) {
	args := []string{"acp"}
	if s != nil {
		// Each live ACP worker must use the MCP server bound to its own session.
		args = append(args, "--process-per-session")
	}
	seen := map[string]bool{filepath.Clean(cwd): true}
	if abs, err := filepath.Abs(cwd); err == nil {
		seen[abs] = true
		if canonical, err := filepath.EvalSymlinks(abs); err == nil {
			seen[canonical] = true
		}
	}
	addDir := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		dir := filepath.Clean(trimmed)
		keys := []string{dir}
		if abs, err := filepath.Abs(dir); err == nil {
			keys = append(keys, abs)
			if canonical, err := filepath.EvalSymlinks(abs); err == nil {
				keys = append(keys, canonical)
			}
		}
		for _, k := range keys {
			if seen[k] {
				return
			}
		}
		args = append(args, "--add-dir", dir)
		for _, k := range keys {
			seen[k] = true
		}
	}
	addDir(workspaceDir)
	for _, project := range projects {
		addDir(project.CanonicalPath)
		addDir(transport.ResolveWorktreeCommonGitDir(project.CanonicalPath))
	}
	binary, launchArgs, extraEnv := transport.ResolveLaunch(d.cfg.BinaryPath, args, d.cfg.ExtraEnv, launchSpec)
	cfg := transport.Config{
		Binary:             binary,
		Args:               launchArgs,
		Dir:                cwd,
		AllowedEnvPrefixes: []string{"AGY_", "ANTIGRAVITY_", "GEMINI_"},
		ExtraEnv:           extraEnv,
		MaxFrameBytes:      d.cfg.MaxFrameBytes,
		MaxWriteFrameBytes: d.cfg.MaxWriteFrameBytes,
		CloseOnFrameError:  true,
		CloseGrace:         d.cfg.CloseGrace,
		OnSpawned:          onSpawned,
	}
	if s != nil {
		cfg.SessionID = s.spec.SessionID
		cfg.LaunchAttemptID = s.spec.LaunchAttemptID
		cfg.OnNotification = s.handleNotification
		cfg.OnServerRequest = s.handleServerRequest
		cfg.OnExit = s.handleProcessExit
	}
	return transport.Start(ctx, cfg)
}

func (d *Driver) closeTransport(tr *transport.JsonRpcStdioTransport) error {
	ctx, cancel := context.WithTimeout(context.Background(), d.cfg.CloseGrace+3*time.Second)
	defer cancel()
	return tr.Close(ctx)
}

func (d *Driver) Start(ctx context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	catalogGen := d.catalogGeneration()
	launchSpec := d.currentLaunchSpec()
	s := newSession(d.cfg, spec, sink, resolveAppDataDir(d.cfg, launchSpec.Env))
	runCwd := effectiveAgyCwd(spec)
	tr, err := d.startTransportWithLaunchSpec(ctx, runCwd, spec.WorkspaceDir, spec.Projects, s, onSpawned, launchSpec)
	if tr != nil {
		s.tr.Store(tr)
	}
	close(s.ready)
	if err != nil {
		s.beginClose()
		if tr != nil {
			return s, err
		}
		return nil, err
	}

	initCtx, cancel := context.WithTimeout(ctx, d.cfg.InitTimeout)
	defer cancel()
	openedCatalog, err := s.open(initCtx, tr)
	if err == nil {
		d.recordOpenedCatalog(catalogGen, spec.NativeSessionID == "", openedCatalog)
		return s, nil
	}
	s.beginClose()
	if closeErr := d.closeTransport(tr); closeErr != nil {
		return s, fmt.Errorf("agy handshake (%w); %w: %w", err, domain.ErrCloseFailed, closeErr)
	}
	if startErr := tr.ProcessStartError(); startErr != nil {
		return nil, startErr
	}
	return nil, err
}

func call(ctx context.Context, tr *transport.JsonRpcStdioTransport, method string, params, result any) error {
	_, err := callGuarded(ctx, tr, method, params, result, domain.DeliveryGuard{})
	return err
}

func callGuarded(ctx context.Context, tr *transport.JsonRpcStdioTransport, method string, params, result any, guard domain.DeliveryGuard) (bool, error) {
	res := tr.CallGuarded(ctx, method, params, guard)
	if res.Err != nil {
		return res.Written, fmt.Errorf("agy %s: %w", method, res.Err)
	}
	if result != nil {
		if err := json.Unmarshal(res.Result, result); err != nil {
			return res.Written, fmt.Errorf("decode agy %s response: %w", method, err)
		}
	}
	return res.Written, nil
}

func initialize(ctx context.Context, tr *transport.JsonRpcStdioTransport) (bool, error) {
	params := map[string]any{
		"protocolVersion": 1,
		"clientInfo":      map[string]string{"name": "zavod", "version": "1.0"},
		"clientCapabilities": map[string]any{
			"fs":          map[string]bool{"readTextFile": false, "writeTextFile": false},
			"terminal":    false,
			"elicitation": map[string]any{"form": struct{}{}},
		},
	}
	var result struct {
		Version           int `json:"protocolVersion"`
		AgentCapabilities struct {
			Auth struct {
				Status *struct{} `json:"status"`
			} `json:"auth"`
		} `json:"agentCapabilities"`
	}
	if err := call(ctx, tr, "initialize", params, &result); err != nil {
		return false, err
	}
	if result.Version != 1 {
		return false, fmt.Errorf("agy initialize negotiated unsupported ACP version %d", result.Version)
	}
	return result.AgentCapabilities.Auth.Status != nil, nil
}

func (s *Session) open(ctx context.Context, tr *transport.JsonRpcStdioTransport) (catalog, error) {
	if _, err := initialize(ctx, tr); err != nil {
		return catalog{}, err
	}
	var metadata sessionMetadata
	nativeID := s.spec.NativeSessionID
	method := "session/new"
	if nativeID != "" {
		method = "session/load"
	}
	params := newSessionParams(effectiveAgyCwd(s.spec), nativeID)
	if s.spec.WorkspaceDir != "" {
		mcp, err := transport.SessionMCP(s.spec.WorkspaceDir)
		if err != nil {
			return catalog{}, err
		}
		params.MCPServers = []mcpServer{{MCPCommand: mcp, Name: "zavod", Env: []struct{}{}}}
	}
	if err := call(ctx, tr, method, params, &metadata); err != nil {
		var rpcErr *transport.RPCError
		if nativeID != "" && errors.As(err, &rpcErr) && rpcErr.Code == -32002 &&
			strings.HasPrefix(rpcErr.Message, "Session not found:") {
			return catalog{}, fmt.Errorf("%w: %w", domain.ErrNativeSessionNotFound, err)
		}
		return catalog{}, err
	}
	if nativeID != "" && metadata.SessionID != "" && metadata.SessionID != nativeID {
		return catalog{}, fmt.Errorf("agy session/load returned a different sessionId")
	}
	if nativeID == "" {
		nativeID = metadata.SessionID
	}
	if nativeID == "" || len(nativeID) > maxSessionIDBytes {
		return catalog{}, fmt.Errorf("agy %s returned an invalid sessionId", method)
	}

	opts := metadata.options()
	openedCatalog := metadata.catalog()
	initialObserved := observedFromOptions(opts, metadata.Models.CurrentModelID, metadata.Modes.CurrentModeID)
	modeUseConfigOption := len(metadata.Modes.AvailableModes) == 0 && opts.mode.ID != ""
	s.mu.Lock()
	s.nativeID = nativeID
	s.modelConfigID = opts.model.ID
	s.thoughtConfigID = opts.thought.ID
	s.modeUseConfigOption = modeUseConfigOption
	s.modeConfigID = opts.mode.ID
	s.autoApproveBase = autoApproveBase(metadata.nativeModes(opts))
	s.observed = initialObserved
	s.mu.Unlock()
	s.baselineParentChildDiscovery(nativeID)
	model, err := s.applyInitialOptions(ctx, tr, metadata, opts)
	if err != nil {
		return catalog{}, err
	}
	if err := s.emitRootStream(ctx, model); err != nil {
		return catalog{}, err
	}
	return openedCatalog, nil
}

func (s *Session) emitRootStream(ctx context.Context, modelID string) error {
	if s.sink == nil {
		return nil
	}
	return s.sink.OnStreamUpsert(ctx, domain.Stream{
		ID: "root", SessionID: s.spec.SessionID, Role: domain.StreamRoleRoot,
		Title: "Main", Harness: HarnessName, ModelID: modelID,
		Status: domain.StreamStatusRunning, StartedAt: time.Now().UTC(),
	})
}

func (s *Session) setConfigOption(ctx context.Context, tr *transport.JsonRpcStdioTransport, nativeID, id, fallbackID, value string, target setterTarget, label string, guard domain.DeliveryGuard) (sessionOptions, bool, error) {
	if id == "" {
		id = fallbackID
	}
	beforeSeq := s.observedVersion()
	var updated sessionMetadata
	params := map[string]string{"sessionId": nativeID, "configId": id, "value": value}
	written, err := callGuarded(ctx, tr, "session/set_config_option", params, &updated, guard)
	if err != nil {
		return sessionOptions{}, written, err
	}
	updatedOpts := updated.options()
	current := updatedOpts.valueFor(target)
	mode := strings.TrimSpace(updated.Modes.CurrentModeID)
	if (current != "" && current != value) || (target == setterTargetMode && mode != "" && mode != value) {
		return sessionOptions{}, written, fmt.Errorf("agy did not apply %s %q", label, value)
	}
	returned, hasSnapshot := observedFromMetadata(updated, updatedOpts)
	s.reconcileObservedSetter(beforeSeq, returned, hasSnapshot, target, value)
	return updatedOpts, written, nil
}

func (s *Session) applyMode(ctx context.Context, tr *transport.JsonRpcStdioTransport, nativeID, mode string, useConfigOption bool, modeConfigID string) error {
	if !useConfigOption {
		beforeSeq := s.observedVersion()
		params := map[string]string{"sessionId": nativeID, "modeId": mode}
		if err := call(ctx, tr, "session/set_mode", params, nil); err != nil {
			return err
		}
		s.reconcileObservedSetter(beforeSeq, nil, false, setterTargetMode, mode)
		return nil
	}
	_, _, err := s.setConfigOption(ctx, tr, nativeID, modeConfigID, "mode", mode, setterTargetMode, "permission mode", domain.DeliveryGuard{})
	return err
}

// SetPermissionMode switches the active ACP session mode without restarting the process.
func (s *Session) SetPermissionMode(ctx context.Context, mode string) error {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		return nil
	}
	select {
	case <-s.ready:
	case <-ctx.Done():
		return ctx.Err()
	}
	tr := s.tr.Load()
	if tr == nil {
		return transport.ErrTransportClosed
	}
	s.mu.Lock()
	if s.closed || s.nativeID == "" {
		s.mu.Unlock()
		return transport.ErrTransportClosed
	}
	nativeID := s.nativeID
	useConfigOption := s.modeUseConfigOption
	modeConfigID := s.modeConfigID
	// Revocation takes effect even when the next native setter fails.
	s.revokeAutoApproveLocked()
	revision := s.modeRevision
	enable := mode == domain.PermissionModeZavodAutoApprove
	if enable {
		mode = s.autoApproveBase
	}
	if mode == "" {
		s.mu.Unlock()
		return fmt.Errorf("%w: agy offers neither auto nor default mode", domain.ErrUnsupportedCapability)
	}
	if s.observed != nil && s.observed.PermissionMode == mode {
		s.autoApprove = enable
		if enable {
			s.autoApproveMode = mode
		}
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	callCtx, cancel := context.WithTimeout(ctx, s.cfg.InterruptTimeout)
	defer cancel()
	if err := s.applyMode(callCtx, tr, nativeID, mode, useConfigOption, modeConfigID); err != nil || !enable {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.modeRevision != revision || s.closed {
		return fmt.Errorf("%w: agy changed mode during auto-approval activation", domain.ErrConflict)
	}
	s.autoApprove = true
	s.autoApproveMode = mode
	return nil
}

func (s *Session) applyInitialOptions(ctx context.Context, tr *transport.JsonRpcStdioTransport, m sessionMetadata, opts sessionOptions) (string, error) {
	nativeID := s.NativeSessionID()
	// Activate explicit zavod-auto-approve before model/thought setters so a
	// belated config_option_update from those setters cannot carry the prior
	// native mode into SetPermissionMode and cause a false ErrConflict.
	// Startup runs with s.turn == nil (stray permission requests are refused),
	// and live auto-approval is verified again after all options complete.
	initialAutoApprove := strings.TrimSpace(s.spec.PermissionMode) == domain.PermissionModeZavodAutoApprove
	if initialAutoApprove {
		if err := s.SetPermissionMode(ctx, s.spec.PermissionMode); err != nil {
			return "", err
		}
	}

	model, thought := opts.model.CurrentValue, opts.thought.CurrentValue
	if model == "" {
		base, effort := splitModelEffort(m.Models.CurrentModelID)
		model = m.Models.CurrentModelID
		for _, available := range m.catalog().models {
			if available.ID == base {
				model = base
				if thought == "" {
					thought = effort
				}
				break
			}
		}
	}
	if requested := s.spec.ModelID; requested != "" && model != requested {
		updatedOpts, _, err := s.setConfigOption(ctx, tr, nativeID, opts.model.ID, "model", requested, setterTargetModel, "model", domain.DeliveryGuard{})
		if err != nil {
			return "", err
		}
		model = requested
		thought = updatedOpts.thought.CurrentValue
		if updatedOpts.thought.ID != "" {
			opts.thought.ID = updatedOpts.thought.ID
		}
	}
	if requested := s.spec.ThinkingLevel; requested != "" && thought != requested {
		if _, _, err := s.setConfigOption(ctx, tr, nativeID, opts.thought.ID, "thought_level", requested, setterTargetThought, "thought level", domain.DeliveryGuard{}); err != nil {
			return "", err
		}
		thought = requested
	}
	s.mu.Lock()
	if opts.model.ID != "" {
		s.modelConfigID = opts.model.ID
	}
	if opts.thought.ID != "" {
		s.thoughtConfigID = opts.thought.ID
	}
	s.activeModelID = strings.TrimSpace(model)
	s.activeThinkingLevel = strings.TrimSpace(thought)
	autoApproveOK := s.autoApprove && !s.closed &&
		s.autoApproveBase != "" && s.autoApproveMode != "" &&
		(s.observed == nil || s.observed.PermissionMode == "" || s.observed.PermissionMode == s.autoApproveMode)
	if initialAutoApprove && !autoApproveOK && s.autoApprove {
		s.revokeAutoApproveLocked()
	}
	s.mu.Unlock()

	if initialAutoApprove {
		if !autoApproveOK {
			return "", fmt.Errorf("%w: agy changed mode during initial options", domain.ErrConflict)
		}
		return model, nil
	}
	if err := s.SetPermissionMode(ctx, s.spec.PermissionMode); err != nil {
		return "", err
	}
	return model, nil
}
