package pi

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func readPiTrace(t *testing.T, path string) []fakeTrace {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read trace: %v", err)
	}
	var out []fakeTrace
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var entry fakeTrace
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("unmarshal trace line %q: %v", line, err)
		}
		out = append(out, entry)
	}
	return out
}

func TestCompleteOnce(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	t.Run("isolated flags, system prompt, model, thinking level, launch wrapper, and response", func(t *testing.T) {
		tracePath := filepath.Join(t.TempDir(), "trace.jsonl")
		wrapperLog := filepath.Join(t.TempDir(), "wrapper.log")
		wrapperPath := filepath.Join(t.TempDir(), "wrap.sh")
		wrapperScript := "#!/bin/sh\nprintf '%s\\n' \"$CUSTOM_WRAP_ENV\" >> " + wrapperLog + "\nexec \"$@\"\n"
		if err := os.WriteFile(wrapperPath, []byte(wrapperScript), 0o700); err != nil {
			t.Fatalf("write wrapper: %v", err)
		}

		d := New(Config{
			BinaryPath: exe,
			ExtraEnv: map[string]string{
				fakeTraceEnv: tracePath,
			},
		})
		d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
			Command: []string{wrapperPath, exe},
			Env:     map[string]string{"CUSTOM_WRAP_ENV": "pi-oneshot-wrapped"},
		})

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		got, err := d.CompleteOnce(ctx, domain.OneShotRequest{
			ModelID:       "example/mapped",
			ThinkingLevel: "low",
			SystemPrompt:  "Generate short title",
			Prompt:        "oneshot-ok",
		})
		if err != nil {
			t.Fatalf("CompleteOnce: %v", err)
		}
		if got != "Fix auth timeout" {
			t.Fatalf("CompleteOnce = %q, want %q", got, "Fix auth timeout")
		}

		wrapRaw, err := os.ReadFile(wrapperLog)
		if err != nil || strings.TrimSpace(string(wrapRaw)) != "pi-oneshot-wrapped" {
			t.Fatalf("wrapper log = (%q, %v), want pi-oneshot-wrapped", string(wrapRaw), err)
		}

		traces := readPiTrace(t, tracePath)
		if len(traces) != 3 {
			t.Fatalf("trace len = %d, want 3 (set_model, set_thinking_level, prompt): %+v", len(traces), traces)
		}
		args := traces[0].Args
		for _, wantFlag := range []string{
			"--mode", "rpc",
			"--no-session", "--no-tools", "--no-extensions", "--no-mcp",
			"--no-skills", "--no-prompt-templates", "--no-context-files", "--no-themes",
			"--system-prompt", "Generate short title",
		} {
			if !slices.Contains(args, wantFlag) {
				t.Fatalf("missing flag %q in args %v", wantFlag, args)
			}
		}
		if _, err := os.Stat(traces[0].Cwd); !os.IsNotExist(err) {
			t.Fatalf("temp dir %q should have been cleaned up after CompleteOnce", traces[0].Cwd)
		}
		if traces[0].Request.Type != "set_model" || traces[0].Request.Provider != "example" || traces[0].Request.ModelID != "mapped" {
			t.Fatalf("unexpected set_model request: %+v", traces[0].Request)
		}
		if traces[1].Request.Type != "set_thinking_level" || traces[1].Request.Level != "low" {
			t.Fatalf("unexpected set_thinking_level request: %+v", traces[1].Request)
		}
		if traces[2].Request.Type != "prompt" || traces[2].Request.Message != "oneshot-ok" {
			t.Fatalf("unexpected prompt request: %+v", traces[2].Request)
		}
	})

	t.Run("falls back to text_delta when no message_end arrives", func(t *testing.T) {
		tracePath := filepath.Join(t.TempDir(), "trace.jsonl")
		d := New(Config{
			BinaryPath: exe,
			ExtraEnv:   map[string]string{fakeTraceEnv: tracePath},
		})
		got, err := d.CompleteOnce(t.Context(), domain.OneShotRequest{
			ModelID: "example/plain",
			Prompt:  "oneshot-delta-only",
		})
		if err != nil {
			t.Fatalf("CompleteOnce: %v", err)
		}
		if got != "Refactor peer hub" {
			t.Fatalf("got = %q, want %q", got, "Refactor peer hub")
		}
	})

	t.Run("returns error on error or aborted stopReason and rejects invalid model", func(t *testing.T) {
		tracePath := filepath.Join(t.TempDir(), "trace.jsonl")
		d := New(Config{
			BinaryPath: exe,
			ExtraEnv:   map[string]string{fakeTraceEnv: tracePath},
		})
		if _, err := d.CompleteOnce(t.Context(), domain.OneShotRequest{ModelID: "no-slash", Prompt: "hi"}); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("invalid model err = %v, want ErrBadRequest", err)
		}
		if _, err := d.CompleteOnce(t.Context(), domain.OneShotRequest{ModelID: "example/plain", Prompt: "oneshot-error"}); err == nil || !strings.Contains(err.Error(), "rate limit") {
			t.Fatalf("oneshot-error err = %v, want rate limit error", err)
		}
		if _, err := d.CompleteOnce(t.Context(), domain.OneShotRequest{ModelID: "example/plain", Prompt: "oneshot-aborted"}); err == nil || !strings.Contains(err.Error(), "aborted") {
			t.Fatalf("oneshot-aborted err = %v, want aborted error", err)
		}
	})
}
