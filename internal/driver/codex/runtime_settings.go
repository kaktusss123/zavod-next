package codex

import (
	"encoding/json"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type threadSettingsUpdatedNotification struct {
	ThreadID       string          `json:"threadId"`
	ThreadSettings json.RawMessage `json:"threadSettings"`
}

type threadSettingsWire struct {
	Model          string          `json:"model"`
	Effort         string          `json:"effort"`
	ApprovalPolicy json.RawMessage `json:"approvalPolicy"`
	SandboxPolicy  *sandboxPolicy  `json:"sandboxPolicy"`
}

func executionSettingsFromTurnStart(params turnStartParams) *domain.ExecutionSettings {
	sent := domain.ExecutionSettings{
		ModelID:        params.Model,
		ThinkingLevel:  params.Effort,
		PermissionMode: mapCodexPermissionMode(params.ApprovalPolicy, params.SandboxPolicy),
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
		PermissionMode: mapCodexPermissionMode(approvalPolicy, wire.SandboxPolicy),
	}
	if obs == (domain.ExecutionSettings{}) {
		return nil
	}
	return &obs
}

// mapCodexPermissionMode maps only exact known (approvalPolicy, sandboxPolicy)
// pairs to a canonical Codex permission mode. Partial or unrecognized pairs
// remain empty rather than guessing from individual field names.
func mapCodexPermissionMode(approvalPolicy string, policy *sandboxPolicy) string {
	if policy == nil {
		return ""
	}
	approvalPolicy = strings.TrimSpace(approvalPolicy)
	sandboxType := strings.TrimSpace(policy.Type)
	switch {
	case approvalPolicy == "never" && sandboxType == "dangerFullAccess":
		return "never"
	case approvalPolicy == "on-request" && sandboxType == "workspaceWrite" && !policy.NetworkAccess:
		return "on-request"
	case approvalPolicy == "untrusted" && sandboxType == "workspaceWrite" && !policy.NetworkAccess:
		return "untrusted"
	case approvalPolicy == "untrusted" && sandboxType == "readOnly" && !policy.NetworkAccess:
		return "read-only"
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

func (s *Session) onThreadSettingsUpdated(params json.RawMessage) {
	var n threadSettingsUpdatedNotification
	if err := json.Unmarshal(params, &n); err != nil || n.ThreadID == "" {
		return
	}
	obs := parseThreadSettings(n.ThreadSettings)
	s.eventMu.Lock()
	// Ignore notifications for unregistered thread IDs: pre-registration updates
	// cannot be reliably attributed to a future thread and are not buffered.
	if _, known := s.streamByThread[n.ThreadID]; known {
		// Storing nil keeps the key present as an explicit clear so a later seed
		// cannot reinstate an older model.
		s.threadObserved[n.ThreadID] = obs
	}
	s.eventMu.Unlock()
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
