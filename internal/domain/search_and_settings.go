package domain

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// SessionSearchHit represents a single full-text search match inside a session on a node.
type SessionSearchHit struct {
	NodeID    string        `json:"nodeId"`
	SessionID string        `json:"sessionId"`
	Title     string        `json:"title"`
	Harness   string        `json:"harness"`
	Status    SessionStatus `json:"status"`
	Archived  bool          `json:"archived"`
	Seq       int64         `json:"seq"`
	TurnID    string        `json:"turnId,omitempty"`
	Role      string        `json:"role"`
	Snippet   string        `json:"snippet"`
	UpdatedAt time.Time     `json:"updatedAt"`
}

// SessionSearchResult is the bounded result of a server-side full-text search on a node.
type SessionSearchResult struct {
	Query string             `json:"query"`
	Hits  []SessionSearchHit `json:"hits"`
}

// HarnessPermissionRules defines user-configured allow/deny patterns for a single harness.
// Deny rules always take precedence over allow rules.
type HarnessPermissionRules struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

// AutoRenameSettings configures per-node LLM-powered session title generation.
type AutoRenameSettings struct {
	Enabled       bool   `json:"enabled"`
	Harness       string `json:"harness,omitempty"`
	ModelID       string `json:"modelId,omitempty"`
	ThinkingLevel string `json:"thinkingLevel,omitempty"`
}

// IsConfigured reports whether auto-rename is enabled with a non-empty harness and model ID.
func (s AutoRenameSettings) IsConfigured() bool {
	return s.Enabled && s.Harness != "" && s.ModelID != ""
}

// NotificationEvents selects which background session events notify the user
// (system notification and sound alike).
type NotificationEvents struct {
	WaitingInput  bool `json:"waitingInput"`
	Error         bool `json:"error"`
	TurnCompleted bool `json:"turnCompleted"`
}

// DefaultNotificationEvents is applied when settings omit notificationEvents.
func DefaultNotificationEvents() NotificationEvents {
	return NotificationEvents{WaitingInput: true, Error: true, TurnCompleted: false}
}

// NewSessionDefaults is the preferred harness/model for new sessions on a node.
// Absence means automatic selection by the client.
type NewSessionDefaults struct {
	Harness       string `json:"harness"`
	ModelID       string `json:"modelId,omitempty"`
	ThinkingLevel string `json:"thinkingLevel,omitempty"`
}

// TriggerModel is the preferred one-shot harness/model for evaluating trigger conditions on a node.
// Absence falls back to the owning session's chat model.
type TriggerModel struct {
	Harness       string `json:"harness"`
	ModelID       string `json:"modelId"`
	ThinkingLevel string `json:"thinkingLevel,omitempty"`
}

// NodeSettings holds versioned preferences and per-harness permission rules
// persisted on the owning node and synchronized across clients.
type NodeSettings struct {
	FeedColumnWidth      string                            `json:"feedColumnWidth,omitempty"`
	ReadingFont          string                            `json:"readingFont,omitempty"`
	ReadingFontSize      int                               `json:"readingFontSize,omitempty"`
	NodeDisplayName      string                            `json:"nodeDisplayName,omitempty"`
	NodeIcon             string                            `json:"nodeIcon,omitempty"`
	NodeColor            string                            `json:"nodeColor,omitempty"`
	BusySubmitMode       string                            `json:"busySubmitMode,omitempty"`
	ActionGroupDefault   string                            `json:"actionGroupDefault,omitempty"`
	HarnessDefaultModes  map[string]string                 `json:"harnessDefaultModes,omitempty"`
	NotificationsEnabled bool                              `json:"notificationsEnabled"`
	NotificationsSound   bool                              `json:"notificationsSound"`
	NotificationEvents   *NotificationEvents               `json:"notificationEvents,omitempty"`
	PermissionRules      map[string]HarnessPermissionRules `json:"permissionRules,omitempty"`
	AutoRename           AutoRenameSettings                `json:"autoRename,omitzero"`
	NewSessionDefaults   *NewSessionDefaults               `json:"newSessionDefaults,omitempty"`
	TriggerModel         *TriggerModel                     `json:"triggerModel,omitempty"`
}

