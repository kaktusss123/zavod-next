package domain

import "encoding/json"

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

type PatchSessionCmd struct {
	SessionID      string
	Title          *string
	ModelID        *string
	ThinkingLevel  *string
	PermissionMode *string
	Archived       *bool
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
