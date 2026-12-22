package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var (
	_ domain.SessionSearchService = (*Engine)(nil)
	_ domain.NodeSettingsService  = (*Engine)(nil)
)

func (e *Engine) applyCachedNodeSettings(state domain.NodeSettingsState) {
	changed := false
	e.nodeSettingsMu.Lock()
	if !e.nodeSettingsLoaded || state.Version > e.nodeSettingsVersion {
		e.nodeSettings = state.Settings
		e.nodeSettingsVersion = state.Version
		e.nodeSettingsLoaded = true
		changed = true
	}
	e.nodeSettingsMu.Unlock()

	if !changed || e.cfg.OnNodeSettingsApplied == nil {
		return
	}
	e.nodeSettingsApplyMu.Lock()
	defer e.nodeSettingsApplyMu.Unlock()
	e.nodeSettingsMu.RLock()
	latest := e.nodeSettings
	e.nodeSettingsMu.RUnlock()
	e.cfg.OnNodeSettingsApplied(latest)
}

// MCPSessionAccessMode returns the node's live ZAVOD MCP session tool access mode.
func (e *Engine) MCPSessionAccessMode() domain.MCPSessionAccessMode {
	e.nodeSettingsMu.RLock()
	mode := e.nodeSettings.EffectiveMCPSessionAccessMode()
	e.nodeSettingsMu.RUnlock()
	return mode
}

func (e *Engine) subagentWakeMode() string {
	e.nodeSettingsMu.RLock()
	mode := e.nodeSettings.EffectiveSubagentWakeMode()
	e.nodeSettingsMu.RUnlock()
	return mode
}

func (e *Engine) decorateNodeSettingsState(ctx context.Context, state *domain.NodeSettingsState) {
	idleMins := int(e.cfg.HarnessIdleTimeout / time.Minute)
	if e.cfg.HarnessIdleTimeout > 0 && idleMins == 0 {
		idleMins = 1
	}
	coldDays := int(e.cfg.DefaultColdArchiveAge / (24 * time.Hour))
	if e.cfg.DefaultColdArchiveAge > 0 && coldDays == 0 {
		coldDays = 1
	}
	state.EffectiveDefaults = &domain.NodeEffectiveDefaults{
		HarnessIdleTimeoutMinutes: idleMins,
		ShareCodexAppServer:       e.cfg.DefaultShareCodexAppServer,
		ColdArchiveAgeDays:        coldDays,
	}
	if e.storageStatsReader != nil {
		if stats, err := e.storageStatsReader.NodeStorageStats(ctx); err == nil {
			state.StorageStats = &stats
		} else {
			e.cfg.Logger.Warn("read node storage stats", "err", err)
		}
	}
}

func (e *Engine) loadNodeSettingsOnStart(ctx context.Context) error {
	if e.nodeSettingsStore == nil {
		return nil
	}
	state, err := e.nodeSettingsStore.GetNodeSettings(ctx)
	if err != nil {
		return fmt.Errorf("load node settings on start: %w", err)
	}
	e.applyCachedNodeSettings(state)
	return nil
}

// SearchSessions executes a bounded SQLite FTS5 full-text search across session
// titles and finalized messages on this node.
func (e *Engine) SearchSessions(
	ctx context.Context,
	query string,
	limit int,
	includeArchived bool,
) (domain.SessionSearchResult, error) {
	if e.searchStore == nil {
		return domain.SessionSearchResult{}, fmt.Errorf("%w: server search is not supported", domain.ErrUnsupportedCapability)
	}
	meta, err := e.nodeMeta(ctx)
	if err != nil {
		return domain.SessionSearchResult{}, err
	}
	return e.searchStore.SearchSessions(ctx, meta.NodeID, query, limit, includeArchived)
}

// GetNodeSettings returns the persisted versioned settings for this node.
func (e *Engine) GetNodeSettings(ctx context.Context) (domain.NodeSettingsState, error) {
	if e.nodeSettingsStore == nil {
		return domain.NodeSettingsState{}, fmt.Errorf("%w: node settings are not supported", domain.ErrUnsupportedCapability)
	}
	state, err := e.nodeSettingsStore.GetNodeSettings(ctx)
	if err != nil {
		return domain.NodeSettingsState{}, err
	}
	e.applyCachedNodeSettings(state)
	e.decorateNodeSettingsState(ctx, &state)
	return state, nil
}

