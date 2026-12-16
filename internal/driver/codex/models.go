package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

const maxModelListPages = 10

type modelListParams struct {
	Cursor string `json:"cursor,omitempty"`
}

type reasoningEffortWire struct {
	ReasoningEffort string `json:"reasoningEffort"`
	Description     string `json:"description,omitempty"`
}

type serviceTierOptionWire struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type modelListItemWire struct {
	ID                        string                  `json:"id"`
	Model                     string                  `json:"model"`
	DisplayName               string                  `json:"displayName"`
	Hidden                    bool                    `json:"hidden"`
	IsDefault                 bool                    `json:"isDefault"`
	SupportedReasoningEfforts []reasoningEffortWire   `json:"supportedReasoningEfforts"`
	DefaultReasoningEffort    string                  `json:"defaultReasoningEffort"`
	ServiceTiers              []serviceTierOptionWire `json:"serviceTiers"`
	DefaultServiceTier        string                  `json:"defaultServiceTier"`
}

type modelListResponse struct {
	Data       []modelListItemWire `json:"data"`
	NextCursor *string             `json:"nextCursor"`
}

type permissionProfileListParams struct {
	Cursor string `json:"cursor,omitempty"`
}

type permissionProfileItemWire struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Allowed *bool  `json:"allowed"`
}

type permissionProfileListResponse struct {
	Data       []permissionProfileItemWire `json:"data"`
	NextCursor *string                     `json:"nextCursor"`
}

type configRequirementsWire struct {
	AllowedApprovalPolicies   *[]json.RawMessage `json:"allowedApprovalPolicies"`
	AllowedApprovalsReviewers *[]string          `json:"allowedApprovalsReviewers"`
	AllowedSandboxModes       *[]string          `json:"allowedSandboxModes"`
	AllowedPermissionProfiles map[string]bool    `json:"allowedPermissionProfiles"`
}

type configRequirementsReadResponse struct {
	Requirements *configRequirementsWire `json:"requirements"`
}

type configReadResponse struct {
	Config struct {
		Model                *string         `json:"model"`
		ModelReasoningEffort *string         `json:"model_reasoning_effort"`
		ApprovalPolicy       json.RawMessage `json:"approval_policy"`
		SandboxMode          *string         `json:"sandbox_mode"`
		ApprovalsReviewer    *string         `json:"approvals_reviewer"`
		ServiceTier          *string         `json:"service_tier"`
	} `json:"config"`
}

type modelCatalog struct {
	availability          string
	models                []domain.ModelInfo
	modes                 []string
	defaultModelID        string
	defaultThinkingLevel  string
	defaultServiceTier    string
	defaultPermissionMode string
}

func (c modelCatalog) clone() modelCatalog {
	return modelCatalog{
		availability:          c.availability,
		models:                cloneModels(c.models),
		modes:                 slices.Clone(c.modes),
		defaultModelID:        c.defaultModelID,
		defaultThinkingLevel:  c.defaultThinkingLevel,
		defaultServiceTier:    c.defaultServiceTier,
		defaultPermissionMode: c.defaultPermissionMode,
	}
}

func equalModelCatalog(a, b modelCatalog) bool {
	if a.availability != b.availability ||
		a.defaultModelID != b.defaultModelID ||
		a.defaultThinkingLevel != b.defaultThinkingLevel ||
		a.defaultServiceTier != b.defaultServiceTier ||
		a.defaultPermissionMode != b.defaultPermissionMode ||
		!slices.Equal(a.modes, b.modes) ||
		len(a.models) != len(b.models) {
		return false
	}
	for i := range a.models {
		if a.models[i].ID != b.models[i].ID ||
			a.models[i].DisplayName != b.models[i].DisplayName ||
			a.models[i].IsDefault != b.models[i].IsDefault ||
			a.models[i].DefaultServiceTier != b.models[i].DefaultServiceTier ||
			!slices.Equal(a.models[i].ThinkingLevels, b.models[i].ThinkingLevels) ||
			!slices.Equal(a.models[i].ServiceTiers, b.models[i].ServiceTiers) {
			return false
		}
	}
	return true
}

func emptyModelCatalog(availability string) modelCatalog {
	return modelCatalog{availability: availability}
}

