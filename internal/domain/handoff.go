package domain

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// SessionHarnessThread records a session's native CLI thread ID and last seen
// event sequence number for a specific harness.
type SessionHarnessThread struct {
	SessionID       string
	Harness         string
	NativeSessionID string
	LastSeenSeq     int64
	UpdatedAt       time.Time
}

// HandoffSessionCmd switches a session's active harness in place while preserving
// its workspace, projects, task, change requests, uploads, and secret files.
type HandoffSessionCmd struct {
	SessionID      string `json:"sessionId"`
	Harness        string `json:"harness"`
	ModelID        string `json:"modelId,omitempty"`
	ThinkingLevel  string `json:"thinkingLevel,omitempty"`
	ServiceTier    string `json:"serviceTier,omitempty"`
	PermissionMode string `json:"permissionMode,omitempty"`
	PauseQueue     bool   `json:"pauseQueue,omitempty"`
}

// Validate enforces structural invariants for HandoffSessionCmd across HTTP, peer, and engine boundaries.
func (cmd HandoffSessionCmd) Validate() error {
	if strings.TrimSpace(cmd.SessionID) == "" {
		return fmt.Errorf("%w: sessionId is required", ErrBadRequest)
	}
	if strings.TrimSpace(cmd.Harness) == "" {
		return fmt.Errorf("%w: harness is required", ErrBadRequest)
	}
	return nil
}

// HandoffSessionResult describes the committed cross-agent session handoff.
type HandoffSessionResult struct {
	Session          Session         `json:"session"`
	Strategy         HandoffStrategy `json:"strategy"`
	TranscriptPath   string          `json:"transcriptPath"`
	IncludedMessages int             `json:"includedMessages"`
	OmittedMessages  int             `json:"omittedMessages"`
}

// CommitSessionHandoffCmd captures all state transitions persisted atomically during a handoff.
type CommitSessionHandoffCmd struct {
	SessionID          string
	FromHarness        string
	FromNativeID       string
	ToHarness          string
	ToNativeID         string
	ToModelID          string
	ToThinkingLevel    string
	ToServiceTier      string
	ToPermissionMode   string
	PendingHandoffPath string
	PauseQueue         bool
	EventPayload       HandoffEventPayload
}

// SessionHandoffStore is an optional Store port for cross-agent session handoff persistence.
type SessionHandoffStore interface {
	GetSessionHarnessThread(ctx context.Context, sessionID, harness string) (*SessionHarnessThread, error)
	HasSessionNativeThread(ctx context.Context, sessionID, harness, nativeSessionID string) (bool, error)
	CommitSessionHandoff(ctx context.Context, cmd CommitSessionHandoffCmd) (Session, []StreamEvent, error)
	ClearPendingHandoff(ctx context.Context, sessionID, expectedPath string) error
	ResetStaleDeltaHandoff(ctx context.Context, sessionID, harness, newPendingHandoffPath string) (Session, StreamEvent, error)
	ReadHandoffSourceEvents(ctx context.Context, sessionID string, afterSeq int64) ([]StreamEvent, error)
	ReadLatestSessionPlan(ctx context.Context, sessionID string) (*PlanEventPayload, error)
}

// HandoffFileStorage is an optional WorkspaceInspector port for atomic 0700/0600 handoff files.
type HandoffFileStorage interface {
	WriteHandoffFiles(sessionDir, handoffID string, briefContent, transcriptContent []byte) (briefRelPath, transcriptRelPath string, err error)
	ReadHandoffFile(sessionDir, relPath string) ([]byte, error)
}

// SessionHandoffService is an optional EngineService port for in-place cross-agent session handoffs.
type SessionHandoffService interface {
	HandoffSession(ctx context.Context, cmd HandoffSessionCmd) (HandoffSessionResult, error)
}

func permissionModeStrictnessRank(kind PermissionModeKind) (int, bool) {
	switch kind {
	case PermissionModeKindPlan, PermissionModeKindReadOnly:
		return 0, true
	case PermissionModeKindManual:
		return 1, true
	case PermissionModeKindWorkspaceUntrusted, PermissionModeKindAcceptEdits:
		return 2, true
	case PermissionModeKindWorkspaceOnRequest:
		return 3, true
	case PermissionModeKindAutomatic:
		return 4, true
	case PermissionModeKindZavodAutoApprove:
		return 5, true
	case PermissionModeKindUnrestricted:
		return 6, true
	default:
		return 0, false
	}
}

func lookupPermissionModeKind(mode string, caps Capabilities) (PermissionModeKind, bool) {
	trimmed := strings.TrimSpace(mode)
	if trimmed == "" {
		return "", false
	}
	if kind, ok := caps.PermissionModeKinds[trimmed]; ok {
		return kind, true
	}
	for k, kind := range caps.PermissionModeKinds {
		if strings.EqualFold(k, trimmed) {
			return kind, true
		}
	}
	switch strings.ToLower(trimmed) {
	case "read-only", "readonly", "plan":
		return PermissionModeKindReadOnly, true
	case "default":
		return PermissionModeKindManual, true
	case "untrusted":
		return PermissionModeKindWorkspaceUntrusted, true
	case "accept-edits":
		return PermissionModeKindAcceptEdits, true
	case "on-request", "workspace-write":
		return PermissionModeKindWorkspaceOnRequest, true
	case "auto":
		return PermissionModeKindAutomatic, true
	case PermissionModeZavodAutoApprove:
		return PermissionModeKindZavodAutoApprove, true
	case "never", "full-access", "danger-full-access", "bypass", "yolo":
		return PermissionModeKindUnrestricted, true
	default:
		return "", false
	}
}

func isReadyModeLessCaps(caps Capabilities) bool {
	return len(caps.PermissionModes) == 0 && (caps.Availability == "" || caps.Availability == HarnessReady)
}

