package pi

import (
	"bytes"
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

type Driver struct {
	cfg        Config
	launchMu   sync.RWMutex
	launchSpec domain.HarnessLaunchSpec
	catalog    *transport.CatalogCache[catalogResult]
}

func New(cfg Config) *Driver {
	cfg = cfg.withDefaults()
	cfg.ExtraEnv = maps.Clone(cfg.ExtraEnv)
	cfg.Models = cloneModels(cfg.Models)
	d := &Driver{cfg: cfg}
	d.catalog = d.newCatalogCache()
	return d
}

func (*Driver) Name() string { return HarnessName }

func (d *Driver) DefaultBinary() string { return d.cfg.BinaryPath }

func (d *Driver) ApplyLaunchSpec(spec domain.HarnessLaunchSpec) {
	d.launchMu.Lock()
	d.launchSpec = spec.Clone()
	d.launchMu.Unlock()
	d.catalog.Invalidate()
}

func (d *Driver) SetCapabilitiesObserver(fn func()) {
	d.catalog.SetOnChange(fn)
}

func (d *Driver) Close() {
	d.catalog.Close()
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

func (d *Driver) buildCapabilities(cat catalogResult) domain.Capabilities {
	defaultModelID, defaultThinkingLevel := resolveCapabilityDefaults(cat, d.readUserSettings())
	applyDefaultModel(cat.models, defaultModelID)
	return domain.Capabilities{
		Availability:         cat.availability,
		Harness:              HarnessName,
		SupportsSteer:        true,
		SupportsThinking:     true,
		SupportsNativeResume: true,
		DialogAnswerMode:     domain.DialogAckModeWrittenToStdin,
		Models:               cat.models,
		DefaultModelID:       defaultModelID,
		DefaultThinkingLevel: defaultThinkingLevel,
	}
}

func (d *Driver) transportConfig(cwd string, args ...string) transport.Config {
	baseArgs := append([]string{"--mode", "rpc"}, args...)
	binary, launchArgs, extraEnv := transport.ResolveLaunch(d.cfg.BinaryPath, baseArgs, d.cfg.ExtraEnv, d.currentLaunchSpec())
	return transport.Config{
		Binary:             binary,
		Args:               launchArgs,
		Dir:                cwd,
		ExtraEnv:           extraEnv,
		MaxFrameBytes:      d.cfg.MaxFrameBytes,
		MaxWriteFrameBytes: d.cfg.MaxWriteFrameBytes,
		CloseOnFrameError:  true,
		CloseGrace:         d.cfg.CloseGrace,
		AllowedEnvPrefixes: []string{"PI_", "OPENCODE_API_KEY"},
	}
}

func effectivePiCwd(fallbackCwd string, projects []domain.ProjectRef) string {
	if len(projects) == 1 {
		if p := strings.TrimSpace(projects[0].CanonicalPath); p != "" && filepath.IsAbs(p) {
			clean := filepath.Clean(p)
			if info, err := os.Stat(clean); err == nil && info.IsDir() {
				return clean
			}
		}
	}
	return fallbackCwd
}

func (d *Driver) Start(ctx context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	provider, modelID, _ := strings.Cut(spec.ModelID, "/")
	if spec.ModelID != "" && (provider == "" || modelID == "") {
		return nil, fmt.Errorf("%w: Pi model must be provider/model", domain.ErrBadRequest)
	}

	cwd, dir, err := sessionDirectory(spec.WorkspaceDir)
	if err != nil {
		return nil, err
	}
	if spec.Analysis == nil {
		cwd = effectivePiCwd(cwd, spec.Projects)
	} else if spec.NativeSessionID == "" && !spec.Analysis.Fresh {
		return nil, domain.ErrForbidden
	}
	args := []string{"--session-dir", dir}
	nativeID := spec.NativeSessionID
	if nativeID != "" {
		err := validateSessionFile(dir, nativeID, true)
		switch {
		case errors.Is(err, domain.ErrNativeSessionNotFound) && spec.AllowMissingNativeSession && (spec.Analysis == nil || spec.Analysis.Fresh):
			nativeID = ""
			spec.NativeSessionID = ""
		case err != nil:
			return nil, err
		default:
			args = append(args, "--session", nativeID)
		}
	}
	if spec.Analysis != nil && spec.Analysis.Fresh && nativeID == "" {
		entries, readErr := os.ReadDir(dir)
		if readErr != nil || len(entries) != 0 {
			return nil, domain.ErrForbidden
		}
	}

	s := newSession(d.cfg, spec, sink)
	var cfg transport.Config
	var cleanup func()
	if spec.Analysis != nil {
		cfg, cleanup, err = d.analysisConfig(spec, args)
		if err != nil {
			return nil, err
		}
		s.analysisDriver = d
	} else {
		var extension string
		extension, cleanup, err = sessionMCPExtension(spec.WorkspaceDir)
		if err != nil {
			return nil, fmt.Errorf("prepare Pi session MCP: %w", err)
		}
		cfg = d.transportConfig(cwd, append(args, "--extension", extension)...)
	}
	cfg.SessionID = spec.SessionID
	cfg.LaunchAttemptID = spec.LaunchAttemptID
	cfg.OnSpawned = onSpawned
	s.cleanupLaunch = sync.OnceFunc(cleanup)
	cfg.OnExit = func(err error) {
		s.cleanupLaunch()
		s.onExit(err)
	}

	initCtx, cancel := context.WithTimeout(ctx, d.cfg.InitTimeout)
	defer cancel()
	s.rpc, err = startRPC(initCtx, cfg, s.handleEvent)
	if s.rpc != nil && d.cfg.LateResponseTimeout > 0 {
		s.rpc.lateTimeout = d.cfg.LateResponseTimeout
	}
	close(s.ready)
	if err != nil {
		if s.rpc != nil {
			return s, err
		}
		s.cleanupLaunch()
		return nil, err
	}
	if err = s.open(initCtx, dir, nativeID, provider, modelID); err != nil {
		closeCtx, cancel := d.closeContext()
		defer cancel()
		if closeErr := s.Close(closeCtx); closeErr != nil {
			return s, fmt.Errorf("pi initialization (%w); %w: %w", err, domain.ErrCloseFailed, closeErr)
		}
		if execErr := s.rpc.stdio.ProcessStartError(); execErr != nil {
			err = errors.Join(err, execErr)
		}
		return nil, err
	}
	return s, nil
}

func (d *Driver) closeContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d.cfg.CloseGrace+3*time.Second)
}

