package codex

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

// CompleteOnce executes a single stateless completion via codex app-server in an isolated
// temporary directory with read-only sandbox, untrusted approval policy, no MCP servers,
// and immediate rejection of any server-initiated requests.
func (d *Driver) CompleteOnce(ctx context.Context, req domain.OneShotRequest) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return "", fmt.Errorf("%w: prompt is required", domain.ErrBadRequest)
	}

	cwd, err := os.MkdirTemp("", "zavod-codex-oneshot-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(cwd) }()

	var (
		trPtr        atomic.Pointer[transport.JsonRpcStdioTransport]
		mu           sync.Mutex
		threadID     string
		finalAnswers []string
		agentTexts   []string
		deltaBuf     strings.Builder
		turnStatus   string
		turnErrMsg   string
		lastErrMsg   string
		turnDone     = make(chan struct{})
		doneOnce     sync.Once
	)

	trCfg := d.transportConfig(d.currentLaunchSpec())
	trCfg.Dir = cwd
	trCfg.OnServerRequest = func(in transport.IncomingRequest) {
		tr := trPtr.Load()
		if tr == nil {
			return
		}
		go func() {
			rejCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, _ = tr.RespondError(rejCtx, in.RawID, -32601, "interactive requests are disabled in one-shot mode", nil)
		}()
	}
	trCfg.OnNotification = func(method string, params json.RawMessage) {
		switch method {
		case "item/completed":
			var n itemNotification
			if json.Unmarshal(params, &n) != nil {
				return
			}
			var item threadItemWire
			if json.Unmarshal(n.Item, &item) != nil || item.Type != "agentMessage" {
				return
			}
			text := strings.TrimSpace(item.Text)
			if text == "" {
				return
			}
			mu.Lock()
			if threadID == "" || n.ThreadID == "" || n.ThreadID == threadID {
				if strings.EqualFold(strings.TrimSpace(item.Phase), "final_answer") {
					finalAnswers = append(finalAnswers, text)
				}
				agentTexts = append(agentTexts, text)
			}
			mu.Unlock()

		case "item/agentMessage/delta":
			var n deltaNotification
			if json.Unmarshal(params, &n) != nil || n.Delta == "" {
				return
			}
			mu.Lock()
			if threadID == "" || n.ThreadID == "" || n.ThreadID == threadID {
				deltaBuf.WriteString(n.Delta)
			}
			mu.Unlock()

		case "error":
			var n errorNotification
			if json.Unmarshal(params, &n) != nil || n.WillRetry {
				return
			}
			mu.Lock()
			if threadID == "" || n.ThreadID == "" || n.ThreadID == threadID {
				if msg := strings.TrimSpace(n.Error.Message); msg != "" {
					lastErrMsg = msg
				}
			}
			mu.Unlock()

		case "turn/completed":
			var n turnNotification
			if json.Unmarshal(params, &n) != nil {
				return
			}
			mu.Lock()
			matches := threadID == "" || n.ThreadID == "" || n.ThreadID == threadID
			if matches {
				turnStatus = strings.ToLower(strings.TrimSpace(n.Turn.Status))
				if n.Turn.Error != nil && strings.TrimSpace(n.Turn.Error.Message) != "" {
					turnErrMsg = strings.TrimSpace(n.Turn.Error.Message)
				}
			}
			mu.Unlock()
			if matches {
				doneOnce.Do(func() { close(turnDone) })
			}
		}
	}

	tr, err := transport.Start(ctx, trCfg)
	if tr != nil {
		trPtr.Store(tr)
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), d.cfg.CloseGrace+time.Second)
			_ = d.closeTr(closeCtx, tr)
			cancel()
		}()
	}
	if err != nil {
		return "", err
	}

	if err := d.initialize(ctx, tr); err != nil {
		return "", err
	}

	modelID := strings.TrimSpace(req.ModelID)
	openRes := tr.Call(ctx, "thread/start", threadStartParams{
		Model:          modelID,
		Cwd:            cwd,
		ApprovalPolicy: "untrusted",
		Sandbox:        "read-only",
	}, nil)
	if openRes.Err != nil {
		return "", fmt.Errorf("codex thread/start: %w", openRes.Err)
	}
	var opened threadOpenResponse
	if err := json.Unmarshal(openRes.Result, &opened); err != nil {
		return "", fmt.Errorf("decode codex thread/start response: %w", err)
	}
	if opened.Thread.ID == "" {
		return "", errors.New("codex thread/start response missing thread.id")
	}

	mu.Lock()
	threadID = opened.Thread.ID
	mu.Unlock()

	promptText := req.Prompt
	if sp := strings.TrimSpace(req.SystemPrompt); sp != "" {
		promptText = sp + "\n\n" + req.Prompt
	}

	startRes := tr.Call(ctx, "turn/start", turnStartParams{
		ThreadID:       opened.Thread.ID,
		Input:          []userInput{textUserInput(promptText)},
		Cwd:            cwd,
		ApprovalPolicy: "untrusted",
		SandboxPolicy: &sandboxPolicy{
			Type:          "readOnly",
			NetworkAccess: false,
		},
		Model:  modelID,
		Effort: strings.TrimSpace(req.ThinkingLevel),
	}, nil)
	if startRes.Err != nil {
		return "", fmt.Errorf("codex turn/start: %w", startRes.Err)
	}

	select {
	case <-turnDone:
	case <-ctx.Done():
		return "", ctx.Err()
	case <-tr.Done():
		select {
		case <-turnDone:
		default:
			if startErr := tr.ProcessStartError(); startErr != nil {
				return "", errors.Join(transport.ErrTransportClosed, startErr)
			}
			return "", fmt.Errorf("codex one-shot process exited before turn/completed: %w", transport.ErrTransportClosed)
		}
	}

	mu.Lock()
	defer mu.Unlock()

	if turnStatus == "failed" || turnStatus == "interrupted" || turnStatus == "cancelled" || turnStatus == "canceled" || turnErrMsg != "" {
		msg := turnErrMsg
		if msg == "" {
			msg = lastErrMsg
		}
		if msg != "" {
			return "", fmt.Errorf("codex one-shot %s: %s", turnStatus, msg)
		}
		return "", fmt.Errorf("codex one-shot %s", turnStatus)
	}

	var out string
	switch {
	case len(finalAnswers) > 0:
		out = strings.Join(finalAnswers, "\n")
	case len(agentTexts) > 0:
		out = strings.Join(agentTexts, "\n")
	default:
		out = deltaBuf.String()
	}
	out = strings.TrimSpace(out)
	if out == "" {
		return "", errors.New("codex one-shot returned empty response")
	}
	return out, nil
}