func cloneModels(models []domain.ModelInfo) []domain.ModelInfo {
	if len(models) == 0 {
		return nil
	}
	out := make([]domain.ModelInfo, len(models))
	for i, m := range models {
		out[i] = domain.ModelInfo{
			ID:                 m.ID,
			DisplayName:        m.DisplayName,
			ThinkingLevels:     append([]string(nil), m.ThinkingLevels...),
			ServiceTiers:       slices.Clone(m.ServiceTiers),
			DefaultServiceTier: m.DefaultServiceTier,
			IsDefault:          m.IsDefault,
		}
	}
	return out
}

var knownCodexPermissionModeKinds = map[string]domain.PermissionModeKind{
	"read-only":  domain.PermissionModeKindReadOnly,
	"on-request": domain.PermissionModeKindWorkspaceOnRequest,
	"auto":       domain.PermissionModeKindAutomatic,
	"never":      domain.PermissionModeKindUnrestricted,
}

func permissionModeKinds(modes []string) map[string]domain.PermissionModeKind {
	var kinds map[string]domain.PermissionModeKind
	for _, mode := range modes {
		kind, ok := knownCodexPermissionModeKinds[mode]
		if !ok {
			continue
		}
		if kinds == nil {
			kinds = make(map[string]domain.PermissionModeKind, len(modes))
		}
		kinds[mode] = kind
	}
	return kinds
}

func (d *Driver) newCatalogCache() *transport.CatalogCache[modelCatalog] {
	return transport.NewCatalogCache(transport.CatalogCacheConfig[modelCatalog]{
		TTL:             d.cfg.ModelListCacheTTL,
		FailureCooldown: d.cfg.ModelListFailureCooldown,
		ProbeTimeout:    d.cfg.ModelListTimeout,
		Probe:           d.fetchCatalog,
		Clone:           modelCatalog.clone,
		Equal:           equalModelCatalog,
		Empty:           emptyModelCatalog,
	})
}

func (d *Driver) resolveCatalog(ctx context.Context, refresh bool) modelCatalog {
	if len(d.cfg.Models) > 0 {
		return modelCatalog{
			models:       cloneModels(d.cfg.Models),
			availability: domain.HarnessUnverified,
		}
	}
	if refresh {
		return d.catalogCache.Refresh(ctx)
	}
	return d.catalogCache.Get(ctx)
}

func isMethodNotFound(err error) bool {
	var rpcErr *transport.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == -32601
}

func (d *Driver) fetchCatalog(ctx context.Context) (_ modelCatalog, err error) {
	fetchCtx, cancel := context.WithTimeout(ctx, d.cfg.ModelListTimeout)
	defer cancel()

	tr, err := transport.Start(fetchCtx, d.baseTransportConfig())
	if tr != nil {
		defer func() {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), d.cfg.CloseGrace+time.Second)
			defer closeCancel()
			err = errors.Join(err, d.closeTr(closeCtx, tr), tr.ProcessStartError())
		}()
	}
	if err != nil {
		return modelCatalog{}, err
	}
	if err := d.initialize(fetchCtx, tr); err != nil {
		return modelCatalog{}, err
	}
	availability, err := probeAccount(fetchCtx, tr)
	if err != nil {
		return modelCatalog{}, err
	}

	var allItems []modelListItemWire
	seenCursors := make(map[string]struct{})
	cursor := ""
	for range maxModelListPages {
		res := tr.Call(fetchCtx, "model/list", modelListParams{Cursor: cursor}, nil)
		if res.Err != nil {
			return modelCatalog{}, fmt.Errorf("codex model/list: %w", res.Err)
		}
		var resp modelListResponse
		if err := json.Unmarshal(res.Result, &resp); err != nil {
			return modelCatalog{}, fmt.Errorf("decode codex model/list response: %w", err)
		}
		allItems = append(allItems, resp.Data...)

		if resp.NextCursor == nil {
			break
		}
		next := strings.TrimSpace(*resp.NextCursor)
		if next == "" {
			break
		}
		if _, seen := seenCursors[next]; seen {
			break
		}
		seenCursors[next] = struct{}{}
		cursor = next
	}

	models, defaultModelID, defaultEfforts := mapModelListItems(allItems)
	if len(models) == 0 {
		return modelCatalog{}, errors.New("codex model/list returned no visible models")
	}

	profiles, err := probePermissionProfiles(fetchCtx, tr)
	if err != nil {
		return modelCatalog{}, err
	}
	reqs, err := probeConfigRequirements(fetchCtx, tr)
	if err != nil {
		return modelCatalog{}, err
	}
	effectiveCfg, err := d.probeEffectiveConfig(fetchCtx, tr)
	if err != nil {
		return modelCatalog{}, err
	}

	modes := buildCodexPermissionModes(availability, profiles, reqs)
	resolvedModelID, resolvedThinkingLevel, resolvedServiceTier, resolvedPermissionMode := resolveCapabilityDefaults(
		models,
		defaultModelID,
		defaultEfforts,
		effectiveCfg,
		modes,
	)

	return modelCatalog{
		availability:          availability,
		models:                models,
		modes:                 modes,
		defaultModelID:        resolvedModelID,
		defaultThinkingLevel:  resolvedThinkingLevel,
		defaultServiceTier:    resolvedServiceTier,
		defaultPermissionMode: resolvedPermissionMode,
	}, nil
}

