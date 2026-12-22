package convert

import (
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestNodeInfoAndSettingsAutoRenameConversion(t *testing.T) {
	apiEnabled := NodeInfoToAPI(domain.NodeInfo{
		NodeID:            "n1",
		Name:              "Node 1",
		DisplayName:       "Studio Mac",
		Icon:              "apple",
		Platform:          "darwin/arm64",
		Role:              domain.NodeRoleLocal,
		State:             domain.NodeStateOnline,
		AutoRenameEnabled: true,
	})
	if apiEnabled.AutoRenameEnabled == nil || !*apiEnabled.AutoRenameEnabled {
		t.Fatalf("AutoRenameEnabled = %v, want true", apiEnabled.AutoRenameEnabled)
	}
	if apiEnabled.DisplayName == nil || *apiEnabled.DisplayName != "Studio Mac" ||
		apiEnabled.Icon == nil || *apiEnabled.Icon != "apple" ||
		apiEnabled.Platform == nil || *apiEnabled.Platform != "darwin/arm64" {
		t.Fatalf("identity fields = (%v, %v, %v)", apiEnabled.DisplayName, apiEnabled.Icon, apiEnabled.Platform)
	}

	apiDisabled := NodeInfoToAPI(domain.NodeInfo{
		NodeID:            "n2",
		Name:              "Node 2",
		Role:              domain.NodeRoleLocal,
		State:             domain.NodeStateOnline,
		AutoRenameEnabled: false,
	})
	if apiDisabled.AutoRenameEnabled != nil {
		t.Fatalf("AutoRenameEnabled = %v, want nil when false", *apiDisabled.AutoRenameEnabled)
	}

	in := domain.NodeSettingsState{
		Version: 3,
		Settings: domain.NodeSettings{
			FeedColumnWidth: "wide",
			ReadingFontSize: 16,
			NodeDisplayName: "Studio Mac",
			NodeIcon:        "cpu",
			AutoRename: domain.AutoRenameSettings{
				Enabled:       true,
				Harness:       "pi",
				ModelID:       "anthropic/claude-haiku-4-5",
				ThinkingLevel: "off",
			},
		},
	}
	wire := NodeSettingsStateToAPI(in)
	if wire.Settings.AutoRename == nil || !wire.Settings.AutoRename.Enabled {
		t.Fatalf("wire.Settings.AutoRename = %+v, want enabled", wire.Settings.AutoRename)
	}
	roundTrip := NodeSettingsFromAPI(wire.Settings)
	if roundTrip.AutoRename != in.Settings.AutoRename ||
		roundTrip.ReadingFontSize != 16 ||
		roundTrip.NodeDisplayName != "Studio Mac" ||
		roundTrip.NodeIcon != "cpu" {
		t.Fatalf("roundTrip = %+v, want %+v", roundTrip, in.Settings)
	}
}

func TestNodeInfoAndSettingsAppearanceAndDefaultsConversion(t *testing.T) {
	defaults := &domain.NewSessionDefaults{Harness: "codex", ModelID: "gpt-5.4", ThinkingLevel: "high"}
	wireInfo := NodeInfoToAPI(domain.NodeInfo{
		NodeID:             "n1",
		Name:               "Node 1",
		Color:              "violet",
		NewSessionDefaults: defaults,
	})
	if wireInfo.Color == nil || *wireInfo.Color != "violet" {
		t.Fatalf("NodeInfo.Color = %v, want violet", wireInfo.Color)
	}
	if d := wireInfo.NewSessionDefaults; d == nil || d.Harness != "codex" ||
		d.ModelId == nil || *d.ModelId != "gpt-5.4" || d.ThinkingLevel == nil || *d.ThinkingLevel != "high" {
		t.Fatalf("NodeInfo.NewSessionDefaults = %+v", wireInfo.NewSessionDefaults)
	}
	bare := NodeInfoToAPI(domain.NodeInfo{NodeID: "n2", Name: "Node 2"})
	if bare.Color != nil || bare.NewSessionDefaults != nil {
		t.Fatalf("bare NodeInfo color/defaults = (%v, %v), want omitted", bare.Color, bare.NewSessionDefaults)
	}

	events := &domain.NotificationEvents{WaitingInput: false, Error: true, TurnCompleted: true}
	triggerModel := &domain.TriggerModel{Harness: "pi", ModelID: "luna", ThinkingLevel: "low"}
	in := domain.NodeSettingsState{Version: 2, Settings: domain.NodeSettings{
		NodeIcon:           "rocket",
		NodeColor:          "amber",
		NotificationEvents: events,
		NewSessionDefaults: defaults,
		TriggerModel:       triggerModel,
	}}
	wire := NodeSettingsStateToAPI(in)
	if wire.Settings.NodeColor == nil || *wire.Settings.NodeColor != "amber" ||
		wire.Settings.NotificationEvents == nil || !wire.Settings.NotificationEvents.TurnCompleted ||
		wire.Settings.NewSessionDefaults == nil || wire.Settings.TriggerModel == nil {
		t.Fatalf("wire settings = %+v", wire.Settings)
	}
	roundTrip := NodeSettingsFromAPI(wire.Settings)
	if roundTrip.NodeIcon != "rocket" || roundTrip.NodeColor != "amber" ||
		roundTrip.NotificationEvents == nil || *roundTrip.NotificationEvents != *events ||
		roundTrip.NewSessionDefaults == nil || *roundTrip.NewSessionDefaults != *defaults ||
		roundTrip.TriggerModel == nil || *roundTrip.TriggerModel != *triggerModel {
		t.Fatalf("roundTrip = %+v", roundTrip)
	}

	omitted := NodeSettingsFromAPI(NodeSettingsStateToAPI(domain.NodeSettingsState{}).Settings)
	if omitted.NewSessionDefaults != nil || omitted.TriggerModel != nil || omitted.NodeColor != "" ||
		omitted.NotificationEvents == nil || *omitted.NotificationEvents != domain.DefaultNotificationEvents() {
		t.Fatalf("omitted fields = %+v, want automatic defaults, neutral color, default events", omitted)
	}

	sum := SessionSummaryToAPI(domain.SessionSummary{
		ID:       "s1",
		NodeID:   "n1",
		Schedule: &domain.ScheduleSummary{RuleID: "rule-review", Kind: "review", Count: 2, Automatic: 1, Waiting: true},
	})
	if sum.Schedule == nil || sum.Schedule.RuleId == nil || *sum.Schedule.RuleId != "rule-review" {
		t.Fatalf("SessionSummary.Schedule = %+v, want ruleId=rule-review", sum.Schedule)
	}
}

func TestNodeSettingsAndNodeInfoExtendedConversion(t *testing.T) {
	idleMins := 30
	coldDays := 14
	tr, fl := true, false
	ws := &domain.WorkspaceSettings{
		ProjectRoots:      []string{"~/code", "/srv/repos"},
		CloneTargetDir:    "~/code",
		DefaultGitMode:    "worktree",
		SyncReposCheckout: &fl,
		SyncReposWorktree: &tr,
	}

	wireNode := NodeInfoToAPI(domain.NodeInfo{
		NodeID:    "n1",
		Name:      "Node 1",
		Workspace: ws,
	})
	if wireNode.Workspace == nil || len(wireNode.Workspace.ProjectRoots) != 2 ||
		wireNode.Workspace.CloneTargetDir == nil || *wireNode.Workspace.CloneTargetDir != "~/code" ||
		wireNode.Workspace.DefaultGitMode == nil || string(*wireNode.Workspace.DefaultGitMode) != "worktree" ||
		wireNode.Workspace.SyncReposCheckout == nil || *wireNode.Workspace.SyncReposCheckout ||
		wireNode.Workspace.SyncReposWorktree == nil || !*wireNode.Workspace.SyncReposWorktree {
		t.Fatalf("NodeInfo.Workspace = %+v", wireNode.Workspace)
	}

	in := domain.NodeSettingsState{
		Version: 4,
		StorageStats: &domain.NodeStorageStats{
			DBBytes:       4096 * 100,
			FreelistBytes: 4096 * 5,
			AutoVacuum:    2,
		},
		EffectiveDefaults: &domain.NodeEffectiveDefaults{
			HarnessIdleTimeoutMinutes: 15,
			ShareCodexAppServer:       true,
			ColdArchiveAgeDays:        30,
		},
		Settings: domain.NodeSettings{
			AutoRename: domain.AutoRenameSettings{
				Enabled:   true,
				Harness:   "codex",
				ModelID:   "gpt-5.4",
				Language:  "ru",
				StyleHint: "Use concise action verbs",
			},
			MCP: &domain.MCPSettings{
				AccessMode:       "read_only",
				SubagentWakeMode: "queue",
			},
			Workspace: ws,
			Runtime: &domain.NodeRuntimeSettings{
				HarnessIdleTimeoutMinutes: &idleMins,
				ShareCodexAppServer:       &tr,
				ColdArchiveAgeDays:        &coldDays,
			},
			Updates: &domain.NodeUpdateSettings{
				AutoCheck:          &fl,
				AutoResumeOnUpdate: &fl,
			},
		},
	}

	wire := NodeSettingsStateToAPI(in)
	if wire.StorageStats == nil || wire.StorageStats.DbBytes != 4096*100 || wire.StorageStats.AutoVacuum != 2 {
		t.Fatalf("StorageStats = %+v", wire.StorageStats)
	}
	if wire.EffectiveDefaults == nil || wire.EffectiveDefaults.HarnessIdleTimeoutMinutes != 15 ||
		!wire.EffectiveDefaults.ShareCodexAppServer || wire.EffectiveDefaults.ColdArchiveAgeDays != 30 {
		t.Fatalf("EffectiveDefaults = %+v", wire.EffectiveDefaults)
	}

	roundTrip := NodeSettingsFromAPI(wire.Settings)
	if roundTrip.AutoRename.Language != "ru" || roundTrip.AutoRename.StyleHint != "Use concise action verbs" {
		t.Fatalf("roundTrip.AutoRename = %+v", roundTrip.AutoRename)
	}
	if roundTrip.MCP == nil || roundTrip.MCP.AccessMode != "read_only" || roundTrip.MCP.SubagentWakeMode != "queue" {
		t.Fatalf("roundTrip.MCP = %+v", roundTrip.MCP)
	}
	if roundTrip.Workspace == nil || len(roundTrip.Workspace.ProjectRoots) != 2 ||
		roundTrip.Workspace.CloneTargetDir != "~/code" || roundTrip.Workspace.DefaultGitMode != "worktree" ||
		roundTrip.Workspace.SyncReposCheckout == nil || *roundTrip.Workspace.SyncReposCheckout ||
		roundTrip.Workspace.SyncReposWorktree == nil || !*roundTrip.Workspace.SyncReposWorktree {
		t.Fatalf("roundTrip.Workspace = %+v", roundTrip.Workspace)
	}
	if roundTrip.Runtime == nil || *roundTrip.Runtime.HarnessIdleTimeoutMinutes != 30 ||
		!*roundTrip.Runtime.ShareCodexAppServer || *roundTrip.Runtime.ColdArchiveAgeDays != 14 {
		t.Fatalf("roundTrip.Runtime = %+v", roundTrip.Runtime)
	}
	if roundTrip.Updates == nil || *roundTrip.Updates.AutoCheck || *roundTrip.Updates.AutoResumeOnUpdate {
		t.Fatalf("roundTrip.Updates = %+v", roundTrip.Updates)
	}
}
