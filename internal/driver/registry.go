package driver

import (
	"context"
	"fmt"
	"sort"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/agy"
	"github.com/kaktusss123/zavod-next/internal/driver/claude"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/driver/pi"
)

// Registry maps harness names to their HarnessDriver implementations.
type Registry struct {
	drivers map[string]domain.HarnessDriver
}

// NewRegistry creates a driver registry populated with the given drivers.
func NewRegistry(drivers ...domain.HarnessDriver) *Registry {
	reg := &Registry{
		drivers: make(map[string]domain.HarnessDriver, len(drivers)),
	}
	for _, d := range drivers {
		if d != nil && d.Name() != "" {
			reg.drivers[d.Name()] = d
		}
	}
	return reg
}

// NewDefaultRegistry creates a Registry with the built-in harnesses.
func NewDefaultRegistry(codexCfg codex.Config, agyCfg agy.Config, piCfg pi.Config, claudeCfg claude.Config) *Registry {
	return NewRegistry(codex.New(codexCfg), agy.New(agyCfg), pi.New(piCfg), claude.New(claudeCfg))
}

// Get returns the HarnessDriver registered under harness name, or domain.ErrNotFound.
func (r *Registry) Get(harness string) (domain.HarnessDriver, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: harness %q", domain.ErrNotFound, harness)
	}
	d, ok := r.drivers[harness]
	if !ok {
		return nil, fmt.Errorf("%w: harness %q", domain.ErrNotFound, harness)
	}
	return d, nil
}

// Names returns registered harness names in sorted order.
func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	names := make([]string, 0, len(r.drivers))
	for name := range r.drivers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Capabilities collects capabilities from all registered drivers in deterministic order.
func (r *Registry) Capabilities(ctx context.Context) ([]domain.Capabilities, error) {
	names := r.Names()
	caps := make([]domain.Capabilities, 0, len(names))
	for _, name := range names {
		c, err := r.drivers[name].Capabilities(ctx)
		if err != nil {
			return nil, fmt.Errorf("capabilities for %s: %w", name, err)
		}
		caps = append(caps, c)
	}
	return caps, nil
}
