package convert

import (
	"encoding/json"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

// StreamEventToAPI converts a domain.StreamEvent into a strict OpenAPI api.StreamEvent,
// normalizing nested domain structs (e.g. from SQLite payload_json) into camelCase API schemas.
func StreamEventToAPI(ev domain.StreamEvent) (api.StreamEvent, error) {
	kind := ev.Kind
	if kind == "" && len(ev.PayloadJSON) > 0 {
		var peek struct {
			Kind domain.StreamEventKind `json:"kind"`
		}
		if err := json.Unmarshal(ev.PayloadJSON, &peek); err == nil {
			kind = peek.Kind
		}
	}

	payload, err := convertStreamEventPayload(kind, ev.PayloadJSON)
	if err != nil {
		return api.StreamEvent{}, fmt.Errorf("convert stream event seq=%d kind=%s: %w", ev.Seq, kind, err)
	}

	return api.StreamEvent{
		Seq:       ev.Seq,
		SessionId: ev.SessionID,
		StreamId:  ev.StreamID,
		TurnId:    strPtr(ev.TurnID),
		CreatedAt: ev.CreatedAt,
		Payload:   payload,
	}, nil
}

func executionSettingsToAPI(s *domain.ExecutionSettings) *api.ExecutionSettings {
	if s == nil || *s == (domain.ExecutionSettings{}) {
		return nil
	}
	return &api.ExecutionSettings{
		Harness:        strPtr(s.Harness),
		ModelId:        strPtr(s.ModelID),
		ThinkingLevel:  strPtr(s.ThinkingLevel),
		PermissionMode: strPtr(s.PermissionMode),
		Provider:       strPtr(s.Provider),
	}
}

func runtimeSettingsToAPI(r *domain.RuntimeSettings) *api.RuntimeSettings {
	if r == nil {
		return nil
	}
	launch := executionSettingsToAPI(r.Launch)
	sent := executionSettingsToAPI(r.Sent)
	var observed *api.ExecutionSettings
	var scope *api.RuntimeSettingsScope
	if s := api.RuntimeSettingsScope(r.Scope); s.Valid() {
		if obs := executionSettingsToAPI(r.Observed); obs != nil {
			observed = obs
			scope = &s
		}
	}
	if launch == nil && sent == nil && observed == nil {
		return nil
	}
	return &api.RuntimeSettings{
		Launch:   launch,
		Sent:     sent,
		Observed: observed,
		Scope:    scope,
	}
}

func convertStreamEventPayload(kind domain.StreamEventKind, raw json.RawMessage) (api.StreamEventPayload, error) {
	var out api.StreamEventPayload
	switch kind {
	case domain.StreamEventKindMessage:
		var p domain.MessageEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		var delState *api.DeliveryState
		if p.DeliveryState != "" {
			v := api.DeliveryState(p.DeliveryState)
			delState = &v
		}
		var inputMode *api.InputMode
		if p.InputMode != "" {
			v := api.InputMode(p.InputMode)
			inputMode = &v
		}
		// The payload already has its discriminator. Avoid parsing large
		// message text again just to merge the same "kind" field into it.
		encoded, err := json.Marshal(api.MessageEventPayload{
			Kind:                api.MessageEventPayloadKindMessage,
			Role:                api.MessageEventPayloadRole(p.Role),
			Text:                p.Text,
			Delta:               boolPtr(p.Delta),
			Attachments:         AttachmentRefsToAPI(p.Attachments),
			DeliveryAttemptId:   strPtr(p.DeliveryAttemptID),
			DeliveryState:       delState,
			InputMode:           inputMode,
			CommandId:           strPtr(p.CommandID),
			QueueMessageId:      strPtr(p.QueueMessageID),
			RestoredFromArchive: boolPtr(p.RestoredFromArchive),
			SavedSettings:       executionSettingsToAPI(p.SavedSettings),
		})
		if err != nil {
			return out, err
		}
		err = out.UnmarshalJSON(encoded)
		return out, err

	case domain.StreamEventKindThinking:
		var p domain.ThinkingEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		err := out.FromThinkingEventPayload(api.ThinkingEventPayload{
			Kind:     api.ThinkingEventPayloadKindThinking,
			Text:     p.Text,
			Delta:    boolPtr(p.Delta),
			Finished: boolPtr(p.Finished),
		})
		return out, err

	case domain.StreamEventKindToolCall:
		var p domain.ToolCallEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		var cat *api.ToolCallCategory
		if p.Category != "" {
			v := api.ToolCallCategory(p.Category)
			cat = &v
		}
		err := out.FromToolCallEventPayload(api.ToolCallEventPayload{
			Kind:            api.ToolCallEventPayloadKindToolCall,
			ToolCallId:      p.ToolCallID,
			Name:            p.Name,
			Category:        cat,
			Status:          api.ToolCallStatus(p.Status),
			Cwd:             strPtr(p.Cwd),
			ExitCode:        intToInt32Ptr(p.ExitCode),
			LineCount:       intToInt32Ptr(p.LineCount),
			Summary:         strPtr(p.Summary),
			RawArguments:    strPtr(p.RawArguments),
			Output:          strPtr(p.Output),
			OutputTruncated: boolPtr(p.OutputTruncated),
			Error:           strPtr(p.Error),
			ChildStreamId:   strPtr(p.ChildStreamID),
		})
		return out, err

	case domain.StreamEventKindTurn:
		var p domain.TurnEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		var delState *api.DeliveryState
		if p.DeliveryState != "" {
			v := api.DeliveryState(p.DeliveryState)
			delState = &v
		}
		var delEvidence *api.DeliveryEvidence
		if p.DeliveryEvidence != "" {
			v := api.DeliveryEvidence(p.DeliveryEvidence)
			delEvidence = &v
		}
		var usage *api.TokenUsage
		if p.Usage != nil {
			u := api.TokenUsage{
				InputTokens:  p.Usage.InputTokens,
				OutputTokens: p.Usage.OutputTokens,
			}
			if p.Usage.CacheReadTokens > 0 {
				v := p.Usage.CacheReadTokens
				u.CacheReadTokens = &v
			}
			if p.Usage.CacheWriteTokens > 0 {
				v := p.Usage.CacheWriteTokens
				u.CacheWriteTokens = &v
			}
			usage = &u
		}
		err := out.FromTurnEventPayload(api.TurnEventPayload{
			Kind:              api.TurnEventPayloadKindTurn,
			Status:            api.TurnStatus(p.Status),
			DeliveryAttemptId: strPtr(p.DeliveryAttemptID),
			DeliveryState:     delState,
			DeliveryEvidence:  delEvidence,
			ErrorCode:         strPtr(p.ErrorCode),
			ErrorMessage:      strPtr(p.ErrorMessage),
			Usage:             usage,
			RuntimeSettings:   runtimeSettingsToAPI(p.RuntimeSettings),
		})
		return out, err

	case domain.StreamEventKindStream:
		var p domain.StreamLifecycleEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		err := out.FromStreamLifecycleEventPayload(api.StreamLifecycleEventPayload{
			Kind:   api.StreamLifecycleEventPayloadKindStream,
			Stream: StreamToAPI(p.Stream),
		})
		return out, err

	case domain.StreamEventKindDialog:
		var p domain.DialogEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		err := out.FromDialogEventPayload(api.DialogEventPayload{
			Kind:                api.DialogEventPayloadKindDialog,
			Dialog:              DialogToAPI(p.Dialog),
			CommandId:           strPtr(p.CommandID),
			DeliveryAttemptId:   strPtr(p.DeliveryAttemptID),
			RestoredFromArchive: boolPtr(p.RestoredFromArchive),
		})
		return out, err

	case domain.StreamEventKindQueue:
		var p domain.QueueEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		var msg *api.QueuedMessage
		if p.Message != nil {
			m := QueuedMessageToAPI(*p.Message)
			msg = &m
		}
		err := out.FromQueueEventPayload(api.QueueEventPayload{
			Kind:                api.QueueEventPayloadKindQueue,
			Action:              api.QueueAction(p.Action),
			QueuePaused:         p.QueuePaused,
			Message:             msg,
			MessageId:           strPtr(p.MessageID),
			RestoredFromArchive: boolPtr(p.RestoredFromArchive),
		})
		return out, err

	case domain.StreamEventKindSession:
		var p domain.SessionEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		var sess *api.Session
		if p.Session != nil {
			s := SessionToAPI(*p.Session)
			sess = &s
		}
		var proj *api.ProjectRef
		if p.Project != nil {
			pr := ProjectRefToAPI(*p.Project)
			proj = &pr
		}
		err := out.FromSessionEventPayload(api.SessionEventPayload{
			Kind:                   api.SessionEventPayloadKindSession,
			Action:                 api.SessionMutationAction(p.Action),
			Session:                sess,
			Project:                proj,
			ProjectName:            strPtr(p.ProjectName),
			SandboxRestartRequired: p.SandboxRestartRequired,
		})
		return out, err

	default:
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &out); err == nil {
				return out, nil
			}
		}
		return out, fmt.Errorf("unknown stream event kind %q", kind)
	}
}
