package domain

import (
	"encoding/json"
	"time"
)

type StreamEventKind string

const (
	StreamEventKindMessage  StreamEventKind = "message"
	StreamEventKindThinking StreamEventKind = "thinking"
	StreamEventKindToolCall StreamEventKind = "tool_call"
	StreamEventKindTurn     StreamEventKind = "turn"
	StreamEventKindStream   StreamEventKind = "stream"
	StreamEventKindDialog   StreamEventKind = "dialog"
	StreamEventKindQueue    StreamEventKind = "queue"
	StreamEventKindSession  StreamEventKind = "session"
)

// NewStreamEvent is an event ready to be persisted in stream_events.
type NewStreamEvent struct {
	StreamID    string
	TurnID      string
	Kind        StreamEventKind
	PayloadJSON json.RawMessage
	CreatedAt   time.Time
}

// StreamEvent is a committed, monotonically ordered session event.
type StreamEvent struct {
	Seq         int64
	SessionID   string
	StreamID    string
	TurnID      string
	Kind        StreamEventKind
	PayloadJSON json.RawMessage
	CreatedAt   time.Time
}

type TokenUsage struct {
	InputTokens      int64   `json:"inputTokens"`
	OutputTokens     int64   `json:"outputTokens"`
	CacheReadTokens  int64   `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64   `json:"cacheWriteTokens,omitempty"`
	TotalTokens      int64   `json:"totalTokens,omitempty"`
	CostUSD          float64 `json:"costUsd,omitempty"`
}

type MessageEventPayload struct {
	Kind                StreamEventKind `json:"kind"`
	Role                string          `json:"role"`
	Text                string          `json:"text"`
	Delta               bool            `json:"delta,omitempty"`
	Attachments         []AttachmentRef `json:"attachments,omitempty"`
	DeliveryAttemptID   string          `json:"deliveryAttemptId,omitempty"`
	DeliveryState       DeliveryState   `json:"deliveryState,omitempty"`
	RestoredFromArchive bool            `json:"restoredFromArchive,omitempty"`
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
	ToolCallCategoryOther    ToolCallCategory = "other"
)

type ToolCallStatus string

const (
	ToolCallStatusRunning   ToolCallStatus = "running"
	ToolCallStatusCompleted ToolCallStatus = "completed"
	ToolCallStatusFailed    ToolCallStatus = "failed"
)

type ToolCallEventPayload struct {
	Kind            StreamEventKind  `json:"kind"`
	ToolCallID      string           `json:"toolCallId"`
	Name            string           `json:"name"`
	Category        ToolCallCategory `json:"category,omitempty"`
	Status          ToolCallStatus   `json:"status"`
	Cwd             string           `json:"cwd,omitempty"`
	ExitCode        *int             `json:"exitCode,omitempty"`
	LineCount       *int             `json:"lineCount,omitempty"`
	Summary         string           `json:"summary,omitempty"`
	RawArguments    string           `json:"rawArguments,omitempty"`
	Output          string           `json:"output,omitempty"`
	OutputTruncated bool             `json:"outputTruncated,omitempty"`
	Error           string           `json:"error,omitempty"`
	ChildStreamID   string           `json:"childStreamId,omitempty"`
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

type TurnEventPayload struct {
	Kind              StreamEventKind `json:"kind"`
	Status            TurnStatus      `json:"status"`
	DeliveryAttemptID string          `json:"deliveryAttemptId,omitempty"`
	DeliveryState     DeliveryState   `json:"deliveryState,omitempty"`
	ErrorCode         string          `json:"errorCode,omitempty"`
	ErrorMessage      string          `json:"errorMessage,omitempty"`
	Usage             *TokenUsage     `json:"usage,omitempty"`
}

type StreamLifecycleEventPayload struct {
	Kind   StreamEventKind `json:"kind"`
	Stream Stream          `json:"stream"`
}

type DialogEventPayload struct {
	Kind                StreamEventKind `json:"kind"`
	Dialog              Dialog          `json:"dialog"`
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

type ResyncReason string

const (
	ResyncReasonEpochChanged    ResyncReason = "epoch_changed"
	ResyncReasonSeqGap          ResyncReason = "seq_gap"
	ResyncReasonBackpressure    ResyncReason = "backpressure"
	ResyncReasonNodeReconnected ResyncReason = "node_reconnected"
)

type ShellSnapshot struct {
	NodeID    string
	NodeEpoch string
	Seq       int64
	Items     []SessionSummary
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
