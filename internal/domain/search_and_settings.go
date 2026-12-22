package domain

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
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

const (
	AutoRenameLanguageAuto = "auto"
	AutoRenameLanguageRU   = "ru"
	AutoRenameLanguageEN   = "en"
)

// AutoRenameSettings configures per-node LLM-powered session title generation.
type AutoRenameSettings struct {
	Enabled       bool   `json:"enabled"`
	Harness       string `json:"harness,omitempty"`
	ModelID       string `json:"modelId,omitempty"`
	ThinkingLevel string `json:"thinkingLevel,omitempty"`
	Language      string `json:"language,omitempty"`
	StyleHint     string `json:"styleHint,omitempty"`
}

// MCPSessionAccessMode controls which ZAVOD session MCP tools are exposed and
// permitted on this node.
type MCPSessionAccessMode string

const (
	MCPSessionAccessFull     MCPSessionAccessMode = "full"
	MCPSessionAccessReadOnly MCPSessionAccessMode = "read_only"
	MCPSessionAccessDisabled MCPSessionAccessMode = "disabled"
)

// MCPSettings configures node-wide ZAVOD MCP session tool access and subagent wake delivery.
type MCPSettings struct {
	AccessMode       string `json:"accessMode,omitempty"`
	SubagentWakeMode string `json:"subagentWakeMode,omitempty"`
}

// WorkspaceSettings configures per-node project discovery roots, clone target,
// and default Git / repo sync behavior for new sessions.
type WorkspaceSettings struct {
	ProjectRoots      []string `json:"projectRoots,omitempty"`
	CloneTargetDir    string   `json:"cloneTargetDir,omitempty"`
	DefaultGitMode    string   `json:"defaultGitMode,omitempty"`
	SyncReposCheckout *bool    `json:"syncReposCheckout,omitempty"`
	SyncReposWorktree *bool    `json:"syncReposWorktree,omitempty"`
}

// Clone returns a deep copy of WorkspaceSettings (or nil when w is nil).
func (w *WorkspaceSettings) Clone() *WorkspaceSettings {
	if w == nil {
		return nil
	}
	out := &WorkspaceSettings{
		ProjectRoots:   slices.Clone(w.ProjectRoots),
		CloneTargetDir: w.CloneTargetDir,
		DefaultGitMode: w.DefaultGitMode,
	}
	if w.SyncReposCheckout != nil {
		v := *w.SyncReposCheckout
		out.SyncReposCheckout = &v
	}
	if w.SyncReposWorktree != nil {
		v := *w.SyncReposWorktree
		out.SyncReposWorktree = &v
	}
	return out
}

// NodeRuntimeSettings configures runtime overrides for CLI lifecycle and storage maintenance.
// Nil fields inherit startup CLI flags or built-in defaults.
type NodeRuntimeSettings struct {
	HarnessIdleTimeoutMinutes *int  `json:"harnessIdleTimeoutMinutes,omitempty"`
	ShareCodexAppServer       *bool `json:"shareCodexAppServer,omitempty"`
	ColdArchiveAgeDays        *int  `json:"coldArchiveAgeDays,omitempty"`
}

// NodeUpdateSettings configures automatic update checks and post-update session auto-resume.
type NodeUpdateSettings struct {
	AutoCheck          *bool `json:"autoCheck,omitempty"`
	AutoResumeOnUpdate *bool `json:"autoResumeOnUpdate,omitempty"`
}

// NodeStorageStats reports read-only SQLite file size and vacuum metrics for a node.
type NodeStorageStats struct {
	DBBytes       int64 `json:"dbBytes"`
	FreelistBytes int64 `json:"freelistBytes"`
	AutoVacuum    int   `json:"autoVacuum"`
}

