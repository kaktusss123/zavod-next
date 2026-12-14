package peer

import (
	"context"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type forgeStatusReq struct {
	Force bool `json:"force,omitempty"`
}

func (h *Hub) GetForgeStatus(ctx context.Context, nodeID string, force bool) (domain.NodeForgeStatus, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.NodeForgeStatus{}, domain.ErrNodeOffline
	}
	var resp domain.NodeForgeStatus
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodGetForgeStatus, forgeStatusReq{Force: force}, nil, &resp); err != nil {
		return domain.NodeForgeStatus{}, err
	}
	return normalizePeerForgeStatus(resp), nil
}

func (h *Hub) UpdateForgeConfig(ctx context.Context, nodeID string, cfg domain.NodeForgeConfig) (domain.NodeForgeStatus, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.NodeForgeStatus{}, domain.ErrNodeOffline
	}
	var resp domain.NodeForgeStatus
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodUpdateForgeConfig, cfg, nil, &resp); err != nil {
		return domain.NodeForgeStatus{}, err
	}
	return normalizePeerForgeStatus(resp), nil
}

func (h *Hub) LoginForgeHost(ctx context.Context, nodeID string, cmd domain.ForgeAuthLoginCmd) (domain.NodeForgeStatus, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.NodeForgeStatus{}, domain.ErrNodeOffline
	}
	var resp domain.NodeForgeStatus
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodLoginForgeHost, cmd, nil, &resp); err != nil {
		return domain.NodeForgeStatus{}, err
	}
	return normalizePeerForgeStatus(resp), nil
}

func (h *Hub) LogoutForgeHost(ctx context.Context, nodeID string, cmd domain.ForgeAuthLogoutCmd) (domain.NodeForgeStatus, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.NodeForgeStatus{}, domain.ErrNodeOffline
	}
	var resp domain.NodeForgeStatus
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodLogoutForgeHost, cmd, nil, &resp); err != nil {
		return domain.NodeForgeStatus{}, err
	}
	return normalizePeerForgeStatus(resp), nil
}

func (h *Hub) RefreshSessionChangeRequests(ctx context.Context, nodeID, sessionID string) ([]domain.ChangeRequest, error) {
	return h.sessionChangeRequestsRPC(ctx, nodeID, MethodRefreshSessionCRQs, sessionIDReq{SessionID: sessionID})
}

type setSessionCRQLinkReq struct {
	SessionID string `json:"sessionId"`
	URL       string `json:"url"`
	Linked    *bool  `json:"linked"`
}

func (h *Hub) SetSessionChangeRequestLink(ctx context.Context, nodeID, sessionID, url string, linked bool) ([]domain.ChangeRequest, error) {
	return h.sessionChangeRequestsRPC(ctx, nodeID, MethodSetSessionCRQLink, setSessionCRQLinkReq{
		SessionID: sessionID, URL: url, Linked: &linked,
	})
}

func (h *Hub) sessionChangeRequestsRPC(ctx context.Context, nodeID, method string, req any) ([]domain.ChangeRequest, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return nil, domain.ErrNodeOffline
	}
	var resp []domain.ChangeRequest
	if err := h.callStrictRPCOnPeer(ctx, pc, method, req, nil, &resp); err != nil {
		return nil, err
	}
	if resp == nil {
		resp = []domain.ChangeRequest{}
	}
	return resp, nil
}

func normalizePeerForgeStatus(s domain.NodeForgeStatus) domain.NodeForgeStatus {
	if s.Providers == nil {
		s.Providers = []domain.ForgeProviderStatus{}
	}
	for i := range s.Providers {
		if s.Providers[i].Hosts == nil {
			s.Providers[i].Hosts = []domain.ForgeHostStatus{}
		}
	}
	return s
}
