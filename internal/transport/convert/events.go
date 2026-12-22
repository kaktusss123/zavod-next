package convert

import (
	"encoding/json"
	"fmt"
	"math"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

// StreamEventToAPI converts a domain.StreamEvent into a strict OpenAPI api.StreamEvent,
// normalizing nested domain structs (e.g. from SQLite payload_json) into camelCase API schemas.
func StreamEventToAPI(ev domain.StreamEvent) (api.StreamEvent, error) {
	var (
		payload api.StreamEventPayload
		err     error
	)
	if ev.NormalizedPayload && len(ev.PayloadJSON) > 0 {
		err = payload.UnmarshalJSON(ev.PayloadJSON)
	} else {
		kind := ev.Kind
		if kind == "" && len(ev.PayloadJSON) > 0 {
			var peek struct {
				Kind domain.StreamEventKind `json:"kind"`
			}
			if err := json.Unmarshal(ev.PayloadJSON, &peek); err == nil {
				kind = peek.Kind
			}
		}
		payload, err = convertStreamEventPayload(kind, ev.PayloadJSON)
	}
	if err != nil {
		return api.StreamEvent{}, fmt.Errorf("convert stream event seq=%d kind=%s: %w", ev.Seq, ev.Kind, err)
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
		ServiceTier:    strPtr(s.ServiceTier),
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

func nonNegInt64Ptr(v *int64) *int64 {
	if v == nil || *v < 0 {
		return nil
	}
	out := *v
	return &out
}

func tokenUsageToAPI(in *domain.TokenUsage) *api.TokenUsage {
	if in == nil {
		return nil
	}
	out := api.TokenUsage{
		InputTokens:      max(in.InputTokens, 0),
		OutputTokens:     max(in.OutputTokens, 0),
		CacheReadTokens:  nonNegInt64Ptr(in.CacheReadTokens),
		CacheWriteTokens: nonNegInt64Ptr(in.CacheWriteTokens),
		TotalTokens:      nonNegInt64Ptr(in.TotalTokens),
	}
	if in.CostUSD != nil && *in.CostUSD >= 0 && !math.IsNaN(*in.CostUSD) && !math.IsInf(*in.CostUSD, 0) {
		c := *in.CostUSD
		out.CostUsd = &c
		if in.CostEstimated != nil {
			est := *in.CostEstimated
			out.CostEstimated = &est
		}
	}
	if in.ContextUsed != nil && in.ContextLimit != nil && *in.ContextUsed >= 0 && *in.ContextLimit > 0 {
		used := *in.ContextUsed
		limit := *in.ContextLimit
		out.ContextUsed = &used
		out.ContextLimit = &limit
	}
	if scope := api.TokenUsageScope(in.UsageScope); scope.Valid() {
		out.UsageScope = &scope
	}
	return &out
}

func marshalPayloadInto(out *api.StreamEventPayload, payload any) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return out.UnmarshalJSON(encoded)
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
		var phase *api.MessagePhase
		if ph := api.MessagePhase(p.Phase); ph.Valid() {
			phase = &ph
		}
		var origin *api.MessageOrigin
		if o := api.MessageOrigin(p.Origin); o.Valid() {
			origin = &o
		}
		// The payload already has its discriminator. Avoid parsing large
		// message text again just to merge the same "kind" field into it.
		encoded, err := json.Marshal(api.MessageEventPayload{
			Kind:                api.MessageEventPayloadKindMessage,
			Role:                api.MessageEventPayloadRole(p.Role),
			Text:                p.Text,
			Origin:              origin,
			MessageId:           strPtr(p.MessageID),
			Phase:               phase,
			Delta:               boolPtr(p.Delta),
			Attachments:         AttachmentRefsToAPI(p.Attachments),
			SecretFiles:         SecretFileRefsToAPI(p.SecretFiles),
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
		err := marshalPayloadInto(&out, api.ThinkingEventPayload{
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
		var childOutcomes []api.ChildOutcome
		if len(p.ChildOutcomes) > 0 {
			childOutcomes = make([]api.ChildOutcome, 0, len(p.ChildOutcomes))
			for _, co := range p.ChildOutcomes {
				if co.ChildStreamID == "" {
					continue
				}
				var st *api.StreamStatus
				if s := api.StreamStatus(co.Status); s.Valid() {
					st = &s
				}
				childOutcomes = append(childOutcomes, api.ChildOutcome{
					ChildStreamId: co.ChildStreamID,
					Status:        st,
					Reason:        strPtr(co.Reason),
					Message:       strPtr(co.Message),
				})
			}
		}
		var secretFile *api.SecretFileRef
		if p.SecretFile != nil {
			sf := SecretFileRefToAPI(*p.SecretFile)
			secretFile = &sf
		}
		err := marshalPayloadInto(&out, api.ToolCallEventPayload{
			Kind:            api.ToolCallEventPayloadKindToolCall,
			ToolCallId:      p.ToolCallID,
			Name:            p.Name,
			Category:        cat,
			Status:          api.ToolCallStatus(p.Status),
			StatusReason:    strPtr(p.StatusReason),
			StartedAt:       p.StartedAt,
			Cwd:             strPtr(p.Cwd),
			ExitCode:        intToInt32Ptr(p.ExitCode),
			LineCount:       intToInt32Ptr(p.LineCount),
			Summary:         strPtr(p.Summary),
			RawArguments:    strPtr(p.RawArguments),
			Output:          strPtr(p.Output),
			OutputTruncated: boolPtr(p.OutputTruncated),
			DetailsDeferred: boolPtr(p.DetailsDeferred),
			Error:           strPtr(p.Error),
			ChildStreamId:   strPtr(p.ChildStreamID),
			ChildOutcomes:   childOutcomes,
			SecretFile:      secretFile,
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
		var outcomeConfidence *api.TurnOutcomeConfidence
		if c := api.TurnOutcomeConfidence(p.OutcomeConfidence); c.Valid() {
			outcomeConfidence = &c
		}
		err := marshalPayloadInto(&out, api.TurnEventPayload{
			Kind:              api.TurnEventPayloadKindTurn,
			Status:            api.TurnStatus(p.Status),
			OutcomeConfidence: outcomeConfidence,
			DeliveryAttemptId: strPtr(p.DeliveryAttemptID),
			DeliveryState:     delState,
			DeliveryEvidence:  delEvidence,
			ErrorCode:         strPtr(p.ErrorCode),
			ErrorMessage:      strPtr(p.ErrorMessage),
			Usage:             tokenUsageToAPI(p.Usage),
			RuntimeSettings:   runtimeSettingsToAPI(p.RuntimeSettings),
		})
		return out, err

	case domain.StreamEventKindStream:
		var p domain.StreamLifecycleEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		err := marshalPayloadInto(&out, api.StreamLifecycleEventPayload{
			Kind:   api.StreamLifecycleEventPayloadKindStream,
			Stream: StreamToAPI(p.Stream),
		})
		return out, err

	case domain.StreamEventKindDialog:
		var p domain.DialogEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		err := marshalPayloadInto(&out, api.DialogEventPayload{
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
		// The payload already has its discriminator. Avoid parsing large
		// queued message text again just to merge the same "kind" field into it.
		encoded, err := json.Marshal(api.QueueEventPayload{
			Kind:                api.QueueEventPayloadKindQueue,
			Action:              api.QueueAction(p.Action),
			QueuePaused:         p.QueuePaused,
			Message:             msg,
			MessageId:           strPtr(p.MessageID),
			RestoredFromArchive: boolPtr(p.RestoredFromArchive),
		})
		if err != nil {
			return out, err
		}
		err = out.UnmarshalJSON(encoded)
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
		err := marshalPayloadInto(&out, api.SessionEventPayload{
			Kind:                   api.SessionEventPayloadKindSession,
			Action:                 api.SessionMutationAction(p.Action),
			Session:                sess,
			Project:                proj,
			ProjectName:            strPtr(p.ProjectName),
			SandboxRestartRequired: p.SandboxRestartRequired,
		})
		return out, err

	case domain.StreamEventKindPlan:
		var p domain.PlanEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		entries := make([]api.PlanEntry, 0, len(p.Entries))
		for _, entry := range p.Entries {
			st := api.PlanEntryStatus(entry.Status)
			if !st.Valid() {
				st = api.PlanEntryStatusPending
			}
			entries = append(entries, api.PlanEntry{
				Text:       entry.Text,
				Status:     st,
				StepId:     strPtr(entry.StepID),
				ToolCallId: strPtr(entry.ToolCallID),
			})
		}
		err := marshalPayloadInto(&out, api.PlanEventPayload{
			Kind:        api.PlanEventPayloadKindPlan,
			Entries:     entries,
			Explanation: strPtr(p.Explanation),
			ToolCallId:  strPtr(p.ToolCallID),
		})
		return out, err

	case domain.StreamEventKindCompaction:
		var p domain.CompactionEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		var phase *api.CompactionEventPayloadPhase
		if ph := api.CompactionEventPayloadPhase(p.Phase); ph.Valid() {
			phase = &ph
		}
		err := out.FromCompactionEventPayload(api.CompactionEventPayload{
			Kind:                 api.CompactionEventPayloadKindCompaction,
			Phase:                phase,
			CompactionId:         strPtr(p.CompactionID),
			TokensBefore:         nonNegInt64Ptr(p.TokensBefore),
			TokensAfter:          nonNegInt64Ptr(p.TokensAfter),
			EstimatedTokensAfter: nonNegInt64Ptr(p.EstimatedTokensAfter),
			Summary:              strPtr(p.Summary),
		})
		return out, err

	case domain.StreamEventKindContext:
		var p domain.ContextEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		if p.ContextUsed < 0 || p.ContextLimit <= 0 {
			return out, fmt.Errorf("invalid context occupancy payload: used=%d limit=%d", p.ContextUsed, p.ContextLimit)
		}
		err := out.FromContextEventPayload(api.ContextEventPayload{
			Kind:         api.ContextEventPayloadKindContext,
			ContextUsed:  p.ContextUsed,
			ContextLimit: p.ContextLimit,
		})
		return out, err

	case domain.StreamEventKindHandoff:
		var p domain.HandoffEventPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return out, err
		}
		strategy := api.HandoffStrategy(p.Strategy)
		if !strategy.Valid() {
			strategy = api.HandoffStrategyFull
		}
		included := max(p.IncludedMessages, 0)
		omitted := max(p.OmittedMessages, 0)
		err := out.FromHandoffEventPayload(api.HandoffEventPayload{
			Kind:              api.HandoffEventPayloadKindHandoff,
			FromHarness:       p.FromHarness,
			ToHarness:         p.ToHarness,
			FromModelId:       strPtr(p.FromModelID),
			FromThinkingLevel: strPtr(p.FromThinkingLevel),
			ToModelId:         strPtr(p.ToModelID),
			ToThinkingLevel:   strPtr(p.ToThinkingLevel),
			ToServiceTier:     strPtr(p.ToServiceTier),
			ToPermissionMode:  strPtr(p.ToPermissionMode),
			Strategy:          strategy,
			TranscriptPath:    strPtr(p.TranscriptPath),
			IncludedMessages:  &included,
			OmittedMessages:   &omitted,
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
