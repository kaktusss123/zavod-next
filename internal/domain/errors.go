package domain

import "errors"

var (
	// ErrBadRequest indicates invalid client input or schema validation failure.
	ErrBadRequest = errors.New("bad request")

	// ErrUnauthorized indicates missing, invalid, or revoked credentials.
	ErrUnauthorized = errors.New("unauthorized")

	// ErrForbidden indicates an access attempt outside authorized session boundaries.
	ErrForbidden = errors.New("forbidden")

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
