package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

var _ domain.OneShotCompleter = (*Driver)(nil)

// CompleteOnce executes a single stateless completion via agy acp in an isolated
// temporary directory with default customizations disabled, no MCP servers,
// and immediate cancellation/rejection of any server-initiated requests.
func (d *Driver) CompleteOnce(ctx context.Context, req domain.OneShotRequest) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return "", fmt.Errorf("%w: prompt is required", domain.ErrBadRequest)
	}

	cwd, err := os.MkdirTemp("", "zavod-agy-oneshot-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(cwd) }()

	var (
		trPtr     atomic.Pointer[transport.JsonRpcStdioTransport]
		mu        sync.Mutex
		sessionID string
		msgBuf    strings.Builder
	)

	args := []string{"acp", "--include-default-customizations=false"}
	binary, launchArgs, extraEnv := transport.ResolveLaunch(d.cfg.BinaryPath, args, d.cfg.ExtraEnv, d.currentLaunchSpec())
	trCfg := transport.Config{
		Binary:             binary,
		Args:               launchArgs,
		Dir:                cwd,
		AllowedEnvPrefixes: []string{"AGY_", "ANTIGRAVITY_", "GEMINI_"},
		ExtraEnv:           extraEnv,
		MaxFrameBytes:      d.cfg.MaxFrameBytes,
		MaxWriteFrameBytes: d.cfg.MaxWriteFrameBytes,
		CloseOnFrameError:  true,
		CloseGrace:         d.cfg.CloseGrace,
		OnNotification: func(method string, raw json.RawMessage) {
			if method != "session/update" {
				return
			}
			var params struct {
				SessionID string        `json:"sessionId"`
				Update    sessionUpdate `json:"update"`
			}
			if json.Unmarshal(raw, &params) != nil {
				return
			}
			if params.Update.Type != "agent_message_chunk" || domain.HasSecretMarkerJSON(raw) {
				return
			}
			text := blockText(params.Update.Content)
			if text == "" {
				return
			}
			mu.Lock()
			if sessionID == "" || params.SessionID == "" || params.SessionID == sessionID {
				msgBuf.WriteString(text)
			}
			mu.Unlock()
		},
		OnServerRequest: func(in transport.IncomingRequest) {
			tr := trPtr.Load()
			if tr == nil {
				return
			}
			go func() {
				rejCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				switch in.Method {
				case permissionMethod:
					_, _ = tr.Respond(rejCtx, in.RawID, permissionResponse("cancelled", ""), nil)
				case elicitationMethod:
					_, _ = tr.Respond(rejCtx, in.RawID, map[string]string{"action": "cancel"}, nil)
				default:
					_, _ = tr.RespondError(rejCtx, in.RawID, -32601, "interactive requests are disabled in one-shot mode", nil)
				}
			}()
		},
	}

	tr, err := transport.Start(ctx, trCfg)
	if tr != nil {
		trPtr.Store(tr)
		defer func() { _ = d.closeTransport(tr) }()
	}
	if err != nil {
		return "", err
	}

	if _, err := initialize(ctx, tr); err != nil {
		return "", err
	}

	var opened sessionMetadata
	if err := call(ctx, tr, "session/new", newSessionParams(cwd, ""), &opened); err != nil {
		return "", err
	}
	if opened.SessionID == "" || len(opened.SessionID) > maxSessionIDBytes {
		return "", errors.New("agy session/new returned an invalid sessionId")
	}
	mu.Lock()
	sessionID = opened.SessionID
	mu.Unlock()

	defer func() {
		if ctx.Err() != nil {
			return
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = call(closeCtx, tr, "session/close", sessionRef{opened.SessionID}, nil)
	}()

	if err := applyOneShotOptions(ctx, tr, opened, strings.TrimSpace(req.ModelID), strings.TrimSpace(req.ThinkingLevel)); err != nil {
		return "", err
	}

	promptText := req.Prompt
	if sp := strings.TrimSpace(req.SystemPrompt); sp != "" {
		promptText = sp + "\n\n" + req.Prompt
	}
	var promptResp struct {
		StopReason string `json:"stopReason"`
	}
	if err := call(ctx, tr, promptMethod, promptParams{
		SessionID: opened.SessionID,
		Prompt:    []contentBlock{{Type: "text", Text: promptText}},
	}, &promptResp); err != nil {
		return "", err
	}
	if promptResp.StopReason != "" && promptResp.StopReason != "end_turn" {
		return "", fmt.Errorf("agy one-shot stopped with reason %q", promptResp.StopReason)
	}

	mu.Lock()
	out := strings.TrimSpace(msgBuf.String())
	mu.Unlock()
	if out == "" {
		return "", errors.New("agy one-shot returned empty response")
	}
	return out, nil
}

func applyOneShotOptions(
	ctx context.Context,
	tr *transport.JsonRpcStdioTransport,
	m sessionMetadata,
	requestedModel, requestedThought string,
) error {
	opts := m.options()
	currentModel, currentThought := opts.model.CurrentValue, opts.thought.CurrentValue
	if currentModel == "" {
		base, effort := splitModelEffort(m.Models.CurrentModelID)
		currentModel = m.Models.CurrentModelID
		for _, available := range m.catalog().models {
			if available.ID == base {
				currentModel = base
				if currentThought == "" {
					currentThought = effort
				}
				break
			}
		}
	}

	if requestedModel != "" && currentModel != requestedModel {
		configID := opts.model.ID
		if configID == "" {
			configID = "model"
		}
		var updated sessionMetadata
		if err := call(ctx, tr, "session/set_config_option", map[string]string{
			"sessionId": m.SessionID,
			"configId":  configID,
			"value":     requestedModel,
		}, &updated); err != nil {
			return err
		}
		updatedOpts := updated.options()
		if updatedOpts.model.CurrentValue != "" && updatedOpts.model.CurrentValue != requestedModel {
			return fmt.Errorf("agy did not apply model %q", requestedModel)
		}
		currentThought = updatedOpts.thought.CurrentValue
		if updatedOpts.thought.ID != "" {
			opts.thought.ID = updatedOpts.thought.ID
		}
	}

	if requestedThought != "" && currentThought != requestedThought {
		configID := opts.thought.ID
		if configID == "" {
			configID = "thought_level"
		}
		var updated sessionMetadata
		if err := call(ctx, tr, "session/set_config_option", map[string]string{
			"sessionId": m.SessionID,
			"configId":  configID,
			"value":     requestedThought,
		}, &updated); err != nil {
			return err
		}
		updatedOpts := updated.options()
		if updatedOpts.thought.CurrentValue != "" && updatedOpts.thought.CurrentValue != requestedThought {
			return fmt.Errorf("agy did not apply thought level %q", requestedThought)
		}
	}

	return nil
}
