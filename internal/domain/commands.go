package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

type CreateSessionCmd struct {
	CommandID      string
	BodyHash       string
	SessionID      string
	Title          string
	Harness        string
	WorkspaceDir   string
	ModelID        string
	ThinkingLevel  string
	PermissionMode string
	ProjectPaths   []string
	Projects       []ProjectRef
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

type PatchSessionCmd struct {
	SessionID      string
	Title          *string
	ModelID        *string
	ThinkingLevel  *string
	PermissionMode *string
	Archived       *bool
	GuardedArchive *GuardedArchiveCmd `json:"GuardedArchive,omitempty"`
}

// Validate enforces structural invariants for PatchSessionCmd across HTTP, peer, engine, and store.
func (cmd PatchSessionCmd) Validate() error {
	if cmd.SessionID == "" {
		return fmt.Errorf("%w: sessionId is required", ErrBadRequest)
	}
	if cmd.GuardedArchive == nil {
		return nil
	}
	if cmd.Archived != nil ||
		cmd.Title != nil ||
		cmd.ModelID != nil ||
		cmd.ThinkingLevel != nil ||
		cmd.PermissionMode != nil {
		return fmt.Errorf("%w: guardedArchive cannot be combined with archived or metadata fields", ErrBadRequest)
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

type DeleteResult struct {
	SessionID string
	Deleted   bool
	Seq       int64
}

type BeginDirectInputReq struct {
	CommandID   string
	BodyHash    string
	SessionID   string
	StreamID    string
	TurnID      string
	AttemptID   string
	Mode        InputMode
	Text        string
	Attachments []AttachmentRef
}

type DirectInputLease struct {
	Replayed bool
	Receipt  CommandReceipt
	Attempt  DeliveryAttempt
	Event    *StreamEvent
}

type EnqueueCmd struct {
	CommandID   string
	BodyHash    string
	SessionID   string
	MessageID   string
	Text        string
	Attachments []AttachmentRef
}

type QueuedDispatchLease struct {
	Message      QueuedMessage
	AttemptID    string
	TurnID       string
	Event        StreamEvent
	MessageEvent *StreamEvent
}

// RuntimeFinalization contains changes owned by a single retiring driver generation.
type RuntimeFinalization struct {
	SessionID       string
	DialogIDs       []string
	ChildStreamIDs  []string // Running subagents observed in ConfirmedLaunch.
	Terminal        *NewStreamEvent
	Status          SessionStatus
	ConfirmedLaunch int64 // Zero leaves the lease available for a later exit confirmation.
}

type BeginDialogAnswerReq struct {
	CommandID  string
	BodyHash   string
	SessionID  string
	RequestID  string
	AttemptID  string
	AnswerJSON json.RawMessage
}

type DialogAnswerLease struct {
	Replayed bool
	Receipt  CommandReceipt
	Dialog   Dialog
	Attempt  DeliveryAttempt
	Event    *StreamEvent
}

type SubmitInputCmd struct {
	CommandID   string
	BodyHash    string
	SessionID   string
	Mode        InputMode
	Text        string
	Attachments []AttachmentRef
}

const inputRequestHashPrefix = "input-v2:"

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
	return !strings.HasPrefix(hash, inputRequestHashPrefix)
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
	raw, err := json.Marshal(struct {
		Mode        InputMode
		Text        string
		Attachments []AttachmentRef
	}{
		Mode: cmd.Mode, Text: cmd.Text, Attachments: attachments,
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
	CommandID  string
	BodyHash   string
	SessionID  string
	RequestID  string
	AnswerJSON json.RawMessage
}

type RespondDialogResult struct {
	CommandID         string
	RequestID         string
	Replayed          bool
	State             DialogState
	DeliveryAttemptID string
	DeliveryState     DeliveryState
}
