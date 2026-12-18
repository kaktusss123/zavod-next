package peer

import (
	"context"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (h *Hub) SessionSchedules(ctx context.Context, nodeID, id string) (domain.SessionSchedules, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.SessionSchedules{}, domain.ErrNodeOffline
	}
	var state domain.SessionSchedules
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodSessionSchedules, sessionIDReq{SessionID: id}, nil, &state); err != nil {
		return domain.SessionSchedules{}, err
	}
	if state.NodeID != nodeID || state.SessionID != id || state.NodeEpoch != pc.nodeInfoSnapshot().NodeEpoch {
		return domain.SessionSchedules{}, domain.ErrConflict
	}
	return state, nil
}
