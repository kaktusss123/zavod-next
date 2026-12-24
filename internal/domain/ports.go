package domain

import (
	"context"
	"io"
	"time"
)

// Store is the persistence port implemented by internal/store (SQLite WAL).
type Store interface {
	NodeMeta(ctx context.Context) (NodeMeta, error)
	CountActiveSessions(ctx context.Context) (int, error)

	// Sessions, snapshots, and runtime transitions
	CreateSession(ctx context.Context, cmd CreateSessionCmd) (CreateSessionResult, error)
	LookupCreateReplay(ctx context.Context, commandID, bodyHash string) (*CreateSessionResult, error)
	LookupCreateReceipt(ctx context.Context, commandID string) (string, error)
	GetSession(ctx context.Context, sessionID string) (Session, error)
	GetShellSession(ctx context.Context, nodeID, sessionID string) (SessionSummary, error)
	ListShellSnapshot(ctx context.Context) (ShellSnapshot, error) // 1 read-tx: items + maxSeq + nodeEpoch
	PatchSession(ctx context.Context, cmd PatchSessionCmd) (Session, StreamEvent, error)
	UpdateSessionRuntime(ctx context.Context, sessionID string, status SessionStatus, nativeSessionID *string) (Session, StreamEvent, error)
	RecordOpenedNativeSession(ctx context.Context, sessionID string, status SessionStatus, nativeSessionID string) (Session, StreamEvent, error)
	DeleteSession(ctx context.Context, sessionID string) (DeleteResult, error) // 1 tx, ON DELETE CASCADE

	// launchAttemptId + runtime_leases (guards Resume vs Stop/Delete and crashes between spawn & native open)
	ReserveLaunch(ctx context.Context, sessionID string) (LaunchReservation, error)
	RecordRuntimeLease(ctx context.Context, res LaunchReservation, lease RuntimeLease) (stillValid bool, err error)
	RevokeLaunch(ctx context.Context, sessionID string, dialogIDs []string, pauseQueue bool) ([]StreamEvent, error)
	FinalizeRuntime(ctx context.Context, req RuntimeFinalization) ([]StreamEvent, error)
	// CompleteRootTurn atomically persists an optional queue pause, a terminal root turn event
	// (including its result projection), and the resulting session status update in one transaction.
	CompleteRootTurn(ctx context.Context, sessionID string, event NewStreamEvent, nextStatus SessionStatus, pauseQueue bool) (Session, []StreamEvent, error)
	ClearRuntimeLease(ctx context.Context, sessionID string, launchID int64) error
	ListStaleLeases(ctx context.Context) ([]RuntimeLease, error)

	// Two-phase delivery and idempotency receipts
	LookupInputReplay(ctx context.Context, cmd SubmitInputCmd, bodyHash string) (*SubmitInputResult, error)
	LookupInputReceipt(ctx context.Context, sessionID, commandID string) (InputReceipt, error)
	BeginDirectInput(ctx context.Context, req BeginDirectInputReq) (DirectInputLease, error) // 1 tx: receipt lookup/insert + attempt(dispatching) + event
	// FinishDelivery updates delivery state and returns all committed events in seq order.
	FinishDelivery(ctx context.Context, attemptID string, state DeliveryState, errCode string) ([]StreamEvent, error)
	MarkInflightUncertain(ctx context.Context) (int64, error)
	// CanReplaceMissingNativeSession requires affirmative evidence of empty delivery history.
	CanReplaceMissingNativeSession(ctx context.Context, sessionID, preWriteAttemptID string) (bool, error)

	// Input queue (atomic versioned claim + pause check in 1 tx)
	EnqueueMessage(ctx context.Context, cmd EnqueueCmd) (QueuedMessage, *CommandReceipt, *StreamEvent, error)
	GetQueuedMessage(ctx context.Context, sessionID, msgID string) (QueuedMessage, error)
	UpdateQueuedMessage(ctx context.Context, sessionID, msgID, text string) (QueuedMessage, StreamEvent, error)
	UpdateQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64, text string) (QueuedMessage, StreamEvent, error)
	DeleteQueuedMessage(ctx context.Context, sessionID, msgID string) (StreamEvent, error)
	DeleteQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64) (StreamEvent, error)
	SetQueuePaused(ctx context.Context, sessionID string, paused bool) (StreamEvent, error)
	ResumeQueueGuarded(ctx context.Context, cmd ResumeQueueGuardedCmd) (StreamEvent, error)
	ClaimNextQueuedForDispatch(ctx context.Context, sessionID string) (*QueuedDispatchLease, error) // 1 tx: check !paused + lock(id,version,text) + attempt(dispatching)

	// Dialogs (1 tx: replay receipt OR insert receipt + attempt + pending -> answering)
	OpenDialog(ctx context.Context, d Dialog) (StreamEvent, error)
	BeginDialogAnswer(ctx context.Context, req BeginDialogAnswerReq) (DialogAnswerLease, error)
	FinishDialogAnswer(ctx context.Context, lease DialogAnswerLease, state DialogState, errCode string) (StreamEvent, error)
	// CancelDialog resolves a pending dialog and returns a zero event if its state already changed.
	CancelDialog(ctx context.Context, requestID string) (StreamEvent, error)

	// Streams and events (X-Ray tree: root + subagents)
	// UpsertStream returns the committed lifecycle event when a subagent stream changes.
	UpsertStream(ctx context.Context, s Stream) (*StreamEvent, error)
	// AppendEvents commits native subagent turns and their stream transitions together.
	AppendEvents(ctx context.Context, sessionID string, events []NewStreamEvent) ([]StreamEvent, error)
	ReadSessionSnapshot(ctx context.Context, sessionID string) (SessionSnapshot, error) // 1 read-tx: session+streams+events+queue+dialogs+projects+seq
	ReadEventsAfter(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]StreamEvent, bool, error)

	// Projects (sole trust boundary; every mutation appends a StreamEvent and advances seq)
	AttachProject(ctx context.Context, sessionID string, p ProjectRef, preparingLaunch bool) (ProjectRef, StreamEvent, error)
	DetachProject(ctx context.Context, sessionID, projectName string, preparingLaunch bool) (StreamEvent, error)
	ListProjects(ctx context.Context, sessionID string) ([]ProjectRef, error)
	ListProjectPaths(ctx context.Context) ([]string, error)
}

