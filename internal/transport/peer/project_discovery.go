package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const cloneProjectPeerRPCTimeout = 130 * time.Second

func (h *Hub) getProjectDiscoveryPeer(nodeID string) (*peerConn, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return nil, domain.ErrNodeOffline
	}
	if !pc.supportsProjectDiscovery() {
		return nil, fmt.Errorf("%w: peer %q does not support project discovery", domain.ErrUnsupportedCapability, nodeID)
	}
	return pc, nil
}

// GetProjectCatalog fetches recent projects, depth-1 discovered projects, and quick roots from an online peer.
func (h *Hub) GetProjectCatalog(ctx context.Context, nodeID string) (domain.ProjectCatalog, error) {
	pc, err := h.getProjectDiscoveryPeer(nodeID)
	if err != nil {
		return domain.ProjectCatalog{}, err
	}
	var resp domain.ProjectCatalog
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodGetProjectCatalog, nil, nil, &resp); err != nil {
		return domain.ProjectCatalog{}, err
	}
	if resp.Recent == nil || resp.Discovered == nil || resp.Roots == nil {
		return domain.ProjectCatalog{}, fmt.Errorf("%w: peer returned invalid project catalog response", domain.ErrPeerUncertain)
	}
	return resp, nil
}

// ListDirectories fetches a single-level read-only directory listing from an online peer.
func (h *Hub) ListDirectories(ctx context.Context, nodeID, rawPath string, includeHidden bool) (domain.DirectoryListing, error) {
	pc, err := h.getProjectDiscoveryPeer(nodeID)
	if err != nil {
		return domain.DirectoryListing{}, err
	}
	var resp domain.DirectoryListing
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodListDirectories, listDirectoriesReq{
		Path:          rawPath,
		IncludeHidden: includeHidden,
	}, nil, &resp); err != nil {
		return domain.DirectoryListing{}, err
	}
	if resp.CurrentPath == "" || resp.Entries == nil {
		return domain.DirectoryListing{}, fmt.Errorf("%w: peer returned invalid directory listing response", domain.ErrPeerUncertain)
	}
	return resp, nil
}

func (h *Hub) ProjectBranches(ctx context.Context, nodeID, path string) (domain.ProjectBranches, error) {
	pc, err := h.getProjectDiscoveryPeer(nodeID)
	if err != nil {
		return domain.ProjectBranches{}, err
	}
	var result domain.ProjectBranches
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodGetProjectBranches, path, nil, &result); err != nil {
		return domain.ProjectBranches{}, err
	}
	if result.Kind == "" || result.Branches == nil {
		return domain.ProjectBranches{}, fmt.Errorf("%w: invalid project branches response", domain.ErrPeerUncertain)
	}
	return result, nil
}

// CloneProject clones a remote git repository on an online peer.
func (h *Hub) CloneProject(ctx context.Context, nodeID string, req domain.CloneProjectRequest) (domain.ProjectCatalogEntry, error) {
	pc, err := h.getProjectDiscoveryPeer(nodeID)
	if err != nil {
		return domain.ProjectCatalogEntry{}, err
	}
	timeout := max(h.rpcTimeout, cloneProjectPeerRPCTimeout)
	payload, err := h.callRPCRawWithTimeout(ctx, pc, timeout, MethodCloneProject, req, nil)
	if err != nil {
		return domain.ProjectCatalogEntry{}, err
	}
	if len(bytes.TrimSpace(payload)) == 0 {
		return domain.ProjectCatalogEntry{}, fmt.Errorf("%w: empty rpc response for %s", domain.ErrPeerUncertain, MethodCloneProject)
	}
	var resp domain.ProjectCatalogEntry
	if err := json.Unmarshal(payload, &resp); err != nil {
		return domain.ProjectCatalogEntry{}, fmt.Errorf("%w: decode rpc response %s: %w", domain.ErrPeerUncertain, MethodCloneProject, err)
	}
	if resp.Path == "" {
		return domain.ProjectCatalogEntry{}, fmt.Errorf("%w: peer returned invalid clone project response", domain.ErrPeerUncertain)
	}
	return resp, nil
}
