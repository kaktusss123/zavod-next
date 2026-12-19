package domain

import (
	"errors"
	"fmt"
)

var (
	// ErrBadRequest indicates invalid client input or schema validation failure.
	ErrBadRequest = errors.New("bad request")

	// ErrUnauthorized indicates missing, invalid, or revoked credentials.
	ErrUnauthorized = errors.New("unauthorized")

	// ErrForbidden indicates an access attempt outside authorized session boundaries.
	ErrForbidden = errors.New("forbidden")

	ErrAnalysisInstallation   = fmt.Errorf("%w: Pi installation not configured for analysis", ErrForbidden)
	ErrAnalysisPathMismatch   = fmt.Errorf("%w: Pi executable paths differ", ErrAnalysisInstallation)
	ErrAnalysisLaunchOverride = fmt.Errorf("%w: Pi launch settings overridden", ErrAnalysisInstallation)

	// The configured runtime is valid, but differs from the approved target.
	ErrAnalysisTargetChanged = fmt.Errorf("%w: analysis target changed", ErrForbidden)

	// ErrNotFound indicates that the requested entity does not exist.
	ErrNotFound = errors.New("not found")

	// ErrConflict indicates an idempotency body_hash mismatch or invalid state transition.
	ErrConflict = errors.New("conflict")

	// ErrPayloadTooLarge indicates an upload or frame exceeding configured size bounds.
	ErrPayloadTooLarge = errors.New("payload too large")

	// ErrNodeOffline indicates the hub rejected an operation BEFORE forwarding it into a peer tunnel.
	ErrNodeOffline = errors.New("node offline")

	// ErrPeerUncertain indicates the hub forwarded an operation into a peer tunnel,
	// but the tunnel dropped before a response arrived.
	ErrPeerUncertain = errors.New("peer outcome uncertain")

	// ErrLaunchSuperseded indicates a Stop or Delete revoked the launch attempt
	// before the spawned CLI process finished attaching.
	ErrLaunchSuperseded = errors.New("launch superseded")

	// ErrNativeSessionNotFound identifies a missing persisted session in the CLI.
	ErrNativeSessionNotFound = errors.New("native session not found")

	// ErrQueuePaused indicates the session input queue is currently paused.
	ErrQueuePaused = errors.New("queue paused")

	// ErrUnsupportedCapability indicates the selected harness does not support the requested operation.
	ErrUnsupportedCapability = errors.New("unsupported capability")

	// ErrCloseFailed indicates terminating a spawned CLI process did not confirm exit;
	// its runtime lease must be preserved and new launches blocked until exit is confirmed.
	ErrCloseFailed = errors.New("driver close failed")
)

// DriverTurnExitError carries a turn failure reported before the driver exited
// without a completion notification. TurnID is the canonical turn ID.
type DriverTurnExitError struct {
	TurnID       string
	ErrorCode    string
	ErrorMessage string
	Cause        error
}

func (e *DriverTurnExitError) Error() string {
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return "driver exited after reporting a turn failure"
}

func (e *DriverTurnExitError) Unwrap() error { return e.Cause }

// ConflictReason refines ErrConflict when callers can safely distinguish
// specific conflict causes without inspecting free-form error messages.
type ConflictReason string

const (
	// ConflictReasonSessionBusy indicates direct input was reliably rejected
	// before recording an intake receipt because the session is currently busy.
	ConflictReasonSessionBusy ConflictReason = "session_busy"

	// ConflictReasonIdempotencyKeyConflict indicates the Idempotency-Key was
	// already accepted for a different request payload or mode.
	ConflictReasonIdempotencyKeyConflict ConflictReason = "idempotency_key_conflict"

	// ConflictReasonRestartRequired indicates the live session process must be
	// restarted before accepting new input or resuming the queue.
	ConflictReasonRestartRequired ConflictReason = "restart_required"

	// ConflictReasonWorktreeBranchBusy indicates the requested session worktree
	// branch is already checked out in another worktree or concurrently claimed.
	ConflictReasonWorktreeBranchBusy ConflictReason = "worktree_branch_busy"

	ConflictReasonScheduleLimit ConflictReason = "schedule_limit"
	ConflictReasonPlaybookLimit ConflictReason = "playbook_limit"
)

// ConflictError wraps ErrConflict with an optional structured ConflictReason.
type ConflictError struct {
	Reason  ConflictReason
	Message string
}

func (e *ConflictError) Error() string {
	if e.Message == "" {
		return ErrConflict.Error()
	}
	return ErrConflict.Error() + ": " + e.Message
}

func (e *ConflictError) Unwrap() error { return ErrConflict }

// ConflictReasonOf extracts a structured ConflictReason from err if present.
func ConflictReasonOf(err error) ConflictReason {
	var ce *ConflictError
	if errors.As(err, &ce) {
		return ce.Reason
	}
	return ""
}

// ParseConflictReason validates a wire-encoded conflict reason string.
func ParseConflictReason(raw string) (ConflictReason, bool) {
	switch ConflictReason(raw) {
	case ConflictReasonSessionBusy:
		return ConflictReasonSessionBusy, true
	case ConflictReasonIdempotencyKeyConflict:
		return ConflictReasonIdempotencyKeyConflict, true
	case ConflictReasonRestartRequired:
		return ConflictReasonRestartRequired, true
	case ConflictReasonWorktreeBranchBusy:
		return ConflictReasonWorktreeBranchBusy, true
	case ConflictReasonScheduleLimit, ConflictReasonPlaybookLimit:
		return ConflictReason(raw), true
	default:
		return "", false
	}
}
