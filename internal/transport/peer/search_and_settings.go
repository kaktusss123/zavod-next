package peer

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type searchSessionsReq struct {
	Query           string `json:"query"`
	Limit           int    `json:"limit"`
	IncludeArchived bool   `json:"includeArchived"`
}

// SearchSessions executes full-text search on a capable online peer.
func (h *Hub) SearchSessions(
	ctx context.Context,
	nodeID, query string,
	limit int,
	includeArchived bool,
) (domain.SessionSearchResult, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.SessionSearchResult{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsServerSearch {
		return domain.SessionSearchResult{}, fmt.Errorf("%w: peer %q does not support server search", domain.ErrUnsupportedCapability, nodeID)
	}
	var resp domain.SessionSearchResult
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodSearchSessions, searchSessionsReq{
		Query:           query,
		Limit:           limit,
		IncludeArchived: includeArchived,
	}, nil, &resp); err != nil {
		return domain.SessionSearchResult{}, err
	}
	if resp.Hits == nil {
		resp.Hits = []domain.SessionSearchHit{}
	}
	for i := range resp.Hits {
		resp.Hits[i].NodeID = nodeID
	}
	return resp, nil
}

// GetNodeSettings reads versioned settings from a capable online peer.
func (h *Hub) GetNodeSettings(ctx context.Context, nodeID string) (domain.NodeSettingsState, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.NodeSettingsState{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsNodeSettings {
		return domain.NodeSettingsState{}, fmt.Errorf("%w: peer %q does not support node settings", domain.ErrUnsupportedCapability, nodeID)
	}
	var resp domain.NodeSettingsState
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodGetNodeSettings, nil, nil, &resp); err != nil {
		return domain.NodeSettingsState{}, err
	}
	return resp, nil
}

// UpdateNodeSettings updates versioned settings on a capable online peer.
func (h *Hub) UpdateNodeSettings(
	ctx context.Context,
	nodeID string,
	req domain.UpdateNodeSettingsRequest,
) (domain.NodeSettingsState, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.NodeSettingsState{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsNodeSettings {
		return domain.NodeSettingsState{}, fmt.Errorf("%w: peer %q does not support node settings", domain.ErrUnsupportedCapability, nodeID)
	}
	var resp domain.NodeSettingsState
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodUpdateNodeSettings, req, nil, &resp); err != nil {
		return domain.NodeSettingsState{}, err
	}
	h.refreshPeerNodeInfoBestEffort(ctx, pc)
	return resp, nil
}

// RegenerateSessionTitle asks a capable online peer to regenerate a session's title.
func (h *Hub) RegenerateSessionTitle(ctx context.Context, nodeID, sessionID string) (domain.Session, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.Session{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsNodeSettings {
		return domain.Session{}, fmt.Errorf("%w: peer %q does not support title regeneration", domain.ErrUnsupportedCapability, nodeID)
	}
	var resp domain.Session
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodRegenerateSessionTitle, sessionIDReq{SessionID: sessionID}, nil, &resp); err != nil {
		return domain.Session{}, err
	}
	return resp, nil
}
