package peer

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	peerCatalogQueryTimeout   = 3 * time.Second
	peerCatalogRefreshTimeout = 15 * time.Second
)

// ListPeerCatalogs refreshes probe results for the REST picker. Subscribing
// to shell events must never wait for another node's CLI checks.
func (h *Hub) ListPeerCatalogs(ctx context.Context) ([]domain.NodeInfo, error) {
	return h.listPeerCatalogs(ctx, false)
}

// RefreshPeerCatalogs forces online peers to re-probe live harness capabilities
// (bypassing cache TTL) and persists updated catalogs in Hub state.
func (h *Hub) RefreshPeerCatalogs(ctx context.Context) ([]domain.NodeInfo, error) {
	return h.listPeerCatalogs(ctx, true)
}

func (h *Hub) listPeerCatalogs(ctx context.Context, refresh bool) ([]domain.NodeInfo, error) {
	nodes, err := h.ListPeerNodes(ctx)
	if err != nil {
		return nil, err
	}
	timeout := peerCatalogQueryTimeout
	var payload any
	if refresh {
		timeout = peerCatalogRefreshTimeout
		payload = nodeInfoReq{Refresh: true}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var wg sync.WaitGroup
	for i, node := range nodes {
		if node.State != domain.NodeStateOnline || (!refresh && !slices.ContainsFunc(node.Capabilities, func(c domain.Capabilities) bool {
			return c.Availability != ""
		})) {
			continue
		}
		pc, ok := h.getPeer(node.NodeID)
		if !ok {
			continue
		}
		wg.Go(func() {
			// A late reply cannot replace the cache from a newer handshake
			// or configuration change. On failure keep the advertised catalog.
			var fresh domain.NodeInfo
			if err := h.callStrictRPCOnPeer(ctx, pc, MethodNodeInfo, payload, nil, &fresh); err != nil {
				return
			}
			if fresh.NodeEpoch != node.NodeEpoch {
				return
			}
			h.mu.Lock()
			if confirmedPeerLocked(h.peers[node.NodeID]) == pc {
				updated := pc.updateNodeInfo(fresh)
				h.lastInfo[node.NodeID] = updated
				if fresh.Capabilities != nil {
					nodes[i].Capabilities = updated.Capabilities
				}
				nodes[i].AutoRenameEnabled = updated.AutoRenameEnabled
				nodes[i].NewSessionDefaults = updated.NewSessionDefaults
				nodes[i].Workspace = updated.Workspace.Clone()
				nodes[i].DisplayName = updated.DisplayName
				nodes[i].Icon = updated.Icon
				nodes[i].Color = updated.Color
				if updated.Platform != "" {
					nodes[i].Platform = updated.Platform
				}
			}
			h.mu.Unlock()
		})
	}
	wg.Wait()
	return nodes, nil
}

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
	state, err := normalizePeerHarnessLaunchState(resp)
	if err != nil {
		return domain.NodeHarnessLaunchState{}, err
	}
	h.refreshPeerNodeInfoBestEffort(ctx, pc)
	return state, nil
}

func (h *Hub) refreshPeerNodeInfoBestEffort(ctx context.Context, pc *peerConn) {
	if pc == nil || ctx.Err() != nil {
		return
	}
	var fresh domain.NodeInfo
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodNodeInfo, nil, nil, &fresh); err != nil {
		return
	}
	h.mu.Lock()
	if h.peers[pc.peerID] == pc {
		h.lastInfo[pc.peerID] = pc.updateNodeInfo(fresh)
	}
	h.mu.Unlock()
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
