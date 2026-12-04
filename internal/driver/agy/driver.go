package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

var _ domain.HarnessDriver = (*Driver)(nil)

const maxSessionIDBytes = 256

// Driver adapts the Antigravity Agent Client Protocol to the harness port.
type Driver struct {
	cfg          Config
	catalogCache catalogCache
}

func New(cfg Config) *Driver {
	cfg = cfg.withDefaults()
	cfg.Models = catalog{models: cfg.Models}.clone().models
	if cfg.EnableJournalObserver != nil {
		enabled := *cfg.EnableJournalObserver
		cfg.EnableJournalObserver = &enabled
	}
	return &Driver{cfg: cfg}
}

func (*Driver) Name() string { return HarnessName }

func (d *Driver) Capabilities(ctx context.Context) (domain.Capabilities, error) {
	cat := d.resolveCatalog(ctx)
	return domain.Capabilities{
		Harness:              HarnessName,
		SupportsThinking:     true,
		SupportsNativeResume: true,
		SupportsSubagents:    d.cfg.EnableJournalObserver == nil || *d.cfg.EnableJournalObserver,
		DialogAnswerMode:     domain.DialogAckModeWrittenToStdin,
		PermissionModes:      cat.modes,
		Models:               cat.models,
	}, nil
}

type sessionRef struct {
	SessionID string `json:"sessionId"`
}

type sessionOpenParams struct {
	SessionID  string `json:"sessionId,omitempty"`
	Cwd        string `json:"cwd"`
	MCPServers []any  `json:"mcpServers"`
}

func newSessionParams(cwd, sessionID string) sessionOpenParams {
	return sessionOpenParams{SessionID: sessionID, Cwd: cwd, MCPServers: []any{}}
}

func (d *Driver) startTransport(ctx context.Context, cwd, appData string, projects []domain.ProjectRef, s *Session, onSpawned func(domain.RuntimeLease) error) (*transport.JsonRpcStdioTransport, error) {
	args := []string{"acp"}
	if appData != "" {
		args = append(args, "--app-data-dir", appData)
	}
	seen := map[string]bool{filepath.Clean(cwd): true}
	if abs, err := filepath.Abs(cwd); err == nil {
		seen[abs] = true
		if canonical, err := filepath.EvalSymlinks(abs); err == nil {
			seen[canonical] = true
		}
	}
	for _, project := range projects {
		if project.CanonicalPath == "" {
			continue
		}
		dir := filepath.Clean(project.CanonicalPath)
		if !seen[dir] {
			args = append(args, "--add-dir", dir)
			seen[dir] = true
		}
	}
	cfg := transport.Config{
		Binary:            d.cfg.BinaryPath,
		Args:              args,
		Dir:               cwd,
		MaxFrameBytes:     d.cfg.MaxFrameBytes,
		CloseOnFrameError: true,
		CloseGrace:        d.cfg.CloseGrace,
		OnSpawned:         onSpawned,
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
	appData := d.cfg.appDataOverride()
	s := newSession(d.cfg, spec, sink, journalDirectory(appData))
	tr, err := d.startTransport(ctx, spec.WorkspaceDir, appData, spec.Projects, s, onSpawned)
	if tr != nil {
		s.tr.Store(tr)
	}
	close(s.ready)
	if err != nil {
		s.cancelJournal()
		if tr != nil {
			return s, err
		}
		return nil, err
	}

	initCtx, cancel := context.WithTimeout(ctx, d.cfg.InitTimeout)
	defer cancel()
	err = s.open(initCtx, tr)
	if err == nil {
		return s, nil
	}
	s.cancelJournal()
	if closeErr := d.closeTransport(tr); closeErr != nil {
		return s, fmt.Errorf("agy handshake (%w); %w: %w", err, domain.ErrCloseFailed, closeErr)
	}
	if startErr := tr.ProcessStartError(); startErr != nil {
		return nil, startErr
	}
	return nil, err
}

func call(ctx context.Context, tr *transport.JsonRpcStdioTransport, method string, params, result any) error {
	res := tr.Call(ctx, method, params, nil)
	if res.Err != nil {
		return fmt.Errorf("agy %s: %w", method, res.Err)
	}
	if result != nil {
		if err := json.Unmarshal(res.Result, result); err != nil {
			return fmt.Errorf("decode agy %s response: %w", method, err)
		}
	}
	return nil
}

func initialize(ctx context.Context, tr *transport.JsonRpcStdioTransport) error {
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
		Version int `json:"protocolVersion"`
	}
	if err := call(ctx, tr, "initialize", params, &result); err != nil {
		return err
	}
	if result.Version != 1 {
		return fmt.Errorf("agy initialize negotiated unsupported ACP version %d", result.Version)
	}
	return nil
}

