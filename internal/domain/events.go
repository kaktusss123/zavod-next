package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type StreamEventKind string

const (
	StreamEventKindMessage    StreamEventKind = "message"
	StreamEventKindThinking   StreamEventKind = "thinking"
	StreamEventKindToolCall   StreamEventKind = "tool_call"
	StreamEventKindTurn       StreamEventKind = "turn"
	StreamEventKindStream     StreamEventKind = "stream"
	StreamEventKindDialog     StreamEventKind = "dialog"
	StreamEventKindQueue      StreamEventKind = "queue"
	StreamEventKindSession    StreamEventKind = "session"
	StreamEventKindPlan       StreamEventKind = "plan"
	StreamEventKindCompaction StreamEventKind = "compaction"
)

// NewStreamEvent is an event ready to be persisted in stream_events.
type NewStreamEvent struct {
	StreamID         string
	TurnID           string
	Kind             StreamEventKind
	PayloadJSON      json.RawMessage
	CreatedAt        time.Time
	SecretToolCallID string `json:"-"`
}

// StreamEvent is a committed, monotonically ordered session event.
type StreamEvent struct {
	Seq                int64
	SessionID          string
	StreamID           string
	TurnID             string
	Kind               StreamEventKind
	PayloadJSON        json.RawMessage
	CreatedAt          time.Time
	SecretMarkRecorded bool `json:"-"`
}

type ExecutionSettings struct {
	Harness        string `json:"harness,omitempty"`
	ModelID        string `json:"modelId,omitempty"`
	ThinkingLevel  string `json:"thinkingLevel,omitempty"`
	PermissionMode string `json:"permissionMode,omitempty"`
	Provider       string `json:"provider,omitempty"`
}

type RuntimeSettingsScope string

const (
	RuntimeSettingsScopeThread   RuntimeSettingsScope = "thread"
	RuntimeSettingsScopeSession  RuntimeSettingsScope = "session"
	RuntimeSettingsScopeResponse RuntimeSettingsScope = "response"
)

type RuntimeSettings struct {
	Launch   *ExecutionSettings   `json:"launch,omitempty"`
	Sent     *ExecutionSettings   `json:"sent,omitempty"`
	Observed *ExecutionSettings   `json:"observed,omitempty"`
	Scope    RuntimeSettingsScope `json:"scope,omitempty"`
}

// NewLaunchRuntimeSettings builds a RuntimeSettings value containing only the
// Launch snapshot from spec, without guessing Sent, Observed, or Scope.
func NewLaunchRuntimeSettings(spec LaunchSpec) *RuntimeSettings {
	return &RuntimeSettings{
		Launch: &ExecutionSettings{
			Harness:        spec.Harness,
			ModelID:        spec.ModelID,
			ThinkingLevel:  spec.ThinkingLevel,
			PermissionMode: spec.PermissionMode,
		},
	}
}

type TokenUsageScope string

const (
	TokenUsageScopeRequest TokenUsageScope = "request"
	TokenUsageScopeTurn    TokenUsageScope = "turn"
	TokenUsageScopeSession TokenUsageScope = "session"
)