// NodeSettingsState pairs persisted node settings with their optimistic concurrency version.
type NodeSettingsState struct {
	Version   int64        `json:"version"`
	Settings  NodeSettings `json:"settings"`
	UpdatedAt *time.Time   `json:"updatedAt,omitempty"`
}

// UpdateNodeSettingsRequest updates versioned node settings using expectedVersion CAS.
type UpdateNodeSettingsRequest struct {
	ExpectedVersion int64        `json:"expectedVersion"`
	Settings        NodeSettings `json:"settings"`
}

const (
	maxPermissionRulesPerList = 100
	maxPermissionRuleLen      = 240
	maxHarnessKeyLen          = 64
	maxAutoRenameModelIDLen   = 256
	maxAutoRenameThinkingLen  = 64
	maxNodeDisplayNameRunes   = 80
	maxNewSessionHarnessLen   = 32
	maxNewSessionModelIDLen   = 200
	maxNewSessionThinkingLen  = 32
	MinReadingFontSize        = 10
	MaxReadingFontSize        = 28
	DefaultReadingFontSize    = 15
)

// DefaultNodeSettings returns the canonical default settings for a node.
func DefaultNodeSettings() NodeSettings {
	events := DefaultNotificationEvents()
	return NodeSettings{
		NotificationEvents:   &events,
		FeedColumnWidth:      "normal",
		ReadingFont:          "system",
		ReadingFontSize:      DefaultReadingFontSize,
		BusySubmitMode:       "steer",
		ActionGroupDefault:   "collapsed",
		HarnessDefaultModes:  map[string]string{},
		NotificationsEnabled: false,
		NotificationsSound:   false,
		PermissionRules:      map[string]HarnessPermissionRules{},
	}
}

