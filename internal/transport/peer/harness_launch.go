package peer

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// GetHarnessLaunchConfig reads the per-harness launch wrapper and env overrides
// configured on an online peer node.
func (h *Hub) GetHarnessLaunchConfig(ctx context.Context, nodeID string) (domain.NodeHarnessLaunchState, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.NodeHarnessLaunchState{}, domain.ErrNodeOffline
	}
	var resp domain.NodeHarnessLaunchState
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodGetHarnessLaunchConfig, nil, nil, &resp); err != nil {
		return domain.NodeHarnessLaunchState{}, err
	}
	return normalizePeerHarnessLaunchState(resp)
}

// SetHarnessLaunchConfig updates the per-harness launch wrapper and env overrides
// configured on an online peer node.
func (h *Hub) SetHarnessLaunchConfig(
	ctx context.Context,
	nodeID string,
	cfg domain.NodeHarnessLaunchConfig,
) (domain.NodeHarnessLaunchState, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.NodeHarnessLaunchState{}, domain.ErrNodeOffline
	}
	var resp domain.NodeHarnessLaunchState
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodSetHarnessLaunchConfig, cfg, nil, &resp); err != nil {
		return domain.NodeHarnessLaunchState{}, err
	}
	return normalizePeerHarnessLaunchState(resp)
}

func normalizePeerHarnessLaunchState(resp domain.NodeHarnessLaunchState) (domain.NodeHarnessLaunchState, error) {
	if resp.Harnesses == nil {
		return domain.NodeHarnessLaunchState{}, fmt.Errorf("%w: peer returned invalid harness launch config response", domain.ErrPeerUncertain)
	}
	for i := range resp.Harnesses {
		if resp.Harnesses[i].Command == nil {
			resp.Harnesses[i].Command = []string{}
		}
		if resp.Harnesses[i].Env == nil {
			resp.Harnesses[i].Env = map[string]string{}
		}
	}
	return resp, nil
}
