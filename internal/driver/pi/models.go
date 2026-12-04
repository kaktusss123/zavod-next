package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type modelWire struct {
	Provider         string                     `json:"provider"`
	ID               string                     `json:"id"`
	Name             string                     `json:"name"`
	Reasoning        bool                       `json:"reasoning"`
	ThinkingLevelMap map[string]json.RawMessage `json:"thinkingLevelMap"`
}

func (m modelWire) modelID() string {
	if m.Provider == "" || m.ID == "" {
		return ""
	}
	return m.Provider + "/" + m.ID
}

func (m modelWire) levels() []string {
	if !m.Reasoning {
		return nil
	}
	var levels []string
	for i, level := range []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"} {
		value, explicit := m.ThinkingLevelMap[level]
		if (explicit && bytes.Equal(value, []byte("null"))) || (!explicit && i >= 5) {
			continue
		}
		levels = append(levels, level)
	}
	return levels
}

type stateWire struct {
	SessionFile string    `json:"sessionFile"`
	Model       modelWire `json:"model"`
}

type catalogCache struct {
	mu       sync.Mutex
	models   []domain.ModelInfo
	expires  time.Time
	inflight chan struct{}
}

func cloneModels(models []domain.ModelInfo) []domain.ModelInfo {
	models = slices.Clone(models)
	for i := range models {
		models[i].ThinkingLevels = slices.Clone(models[i].ThinkingLevels)
	}
	return models
}

func (d *Driver) resolveModels(ctx context.Context) []domain.ModelInfo {
	if d.cfg.Models != nil {
		return cloneModels(d.cfg.Models)
	}
	for {
		d.catalog.mu.Lock()
		if time.Now().Before(d.catalog.expires) {
			models := cloneModels(d.catalog.models)
			d.catalog.mu.Unlock()
			return models
		}
		if ctx.Err() != nil {
			d.catalog.mu.Unlock()
			return nil
		}
		inflight := d.catalog.inflight
		if inflight == nil {
			inflight = make(chan struct{})
			d.catalog.inflight = inflight
			go d.refreshModels(inflight)
		}
		d.catalog.mu.Unlock()

		select {
		case <-inflight:
		case <-ctx.Done():
			return nil
		}
	}
}

func (d *Driver) refreshModels(inflight chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), d.cfg.ModelListTimeout)
	defer cancel()
	models, err := d.fetchModels(ctx)
	ttl := d.cfg.ModelListCacheTTL
	if err != nil {
		slog.Warn("Pi model discovery failed", "binary", d.cfg.BinaryPath, "error", err)
		ttl = d.cfg.ModelListFailureCooldown
	}
	d.catalog.mu.Lock()
	defer d.catalog.mu.Unlock()
	d.catalog.models = models
	d.catalog.expires = time.Now().Add(ttl)
	d.catalog.inflight = nil
	close(inflight)
}

func (d *Driver) fetchModels(ctx context.Context) (models []domain.ModelInfo, err error) {
	cwd, err := os.MkdirTemp("", "zavod-pi-probe-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(cwd) }()

	rpc, err := startRPC(ctx, d.transportConfig(cwd, "--no-session"), nil)
	if rpc != nil {
		defer func() {
			if closeErr := d.closeTransport(rpc); closeErr != nil {
				models = nil
				err = errors.Join(err, closeErr)
			}
			if execErr := rpc.stdio.ProcessStartError(); execErr != nil {
				err = errors.Join(err, execErr)
			}
		}()
	}
	if err != nil {
		return nil, err
	}
	var state stateWire
	if err := rpc.request(ctx, "get_state", nil, &state); err != nil {
		return nil, err
	}
	var catalog struct {
		Models []modelWire `json:"models"`
	}
	if err := rpc.request(ctx, "get_available_models", nil, &catalog); err != nil {
		return nil, err
	}
	if catalog.Models == nil {
		return nil, fmt.Errorf("pi model discovery response has no models array")
	}
	return modelCatalog(catalog.Models, state.Model.modelID()), nil
}

func modelCatalog(items []modelWire, defaultID string) []domain.ModelInfo {
	models := make([]domain.ModelInfo, 0, len(items))
	seen := make(map[string]bool, len(items))
	defaultIndex := 0
	for _, item := range items {
		id := item.modelID()
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(item.Name)
		if name == "" {
			name = id
		}
		if id == defaultID {
			defaultIndex = len(models)
		}
		models = append(models, domain.ModelInfo{
			ID: id, DisplayName: name, ThinkingLevels: item.levels(), IsDefault: id == defaultID,
		})
	}
	// The API's model selector uses the first entry as the default.
	if defaultIndex > 0 {
		model := models[defaultIndex]
		copy(models[1:defaultIndex+1], models[:defaultIndex])
		models[0] = model
	}
	return models
}