// NodeEffectiveDefaults reports startup CLI/built-in runtime defaults used when
// optional NodeRuntimeSettings fields are omitted.
type NodeEffectiveDefaults struct {
	HarnessIdleTimeoutMinutes int  `json:"harnessIdleTimeoutMinutes"`
	ShareCodexAppServer       bool `json:"shareCodexAppServer"`
	ColdArchiveAgeDays        int  `json:"coldArchiveAgeDays"`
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
	MCP                  *MCPSettings                      `json:"mcp,omitempty"`
	Workspace            *WorkspaceSettings                `json:"workspace,omitempty"`
	Runtime              *NodeRuntimeSettings              `json:"runtime,omitempty"`
	Updates              *NodeUpdateSettings               `json:"updates,omitempty"`
}

// EffectiveMCPSessionAccessMode resolves the active MCP session tool access mode,
// defaulting to full when omitted.
func (s NodeSettings) EffectiveMCPSessionAccessMode() MCPSessionAccessMode {
	if s.MCP != nil {
		switch MCPSessionAccessMode(s.MCP.AccessMode) {
		case MCPSessionAccessFull, MCPSessionAccessReadOnly, MCPSessionAccessDisabled:
			return MCPSessionAccessMode(s.MCP.AccessMode)
		}
	}
	return MCPSessionAccessFull
}

// EffectiveSubagentWakeMode resolves the active busy-parent subagent wake delivery
// mode ("steer" or "queue"), defaulting to "steer" when omitted.
func (s NodeSettings) EffectiveSubagentWakeMode() string {
	if s.MCP != nil && s.MCP.SubagentWakeMode == "queue" {
		return "queue"
	}
	return "steer"
}

// NodeSettingsState pairs persisted node settings with their optimistic concurrency version
// and optional read-only node runtime metadata.
type NodeSettingsState struct {
	Version           int64                  `json:"version"`
	Settings          NodeSettings           `json:"settings"`
	UpdatedAt         *time.Time             `json:"updatedAt,omitempty"`
	StorageStats      *NodeStorageStats      `json:"storageStats,omitempty"`
	EffectiveDefaults *NodeEffectiveDefaults `json:"effectiveDefaults,omitempty"`
}

// UpdateNodeSettingsRequest updates versioned node settings using expectedVersion CAS.
type UpdateNodeSettingsRequest struct {
	ExpectedVersion int64        `json:"expectedVersion"`
	Settings        NodeSettings `json:"settings"`
}

