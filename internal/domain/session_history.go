package domain

import (
	"context"
	"time"
)

// SessionHistoryPage belongs to a single consistent read. The first page carries
// an authoritative session baseline, and later pages contain the baseline's
// collections and journal entries in order. The receiver commits Seq at Done.
type SessionHistoryPage struct {
	NodeEpoch     string          `json:"nodeEpoch"`
	ServerTime    *time.Time      `json:"serverTime,omitempty"`
	BaseSeq       int64           `json:"baseSeq"`
	Seq           int64           `json:"seq"`
	Index         int64           `json:"index"`
	Done          bool            `json:"done,omitempty"`
	Session       *Session        `json:"session,omitempty"`
	PreviewEvents []StreamEvent   `json:"previewEvents,omitempty"`
	Streams       []Stream        `json:"streams,omitempty"`
	Events        []StreamEvent   `json:"events,omitempty"`
	Queue         []QueuedMessage `json:"queue,omitempty"`
	Dialogs       []Dialog        `json:"dialogs,omitempty"`
	Projects      []ProjectRef    `json:"projects,omitempty"`
}

// SessionHistoryOpts controls optional wire-level compaction during session
// history replay.
type SessionHistoryOpts struct {
	// DeferToolBodies allows omitting heavy tool_call bodies (output, large or
	// bash rawArguments, and long summaries) while marking affected entries
	// with DetailsDeferred so the client can hydrate them on demand.
	DeferToolBodies bool `json:"deferToolBodies,omitempty"`
}

// SessionHistorySource sends acknowledged initial pages before returning the
// live subscription. The send context also ends when the session is deleted,
// so a receiver can stop waiting for credit immediately.
type SessionHistorySource interface {
	StreamSessionHistory(ctx context.Context, sessionID, afterEpoch string, afterSeq int64, opts SessionHistoryOpts, send func(context.Context, SessionHistoryPage) error) (SessionSubscription, error)
}

// SessionHistoryReader reads a consistent baseline and event suffix at the same
// sequence cut. It sends the baseline first and returns after the last data page.
// Each page is handed off to the receiver and must not be mutated or reused.
type SessionHistoryReader interface {
	ReadSessionHistory(ctx context.Context, sessionID, afterEpoch string, afterSeq int64, opts SessionHistoryOpts, send func(SessionHistoryPage) error) error
}
