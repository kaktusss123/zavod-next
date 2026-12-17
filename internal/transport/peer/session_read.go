package peer

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type readSessionMessagesReq struct {
	SessionID string                         `json:"sessionId"`
	Opts      domain.ReadSessionMessagesOpts `json:"opts"`
}

// ListSessions lists sessions on a capable online peer node.
func (h *Hub) ListSessions(
	ctx context.Context,
	nodeID string,
	filter domain.SessionListFilter,
) ([]domain.SessionSummary, error) {
	normFilter, err := filter.NormalizeAndValidate()
	if err != nil {
		return nil, err
	}
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return nil, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsSessionReadAPI {
		return nil, fmt.Errorf("%w: peer %q does not support session read API", domain.ErrUnsupportedCapability, nodeID)
	}
	var resp []domain.SessionSummary
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodListSessions, normFilter, nil, &resp); err != nil {
		return nil, err
	}
	if resp == nil {
		resp = []domain.SessionSummary{}
	}
	for i := range resp {
		resp[i].NodeID = nodeID
	}
	return resp, nil
}

// GetSessionDetail fetches single-session metadata, projects, redacted pending dialogs,
// queue count, and latest result preview from a capable online peer node.
func (h *Hub) GetSessionDetail(ctx context.Context, nodeID, sessionID string) (domain.SessionDetail, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.SessionDetail{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsSessionReadAPI {
		return domain.SessionDetail{}, fmt.Errorf("%w: peer %q does not support session read API", domain.ErrUnsupportedCapability, nodeID)
	}
	var resp domain.SessionDetail
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodGetSessionDetail, sessionIDReq{SessionID: sessionID}, nil, &resp); err != nil {
		return domain.SessionDetail{}, err
	}
	resp.NodeID = nodeID
	if resp.Projects == nil {
		resp.Projects = []domain.ProjectRef{}
	}
	if resp.PendingDialogs == nil {
		resp.PendingDialogs = []domain.Dialog{}
	}
	return resp, nil
}

// ReadSessionMessages reads a bounded, secret-redacted dialogue page from a capable online peer node.
func (h *Hub) ReadSessionMessages(
	ctx context.Context,
	nodeID, sessionID string,
	opts domain.ReadSessionMessagesOpts,
) (domain.SessionMessagesPage, error) {
	normOpts, err := opts.NormalizeAndValidate()
	if err != nil {
		return domain.SessionMessagesPage{}, err
	}
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.SessionMessagesPage{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsSessionReadAPI {
		return domain.SessionMessagesPage{}, fmt.Errorf("%w: peer %q does not support session read API", domain.ErrUnsupportedCapability, nodeID)
	}
	var resp domain.SessionMessagesPage
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodReadSessionMessages, readSessionMessagesReq{
		SessionID: sessionID,
		Opts:      normOpts,
	}, nil, &resp); err != nil {
		return domain.SessionMessagesPage{}, err
	}
	if resp.Messages == nil {
		resp.Messages = []domain.SessionDialogueEntry{}
	}
	return resp, nil
}