// AuthPeerStore is the persistence port for peer pairing and operator auth sessions.
type AuthPeerStore interface {
	CreatePeerInvite(ctx context.Context, name, tokenHash string, expiresAt time.Time) (PeerInvite, error)
	VerifyPeerInvite(ctx context.Context, tokenHash string) error
	ConsumePeerInvite(ctx context.Context, tokenHash string, peer Peer) (Peer, error) // 1 tx
	VerifyPeerCredential(ctx context.Context, credentialHash string) (*Peer, error)
	TouchPeer(ctx context.Context, peerID string, at time.Time) error
	ListPeers(ctx context.Context) ([]Peer, error)
	RevokePeer(ctx context.Context, peerID string) error

	CreateAuthSession(ctx context.Context, label, tokenHash string) (AuthSession, error)
	CreateAuthLink(ctx context.Context, label, pendingHash string, ttl time.Duration) (AuthSession, error)
	RedeemAuthLink(ctx context.Context, sessionID, pendingHash, newTokenHash string) (*AuthSession, error)
	TouchAuthSession(ctx context.Context, tokenHash string, at time.Time) (*AuthSession, error)
	ListAuthSessions(ctx context.Context) ([]AuthSession, error)
	AuthSessionActive(ctx context.Context, sessionID string) (bool, error)
	RevokeAuthSession(ctx context.Context, sessionID string) error
}

// ShellSubscription streams shell snapshots and deltas for the local node.
type ShellSubscription interface {
	Snapshot() ShellSnapshot
	Events() <-chan ShellDelta
	// NeedsResync reports whether a closed event stream should be replaced after losing updates.
	NeedsResync() bool
	Close()
}

// SessionSubscription streams events or resync signals for a single session.
type SessionSubscription interface {
	Initial() SessionSyncInit
	Events() <-chan StreamEvent
	Resync() <-chan ResyncReason
	// Err reports a terminal subscription failure, if any.
	Err() error
	Close()
}

// SessionDeliveryGuard exposes a channel closed synchronously when queued or
// in-memory projection data for a subscription must no longer start
// transmission. Control frames such as resync_required remain independent.
type SessionDeliveryGuard interface {
	Invalidated() <-chan struct{}
}

// CapabilitiesSubscription streams live []Capabilities snapshots when local
// harness capabilities change.
type CapabilitiesSubscription interface {
	Events() <-chan []Capabilities
	Close()
}

// NodeCapabilitiesService is an optional EngineService port for explicit
// capability refresh and live capability change subscriptions.
type NodeCapabilitiesService interface {
	RefreshNodeInfo(ctx context.Context) (NodeInfo, error)
	SubscribeCapabilities(ctx context.Context) (CapabilitiesSubscription, error)
}