// ValidateAndNormalizeNodeSettings enforces strict enum bounds, deduplicates
// allow/deny rules, and rejects malformed keys or control characters.
func ValidateAndNormalizeNodeSettings(in NodeSettings) (NodeSettings, error) {
	out := DefaultNodeSettings()

	switch strings.TrimSpace(in.FeedColumnWidth) {
	case "", "normal":
		out.FeedColumnWidth = "normal"
	case "narrow", "wide", "full":
		out.FeedColumnWidth = strings.TrimSpace(in.FeedColumnWidth)
	default:
		return NodeSettings{}, fmt.Errorf("%w: invalid feedColumnWidth %q", ErrBadRequest, in.FeedColumnWidth)
	}

	switch strings.TrimSpace(in.ReadingFont) {
	case "", "system":
		out.ReadingFont = "system"
	case "sans", "mono":
		out.ReadingFont = strings.TrimSpace(in.ReadingFont)
	default:
		return NodeSettings{}, fmt.Errorf("%w: invalid readingFont %q", ErrBadRequest, in.ReadingFont)
	}

	switch {
	case in.ReadingFontSize == 0:
		out.ReadingFontSize = DefaultReadingFontSize
	case in.ReadingFontSize >= MinReadingFontSize && in.ReadingFontSize <= MaxReadingFontSize:
		out.ReadingFontSize = in.ReadingFontSize
	default:
		return NodeSettings{}, fmt.Errorf("%w: invalid readingFontSize %d", ErrBadRequest, in.ReadingFontSize)
	}

	if hasControlRune(in.NodeDisplayName) {
		return NodeSettings{}, fmt.Errorf("%w: invalid nodeDisplayName", ErrBadRequest)
	}
	displayName := strings.TrimSpace(in.NodeDisplayName)
	if len([]rune(displayName)) > maxNodeDisplayNameRunes {
		return NodeSettings{}, fmt.Errorf("%w: nodeDisplayName exceeds %d characters", ErrBadRequest, maxNodeDisplayNameRunes)
	}
	out.NodeDisplayName = displayName

	nodeIcon := strings.TrimSpace(strings.ToLower(in.NodeIcon))
	if _, ok := nodeIconIDs[nodeIcon]; !ok {
		return NodeSettings{}, fmt.Errorf("%w: invalid nodeIcon %q", ErrBadRequest, in.NodeIcon)
	}
	out.NodeIcon = nodeIcon

	nodeColor := strings.TrimSpace(strings.ToLower(in.NodeColor))
	if _, ok := nodeColorIDs[nodeColor]; !ok {
		return NodeSettings{}, fmt.Errorf("%w: invalid nodeColor %q", ErrBadRequest, in.NodeColor)
	}
	out.NodeColor = nodeColor

	switch strings.TrimSpace(in.BusySubmitMode) {
	case "", "steer":
		out.BusySubmitMode = "steer"
	case "queue":
		out.BusySubmitMode = "queue"
	default:
		return NodeSettings{}, fmt.Errorf("%w: invalid busySubmitMode %q", ErrBadRequest, in.BusySubmitMode)
	}

	switch strings.TrimSpace(in.ActionGroupDefault) {
	case "", "collapsed":
		out.ActionGroupDefault = "collapsed"
	case "expanded":
		out.ActionGroupDefault = "expanded"
	default:
		return NodeSettings{}, fmt.Errorf("%w: invalid actionGroupDefault %q", ErrBadRequest, in.ActionGroupDefault)
	}

	out.NotificationsEnabled = in.NotificationsEnabled
	out.NotificationsSound = in.NotificationsSound
	events := DefaultNotificationEvents()
	if in.NotificationEvents != nil {
		events = *in.NotificationEvents
	}
	out.NotificationEvents = &events

	if len(in.HarnessDefaultModes) > 32 {
		return NodeSettings{}, fmt.Errorf("%w: too many harnessDefaultModes entries", ErrBadRequest)
	}
	for rawKey, rawMode := range in.HarnessDefaultModes {
		key := strings.TrimSpace(strings.ToLower(rawKey))
		mode := strings.TrimSpace(rawMode)
		if key == "" || len(key) > maxHarnessKeyLen || hasControlRune(key) {
			return NodeSettings{}, fmt.Errorf("%w: invalid harness key %q", ErrBadRequest, rawKey)
		}
		if mode == "" {
			continue
		}
		if len(mode) > maxHarnessKeyLen || hasControlRune(mode) {
			return NodeSettings{}, fmt.Errorf("%w: invalid permission mode for %q", ErrBadRequest, key)
		}
		out.HarnessDefaultModes[key] = mode
	}

	if len(in.PermissionRules) > 32 {
		return NodeSettings{}, fmt.Errorf("%w: too many permissionRules harnesses", ErrBadRequest)
	}
	for rawKey, rules := range in.PermissionRules {
		key := strings.TrimSpace(strings.ToLower(rawKey))
		if key == "" || len(key) > maxHarnessKeyLen || hasControlRune(key) {
			return NodeSettings{}, fmt.Errorf("%w: invalid permissionRules harness key %q", ErrBadRequest, rawKey)
		}
		allow, err := normalizeRuleList(rules.Allow, key, "allow")
		if err != nil {
			return NodeSettings{}, err
		}
		deny, err := normalizeRuleList(rules.Deny, key, "deny")
		if err != nil {
			return NodeSettings{}, err
		}
		if len(allow) > 0 || len(deny) > 0 {
			out.PermissionRules[key] = HarnessPermissionRules{
				Allow: allow,
				Deny:  deny,
			}
		}
	}

	if hasControlRune(in.AutoRename.Harness) {
		return NodeSettings{}, fmt.Errorf("%w: invalid autoRename.harness %q", ErrBadRequest, in.AutoRename.Harness)
	}
	if hasControlRune(in.AutoRename.ModelID) {
		return NodeSettings{}, fmt.Errorf("%w: invalid autoRename.modelId", ErrBadRequest)
	}
	if hasControlRune(in.AutoRename.ThinkingLevel) {
		return NodeSettings{}, fmt.Errorf("%w: invalid autoRename.thinkingLevel %q", ErrBadRequest, in.AutoRename.ThinkingLevel)
	}
	autoHarness := strings.TrimSpace(strings.ToLower(in.AutoRename.Harness))
	autoModel := strings.TrimSpace(in.AutoRename.ModelID)
	autoThinking := strings.TrimSpace(in.AutoRename.ThinkingLevel)
	if len(autoHarness) > maxHarnessKeyLen {
		return NodeSettings{}, fmt.Errorf("%w: invalid autoRename.harness %q", ErrBadRequest, in.AutoRename.Harness)
	}
	if len(autoModel) > maxAutoRenameModelIDLen {
		return NodeSettings{}, fmt.Errorf("%w: invalid autoRename.modelId", ErrBadRequest)
	}
	if len(autoThinking) > maxAutoRenameThinkingLen {
		return NodeSettings{}, fmt.Errorf("%w: invalid autoRename.thinkingLevel %q", ErrBadRequest, in.AutoRename.ThinkingLevel)
	}
	out.AutoRename = AutoRenameSettings{
		Enabled:       in.AutoRename.Enabled,
		Harness:       autoHarness,
		ModelID:       autoModel,
		ThinkingLevel: autoThinking,
	}

	defaults, err := normalizeNewSessionDefaults(in.NewSessionDefaults)
	if err != nil {
		return NodeSettings{}, err
	}
	out.NewSessionDefaults = defaults

	triggerModel, err := normalizeTriggerModel(in.TriggerModel)
	if err != nil {
		return NodeSettings{}, err
	}
	out.TriggerModel = triggerModel

	return out, nil
}