const (
	maxPermissionRulesPerList    = 100
	maxPermissionRuleLen         = 240
	maxHarnessKeyLen             = 64
	maxAutoRenameModelIDLen      = 256
	maxAutoRenameThinkingLen     = 64
	maxAutoRenameStyleHintRunes  = 240
	maxNodeDisplayNameRunes      = 80
	maxNewSessionHarnessLen      = 32
	maxNewSessionModelIDLen      = 200
	maxNewSessionThinkingLen     = 32
	maxWorkspaceProjectRoots     = 20
	maxWorkspacePathBytes        = 512
	maxHarnessIdleTimeoutMinutes = 1440
	maxColdArchiveAgeDays        = 3650
	MinReadingFontSize           = 10
	MaxReadingFontSize           = 28
	DefaultReadingFontSize       = 15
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
	if hasControlOrLineSeparatorRune(in.AutoRename.StyleHint) {
		return NodeSettings{}, fmt.Errorf("%w: invalid autoRename.styleHint", ErrBadRequest)
	}
	autoHarness := strings.TrimSpace(strings.ToLower(in.AutoRename.Harness))
	autoModel := strings.TrimSpace(in.AutoRename.ModelID)
	autoThinking := strings.TrimSpace(in.AutoRename.ThinkingLevel)
	autoLanguage := strings.TrimSpace(strings.ToLower(in.AutoRename.Language))
	autoStyleHint := strings.TrimSpace(in.AutoRename.StyleHint)
	if len(autoHarness) > maxHarnessKeyLen {
		return NodeSettings{}, fmt.Errorf("%w: invalid autoRename.harness %q", ErrBadRequest, in.AutoRename.Harness)
	}
	if len(autoModel) > maxAutoRenameModelIDLen {
		return NodeSettings{}, fmt.Errorf("%w: invalid autoRename.modelId", ErrBadRequest)
	}
	if len(autoThinking) > maxAutoRenameThinkingLen {
		return NodeSettings{}, fmt.Errorf("%w: invalid autoRename.thinkingLevel %q", ErrBadRequest, in.AutoRename.ThinkingLevel)
	}
	switch autoLanguage {
	case "", AutoRenameLanguageAuto, AutoRenameLanguageRU, AutoRenameLanguageEN:
	default:
		return NodeSettings{}, fmt.Errorf("%w: invalid autoRename.language %q", ErrBadRequest, in.AutoRename.Language)
	}
	if utf8.RuneCountInString(autoStyleHint) > maxAutoRenameStyleHintRunes {
		return NodeSettings{}, fmt.Errorf("%w: autoRename.styleHint exceeds %d characters", ErrBadRequest, maxAutoRenameStyleHintRunes)
	}
	out.AutoRename = AutoRenameSettings{
		Enabled:       in.AutoRename.Enabled,
		Harness:       autoHarness,
		ModelID:       autoModel,
		ThinkingLevel: autoThinking,
		Language:      autoLanguage,
		StyleHint:     autoStyleHint,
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

	mcpSettings, err := normalizeMCPSettings(in.MCP)
	if err != nil {
		return NodeSettings{}, err
	}
	out.MCP = mcpSettings

	workspaceSettings, err := normalizeWorkspaceSettings(in.Workspace)
	if err != nil {
		return NodeSettings{}, err
	}
	out.Workspace = workspaceSettings

	runtimeSettings, err := normalizeNodeRuntimeSettings(in.Runtime)
	if err != nil {
		return NodeSettings{}, err
	}
	out.Runtime = runtimeSettings

	out.Updates = normalizeNodeUpdateSettings(in.Updates)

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

func normalizeMCPSettings(in *MCPSettings) (*MCPSettings, error) {
	if in == nil {
		return nil, nil
	}
	accessMode := strings.TrimSpace(strings.ToLower(in.AccessMode))
	switch accessMode {
	case "", string(MCPSessionAccessFull), string(MCPSessionAccessReadOnly), string(MCPSessionAccessDisabled):
	default:
		return nil, fmt.Errorf("%w: invalid mcp.accessMode %q", ErrBadRequest, in.AccessMode)
	}
	wakeMode := strings.TrimSpace(strings.ToLower(in.SubagentWakeMode))
	switch wakeMode {
	case "", "steer", "queue":
	default:
		return nil, fmt.Errorf("%w: invalid mcp.subagentWakeMode %q", ErrBadRequest, in.SubagentWakeMode)
	}
	if accessMode == "" && wakeMode == "" {
		return nil, nil
	}
	return &MCPSettings{
		AccessMode:       accessMode,
		SubagentWakeMode: wakeMode,
	}, nil
}

func normalizeWorkspaceSettings(in *WorkspaceSettings) (*WorkspaceSettings, error) {
	if in == nil {
		return nil, nil
	}
	if len(in.ProjectRoots) > maxWorkspaceProjectRoots {
		return nil, fmt.Errorf("%w: workspace.projectRoots exceeds %d entries", ErrBadRequest, maxWorkspaceProjectRoots)
	}
	var roots []string
	if len(in.ProjectRoots) > 0 {
		seen := make(map[string]struct{}, len(in.ProjectRoots))
		roots = make([]string, 0, len(in.ProjectRoots))
		for _, entry := range in.ProjectRoots {
			if hasControlRune(entry) {
				return nil, fmt.Errorf("%w: invalid workspace.projectRoots entry", ErrBadRequest)
			}
			trimmed := strings.TrimSpace(entry)
			if trimmed == "" {
				continue
			}
			if len(trimmed) > maxWorkspacePathBytes {
				return nil, fmt.Errorf("%w: workspace.projectRoots entry exceeds %d bytes", ErrBadRequest, maxWorkspacePathBytes)
			}
			if _, dup := seen[trimmed]; dup {
				continue
			}
			seen[trimmed] = struct{}{}
			roots = append(roots, trimmed)
		}
		if len(roots) == 0 {
			roots = nil
		}
	}

	if hasControlRune(in.CloneTargetDir) {
		return nil, fmt.Errorf("%w: invalid workspace.cloneTargetDir", ErrBadRequest)
	}
	cloneDir := strings.TrimSpace(in.CloneTargetDir)
	if len(cloneDir) > maxWorkspacePathBytes {
		return nil, fmt.Errorf("%w: workspace.cloneTargetDir exceeds %d bytes", ErrBadRequest, maxWorkspacePathBytes)
	}

	gitMode := strings.TrimSpace(strings.ToLower(in.DefaultGitMode))
	switch gitMode {
	case "", "checkout", "worktree":
	default:
		return nil, fmt.Errorf("%w: invalid workspace.defaultGitMode %q", ErrBadRequest, in.DefaultGitMode)
	}

	var syncCheckout, syncWorktree *bool
	if in.SyncReposCheckout != nil {
		v := *in.SyncReposCheckout
		syncCheckout = &v
	}
	if in.SyncReposWorktree != nil {
		v := *in.SyncReposWorktree
		syncWorktree = &v
	}

	if len(roots) == 0 && cloneDir == "" && gitMode == "" && syncCheckout == nil && syncWorktree == nil {
		return nil, nil
	}
	return &WorkspaceSettings{
		ProjectRoots:      roots,
		CloneTargetDir:    cloneDir,
		DefaultGitMode:    gitMode,
		SyncReposCheckout: syncCheckout,
		SyncReposWorktree: syncWorktree,
	}, nil
}

func normalizeNodeRuntimeSettings(in *NodeRuntimeSettings) (*NodeRuntimeSettings, error) {
	if in == nil {
		return nil, nil
	}
	var idleMins *int
	if in.HarnessIdleTimeoutMinutes != nil {
		v := *in.HarnessIdleTimeoutMinutes
		if v < 0 || v > maxHarnessIdleTimeoutMinutes {
			return nil, fmt.Errorf("%w: runtime.harnessIdleTimeoutMinutes must be between 0 and %d", ErrBadRequest, maxHarnessIdleTimeoutMinutes)
		}
		idleMins = &v
	}
	var shareCodex *bool
	if in.ShareCodexAppServer != nil {
		v := *in.ShareCodexAppServer
		shareCodex = &v
	}
	var coldDays *int
	if in.ColdArchiveAgeDays != nil {
		v := *in.ColdArchiveAgeDays
		if v < 0 || v > maxColdArchiveAgeDays {
			return nil, fmt.Errorf("%w: runtime.coldArchiveAgeDays must be between 0 and %d", ErrBadRequest, maxColdArchiveAgeDays)
		}
		coldDays = &v
	}
	if idleMins == nil && shareCodex == nil && coldDays == nil {
		return nil, nil
	}
	return &NodeRuntimeSettings{
		HarnessIdleTimeoutMinutes: idleMins,
		ShareCodexAppServer:       shareCodex,
		ColdArchiveAgeDays:        coldDays,
	}, nil
}

func normalizeNodeUpdateSettings(in *NodeUpdateSettings) *NodeUpdateSettings {
	if in == nil {
		return nil
	}
	var autoCheck, autoResume *bool
	if in.AutoCheck != nil {
		v := *in.AutoCheck
		autoCheck = &v
	}
	if in.AutoResumeOnUpdate != nil {
		v := *in.AutoResumeOnUpdate
		autoResume = &v
	}
	if autoCheck == nil && autoResume == nil {
		return nil
	}
	return &NodeUpdateSettings{
		AutoCheck:          autoCheck,
		AutoResumeOnUpdate: autoResume,
	}
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if r <= 0x1f || r == 0x7f {
			return true
		}
	}
	return false
}

func hasControlOrLineSeparatorRune(s string) bool {
	for _, r := range s {
		if r <= 0x1f || r == 0x7f || r == '\u2028' || r == '\u2029' {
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

// StorageStatsReader is an optional Store capability reporting SQLite size and vacuum stats.
type StorageStatsReader interface {
	NodeStorageStats(ctx context.Context) (NodeStorageStats, error)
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
