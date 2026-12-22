package domain

import (
	"context"
	"fmt"
	"strings"
)

// ForkAnchorMode selects whether a fork cuts strictly before or inclusively after the anchor message.
type ForkAnchorMode string

const (
	ForkAnchorModeBefore ForkAnchorMode = "before"
	ForkAnchorModeAfter  ForkAnchorMode = "after"
)

// ForkStrategy records how context was transferred into a forked session.
type ForkStrategy string

const (
	ForkStrategyNative  ForkStrategy = "native"
	ForkStrategyHandoff ForkStrategy = "handoff"
	ForkStrategyEmpty   ForkStrategy = "empty"
)

// ForkSessionCmd branches a new top-level session from a root-stream message in an existing session.
type ForkSessionCmd struct {
	SessionID      string         `json:"sessionId"`
	AnchorSeq      int64          `json:"anchorSeq"`
	Mode           ForkAnchorMode `json:"mode,omitempty"`
	Title          string         `json:"title,omitempty"`
	Harness        string         `json:"harness,omitempty"`
	ModelID        string         `json:"modelId,omitempty"`
	ThinkingLevel  string         `json:"thinkingLevel,omitempty"`
	ServiceTier    string         `json:"serviceTier,omitempty"`
	PermissionMode string         `json:"permissionMode,omitempty"`
}

// Validate enforces structural invariants for ForkSessionCmd across HTTP, peer, and engine boundaries.
func (cmd ForkSessionCmd) Validate() error {
	if strings.TrimSpace(cmd.SessionID) == "" {
		return fmt.Errorf("%w: sessionId is required", ErrBadRequest)
	}
	if cmd.AnchorSeq <= 0 {
		return fmt.Errorf("%w: anchorSeq must be positive", ErrBadRequest)
	}
	switch cmd.Mode {
	case "", ForkAnchorModeBefore, ForkAnchorModeAfter:
	default:
		return fmt.Errorf("%w: invalid fork mode %q", ErrBadRequest, cmd.Mode)
	}
	return nil
}

// ForkSessionResult describes the newly created forked session.
type ForkSessionResult struct {
	Session          Session      `json:"session"`
	Strategy         ForkStrategy `json:"strategy"`
	PrefillText      string       `json:"prefillText,omitempty"`
	TranscriptPath   string       `json:"transcriptPath,omitempty"`
	IncludedMessages int          `json:"includedMessages"`
	OmittedMessages  int          `json:"omittedMessages"`
}

// CommitForkedSessionCmd captures all state persisted atomically when committing a forked session.
type CommitForkedSessionCmd struct {
	SessionID          string
	Title              string
	TitleManual        bool
	Harness            string
	NativeSessionID    string
	PendingHandoffPath string
	WorkspaceDir       string
	ModelID            string
	ThinkingLevel      string
	ServiceTier        string
	PermissionMode     string
	Projects           []ProjectRef
	Task               *SessionTask
	CopiedEvents       []NewStreamEvent
}

// SessionForkStore is an optional Store port for committing forked sessions atomically.
type SessionForkStore interface {
	CommitForkedSession(ctx context.Context, cmd CommitForkedSessionCmd) (Session, StreamEvent, error)
}

// SessionForkService is an optional EngineService port for branching sessions from a message.
type SessionForkService interface {
	ForkSession(ctx context.Context, cmd ForkSessionCmd) (ForkSessionResult, error)
}

// NativeForkRequest describes the cut point for harness-native session branching.
type NativeForkRequest struct {
	SourceNativeSessionID string
	SourceWorkspaceDir    string
	TargetWorkspaceDir    string
	Projects              []ProjectRef

	// IsTip is true when the fork includes all completed conversation history up to the tip.
	IsTip bool
	// CanNativeTurnFork is true when the cut point aligns cleanly with a completed turn boundary.
	CanNativeTurnFork bool
	// DropTurnsFromEnd is the number of completed turns after the cut point (0 when IsTip).
	DropTurnsFromEnd int

	// Pi-specific message indices on the active root stream (negative when unused).
	PiCutBeforeUserIndex int
	PiCutBeforeUserText  string
	PiCutAfterAsstIndex  int
	PiCutAfterAsstText   string
}

// NativeForkResult returns the new harness-native session/thread identifier.
type NativeForkResult struct {
	NativeSessionID string
}

// NativeForker is an optional HarnessDriver port for cloning a native CLI session at a cut point.
type NativeForker interface {
	ForkNativeSession(ctx context.Context, req NativeForkRequest) (NativeForkResult, error)
}
