package pi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

var _ domain.OneShotCompleter = (*Driver)(nil)

// CompleteOnce executes a single stateless completion in an isolated temporary directory
// with tools, extensions, MCP, skills, prompt templates, context files, and themes disabled.
func (d *Driver) CompleteOnce(ctx context.Context, req domain.OneShotRequest) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return "", fmt.Errorf("%w: prompt is required", domain.ErrBadRequest)
	}
	modelSpec := strings.TrimSpace(req.ModelID)
	provider, modelID, _ := strings.Cut(modelSpec, "/")
	if modelSpec != "" && (provider == "" || modelID == "") {
		return "", fmt.Errorf("%w: Pi model must be provider/model", domain.ErrBadRequest)
	}

	cwd, err := os.MkdirTemp("", "zavod-pi-oneshot-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(cwd) }()

	args := []string{
		"--no-session",
		"--no-tools",
		"--no-extensions",
		"--no-mcp",
		"--no-skills",
		"--no-prompt-templates",
		"--no-context-files",
		"--no-themes",
	}
	if sp := strings.TrimSpace(req.SystemPrompt); sp != "" {
		args = append(args, "--system-prompt", sp)
	}
	cfg := d.transportConfig(cwd, args...)

	var (
		mu           sync.Mutex
		finalTexts   []string
		textEndTexts []string
		deltaBuf     strings.Builder
		stopReason   string
		errMsg       string
		aborted      bool
		doneCh       = make(chan struct{})
		doneOnce     sync.Once
	)

	handleEvent := func(kind string, raw json.RawMessage) error {
		switch kind {
		case "message_update", "message_end", "agent_end":
		default:
			return nil
		}
		var ev piEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			return nil
		}

		mu.Lock()
		defer mu.Unlock()
		switch kind {
		case "message_update":
			switch ev.AssistantEvent.Type {
			case "text_delta":
				deltaBuf.WriteString(ev.AssistantEvent.Delta)
			case "text_end":
				if ev.AssistantEvent.Content != "" {
					textEndTexts = append(textEndTexts, ev.AssistantEvent.Content)
				}
			}
		case "message_end":
			if ev.Message.Role == "assistant" {
				var frame struct {
					Message assistantMessage `json:"message"`
				}
				if json.Unmarshal(raw, &frame) == nil {
					for _, block := range frame.Message.Content {
						if block.Type == "text" && block.Text != "" {
							finalTexts = append(finalTexts, block.Text)
						}
					}
					if frame.Message.StopReason != "" {
						stopReason = frame.Message.StopReason
					}
					if frame.Message.ErrorMessage != "" {
						errMsg = frame.Message.ErrorMessage
					}
				}
			}
		case "agent_end":
			if ev.WillRetry != nil && *ev.WillRetry {
				finalTexts = nil
				textEndTexts = nil
				deltaBuf.Reset()
				stopReason = ""
				errMsg = ""
				aborted = false
				return nil
			}
			for i := len(ev.Messages) - 1; i >= 0; i-- {
				if msg := ev.Messages[i]; msg.Role == "assistant" {
					if msg.StopReason != "" {
						stopReason = msg.StopReason
					}
					if msg.ErrorMessage != "" {
						errMsg = msg.ErrorMessage
					}
					break
				}
			}
			if ev.Aborted {
				aborted = true
			}
			if ev.StopReason != "" {
				stopReason = ev.StopReason
			}
			if ev.ErrorMessage != "" {
				errMsg = ev.ErrorMessage
			}
			doneOnce.Do(func() { close(doneCh) })
		}
		return nil
	}

	rpc, err := startRPC(ctx, cfg, handleEvent)
	if rpc != nil {
		defer func() {
			_ = d.closeTransport(rpc)
			rpc.close()
		}()
	}
	if err != nil {
		return "", err
	}

	if modelID != "" {
		if err := rpc.request(ctx, "set_model", map[string]any{"provider": provider, "modelId": modelID}, nil); err != nil {
			return "", err
		}
	}
	if level := strings.TrimSpace(req.ThinkingLevel); level != "" {
		if err := rpc.request(ctx, "set_thinking_level", map[string]any{"level": level}, nil); err != nil {
			return "", err
		}
	}
	if err := rpc.request(ctx, "prompt", map[string]any{"message": req.Prompt}, nil); err != nil {
		return "", err
	}

	select {
	case <-doneCh:
	case <-ctx.Done():
		return "", ctx.Err()
	case <-rpc.stdio.Done():
		select {
		case <-doneCh:
		default:
			if startErr := rpc.stdio.ProcessStartError(); startErr != nil {
				return "", errors.Join(transport.ErrTransportClosed, startErr)
			}
			return "", fmt.Errorf("pi one-shot process exited before agent_end: %w", transport.ErrTransportClosed)
		}
	}

	mu.Lock()
	defer mu.Unlock()

	if aborted || stopReason == "aborted" || stopReason == "cancelled" || stopReason == "canceled" {
		if errMsg != "" {
			return "", fmt.Errorf("pi one-shot aborted: %s", errMsg)
		}
		return "", errors.New("pi one-shot aborted")
	}
	if stopReason == "error" || errMsg != "" {
		if errMsg != "" {
			return "", fmt.Errorf("pi one-shot failed: %s", errMsg)
		}
		return "", errors.New("pi one-shot failed")
	}

	var out string
	switch {
	case len(finalTexts) > 0:
		out = strings.Join(finalTexts, "\n")
	case len(textEndTexts) > 0:
		out = strings.Join(textEndTexts, "\n")
	default:
		out = deltaBuf.String()
	}
	out = strings.TrimSpace(out)
	if out == "" {
		return "", errors.New("pi one-shot returned empty response")
	}
	return out, nil
}
