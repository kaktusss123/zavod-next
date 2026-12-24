package domain

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"
)

type NodeRole string

const (
	NodeRoleLocal NodeRole = "local"
	NodeRoleHub   NodeRole = "hub"
	NodeRoleNode  NodeRole = "node"
)

type NodeState string

const (
	NodeStateOnline  NodeState = "online"
	NodeStateOffline NodeState = "offline"
)

type SessionKind string

const (
	SessionKindUser     SessionKind = "user"
	SessionKindSubagent SessionKind = "subagent"
)

type SessionStatus string

const (
	SessionStatusIdle         SessionStatus = "idle"
	SessionStatusRunning      SessionStatus = "running"
	SessionStatusStopping     SessionStatus = "stopping"
	SessionStatusWaitingInput SessionStatus = "waiting_input"
	SessionStatusInterrupted  SessionStatus = "interrupted"
	SessionStatusError        SessionStatus = "error"
)

type InputMode string

const (
	InputModeSend  InputMode = "send"
	InputModeQueue InputMode = "queue"
	InputModeSteer InputMode = "steer"
)

type DeliveryState string

const (
	DeliveryStateDispatching DeliveryState = "dispatching"
	DeliveryStateDelivered   DeliveryState = "delivered"
	DeliveryStateNotSent     DeliveryState = "not_sent"
	DeliveryStateUncertain   DeliveryState = "uncertain"
)

// Valid reports whether s is a known delivery state value.
func (s DeliveryState) Valid() bool {
	switch s {
	case DeliveryStateDispatching, DeliveryStateDelivered, DeliveryStateNotSent, DeliveryStateUncertain:
		return true
	default:
		return false
	}
}

type DeliveryEvidence string

const (
	DeliveryEvidenceWritten      DeliveryEvidence = "written"
	DeliveryEvidenceAcknowledged DeliveryEvidence = "acknowledged"
	DeliveryEvidenceRegistered   DeliveryEvidence = "registered"
	DeliveryEvidenceRejected     DeliveryEvidence = "rejected"
	DeliveryEvidenceCompleted    DeliveryEvidence = "completed"
	DeliveryEvidenceFailed       DeliveryEvidence = "failed"
	DeliveryEvidenceUncertain    DeliveryEvidence = "uncertain"
	DeliveryEvidenceLeftPending  DeliveryEvidence = "left_pending"
)

// Valid reports whether e is a known delivery evidence value.
func (e DeliveryEvidence) Valid() bool {
	switch e {
	case DeliveryEvidenceWritten,
		DeliveryEvidenceAcknowledged,
		DeliveryEvidenceRegistered,
		DeliveryEvidenceRejected,
		DeliveryEvidenceCompleted,
		DeliveryEvidenceFailed,
		DeliveryEvidenceUncertain,
		DeliveryEvidenceLeftPending:
		return true
	default:
		return false
	}
}

const (
	DeliveryErrorAttachmentVerificationFailed = "attachment_verification_failed"
	DeliveryErrorPayloadTooLarge              = "payload_too_large"
)

type DeliverySourceKind string

const (
	DeliverySourceInput  DeliverySourceKind = "input"
	DeliverySourceQueue  DeliverySourceKind = "queue"
	DeliverySourceDialog DeliverySourceKind = "dialog"
)

type QueuedMessageState string

const (
	QueuedMessageStateQueued      QueuedMessageState = "queued"
	QueuedMessageStatePaused      QueuedMessageState = "paused"
	QueuedMessageStateDispatching QueuedMessageState = "dispatching"
	QueuedMessageStateUncertain   QueuedMessageState = "uncertain"
	QueuedMessageStateBlocked     QueuedMessageState = "blocked"
	QueuedMessageStateOversized   QueuedMessageState = "oversized"
)

type DialogState string

const (
	DialogStatePending   DialogState = "pending"
	DialogStateAnswering DialogState = "answering"
	DialogStateAnswered  DialogState = "answered"
	DialogStateFailed    DialogState = "failed"
	DialogStateUncertain DialogState = "uncertain"
	DialogStateCancelled DialogState = "cancelled"
	DialogStateExpired   DialogState = "expired"
)

