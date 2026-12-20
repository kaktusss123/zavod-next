package domain

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const (
	DefaultSessionListLimit     = 50
	MaxSessionListLimit         = 200
	DefaultSessionMessagesTail  = 20
	DefaultSessionMessagesLimit = 50
	MaxSessionMessagesLimit     = 100
	MaxDialogueTextRunes        = 32000
	MaxDialogueToolSummaryRunes = 500
	MaxDialogueToolOutputRunes  = 4000
	MaxDialogueToolErrorRunes   = 1000
)

// SessionListFilter is the shared query for REST and MCP. Its JSON form is
// also the peer request body. Older nodes may ignore fields they don't know.
type SessionListFilter struct {
	Status           string `json:"status,omitempty"`
	IncludeArchived  bool   `json:"includeArchived,omitempty"`
	IncludeSubagents bool   `json:"includeSubagents,omitempty"`
	ParentSessionID  string `json:"parentSessionId,omitempty"`
	Query            string `json:"query,omitempty"`
	Limit            int    `json:"limit,omitempty"`
}

// NormalizeAndValidate trims fields, validates status/limit bounds, and clamps Limit.
func (f SessionListFilter) NormalizeAndValidate() (SessionListFilter, error) {
	out := SessionListFilter{
		Status:           strings.TrimSpace(strings.ToLower(f.Status)),
		IncludeArchived:  f.IncludeArchived,
		IncludeSubagents: f.IncludeSubagents,
		ParentSessionID:  strings.TrimSpace(f.ParentSessionID),
		Query:            strings.TrimSpace(f.Query),
		Limit:            f.Limit,
	}
	if out.Status != "" {
		switch SessionStatus(out.Status) {
		case SessionStatusIdle,
			SessionStatusRunning,
			SessionStatusStopping,
			SessionStatusWaitingInput,
			SessionStatusInterrupted,
			SessionStatusError:
		default:
			return SessionListFilter{}, fmt.Errorf("%w: unsupported status filter %q", ErrBadRequest, f.Status)
		}
	}
	if out.Limit < 0 {
		return SessionListFilter{}, fmt.Errorf("%w: limit must be non-negative", ErrBadRequest)
	}
	if out.Limit == 0 {
		out.Limit = DefaultSessionListLimit
	}
	if out.Limit > MaxSessionListLimit {
		out.Limit = MaxSessionListLimit
	}
	return out, nil
}

// SessionDetail holds structured metadata, projects, redacted pending dialogs,
// queue count, latest confirmed result preview, and archive policy for one session.
type SessionDetail struct {
	NodeID         string                `json:"nodeId"`
	NodeEpoch      string                `json:"nodeEpoch"`
	Session        Session               `json:"session"`
	Projects       []ProjectRef          `json:"projects"`
	PendingDialogs []Dialog              `json:"pendingDialogs"`
	QueuedCount    int                   `json:"queuedCount"`
	Result         *SessionResultPreview `json:"result,omitempty"`
	Archive        *ArchivePolicy        `json:"archive,omitempty"`
}

// ReadSessionMessagesOpts configures projected root-stream dialogue reads.
// Its JSON form travels in the opts field of the peer request.
// AfterSeq (forward cursor, including 0 to read from the beginning) and Tail (recent suffix) are mutually exclusive.
type ReadSessionMessagesOpts struct {
	AfterSeq     *int64 `json:"afterSeq,omitempty"`
	Tail         int    `json:"tail,omitempty"`
	IncludeTools bool   `json:"includeTools,omitempty"`
	Limit        int    `json:"limit,omitempty"`
}

