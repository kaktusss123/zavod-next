package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

type optionValue struct {
	Value   string        `json:"value"`
	Name    string        `json:"name"`
	Options []optionValue `json:"options"`
}

type configOption struct {
	ID           string        `json:"id"`
	Category     string        `json:"category"`
	CurrentValue string        `json:"currentValue"`
	Options      []optionValue `json:"options"`
}

type sessionMetadata struct {
	SessionID     string            `json:"sessionId"`
	ConfigOptions []json.RawMessage `json:"configOptions"`
	Models        struct {
		CurrentModelID  string `json:"currentModelId"`
		AvailableModels []struct {
			ID   string `json:"modelId"`
			Name string `json:"name"`
		} `json:"availableModels"`
	} `json:"models"`
	Modes struct {
		CurrentModeID  string `json:"currentModeId"`
		AvailableModes []struct {
			ID string `json:"id"`
		} `json:"availableModes"`
	} `json:"modes"`
}

type sessionOptions struct {
	model   configOption
	thought configOption
	mode    configOption
}

func (m sessionMetadata) options() sessionOptions {
	return parseConfigOptions(m.ConfigOptions)
}

func parseConfigOptions(rawOptions []json.RawMessage) sessionOptions {
	var options sessionOptions
	for _, raw := range rawOptions {
		var option configOption
		if err := json.Unmarshal(raw, &option); err != nil {
			// Other ACP config options can have non-string values.
			continue
		}
		switch {
		case option.ID == "model" || option.Category == "model":
			options.model = option
		case option.ID == "thought_level" || option.Category == "thought_level":
			options.thought = option
		case option.ID == "mode" || option.Category == "mode":
			options.mode = option
		}
	}
	return options
}

func flattenOptions(options []optionValue) []optionValue {
	var values []optionValue
	for _, option := range options {
		if len(option.Options) > 0 {
			values = append(values, flattenOptions(option.Options)...)
		} else if option.Value != "" {
			values = append(values, option)
		}
	}
	return values
}

var orderedEfforts = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

func splitModelEffort(id string) (string, string) {
	i := strings.LastIndexByte(id, '-')
	if i > 0 && slices.Contains(orderedEfforts, id[i+1:]) {
		return id[:i], id[i+1:]
	}
	return id, ""
}

func sortEfforts(efforts []string) []string {
	rank := func(effort string) int {
		if i := slices.Index(orderedEfforts, effort); i >= 0 {
			return i
		}
		return len(orderedEfforts)
	}
	sort.Slice(efforts, func(i, j int) bool {
		a, b := rank(efforts[i]), rank(efforts[j])
		if a != b {
			return a < b
		}
		return efforts[i] < efforts[j]
	})
	return slices.Compact(efforts)
}

type catalog struct {
	availability          string
	models                []domain.ModelInfo
	modes                 []string
	defaultModelID        string
	defaultThinkingLevel  string
	defaultPermissionMode string
}

func (m sessionMetadata) catalog() catalog {
	opts := m.options()
	var result catalog
	ids := make(map[string]bool)
	addModel := func(id, name string) {
		if id == "" || ids[id] {
			return
		}
		ids[id] = true
		if name = strings.TrimSpace(name); name == "" {
			name = id
		}
		result.models = append(result.models, domain.ModelInfo{ID: id, DisplayName: name})
	}

	variants := make(map[string][]string)
	direct := make(map[string]bool)
	for _, model := range m.Models.AvailableModels {
		base, effort := splitModelEffort(model.ID)
		if effort == "" {
			direct[base] = true
		} else if !slices.Contains(variants[base], effort) {
			variants[base] = append(variants[base], effort)
		}
	}
	if modelValues := flattenOptions(opts.model.Options); len(modelValues) > 0 {
		for _, model := range modelValues {
			addModel(model.Value, model.Name)
		}
	} else {
		for _, model := range m.Models.AvailableModels {
			base, effort := splitModelEffort(model.ID)
			if effort != "" && (direct[base] || len(variants[base]) > 1) {
				if !direct[base] {
					name := strings.TrimSpace(model.Name)
					if i := strings.LastIndex(name, " ("); i >= 0 && strings.HasSuffix(name, ")") {
						name = name[:i]
					}
					addModel(base, name)
				}
			} else {
				addModel(model.ID, model.Name)
			}
		}
	}

	current := strings.TrimSpace(opts.model.CurrentValue)
	if current == "" {
		current = strings.TrimSpace(m.Models.CurrentModelID)
	}
	if base, _ := splitModelEffort(current); !ids[current] && ids[base] {
		current = base
	}
	addModel(current, current)
	if current != "" && ids[current] {
		result.defaultModelID = current
	}
	var defaultModel *domain.ModelInfo
	for i := range result.models {
		model := &result.models[i]
		levels := variants[model.ID]
		if model.ID == current {
			if active := flattenOptions(opts.thought.Options); len(active) > 0 {
				levels = make([]string, 0, len(active))
				for _, thought := range active {
					levels = append(levels, thought.Value)
				}
			}
			defaultModel = model
		}
		model.ThinkingLevels = sortEfforts(levels)
	}

	if defaultModel != nil {
		thought := strings.TrimSpace(opts.thought.CurrentValue)
		if thought != "" && (len(defaultModel.ThinkingLevels) == 0 || slices.Contains(defaultModel.ThinkingLevels, thought)) {
			result.defaultThinkingLevel = thought
		} else if base, effort := splitModelEffort(strings.TrimSpace(m.Models.CurrentModelID)); effort != "" && base == defaultModel.ID && slices.Contains(defaultModel.ThinkingLevels, effort) {
			result.defaultThinkingLevel = effort
		}
	}

	result.modes = m.nativeModes(opts)
	defaultMode := strings.TrimSpace(opts.mode.CurrentValue)
	if defaultMode == "" {
		defaultMode = strings.TrimSpace(m.Modes.CurrentModeID)
	}
	if defaultMode != "" && slices.Contains(result.modes, defaultMode) {
		result.defaultPermissionMode = defaultMode
	}
	return result
}

