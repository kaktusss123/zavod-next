package domain

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	MaxHarnessLaunchCommandArgs = 64
	MaxHarnessLaunchEnvVars     = 128
)

var reservedHarnessEnvKeys = map[string]struct{}{
	"ZAVOD_WATCHDOG_MODE":      {},
	"ZAVOD_PARENT_WATCHDOG_FD": {},
}

// HarnessLaunchSpec describes optional launch wrapper command and environment
// overrides for a single harness on a node.
type HarnessLaunchSpec struct {
	// Command replaces the default harness binary with an argv prefix (for example
	// ["proxychains4", "-q", "agy"] or ["/usr/local/bin/corp-wrap", "agy"]).
	// Drivers append their own protocol arguments after Command.
	Command []string `json:"command,omitempty"`
	// Env injects explicit environment variable overrides on top of the scrubbed
	// child environment.
	Env map[string]string `json:"env,omitempty"`
}

// Clone returns a deep copy of the launch spec.
func (s HarnessLaunchSpec) Clone() HarnessLaunchSpec {
	out := HarnessLaunchSpec{}
	if len(s.Command) > 0 {
		out.Command = slices.Clone(s.Command)
	}
	if len(s.Env) > 0 {
		out.Env = maps.Clone(s.Env)
	}
	return out
}

// IsEmpty reports whether no custom command or environment overrides are configured.
func (s HarnessLaunchSpec) IsEmpty() bool {
	return len(s.Command) == 0 && len(s.Env) == 0
}

// HarnessLaunchEntry describes the effective launch configuration and default
// binary for one registered harness on a node.
type HarnessLaunchEntry struct {
	Harness       string            `json:"harness"`
	DefaultBinary string            `json:"defaultBinary"`
	Command       []string          `json:"command,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
}

// NodeHarnessLaunchConfig holds persisted per-harness launch overrides on a node.
type NodeHarnessLaunchConfig struct {
	Harnesses map[string]HarnessLaunchSpec `json:"harnesses,omitempty"`
}

// NodeHarnessLaunchState is returned to callers inspecting or updating a node's
// harness launch settings.
type NodeHarnessLaunchState struct {
	Harnesses []HarnessLaunchEntry `json:"harnesses"`
}

// ConfigurableHarnessDriver is an optional interface implemented by harness drivers
// that support live launch wrapper/env reconfiguration without restarting the node.
type ConfigurableHarnessDriver interface {
	DefaultBinary() string
	ApplyLaunchSpec(spec HarnessLaunchSpec)
}

// HarnessLaunchConfigService is an optional interface implemented by EngineService
// and peer routers supporting node-scoped harness launch configuration.
type HarnessLaunchConfigService interface {
	GetHarnessLaunchConfig(ctx context.Context) (NodeHarnessLaunchState, error)
	SetHarnessLaunchConfig(ctx context.Context, cfg NodeHarnessLaunchConfig) (NodeHarnessLaunchState, error)
}

// ValidateAndNormalizeHarnessLaunchConfig validates and clones a node harness
// launch configuration. When allowedHarnesses is non-nil, unknown harness names
// are rejected with ErrBadRequest.
func ValidateAndNormalizeHarnessLaunchConfig(
	cfg NodeHarnessLaunchConfig,
	allowedHarnesses map[string]struct{},
) (NodeHarnessLaunchConfig, error) {
	normalized := NodeHarnessLaunchConfig{}
	if len(cfg.Harnesses) == 0 {
		return normalized, nil
	}

	out := make(map[string]HarnessLaunchSpec, len(cfg.Harnesses))
	seen := make(map[string]struct{}, len(cfg.Harnesses))
	for rawName, rawSpec := range cfg.Harnesses {
		name := strings.TrimSpace(rawName)
		if name == "" {
			return NodeHarnessLaunchConfig{}, fmt.Errorf("%w: harness name must not be empty", ErrBadRequest)
		}
		if _, dup := seen[name]; dup {
			return NodeHarnessLaunchConfig{}, fmt.Errorf("%w: duplicate harness %q", ErrBadRequest, name)
		}
		seen[name] = struct{}{}
		if allowedHarnesses != nil {
			if _, ok := allowedHarnesses[name]; !ok {
				return NodeHarnessLaunchConfig{}, fmt.Errorf("%w: unknown harness %q", ErrBadRequest, name)
			}
		}

		spec, err := validateAndNormalizeHarnessLaunchSpec(name, rawSpec)
		if err != nil {
			return NodeHarnessLaunchConfig{}, err
		}
		if !spec.IsEmpty() {
			out[name] = spec
		}
	}
	if len(out) > 0 {
		normalized.Harnesses = out
	}
	return normalized, nil
}

func validateAndNormalizeHarnessLaunchSpec(harness string, spec HarnessLaunchSpec) (HarnessLaunchSpec, error) {
	var out HarnessLaunchSpec

	if len(spec.Command) > MaxHarnessLaunchCommandArgs {
		return HarnessLaunchSpec{}, fmt.Errorf(
			"%w: harness %q command exceeds %d arguments",
			ErrBadRequest,
			harness,
			MaxHarnessLaunchCommandArgs,
		)
	}
	if len(spec.Command) > 0 {
		cmd := make([]string, len(spec.Command))
		for i, arg := range spec.Command {
			if strings.ContainsRune(arg, 0) {
				return HarnessLaunchSpec{}, fmt.Errorf(
					"%w: harness %q command argument contains NUL byte",
					ErrBadRequest,
					harness,
				)
			}
			if i == 0 {
				trimmed := strings.TrimSpace(arg)
				if trimmed == "" {
					return HarnessLaunchSpec{}, fmt.Errorf(
						"%w: harness %q command executable must not be empty",
						ErrBadRequest,
						harness,
					)
				}
				cmd[i] = trimmed
			} else {
				cmd[i] = arg
			}
		}
		out.Command = cmd
	}

	if len(spec.Env) > MaxHarnessLaunchEnvVars {
		return HarnessLaunchSpec{}, fmt.Errorf(
			"%w: harness %q env exceeds %d variables",
			ErrBadRequest,
			harness,
			MaxHarnessLaunchEnvVars,
		)
	}
	if len(spec.Env) > 0 {
		env := make(map[string]string, len(spec.Env))
		for rawKey, val := range spec.Env {
			key := strings.TrimSpace(rawKey)
			if key == "" || strings.ContainsAny(key, "=\x00\r\n") {
				return HarnessLaunchSpec{}, fmt.Errorf(
					"%w: harness %q has invalid env key %q",
					ErrBadRequest,
					harness,
					rawKey,
				)
			}
			if _, dup := env[key]; dup {
				return HarnessLaunchSpec{}, fmt.Errorf(
					"%w: harness %q has duplicate env key %q",
					ErrBadRequest,
					harness,
					key,
				)
			}
			if _, reserved := reservedHarnessEnvKeys[strings.ToUpper(key)]; reserved {
				return HarnessLaunchSpec{}, fmt.Errorf(
					"%w: harness %q env key %q is reserved",
					ErrBadRequest,
					harness,
					key,
				)
			}
			if strings.ContainsRune(val, 0) {
				return HarnessLaunchSpec{}, fmt.Errorf(
					"%w: harness %q env %q value contains NUL byte",
					ErrBadRequest,
					harness,
					key,
				)
			}
			env[key] = val
		}
		out.Env = env
	}

	return out, nil
}
