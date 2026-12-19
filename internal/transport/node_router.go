package transport

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

// NodeRouter routes session read and control operations across the local EngineService
// and connected remote peers via PeerHub. Empty nodeID, "local", and the local node's
// own ID always resolve to the local engine.
type NodeRouter struct {
	engine domain.EngineService
	peers  *peer.Hub
}

// NewNodeRouter constructs a NodeRouter backed by local engine and optional PeerHub.
func NewNodeRouter(engine domain.EngineService, peers *peer.Hub) *NodeRouter {
	return &NodeRouter{
		engine: engine,
		peers:  peers,
	}
}

// OwnSchedules never resolves a peer, even when the local node is a hub.
func (r *NodeRouter) OwnSchedules(ctx context.Context, id string, change *domain.ScheduleChange) (domain.SessionSchedules, error) {
	svc, ok := r.engine.(domain.OwnScheduleService)
	if !ok {
		return domain.SessionSchedules{}, domain.ErrUnsupportedCapability
	}
	return svc.OwnSchedules(ctx, id, change)
}

func (r *NodeRouter) localNodeID(ctx context.Context) (string, error) {
	if r == nil || r.engine == nil {
		return "", fmt.Errorf("%w: engine is not configured", domain.ErrBadRequest)
	}
	if metaProvider, ok := r.engine.(interface {
		NodeMeta(context.Context) (domain.NodeMeta, error)
	}); ok {
		meta, err := metaProvider.NodeMeta(ctx)
		if err != nil {
			return "", err
		}
		return meta.NodeID, nil
	}
	info, err := r.engine.NodeInfo(ctx)
	if err != nil {
		return "", err
	}
	return info.NodeID, nil
}

// ResolveNodeID returns the canonical nodeID and whether it addresses the local node.
func (r *NodeRouter) ResolveNodeID(ctx context.Context, nodeID string) (string, bool, error) {
	localID, err := r.localNodeID(ctx)
	if err != nil {
		return "", false, err
	}
	trimmed := strings.TrimSpace(nodeID)
	if trimmed == "" || trimmed == "local" || trimmed == localID {
		return localID, true, nil
	}
	return trimmed, false, nil
}

func (r *NodeRouter) requirePeers() (*peer.Hub, error) {
	if r == nil || r.peers == nil {
		return nil, domain.ErrNodeOffline
	}
	return r.peers, nil
}

// ListNodes returns the local node ID and merged local + peer NodeInfo snapshots.
func (r *NodeRouter) ListNodes(ctx context.Context, refresh bool) (string, []domain.NodeInfo, error) {
	if r == nil || r.engine == nil {
		return "", nil, fmt.Errorf("%w: engine is not configured", domain.ErrBadRequest)
	}
	fetchLocal := func() (domain.NodeInfo, error) {
		if refresh {
			if svc, ok := r.engine.(domain.NodeCapabilitiesService); ok {
				return svc.RefreshNodeInfo(ctx)
			}
		}
		return r.engine.NodeInfo(ctx)
	}
	fetchPeers := func() ([]domain.NodeInfo, error) {
		if r.peers == nil {
			return nil, nil
		}
		if refresh {
			return r.peers.RefreshPeerCatalogs(ctx)
		}
		return r.peers.ListPeerCatalogs(ctx)
	}

	var (
		local     domain.NodeInfo
		localErr  error
		peerNodes []domain.NodeInfo
		peerErr   error
	)
	if r.peers != nil {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			local, localErr = fetchLocal()
		}()
		go func() {
			defer wg.Done()
			peerNodes, peerErr = fetchPeers()
		}()
		wg.Wait()
	} else {
		local, localErr = fetchLocal()
	}
	if localErr != nil {
		return "", nil, localErr
	}
	if peerErr != nil {
		return "", nil, peerErr
	}

	return local.NodeID, mergeLocalAndPeerNodes(local, peerNodes), nil
}

