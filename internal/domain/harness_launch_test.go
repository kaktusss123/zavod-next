package domain

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestHarnessLaunchSpecCloneAndIsEmpty(t *testing.T) {
	t.Parallel()

	var empty HarnessLaunchSpec
	if !empty.IsEmpty() {
		t.Fatal("zero HarnessLaunchSpec should be empty")
	}

	orig := HarnessLaunchSpec{
		Command: []string{"proxychains4", "-q", "agy"},
		Env:     map[string]string{"HTTPS_PROXY": "http://127.0.0.1:8080"},
	}
	if orig.IsEmpty() {
		t.Fatal("populated HarnessLaunchSpec should not be empty")
	}

	cloned := orig.Clone()
	cloned.Command[0] = "mutated"
	cloned.Env["HTTPS_PROXY"] = "mutated"

	if orig.Command[0] != "proxychains4" {
		t.Fatalf("Clone aliased Command slice: %v", orig.Command)
	}
	if orig.Env["HTTPS_PROXY"] != "http://127.0.0.1:8080" {
		t.Fatalf("Clone aliased Env map: %v", orig.Env)
	}
}

func TestValidateAndNormalizeHarnessLaunchConfig(t *testing.T) {
	t.Parallel()

	allowed := map[string]struct{}{
		"agy":   {},
		"codex": {},
		"pi":    {},
	}

	t.Run("normalizes valid entries and drops empty specs", func(t *testing.T) {
		paddedHarness := " agy "
		paddedEnvKey := " HTTPS_PROXY "
		input := NodeHarnessLaunchConfig{
			Harnesses: map[string]HarnessLaunchSpec{
				paddedHarness: {
					Command: []string{" proxychains4 ", "-q", " agy "},
					Env: map[string]string{
						paddedEnvKey: "http://user:pass@proxy.local:8080",
						"EMPTY_VAL":  "",
					},
				},
				"codex": {
					Command: []string{},
					Env:     map[string]string{},
				},
			},
		}

		got, err := ValidateAndNormalizeHarnessLaunchConfig(input, allowed)
		if err != nil {
			t.Fatalf("ValidateAndNormalizeHarnessLaunchConfig: %v", err)
		}
		if len(got.Harnesses) != 1 {
			t.Fatalf("len(Harnesses) = %d, want 1 (%+v)", len(got.Harnesses), got.Harnesses)
		}
		spec, ok := got.Harnesses["agy"]
		if !ok {
			t.Fatalf("missing normalized agy key: %+v", got.Harnesses)
		}
		wantCmd := []string{"proxychains4", "-q", " agy "}
		if !slices.Equal(spec.Command, wantCmd) {
			t.Fatalf("Command = %q, want %q", spec.Command, wantCmd)
		}
		if spec.Env["HTTPS_PROXY"] != "http://user:pass@proxy.local:8080" || spec.Env["EMPTY_VAL"] != "" {
			t.Fatalf("unexpected Env: %+v", spec.Env)
		}
		if _, exists := got.Harnesses["codex"]; exists {
			t.Fatalf("expected empty codex spec to be omitted: %+v", got.Harnesses)
		}

		// Mutating original input must not affect normalized output.
		input.Harnesses[paddedHarness].Command[1] = "changed"
		input.Harnesses[paddedHarness].Env[paddedEnvKey] = "changed"
		if spec.Command[1] != "-q" || spec.Env["HTTPS_PROXY"] != "http://user:pass@proxy.local:8080" {
			t.Fatalf("normalized config aliased input: %+v", spec)
		}
	})

	t.Run("all empty specs normalize to nil Harnesses map", func(t *testing.T) {
		got, err := ValidateAndNormalizeHarnessLaunchConfig(NodeHarnessLaunchConfig{
			Harnesses: map[string]HarnessLaunchSpec{
				"codex": {},
			},
		}, allowed)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Harnesses != nil {
			t.Fatalf("Harnesses = %+v, want nil", got.Harnesses)
		}
	})

	t.Run("nil allowedHarnesses permits arbitrary non-empty names", func(t *testing.T) {
		got, err := ValidateAndNormalizeHarnessLaunchConfig(NodeHarnessLaunchConfig{
			Harnesses: map[string]HarnessLaunchSpec{
				"future-harness": {Command: []string{"wrapper", "future"}},
			},
		}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got.Harnesses) != 1 {
			t.Fatalf("len(Harnesses) = %d, want 1", len(got.Harnesses))
		}
	})

	tooManyArgs := make([]string, MaxHarnessLaunchCommandArgs+1)
	for i := range tooManyArgs {
		tooManyArgs[i] = "arg"
	}
	tooManyEnv := make(map[string]string, MaxHarnessLaunchEnvVars+1)
	for i := range MaxHarnessLaunchEnvVars + 1 {
		tooManyEnv[fmt.Sprintf("KEY_%d", i)] = "val"
	}

	paddedDuplicateHarness := " agy "
	paddedDuplicateEnvKey := " HTTP_PROXY "

	invalidCases := []struct {
		name string
		cfg  NodeHarnessLaunchConfig
	}{
		{
			name: "empty harness name",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"  ": {Command: []string{"agy"}}},
			},
		},
		{
			name: "duplicate harness after trim",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{
					"agy":                  {Command: []string{"agy"}},
					paddedDuplicateHarness: {Command: []string{"other"}},
				},
			},
		},
		{
			name: "duplicate env key after trim",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{
					"codex": {Env: map[string]string{"HTTP_PROXY": "a", paddedDuplicateEnvKey: "b"}},
				},
			},
		},
		{
			name: "unknown harness",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"unknown": {Command: []string{"unknown"}}},
			},
		},
		{
			name: "empty executable",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"agy": {Command: []string{"   ", "--flag"}}},
			},
		},
		{
			name: "NUL byte in command arg",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"agy": {Command: []string{"agy", "bad\x00arg"}}},
			},
		},
		{
			name: "exceeds max command args",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"agy": {Command: tooManyArgs}},
			},
		},
		{
			name: "empty env key",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"codex": {Env: map[string]string{"  ": "1"}}},
			},
		},
		{
			name: "env key contains equals",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"codex": {Env: map[string]string{"A=B": "1"}}},
			},
		},
		{
			name: "env key contains newline",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"codex": {Env: map[string]string{"A\nB": "1"}}},
			},
		},
		{
			name: "env key contains carriage return",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"codex": {Env: map[string]string{"A\rB": "1"}}},
			},
		},
		{
			name: "env key contains NUL",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"codex": {Env: map[string]string{"A\x00B": "1"}}},
			},
		},
		{
			name: "env value contains NUL",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"codex": {Env: map[string]string{"HTTP_PROXY": "http://bad\x00"}}},
			},
		},
		{
			name: "reserved ZAVOD_WATCHDOG_MODE uppercase",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"codex": {Env: map[string]string{"ZAVOD_WATCHDOG_MODE": "1"}}},
			},
		},
		{
			name: "reserved ZAVOD_WATCHDOG_MODE lowercase",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"codex": {Env: map[string]string{"zavod_watchdog_mode": "1"}}},
			},
		},
		{
			name: "reserved ZAVOD_PARENT_WATCHDOG_FD",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"codex": {Env: map[string]string{"ZAVOD_PARENT_WATCHDOG_FD": "3"}}},
			},
		},
		{
			name: "exceeds max env vars",
			cfg: NodeHarnessLaunchConfig{
				Harnesses: map[string]HarnessLaunchSpec{"pi": {Env: tooManyEnv}},
			},
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateAndNormalizeHarnessLaunchConfig(tc.cfg, allowed)
			if !errors.Is(err, ErrBadRequest) {
				t.Fatalf("ValidateAndNormalizeHarnessLaunchConfig() err = %v, want ErrBadRequest", err)
			}
		})
	}
}