func (m sessionMetadata) nativeModes(opts sessionOptions) []string {
	var modes []string
	add := func(id string) {
		if id != "" && id != domain.PermissionModeZavodAutoApprove && !slices.Contains(modes, id) {
			modes = append(modes, id)
		}
	}
	for _, mode := range m.Modes.AvailableModes {
		add(mode.ID)
	}
	if len(modes) == 0 {
		for _, mode := range flattenOptions(opts.mode.Options) {
			add(mode.Value)
		}
	}
	return modes
}

func autoApproveBase(modes []string) string {
	// session/load may omit mode metadata entirely. Use the same ACP
	// fallback as discovery and require the native setter to succeed.
	if len(modes) == 0 || slices.Contains(modes, "auto") {
		return "auto"
	}
	if slices.Contains(modes, "default") {
		return "default"
	}
	return ""
}

func (c catalog) clone() catalog {
	c.models = slices.Clone(c.models)
	for i := range c.models {
		c.models[i].ThinkingLevels = slices.Clone(c.models[i].ThinkingLevels)
	}
	c.modes = slices.Clone(c.modes)
	return c
}

func fallbackCatalog() catalog {
	return catalog{modes: []string{"default", "accept-edits", "auto", "plan"}}
}

var knownPermissionModeKinds = map[string]domain.PermissionModeKind{
	domain.PermissionModeZavodAutoApprove: domain.PermissionModeKindZavodAutoApprove,
	"default":                             domain.PermissionModeKindManual,
	"accept-edits":                        domain.PermissionModeKindAcceptEdits,
	"auto":                                domain.PermissionModeKindAutomatic,
	"plan":                                domain.PermissionModeKindPlan,
}

// permissionModeKinds classifies advertised modes with verified semantics.
func permissionModeKinds(modes []string) map[string]domain.PermissionModeKind {
	var kinds map[string]domain.PermissionModeKind
	for _, mode := range modes {
		kind, ok := knownPermissionModeKinds[mode]
		if !ok {
			continue
		}
		if kinds == nil {
			kinds = make(map[string]domain.PermissionModeKind, len(knownPermissionModeKinds))
		}
		kinds[mode] = kind
	}
	return kinds
}

type catalogFetch struct {
	done   chan struct{}
	result catalog
}

type catalogCache struct {
	mu         sync.Mutex
	generation uint64
	result     catalog
	expires    time.Time
	inflight   *catalogFetch
}

func (d *Driver) catalogGeneration() uint64 {
	cache := &d.catalogCache
	cache.mu.Lock()
	gen := cache.generation
	cache.mu.Unlock()
	return gen
}

// recordOpenedCatalog repairs a degraded or empty cached model catalog after a live session
// opens cleanly (for instance after a temporary proxy outage caused an auth_required probe).
// Healthy, unexpired caches are left untouched; session/load openings only clear a cached
// failure cooldown so the next Capabilities probe runs a clean session/new discovery instead
// of caching per-session defaults or a partial model list.
func (d *Driver) recordOpenedCatalog(gen uint64, fromNewSession bool, opened catalog) {
	if d.cfg.Models != nil {
		return
	}
	cache := &d.catalogCache
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.generation != gen {
		return
	}
	if cache.result.availability == domain.HarnessReady && len(cache.result.models) > 0 && time.Now().Before(cache.expires) {
		return
	}
	if fromNewSession && len(opened.models) > 0 {
		next := opened.clone()
		if len(next.modes) == 0 {
			next.modes = fallbackCatalog().modes
		}
		next.availability = domain.HarnessReady
		cache.generation++
		cache.result = next
		cache.expires = time.Now().Add(d.cfg.ModelListCacheTTL)
		cache.inflight = nil
		return
	}
	// Clear any cached failure cooldown (e.g. after session/load or empty metadata) so the
	// next Capabilities probe immediately fetches the authoritative catalog via session/new.
	if cache.result.availability != domain.HarnessReady || len(cache.result.models) == 0 {
		cache.generation++
		cache.expires = time.Time{}
		cache.inflight = nil
	}
}