type DialogAckMode string

const (
	DialogAckModeWrittenToStdin DialogAckMode = "written_to_stdin"
	DialogAckModeProtocolAcked  DialogAckMode = "protocol_acked"
)

type ProjectKind string

const (
	ProjectKindRepo     ProjectKind = "repo"
	ProjectKindWorktree ProjectKind = "worktree"
	ProjectKindDir      ProjectKind = "dir"
)

type StreamRole string

const (
	StreamRoleRoot     StreamRole = "root"
	StreamRoleSubagent StreamRole = "subagent"
)

type StreamStatus string

const (
	StreamStatusRunning     StreamStatus = "running"
	StreamStatusCompleted   StreamStatus = "completed"
	StreamStatusInterrupted StreamStatus = "interrupted"
	StreamStatusFailed      StreamStatus = "failed"
)

type PeerRole string

const (
	PeerRoleHub  PeerRole = "hub"
	PeerRoleNode PeerRole = "node"
)

type DiffFileStatus string

const (
	DiffFileStatusAdded     DiffFileStatus = "added"
	DiffFileStatusModified  DiffFileStatus = "modified"
	DiffFileStatusDeleted   DiffFileStatus = "deleted"
	DiffFileStatusRenamed   DiffFileStatus = "renamed"
	DiffFileStatusUntracked DiffFileStatus = "untracked"
)

type NodeMeta struct {
	NodeID    string
	NodeEpoch string
	CreatedAt time.Time
}

type ServiceTierOption struct {
	ID          string
	Name        string
	Description string `json:",omitempty"`
}

type ModelInfo struct {
	ID                 string
	DisplayName        string
	Provider           string `json:",omitempty"`
	ThinkingLevels     []string
	ServiceTiers       []ServiceTierOption `json:",omitempty"`
	DefaultServiceTier string              `json:",omitempty"`
	IsDefault          bool
}

type PermissionModeKind string

// PermissionModeZavodAutoApprove is a Zavod policy, never a native ACP mode.
const PermissionModeZavodAutoApprove = "zavod-auto-approve"

const (
	PermissionModeKindReadOnly           PermissionModeKind = "read_only"
	PermissionModeKindWorkspaceOnRequest PermissionModeKind = "workspace_on_request"
	PermissionModeKindWorkspaceUntrusted PermissionModeKind = "workspace_untrusted"
	PermissionModeKindUnrestricted       PermissionModeKind = "unrestricted"
	PermissionModeKindManual             PermissionModeKind = "manual"
	PermissionModeKindAcceptEdits        PermissionModeKind = "accept_edits"
	PermissionModeKindAutomatic          PermissionModeKind = "automatic"
	PermissionModeKindZavodAutoApprove   PermissionModeKind = "zavod_auto_approve"
	PermissionModeKindPlan               PermissionModeKind = "plan"
)

// Availability describes the latest driver probe, independently of cached models.
// An empty value means a legacy node did not report probe status.
const (
	HarnessReady        = "ready"
	HarnessMissing      = "missing"
	HarnessAuthRequired = "auth_required"
	HarnessUnavailable  = "unavailable"
	HarnessUnverified   = "unverified"
)

type Capabilities struct {
	Availability          string `json:"Availability,omitempty"`
	Harness               string
	SupportsSteer         bool
	SupportsThinking      bool
	SupportsNativeResume  bool
	SupportsSubagents     bool
	DialogAnswerMode      DialogAckMode
	Models                []ModelInfo
	PermissionModes       []string
	PermissionModeKinds   map[string]PermissionModeKind `json:",omitempty"`
	DefaultModelID        string                        `json:",omitempty"`
	DefaultThinkingLevel  string                        `json:",omitempty"`
	DefaultServiceTier    string                        `json:",omitempty"`
	DefaultPermissionMode string                        `json:",omitempty"`
}

