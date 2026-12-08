package domain

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"time"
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
	IntakeInvite        IntakeOperation = "create_peer_invite"
	IntakeRevokeInvite  IntakeOperation = "revoke_peer_invite"
	IntakeConnect       IntakeOperation = "connect_peer"
	IntakeDisconnect    IntakeOperation = "disconnect_peer"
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
	AcceptedAt time.Time
	Replayed   bool
}

type IntakeIdentity struct {
	Address     IntakeAddress
	Operation   IntakeOperation
	Fingerprint string
}

// PendingIntake identifies accepted work whose outcome is not yet known.
type PendingIntake struct {
	Address       IntakeAddress
	Operation     IntakeOperation
	SessionID     string
	AttemptID     string
	ResultID      string
	WritePossible bool
	TargetCurrent bool
}

type AcceptedInput struct {
	TurnID      string
	Text        string
	Attachments []AttachmentRef
}

type IntakeStore interface {
	GetIntakeReceipt(context.Context, IntakeAddress) (IntakeReceipt, string, error)
	MarkIntakeWritePossible(context.Context, IntakeAddress) (bool, error)
	PendingIntakeWork(context.Context) ([]PendingIntake, error)
	GetAcceptedInput(context.Context, string, string) (AcceptedInput, error)
	GetUnwrittenQueuedLease(context.Context, string) (*QueuedDispatchLease, error)
	ListRunnableIntakeQueues(context.Context) ([]string, error)
	PauseRestoredIntakeQueues(context.Context) error
	BeginIntakeUpload(context.Context, IntakeIdentity, string, string) error
	CompleteStandaloneIntake(context.Context, IntakeAddress, IntakeState, string) error
	AttachProjectCommand(context.Context, string, ProjectRef, bool, *IntakeIdentity) (ProjectRef, StreamEvent, error)
	DetachProjectCommand(context.Context, string, string, bool, *IntakeIdentity) (StreamEvent, error)
	DeleteSessionCommand(context.Context, string, *IntakeIdentity) (DeleteResult, error)
	UpdateQueuedMessageCommand(context.Context, string, string, int64, string, *IntakeIdentity) (QueuedMessage, StreamEvent, error)
	DeleteQueuedMessageCommand(context.Context, string, string, int64, *IntakeIdentity) (StreamEvent, error)
	RevokeLaunchCommand(context.Context, string, []string, bool, *IntakeIdentity) ([]StreamEvent, error)
}

type IntakeService interface {
	AcceptCommand(context.Context, IntakeSubmission) (IntakeReceipt, error)
	GetCommandReceipt(context.Context, IntakeAddress) (IntakeReceipt, error)
	AcceptCommandUpload(context.Context, IntakeUploadRequest, io.Reader) (IntakeReceipt, error)
}

func IntakeConflict() error {
	return fmt.Errorf("%w: command key is already occupied", ErrConflict)
}

type IntakeUploadWorkspace interface {
	PrepareIntakeUpload(context.Context, string, IntakeUploadRequest, []byte) error
	ApplyIntakeUpload(context.Context, string, string, string) error
	DiscardIntakeUpload(string, string) error
	PruneIntakeUploadStages(context.Context, []PendingIntake) error
}

type LocalIntakeService interface {
	AcceptLocalIntake(context.Context, IntakeIdentity, func() error) (IntakeReceipt, error)
}

type PeerIntakeStore interface {
	NodeMeta(context.Context) (NodeMeta, error)
	PeerCommandFingerprint([]byte) (string, error)
	CreatePeerInviteCommand(context.Context, string, string, time.Time, *IntakeIdentity) (PeerInvite, error)
	RevokePeerInviteCommand(context.Context, string, *IntakeIdentity) error
	RevokePeerBindingCommand(context.Context, string, string, *IntakeIdentity) error
	BeginPeerIntake(context.Context, IntakeIdentity, string) error
	PendingPeerIntake(context.Context) ([]PendingIntake, error)
	MarkIntakeWritePossible(context.Context, IntakeAddress) (bool, error)
	CompleteStandaloneIntake(context.Context, IntakeAddress, IntakeState, string) error
}

// PeerBindingID is a public generation identifier derived from the stored,
// high-entropy credential digest. It is not a credential hash or a secret.
func PeerBindingID(credentialHash string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte("peer-binding\x00"+credentialHash)))
}

type PeerInviteIssue struct {
	ID        string
	Name      string
	Token     string
	ExpiresAt time.Time
}

type PeerCommandService interface {
	AcceptPeerCommand(context.Context, IntakeSubmission) (IntakeReceipt, *PeerInviteIssue, error)
}
