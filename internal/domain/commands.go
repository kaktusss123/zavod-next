package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type CreateSessionCmd struct {
	Intake          *IntakeIdentity `json:"-"`
	CommandID       string
	BodyHash        string
	SessionID       string
	Title           string
	TitleManual     bool        `json:",omitempty"`
	Kind            SessionKind `json:",omitempty"`
	ParentNodeID    string      `json:",omitempty"`
	ParentSessionID string      `json:",omitempty"`
	SubagentDepth   int         `json:",omitempty"`
	Harness         string
	WorkspaceDir    string
	ModelID         string
	ThinkingLevel   string
	ServiceTier     string `json:",omitempty"`
	PermissionMode  string
	ProjectPaths    []string
	WorktreeBranch  string
	SessionGitOptions
	Task     *SessionTask `json:"Task,omitempty"`
	Projects []ProjectRef
}

type CreateSessionResult struct {
	CommandID string
	Created   bool
	Session   Session
	Event     *StreamEvent
}

type GuardedArchiveAction string

const (
	GuardedArchiveActionHide    GuardedArchiveAction = "hide"
	GuardedArchiveActionRestore GuardedArchiveAction = "restore"
)

type GuardedArchiveCmd struct {
	Action           GuardedArchiveAction `json:"action"`
	ExpectedRevision int64                `json:"expectedRevision"`
	Confirm          bool                 `json:"confirm,omitempty"`
}

type SessionSnoozeMode string

const (
	SessionSnoozeModeAck     SessionSnoozeMode = "ack"
	SessionSnoozeModeNone    SessionSnoozeMode = "none"
	SessionSnoozeModeTimed   SessionSnoozeMode = "timed"
	SessionSnoozeModeForever SessionSnoozeMode = "forever"
)

const MaxSessionSnoozeDuration = 10 * 365 * 24 * time.Hour

type SessionSnoozePatch struct {
	Mode  SessionSnoozeMode `json:"mode"`
	Until *time.Time        `json:"until,omitempty"`
}

type PatchSessionCmd struct {
	Intake         *IntakeIdentity `json:"-"`
	SessionID      string
	Title          *string
	ModelID        *string
	ThinkingLevel  *string
	ServiceTier    *string `json:",omitempty"`
	PermissionMode *string
	Snooze         *SessionSnoozePatch `json:"Snooze,omitempty"`
	TaskPatch      *SessionTaskPatch   `json:"TaskPatch,omitempty"`
	Archived       *bool
	GuardedArchive *GuardedArchiveCmd `json:"GuardedArchive,omitempty"`
}

// Validate enforces structural invariants for PatchSessionCmd across HTTP, peer, engine, and store.
func (cmd PatchSessionCmd) Validate() error {
	if cmd.SessionID == "" {
		return fmt.Errorf("%w: sessionId is required", ErrBadRequest)
	}
	if cmd.Snooze != nil {
		switch cmd.Snooze.Mode {
		case SessionSnoozeModeNone, SessionSnoozeModeForever:
			if cmd.Snooze.Until != nil {
				return fmt.Errorf("%w: snooze.until is only valid for mode timed or ack", ErrBadRequest)
			}
		case SessionSnoozeModeTimed, SessionSnoozeModeAck:
			if cmd.Snooze.Until == nil || cmd.Snooze.Until.IsZero() {
				return fmt.Errorf("%w: snooze.until is required for mode timed or ack", ErrBadRequest)
			}
			if cmd.Snooze.Until.Year() > 9999 {
				return fmt.Errorf("%w: snooze.until is out of range", ErrBadRequest)
			}
		default:
			return fmt.Errorf("%w: unsupported snooze.mode %q", ErrBadRequest, cmd.Snooze.Mode)
		}
	}
	if cmd.TaskPatch != nil && cmd.TaskPatch.Task != nil {
		if _, err := NormalizeSessionTask(cmd.TaskPatch.Task); err != nil {
			return err
		}
	}
	if cmd.GuardedArchive == nil {
		return nil
	}
	if cmd.Archived != nil ||
		cmd.Snooze != nil ||
		cmd.TaskPatch != nil ||
		cmd.Title != nil ||
		cmd.ModelID != nil ||
		cmd.ThinkingLevel != nil ||
		cmd.ServiceTier != nil ||
		cmd.PermissionMode != nil {
		return fmt.Errorf("%w: guardedArchive cannot be combined with archived, snooze, task, or metadata fields", ErrBadRequest)
	}
	switch cmd.GuardedArchive.Action {
	case GuardedArchiveActionHide, GuardedArchiveActionRestore:
	default:
		return fmt.Errorf("%w: unsupported guardedArchive.action %q", ErrBadRequest, cmd.GuardedArchive.Action)
	}
	if cmd.GuardedArchive.ExpectedRevision < 1 {
		return fmt.Errorf("%w: guardedArchive.expectedRevision must be >= 1", ErrBadRequest)
	}
	if cmd.GuardedArchive.Action == GuardedArchiveActionRestore && cmd.GuardedArchive.Confirm {
		return fmt.Errorf("%w: guardedArchive.confirm is only valid for action hide", ErrBadRequest)
	}
	return nil
}