// TitleStateSubscription streams ephemeral title-generation start/stop transitions.
type TitleStateSubscription interface {
	Events() <-chan SessionTitleState
	Close()
}

// SessionTitleStateService is an optional EngineService port for subscribing
// to live session title generation state changes.
type SessionTitleStateService interface {
	SubscribeTitleState(ctx context.Context) (TitleStateSubscription, error)
}

// EngineService is the primary application port implemented by internal/engine and called by internal/transport.
type EngineService interface {
	NodeInfo(ctx context.Context) (NodeInfo, error)
	NodeActivity(ctx context.Context) (NodeActivity, error)
	ListProjectPaths(ctx context.Context) ([]string, error)
	CreateSession(ctx context.Context, cmd CreateSessionCmd) (CreateSessionResult, error)
	LookupCreateReceipt(ctx context.Context, commandID string) (string, error)
	PatchSession(ctx context.Context, cmd PatchSessionCmd) (Session, error)
	DeleteSession(ctx context.Context, sessionID string) error
	SubmitInput(ctx context.Context, cmd SubmitInputCmd) (SubmitInputResult, error)
	SteerSession(ctx context.Context, cmd SteerSessionCmd) (SubmitInputResult, error)
	LookupInputReceipt(ctx context.Context, sessionID, commandID string) (InputReceipt, error)
	UpdateQueuedMessage(ctx context.Context, sessionID, msgID, text string) (QueuedMessage, error)
	UpdateQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64, text string) (QueuedMessage, error)
	DeleteQueuedMessage(ctx context.Context, sessionID, msgID string) error
	DeleteQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64) error
	ResumeQueue(ctx context.Context, sessionID string) error
	ResumeQueueGuarded(ctx context.Context, cmd ResumeQueueGuardedCmd) error
	StopSession(ctx context.Context, sessionID string) error
	RestartSession(ctx context.Context, sessionID string) error
	RespondDialog(ctx context.Context, cmd RespondDialogCmd) (RespondDialogResult, error)
	AttachProject(ctx context.Context, sessionID, rawPath string) (ProjectRef, error)
	DetachProject(ctx context.Context, sessionID, projectName string) error
	InspectWorkspace(ctx context.Context, sessionID string) (WorkspaceView, error)
	LocalDiff(ctx context.Context, sessionID string, opts DiffOpts) (WorkspaceDiff, error)
	ReadFile(ctx context.Context, sessionID, reqPath string) (FileContent, error)
	SaveUpload(ctx context.Context, sessionID, filename, mimeType string, content io.Reader) (AttachmentRef, error)
	PutUpload(ctx context.Context, sessionID, attachmentID, filename, mimeType string, content io.Reader) (AttachmentRef, error)
	GetUpload(ctx context.Context, sessionID, attachmentID string) (AttachmentRef, error)

	SubscribeShell(ctx context.Context) (ShellSubscription, error)
	SubscribeSession(ctx context.Context, sessionID string, afterEpoch string, afterSeq int64) (SessionSubscription, error)
}

// UploadContentService optionally serves verified raw upload bytes for attachment preview.
type UploadContentService interface {
	ReadUploadContent(ctx context.Context, sessionID, attachmentID string) (AttachmentRef, []byte, error)
}

// FileStream carries metadata and a streaming reader for an authorized file or upload.
// Callers must close Reader once finished.
type FileStream struct {
	Name      string
	Path      string
	MimeType  string
	SizeBytes int64
	Reader    io.ReadCloser
}

// FileContentService optionally opens an authorized file (working tree, host path,
// or validated Git revision) for streaming download or isolated preview without a fixed byte cap.
type FileContentService interface {
	OpenFileContent(ctx context.Context, sessionID, reqPath, ref string) (FileStream, error)
}

// UploadStreamService optionally opens a verified session attachment for streaming reads.
type UploadStreamService interface {
	OpenUploadContent(ctx context.Context, sessionID, attachmentID string) (AttachmentRef, io.ReadCloser, error)
}

// GitRefFileService optionally reads an authorized git project file at a validated Git revision.
type GitRefFileService interface {
	ReadFileAtRef(ctx context.Context, sessionID, reqPath, ref string) (FileContent, error)
}

// RelativeFileResolverService optionally resolves a session-relative file path
// against existing regular files across attached projects and the session workspace directory.
type RelativeFileResolverService interface {
	ResolveSessionFile(ctx context.Context, sessionID, reqPath string) (ResolveSessionFileResult, error)
}

