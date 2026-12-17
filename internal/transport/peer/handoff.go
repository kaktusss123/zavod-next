package peer

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// HandoffSession switches a session's active harness in place on a capable online peer node.
func (h *Hub) HandoffSession(
	ctx context.Context,
	nodeID string,
	cmd domain.HandoffSessionCmd,
) (domain.HandoffSessionResult, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.HandoffSessionResult{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsSessionHandoff {
		return domain.HandoffSessionResult{}, fmt.Errorf("%w: peer %q does not support session handoff", domain.ErrUnsupportedCapability, nodeID)
	}
	var resp domain.HandoffSessionResult
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodHandoffSession, cmd, nil, &resp); err != nil {
		return domain.HandoffSessionResult{}, err
	}
	return resp, nil
}