// IsArchiveHide reports whether the patch attempts to hide (archive) the session.
func (cmd PatchSessionCmd) IsArchiveHide() bool {
	return (cmd.Archived != nil && *cmd.Archived) ||
		(cmd.GuardedArchive != nil && cmd.GuardedArchive.Action == GuardedArchiveActionHide)
}

// MutatesArchive reports whether the patch carries any archive transition.
func (cmd PatchSessionCmd) MutatesArchive() bool {
	return cmd.Archived != nil || cmd.GuardedArchive != nil
}

// IsSnoozeAckOnly reports whether the patch only acknowledges an expired
// snooze reminder without modifying any other session field.
func (cmd PatchSessionCmd) IsSnoozeAckOnly() bool {
	return cmd.Snooze != nil &&
		cmd.Snooze.Mode == SessionSnoozeModeAck &&
		cmd.Title == nil &&
		cmd.ModelID == nil &&
		cmd.ThinkingLevel == nil &&
		cmd.ServiceTier == nil &&
		cmd.PermissionMode == nil &&
		cmd.TaskPatch == nil &&
		cmd.Archived == nil &&
		cmd.GuardedArchive == nil
}

type DeleteResult struct {
	SessionID          string
	Kind               SessionKind `json:"-"`
	Deleted            bool
	Seq                int64
	SecretStorageNames []string `json:"-"`
}

type BeginDirectInputReq struct {
	Intake        *IntakeIdentity `json:"-"`
	CommandID     string
	BodyHash      string
	SessionID     string
	StreamID      string
	TurnID        string
	AttemptID     string
	Mode          InputMode
	Text          string
	Origin        MessageOrigin
	WakeStreamID  string `json:"-"`
	WakeToken     string `json:"-"`
	Attachments   []AttachmentRef
	SecretFiles   []SecretFileRef
	QueuedMessage *SteerQueuedMessageRef
}

type DirectInputLease struct {
	Replayed             bool
	WakeAlreadyDelivered bool
	Receipt              CommandReceipt
	Attempt              DeliveryAttempt
	Event                *StreamEvent
	QueueEvent           *StreamEvent
}

type EnqueueCmd struct {
	Intake      *IntakeIdentity `json:"-"`
	CommandID   string
	BodyHash    string
	SessionID   string
	MessageID   string
	Text        string
	Attachments []AttachmentRef
	SecretFiles []SecretFileRef
}

type QueuedDispatchLease struct {
	Intake       *IntakeIdentity
	Message      QueuedMessage
	AttemptID    string
	TurnID       string
	Event        StreamEvent
	MessageEvent *StreamEvent
}

// ResumeQueueGuardedCmd conditionally unpauses a session input queue only when
// the owning node's epoch matches and no newer session or queue events exist after Seq.
type ResumeQueueGuardedCmd struct {
	Intake    *IntakeIdentity `json:"-"`
	SessionID string          `json:"sessionId"`
	NodeEpoch string          `json:"nodeEpoch"`
	Seq       int64           `json:"seq"`
}

// Validate enforces structural invariants for ResumeQueueGuardedCmd across HTTP, peer, engine, and store.
func (cmd ResumeQueueGuardedCmd) Validate() error {
	if strings.TrimSpace(cmd.SessionID) == "" {
		return fmt.Errorf("%w: sessionId is required", ErrBadRequest)
	}
	if cmd.NodeEpoch == "" || strings.TrimSpace(cmd.NodeEpoch) != cmd.NodeEpoch {
		return fmt.Errorf("%w: nodeEpoch is required", ErrBadRequest)
	}
	if cmd.Seq < 1 {
		return fmt.Errorf("%w: seq must be >= 1", ErrBadRequest)
	}
	return nil
}