// UpdateNodeSettings validates and atomically updates versioned node settings
// using optimistic concurrency (expectedVersion).
func (e *Engine) UpdateNodeSettings(
	ctx context.Context,
	req domain.UpdateNodeSettingsRequest,
) (domain.NodeSettingsState, error) {
	if e.nodeSettingsStore == nil {
		return domain.NodeSettingsState{}, fmt.Errorf("%w: node settings are not supported", domain.ErrUnsupportedCapability)
	}
	state, err := e.nodeSettingsStore.UpdateNodeSettings(ctx, req.ExpectedVersion, req.Settings)
	if err != nil {
		return domain.NodeSettingsState{}, err
	}
	e.applyCachedNodeSettings(state)
	e.decorateNodeSettingsState(ctx, &state)
	return state, nil
}

func (e *Engine) permissionRulesForHarness(harness string) (domain.HarnessPermissionRules, bool) {
	key := strings.TrimSpace(strings.ToLower(harness))
	if key == "" {
		return domain.HarnessPermissionRules{}, false
	}
	e.nodeSettingsMu.RLock()
	rules, ok := e.nodeSettings.PermissionRules[key]
	e.nodeSettingsMu.RUnlock()
	// Shared and Ask belong to agy. A legacy wildcard grant must never
	// approve an ACP request on the user's behalf in a native mode.
	if key == "agy" {
		rules.Allow = nil
	}
	if !ok || (len(rules.Allow) == 0 && len(rules.Deny) == 0) {
		return domain.HarnessPermissionRules{}, false
	}
	return domain.HarnessPermissionRules{
		Allow: slices.Clone(rules.Allow),
		Deny:  slices.Clone(rules.Deny),
	}, true
}

type pendingAutoDialogDelivery struct {
	baseCtx context.Context
	cmd     domain.RespondDialogCmd
	lease   domain.DialogAnswerLease
	target  dialogDeliveryTarget
}

// beginAutoPermissionDialogLocked evaluates automatic permission rules and
// claims the answering lease while OnDialogOpen still holds commitPublishMu.
// Doing pending -> answering synchronously keeps PatchSession from revoking
// auto-approval between decision and lease, and prevents an auto-approved
// dialog from briefly flipping the session to waiting_input and resetting
// status_changed_at.
func (e *Engine) beginAutoPermissionDialogLocked(
	ctx context.Context,
	dialog domain.Dialog,
	target dialogDeliveryTarget,
) *pendingAutoDialogDelivery {
	if dialog.RequestID == "" ||
		(dialog.Kind != "confirm" && dialog.Kind != "permission") ||
		(len(dialog.PayloadJSON) == 0 && len(dialog.SchemaJSON) == 0) {
		return nil
	}
	e.nodeSettingsMu.RLock()
	hasAnyRules := len(e.nodeSettings.PermissionRules) > 0
	e.nodeSettingsMu.RUnlock()
	if (!hasAnyRules && !dialog.AutoApproveOnce) || e.isAdmissionClosed() {
		return nil
	}
	baseCtx := e.baseCtx
	if baseCtx == nil || baseCtx.Err() != nil {
		return nil
	}
	if target.blocked || target.driver == nil || target.launchID == 0 {
		return nil
	}
	sess, err := e.store.GetSession(ctx, dialog.SessionID)
	if err != nil {
		return nil
	}
	decision := e.automaticPermissionDecision(sess, dialog)
	if decision == "" {
		return nil
	}
	answerJSON, err := json.Marshal(map[string]string{"decision": decision})
	if err != nil {
		return nil
	}
	cmd := domain.RespondDialogCmd{
		CommandID:  "auto-perm-" + dialog.RequestID,
		SessionID:  dialog.SessionID,
		RequestID:  dialog.RequestID,
		AnswerJSON: answerJSON,
	}
	lease, err := e.store.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  cmd.CommandID,
		BodyHash:   computeBodyHash(cmd.AnswerJSON),
		SessionID:  cmd.SessionID,
		RequestID:  cmd.RequestID,
		AttemptID:  newID(),
		AnswerJSON: cmd.AnswerJSON,
	})
	if err != nil || lease.Replayed {
		return nil
	}
	return &pendingAutoDialogDelivery{
		baseCtx: baseCtx,
		cmd:     cmd,
		lease:   lease,
		target:  target,
	}
}

func (e *Engine) dispatchAutoPermissionDialog(auto *pendingAutoDialogDelivery) {
	if auto == nil {
		return
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		_, _ = e.runDialogDelivery(auto.baseCtx, auto.cmd, auto.lease, auto.target)
	}()
}