func (d *Driver) closeTransport(rpc *rpcClient) error {
	ctx, cancel := d.closeContext()
	defer cancel()
	return rpc.stdio.Close(ctx)
}

func (s *Session) open(ctx context.Context, dir, nativeID, provider, modelID string) error {
	if s.spec.Analysis != nil {
		if err := s.checkAnalysis(ctx); err != nil {
			return err
		}
		if !s.spec.Analysis.Fresh {
			s.nativeID = nativeID
		}
		s.activeModelID = s.spec.ModelID
		s.activeThinkingLevel = s.spec.Analysis.ThinkingLevel
		return s.upsertRoot(ctx, s.activeModelID)
	}
	var state stateWire
	if err := s.rpc.request(ctx, "get_state", nil, &state); err != nil {
		return err
	}
	if err := validateSessionFile(dir, state.SessionFile, nativeID != ""); err != nil {
		return err
	}
	if nativeID != "" && state.SessionFile != nativeID {
		return fmt.Errorf("pi resumed a different session file")
	}
	s.nativeID = state.SessionFile
	model := state.Model.modelID()
	thinking := strings.TrimSpace(state.ThinkingLevel)
	var contextLimit int64
	if state.Model.ContextWindow != nil && *state.Model.ContextWindow > 0 {
		contextLimit = *state.Model.ContextWindow
	}
	if modelID != "" {
		res := s.rpc.call(ctx, ctx, "set_model", map[string]any{"provider": provider, "modelId": modelID}, domain.DeliveryGuard{}, nil)
		if res.err != nil {
			return res.err
		}
		var selected modelWire
		if trimmed := bytes.TrimSpace(res.data); len(trimmed) > 0 && json.Unmarshal(trimmed, &selected) == nil &&
			selected.ContextWindow != nil && *selected.ContextWindow > 0 {
			contextLimit = *selected.ContextWindow
		} else if model != s.spec.ModelID {
			contextLimit = 0
		}
		if model != s.spec.ModelID {
			thinking = ""
		}
		model = s.spec.ModelID
	}
	if level := s.spec.ThinkingLevel; level != "" {
		if err := s.rpc.request(ctx, "set_thinking_level", map[string]any{"level": level}, nil); err != nil {
			return err
		}
		thinking = level
	}
	s.mu.Lock()
	s.activeModelID = model
	s.activeThinkingLevel = thinking
	s.contextLimit = contextLimit
	s.mu.Unlock()
	return s.upsertRoot(ctx, model)
}

func (s *Session) upsertRoot(ctx context.Context, model string) error {
	if s.sink == nil {
		return nil
	}
	return s.sink.OnStreamUpsert(ctx, domain.Stream{
		ID: "root", SessionID: s.spec.SessionID, Role: domain.StreamRoleRoot,
		Title: "Main", Harness: HarnessName, ModelID: model,
		Status: domain.StreamStatusRunning, StartedAt: time.Now().UTC(),
	})
}

func sessionDirectory(workspace string) (cwd, dir string, err error) {
	if !filepath.IsAbs(workspace) {
		return "", "", fmt.Errorf("%w: Pi requires an absolute workspace directory", domain.ErrBadRequest)
	}
	cwd, err = filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", "", err
	}
	dir = cwd
	for _, name := range []string{".zavod", "pi-sessions"} {
		dir = filepath.Join(dir, name)
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", "", err
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return "", "", err
		}
		if !info.IsDir() {
			return "", "", fmt.Errorf("%w: invalid Pi session directory %s", domain.ErrForbidden, dir)
		}
	}
	return cwd, dir, nil
}

func validateSessionFile(dir, file string, mustExist bool) error {
	if filepath.Dir(file) != dir || filepath.Clean(file) != file ||
		filepath.Ext(file) != ".jsonl" || strings.ContainsRune(file, 0) {
		return fmt.Errorf("%w: Pi session file must be a JSONL file inside the private session directory", domain.ErrForbidden)
	}
	info, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		if !mustExist {
			// Pi advertises its session file before writing the first message.
			return nil
		}
		return fmt.Errorf("%w: %w", domain.ErrNativeSessionNotFound, err)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: Pi session file must be a regular file", domain.ErrForbidden)
	}
	return nil
}
