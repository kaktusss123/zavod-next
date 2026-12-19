package agy

import (
	"slices"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type setterTarget uint8

const (
	setterTargetModel setterTarget = iota
	setterTargetThought
	setterTargetMode
)

func (o sessionOptions) valueFor(target setterTarget) string {
	switch target {
	case setterTargetModel:
		return o.model.CurrentValue
	case setterTargetThought:
		return o.thought.CurrentValue
	case setterTargetMode:
		return o.mode.CurrentValue
	default:
		return ""
	}
}

func nonEmptySettings(s domain.ExecutionSettings) *domain.ExecutionSettings {
	if s == (domain.ExecutionSettings{}) {
		return nil
	}
	return &s
}

func observedFromOptions(opts sessionOptions, fallbackModel, fallbackMode string) *domain.ExecutionSettings {
	obs := domain.ExecutionSettings{
		ModelID:        strings.TrimSpace(opts.model.CurrentValue),
		ThinkingLevel:  strings.TrimSpace(opts.thought.CurrentValue),
		PermissionMode: strings.TrimSpace(opts.mode.CurrentValue),
	}
	if obs.ModelID == "" {
		obs.ModelID = strings.TrimSpace(fallbackModel)
	}
	if obs.PermissionMode == "" {
		obs.PermissionMode = strings.TrimSpace(fallbackMode)
	}
	return nonEmptySettings(obs)
}

func observedFromMetadata(m sessionMetadata, opts sessionOptions) (*domain.ExecutionSettings, bool) {
	hasSnapshot := m.ConfigOptions != nil ||
		strings.TrimSpace(m.Models.CurrentModelID) != "" ||
		strings.TrimSpace(m.Modes.CurrentModeID) != ""
	if !hasSnapshot {
		return nil, false
	}
	return observedFromOptions(opts, m.Models.CurrentModelID, m.Modes.CurrentModeID), true
}

func intersectObserved(a, b *domain.ExecutionSettings) *domain.ExecutionSettings {
	if a == nil || b == nil {
		return nil
	}
	var out domain.ExecutionSettings
	if a.ModelID != "" && a.ModelID == b.ModelID {
		out.ModelID = a.ModelID
	}
	if a.ThinkingLevel != "" && a.ThinkingLevel == b.ThinkingLevel {
		out.ThinkingLevel = a.ThinkingLevel
	}
	if a.PermissionMode != "" && a.PermissionMode == b.PermissionMode {
		out.PermissionMode = a.PermissionMode
	}
	return nonEmptySettings(out)
}

func (s *Session) observedVersion() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.observedSeq
}

func (s *Session) revokeAutoApproveLocked() {
	s.autoApprove = false
	s.autoApproveMode = ""
	s.modeRevision++
}

func (s *Session) revokeAutoApproveIfIncompatibleLocked(prevBase, mode string) {
	activeBase := s.autoApproveMode
	if activeBase == "" {
		activeBase = prevBase
	}
	if s.autoApproveBase == "" ||
		(mode != "" && mode != activeBase && mode != s.autoApproveBase) {
		s.revokeAutoApproveLocked()
	}
}

func (s *Session) applyObservedUpdate(sessionID string, update sessionUpdate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nativeID == "" || sessionID != s.nativeID {
		return
	}
	prevBase := s.autoApproveBase
	if s.autoApprove && s.autoApproveMode == "" {
		s.autoApproveMode = prevBase
	}
	switch update.Type {
	case "config_option_update":
		opts := parseConfigOptions(update.ConfigOptions)
		if opts.model.ID != "" {
			s.modelConfigID = opts.model.ID
		}
		if opts.thought.ID != "" {
			s.thoughtConfigID = opts.thought.ID
		}
		if v := strings.TrimSpace(opts.model.CurrentValue); v != "" {
			s.activeModelID = v
		}
		if v := strings.TrimSpace(opts.thought.CurrentValue); v != "" {
			s.activeThinkingLevel = v
		}
		if modeOpts := flattenOptions(opts.mode.Options); len(modeOpts) > 0 {
			modes := make([]string, 0, len(modeOpts))
			for _, opt := range modeOpts {
				if opt.Value != "" && opt.Value != domain.PermissionModeZavodAutoApprove && !slices.Contains(modes, opt.Value) {
					modes = append(modes, opt.Value)
				}
			}
			if len(modes) > 0 {
				s.autoApproveBase = autoApproveBase(modes)
			}
		}
		s.observed = observedFromOptions(opts, "", "")
	case "current_mode_update":
		var next domain.ExecutionSettings
		if s.observed != nil {
			next = *s.observed
		}
		next.PermissionMode = strings.TrimSpace(update.CurrentModeID)
		s.observed = nonEmptySettings(next)
	default:
		return
	}
	// A different native mode must not inherit the user's approval policy.
	// An unrelated partial config snapshot need not mention mode at all.
	mode := ""
	if s.observed != nil {
		mode = s.observed.PermissionMode
	}
	s.revokeAutoApproveIfIncompatibleLocked(prevBase, mode)
	s.observedSeq++
}

func (s *Session) reconcileObservedSetter(beforeSeq uint64, returned *domain.ExecutionSettings, hasSnapshot bool, target setterTarget, requested string) {
	requested = strings.TrimSpace(requested)
	s.mu.Lock()
	defer s.mu.Unlock()
	concurrent := s.observedSeq != beforeSeq
	if hasSnapshot {
		if concurrent {
			// ACP setter responses and session/update notifications carry no shared
			// order token, so on a race only fields where both snapshots agree are proven.
			s.observed = intersectObserved(s.observed, returned)
		} else {
			s.observed = returned
		}
		if s.autoApprove && returned != nil && returned.PermissionMode != "" {
			s.revokeAutoApproveIfIncompatibleLocked(s.autoApproveBase, returned.PermissionMode)
		}
		return
	}
	if s.observed == nil {
		return
	}
	next := *s.observed
	switch target {
	case setterTargetModel:
		if !concurrent || next.ModelID != requested {
			next.ModelID = ""
			next.ThinkingLevel = ""
		}
	case setterTargetThought:
		if !concurrent || next.ThinkingLevel != requested {
			next.ThinkingLevel = ""
		}
	case setterTargetMode:
		if !concurrent || next.PermissionMode != requested {
			next.PermissionMode = ""
		}
	}
	s.observed = nonEmptySettings(next)
}

func (s *Session) runtimeSettingsLocked() *domain.RuntimeSettings {
	rs := domain.NewLaunchRuntimeSettings(s.spec)
	if s.observed != nil {
		rs.Observed = s.observed
		rs.Scope = domain.RuntimeSettingsScopeSession
	}
	return rs
}