// RuntimeFinalization contains changes owned by a single retiring driver generation.
type RuntimeFinalization struct {
	SessionID          string
	DialogIDs          []string
	ChildStreamIDs     []string // Running subagents observed in ConfirmedLaunch.
	Terminal           *NewStreamEvent
	Status             SessionStatus
	NotifySandboxReset bool  // Notify open clients without touching the session sort timestamp.
	ConfirmedLaunch    int64 // Zero leaves the lease available for a later exit confirmation.
}

type BeginDialogAnswerReq struct {
	Intake       *IntakeIdentity `json:"-"`
	CommandID    string
	BodyHash     string
	SessionID    string
	RequestID    string
	AttemptID    string
	AnswerJSON   json.RawMessage
	ExactNumbers bool
}

type DialogAnswerLease struct {
	Replayed bool
	Receipt  CommandReceipt
	Dialog   Dialog
	Attempt  DeliveryAttempt
	Event    *StreamEvent
}

type SubmitInputCmd struct {
	Intake        *IntakeIdentity `json:"-"`
	CommandID     string
	BodyHash      string
	SessionID     string
	Mode          InputMode
	Text          string
	Origin        MessageOrigin `json:"-"`
	Attachments   []AttachmentRef
	SecretFileIDs []string
}

const (
	inputRequestHashPrefix = "input-v2:"
	steerRequestHashPrefix = "steer-v1:"
)

// SteerQueuedMessageRef addresses an exact pending queued message version to promote into an active turn.
type SteerQueuedMessageRef struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
}

// SteerSessionCmd is a turn-guarded steer command (direct text/attachments or atomic queued-message promotion).
// It intentionally carries no client-supplied BodyHash; the owning node always derives the receipt hash itself.
type SteerSessionCmd struct {
	Intake         *IntakeIdentity        `json:"-"`
	CommandID      string                 `json:"commandId"`
	SessionID      string                 `json:"sessionId"`
	ExpectedTurnID string                 `json:"expectedTurnId"`
	Text           *string                `json:"text,omitempty"`
	Attachments    []AttachmentRef        `json:"attachments,omitempty"`
	SecretFileIDs  []string               `json:"secretFileIds,omitempty"`
	QueuedMessage  *SteerQueuedMessageRef `json:"queuedMessage,omitempty"`
}

// TextValue returns the steer text or empty string when omitted.
func (cmd SteerSessionCmd) TextValue() string {
	if cmd.Text == nil {
		return ""
	}
	return *cmd.Text
}

// HasInputContent reports whether an input carries non-whitespace text or at least one attachment.
func HasInputContent(text string, attachments []AttachmentRef) bool {
	return strings.TrimSpace(text) != "" || len(attachments) > 0
}

// HasInputContentWithSecrets reports whether an input carries text, attachments, or secret file references.
func HasInputContentWithSecrets(text string, attachments []AttachmentRef, secretFileIDs []string) bool {
	return HasInputContent(text, attachments) || len(secretFileIDs) > 0
}

// Validate enforces structural invariants for SteerSessionCmd across HTTP, peer, and engine boundaries.
func (cmd SteerSessionCmd) Validate() error {
	if strings.TrimSpace(cmd.SessionID) == "" {
		return fmt.Errorf("%w: sessionId is required", ErrBadRequest)
	}
	if strings.TrimSpace(cmd.CommandID) == "" {
		return fmt.Errorf("%w: commandId is required", ErrBadRequest)
	}
	if cmd.ExpectedTurnID == "" || strings.TrimSpace(cmd.ExpectedTurnID) != cmd.ExpectedTurnID {
		return fmt.Errorf("%w: expectedTurnId is required", ErrBadRequest)
	}
	if cmd.QueuedMessage != nil {
		if cmd.Text != nil || cmd.Attachments != nil || len(cmd.SecretFileIDs) > 0 {
			return fmt.Errorf("%w: queuedMessage cannot be combined with text, attachments, or secretFileIds", ErrBadRequest)
		}
		if cmd.QueuedMessage.ID == "" || strings.TrimSpace(cmd.QueuedMessage.ID) != cmd.QueuedMessage.ID {
			return fmt.Errorf("%w: queuedMessage.id is required", ErrBadRequest)
		}
		if cmd.QueuedMessage.Version < 1 {
			return fmt.Errorf("%w: queuedMessage.version must be >= 1", ErrBadRequest)
		}
		return nil
	}
	if !HasInputContentWithSecrets(cmd.TextValue(), cmd.Attachments, cmd.SecretFileIDs) {
		return fmt.Errorf("%w: steer requires non-empty text, attachments, secretFileIds, or queuedMessage", ErrBadRequest)
	}
	return nil
}