// Read the configured account without refreshing tokens or submitting a turn.
func probeAccount(ctx context.Context, tr *transport.JsonRpcStdioTransport) (string, error) {
	res := tr.Call(ctx, "account/read", map[string]bool{"refreshToken": false}, nil)
	if res.Err != nil {
		if isMethodNotFound(res.Err) {
			return domain.HarnessUnverified, nil
		}
		return "", res.Err
	}
	var state struct {
		RequiresAuth *bool `json:"requiresOpenaiAuth"`
		Account      *struct {
			Type string `json:"type"`
		} `json:"account"`
	}
	if err := json.Unmarshal(res.Result, &state); err != nil {
		return "", err
	}
	if state.RequiresAuth == nil {
		return "", errors.New("codex account/read response missing requiresOpenaiAuth")
	}
	if !*state.RequiresAuth {
		// An external provider can still require its own credentials.
		return domain.HarnessUnverified, nil
	}
	if state.Account == nil {
		return "", transport.ErrAuthRequired
	}
	if state.Account.Type == "" {
		return "", errors.New("codex account/read response missing account type")
	}
	return domain.HarnessReady, nil
}

func probePermissionProfiles(ctx context.Context, tr *transport.JsonRpcStdioTransport) (map[string]bool, error) {
	profiles := make(map[string]bool)
	seenCursors := make(map[string]struct{})
	cursor := ""
	for range maxModelListPages {
		res := tr.Call(ctx, "permissionProfile/list", permissionProfileListParams{Cursor: cursor}, nil)
		if res.Err != nil {
			if isMethodNotFound(res.Err) {
				return nil, nil
			}
			return nil, fmt.Errorf("codex permissionProfile/list: %w", res.Err)
		}
		var resp permissionProfileListResponse
		if err := json.Unmarshal(res.Result, &resp); err != nil {
			return nil, fmt.Errorf("decode codex permissionProfile/list response: %w", err)
		}
		for _, item := range resp.Data {
			id := strings.TrimSpace(item.ID)
			if id == "" {
				id = strings.TrimSpace(item.Name)
			}
			if id == "" {
				continue
			}
			allowed := true
			if item.Allowed != nil {
				allowed = *item.Allowed
			}
			profiles[id] = allowed
		}
		if resp.NextCursor == nil {
			break
		}
		next := strings.TrimSpace(*resp.NextCursor)
		if next == "" {
			break
		}
		if _, seen := seenCursors[next]; seen {
			break
		}
		seenCursors[next] = struct{}{}
		cursor = next
	}
	return profiles, nil
}

func probeConfigRequirements(ctx context.Context, tr *transport.JsonRpcStdioTransport) (*configRequirementsWire, error) {
	res := tr.Call(ctx, "configRequirements/read", map[string]any{}, nil)
	if res.Err != nil {
		if isMethodNotFound(res.Err) {
			return nil, nil
		}
		return nil, fmt.Errorf("codex configRequirements/read: %w", res.Err)
	}
	var resp configRequirementsReadResponse
	if err := json.Unmarshal(res.Result, &resp); err != nil {
		return nil, fmt.Errorf("decode codex configRequirements/read response: %w", err)
	}
	return resp.Requirements, nil
}