func (s *Session) open(ctx context.Context, tr *transport.JsonRpcStdioTransport) error {
	if err := initialize(ctx, tr); err != nil {
		return err
	}
	var metadata sessionMetadata
	nativeID := s.spec.NativeSessionID
	method := "session/new"
	if nativeID != "" {
		method = "session/load"
	}
	if err := call(ctx, tr, method, newSessionParams(s.spec.WorkspaceDir, nativeID), &metadata); err != nil {
		var rpcErr *transport.RPCError
		if nativeID != "" && errors.As(err, &rpcErr) && rpcErr.Code == -32002 &&
			strings.HasPrefix(rpcErr.Message, "Session not found:") {
			return fmt.Errorf("%w: %w", domain.ErrNativeSessionNotFound, err)
		}
		return err
	}
	if nativeID != "" && metadata.SessionID != "" && metadata.SessionID != nativeID {
		return fmt.Errorf("agy session/load returned a different sessionId")
	}
	if nativeID == "" {
		nativeID = metadata.SessionID
	}
	if nativeID == "" || len(nativeID) > maxSessionIDBytes {
		return fmt.Errorf("agy %s returned an invalid sessionId", method)
	}

	s.mu.Lock()
	s.nativeID = nativeID
	s.mu.Unlock()
	model, err := s.applyInitialOptions(ctx, tr, metadata)
	if err != nil {
		return err
	}
	if s.sink == nil {
		return nil
	}
	return s.sink.OnStreamUpsert(ctx, domain.Stream{
		ID: "root", SessionID: s.spec.SessionID, Role: domain.StreamRoleRoot,
		Title: "Main", Harness: HarnessName, ModelID: model,
		Status: domain.StreamStatusRunning, StartedAt: time.Now().UTC(),
	})
}

func (s *Session) applyInitialOptions(ctx context.Context, tr *transport.JsonRpcStdioTransport, m sessionMetadata) (string, error) {
	opts := m.options()
	nativeID := s.NativeSessionID()
	setConfig := func(id, fallbackID, value string, result *sessionMetadata) error {
		if id == "" {
			id = fallbackID
		}
		params := map[string]string{"sessionId": nativeID, "configId": id, "value": value}
		return call(ctx, tr, "session/set_config_option", params, result)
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
		var updated sessionMetadata
		if err := setConfig(opts.model.ID, "model", requested, &updated); err != nil {
			return "", err
		}
		modelOption := updated.options().model
		if modelOption.CurrentValue != "" && modelOption.CurrentValue != requested {
			return "", fmt.Errorf("agy did not apply model %q", requested)
		}
		model = requested
		thoughtOption := updated.options().thought
		thought = thoughtOption.CurrentValue
		if thoughtOption.ID != "" {
			opts.thought.ID = thoughtOption.ID
		}
	}
	if requested := s.spec.ThinkingLevel; requested != "" && thought != requested {
		var updated sessionMetadata
		if err := setConfig(opts.thought.ID, "thought_level", requested, &updated); err != nil {
			return "", err
		}
		if current := updated.options().thought.CurrentValue; current != "" && current != requested {
			return "", fmt.Errorf("agy did not apply thought level %q", requested)
		}
	}

	mode := opts.mode.CurrentValue
	if mode == "" {
		mode = m.Modes.CurrentModeID
	}
	if requested := s.spec.PermissionMode; requested != "" && mode != requested {
		if len(m.Modes.AvailableModes) > 0 || opts.mode.ID == "" {
			params := map[string]string{"sessionId": nativeID, "modeId": requested}
			if err := call(ctx, tr, "session/set_mode", params, nil); err != nil {
				return "", err
			}
		} else {
			var updated sessionMetadata
			if err := setConfig(opts.mode.ID, "mode", requested, &updated); err != nil {
				return "", err
			}
			if current := updated.options().mode.CurrentValue; current != "" && current != requested {
				return "", fmt.Errorf("agy did not apply permission mode %q", requested)
			}
		}
	}
	return model, nil
}
