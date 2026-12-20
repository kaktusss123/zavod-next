package engine

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.SessionReadService = (*Engine)(nil)

// ListSessions returns bounded session summaries matching filter for the local node.
func (e *Engine) ListSessions(ctx context.Context, filter domain.SessionListFilter) ([]domain.SessionSummary, error) {
	if e.sessionReadStore == nil {
		return nil, fmt.Errorf("%w: session read API is not supported", domain.ErrUnsupportedCapability)
	}
	items, err := e.sessionReadStore.ListSessions(ctx, filter)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].TitleGenerating = e.isTitleGenerating(items[i].ID)
	}
	return items, nil
}

// GetSessionDetail returns metadata, projects, redacted pending dialogs, queue count,
// latest confirmed result preview, and archive policy for one local session.
func (e *Engine) GetSessionDetail(ctx context.Context, sessionID string) (domain.SessionDetail, error) {
	if e.sessionReadStore == nil {
		return domain.SessionDetail{}, fmt.Errorf("%w: session read API is not supported", domain.ErrUnsupportedCapability)
	}
	detail, err := e.sessionReadStore.GetSessionDetail(ctx, sessionID)
	if err != nil {
		return domain.SessionDetail{}, err
	}
	detail.Session.SandboxRestartRequired = detail.Session.SandboxRestartRequired || e.isSandboxRestartRequired(sessionID)
	detail.Session.TitleGenerating = e.isTitleGenerating(sessionID)
	return detail, nil
}

// ReadSessionMessages returns a bounded, secret-redacted page of projected root-stream
// dialogue entries for one local session.
func (e *Engine) ReadSessionMessages(
	ctx context.Context,
	sessionID string,
	opts domain.ReadSessionMessagesOpts,
) (domain.SessionMessagesPage, error) {
	if e.sessionReadStore == nil {
		return domain.SessionMessagesPage{}, fmt.Errorf("%w: session read API is not supported", domain.ErrUnsupportedCapability)
	}
	return e.sessionReadStore.ReadSessionMessages(ctx, sessionID, opts)
}

// GetToolCallDetails returns full secret-redacted details for one historical tool call.
func (e *Engine) GetToolCallDetails(
	ctx context.Context,
	sessionID, streamID, turnID, toolCallID string,
) (domain.ToolCallDetails, error) {
	if e.sessionReadStore == nil {
		return domain.ToolCallDetails{}, fmt.Errorf("%w: session read API is not supported", domain.ErrUnsupportedCapability)
	}
	return e.sessionReadStore.GetToolCallDetails(ctx, sessionID, streamID, turnID, toolCallID)
}