// NodeActivity is the local node identity and a snapshot of restart-sensitive sessions.
type NodeActivity struct {
	NodeID         string
	Name           string
	ActiveSessions int
}

type NodeInfo struct {
	NodeID                       string
	Name                         string
	DisplayName                  string `json:",omitempty"`
	Icon                         string `json:",omitempty"`
	Color                        string `json:",omitempty"`
	Platform                     string `json:",omitempty"`
	Role                         NodeRole
	State                        NodeState
	NodeEpoch                    string
	LastSeenAt                   *time.Time
	SupportsCommandIntake        bool                `json:",omitempty"`
	SupportsFirstSendRecovery    bool                `json:",omitempty"`
	SupportsGuardedDelivery      bool                `json:",omitempty"`
	SupportsGuardedResume        bool                `json:",omitempty"`
	SupportsProjectDiscovery     bool                `json:",omitempty"`
	SupportsProjectCloneJobs     bool                `json:",omitempty"`
	SupportsServerSnooze         bool                `json:",omitempty"`
	SupportsServerSearch         bool                `json:",omitempty"`
	SupportsNodeSettings         bool                `json:",omitempty"`
	SupportsAgySharedPermissions bool                `json:",omitempty"`
	SupportsUpdates              bool                `json:",omitempty"`
	SupportsQuotas               bool                `json:",omitempty"`
	SupportsSessionTask          bool                `json:",omitempty"`
	SupportsSessionReadAPI       bool                `json:",omitempty"`
	SupportsSessionHandoff       bool                `json:",omitempty"`
	SupportsSessionFork          bool                `json:",omitempty"`
	SupportsSubagentSessions     bool                `json:",omitempty"`
	SupportsLiveTurnSettings     bool                `json:",omitempty"`
	AutoRenameEnabled            bool                `json:",omitempty"`
	NewSessionDefaults           *NewSessionDefaults `json:",omitempty"`
	Workspace                    *WorkspaceSettings  `json:",omitempty"`
	Capabilities                 []Capabilities
}

type Session struct {
	ID                     string
	Title                  string
	TitleManual            bool        `json:"-"`
	Kind                   SessionKind `json:",omitempty"`
	ParentNodeID           string      `json:",omitempty"`
	ParentSessionID        string      `json:",omitempty"`
	SubagentDepth          int         `json:",omitempty"`
	Harness                string
	NativeSessionID        string
	PendingHandoffPath     string `json:"-"`
	WorkspaceDir           string
	ModelID                string
	ThinkingLevel          string
	ServiceTier            string `json:",omitempty"`
	PermissionMode         string
	Status                 SessionStatus
	QueuePaused            bool
	ActiveLaunchID         int64
	HasUncertain           bool
	SandboxRestartRequired bool
	TitleGenerating        bool `json:",omitempty"`
	ArchivedAt             *time.Time
	SnoozeWokenAt          *time.Time   `json:"SnoozeWokenAt,omitempty"`
	SnoozedUntil           *time.Time   `json:"SnoozedUntil,omitempty"`
	SnoozeIndefinite       bool         `json:"SnoozeIndefinite,omitempty"`
	ArchiveRevision        *int64       `json:"ArchiveRevision,omitempty"`
	Task                   *SessionTask `json:"Task,omitempty"`
	DeletedAt              *time.Time
	CreatedAt              time.Time
	UpdatedAt              time.Time
}

