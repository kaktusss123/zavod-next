package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

type modelWire struct {
	Provider         string                     `json:"provider"`
	ID               string                     `json:"id"`
	Name             string                     `json:"name"`
	Reasoning        bool                       `json:"reasoning"`
	ContextWindow    *int64                     `json:"contextWindow"`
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
	SessionFile   string    `json:"sessionFile"`
	Model         modelWire `json:"model"`
	ThinkingLevel string    `json:"thinkingLevel"`
}

type catalogResult struct {
	availability         string
	models               []domain.ModelInfo
	defaultModelID       string
	defaultThinkingLevel string
}

func (c catalogResult) clone() catalogResult {
	return catalogResult{
		availability:         c.availability,
		models:               cloneModels(c.models),
		defaultModelID:       c.defaultModelID,
		defaultThinkingLevel: c.defaultThinkingLevel,
	}
}

func equalCatalogResult(a, b catalogResult) bool {
	if a.availability != b.availability ||
		a.defaultModelID != b.defaultModelID ||
		a.defaultThinkingLevel != b.defaultThinkingLevel ||
		len(a.models) != len(b.models) {
		return false
	}
	for i := range a.models {
		if a.models[i].ID != b.models[i].ID ||
			a.models[i].DisplayName != b.models[i].DisplayName ||
			a.models[i].Provider != b.models[i].Provider ||
			a.models[i].IsDefault != b.models[i].IsDefault ||
			!slices.Equal(a.models[i].ThinkingLevels, b.models[i].ThinkingLevels) {
			return false
		}
	}
	return true
}

func emptyCatalogResult(availability string) catalogResult {
	return catalogResult{availability: availability}
}

func (d *Driver) newCatalogCache() *transport.CatalogCache[catalogResult] {
	return transport.NewCatalogCache(transport.CatalogCacheConfig[catalogResult]{
		TTL:             d.cfg.ModelListCacheTTL,
		FailureCooldown: d.cfg.ModelListFailureCooldown,
		ProbeTimeout:    d.cfg.ModelListTimeout,
		Probe:           d.probeCatalog,
		Clone:           catalogResult.clone,
		Equal:           equalCatalogResult,
		Empty:           emptyCatalogResult,
	})
}

func cloneModels(models []domain.ModelInfo) []domain.ModelInfo {
	models = slices.Clone(models)
	for i := range models {
		models[i].ThinkingLevels = slices.Clone(models[i].ThinkingLevels)
	}
	return models
}

func (d *Driver) resolveCatalog(ctx context.Context, refresh bool) catalogResult {
	if d.cfg.Models != nil {
		return catalogResult{models: cloneModels(d.cfg.Models), availability: domain.HarnessUnverified}
	}
	if refresh {
		return d.catalog.Refresh(ctx)
	}
	return d.catalog.Get(ctx)
}

func (d *Driver) probeCatalog(ctx context.Context) (catalogResult, error) {
	fetched, binary, err := d.fetchModels(ctx)
	if err != nil {
		slog.Warn("Pi model discovery failed", "binary", binary, "status", transport.ProbeFailure(err))
		return catalogResult{}, err
	}
	if len(fetched.models) == 0 {
		return catalogResult{}, errors.New("pi model discovery returned no models")
	}
	// A non-empty RPC model catalog is sufficient to mark Pi ready.
	fetched.availability = domain.HarnessReady
	return fetched, nil
}

