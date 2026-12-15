package peer

import (
	"context"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const methodAtlassian = "atlassian_settings"

func (h *Hub) ManageAtlassian(ctx context.Context, nodeID string, cmd domain.AtlassianCommand) ([]domain.AtlassianConnection, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return nil, domain.ErrNodeOffline
	}
	var connections []domain.AtlassianConnection
	if err := h.callStrictRPCOnPeer(ctx, pc, methodAtlassian, cmd, nil, &connections); err != nil {
		return nil, err
	}
	if connections == nil {
		return nil, domain.ErrPeerUncertain
	}
	return connections, nil
}