// NormalizeAndValidate validates cursor/tail bounds and applies canonical defaults.
func (o ReadSessionMessagesOpts) NormalizeAndValidate() (ReadSessionMessagesOpts, error) {
	if o.AfterSeq != nil && *o.AfterSeq < 0 {
		return ReadSessionMessagesOpts{}, fmt.Errorf("%w: afterSeq must be non-negative", ErrBadRequest)
	}
	if o.Tail < 0 {
		return ReadSessionMessagesOpts{}, fmt.Errorf("%w: tail must be non-negative", ErrBadRequest)
	}
	if o.Limit < 0 {
		return ReadSessionMessagesOpts{}, fmt.Errorf("%w: limit must be non-negative", ErrBadRequest)
	}
	if o.AfterSeq != nil && o.Tail > 0 {
		return ReadSessionMessagesOpts{}, fmt.Errorf("%w: afterSeq and tail are mutually exclusive", ErrBadRequest)
	}
	out := o
	if o.AfterSeq != nil {
		seq := *o.AfterSeq
		out.AfterSeq = &seq
		if out.Limit == 0 {
			out.Limit = DefaultSessionMessagesLimit
		}
		if out.Limit > MaxSessionMessagesLimit {
			out.Limit = MaxSessionMessagesLimit
		}
		return out, nil
	}
	if out.Tail == 0 {
		if out.Limit > 0 {
			out.Tail = out.Limit
		} else {
			out.Tail = DefaultSessionMessagesTail
		}
	}
	if out.Tail > MaxSessionMessagesLimit {
		out.Tail = MaxSessionMessagesLimit
	}
	out.Limit = out.Tail
	return out, nil
}

const (
	DialogueEntryKindMessage  = "message"
	DialogueEntryKindToolCall = "tool_call"
)

// DialogueToolCall is a compact, secret-redacted projection of a root-stream tool call.
type DialogueToolCall struct {
	ToolCallID      string           `json:"toolCallId"`
	Name            string           `json:"name"`
	Category        ToolCallCategory `json:"category,omitempty"`
	Status          ToolCallStatus   `json:"status"`
	Summary         string           `json:"summary,omitempty"`
	Output          string           `json:"output,omitempty"`
	OutputTruncated bool             `json:"outputTruncated,omitempty"`
	Error           string           `json:"error,omitempty"`
	Redacted        bool             `json:"redacted,omitempty"`
}

// SessionDialogueEntry is a single projected root-stream message or tool call summary.
type SessionDialogueEntry struct {
	Seq           int64             `json:"seq"`
	TurnID        string            `json:"turnId,omitempty"`
	Kind          string            `json:"kind"`
	Role          string            `json:"role,omitempty"`
	Phase         MessagePhase      `json:"phase,omitempty"`
	Text          string            `json:"text,omitempty"`
	TextTruncated bool              `json:"textTruncated,omitempty"`
	Attachments   []string          `json:"attachments,omitempty"`
	ToolCall      *DialogueToolCall `json:"toolCall,omitempty"`
	CreatedAt     time.Time         `json:"createdAt"`
}

// SessionMessagesPage is a bounded, monotonically ordered slice of projected dialogue entries.
type SessionMessagesPage struct {
	SessionID    string                 `json:"sessionId"`
	NodeEpoch    string                 `json:"nodeEpoch"`
	LastSeq      int64                  `json:"lastSeq"`
	Messages     []SessionDialogueEntry `json:"messages"`
	HasMore      bool                   `json:"hasMore"`
	NextAfterSeq int64                  `json:"nextAfterSeq"`
}

// SessionReadStore is an optional Store port for programmatic session listing,
// single-session detail, and projected dialogue reads.
type SessionReadStore interface {
	ListSessions(ctx context.Context, filter SessionListFilter) ([]SessionSummary, error)
	GetSessionDetail(ctx context.Context, sessionID string) (SessionDetail, error)
	ReadSessionMessages(ctx context.Context, sessionID string, opts ReadSessionMessagesOpts) (SessionMessagesPage, error)
	GetToolCallDetails(ctx context.Context, sessionID, streamID, turnID, toolCallID string) (ToolCallDetails, error)
}

// SessionReadService is an optional EngineService port exposing programmatic
// session read queries on the owning node.
type SessionReadService interface {
	ListSessions(ctx context.Context, filter SessionListFilter) ([]SessionSummary, error)
	GetSessionDetail(ctx context.Context, sessionID string) (SessionDetail, error)
	ReadSessionMessages(ctx context.Context, sessionID string, opts ReadSessionMessagesOpts) (SessionMessagesPage, error)
	GetToolCallDetails(ctx context.Context, sessionID, streamID, turnID, toolCallID string) (ToolCallDetails, error)
}