func (d *Driver) invalidateCatalogCache() {
	cache := &d.catalogCache
	cache.mu.Lock()
	cache.generation++
	cache.result = catalog{}
	cache.expires = time.Time{}
	cache.inflight = nil
	cache.mu.Unlock()
}

func (d *Driver) resolveCatalog(ctx context.Context) catalog {
	if d.cfg.Models != nil {
		catalog := fallbackCatalog()
		catalog.models = d.cfg.Models
		catalog.availability = domain.HarnessUnverified
		return catalog.clone()
	}

	cache := &d.catalogCache
	cache.mu.Lock()
	if time.Now().Before(cache.expires) {
		result := cache.result.clone()
		cache.mu.Unlock()
		return result
	}
	if ctx.Err() != nil {
		if len(cache.result.models) > 0 {
			result := cache.result.clone()
			cache.mu.Unlock()
			return result
		}
		cache.mu.Unlock()
		return fallbackCatalog()
	}
	if fetch := cache.inflight; fetch != nil {
		cache.mu.Unlock()
		select {
		case <-fetch.done:
			return fetch.result.clone()
		case <-ctx.Done():
			cache.mu.Lock()
			if len(cache.result.models) > 0 {
				result := cache.result.clone()
				cache.mu.Unlock()
				return result
			}
			cache.mu.Unlock()
			return fallbackCatalog()
		}
	}
	fetch := &catalogFetch{done: make(chan struct{})}
	fetchGen := cache.generation
	cache.inflight = fetch
	cache.mu.Unlock()

	result, err := d.fetchCatalog(ctx)
	ttl := d.cfg.ModelListCacheTTL
	cache.mu.Lock()
	if err != nil {
		ttl = d.cfg.ModelListFailureCooldown
		result = fallbackCatalog()
		if cache.generation == fetchGen && len(cache.result.models) > 0 {
			result = cache.result
		}
		result.availability = transport.ProbeFailure(err)
		var rpcErr *transport.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == -32000 {
			result.availability = domain.HarnessAuthRequired
		}
	} else if len(result.modes) == 0 {
		result.modes = fallbackCatalog().modes
	}
	if ctx.Err() == nil && cache.generation == fetchGen {
		cache.result, cache.expires = result, time.Now().Add(ttl)
	}
	if cache.inflight == fetch {
		cache.inflight = nil
	}
	fetch.result = result
	close(fetch.done)
	cache.mu.Unlock()
	return result.clone()
}

func (d *Driver) fetchCatalog(ctx context.Context) (_ catalog, err error) {
	probeCtx, cancel := context.WithTimeout(ctx, d.cfg.ModelListTimeout)
	defer cancel()

	cwd, err := os.MkdirTemp("", "zavod-agy-probe-*")
	if err != nil {
		return catalog{}, err
	}
	defer func() { _ = os.RemoveAll(cwd) }()

	tr, err := d.startTransport(probeCtx, cwd, cwd, nil, nil, nil)
	if tr != nil {
		defer func() { err = errors.Join(err, d.closeTransport(tr), tr.ProcessStartError()) }()
	}
	if err != nil {
		return catalog{}, err
	}
	supportsAuthStatus, err := initialize(probeCtx, tr)
	if err != nil {
		return catalog{}, err
	}
	if supportsAuthStatus {
		var status struct {
			State string `json:"state"`
		}
		if err := call(probeCtx, tr, "auth/status", struct{}{}, &status); err != nil {
			return catalog{}, err
		}
		if status.State == "unauthenticated" {
			return catalog{}, transport.ErrAuthRequired
		}
	}
	var opened sessionMetadata
	if err := call(probeCtx, tr, "session/new", newSessionParams(cwd, ""), &opened); err != nil {
		return catalog{}, err
	}
	if opened.SessionID == "" {
		return catalog{}, fmt.Errorf("agy session/new response missing sessionId")
	}
	closeCtx, cancelClose := context.WithTimeout(probeCtx, 2*time.Second)
	defer cancelClose()
	_ = call(closeCtx, tr, "session/close", sessionRef{opened.SessionID}, nil)
	result := opened.catalog()
	if len(result.models) == 0 {
		return catalog{}, fmt.Errorf("agy session/new returned no models")
	}
	result.availability = domain.HarnessReady
	return result, nil
}
