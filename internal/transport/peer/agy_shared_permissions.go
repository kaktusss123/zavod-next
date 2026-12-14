package peer

import (
	"context"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (h *Hub) GetAgySharedPermissions(ctx context.Context, nodeID string) (domain.AgySharedPermissions, error) {
	return h.agySharedPermissionsRPC(ctx, nodeID, MethodGetAgySharedPermissions, nil)
}

func (h *Hub) UpdateAgySharedPermissions(ctx context.Context, nodeID string, req domain.UpdateAgySharedPermissionsRequest) (domain.AgySharedPermissions, error) {
	return h.agySharedPermissionsRPC(ctx, nodeID, MethodUpdateAgySharedPermissions, req)
}

func (h *Hub) agySharedPermissionsRPC(ctx context.Context, nodeID, method string, req any) (domain.AgySharedPermissions, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.AgySharedPermissions{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsAgySharedPermissions {
		return domain.AgySharedPermissions{}, domain.ErrUnsupportedCapability
	}
	var resp domain.AgySharedPermissions
	if err := h.callStrictRPCOnPeer(ctx, pc, method, req, nil, &resp); err != nil {
		return domain.AgySharedPermissions{}, err
	}
	return resp, nil
}