// RequestBodyHash authoritatively identifies the original guarded steer request
// before upload resolution or queue lookup.
func (cmd SteerSessionCmd) RequestBodyHash() (string, error) {
	if cmd.QueuedMessage != nil {
		raw, err := json.Marshal(struct {
			ExpectedTurnID string
			QueuedMessage  SteerQueuedMessageRef
		}{
			ExpectedTurnID: cmd.ExpectedTurnID,
			QueuedMessage:  *cmd.QueuedMessage,
		})
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(raw)
		return steerRequestHashPrefix + hex.EncodeToString(sum[:]), nil
	}
	attachments := cmd.Attachments
	if len(attachments) == 0 {
		attachments = nil
	}
	secretFileIDs := cmd.SecretFileIDs
	if len(secretFileIDs) == 0 {
		secretFileIDs = nil
	}
	raw, err := json.Marshal(struct {
		ExpectedTurnID string
		Text           string
		Attachments    []AttachmentRef
		SecretFileIDs  []string `json:",omitempty"`
	}{
		ExpectedTurnID: cmd.ExpectedTurnID,
		Text:           cmd.TextValue(),
		Attachments:    attachments,
		SecretFileIDs:  secretFileIDs,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return steerRequestHashPrefix + hex.EncodeToString(sum[:]), nil
}

// IsInputV2BodyHash reports whether hash was produced by SubmitInputCmd.RequestBodyHash.
func IsInputV2BodyHash(hash string) bool {
	return strings.HasPrefix(hash, inputRequestHashPrefix)
}

// RequestBodyHash identifies the original request independently of upload storage.
func (cmd SubmitInputCmd) RequestBodyHash() (string, error) {
	if cmd.BodyHash != "" {
		return cmd.BodyHash, nil
	}
	attachments := cmd.Attachments
	if len(attachments) == 0 {
		attachments = nil
	}
	hash, err := cmd.hashWithAttachments(attachments)
	if err != nil {
		return "", err
	}
	return inputRequestHashPrefix + hash, nil
}

// UsesLegacyInputBodyHash reports whether a stored hash may depend on the verified
// references that older versions used when recording the receipt.
func UsesLegacyInputBodyHash(hash string) bool {
	return !strings.HasPrefix(hash, inputRequestHashPrefix) &&
		!strings.HasPrefix(hash, steerRequestHashPrefix)
}

// MatchesLegacyBodyHash compares the saved verified references with the original
// request. Older versions only took ordered attachment IDs from the client.
func (cmd SubmitInputCmd) MatchesLegacyBodyHash(hash string, saved []AttachmentRef) bool {
	if len(saved) != len(cmd.Attachments) {
		return false
	}
	for i, attachment := range saved {
		if attachment.ID != cmd.Attachments[i].ID {
			return false
		}
	}
	actual, err := cmd.hashWithAttachments(saved)
	return err == nil && hash == actual
}

func (cmd SubmitInputCmd) hashWithAttachments(attachments []AttachmentRef) (string, error) {
	secretFileIDs := cmd.SecretFileIDs
	if len(secretFileIDs) == 0 {
		secretFileIDs = nil
	}
	raw, err := json.Marshal(struct {
		Mode          InputMode
		Text          string
		Attachments   []AttachmentRef
		SecretFileIDs []string `json:",omitempty"`
	}{
		Mode: cmd.Mode, Text: cmd.Text, Attachments: attachments, SecretFileIDs: secretFileIDs,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

type SubmitInputResult struct {
	CommandID         string
	Mode              InputMode
	Accepted          bool
	Replayed          bool
	DeliveryAttemptID string
	DeliveryState     DeliveryState
	QueuedMessage     *QueuedMessage
	Seq               int64
}

type InputReceipt struct {
	SessionID         string
	DeliveryAttemptID string
	DeliveryState     DeliveryState
}

type RespondDialogCmd struct {
	Intake     *IntakeIdentity `json:"-"`
	CommandID  string
	BodyHash   string
	SessionID  string
	RequestID  string
	AnswerJSON json.RawMessage
	// ExactNumbers indicates that the client selected a value without a
	// binary64 JSON round trip. Old peers omit it.
	ExactNumbers bool `json:"ExactNumbers,omitempty"`
}

type RespondDialogResult struct {
	CommandID         string
	RequestID         string
	Replayed          bool
	State             DialogState
	DeliveryAttemptID string
	DeliveryState     DeliveryState
}
