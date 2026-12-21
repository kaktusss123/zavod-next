package codex_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
)

func newCodexOneShotDriver(t *testing.T, scenario, logPath string) *codex.Driver {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return codex.New(codex.Config{
		BinaryPath: exe,
		BaseArgs:   []string{"-test.run=^TestHelperCodexProcess$"},
		ExtraEnv: map[string]string{
			"ZAVOD_CODEX_HELPER_SCENARIO": scenario,
			"ZAVOD_CODEX_LOG_FILE":        logPath,
		},
	})
}

func TestCompleteOnce(t *testing.T) {
	t.Run("isolated temp dir, read-only/untrusted, no MCP, launch wrapper, item/completed", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "rpc.jsonl")
		wrapperLog := filepath.Join(t.TempDir(), "wrapper.log")
		wrapperPath := filepath.Join(t.TempDir(), "wrap.sh")
		exe, err := os.Executable()
		if err != nil {
			t.Fatalf("os.Executable: %v", err)
		}
		wrapperScript := "#!/bin/sh\nprintf '%s\\n' \"$CUSTOM_CODEX_WRAP\" >> " + wrapperLog + "\nexec \"$@\"\n"
		if err := os.WriteFile(wrapperPath, []byte(wrapperScript), 0o700); err != nil {
			t.Fatalf("write wrapper: %v", err)
		}

		d := newCodexOneShotDriver(t, "oneshot_completed", logPath)
		d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
			Command: []string{wrapperPath, exe},
			Env:     map[string]string{"CUSTOM_CODEX_WRAP": "codex-oneshot-wrapped"},
		})

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		got, err := d.CompleteOnce(ctx, domain.OneShotRequest{
			ModelID:       "gpt-5.4",
			ThinkingLevel: "low",
			SystemPrompt:  "Generate short title",
			Prompt:        "<conversation>\nUser: migrate OIDC\n</conversation>",
		})
		if err != nil {
			t.Fatalf("CompleteOnce: %v", err)
		}
		if got != "Migrate OIDC auth middleware" {
			t.Fatalf("CompleteOnce = %q, want %q", got, "Migrate OIDC auth middleware")
		}

		wrapRaw, err := os.ReadFile(wrapperLog)
		if err != nil || strings.TrimSpace(string(wrapRaw)) != "codex-oneshot-wrapped" {
			t.Fatalf("wrapper log = (%q, %v), want codex-oneshot-wrapped", string(wrapRaw), err)
		}

		rawLog, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read rpc log: %v", err)
		}
		var threadStartParams map[string]any
		var turnStartParams map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(rawLog)), "\n") {
			var frame struct {
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal([]byte(line), &frame) != nil {
				continue
			}
			switch frame.Method {
			case "thread/start":
				threadStartParams = frame.Params
			case "turn/start":
				turnStartParams = frame.Params
			}
		}
		if threadStartParams == nil || turnStartParams == nil {
			t.Fatalf("missing thread/start or turn/start in rpc log:\n%s", string(rawLog))
		}
		if threadStartParams["sandbox"] != "read-only" || threadStartParams["approvalPolicy"] != "untrusted" {
			t.Fatalf("unexpected thread/start policy: %+v", threadStartParams)
		}
		if _, hasConfig := threadStartParams["config"]; hasConfig {
			t.Fatalf("thread/start must not attach mcp_servers/config in one-shot mode: %+v", threadStartParams)
		}
		if _, ok := turnStartParams["additionalContext"]; ok {
			t.Fatal("one-shot turn must not include interactive question guidance")
		}
		if cwd, _ := threadStartParams["cwd"].(string); cwd == "" {
			t.Fatalf("thread/start missing temp cwd")
		} else if _, err := os.Stat(cwd); !os.IsNotExist(err) {
			t.Fatalf("temp cwd %q was not cleaned up", cwd)
		}
		if turnStartParams["model"] != "gpt-5.4" || turnStartParams["effort"] != "low" {
			t.Fatalf("unexpected turn/start model/effort: %+v", turnStartParams)
		}
	})

	t.Run("immediately rejects server requests and falls back to item/agentMessage/delta", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "rpc.jsonl")
		d := newCodexOneShotDriver(t, "oneshot_delta_and_server_req", logPath)

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		got, err := d.CompleteOnce(ctx, domain.OneShotRequest{
			ModelID: "gpt-5.4",
			Prompt:  "summarize",
		})
		if err != nil {
			t.Fatalf("CompleteOnce: %v", err)
		}
		if got != "Fix WAL lock" {
			t.Fatalf("CompleteOnce = %q, want %q", got, "Fix WAL lock")
		}
	})

	t.Run("returns error on failed turn", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "rpc.jsonl")
		d := newCodexOneShotDriver(t, "oneshot_failed", logPath)

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if _, err := d.CompleteOnce(ctx, domain.OneShotRequest{
			ModelID: "gpt-5.4",
			Prompt:  "summarize",
		}); err == nil || !strings.Contains(err.Error(), "model quota exceeded") {
			t.Fatalf("CompleteOnce(failed) err = %v, want quota error", err)
		}
	})
}