type TokenUsage struct {
	InputTokens      int64           `json:"inputTokens"`
	OutputTokens     int64           `json:"outputTokens"`
	CacheReadTokens  *int64          `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens *int64          `json:"cacheWriteTokens,omitempty"`
	TotalTokens      *int64          `json:"totalTokens,omitempty"`
	CostUSD          *float64        `json:"costUsd,omitempty"`
	CostEstimated    *bool           `json:"costEstimated,omitempty"`
	ContextUsed      *int64          `json:"contextUsed,omitempty"`
	ContextLimit     *int64          `json:"contextLimit,omitempty"`
	UsageScope       TokenUsageScope `json:"usageScope,omitempty"`
}

type MessagePhase string

const (
	MessagePhaseCommentary  MessagePhase = "commentary"
	MessagePhaseFinalAnswer MessagePhase = "final_answer"
)

type MessageEventPayload struct {
	Kind                StreamEventKind    `json:"kind"`
	Role                string             `json:"role"`
	Text                string             `json:"text"`
	MessageID           string             `json:"messageId,omitempty"`
	Phase               MessagePhase       `json:"phase,omitempty"`
	Delta               bool               `json:"delta,omitempty"`
	Attachments         []AttachmentRef    `json:"attachments,omitempty"`
	SecretFiles         []SecretFileRef    `json:"secretFiles,omitempty"`
	DeliveryAttemptID   string             `json:"deliveryAttemptId,omitempty"`
	DeliveryState       DeliveryState      `json:"deliveryState,omitempty"`
	InputMode           InputMode          `json:"inputMode,omitempty"`
	CommandID           string             `json:"commandId,omitempty"`
	QueueMessageID      string             `json:"queueMessageId,omitempty"`
	RestoredFromArchive bool               `json:"restoredFromArchive,omitempty"`
	SavedSettings       *ExecutionSettings `json:"savedSettings,omitempty"`
}

type ThinkingEventPayload struct {
	Kind     StreamEventKind `json:"kind"`
	Text     string          `json:"text"`
	Delta    bool            `json:"delta,omitempty"`
	Finished bool            `json:"finished,omitempty"`
}

type ToolCallCategory string

const (
	ToolCallCategoryRead     ToolCallCategory = "read"
	ToolCallCategoryWrite    ToolCallCategory = "write"
	ToolCallCategoryEdit     ToolCallCategory = "edit"
	ToolCallCategoryBash     ToolCallCategory = "bash"
	ToolCallCategoryWeb      ToolCallCategory = "web"
	ToolCallCategorySearch   ToolCallCategory = "search"
	ToolCallCategorySubagent ToolCallCategory = "subagent"
	ToolCallCategoryPlan     ToolCallCategory = "plan"
	ToolCallCategoryOther    ToolCallCategory = "other"
)

type ToolCallStatus string

const (
	ToolCallStatusRunning   ToolCallStatus = "running"
	ToolCallStatusCompleted ToolCallStatus = "completed"
	ToolCallStatusFailed    ToolCallStatus = "failed"
)

type ChildOutcome struct {
	ChildStreamID string       `json:"childStreamId"`
	Status        StreamStatus `json:"status,omitempty"`
	Reason        string       `json:"reason,omitempty"`
	Message       string       `json:"message,omitempty"`
}

type ToolCallEventPayload struct {
	Kind            StreamEventKind  `json:"kind"`
	ToolCallID      string           `json:"toolCallId"`
	Name            string           `json:"name"`
	Category        ToolCallCategory `json:"category,omitempty"`
	Status          ToolCallStatus   `json:"status"`
	StatusReason    string           `json:"statusReason,omitempty"`
	StartedAt       *time.Time       `json:"startedAt,omitempty"`
	Cwd             string           `json:"cwd,omitempty"`
	ExitCode        *int             `json:"exitCode,omitempty"`
	LineCount       *int             `json:"lineCount,omitempty"`
	Summary         string           `json:"summary,omitempty"`
	RawArguments    string           `json:"rawArguments,omitempty"`
	Output          string           `json:"output,omitempty"`
	OutputTruncated bool             `json:"outputTruncated,omitempty"`
	Error           string           `json:"error,omitempty"`
	ChildStreamID   string           `json:"childStreamId,omitempty"`
	ChildOutcomes   []ChildOutcome   `json:"childOutcomes,omitempty"`
	SecretFile      *SecretFileRef   `json:"secretFile,omitempty"`
}

type TurnStatus string

const (
	TurnStatusStarted     TurnStatus = "started"
	TurnStatusCompleted   TurnStatus = "completed"
	TurnStatusInterrupted TurnStatus = "interrupted"
	TurnStatusFailed      TurnStatus = "failed"
	TurnStatusUncertain   TurnStatus = "uncertain"
)

func (s TurnStatus) SubagentStreamStatus() StreamStatus {
	switch s {
	case TurnStatusStarted:
		return StreamStatusRunning
	case TurnStatusCompleted:
		return StreamStatusCompleted
	case TurnStatusInterrupted:
		return StreamStatusInterrupted
	case TurnStatusFailed:
		return StreamStatusFailed
	default:
		return ""
	}
}

type TurnOutcomeConfidence string

const (
	TurnOutcomeConfidenceConfirmed TurnOutcomeConfidence = "confirmed"
	TurnOutcomeConfidenceObserved  TurnOutcomeConfidence = "observed"
)

type TurnEventPayload struct {
	Kind              StreamEventKind       `json:"kind"`
	Status            TurnStatus            `json:"status"`
	OutcomeConfidence TurnOutcomeConfidence `json:"outcomeConfidence,omitempty"`
	DeliveryAttemptID string                `json:"deliveryAttemptId,omitempty"`
	DeliveryState     DeliveryState         `json:"deliveryState,omitempty"`
	DeliveryEvidence  DeliveryEvidence      `json:"deliveryEvidence,omitempty"`
	ErrorCode         string                `json:"errorCode,omitempty"`
	ErrorMessage      string                `json:"errorMessage,omitempty"`
	Usage             *TokenUsage           `json:"usage,omitempty"`
	RuntimeSettings   *RuntimeSettings      `json:"runtimeSettings,omitempty"`
}

const maxDeliveryErrorCodeLen = 64

// IsSafeDeliveryErrorCode reports whether code is empty or a bounded ASCII
// machine-readable code without whitespace or control characters.
func IsSafeDeliveryErrorCode(code string) bool {
	if code == "" {
		return true
	}
	if len(code) > maxDeliveryErrorCodeLen {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		isLower := c >= 'a' && c <= 'z'
		isUpper := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		isPunct := c == '_' || c == '-' || c == '.' || c == ':'
		if !isLower && !isUpper && !isDigit && !isPunct {
			return false
		}
	}
	return true
}

// NewDeliveryEvidenceEvent builds a compatible turn stream event carrying an
// independent driver delivery observation for attemptID on turnID.
// StreamID is left empty so sink.OnEvent targets the root stream by default.
func NewDeliveryEvidenceEvent(turnID, attemptID string, evidence DeliveryEvidence, errorCode string) (NewStreamEvent, error) {
	return NewDeliveryEvidenceEventWithRuntimeSettings(turnID, attemptID, evidence, errorCode, nil)
}

// NewDeliveryEvidenceEventWithRuntimeSettings builds a delivery evidence turn
// event and attaches runtimeSettings in a single JSON marshal pass.
func NewDeliveryEvidenceEventWithRuntimeSettings(
	turnID, attemptID string,
	evidence DeliveryEvidence,
	errorCode string,
	runtimeSettings *RuntimeSettings,
) (NewStreamEvent, error) {
	if turnID == "" || strings.TrimSpace(turnID) != turnID {
		return NewStreamEvent{}, fmt.Errorf("%w: turnId is required for delivery evidence", ErrBadRequest)
	}
	if attemptID == "" || strings.TrimSpace(attemptID) != attemptID {
		return NewStreamEvent{}, fmt.Errorf("%w: deliveryAttemptId is required for delivery evidence", ErrBadRequest)
	}
	if !evidence.Valid() {
		return NewStreamEvent{}, fmt.Errorf("%w: unsupported deliveryEvidence %q", ErrBadRequest, evidence)
	}
	if !IsSafeDeliveryErrorCode(errorCode) {
		return NewStreamEvent{}, fmt.Errorf("%w: invalid delivery evidence errorCode", ErrBadRequest)
	}
	raw, err := json.Marshal(TurnEventPayload{
		Kind:              StreamEventKindTurn,
		Status:            TurnStatusStarted,
		DeliveryAttemptID: attemptID,
		DeliveryEvidence:  evidence,
		ErrorCode:         errorCode,
		RuntimeSettings:   runtimeSettings,
	})
	if err != nil {
		return NewStreamEvent{}, fmt.Errorf("marshal delivery evidence payload: %w", err)
	}
	return NewStreamEvent{
		TurnID:      turnID,
		Kind:        StreamEventKindTurn,
		PayloadJSON: raw,
	}, nil
}

type StreamLifecycleEventPayload struct {
	Kind   StreamEventKind `json:"kind"`
	Stream Stream          `json:"stream"`
}

type DialogEventPayload struct {
	Kind                StreamEventKind `json:"kind"`
	Dialog              Dialog          `json:"dialog"`
	CommandID           string          `json:"commandId,omitempty"`
	DeliveryAttemptID   string          `json:"deliveryAttemptId,omitempty"`
	RestoredFromArchive bool            `json:"restoredFromArchive,omitempty"`
}

type QueueAction string

const (
	QueueActionEnqueued   QueueAction = "enqueued"
	QueueActionUpdated    QueueAction = "updated"
	QueueActionDeleted    QueueAction = "deleted"
	QueueActionDispatched QueueAction = "dispatched"
	QueueActionPaused     QueueAction = "paused"
	QueueActionResumed    QueueAction = "resumed"
	QueueActionUncertain  QueueAction = "uncertain"
)

type QueueEventPayload struct {
	Kind                StreamEventKind `json:"kind"`
	Action              QueueAction     `json:"action"`
	QueuePaused         bool            `json:"queuePaused"`
	Message             *QueuedMessage  `json:"message,omitempty"`
	MessageID           string          `json:"messageId,omitempty"`
	RestoredFromArchive bool            `json:"restoredFromArchive,omitempty"`
}

type SessionMutationAction string

const (
	SessionMutationUpdated         SessionMutationAction = "updated"
	SessionMutationProjectAttached SessionMutationAction = "project_attached"
	SessionMutationProjectDetached SessionMutationAction = "project_detached"
)

type SessionEventPayload struct {
	Kind                   StreamEventKind       `json:"kind"`
	Action                 SessionMutationAction `json:"action"`
	Session                *Session              `json:"session,omitempty"`
	Project                *ProjectRef           `json:"project,omitempty"`
	ProjectName            string                `json:"projectName,omitempty"`
	SandboxRestartRequired *bool                 `json:"sandboxRestartRequired,omitempty"`
}

type PlanEntryStatus string

const (
	PlanEntryStatusPending    PlanEntryStatus = "pending"
	PlanEntryStatusInProgress PlanEntryStatus = "in_progress"
	PlanEntryStatusCompleted  PlanEntryStatus = "completed"
	PlanEntryStatusCancelled  PlanEntryStatus = "cancelled"
)

type PlanEntry struct {
	Text       string          `json:"text"`
	Status     PlanEntryStatus `json:"status"`
	StepID     string          `json:"stepId,omitempty"`
	ToolCallID string          `json:"toolCallId,omitempty"`
}

type PlanEventPayload struct {
	Kind        StreamEventKind `json:"kind"`
	Entries     []PlanEntry     `json:"entries"`
	Explanation string          `json:"explanation,omitempty"`
	ToolCallID  string          `json:"toolCallId,omitempty"`
}

type CompactionPhase string

const (
	CompactionStarted   CompactionPhase = "started"
	CompactionCompleted CompactionPhase = "completed"
	CompactionCancelled CompactionPhase = "cancelled"
)

type CompactionEventPayload struct {
	Kind                 StreamEventKind `json:"kind"`
	Phase                CompactionPhase `json:"phase,omitempty"`
	CompactionID         string          `json:"compactionId,omitempty"`
	TokensBefore         *int64          `json:"tokensBefore,omitempty"`
	TokensAfter          *int64          `json:"tokensAfter,omitempty"`
	EstimatedTokensAfter *int64          `json:"estimatedTokensAfter,omitempty"`
	Summary              string          `json:"summary,omitempty"`
}

type ResyncReason string

const (
	ResyncReasonEpochChanged    ResyncReason = "epoch_changed"
	ResyncReasonSeqGap          ResyncReason = "seq_gap"
	ResyncReasonBackpressure    ResyncReason = "backpressure"
	ResyncReasonNodeReconnected ResyncReason = "node_reconnected"
)

type ShellSnapshot struct {
	NodeID     string
	NodeEpoch  string
	Seq        int64
	ServerTime *time.Time `json:",omitempty"`
	Items      []SessionSummary
}

type ShellDelta struct {
	NodeID     string
	NodeEpoch  string
	Seq        int64
	Upserts    []SessionSummary
	RemovedIDs []string
}

type SessionSnapshot struct {
	NodeID                 string
	NodeEpoch              string
	Seq                    int64
	ServerTime             *time.Time `json:",omitempty"`
	Session                Session
	Streams                []Stream
	Events                 []StreamEvent
	Queue                  []QueuedMessage
	Dialogs                []Dialog
	Projects               []ProjectRef
	SandboxRestartRequired bool
}

// SessionSyncInit holds the initial payload of a SessionSubscription:
// exactly one of Snapshot, Events (with NodeID/NodeEpoch), or ResyncReason is populated.
type SessionSyncInit struct {
	NodeID       string
	NodeEpoch    string
	Snapshot     *SessionSnapshot
	Events       []StreamEvent
	ResyncReason ResyncReason
}