// ListKnownNodes returns the local node ID and lightweight local + peer NodeInfo
// snapshots from memory without invoking local driver probes or peer MethodNodeInfo RPCs.
func (r *NodeRouter) ListKnownNodes(ctx context.Context) (string, []domain.NodeInfo, error) {
	if r == nil || r.engine == nil {
		return "", nil, fmt.Errorf("%w: engine is not configured", domain.ErrBadRequest)
	}
	var (
		local domain.NodeInfo
		err   error
	)
	if identityProvider, ok := r.engine.(interface {
		NodeIdentity(context.Context) (domain.NodeInfo, error)
	}); ok {
		local, err = identityProvider.NodeIdentity(ctx)
	} else {
		local, err = r.engine.NodeInfo(ctx)
	}
	if err != nil {
		return "", nil, err
	}

	var peerNodes []domain.NodeInfo
	if r.peers != nil {
		peerNodes, err = r.peers.ListPeerNodes(ctx)
		if err != nil {
			return "", nil, err
		}
	}
	return local.NodeID, mergeLocalAndPeerNodes(local, peerNodes), nil
}

func mergeLocalAndPeerNodes(local domain.NodeInfo, peerNodes []domain.NodeInfo) []domain.NodeInfo {
	nodes := make([]domain.NodeInfo, 0, 1+len(peerNodes))
	nodes = append(nodes, local)
	for _, pn := range peerNodes {
		if pn.NodeID == local.NodeID {
			continue
		}
		nodes = append(nodes, pn)
	}
	return nodes
}