// nodeIconIDs must stay in sync with web/src/lib/nodeIcons.ts. Ids are never
// removed: stored settings are re-validated on every read.
var nodeIconIDs = setOf(
	"", "apple", "server", "laptop", "desktop", "cpu", "cloud", "drive", "cli", "home", "box",
	"server-cog", "database", "container", "router", "smartphone", "tablet", "tv", "gamepad",
	"rocket", "flask", "zap", "flame", "leaf", "mountain", "globe", "building", "factory",
	"warehouse", "briefcase", "bot", "brain", "cat", "dog", "bird", "rabbit", "turtle", "ghost",
	"coffee", "star", "heart", "anchor", "ship", "trees", "sun", "moon", "snowflake", "wrench",
	"hammer", "shield",
)

// nodeColorIDs is the node color palette; "" is the neutral default. Must stay
// in sync with web/src/lib/nodeIcons.ts.
var nodeColorIDs = setOf("", "blue", "cyan", "green", "lime", "amber", "orange", "red", "pink", "violet")

func setOf(values ...string) map[string]struct{} {
	out := make(map[string]struct{}, len(values))
	for _, v := range values {
		out[v] = struct{}{}
	}
	return out
}

// normalizeNewSessionDefaults returns nil (automatic selection) when the input
// is absent or entirely empty; a model or thinking level requires a harness.
func normalizeNewSessionDefaults(in *NewSessionDefaults) (*NewSessionDefaults, error) {
	if in == nil {
		return nil, nil
	}
	if hasControlRune(in.Harness) || hasControlRune(in.ModelID) || hasControlRune(in.ThinkingLevel) {
		return nil, fmt.Errorf("%w: invalid newSessionDefaults", ErrBadRequest)
	}
	out := NewSessionDefaults{
		Harness:       strings.TrimSpace(strings.ToLower(in.Harness)),
		ModelID:       strings.TrimSpace(in.ModelID),
		ThinkingLevel: strings.TrimSpace(in.ThinkingLevel),
	}
	if out == (NewSessionDefaults{}) {
		return nil, nil
	}
	if out.Harness == "" || len(out.Harness) > maxNewSessionHarnessLen {
		return nil, fmt.Errorf("%w: invalid newSessionDefaults.harness %q", ErrBadRequest, in.Harness)
	}
	if len(out.ModelID) > maxNewSessionModelIDLen {
		return nil, fmt.Errorf("%w: newSessionDefaults.modelId exceeds %d bytes", ErrBadRequest, maxNewSessionModelIDLen)
	}
	if len(out.ThinkingLevel) > maxNewSessionThinkingLen {
		return nil, fmt.Errorf("%w: invalid newSessionDefaults.thinkingLevel %q", ErrBadRequest, in.ThinkingLevel)
	}
	return &out, nil
}

