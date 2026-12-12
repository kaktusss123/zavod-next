package domain

type ArchiveBlockReason string

const (
	ArchiveBlockReasonDialog   ArchiveBlockReason = "dialog"
	ArchiveBlockReasonDelivery ArchiveBlockReason = "delivery"
	ArchiveBlockReasonRunning  ArchiveBlockReason = "running"
	ArchiveBlockReasonQueue    ArchiveBlockReason = "queue"
)

// ArchivePolicy describes snapshot-derived archive eligibility and confirmation requirements.
type ArchivePolicy struct {
	Revision             int64              `json:"Revision"`
	RequiresConfirmation bool               `json:"RequiresConfirmation"`
	BlockedBy            ArchiveBlockReason `json:"BlockedBy,omitempty"`
}

// ArchivePolicyInput holds the persisted session facts used to evaluate ArchivePolicy.
type ArchivePolicyInput struct {
	Revision            int64
	Status              SessionStatus
	QueuePaused         bool
	HasUncertain        bool
	HasLiveDialog       bool
	HasDispatching      bool
	HasQueuedMessage    bool
	HasNonRunnableQueue bool
	HasRunningSubagent  bool
}

// EvaluateArchivePolicy computes ArchivePolicy with strict blocking precedence:
// live dialog > active delivery > running session or subagent > runnable queued message.
// Historical uncertainty does not block archiving, but uncertainty or remaining
// non-runnable queued messages always require explicit confirmation.
func EvaluateArchivePolicy(in ArchivePolicyInput) ArchivePolicy {
	var blockedBy ArchiveBlockReason
	switch {
	case in.HasLiveDialog:
		blockedBy = ArchiveBlockReasonDialog
	case in.HasDispatching:
		blockedBy = ArchiveBlockReasonDelivery
	case in.Status == SessionStatusRunning ||
		in.Status == SessionStatusStopping ||
		in.Status == SessionStatusWaitingInput ||
		in.HasRunningSubagent:
		blockedBy = ArchiveBlockReasonRunning
	case !in.QueuePaused && in.HasQueuedMessage:
		blockedBy = ArchiveBlockReasonQueue
	}

	requiresConfirmation := in.HasUncertain ||
		in.HasNonRunnableQueue ||
		(in.QueuePaused && in.HasQueuedMessage)

	return ArchivePolicy{
		Revision:             in.Revision,
		RequiresConfirmation: requiresConfirmation,
		BlockedBy:            blockedBy,
	}
}

type SessionResultStatus string

const (
	SessionResultStatusCompleted SessionResultStatus = "completed"
	SessionResultStatusFailed    SessionResultStatus = "failed"
)

// SessionResultPreview is a bounded confirmed outcome preview of the latest root turn.
type SessionResultPreview struct {
	TurnID string              `json:"TurnID"`
	Status SessionResultStatus `json:"Status"`
	Text   string              `json:"Text"`
}
