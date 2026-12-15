package peer

import (
	"context"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const methodAtlassian = "atlassian_settings"

func (h *Hub) ManageAtlassian(ctx context.Context, nodeID string, cmd domain.AtlassianCommand) (domain.AtlassianStatus, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.AtlassianStatus{}, domain.ErrNodeOffline
	}
	var status domain.AtlassianStatus
	if err := h.callStrictRPCOnPeer(ctx, pc, methodAtlassian, cmd, nil, &status); err != nil {
		return domain.AtlassianStatus{}, err
	}
	if status.Connections == nil {
		return domain.AtlassianStatus{}, domain.ErrPeerUncertain
	}
	return status, nil
}