func (d *Driver) fetchModels(ctx context.Context) (res catalogResult, binary string, err error) {
	cfg := d.transportConfig("", "--no-session")
	binary = cfg.Binary
	cwd, err := os.MkdirTemp("", "zavod-pi-probe-*")
	if err != nil {
		return catalogResult{}, binary, err
	}
	defer func() { _ = os.RemoveAll(cwd) }()
	cfg.Dir = cwd

	rpc, err := startRPC(ctx, cfg, nil)
	if rpc != nil {
		defer func() {
			if closeErr := d.closeTransport(rpc); closeErr != nil {
				res = catalogResult{}
				err = errors.Join(err, closeErr)
			}
			if execErr := rpc.stdio.ProcessStartError(); execErr != nil {
				err = errors.Join(err, execErr)
			}
		}()
	}
	if err != nil {
		return catalogResult{}, binary, err
	}
	var state stateWire
	if err := rpc.request(ctx, "get_state", nil, &state); err != nil {
		return catalogResult{}, binary, err
	}
	var catalog struct {
		Models []modelWire `json:"models"`
	}
	if err := rpc.request(ctx, "get_available_models", nil, &catalog); err != nil {
		return catalogResult{}, binary, err
	}
	if catalog.Models == nil {
		return catalogResult{}, binary, fmt.Errorf("pi model discovery response has no models array")
	}
	stateModelID := state.Model.modelID()
	return catalogResult{
		models:               modelCatalog(catalog.Models, stateModelID),
		defaultModelID:       stateModelID,
		defaultThinkingLevel: strings.TrimSpace(state.ThinkingLevel),
	}, binary, nil
}

type piUserSettings struct {
	DefaultProvider      string `json:"defaultProvider"`
	DefaultModel         string `json:"defaultModel"`
	DefaultThinkingLevel string `json:"defaultThinkingLevel"`
}

func (s piUserSettings) modelID() string {
	provider := strings.TrimSpace(s.DefaultProvider)
	model := strings.TrimSpace(s.DefaultModel)
	if provider == "" || model == "" {
		return ""
	}
	return provider + "/" + model
}

func (d *Driver) piSettingsPath() string {
	spec := d.currentLaunchSpec()
	dir := strings.TrimSpace(spec.Env["PI_CODING_AGENT_DIR"])
	if dir == "" {
		dir = strings.TrimSpace(d.cfg.ExtraEnv["PI_CODING_AGENT_DIR"])
	}
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR"))
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		dir = filepath.Join(home, ".pi", "agent")
	}
	return filepath.Join(dir, "settings.json")
}

func (d *Driver) readUserSettings() piUserSettings {
	path := d.piSettingsPath()
	if path == "" {
		return piUserSettings{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return piUserSettings{}
	}
	var s piUserSettings
	if err := json.Unmarshal(data, &s); err != nil {
		return piUserSettings{}
	}
	return s
}

func resolveCapabilityDefaults(cat catalogResult, settings piUserSettings) (modelID, thinkingLevel string) {
	modelCandidates := []string{settings.modelID(), strings.TrimSpace(cat.defaultModelID)}
	thinkingCandidates := []string{strings.TrimSpace(settings.DefaultThinkingLevel), strings.TrimSpace(cat.defaultThinkingLevel)}

	if len(cat.models) == 0 {
		for _, candidate := range modelCandidates {
			if candidate != "" {
				modelID = candidate
				break
			}
		}
		for _, candidate := range thinkingCandidates {
			if candidate != "" {
				thinkingLevel = candidate
				break
			}
		}
		return modelID, thinkingLevel
	}

	var selected *domain.ModelInfo
	for _, candidate := range modelCandidates {
		if candidate == "" {
			continue
		}
		for i := range cat.models {
			if cat.models[i].ID == candidate {
				selected = &cat.models[i]
				modelID = selected.ID
				break
			}
		}
		if selected != nil {
			break
		}
	}
	if selected != nil {
		for _, candidate := range thinkingCandidates {
			if candidate != "" && slices.Contains(selected.ThinkingLevels, candidate) {
				thinkingLevel = candidate
				break
			}
		}
	}
	return modelID, thinkingLevel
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
			ID: id, DisplayName: name, Provider: item.Provider, ThinkingLevels: item.levels(), IsDefault: id == defaultID,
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

// applyDefaultModel aligns IsDefault and the leading default slot with the
// resolved capability default model (e.g. from ~/.pi/agent/settings.json).
func applyDefaultModel(models []domain.ModelInfo, defaultID string) {
	if defaultID == "" || len(models) == 0 {
		return
	}
	defaultIndex := -1
	for i := range models {
		isDef := models[i].ID == defaultID
		models[i].IsDefault = isDef
		if isDef && defaultIndex < 0 {
			defaultIndex = i
		}
	}
	if defaultIndex > 0 {
		model := models[defaultIndex]
		copy(models[1:defaultIndex+1], models[:defaultIndex])
		models[0] = model
	}
}