func (e *Engine) automaticPermissionDecision(sess domain.Session, dialog domain.Dialog) string {
	dialog.AutoApproveOnce = dialog.AutoApproveOnce && sess.Harness == "agy" && sess.PermissionMode == domain.PermissionModeZavodAutoApprove
	rules, ok := e.permissionRulesForHarness(sess.Harness)
	if !ok && !dialog.AutoApproveOnce {
		return ""
	}
	decision, _ := matchPermissionDialogAgainstRules(dialog, rules)
	return decision
}

var (
	allowDecisionOrder = []string{"allow", "accept", "approved", "allow_once"}
	denyDecisionOrder  = []string{"deny", "decline", "denied", "reject_once", "reject", "abort", "cancel"}
)

type permissionSchemaDescriptor struct {
	Permission *struct {
		ActionKind string `json:"actionKind"`
		Command    string `json:"command"`
		Target     string `json:"target"`
	} `json:"x-zavod-permission"`
	Properties *struct {
		Decision *struct {
			AnyOf []struct {
				Const  json.RawMessage `json:"const"`
				Option *struct {
					Kind string `json:"kind"`
				} `json:"x-zavod-option"`
			} `json:"anyOf"`
		} `json:"decision"`
	} `json:"properties"`
}

func extractInputStrings(obj map[string]any, keys ...string) []string {
	if len(obj) == 0 {
		return nil
	}
	out := make([]string, 0, 2)
	for _, key := range keys {
		if raw, ok := obj[key]; ok {
			if s, ok := raw.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
	}
	return out
}

func matchPermissionDialogAgainstRules(
	dialog domain.Dialog,
	rules domain.HarnessPermissionRules,
) (string, string) {
	var schema permissionSchemaDescriptor
	if len(dialog.SchemaJSON) > 0 {
		if err := json.Unmarshal(dialog.SchemaJSON, &schema); err != nil && dialog.AutoApproveOnce {
			return "", ""
		}
	}

	var payload struct {
		ToolName           string            `json:"toolName"`
		Command            string            `json:"command"`
		CommandLine        string            `json:"CommandLine"`
		Path               string            `json:"path"`
		TargetFile         string            `json:"TargetFile"`
		FilePath           string            `json:"file_path"`
		FilePathCamel      string            `json:"filePath"`
		Title              string            `json:"title"`
		Message            string            `json:"message"`
		Description        string            `json:"description"`
		AvailableDecisions []json.RawMessage `json:"availableDecisions"`
		ToolCall           *struct {
			Title    string         `json:"title"`
			Kind     string         `json:"kind"`
			RawInput map[string]any `json:"rawInput"`
			Args     map[string]any `json:"args"`
		} `json:"toolCall"`
	}
	if len(dialog.PayloadJSON) > 0 {
		if err := json.Unmarshal(dialog.PayloadJSON, &payload); err != nil {
			return "", ""
		}
	}

	authoritative := make([]string, 0, 6)
	structured := make([]string, 0, 12)
	freeform := make([]string, 0, 4)
	addUnique := func(dst *[]string, s string) {
		if trimmed := strings.TrimSpace(s); trimmed != "" && !slices.Contains(*dst, trimmed) {
			*dst = append(*dst, trimmed)
		}
	}
	addAuthoritative := func(s string) {
		addUnique(&authoritative, s)
	}
	addStructured := func(s string) {
		addUnique(&structured, s)
	}
	addFreeform := func(s string) {
		addUnique(&freeform, s)
	}

	// Authoritative normalized metadata emitted by drivers (e.g. agy/codex).
	// When present, Allow rules evaluate ONLY these normalized descriptors so raw
	// conflicting toolCall.rawInput/args fields cleared by the driver cannot
	// bypass fail-closed permission checks.
	if schema.Permission != nil {
		ak := strings.TrimSpace(schema.Permission.ActionKind)
		cmd := strings.TrimSpace(schema.Permission.Command)
		tgt := strings.TrimSpace(schema.Permission.Target)
		addAuthoritative(ak)
		addAuthoritative(cmd)
		addAuthoritative(tgt)
		if ak != "" && cmd != "" {
			addAuthoritative(ak + "(" + cmd + ")")
		}
		if ak != "" && tgt != "" {
			addAuthoritative(ak + "(" + tgt + ")")
		}
	}

	toolName := strings.TrimSpace(payload.ToolName)
	addStructured(toolName)
	for _, cmd := range []string{payload.Command, payload.CommandLine} {
		if c := strings.TrimSpace(cmd); c != "" {
			addStructured(c)
			if toolName != "" {
				addStructured(toolName + "(" + c + ")")
			}
		}
	}
	for _, p := range []string{payload.Path, payload.TargetFile, payload.FilePath, payload.FilePathCamel} {
		if cleaned := strings.TrimSpace(p); cleaned != "" {
			addStructured(cleaned)
			if toolName != "" {
				addStructured(toolName + "(" + cleaned + ")")
			}
		}
	}

	if payload.ToolCall != nil {
		kind := strings.TrimSpace(payload.ToolCall.Kind)
		addStructured(kind)
		for _, m := range []map[string]any{payload.ToolCall.RawInput, payload.ToolCall.Args} {
			for _, cmd := range extractInputStrings(m, "command", "CommandLine", "cmd") {
				addStructured(cmd)
				if kind != "" {
					addStructured(kind + "(" + cmd + ")")
				}
			}
			for _, p := range extractInputStrings(m, "path", "Path", "TargetFile", "file_path", "filePath", "target") {
				addStructured(p)
				if kind != "" {
					addStructured(kind + "(" + p + ")")
				}
			}
		}
		addFreeform(payload.ToolCall.Title)
	}
	addFreeform(payload.Title)
	addFreeform(payload.Message)
	addFreeform(payload.Description)

	// Defense-in-depth against prompt injection and conflicting raw arguments:
	// 1. Deny rules check authoritative, structured, AND freeform descriptors
	//    (including Pi confirm `message` text).
	// 2. When schema x-zavod-permission is present, Allow rules check ONLY
	//    authoritative descriptors (never raw payload/toolCall fallbacks).
	// 3. Otherwise Allow rules check structured descriptors; for generic confirm
	//    dialogs without structured fields (e.g. Pi confirm), when `message` is
	//    present require Allow to match `message` (or `title: message`) rather
	//    than letting `title` alone override an unrelated `message`.
	denyCandidates := make([]string, 0, len(authoritative)+len(structured)+len(freeform))
	for _, src := range [][]string{authoritative, structured, freeform} {
		for _, item := range src {
			addUnique(&denyCandidates, item)
		}
	}

	verdict, rule := domain.EvaluatePermissionRules(domain.HarnessPermissionRules{Deny: rules.Deny}, denyCandidates)
	// Only a successful evaluation with no matching deny may fall through
	// to one-time approval. Invalid descriptors must never grant access.
	if verdict == "" && dialog.AutoApproveOnce {
		return "approved", ""
	}
	if verdict == "" {
		var allowCandidates []string
		switch {
		case schema.Permission != nil:
			allowCandidates = authoritative
		case len(structured) > 0:
			allowCandidates = structured
		case strings.TrimSpace(payload.Message) != "":
			allowCandidates = []string{strings.TrimSpace(payload.Message)}
		default:
			allowCandidates = freeform
		}
		verdict, rule = domain.EvaluatePermissionRules(domain.HarnessPermissionRules{Allow: rules.Allow}, allowCandidates)
	}
	if verdict == "" {
		return "", ""
	}

	// Prefer canonical x-zavod-option.kind in SchemaJSON when present.
	hasSchemaDecisionOptions := schema.Properties != nil &&
		schema.Properties.Decision != nil &&
		len(schema.Properties.Decision.AnyOf) > 0
	if decision := selectDecisionFromSchemaOptions(&schema, verdict); decision != "" {
		return decision, rule
	}
	if hasSchemaDecisionOptions && len(payload.AvailableDecisions) == 0 {
		return "", ""
	}

	if len(payload.AvailableDecisions) == 0 {
		if verdict == "denied" {
			return "deny", rule
		}
		return "allow", rule
	}
	availStrings := make([]string, 0, len(payload.AvailableDecisions))
	for _, raw := range payload.AvailableDecisions {
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			availStrings = append(availStrings, s)
		}
	}
	order := allowDecisionOrder
	if verdict == "denied" {
		order = denyDecisionOrder
	}
	for _, pref := range order {
		if slices.Contains(availStrings, pref) {
			return pref, rule
		}
	}
	return "", ""
}

func selectDecisionFromSchemaOptions(schema *permissionSchemaDescriptor, verdict string) string {
	if schema == nil || schema.Properties == nil || schema.Properties.Decision == nil {
		return ""
	}
	wantKinds := []string{string(domain.PermissionOptionKindAllowOnce)}
	if verdict == "denied" {
		wantKinds = []string{
			string(domain.PermissionOptionKindDenyOnce),
			string(domain.PermissionOptionKindCancel),
		}
	}
	for _, wantKind := range wantKinds {
		for _, branch := range schema.Properties.Decision.AnyOf {
			if branch.Option == nil || branch.Option.Kind != wantKind {
				continue
			}
			var s string
			if json.Unmarshal(branch.Const, &s) == nil && s != "" {
				return s
			}
		}
	}
	return ""
}