func (d *Driver) probeEffectiveConfig(ctx context.Context, tr *transport.JsonRpcStdioTransport) (codexUserConfig, error) {
	res := tr.Call(ctx, "config/read", map[string]any{}, nil)
	if res.Err != nil {
		if isMethodNotFound(res.Err) {
			return d.readUserConfig(), nil
		}
		return codexUserConfig{}, fmt.Errorf("codex config/read: %w", res.Err)
	}
	var resp configReadResponse
	if err := json.Unmarshal(res.Result, &resp); err != nil {
		return codexUserConfig{}, fmt.Errorf("decode codex config/read response: %w", err)
	}
	var cfg codexUserConfig
	if resp.Config.Model != nil {
		cfg.model = strings.TrimSpace(*resp.Config.Model)
	}
	if resp.Config.ModelReasoningEffort != nil {
		cfg.modelReasoningEffort = strings.TrimSpace(*resp.Config.ModelReasoningEffort)
	}
	if len(resp.Config.ApprovalPolicy) > 0 {
		var policy string
		if json.Unmarshal(resp.Config.ApprovalPolicy, &policy) == nil {
			cfg.approvalPolicy = strings.TrimSpace(policy)
		}
	}
	if resp.Config.SandboxMode != nil {
		cfg.sandboxMode = strings.TrimSpace(*resp.Config.SandboxMode)
	}
	if resp.Config.ApprovalsReviewer != nil {
		cfg.approvalsReviewer = strings.TrimSpace(*resp.Config.ApprovalsReviewer)
	}
	if resp.Config.ServiceTier != nil {
		cfg.serviceTier = strings.TrimSpace(*resp.Config.ServiceTier)
	}
	return cfg, nil
}

func buildCodexPermissionModes(
	availability string,
	profiles map[string]bool,
	reqs *configRequirementsWire,
) []string {
	profileAllowed := func(profileID string) bool {
		if reqs != nil && reqs.AllowedPermissionProfiles != nil {
			if allowed, exists := reqs.AllowedPermissionProfiles[profileID]; exists && !allowed {
				return false
			}
		}
		if profiles != nil {
			return profiles[profileID]
		}
		return true
	}
	sandboxAllowed := func(sandbox string) bool {
		if reqs == nil || reqs.AllowedSandboxModes == nil {
			return true
		}
		return slices.Contains(*reqs.AllowedSandboxModes, sandbox)
	}
	approvalAllowed := func(policy string) bool {
		if reqs == nil || reqs.AllowedApprovalPolicies == nil {
			return true
		}
		for _, raw := range *reqs.AllowedApprovalPolicies {
			var s string
			if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) == policy {
				return true
			}
		}
		return false
	}
	reviewerAllowed := func(reviewers ...string) bool {
		if reqs == nil || reqs.AllowedApprovalsReviewers == nil {
			return true
		}
		for _, want := range reviewers {
			if slices.Contains(*reqs.AllowedApprovalsReviewers, want) {
				return true
			}
		}
		return false
	}

	var modes []string
	if profileAllowed(":read-only") && sandboxAllowed("read-only") && approvalAllowed("on-request") && reviewerAllowed("user") {
		modes = append(modes, "read-only")
	}
	if profileAllowed(":workspace") && sandboxAllowed("workspace-write") && approvalAllowed("on-request") && reviewerAllowed("user") {
		modes = append(modes, "on-request")
	}
	if availability == domain.HarnessReady &&
		profileAllowed(":workspace") &&
		sandboxAllowed("workspace-write") &&
		approvalAllowed("on-request") &&
		reviewerAllowed("auto_review", "guardian_subagent") {
		modes = append(modes, "auto")
	}
	if profileAllowed(":danger-full-access") && sandboxAllowed("danger-full-access") && approvalAllowed("never") {
		modes = append(modes, "never")
	}
	return modes
}

