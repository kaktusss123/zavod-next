package convert

import (
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

// SessionSearchResultToAPI converts domain.SessionSearchResult to the OpenAPI wire schema.
func SessionSearchResultToAPI(r domain.SessionSearchResult) api.SessionSearchResponse {
	hits := make([]api.SessionSearchHit, 0, len(r.Hits))
	for _, h := range r.Hits {
		hits = append(hits, api.SessionSearchHit{
			NodeId:    h.NodeID,
			SessionId: h.SessionID,
			Title:     h.Title,
			Harness:   h.Harness,
			Status:    api.SessionStatus(h.Status),
			Archived:  h.Archived,
			Seq:       h.Seq,
			TurnId:    strPtr(h.TurnID),
			Role:      h.Role,
			Snippet:   h.Snippet,
			UpdatedAt: h.UpdatedAt,
		})
	}
	return api.SessionSearchResponse{
		Query: r.Query,
		Hits:  hits,
	}
}

// NodeSettingsStateToAPI converts domain.NodeSettingsState to the OpenAPI wire schema.
func NodeSettingsStateToAPI(st domain.NodeSettingsState) api.NodeSettingsResponse {
	var modes map[string]string
	if len(st.Settings.HarnessDefaultModes) > 0 {
		modes = make(map[string]string, len(st.Settings.HarnessDefaultModes))
		for k, v := range st.Settings.HarnessDefaultModes {
			modes[k] = v
		}
	}
	var rules map[string]api.HarnessPermissionRules
	if len(st.Settings.PermissionRules) > 0 {
		rules = make(map[string]api.HarnessPermissionRules, len(st.Settings.PermissionRules))
		for k, v := range st.Settings.PermissionRules {
			allow := v.Allow
			if allow == nil {
				allow = []string{}
			}
			deny := v.Deny
			if deny == nil {
				deny = []string{}
			}
			rules[k] = api.HarnessPermissionRules{
				Allow: allow,
				Deny:  deny,
			}
		}
	}

	var feedWidth *api.NodeSettingsFeedColumnWidth
	if st.Settings.FeedColumnWidth != "" {
		v := api.NodeSettingsFeedColumnWidth(st.Settings.FeedColumnWidth)
		feedWidth = &v
	}
	var readingFont *api.NodeSettingsReadingFont
	if st.Settings.ReadingFont != "" {
		v := api.NodeSettingsReadingFont(st.Settings.ReadingFont)
		readingFont = &v
	}
	var readingFontSize *int
	if st.Settings.ReadingFontSize != 0 {
		v := st.Settings.ReadingFontSize
		readingFontSize = &v
	}
	nodeDisplayName := strPtr(st.Settings.NodeDisplayName)
	nodeIcon := strPtr(st.Settings.NodeIcon)
	nodeColor := strPtr(st.Settings.NodeColor)
	var notificationEvents *api.NotificationEvents
	if ev := st.Settings.NotificationEvents; ev != nil {
		notificationEvents = &api.NotificationEvents{
			WaitingInput:  ev.WaitingInput,
			Error:         ev.Error,
			TurnCompleted: ev.TurnCompleted,
		}
	}
	var busyMode *api.NodeSettingsBusySubmitMode
	if st.Settings.BusySubmitMode != "" {
		v := api.NodeSettingsBusySubmitMode(st.Settings.BusySubmitMode)
		busyMode = &v
	}
	var groupDefault *api.NodeSettingsActionGroupDefault
	if st.Settings.ActionGroupDefault != "" {
		v := api.NodeSettingsActionGroupDefault(st.Settings.ActionGroupDefault)
		groupDefault = &v
	}
	notifEnabled := st.Settings.NotificationsEnabled
	notifSound := st.Settings.NotificationsSound
	var autoRenameLang *api.AutoRenameSettingsLanguage
	if st.Settings.AutoRename.Language != "" {
		v := api.AutoRenameSettingsLanguage(st.Settings.AutoRename.Language)
		autoRenameLang = &v
	}
	autoRename := &api.AutoRenameSettings{
		Enabled:       st.Settings.AutoRename.Enabled,
		Harness:       strPtr(st.Settings.AutoRename.Harness),
		ModelId:       strPtr(st.Settings.AutoRename.ModelID),
		ThinkingLevel: strPtr(st.Settings.AutoRename.ThinkingLevel),
		Language:      autoRenameLang,
		StyleHint:     strPtr(st.Settings.AutoRename.StyleHint),
	}

	var storageStats *api.NodeStorageStats
	if st.StorageStats != nil {
		storageStats = &api.NodeStorageStats{
			DbBytes:       st.StorageStats.DBBytes,
			FreelistBytes: st.StorageStats.FreelistBytes,
			AutoVacuum:    st.StorageStats.AutoVacuum,
		}
	}
	var effectiveDefaults *api.NodeEffectiveDefaults
	if st.EffectiveDefaults != nil {
		effectiveDefaults = &api.NodeEffectiveDefaults{
			HarnessIdleTimeoutMinutes: st.EffectiveDefaults.HarnessIdleTimeoutMinutes,
			ShareCodexAppServer:       st.EffectiveDefaults.ShareCodexAppServer,
			ColdArchiveAgeDays:        st.EffectiveDefaults.ColdArchiveAgeDays,
		}
	}

	return api.NodeSettingsResponse{
		Version:           st.Version,
		UpdatedAt:         st.UpdatedAt,
		StorageStats:      storageStats,
		EffectiveDefaults: effectiveDefaults,
		Settings: api.NodeSettings{
			FeedColumnWidth:      feedWidth,
			ReadingFont:          readingFont,
			ReadingFontSize:      readingFontSize,
			NodeDisplayName:      nodeDisplayName,
			NodeIcon:             nodeIcon,
			NodeColor:            nodeColor,
			BusySubmitMode:       busyMode,
			ActionGroupDefault:   groupDefault,
			HarnessDefaultModes:  modes,
			NotificationsEnabled: &notifEnabled,
			NotificationsSound:   &notifSound,
			NotificationEvents:   notificationEvents,
			PermissionRules:      rules,
			AutoRename:           autoRename,
			NewSessionDefaults:   newSessionDefaultsToAPI(st.Settings.NewSessionDefaults),
			TriggerModel:         triggerModelToAPI(st.Settings.TriggerModel),
			Mcp:                  mcpSettingsToAPI(st.Settings.MCP),
			Workspace:            workspaceSettingsToAPI(st.Settings.Workspace),
			Runtime:              nodeRuntimeSettingsToAPI(st.Settings.Runtime),
			Updates:              nodeUpdateSettingsToAPI(st.Settings.Updates),
		},
	}
}

// NodeSettingsFromAPI converts the OpenAPI NodeSettings payload to domain.NodeSettings.
func NodeSettingsFromAPI(in api.NodeSettings) domain.NodeSettings {
	out := domain.DefaultNodeSettings()
	if in.FeedColumnWidth != nil {
		out.FeedColumnWidth = string(*in.FeedColumnWidth)
	}
	if in.ReadingFont != nil {
		out.ReadingFont = string(*in.ReadingFont)
	}
	if in.ReadingFontSize != nil {
		out.ReadingFontSize = *in.ReadingFontSize
	}
	if in.NodeDisplayName != nil {
		out.NodeDisplayName = *in.NodeDisplayName
	}
	if in.NodeIcon != nil {
		out.NodeIcon = *in.NodeIcon
	}
	if in.NodeColor != nil {
		out.NodeColor = *in.NodeColor
	}
	if in.BusySubmitMode != nil {
		out.BusySubmitMode = string(*in.BusySubmitMode)
	}
	if in.ActionGroupDefault != nil {
		out.ActionGroupDefault = string(*in.ActionGroupDefault)
	}
	if in.NotificationsEnabled != nil {
		out.NotificationsEnabled = *in.NotificationsEnabled
	}
	if in.NotificationsSound != nil {
		out.NotificationsSound = *in.NotificationsSound
	}
	if in.NotificationEvents != nil {
		out.NotificationEvents = &domain.NotificationEvents{
			WaitingInput:  in.NotificationEvents.WaitingInput,
			Error:         in.NotificationEvents.Error,
			TurnCompleted: in.NotificationEvents.TurnCompleted,
		}
	}
	if in.NewSessionDefaults != nil {
		out.NewSessionDefaults = &domain.NewSessionDefaults{Harness: in.NewSessionDefaults.Harness}
		if in.NewSessionDefaults.ModelId != nil {
			out.NewSessionDefaults.ModelID = *in.NewSessionDefaults.ModelId
		}
		if in.NewSessionDefaults.ThinkingLevel != nil {
			out.NewSessionDefaults.ThinkingLevel = *in.NewSessionDefaults.ThinkingLevel
		}
	}
	if in.TriggerModel != nil {
		out.TriggerModel = &domain.TriggerModel{
			Harness: in.TriggerModel.Harness,
			ModelID: in.TriggerModel.ModelId,
		}
		if in.TriggerModel.ThinkingLevel != nil {
			out.TriggerModel.ThinkingLevel = *in.TriggerModel.ThinkingLevel
		}
	}
	if len(in.HarnessDefaultModes) > 0 {
		out.HarnessDefaultModes = make(map[string]string, len(in.HarnessDefaultModes))
		for k, v := range in.HarnessDefaultModes {
			out.HarnessDefaultModes[k] = v
		}
	}
	if len(in.PermissionRules) > 0 {
		out.PermissionRules = make(map[string]domain.HarnessPermissionRules, len(in.PermissionRules))
		for k, v := range in.PermissionRules {
			out.PermissionRules[k] = domain.HarnessPermissionRules{
				Allow: append([]string(nil), v.Allow...),
				Deny:  append([]string(nil), v.Deny...),
			}
		}
	}
	if in.AutoRename != nil {
		out.AutoRename = domain.AutoRenameSettings{
			Enabled: in.AutoRename.Enabled,
		}
		if in.AutoRename.Harness != nil {
			out.AutoRename.Harness = *in.AutoRename.Harness
		}
		if in.AutoRename.ModelId != nil {
			out.AutoRename.ModelID = *in.AutoRename.ModelId
		}
		if in.AutoRename.ThinkingLevel != nil {
			out.AutoRename.ThinkingLevel = *in.AutoRename.ThinkingLevel
		}
		if in.AutoRename.Language != nil {
			out.AutoRename.Language = string(*in.AutoRename.Language)
		}
		if in.AutoRename.StyleHint != nil {
			out.AutoRename.StyleHint = *in.AutoRename.StyleHint
		}
	}
	if in.Mcp != nil {
		mcp := &domain.MCPSettings{}
		if in.Mcp.AccessMode != nil {
			mcp.AccessMode = string(*in.Mcp.AccessMode)
		}
		if in.Mcp.SubagentWakeMode != nil {
			mcp.SubagentWakeMode = string(*in.Mcp.SubagentWakeMode)
		}
		out.MCP = mcp
	}
	if in.Workspace != nil {
		ws := &domain.WorkspaceSettings{
			ProjectRoots:      append([]string(nil), in.Workspace.ProjectRoots...),
			SyncReposCheckout: cloneBoolPtr(in.Workspace.SyncReposCheckout),
			SyncReposWorktree: cloneBoolPtr(in.Workspace.SyncReposWorktree),
		}
		if in.Workspace.CloneTargetDir != nil {
			ws.CloneTargetDir = *in.Workspace.CloneTargetDir
		}
		if in.Workspace.DefaultGitMode != nil {
			ws.DefaultGitMode = string(*in.Workspace.DefaultGitMode)
		}
		out.Workspace = ws
	}
	if in.Runtime != nil {
		out.Runtime = &domain.NodeRuntimeSettings{
			HarnessIdleTimeoutMinutes: cloneIntPtr(in.Runtime.HarnessIdleTimeoutMinutes),
			ShareCodexAppServer:       cloneBoolPtr(in.Runtime.ShareCodexAppServer),
			ColdArchiveAgeDays:        cloneIntPtr(in.Runtime.ColdArchiveAgeDays),
		}
	}
	if in.Updates != nil {
		out.Updates = &domain.NodeUpdateSettings{
			AutoCheck:          cloneBoolPtr(in.Updates.AutoCheck),
			AutoResumeOnUpdate: cloneBoolPtr(in.Updates.AutoResumeOnUpdate),
		}
	}
	return out
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func mcpSettingsToAPI(m *domain.MCPSettings) *api.MCPSettings {
	if m == nil {
		return nil
	}
	out := &api.MCPSettings{}
	if m.AccessMode != "" {
		v := api.MCPSettingsAccessMode(m.AccessMode)
		out.AccessMode = &v
	}
	if m.SubagentWakeMode != "" {
		v := api.MCPSettingsSubagentWakeMode(m.SubagentWakeMode)
		out.SubagentWakeMode = &v
	}
	return out
}

func workspaceSettingsToAPI(w *domain.WorkspaceSettings) *api.WorkspaceSettings {
	if w == nil {
		return nil
	}
	out := &api.WorkspaceSettings{
		ProjectRoots:      append([]string(nil), w.ProjectRoots...),
		CloneTargetDir:    strPtr(w.CloneTargetDir),
		SyncReposCheckout: cloneBoolPtr(w.SyncReposCheckout),
		SyncReposWorktree: cloneBoolPtr(w.SyncReposWorktree),
	}
	if w.DefaultGitMode != "" {
		v := api.WorkspaceSettingsDefaultGitMode(w.DefaultGitMode)
		out.DefaultGitMode = &v
	}
	return out
}

func nodeRuntimeSettingsToAPI(r *domain.NodeRuntimeSettings) *api.NodeRuntimeSettings {
	if r == nil {
		return nil
	}
	return &api.NodeRuntimeSettings{
		HarnessIdleTimeoutMinutes: cloneIntPtr(r.HarnessIdleTimeoutMinutes),
		ShareCodexAppServer:       cloneBoolPtr(r.ShareCodexAppServer),
		ColdArchiveAgeDays:        cloneIntPtr(r.ColdArchiveAgeDays),
	}
}

func nodeUpdateSettingsToAPI(u *domain.NodeUpdateSettings) *api.NodeUpdateSettings {
	if u == nil {
		return nil
	}
	return &api.NodeUpdateSettings{
		AutoCheck:          cloneBoolPtr(u.AutoCheck),
		AutoResumeOnUpdate: cloneBoolPtr(u.AutoResumeOnUpdate),
	}
}

func newSessionDefaultsToAPI(d *domain.NewSessionDefaults) *api.NewSessionDefaults {
	if d == nil {
		return nil
	}
	return &api.NewSessionDefaults{
		Harness:       d.Harness,
		ModelId:       strPtr(d.ModelID),
		ThinkingLevel: strPtr(d.ThinkingLevel),
	}
}

func triggerModelToAPI(m *domain.TriggerModel) *api.TriggerModel {
	if m == nil {
		return nil
	}
	return &api.TriggerModel{
		Harness:       m.Harness,
		ModelId:       m.ModelID,
		ThinkingLevel: strPtr(m.ThinkingLevel),
	}
}
