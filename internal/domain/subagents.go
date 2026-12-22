package domain

import "context"

// ExternalSubagentSpec describes a newly created external subagent session to
// mirror as a subagent stream on its parent session.
type ExternalSubagentSpec struct {
	ParentSessionID  string
	TargetNodeID     string
	TargetSessionID  string
	Title            string
	Harness          string
	ModelID          string
	ThinkingLevel    string
	ParentToolCallID string
	HasInitialPrompt bool
}

// SubagentWakeRequest asks the owning node to wake a parent session with a
// completed subagent summary. WakeToken uniquely identifies the subagent turn
// (or terminal event) so duplicate wake attempts stay idempotent.
type SubagentWakeRequest struct {
	ParentSessionID string
	StreamID        string
	WakeToken       string
	Text            string
}

// SubagentWakeResult describes how a subagent wake was delivered into the parent session.
type SubagentWakeResult struct {
	AlreadyDelivered bool
	DeliveredDirect  bool
	Coalesced        bool
	QueuedMessage    *QueuedMessage
}

// CoalesceSubagentWakeCmd accepts a wake once. SteerTurnID reserves a fresh
// queue item for immediate delivery to that turn unless the queue is paused.
type CoalesceSubagentWakeCmd struct {
	ParentSessionID string
	StreamID        string
	WakeToken       string
	MessageID       string
	SteerTurnID     string
	Text            string
}

// CoalesceSubagentWakeResult reports the store outcome of CoalesceSubagentWake.
type CoalesceSubagentWakeResult struct {
	AlreadyDelivered bool
	Coalesced        bool
	QueuePaused      bool
	Message          QueuedMessage
	Event            *StreamEvent
	Steer            *QueuedDispatchLease
}

// SubagentWakeStore is the optional Store port used by Engine for external
// subagent stream inspection and idempotent coalesced wake delivery.
type SubagentWakeStore interface {
	GetSessionStream(ctx context.Context, sessionID, streamID string) (Stream, error)
	ListRunningExternalSubagentStreams(ctx context.Context) ([]Stream, error)
	ListExternalStreamsByParentTarget(ctx context.Context, parentSessionID, targetNodeID, targetSessionID string) ([]Stream, error)
	CoalesceSubagentWake(ctx context.Context, cmd CoalesceSubagentWakeCmd) (CoalesceSubagentWakeResult, error)
	CountQueuedMessages(ctx context.Context, sessionID string) (int, error)
}

// SubagentHostService is the optional Engine port used by transport's
// SubagentCoordinator to mirror external subagent streams, deliver automatic
// wake messages, and cascade parent stop/delete events.
type SubagentHostService interface {
	UpsertExternalStream(ctx context.Context, st Stream) error
	GetSessionStream(ctx context.Context, sessionID, streamID string) (Stream, error)
	ListRunningExternalSubagentStreams(ctx context.Context) ([]Stream, error)
	ListExternalStreamsByParentTarget(ctx context.Context, parentSessionID, targetNodeID, targetSessionID string) ([]Stream, error)
	DeliverSubagentWake(ctx context.Context, req SubagentWakeRequest) (SubagentWakeResult, error)
	SetOnSessionStop(fn func(sessionID string))
}