func resolveCapabilityDefaults(
	models []domain.ModelInfo,
	listDefaultModelID string,
	listDefaultEfforts map[string]string,
	userCfg codexUserConfig,
	modes []string,
) (modelID, thinkingLevel, serviceTier, permissionMode string) {
	findModel := func(id string) *domain.ModelInfo {
		if id == "" {
			return nil
		}
		for i := range models {
			if models[i].ID == id {
				return &models[i]
			}
		}
		return nil
	}

	selected := findModel(userCfg.model)
	if selected == nil {
		selected = findModel(listDefaultModelID)
	}
	if selected != nil {
		modelID = selected.ID
	}

	targetModel := selected
	if targetModel == nil && len(models) > 0 {
		targetModel = &models[0]
	}

	if effort := strings.TrimSpace(userCfg.modelReasoningEffort); effort != "" {
		if targetModel != nil && slices.Contains(targetModel.ThinkingLevels, effort) {
			thinkingLevel = effort
		}
	}
	if thinkingLevel == "" && selected != nil {
		if effort := listDefaultEfforts[selected.ID]; effort != "" && slices.Contains(selected.ThinkingLevels, effort) {
			thinkingLevel = effort
		}
	}

	if tier := strings.TrimSpace(userCfg.serviceTier); tier != "" {
		if targetModel != nil && isAllowedServiceTier(targetModel.ServiceTiers, tier) {
			serviceTier = tier
		}
	}
	if serviceTier == "" && selected != nil && selected.DefaultServiceTier != "" &&
		isAllowedServiceTier(selected.ServiceTiers, selected.DefaultServiceTier) {
		serviceTier = selected.DefaultServiceTier
	}

	sandbox := strings.ToLower(strings.TrimSpace(userCfg.sandboxMode))
	approval := strings.ToLower(strings.TrimSpace(userCfg.approvalPolicy))
	reviewer := strings.ToLower(strings.TrimSpace(userCfg.approvalsReviewer))
	var candidate string
	switch {
	case sandbox == "danger-full-access" || approval == "never":
		candidate = "never"
	case sandbox == "read-only":
		candidate = "read-only"
	case reviewer == "auto_review" || reviewer == "guardian_subagent":
		candidate = "auto"
	case approval == "on-request":
		candidate = "on-request"
	}
	if candidate != "" && slices.Contains(modes, candidate) {
		permissionMode = candidate
	}
	return modelID, thinkingLevel, serviceTier, permissionMode
}

func mapModelListItems(items []modelListItemWire) ([]domain.ModelInfo, string, map[string]string) {
	defaults := make([]domain.ModelInfo, 0, len(items))
	others := make([]domain.ModelInfo, 0, len(items))
	seenIDs := make(map[string]struct{}, len(items))
	var (
		defaultModelID string
		defaultEfforts map[string]string
	)

	for _, item := range items {
		if item.Hidden {
			continue
		}
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = strings.TrimSpace(item.Model)
		}
		if id == "" {
			continue
		}
		if _, dup := seenIDs[id]; dup {
			continue
		}
		seenIDs[id] = struct{}{}

		displayName := strings.TrimSpace(item.DisplayName)
		if displayName == "" {
			displayName = id
		}

		levels := mapThinkingLevels(item.SupportedReasoningEfforts)
		tiers := mapServiceTiers(item.ServiceTiers)
		defaultTier := strings.TrimSpace(item.DefaultServiceTier)
		if !isAllowedServiceTier(tiers, defaultTier) {
			defaultTier = ""
		}
		info := domain.ModelInfo{
			ID:                 id,
			DisplayName:        displayName,
			ThinkingLevels:     levels,
			ServiceTiers:       tiers,
			DefaultServiceTier: defaultTier,
		}
		if effort := strings.TrimSpace(item.DefaultReasoningEffort); effort != "" && slices.Contains(levels, effort) {
			if defaultEfforts == nil {
				defaultEfforts = make(map[string]string)
			}
			defaultEfforts[id] = effort
		}
		if item.IsDefault {
			if defaultModelID == "" {
				defaultModelID = id
			}
			defaults = append(defaults, info)
		} else {
			others = append(others, info)
		}
	}

	return append(defaults, others...), defaultModelID, defaultEfforts
}

func mapThinkingLevels(efforts []reasoningEffortWire) []string {
	if len(efforts) == 0 {
		return nil
	}
	levels := make([]string, 0, len(efforts))
	seen := make(map[string]struct{}, len(efforts))
	for _, e := range efforts {
		level := strings.TrimSpace(e.ReasoningEffort)
		if level == "" {
			continue
		}
		if _, dup := seen[level]; dup {
			continue
		}
		seen[level] = struct{}{}
		levels = append(levels, level)
	}
	if len(levels) == 0 {
		return nil
	}
	return levels
}

func mapServiceTiers(raw []serviceTierOptionWire) []domain.ServiceTierOption {
	if len(raw) == 0 {
		return nil
	}
	tiers := make([]domain.ServiceTierOption, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		name := strings.TrimSpace(item.Name)
		if name == "" {
			name = id
		}
		tiers = append(tiers, domain.ServiceTierOption{
			ID:          id,
			Name:        name,
			Description: strings.TrimSpace(item.Description),
		})
	}
	if len(tiers) == 0 {
		return nil
	}
	return tiers
}

func isAllowedServiceTier(tiers []domain.ServiceTierOption, tier string) bool {
	if len(tiers) == 0 || tier == "" {
		return false
	}
	if tier == "default" {
		return true
	}
	return slices.ContainsFunc(tiers, func(t domain.ServiceTierOption) bool {
		return t.ID == tier
	})
}
