package codex

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type threadSettingsUpdatedNotification struct {
	ThreadID       string          `json:"threadId"`
	ThreadSettings json.RawMessage `json:"threadSettings"`
}

type threadSettingsWire struct {
	Model             string          `json:"model"`
	Effort            string          `json:"effort"`
	ServiceTier       string          `json:"serviceTier"`
	ApprovalPolicy    json.RawMessage `json:"approvalPolicy"`
	ApprovalsReviewer string          `json:"approvalsReviewer"`
	SandboxPolicy     *sandboxPolicy  `json:"sandboxPolicy"`
}

func executionSettingsFromTurnStart(params turnStartParams) *domain.ExecutionSettings {
	sent := domain.ExecutionSettings{
		ModelID:        params.Model,
		ThinkingLevel:  params.Effort,
		ServiceTier:    params.ServiceTier,
		PermissionMode: mapCodexPermissionMode(params.ApprovalPolicy, params.ApprovalsReviewer, params.SandboxPolicy),
	}
	if sent == (domain.ExecutionSettings{}) {
		return nil
	}
	return &sent
}

func parseThreadSettings(raw json.RawMessage) *domain.ExecutionSettings {
	var wire threadSettingsWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil
	}
	var approvalPolicy string
	if len(wire.ApprovalPolicy) > 0 {
		_ = json.Unmarshal(wire.ApprovalPolicy, &approvalPolicy)
	}
	obs := domain.ExecutionSettings{
		ModelID:        strings.TrimSpace(wire.Model),
		ThinkingLevel:  strings.TrimSpace(wire.Effort),
		ServiceTier:    strings.TrimSpace(wire.ServiceTier),
		PermissionMode: mapCodexPermissionMode(approvalPolicy, wire.ApprovalsReviewer, wire.SandboxPolicy),
	}
	if obs == (domain.ExecutionSettings{}) {
		return nil
	}
	return &obs
}

// mapCodexPermissionMode maps only exact known (approvalPolicy, approvalsReviewer, sandboxPolicy)
// combinations to a canonical Codex permission mode. Partial or unrecognized combinations
// remain empty rather than guessing from individual field names.
func mapCodexPermissionMode(approvalPolicy, approvalsReviewer string, policy *sandboxPolicy) string {
	if policy == nil {
		return ""
	}
	approvalPolicy = strings.TrimSpace(approvalPolicy)
	approvalsReviewer = strings.TrimSpace(approvalsReviewer)
	sandboxType := strings.TrimSpace(policy.Type)
	isAutoReviewer := approvalsReviewer == "auto_review" || approvalsReviewer == "guardian_subagent"
	isUserReviewer := approvalsReviewer == "" || approvalsReviewer == "user"
	switch {
	case approvalPolicy == "never" && sandboxType == "dangerFullAccess":
		return "never"
	case approvalPolicy == "on-request" && sandboxType == "workspaceWrite" && !policy.NetworkAccess && isAutoReviewer:
		return "auto"
	case approvalPolicy == "on-request" && sandboxType == "workspaceWrite" && !policy.NetworkAccess && isUserReviewer:
		return "on-request"
	case (approvalPolicy == "on-request" || approvalPolicy == "untrusted") && sandboxType == "readOnly" && !policy.NetworkAccess && isUserReviewer:
		return "read-only"
	case approvalPolicy == "untrusted" && sandboxType == "workspaceWrite" && !policy.NetworkAccess:
		return "untrusted"
	default:
		return ""
	}
}

func (s *Session) seedObservedThreadModel(threadID, modelID string) {
	modelID = strings.TrimSpace(modelID)
	if threadID == "" || modelID == "" {
		return
	}
	s.eventMu.Lock()
	if _, known := s.streamByThread[threadID]; known {
		if _, exists := s.threadObserved[threadID]; !exists {
			s.threadObserved[threadID] = &domain.ExecutionSettings{ModelID: modelID}
		}
	}
	s.eventMu.Unlock()
}

func (s *Session) onThreadSettingsUpdated(ctx context.Context, params json.RawMessage) {
	var n threadSettingsUpdatedNotification
	if err := json.Unmarshal(params, &n); err != nil || n.ThreadID == "" {
		return
	}
	obs := parseThreadSettings(n.ThreadSettings)
	var updatedSubagent *domain.Stream
	s.eventMu.Lock()
	// Ignore notifications for unregistered thread IDs: pre-registration updates
	// cannot be reliably attributed to a future thread and are not buffered.
	if streamID, known := s.streamByThread[n.ThreadID]; known {
		// Storing nil keeps the key present as an explicit clear so a later seed
		// cannot reinstate an older model.
		s.threadObserved[n.ThreadID] = obs
		if streamID != "root" && obs != nil {
			if st, exists := s.subagentStreams[streamID]; exists {
				changed := false
				if obs.ModelID != "" && st.ModelID != obs.ModelID {
					st.ModelID = obs.ModelID
					changed = true
				}
				if obs.ThinkingLevel != "" && st.ThinkingLevel != obs.ThinkingLevel {
					st.ThinkingLevel = obs.ThinkingLevel
					changed = true
				}
				if changed {
					s.subagentStreams[streamID] = st
					cp := st
					updatedSubagent = &cp
				}
			}
		}
	}
	s.eventMu.Unlock()
	if updatedSubagent != nil && s.sink != nil {
		_ = s.sink.OnStreamUpsert(ctx, *updatedSubagent)
	}
}

func (s *Session) observedThreadSettings(threadID string) *domain.ExecutionSettings {
	if threadID == "" {
		return nil
	}
	s.eventMu.Lock()
	obs := s.threadObserved[threadID]
	s.eventMu.Unlock()
	return obs
}

func (s *Session) rootRuntimeSettings(sent *domain.ExecutionSettings) *domain.RuntimeSettings {
	rs := domain.NewLaunchRuntimeSettings(s.spec)
	rs.Sent = sent
	if obs := s.observedThreadSettings(s.NativeSessionID()); obs != nil {
		rs.Observed = obs
		rs.Scope = domain.RuntimeSettingsScopeThread
	}
	return rs
}

func (s *Session) childRuntimeSettings(threadID string) *domain.RuntimeSettings {
	obs := s.observedThreadSettings(threadID)
	if obs == nil {
		return nil
	}
	return &domain.RuntimeSettings{
		Observed: obs,
		Scope:    domain.RuntimeSettingsScopeThread,
	}
}
