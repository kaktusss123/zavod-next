package convert

import (
	"slices"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

// ListSessionsToAPI converts a slice of domain.SessionSummary into an OpenAPI ListSessionsResponse.
func ListSessionsToAPI(items []domain.SessionSummary) api.ListSessionsResponse {
	sessions := make([]api.SessionSummary, 0, len(items))
	for _, item := range items {
		sessions = append(sessions, SessionSummaryToAPI(item))
	}
	return api.ListSessionsResponse{
		Sessions: sessions,
	}
}

// SessionDetailToAPI converts domain.SessionDetail into an OpenAPI SessionDetailResponse.
func SessionDetailToAPI(d domain.SessionDetail) api.SessionDetailResponse {
	projects := make([]api.ProjectRef, 0, len(d.Projects))
	for _, p := range d.Projects {
		projects = append(projects, ProjectRefToAPI(p))
	}
	dialogs := make([]api.Dialog, 0, len(d.PendingDialogs))
	for _, dlg := range d.PendingDialogs {
		dialogs = append(dialogs, DialogToAPI(dlg))
	}
	return api.SessionDetailResponse{
		NodeId:         d.NodeID,
		NodeEpoch:      d.NodeEpoch,
		Session:        SessionToAPI(d.Session),
		Projects:       projects,
		PendingDialogs: dialogs,
		QueuedCount:    int32(d.QueuedCount),
		Result:         SessionResultPreviewToAPI(d.Result),
		Archive:        ArchivePolicyToAPI(d.Archive),
	}
}

// SessionMessagesPageToAPI converts domain.SessionMessagesPage into an OpenAPI SessionMessagesResponse.
func SessionMessagesPageToAPI(p domain.SessionMessagesPage) api.SessionMessagesResponse {
	messages := make([]api.SessionDialogueEntry, 0, len(p.Messages))
	for _, m := range p.Messages {
		entry := api.SessionDialogueEntry{
			Seq:           m.Seq,
			TurnId:        strPtr(m.TurnID),
			Kind:          api.DialogueEntryKind(m.Kind),
			Role:          strPtr(m.Role),
			Text:          strPtr(m.Text),
			TextTruncated: boolPtr(m.TextTruncated),
			Attachments:   slices.Clone(m.Attachments),
			CreatedAt:     m.CreatedAt,
		}
		if m.Phase != "" {
			phase := api.MessagePhase(m.Phase)
			entry.Phase = &phase
		}
		if m.ToolCall != nil {
			tc := &api.DialogueToolCall{
				ToolCallId:      m.ToolCall.ToolCallID,
				Name:            m.ToolCall.Name,
				Status:          api.ToolCallStatus(m.ToolCall.Status),
				Summary:         strPtr(m.ToolCall.Summary),
				Output:          strPtr(m.ToolCall.Output),
				OutputTruncated: boolPtr(m.ToolCall.OutputTruncated),
				Error:           strPtr(m.ToolCall.Error),
				Redacted:        boolPtr(m.ToolCall.Redacted),
			}
			if m.ToolCall.Category != "" {
				cat := api.ToolCallCategory(m.ToolCall.Category)
				tc.Category = &cat
			}
			entry.ToolCall = tc
		}
		messages = append(messages, entry)
	}
	return api.SessionMessagesResponse{
		SessionId:    p.SessionID,
		NodeEpoch:    p.NodeEpoch,
		LastSeq:      p.LastSeq,
		Messages:     messages,
		HasMore:      p.HasMore,
		NextAfterSeq: p.NextAfterSeq,
	}
}

// ToolCallDetailsToAPI converts domain.ToolCallDetails into an OpenAPI ToolCallDetailsResponse.
func ToolCallDetailsToAPI(d domain.ToolCallDetails) api.ToolCallDetailsResponse {
	var secretFile *api.SecretFileRef
	if d.SecretFile != nil {
		sf := SecretFileRefToAPI(*d.SecretFile)
		secretFile = &sf
	}
	return api.ToolCallDetailsResponse{
		ToolCallId:      d.ToolCallID,
		Summary:         strPtr(d.Summary),
		RawArguments:    strPtr(d.RawArguments),
		Output:          strPtr(d.Output),
		OutputTruncated: boolPtr(d.OutputTruncated),
		OutputPruned:    boolPtr(d.OutputPruned),
		Error:           strPtr(d.Error),
		SecretFile:      secretFile,
	}
}
