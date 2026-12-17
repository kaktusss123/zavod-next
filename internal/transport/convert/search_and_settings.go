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
	var readingFontSize *api.NodeSettingsReadingFontSize
	if st.Settings.ReadingFontSize != 0 {
		v := api.NodeSettingsReadingFontSize(st.Settings.ReadingFontSize)
		readingFontSize = &v
	}
	nodeDisplayName := strPtr(st.Settings.NodeDisplayName)
	nodeIcon := strPtr(st.Settings.NodeIcon)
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
	autoRename := &api.AutoRenameSettings{
		Enabled:       st.Settings.AutoRename.Enabled,
		Harness:       strPtr(st.Settings.AutoRename.Harness),
		ModelId:       strPtr(st.Settings.AutoRename.ModelID),
		ThinkingLevel: strPtr(st.Settings.AutoRename.ThinkingLevel),
	}

	return api.NodeSettingsResponse{
		Version:   st.Version,
		UpdatedAt: st.UpdatedAt,
		Settings: api.NodeSettings{
			FeedColumnWidth:      feedWidth,
			ReadingFont:          readingFont,
			ReadingFontSize:      readingFontSize,
			NodeDisplayName:      nodeDisplayName,
			NodeIcon:             nodeIcon,
			BusySubmitMode:       busyMode,
			ActionGroupDefault:   groupDefault,
			HarnessDefaultModes:  modes,
			NotificationsEnabled: &notifEnabled,
			NotificationsSound:   &notifSound,
			PermissionRules:      rules,
			AutoRename:           autoRename,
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
		out.ReadingFontSize = int(*in.ReadingFontSize)
	}
	if in.NodeDisplayName != nil {
		out.NodeDisplayName = *in.NodeDisplayName
	}
	if in.NodeIcon != nil {
		out.NodeIcon = *in.NodeIcon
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
	}
	return out
}