// PermissionModeExceeds reports whether targetMode on targetCaps represents a
// more permissive (or unprovably safe) execution policy than sourceMode on sourceCaps.
func PermissionModeExceeds(
	targetMode string,
	targetCaps Capabilities,
	sourceMode string,
	sourceCaps Capabilities,
) bool {
	effectiveTarget := strings.TrimSpace(targetMode)
	if effectiveTarget == "" {
		effectiveTarget = strings.TrimSpace(targetCaps.DefaultPermissionMode)
	}
	effectiveSource := strings.TrimSpace(sourceMode)
	if effectiveSource == "" {
		effectiveSource = strings.TrimSpace(sourceCaps.DefaultPermissionMode)
	}
	sameHarness := targetCaps.Harness != "" && strings.EqualFold(targetCaps.Harness, sourceCaps.Harness)
	sourceKind, hasSource := lookupPermissionModeKind(effectiveSource, sourceCaps)

	// Mode-less or unprobed target: cannot prove any explicit permissionMode is enforced,
	// and omitted mode is treated as unrestricted unless both sides are ready mode-less
	// same-harness (e.g., pi -> pi) or the caller is already proven unrestricted.
	if len(targetCaps.PermissionModes) == 0 {
		if effectiveTarget != "" || targetCaps.Harness == "" {
			return true
		}
		if sameHarness && effectiveSource == "" && isReadyModeLessCaps(sourceCaps) && isReadyModeLessCaps(targetCaps) {
			return false
		}
		return !hasSource || sourceKind != PermissionModeKindUnrestricted
	}

	// Target declares supported modes: require an explicit or default mode from its allowlist.
	if effectiveTarget == "" || !slices.Contains(targetCaps.PermissionModes, effectiveTarget) {
		return true
	}

	// Identical literal mode on the same harness never escalates (also covers test/custom modes).
	if sameHarness && effectiveTarget == effectiveSource {
		return false
	}

	targetKind, hasTarget := lookupPermissionModeKind(effectiveTarget, targetCaps)
	if hasSource && hasTarget {
		if targetKind == PermissionModeKindZavodAutoApprove && sourceKind != PermissionModeKindZavodAutoApprove {
			return true
		}
		sourceRank, sOK := permissionModeStrictnessRank(sourceKind)
		targetRank, tOK := permissionModeStrictnessRank(targetKind)
		if sOK && tOK {
			return targetRank > sourceRank
		}
	}
	// Downgrading to a rank-0 read-only/plan mode advertised by target never escalates privileges.
	if hasTarget {
		if targetRank, ok := permissionModeStrictnessRank(targetKind); ok && targetRank == 0 {
			return false
		}
	}

	// Fail closed whenever the target policy cannot be proven <= source policy.
	return true
}

// ResolveHandoffPermissionMode selects a permission mode supported by targetCaps
// without silently escalating privileges relative to sourceMode on sourceCaps.
// If requestedMode is explicitly supported by targetCaps, it is honored verbatim.
// Otherwise, it prefers an exact PermissionModeKind match, then the highest-rank
// target mode whose strictness rank is <= the source mode's rank (never auto-opting
// into zavod_auto_approve unless source was zavod_auto_approve), then the strictest
// available ranked target mode when all target modes exceed sourceRank, falling back
// to targetCaps.DefaultPermissionMode only when no ranked target mode is known.
func ResolveHandoffPermissionMode(
	requestedMode string,
	sourceMode string,
	sourceCaps Capabilities,
	targetCaps Capabilities,
) string {
	requested := strings.TrimSpace(requestedMode)
	if len(targetCaps.PermissionModes) == 0 {
		if requested != "" && requested == targetCaps.DefaultPermissionMode {
			return requested
		}
		return targetCaps.DefaultPermissionMode
	}
	if requested != "" && slices.Contains(targetCaps.PermissionModes, requested) {
		return requested
	}

	sourceKind, hasSourceKind := lookupPermissionModeKind(sourceMode, sourceCaps)
	if !hasSourceKind && requested != "" {
		sourceKind, hasSourceKind = lookupPermissionModeKind(requested, sourceCaps)
	}
	if hasSourceKind {
		if sourceRank, ok := permissionModeStrictnessRank(sourceKind); ok {
			// 1. Exact kind match on target.
			for _, mode := range targetCaps.PermissionModes {
				if targetCaps.PermissionModeKinds[mode] == sourceKind {
					return mode
				}
			}
			// 2. Least-restrictive mode on target that does not exceed sourceRank.
			bestMode := ""
			bestRank := -1
			strictestMode := ""
			strictestRank := -1
			for _, mode := range targetCaps.PermissionModes {
				kind, known := targetCaps.PermissionModeKinds[mode]
				if !known {
					continue
				}
				if kind == PermissionModeKindZavodAutoApprove && sourceKind != PermissionModeKindZavodAutoApprove {
					continue
				}
				rank, valid := permissionModeStrictnessRank(kind)
				if !valid {
					continue
				}
				if strictestMode == "" || rank < strictestRank {
					strictestRank = rank
					strictestMode = mode
				}
				if rank > sourceRank {
					continue
				}
				if rank > bestRank {
					bestRank = rank
					bestMode = mode
				}
			}
			if bestMode != "" {
				return bestMode
			}
			// 3. All ranked target modes exceed sourceRank: pick the strictest available
			//    ranked mode instead of falling back to a potentially permissive default.
			if strictestMode != "" {
				return strictestMode
			}
		}
	}

	if def := strings.TrimSpace(targetCaps.DefaultPermissionMode); def != "" &&
		slices.Contains(targetCaps.PermissionModes, def) {
		return def
	}
	return targetCaps.DefaultPermissionMode
}