type SessionSummary struct {
	Schedule             *ScheduleSummary `json:",omitempty"`
	ScheduleSeq          *int64           `json:",omitempty"`
	ScheduleAlert        string           `json:",omitempty"`
	ID                   string
	NodeID               string
	Title                string
	Kind                 SessionKind `json:",omitempty"`
	ParentSessionID      string      `json:",omitempty"`
	Harness              string
	Status               SessionStatus
	QueuePaused          bool
	HasUncertain         bool
	PendingDialogsCount  int
	QueuedCount          int
	ArchivedAt           *time.Time
	SnoozeWakeSupported  bool                  `json:",omitempty"`
	SnoozeWokenAt        *time.Time            `json:"SnoozeWokenAt,omitempty"`
	SnoozedUntil         *time.Time            `json:"SnoozedUntil,omitempty"`
	SnoozeIndefinite     bool                  `json:"SnoozeIndefinite,omitempty"`
	Archive              *ArchivePolicy        `json:",omitempty"`
	ProjectCount         *int                  `json:",omitempty"`
	FirstProjectName     *string               `json:",omitempty"`
	ProjectNames         []string              `json:",omitempty"`
	Result               *SessionResultPreview `json:",omitempty"`
	RunningSubagentCount *int                  `json:",omitempty"`
	ChangeRequests       []ChangeRequest       `json:",omitempty"`
	Task                 *SessionTask          `json:"Task,omitempty"`
	TitleGenerating      bool                  `json:",omitempty"`
	CreatedAt            time.Time
	UpdatedAt            time.Time
	StatusChangedAt      *time.Time `json:"StatusChangedAt,omitempty"`
}

type LaunchReservation struct {
	SessionID       string
	LaunchAttemptID int64
}

type RuntimeLease struct {
	SessionID       string
	LaunchAttemptID int64
	PID             int
	PGID            int
	ProcessIdentity string
	StartedAt       time.Time
}

type StreamActiveActivity struct {
	Kind      string           `json:"kind"`
	ID        string           `json:"id"`
	Name      string           `json:"name,omitempty"`
	Category  ToolCallCategory `json:"category,omitempty"`
	Summary   string           `json:"summary,omitempty"`
	StartedAt *time.Time       `json:"startedAt,omitempty"`
}

func (a *StreamActiveActivity) Equal(b *StreamActiveActivity) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Kind != b.Kind || a.ID != b.ID || a.Name != b.Name || a.Category != b.Category || a.Summary != b.Summary {
		return false
	}
	if a.StartedAt == nil && b.StartedAt == nil {
		return true
	}
	if a.StartedAt == nil || b.StartedAt == nil {
		return false
	}
	return a.StartedAt.Equal(*b.StartedAt)
}

type Stream struct {
	ID                  string
	SessionID           string
	ParentStreamID      string
	ParentToolCallID    string
	Role                StreamRole
	Title               string
	Harness             string
	ModelID             string
	ThinkingLevel       string `json:",omitempty"`
	Status              StreamStatus
	StartedAt           time.Time
	FinishedAt          *time.Time
	TargetNodeID        string                `json:",omitempty"`
	TargetSessionID     string                `json:",omitempty"`
	HasPendingDialog    bool                  `json:",omitempty"`
	WakeDeliveredTurnID string                `json:"-"`
	ActiveActivity      *StreamActiveActivity `json:",omitempty"`
}

// DefaultMaxUploadBytes bounds legacy single-frame peer upload RPCs when streaming
// file transfers are not negotiated with an older peer. Streaming transfers have no
// default byte cap unless explicitly configured.
const DefaultMaxUploadBytes int64 = 25 << 20

// MaxInlineImageBytes bounds a single inline image attachment sent over stdio JSON-RPC.
const MaxInlineImageBytes = 10 << 20

// MaxTurnInlineImageBytes bounds total raw inline image bytes in one turn so
// base64-encoded image payloads stay within the 68 MiB outgoing NDJSON frame limit
// (64 MiB base64 plus 4 MiB headroom for JSON-RPC framing, text, and handoff briefs).
const MaxTurnInlineImageBytes = 48 << 20

type AttachmentRef struct {
	ID           string
	Name         string
	RelativePath string
	MimeType     string
	SizeBytes    int64
	CreatedAt    time.Time
	Data         []byte `json:"-"`
}

func (a AttachmentRef) IsImage() bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(a.MimeType)), "image/")
}

