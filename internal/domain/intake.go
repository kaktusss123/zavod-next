package domain

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
)

type IntakeAddress struct {
	NodeID    string `json:"nodeId"`
	NodeEpoch string `json:"nodeEpoch"`
	CommandID string `json:"commandId"`
}

type IntakeOperation string

const (
	IntakeCreate        IntakeOperation = "create_session"
	IntakePatch         IntakeOperation = "patch_session"
	IntakeDelete        IntakeOperation = "delete_session"
	IntakeInput         IntakeOperation = "submit_input"
	IntakeSteer         IntakeOperation = "steer_session"
	IntakeEditQueue     IntakeOperation = "edit_queued_message"
	IntakeDeleteQueue   IntakeOperation = "delete_queued_message"
	IntakeResumeQueue   IntakeOperation = "resume_queue"
	IntakeStop          IntakeOperation = "stop_session"
	IntakeRestart       IntakeOperation = "restart_session"
	IntakeRespond       IntakeOperation = "respond_dialog"
	IntakeAttachProject IntakeOperation = "attach_project"
	IntakeDetachProject IntakeOperation = "detach_project"
	IntakeUpload        IntakeOperation = "upload_attachment"
)

type IntakeSubmission struct {
	Address IntakeAddress   `json:"address"`
	Request json.RawMessage `json:"request"`
}

type IntakeUploadRequest struct {
	Address      IntakeAddress `json:"address"`
	SessionID    string        `json:"sessionId"`
	AttachmentID string        `json:"attachmentId"`
	Filename     string        `json:"filename"`
	MIMEType     string        `json:"mimeType"`
}

type IntakeState string

const (
	IntakeAccepted  IntakeState = "accepted"
	IntakeApplied   IntakeState = "applied"
	IntakeFailed    IntakeState = "failed"
	IntakeUncertain IntakeState = "uncertain"
)

type IntakeResult struct {
	SessionID     string
	ResultID      string
	AttemptID     string
	State         IntakeState
	DeliveryState DeliveryState
	Seq           int64
	TargetDeleted bool
	Reason        string
}

type IntakeReceipt struct {
	Address   IntakeAddress
	Operation IntakeOperation
	IntakeResult
	Replayed bool
}

type IntakeIdentity struct {
	Address     IntakeAddress
	Operation   IntakeOperation
	Fingerprint string
}

type IntakeStore interface {
	GetIntakeReceipt(context.Context, IntakeAddress) (IntakeReceipt, string, error)
	DeleteSessionCommand(context.Context, string, *IntakeIdentity) (DeleteResult, error)
}

type IntakeService interface {
	AcceptCommand(context.Context, IntakeSubmission) (IntakeReceipt, error)
	GetCommandReceipt(context.Context, IntakeAddress) (IntakeReceipt, error)
	AcceptCommandUpload(context.Context, IntakeUploadRequest, io.Reader) (IntakeReceipt, error)
}

func IntakeConflict() error {
	return fmt.Errorf("%w: command key is already occupied", ErrConflict)
}
