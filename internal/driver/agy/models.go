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
	c.models = cloneModels(c.models)
	c.modes = slices.Clone(c.modes)
	return c
}

func cloneModels(models []domain.ModelInfo) []domain.ModelInfo {
	if len(models) == 0 {
		return nil
	}
	out := make([]domain.ModelInfo, len(models))
	for i, m := range models {
		out[i] = domain.ModelInfo{
			ID:             m.ID,
			DisplayName:    m.DisplayName,
			ThinkingLevels: slices.Clone(m.ThinkingLevels),
			IsDefault:      m.IsDefault,
		}
	}
	return out
}

func modelsEqual(a, b []domain.ModelInfo) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID ||
			a[i].DisplayName != b[i].DisplayName ||
			a[i].IsDefault != b[i].IsDefault ||
			!slices.Equal(a[i].ThinkingLevels, b[i].ThinkingLevels) {
			return false
		}
	}
	return true
}

func hasModelID(models []domain.ModelInfo, id string) bool {
	if id == "" {
		return false
	}
	for _, m := range models {
		if m.ID == id {
			return true
		}
	}
	return false
}

func equalCatalog(a, b catalog) bool {
	return a.availability == b.availability &&
		a.defaultModelID == b.defaultModelID &&
		a.defaultThinkingLevel == b.defaultThinkingLevel &&
		a.defaultPermissionMode == b.defaultPermissionMode &&
		slices.Equal(a.modes, b.modes) &&
		modelsEqual(a.models, b.models)
}

func emptyCatalog(availability string) catalog {
	return catalog{availability: availability}
}

func classifyCatalogError(err error) string {
	var rpcErr *transport.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == -32000 {
		return domain.HarnessAuthRequired
	}
	return transport.ProbeFailure(err)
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

func (d *Driver) newCatalogCache() *transport.CatalogCache[catalog] {
	return transport.NewCatalogCache(transport.CatalogCacheConfig[catalog]{
		TTL:             d.cfg.ModelListCacheTTL,
		FailureCooldown: d.cfg.ModelListFailureCooldown,
		ProbeTimeout:    d.cfg.ModelListTimeout,
		Probe:           d.fetchCatalog,
		Clone:           catalog.clone,
		Equal:           equalCatalog,
		Empty:           emptyCatalog,
		ClassifyError:   classifyCatalogError,
	})
}

func (d *Driver) catalogGeneration() uint64 {
	return d.catalogCache.Generation()
}

// recordOpenedCatalog updates the cached catalog after a live session opens cleanly.
// For session/new, it repairs degraded/expired caches and also updates a cached ready
// entry whenever the observed models or modes changed. For session/load, degraded
// caches clear their failure cooldown so the next probe runs session/new, while a
// cached ready entry updates if session/load reported a different non-empty model or
// mode set.
func (d *Driver) recordOpenedCatalog(gen uint64, fromNewSession bool, opened catalog) {
	if d.cfg.Models != nil {
		return
	}
	d.catalogCache.UpdateIfGeneration(gen, func(cur catalog, hasValue, expired bool) (catalog, transport.LiveUpdateAction) {
		degraded := !hasValue || cur.availability != domain.HarnessReady || len(cur.models) == 0
		if fromNewSession && len(opened.models) > 0 {
			next := opened.clone()
			next.availability = domain.HarnessReady
			if degraded || expired || !modelsEqual(cur.models, next.models) || !slices.Equal(cur.modes, next.modes) {
				return next, transport.LiveUpdateReplace
			}
			return cur, transport.LiveUpdateNoop
		}
		if degraded {
			return catalog{}, transport.LiveUpdateClearCooldown
		}
		next := cur.clone()
		changed := false
		if len(opened.models) > 0 && !modelsEqual(cur.models, opened.models) {
			next.models = cloneModels(opened.models)
			if !hasModelID(next.models, next.defaultModelID) {
				next.defaultModelID = opened.defaultModelID
				next.defaultThinkingLevel = opened.defaultThinkingLevel
			}
			changed = true
		}
		if len(opened.modes) > 0 && !slices.Equal(cur.modes, opened.modes) {
			next.modes = slices.Clone(opened.modes)
			if next.defaultPermissionMode != "" && !slices.Contains(next.modes, next.defaultPermissionMode) {
				next.defaultPermissionMode = opened.defaultPermissionMode
			}
			changed = true
		}
		if changed {
			return next, transport.LiveUpdateReplace
		}
		return cur, transport.LiveUpdateNoop
	})
}

func (d *Driver) resolveCatalog(ctx context.Context, refresh bool) catalog {
	if d.cfg.Models != nil {
		return catalog{
			models:       cloneModels(d.cfg.Models),
			availability: domain.HarnessUnverified,
		}
	}
	if refresh {
		return d.catalogCache.Refresh(ctx)
	}
	return d.catalogCache.Get(ctx)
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