// normalizeTriggerModel returns nil (fallback to session chat model) when the
// input is absent or entirely empty; otherwise both harness and modelId are required.
func normalizeTriggerModel(in *TriggerModel) (*TriggerModel, error) {
	if in == nil {
		return nil, nil
	}
	if hasControlRune(in.Harness) || hasControlRune(in.ModelID) || hasControlRune(in.ThinkingLevel) {
		return nil, fmt.Errorf("%w: invalid triggerModel", ErrBadRequest)
	}
	out := TriggerModel{
		Harness:       strings.TrimSpace(strings.ToLower(in.Harness)),
		ModelID:       strings.TrimSpace(in.ModelID),
		ThinkingLevel: strings.TrimSpace(in.ThinkingLevel),
	}
	if out == (TriggerModel{}) {
		return nil, nil
	}
	if out.Harness == "" || len(out.Harness) > maxNewSessionHarnessLen {
		return nil, fmt.Errorf("%w: invalid triggerModel.harness %q", ErrBadRequest, in.Harness)
	}
	if out.ModelID == "" || len(out.ModelID) > maxAutoRenameModelIDLen {
		return nil, fmt.Errorf("%w: invalid triggerModel.modelId", ErrBadRequest)
	}
	if len(out.ThinkingLevel) > maxAutoRenameThinkingLen {
		return nil, fmt.Errorf("%w: invalid triggerModel.thinkingLevel %q", ErrBadRequest, in.ThinkingLevel)
	}
	return &out, nil
}

func normalizeRuleList(raw []string, harness, kind string) ([]string, error) {
	if len(raw) > maxPermissionRulesPerList {
		return nil, fmt.Errorf("%w: too many %s rules for %q (max %d)", ErrBadRequest, kind, harness, maxPermissionRulesPerList)
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		if len(trimmed) > maxPermissionRuleLen || hasControlRune(trimmed) {
			return nil, fmt.Errorf("%w: invalid %s rule for %q", ErrBadRequest, kind, harness)
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out, nil
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if r <= 0x1f || r == 0x7f {
			return true
		}
	}
	return false
}

// EvaluatePermissionRules evaluates configured deny/allow rules against a
// permission dialog's candidate descriptors (tool name, command, target path).
// Deny rules always win over allow rules. Returns ("denied"|"approved", rule) or ("", "").
func EvaluatePermissionRules(rules HarnessPermissionRules, candidates []string) (string, string) {
	cleaned := make([]string, 0, len(candidates))
	for _, c := range candidates {
		t := strings.TrimSpace(c)
		if t != "" {
			cleaned = append(cleaned, t)
		}
	}
	if len(cleaned) == 0 {
		return "", ""
	}
	for _, rule := range rules.Deny {
		if matchesAnyPermissionCandidate(rule, cleaned) {
			return "denied", rule
		}
	}
	for _, rule := range rules.Allow {
		if matchesAnyPermissionCandidate(rule, cleaned) {
			return "approved", rule
		}
	}
	return "", ""
}

func matchesAnyPermissionCandidate(rule string, candidates []string) bool {
	pattern := strings.ToLower(strings.TrimSpace(rule))
	if pattern == "" {
		return false
	}
	for _, cand := range candidates {
		if wildcardMatchFold(pattern, strings.ToLower(cand)) {
			return true
		}
	}
	return false
}

// wildcardMatchFold performs simple '*' wildcard matching (non-backtracking DP).
func wildcardMatchFold(pattern, text string) bool {
	p, t := []rune(pattern), []rune(text)
	pi, ti := 0, 0
	starIdx, matchIdx := -1, 0
	for ti < len(t) {
		switch {
		case pi < len(p) && p[pi] == '*':
			starIdx = pi
			matchIdx = ti
			pi++
		case pi < len(p) && p[pi] == t[ti]:
			pi++
			ti++
		case starIdx != -1:
			pi = starIdx + 1
			matchIdx++
			ti = matchIdx
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// SessionSearchStore is an optional Store capability backed by SQLite FTS5.
type SessionSearchStore interface {
	SearchSessions(ctx context.Context, nodeID, query string, limit int, includeArchived bool) (SessionSearchResult, error)
}

// NodeSettingsStore is an optional Store capability persisting versioned node settings.
type NodeSettingsStore interface {
	GetNodeSettings(ctx context.Context) (NodeSettingsState, error)
	UpdateNodeSettings(ctx context.Context, expectedVersion int64, settings NodeSettings) (NodeSettingsState, error)
}

// SessionSearchService is an optional EngineService capability for full-text session search.
type SessionSearchService interface {
	SearchSessions(ctx context.Context, query string, limit int, includeArchived bool) (SessionSearchResult, error)
}

// NodeSettingsService is an optional EngineService capability for versioned node settings.
type NodeSettingsService interface {
	GetNodeSettings(ctx context.Context) (NodeSettingsState, error)
	UpdateNodeSettings(ctx context.Context, req UpdateNodeSettingsRequest) (NodeSettingsState, error)
}