// ValidateUploadRef checks that an upload reference returned by GET/PUT matches
// expectedID, has a safe non-empty name and uploads/<id>-<name> relative path,
// a valid size (equal to *expectedSize when provided), and a non-zero timestamp.
func (a AttachmentRef) ValidateUploadRef(expectedID string, expectedSize *int64) error {
	if expectedID == "" || a.ID != expectedID || strings.ContainsAny(a.ID, `/\`) || strings.ContainsRune(a.ID, '\x00') || strings.Contains(a.ID, "..") {
		return fmt.Errorf("invalid attachment id")
	}
	if a.Name == "" || strings.TrimSpace(a.Name) != a.Name || a.Name == "." || a.Name == ".." ||
		strings.ContainsAny(a.Name, `/\`) || strings.ContainsRune(a.Name, '\x00') || strings.Contains(a.Name, "..") {
		return fmt.Errorf("invalid attachment name")
	}
	wantPath := "uploads/" + a.ID + "-" + a.Name
	if a.RelativePath != wantPath || path.Clean(a.RelativePath) != a.RelativePath {
		return fmt.Errorf("invalid attachment relativePath")
	}
	if a.SizeBytes < 0 || (expectedSize != nil && a.SizeBytes != *expectedSize) {
		return fmt.Errorf("invalid attachment size")
	}
	if a.CreatedAt.IsZero() {
		return fmt.Errorf("missing attachment createdAt")
	}
	return nil
}

// IsSafeUploadRelativePath reports whether rel stays strictly inside the
// session's uploads/ directory without traversal, backslashes, NUL bytes,
// uncleaned segments, or trailing slashes. Service metadata lives in the
// private upload registry outside uploads/, so normal user files ending in
// .meta.json are accepted here.
func IsSafeUploadRelativePath(rel string) bool {
	if !strings.HasPrefix(rel, "uploads/") || len(rel) <= len("uploads/") {
		return false
	}
	if strings.Contains(rel, "..") || strings.ContainsAny(rel, "\\\x00") || strings.HasSuffix(rel, "/") {
		return false
	}
	return path.Clean(rel) == rel
}

type QueuedMessage struct {
	ID              string
	SessionID       string
	Position        int64
	IntakeCommandID string
	Version         int64
	Text            string
	Origin          MessageOrigin `json:",omitempty"`
	Attachments     []AttachmentRef
	SecretFiles     []SecretFileRef
	State           QueuedMessageState
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

type Dialog struct {
	// AutoApproveOnce is a driver hint for this open event only. Never
	// serialize it into history, accept it from a peer, or replay it.
	AutoApproveOnce bool `json:"-"`

	RequestID   string
	SessionID   string
	StreamID    string
	Kind        string
	SchemaJSON  json.RawMessage
	PayloadJSON json.RawMessage
	State       DialogState
	AnswerJSON  json.RawMessage
	CreatedAt   time.Time
	ResolvedAt  *time.Time
}

type CommandReceipt struct {
	CommandID  string
	SessionID  string
	Operation  string
	TargetID   string
	BodyHash   string
	ResultJSON json.RawMessage
	CreatedAt  time.Time
}

type DeliveryAttempt struct {
	AttemptID     string
	SessionID     string
	SourceKind    DeliverySourceKind
	SourceID      string
	SourceVersion int64
	State         DeliveryState
	ErrorCode     string
	CreatedAt     time.Time
	FinishedAt    *time.Time
}

type ProjectRef struct {
	BindingID       string `json:",omitempty"`
	Name            string
	CanonicalPath   string
	Kind            ProjectKind
	AgentKitTaskRef string
	AddedAt         time.Time
}

type Peer struct {
	PeerID         string
	Name           string
	Role           PeerRole
	CredentialHash string
	LastSeenAt     *time.Time
	RevokedAt      *time.Time
}

type PeerInvite struct {
	ID        string
	Name      string
	TokenHash string
	ExpiresAt time.Time
	CreatedAt time.Time
}

type AuthSession struct {
	ID                string
	Label             string
	TokenHash         string
	CreatedAt         time.Time
	LastUsedAt        time.Time
	RevokedAt         *time.Time
	ExchangeExpiresAt *time.Time
}

type WorkspaceWorktreeStatus struct {
	Name            string
	Path            string
	Branch          string
	BaseBranch      string
	AheadCount      int
	HeadSHA         string
	Dirty           bool
	StagedCount     int
	UnstagedCount   int
	UntrackedCount  int
	AgentKitTaskRef string
	Error           string
	DotGitModTime   time.Time
}

type WorkspaceProjectStatus struct {
	Project         ProjectRef
	Branch          string
	HeadSHA         string
	Dirty           bool
	StagedCount     int
	UnstagedCount   int
	UntrackedCount  int
	AgentKitTaskRef string
	Error           string
	Worktrees       []WorkspaceWorktreeStatus
}

type WorkspaceView struct {
	SessionDir             string
	Projects               []WorkspaceProjectStatus
	SandboxRestartRequired bool
	ChangeRequests         []ChangeRequest
	ForgeIssues            []WorkspaceForgeIssue
}

type DiffMode string

const (
	DiffModeWorking DiffMode = "working"
	DiffModeCommits DiffMode = "commits"
	DiffModeBranch  DiffMode = "branch"
	DiffModeCommit  DiffMode = "commit"
)

type DiffOpts struct {
	Project string
	Cursor  string
	Limit   int
	Mode    DiffMode `json:"mode,omitempty"`
	Base    string   `json:"base,omitempty"`
	Commit  string   `json:"commit,omitempty"`
}

type DiffCommit struct {
	SHA        string
	ShortSHA   string
	Subject    string
	AuthorName string
	AuthoredAt time.Time
}

type DiffFile struct {
	ProjectName string
	Path        string
	OldPath     string
	Status      DiffFileStatus
	Staged      bool
	Binary      bool
	Additions   int
	Deletions   int
	Patch       string
	Truncated   bool
	LeftRef     string `json:",omitempty"`
	RightRef    string `json:",omitempty"`
}

type WorkspaceDiff struct {
	Files        []DiffFile
	Truncated    bool
	NextCursor   string
	Mode         DiffMode     `json:",omitempty"`
	BaseRef      string       `json:",omitempty"`
	MergeBaseSHA string       `json:",omitempty"`
	HeadSHA      string       `json:",omitempty"`
	LeftRef      string       `json:",omitempty"`
	RightRef     string       `json:",omitempty"`
	AheadCount   int          `json:",omitempty"`
	Commits      []DiffCommit `json:",omitempty"`
}

type FileContent struct {
	Path      string
	Ref       string `json:",omitempty"`
	SizeBytes int64
	Binary    bool
	Truncated bool
	Content   string
}

type ResolvedFileRootKind string

const (
	ResolvedFileRootProject ResolvedFileRootKind = "project"
	ResolvedFileRootSession ResolvedFileRootKind = "session"
)

type ResolvedFileCandidate struct {
	RootKind      ResolvedFileRootKind `json:"rootKind"`
	ProjectName   string               `json:"projectName,omitempty"`
	BindingID     string               `json:"bindingId,omitempty"`
	CanonicalPath string               `json:"canonicalPath"`
	FullPath      string               `json:"fullPath"`
	RelativePath  string               `json:"relativePath"`
}

type ResolveSessionFileResult struct {
	Path       string                  `json:"path"`
	Candidates []ResolvedFileCandidate `json:"candidates"`
}

type TurnSettings struct {
	ModelID       string
	ThinkingLevel string
	ServiceTier   string
}

type TurnInput struct {
	TurnID      string
	Text        string
	Attachments []AttachmentRef
	Settings    *TurnSettings
}

type DeliveryOutcome struct {
	State     DeliveryState
	ErrorCode string
	Err       error
}

type LaunchSpec struct {
	SessionID       string
	LaunchAttemptID int64
	Harness         string
	NativeSessionID string
	// AllowMissingNativeSession allows a fresh native session if a stored empty session no longer exists.
	AllowMissingNativeSession bool
	WorkspaceDir              string
	ModelID                   string
	ThinkingLevel             string
	ServiceTier               string `json:",omitempty"`
	PermissionMode            string
	Projects                  []ProjectRef
}
