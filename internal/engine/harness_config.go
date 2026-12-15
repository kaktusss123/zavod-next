package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const harnessLaunchConfigFile = "harnesses.json"

var (
	_ domain.HarnessLaunchConfigService = (*Engine)(nil)

	preferredHarnessOrder = []string{"agy", "codex", "pi"}
)

type persistedHarnessLaunchConfig struct {
	Harnesses map[string]domain.HarnessLaunchSpec `json:"harnesses"`
}

func (e *Engine) loadHarnessLaunchConfigOnStart() error {
	if e.cfg.DataDir == "" {
		return nil
	}
	path := filepath.Join(e.cfg.DataDir, harnessLaunchConfigFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read harness launch config %s: %w", path, err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("parse harness launch config %s: expected JSON object", path)
	}
	var cfg domain.NodeHarnessLaunchConfig
	if err := json.Unmarshal(trimmed, &cfg); err != nil {
		return fmt.Errorf("parse harness launch config %s: %w", path, err)
	}
	normalized, err := domain.ValidateAndNormalizeHarnessLaunchConfig(cfg, nil)
	if err != nil {
		return fmt.Errorf("invalid harness launch config %s: %w", path, err)
	}

	e.harnessConfigMu.Lock()
	e.harnessLaunchCfg = normalized
	e.applyHarnessLaunchConfigLocked(normalized)
	e.harnessConfigMu.Unlock()
	e.invalidateQuotaCache()
	return nil
}

// GetHarnessLaunchConfig returns the effective per-harness launch wrapper and
// environment overrides for every registered driver in deterministic order.
func (e *Engine) GetHarnessLaunchConfig(ctx context.Context) (domain.NodeHarnessLaunchState, error) {
	if err := ctx.Err(); err != nil {
		return domain.NodeHarnessLaunchState{}, err
	}
	e.harnessConfigMu.Lock()
	defer e.harnessConfigMu.Unlock()
	return e.snapshotHarnessLaunchStateLocked(), nil
}

// SetHarnessLaunchConfig validates, persists, and live-applies per-harness
// launch overrides across all registered configurable drivers.
func (e *Engine) SetHarnessLaunchConfig(
	ctx context.Context,
	cfg domain.NodeHarnessLaunchConfig,
) (domain.NodeHarnessLaunchState, error) {
	if err := ctx.Err(); err != nil {
		return domain.NodeHarnessLaunchState{}, err
	}
	normalized, err := domain.ValidateAndNormalizeHarnessLaunchConfig(cfg, e.registeredHarnesses())
	if err != nil {
		return domain.NodeHarnessLaunchState{}, err
	}

	e.harnessConfigMu.Lock()
	defer e.harnessConfigMu.Unlock()

	if e.cfg.DataDir != "" {
		if err := persistHarnessLaunchConfig(e.cfg.DataDir, normalized); err != nil {
			return domain.NodeHarnessLaunchState{}, err
		}
	}

	e.harnessLaunchCfg = normalized
	e.applyHarnessLaunchConfigLocked(normalized)
	e.invalidateQuotaCache()
	return e.snapshotHarnessLaunchStateLocked(), nil
}

func (e *Engine) applyHarnessLaunchConfigLocked(cfg domain.NodeHarnessLaunchConfig) {
	for name, drv := range e.drivers {
		configurable, ok := drv.(domain.ConfigurableHarnessDriver)
		if !ok {
			continue
		}
		var spec domain.HarnessLaunchSpec
		if stored, exists := cfg.Harnesses[name]; exists {
			spec = stored.Clone()
		}
		configurable.ApplyLaunchSpec(spec)
	}
}

func (e *Engine) snapshotHarnessLaunchStateLocked() domain.NodeHarnessLaunchState {
	names := e.orderedDriverNames()
	entries := make([]domain.HarnessLaunchEntry, 0, len(names))
	for _, name := range names {
		drv := e.drivers[name]
		spec := e.harnessLaunchCfg.Harnesses[name]

		cmd := slices.Clone(spec.Command)
		if cmd == nil {
			cmd = []string{}
		}
		env := maps.Clone(spec.Env)
		if env == nil {
			env = map[string]string{}
		}

		entries = append(entries, domain.HarnessLaunchEntry{
			Harness:       name,
			DefaultBinary: driverDefaultBinary(name, drv),
			Command:       cmd,
			Env:           env,
		})
	}
	return domain.NodeHarnessLaunchState{Harnesses: entries}
}

func (e *Engine) registeredHarnesses() map[string]struct{} {
	allowed := make(map[string]struct{}, len(e.drivers))
	for name := range e.drivers {
		allowed[name] = struct{}{}
	}
	return allowed
}

func (e *Engine) orderedDriverNames() []string {
	if len(e.drivers) == 0 {
		return nil
	}
	names := make([]string, 0, len(e.drivers))
	seen := make(map[string]struct{}, len(e.drivers))
	for _, preferred := range preferredHarnessOrder {
		if _, ok := e.drivers[preferred]; ok {
			names = append(names, preferred)
			seen[preferred] = struct{}{}
		}
	}
	var rest []string
	for name := range e.drivers {
		if _, ok := seen[name]; !ok {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	return append(names, rest...)
}

func driverDefaultBinary(name string, drv domain.HarnessDriver) string {
	if configurable, ok := drv.(domain.ConfigurableHarnessDriver); ok {
		if bin := strings.TrimSpace(configurable.DefaultBinary()); bin != "" {
			return bin
		}
	}
	if bin := strings.TrimSpace(drv.Name()); bin != "" {
		return bin
	}
	return name
}

func persistHarnessLaunchConfig(dataDir string, cfg domain.NodeHarnessLaunchConfig) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create data directory %q: %w", dataDir, err)
	}
	harnesses := cfg.Harnesses
	if harnesses == nil {
		harnesses = map[string]domain.HarnessLaunchSpec{}
	}
	raw, err := json.MarshalIndent(persistedHarnessLaunchConfig{Harnesses: harnesses}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal harness launch config: %w", err)
	}
	raw = append(raw, '\n')

	target := filepath.Join(dataDir, harnessLaunchConfigFile)
	tmp, err := os.CreateTemp(dataDir, ".harnesses-*.json")
	if err != nil {
		return fmt.Errorf("create temp harness launch config: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp harness launch config: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp harness launch config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp harness launch config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp harness launch config: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("rename harness launch config to %s: %w", target, err)
	}
	cleanup = false
	if err := os.Chmod(target, 0o600); err != nil {
		return fmt.Errorf("chmod %s: %w", target, err)
	}
	return nil
}