// DeliveryGuard protects CLI stdin writes against races with Stop or Delete.
type DeliveryGuard struct {
	LaunchAttemptID   int64
	DeliveryAttemptID string
	// BeforeWrite is an optional preliminary check under the driver's stdin write lock.
	BeforeWrite func() error
	// WithWriteAttempt validates authorization and, on success, invokes write once
	// synchronously while that authorization is held. write must make exactly one
	// nonblocking write attempt. Waiting for the pipe belongs outside this callback.
	WithWriteAttempt func(write func()) error
	// OnWriteStart runs under the same authorization when the first bytes
	// are accepted by stdin. An attempt that writes no bytes does not start the frame.
	OnWriteStart func()
	// OnWriteComplete runs under the same authorization when the final bytes
	// of the frame are accepted by stdin.
	OnWriteComplete func()
}

// DriverEventSink receives canonical runtime events emitted by a DriverSession.
type DriverEventSink interface {
	OnEvent(ctx context.Context, event NewStreamEvent) error
	OnStreamUpsert(ctx context.Context, stream Stream) error
	OnDialogOpen(ctx context.Context, dialog Dialog) error
	OnDialogCancel(ctx context.Context, requestID string) error
	OnProcessExit(ctx context.Context, launchAttemptID int64, err error)
}

// DriverSession represents a running CLI harness process.
type DriverSession interface {
	PID() int
	PGID() int
	NativeSessionID() string
	SendInput(ctx context.Context, input TurnInput, guard DeliveryGuard) DeliveryOutcome
	Steer(ctx context.Context, input TurnInput, guard DeliveryGuard) DeliveryOutcome
	RespondDialog(ctx context.Context, requestID string, answer []byte, guard DeliveryGuard) DeliveryOutcome
	StopTurn(ctx context.Context) error // must never block on SendInput
	Close(ctx context.Context) error    // Idempotent. Release this session without stopping other owners.
}

// LivePermissionModeSession is optionally implemented by DriverSessions that
// can switch permission mode on a running process without restarting it.
type LivePermissionModeSession interface {
	SetPermissionMode(ctx context.Context, mode string) error
}

// LiveCapabilitiesDriver is optionally implemented by HarnessDrivers that
// support explicit cache-bypassing refresh, live capability change observers,
// and clean background timer/goroutine shutdown.
type LiveCapabilitiesDriver interface {
	RefreshCapabilities(ctx context.Context) (Capabilities, error)
	SetCapabilitiesObserver(fn func())
	Close()
}

// HarnessDriver is the deep harness adapter port implemented by internal/driver.
type HarnessDriver interface {
	Name() string
	Capabilities(ctx context.Context) (Capabilities, error)
	// Start calls onSpawned after starting or joining a process and before
	// opening the native session. If registration fails, release this launch
	// and return the error. A shared process must survive for other sessions.
	Start(ctx context.Context, spec LaunchSpec, onSpawned func(RuntimeLease) error, sink DriverEventSink) (DriverSession, error)
}

// WorkspaceInspector is the trusted filesystem and local git diff port implemented by internal/workspace.
type WorkspaceInspector interface {
	EnsureSessionDir(sessionID string) (string, error)
	SyncAgentManifest(sessionDir string, projects []ProjectRef, task *SessionTask) error // strictly ONE-WAY
	CanonicalizeProject(rawPath string) (ProjectRef, error)
	InspectWorkspace(ctx context.Context, projects []ProjectRef) (WorkspaceView, error)
	LocalDiff(ctx context.Context, projects []ProjectRef, opts DiffOpts) (WorkspaceDiff, error)
	ReadAuthorizedFile(ctx context.Context, sessionDir string, projects []ProjectRef, reqPath string) (FileContent, error) // reads local files within OS permissions while blocking protected secret storage
	SaveUpload(ctx context.Context, sessionDir, filename, mimeType string, content io.Reader) (AttachmentRef, error)
	PutUpload(ctx context.Context, sessionDir, attachmentID, filename, mimeType string, content io.Reader) (AttachmentRef, error)
	GetUpload(ctx context.Context, sessionDir, attachmentID string) (AttachmentRef, error)
	// ResolveUpload verifies upload metadata and file identity. It calls
	// prepare with the authoritative reference before reading bytes. A nil
	// prepare or a true result returns a caller-owned copy of the verified bytes.
	// Missing or invalid records return ErrForbidden. I/O failures retain their cause.
	ResolveUpload(ctx context.Context, sessionDir, attachmentID string, prepare func(AttachmentRef) (bool, error)) (AttachmentRef, []byte, error)
}
