package peer

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// ForkSession creates a forked session from a message anchor on a capable online peer node.
func (h *Hub) ForkSession(
	ctx context.Context,
	nodeID string,
	cmd domain.ForkSessionCmd,
) (domain.ForkSessionResult, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.ForkSessionResult{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsSessionFork {
		return domain.ForkSessionResult{}, fmt.Errorf("%w: peer %q does not support session fork", domain.ErrUnsupportedCapability, nodeID)
	}
	var resp domain.ForkSessionResult
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodForkSession, cmd, nil, &resp); err != nil {
		return domain.ForkSessionResult{}, err
	}
	return resp, nil
}
