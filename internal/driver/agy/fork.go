package agy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

var _ domain.NativeForker = (*Driver)(nil)

// ForkNativeSession branches an Antigravity ACP session via `session/fork`.
// Antigravity ACP 1.6.1 ForkSessionParams supports tip-of-session forking only
// (no history cursor/step parameter); non-tip forks return ErrUnsupportedCapability
// so the engine falls back cleanly to a compiled handoff brief.
func (d *Driver) ForkNativeSession(ctx context.Context, req domain.NativeForkRequest) (domain.NativeForkResult, error) {
	if err := ctx.Err(); err != nil {
		return domain.NativeForkResult{}, err
	}
	if !req.IsTip {
		return domain.NativeForkResult{}, fmt.Errorf("%w: agy ACP session/fork supports tip-of-session forks only", domain.ErrUnsupportedCapability)
	}
	sourceID := strings.TrimSpace(req.SourceNativeSessionID)
	if sourceID == "" {
		return domain.NativeForkResult{}, fmt.Errorf("%w: source native session id is required", domain.ErrUnsupportedCapability)
	}

	cwd := effectiveAgyCwd(domain.LaunchSpec{
		WorkspaceDir: req.TargetWorkspaceDir,
		Projects:     req.Projects,
	})
	if strings.TrimSpace(cwd) == "" {
		return domain.NativeForkResult{}, fmt.Errorf("%w: target workspace dir is required", domain.ErrBadRequest)
	}

	tr, err := d.startTransport(ctx, cwd, req.TargetWorkspaceDir, req.Projects, nil, nil)
	if tr != nil {
		defer func() { _ = d.closeTransport(tr) }()
	}
	if err != nil {
		return domain.NativeForkResult{}, err
	}

	initCtx, cancel := context.WithTimeout(ctx, d.cfg.InitTimeout)
	defer cancel()

	supportsFork, err := initializeForFork(initCtx, tr)
	if err != nil {
		return domain.NativeForkResult{}, err
	}
	if !supportsFork {
		return domain.NativeForkResult{}, fmt.Errorf("%w: agy ACP server does not advertise sessionCapabilities.fork", domain.ErrUnsupportedCapability)
	}

	params := newSessionParams(cwd, sourceID)
	if req.TargetWorkspaceDir != "" {
		mcp, mcpErr := transport.SessionMCP(req.TargetWorkspaceDir)
		if mcpErr == nil {
			params.MCPServers = []mcpServer{{MCPCommand: mcp, Name: "zavod", Env: []struct{}{}}}
		}
	}

	var forked sessionMetadata
	if err := call(initCtx, tr, "session/fork", params, &forked); err != nil {
		return domain.NativeForkResult{}, err
	}
	if forked.SessionID == "" || len(forked.SessionID) > maxSessionIDBytes {
		return domain.NativeForkResult{}, errors.New("agy session/fork returned an invalid sessionId")
	}

	// Best-effort close on the transient ACP worker so the forked session sits idle on disk.
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = call(closeCtx, tr, "session/close", sessionRef{forked.SessionID}, nil)
	closeCancel()

	return domain.NativeForkResult{NativeSessionID: forked.SessionID}, nil
}

func initializeForFork(ctx context.Context, tr *transport.JsonRpcStdioTransport) (bool, error) {
	params := map[string]any{
		"protocolVersion": 1,
		"clientInfo":      map[string]string{"name": "zavod", "version": "1.0"},
		"clientCapabilities": map[string]any{
			"fs":       map[string]bool{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
	}
	var result struct {
		Version           int `json:"protocolVersion"`
		AgentCapabilities struct {
			SessionCapabilities struct {
				Fork *struct{} `json:"fork"`
			} `json:"sessionCapabilities"`
			SessionCapabilitiesSnake struct {
				Fork *struct{} `json:"fork"`
			} `json:"session_capabilities"`
		} `json:"agentCapabilities"`
	}
	if err := call(ctx, tr, "initialize", params, &result); err != nil {
		return false, err
	}
	if result.Version != 1 {
		return false, fmt.Errorf("agy initialize negotiated unsupported ACP version %d", result.Version)
	}
	hasFork := result.AgentCapabilities.SessionCapabilities.Fork != nil ||
		result.AgentCapabilities.SessionCapabilitiesSnake.Fork != nil
	return hasFork, nil
}
