package peer

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// GetUpdateStatus reads the current software update status from a capable online peer.
func (h *Hub) GetUpdateStatus(ctx context.Context, nodeID string) (domain.NodeUpdateStatus, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.NodeUpdateStatus{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsUpdates {
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: peer %q does not support updates", domain.ErrUnsupportedCapability, nodeID)
	}
	var resp domain.NodeUpdateStatus
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodGetUpdateStatus, nil, nil, &resp); err != nil {
		return domain.NodeUpdateStatus{}, err
	}
	return resp, nil
}

// CheckForUpdates triggers an on-demand update check on a capable online peer.
func (h *Hub) CheckForUpdates(ctx context.Context, nodeID string) (domain.NodeUpdateStatus, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.NodeUpdateStatus{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsUpdates {
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: peer %q does not support updates", domain.ErrUnsupportedCapability, nodeID)
	}
	var resp domain.NodeUpdateStatus
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodCheckUpdates, nil, nil, &resp); err != nil {
		return domain.NodeUpdateStatus{}, err
	}
	return resp, nil
}

type setUpdateChannelReq struct {
	Channel domain.UpdateChannel `json:"channel"`
}

// SetUpdateChannel persists a new release channel on a capable online peer and checks it.
func (h *Hub) SetUpdateChannel(ctx context.Context, nodeID string, channel domain.UpdateChannel) (domain.NodeUpdateStatus, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.NodeUpdateStatus{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsUpdates {
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: peer %q does not support updates", domain.ErrUnsupportedCapability, nodeID)
	}
	var resp domain.NodeUpdateStatus
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodSetUpdateChannel, setUpdateChannelReq{Channel: channel}, nil, &resp); err != nil {
		return domain.NodeUpdateStatus{}, err
	}
	return resp, nil
}

// ApplyUpdate starts applying an available update on a capable online peer.
func (h *Hub) ApplyUpdate(ctx context.Context, nodeID string, opts domain.ApplyUpdateOptions) (domain.NodeUpdateStatus, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.NodeUpdateStatus{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsUpdates {
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: peer %q does not support updates", domain.ErrUnsupportedCapability, nodeID)
	}
	var payload any
	if opts.AllowDowngrade {
		payload = opts
	}
	var resp domain.NodeUpdateStatus
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodApplyUpdate, payload, nil, &resp); err != nil {
		return domain.NodeUpdateStatus{}, err
	}
	return resp, nil
}