func (r *NodeRouter) ListProjectPaths(ctx context.Context, nodeID string) ([]string, error) {
	ctx = domain.AgentContext(ctx)
	targetID, isLocal, err := r.ResolveNodeID(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if isLocal {
		return r.engine.ListProjectPaths(ctx)
	}
	peers, err := r.requirePeers()
	if err != nil {
		return nil, err
	}
	return peers.ListProjectPaths(ctx, targetID)
}

func (r *NodeRouter) ListSessions(
	ctx context.Context,
	nodeID string,
	filter domain.SessionListFilter,
) ([]domain.SessionSummary, error) {
	ctx = domain.AgentContext(ctx)
	targetID, isLocal, err := r.ResolveNodeID(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if isLocal {
		svc, ok := r.engine.(domain.SessionReadService)
		if !ok {
			return nil, fmt.Errorf("%w: session read API is not supported", domain.ErrUnsupportedCapability)
		}
		return svc.ListSessions(ctx, filter)
	}
	peers, err := r.requirePeers()
	if err != nil {
		return nil, err
	}
	return peers.ListSessions(ctx, targetID, filter)
}

func (r *NodeRouter) GetSessionDetail(ctx context.Context, nodeID, sessionID string) (domain.SessionDetail, error) {
	ctx = domain.AgentContext(ctx)
	targetID, isLocal, err := r.ResolveNodeID(ctx, nodeID)
	if err != nil {
		return domain.SessionDetail{}, err
	}
	if isLocal {
		svc, ok := r.engine.(domain.SessionReadService)
		if !ok {
			return domain.SessionDetail{}, fmt.Errorf("%w: session read API is not supported", domain.ErrUnsupportedCapability)
		}
		return svc.GetSessionDetail(ctx, sessionID)
	}
	peers, err := r.requirePeers()
	if err != nil {
		return domain.SessionDetail{}, err
	}
	return peers.GetSessionDetail(ctx, targetID, sessionID)
}

func (r *NodeRouter) ReadSessionMessages(
	ctx context.Context,
	nodeID, sessionID string,
	opts domain.ReadSessionMessagesOpts,
) (domain.SessionMessagesPage, error) {
	ctx = domain.AgentContext(ctx)
	targetID, isLocal, err := r.ResolveNodeID(ctx, nodeID)
	if err != nil {
		return domain.SessionMessagesPage{}, err
	}
	if isLocal {
		svc, ok := r.engine.(domain.SessionReadService)
		if !ok {
			return domain.SessionMessagesPage{}, fmt.Errorf("%w: session read API is not supported", domain.ErrUnsupportedCapability)
		}
		return svc.ReadSessionMessages(ctx, sessionID, opts)
	}
	peers, err := r.requirePeers()
	if err != nil {
		return domain.SessionMessagesPage{}, err
	}
	return peers.ReadSessionMessages(ctx, targetID, sessionID, opts)
}

func (r *NodeRouter) CreateSession(
	ctx context.Context,
	nodeID string,
	cmd domain.CreateSessionCmd,
) (domain.CreateSessionResult, error) {
	ctx = domain.AgentContext(ctx)
	targetID, isLocal, err := r.ResolveNodeID(ctx, nodeID)
	if err != nil {
		return domain.CreateSessionResult{}, err
	}
	if isLocal {
		return r.engine.CreateSession(ctx, cmd)
	}
	peers, err := r.requirePeers()
	if err != nil {
		return domain.CreateSessionResult{}, err
	}
	return peers.CreateSession(ctx, targetID, cmd)
}

func (r *NodeRouter) SubmitInput(
	ctx context.Context,
	nodeID string,
	cmd domain.SubmitInputCmd,
) (domain.SubmitInputResult, error) {
	ctx = domain.AgentContext(ctx)
	targetID, isLocal, err := r.ResolveNodeID(ctx, nodeID)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	if isLocal {
		return r.engine.SubmitInput(ctx, cmd)
	}
	peers, err := r.requirePeers()
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	return peers.SubmitInput(ctx, targetID, cmd)
}

func (r *NodeRouter) SteerSession(
	ctx context.Context,
	nodeID string,
	cmd domain.SteerSessionCmd,
) (domain.SubmitInputResult, error) {
	ctx = domain.AgentContext(ctx)
	targetID, isLocal, err := r.ResolveNodeID(ctx, nodeID)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	if isLocal {
		return r.engine.SteerSession(ctx, cmd)
	}
	peers, err := r.requirePeers()
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	return peers.SteerSession(ctx, targetID, cmd)
}

func (r *NodeRouter) PatchSession(
	ctx context.Context,
	nodeID string,
	cmd domain.PatchSessionCmd,
) (domain.Session, error) {
	ctx = domain.AgentContext(ctx)
	targetID, isLocal, err := r.ResolveNodeID(ctx, nodeID)
	if err != nil {
		return domain.Session{}, err
	}
	if isLocal {
		return r.engine.PatchSession(ctx, cmd)
	}
	peers, err := r.requirePeers()
	if err != nil {
		return domain.Session{}, err
	}
	return peers.PatchSession(ctx, targetID, cmd)
}

func (r *NodeRouter) StopSession(ctx context.Context, nodeID, sessionID string) error {
	ctx = domain.AgentContext(ctx)
	targetID, isLocal, err := r.ResolveNodeID(ctx, nodeID)
	if err != nil {
		return err
	}
	if isLocal {
		return r.engine.StopSession(ctx, sessionID)
	}
	peers, err := r.requirePeers()
	if err != nil {
		return err
	}
	return peers.StopSession(ctx, targetID, sessionID)
}

func (r *NodeRouter) RestartSession(ctx context.Context, nodeID, sessionID string) error {
	ctx = domain.AgentContext(ctx)
	targetID, isLocal, err := r.ResolveNodeID(ctx, nodeID)
	if err != nil {
		return err
	}
	if isLocal {
		return r.engine.RestartSession(ctx, sessionID)
	}
	peers, err := r.requirePeers()
	if err != nil {
		return err
	}
	return peers.RestartSession(ctx, targetID, sessionID)
}

func (r *NodeRouter) SubscribeSession(
	ctx context.Context,
	nodeID, sessionID, afterEpoch string,
	afterSeq int64,
) (domain.SessionSubscription, error) {
	ctx = domain.AgentContext(ctx)
	targetID, isLocal, err := r.ResolveNodeID(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if isLocal {
		return r.engine.SubscribeSession(ctx, sessionID, afterEpoch, afterSeq)
	}
	peers, err := r.requirePeers()
	if err != nil {
		return nil, err
	}
	return peers.SubscribeSession(ctx, targetID, sessionID, afterEpoch, afterSeq)
}
