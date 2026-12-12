package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var (
	_ domain.SessionSearchService = (*Engine)(nil)
	_ domain.NodeSettingsService  = (*Engine)(nil)
)

func (e *Engine) loadNodeSettingsOnStart(ctx context.Context) error {
	if e.nodeSettingsStore == nil {
		return nil
	}
	state, err := e.nodeSettingsStore.GetNodeSettings(ctx)
	if err != nil {
		return fmt.Errorf("load node settings on start: %w", err)
	}
	e.nodeSettingsMu.Lock()
	e.nodeSettings = state.Settings
	e.nodeSettingsMu.Unlock()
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
	e.nodeSettingsMu.Lock()
	e.nodeSettings = state.Settings
	e.nodeSettingsMu.Unlock()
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
	e.nodeSettingsMu.Lock()
	e.nodeSettings = state.Settings
	e.nodeSettingsMu.Unlock()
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
	if !ok || (len(rules.Allow) == 0 && len(rules.Deny) == 0) {
		return domain.HarnessPermissionRules{}, false
	}
	return domain.HarnessPermissionRules{
		Allow: slices.Clone(rules.Allow),
		Deny:  slices.Clone(rules.Deny),
	}, true
}

func (e *Engine) maybeAutoRespondPermissionDialog(sessionID string, dialog domain.Dialog) {
	if (dialog.Kind != "confirm" && dialog.Kind != "permission") || len(dialog.PayloadJSON) == 0 {
		return
	}
	e.nodeSettingsMu.RLock()
	hasAnyRules := len(e.nodeSettings.PermissionRules) > 0
	e.nodeSettingsMu.RUnlock()
	if !hasAnyRules || e.isShuttingDown() {
		return
	}

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		ctx := e.baseCtx
		if ctx == nil || ctx.Err() != nil {
			return
		}
		sess, err := e.store.GetSession(ctx, sessionID)
		if err != nil {
			return
		}
		rules, ok := e.permissionRulesForHarness(sess.Harness)
		if !ok {
			return
		}
		decision, matchedRule := matchPermissionDialogAgainstRules(dialog.PayloadJSON, rules)
		if decision == "" || matchedRule == "" {
			return
		}
		answerJSON, err := json.Marshal(map[string]any{"decision": decision})
		if err != nil {
			return
		}
		_, _ = e.RespondDialog(ctx, domain.RespondDialogCmd{
			CommandID:  "auto-perm-" + dialog.RequestID,
			SessionID:  sessionID,
			RequestID:  dialog.RequestID,
			AnswerJSON: answerJSON,
		})
	}()
}

var (
	allowDecisionOrder = []string{"allow", "accept", "approved", "allow_once"}
	denyDecisionOrder  = []string{"deny", "decline", "denied", "reject_once", "reject", "abort", "cancel"}
)

func matchPermissionDialogAgainstRules(
	payloadJSON json.RawMessage,
	rules domain.HarnessPermissionRules,
) (string, string) {
	var payload struct {
		ToolName           string            `json:"toolName"`
		Command            string            `json:"command"`
		Path               string            `json:"path"`
		Title              string            `json:"title"`
		Description        string            `json:"description"`
		AvailableDecisions []json.RawMessage `json:"availableDecisions"`
		ToolCall           *struct {
			Title    string `json:"title"`
			Kind     string `json:"kind"`
			RawInput *struct {
				Command string `json:"command"`
				Path    string `json:"path"`
			} `json:"rawInput"`
		} `json:"toolCall"`
	}
	if err := json.Unmarshal(payloadJSON, &payload); err != nil {
		return "", ""
	}

	candidates := make([]string, 0, 10)
	addCandidate := func(s string) {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			candidates = append(candidates, trimmed)
		}
	}
	addCandidate(payload.ToolName)
	addCandidate(payload.Command)
	if payload.ToolName != "" && payload.Command != "" {
		addCandidate(payload.ToolName + "(" + payload.Command + ")")
	}
	addCandidate(payload.Path)
	if payload.ToolName != "" && payload.Path != "" {
		addCandidate(payload.ToolName + "(" + payload.Path + ")")
	}
	addCandidate(payload.Title)
	addCandidate(payload.Description)
	if payload.ToolCall != nil {
		addCandidate(payload.ToolCall.Kind)
		addCandidate(payload.ToolCall.Title)
		if payload.ToolCall.RawInput != nil {
			addCandidate(payload.ToolCall.RawInput.Command)
			addCandidate(payload.ToolCall.RawInput.Path)
			if payload.ToolCall.Kind != "" && payload.ToolCall.RawInput.Command != "" {
				addCandidate(payload.ToolCall.Kind + "(" + payload.ToolCall.RawInput.Command + ")")
			}
		}
	}

	verdict, rule := domain.EvaluatePermissionRules(rules, candidates)
	if verdict == "" {
		return "", ""
	}
	if len(payload.AvailableDecisions) == 0 {
		return verdict, rule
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
