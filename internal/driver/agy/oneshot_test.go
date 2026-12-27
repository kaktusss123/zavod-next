package agy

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
	"github.com/kaktusss123/zavod-next/internal/driver/drivertest"
)

func TestCompleteOnce(t *testing.T) {
	t.Run("disables default customizations, applies model and thought level, uses launch wrapper, ignores thoughts, closes session", func(t *testing.T) {
		cfg, frameLog := fakeConfig(t, "confirmed-options")
		wrapperLog := filepath.Join(t.TempDir(), "wrapper.log")
		wrapperPath := filepath.Join(t.TempDir(), "wrap.sh")
		script := "#!/bin/sh\nprintf '%s\\n' \"$CUSTOM_AGY_WRAP\" >> " + drivertest.ShellQuote(wrapperLog) + "\nexec \"$@\"\n"
		if err := os.WriteFile(wrapperPath, []byte(script), 0o700); err != nil {
			t.Fatalf("write wrapper: %v", err)
		}

		d := New(cfg)
		d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
			Command: []string{wrapperPath, cfg.BinaryPath},
			Env:     map[string]string{"CUSTOM_AGY_WRAP": "agy-oneshot-wrapped"},
		})

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		got, err := d.CompleteOnce(ctx, domain.OneShotRequest{
			ModelID:       "pro",
			ThinkingLevel: "off",
			SystemPrompt:  "Generate short title",
			Prompt:        "ONESHOT_CHUNKS",
		})
		if err != nil {
			t.Fatalf("CompleteOnce: %v", err)
		}
		if got != "Add session title regen" {
			t.Fatalf("CompleteOnce = %q, want %q", got, "Add session title regen")
		}

		wrapRaw, err := os.ReadFile(wrapperLog)
		if err != nil || strings.TrimSpace(string(wrapRaw)) != "agy-oneshot-wrapped" {
			t.Fatalf("wrapper log = (%q, %v), want agy-oneshot-wrapped", string(wrapRaw), err)
		}

		rawArgs, err := os.ReadFile(frameLog + ".args")
		if err != nil {
			t.Fatalf("read args: %v", err)
		}
		var argv []string
		if err := json.Unmarshal(rawArgs, &argv); err != nil {
			t.Fatalf("unmarshal args: %v", err)
		}
		if !slices.Equal(argv, []string{"acp", "--include-default-customizations=false"}) {
			t.Fatalf("argv = %v, want [acp --include-default-customizations=false]", argv)
		}

		frames := readFrames(t, frameLog)
		var sawSessionNew, sawModelSet, sawThoughtSet, sawSessionClose bool
		var newCwd string
		for _, f := range frames {
			switch f.Method {
			case "session/new":
				sawSessionNew = true
				var p sessionOpenParams
				if err := json.Unmarshal(f.Params, &p); err != nil {
					t.Fatalf("unmarshal session/new params: %v", err)
				}
				newCwd = p.Cwd
				if len(p.MCPServers) != 0 {
					t.Fatalf("session/new must pass empty mcpServers, got %+v", p.MCPServers)
				}
			case "session/set_config_option":
				var p map[string]string
				if json.Unmarshal(f.Params, &p) == nil {
					if p["configId"] == "model" && p["value"] == "pro" {
						sawModelSet = true
					}
					if p["configId"] == "thought_level" && p["value"] == "off" {
						sawThoughtSet = true
					}
				}
			case "session/close":
				sawSessionClose = true
			}
		}
		if !sawSessionNew || !sawModelSet || !sawThoughtSet || !sawSessionClose {
			t.Fatalf("missing expected ACP calls: new=%v model=%v thought=%v close=%v",
				sawSessionNew, sawModelSet, sawThoughtSet, sawSessionClose)
		}
		if newCwd == "" {
			t.Fatalf("session/new missing cwd")
		}
		if _, err := os.Stat(newCwd); !os.IsNotExist(err) {
			t.Fatalf("temp cwd %q was not cleaned up", newCwd)
		}
	})

	t.Run("immediately cancels server permission requests during one-shot prompt", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "ok")
		d := New(cfg)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		// The fake helper echoes our permission response back as an agent_message_chunk.
		got, err := d.CompleteOnce(ctx, domain.OneShotRequest{
			ModelID: "flash",
			Prompt:  "oneshot-perm",
		})
		if err != nil {
			t.Fatalf("CompleteOnce(oneshot-perm): %v", err)
		}
		if !strings.Contains(got, `"cancelled"`) {
			t.Fatalf("expected cancelled permission response, got %q", got)
		}
	})

	t.Run("returns error on non-end_turn stopReason", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "ok")
		d := New(cfg)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if _, err := d.CompleteOnce(ctx, domain.OneShotRequest{
			ModelID: "flash",
			Prompt:  "oneshot-cancelled",
		}); err == nil || !strings.Contains(err.Error(), "cancelled") {
			t.Fatalf("CompleteOnce(cancelled) err = %v, want cancelled error", err)
		}
	})

	t.Run("skips session/close RPC when caller context is already cancelled", func(t *testing.T) {
		cfg, frameLog := fakeConfig(t, "ok")
		d := New(cfg)
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := d.CompleteOnce(ctx, domain.OneShotRequest{
			ModelID: "flash",
			Prompt:  "hold-silent",
		})
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("CompleteOnce(hold-silent) err = %v, want context.DeadlineExceeded", err)
		}
		if elapsed > 1500*time.Millisecond {
			t.Fatalf("CompleteOnce took %v after timeout; expected immediate teardown without session/close wait", elapsed)
		}
		for _, f := range readFrames(t, frameLog) {
			if f.Method == "session/close" {
				t.Fatalf("unexpected session/close RPC after context cancellation")
			}
		}
	})
}
