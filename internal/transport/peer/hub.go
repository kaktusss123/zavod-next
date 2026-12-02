package peer

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

const (
	defaultTunnelReadLimit    = 32 << 20 // 32 MiB for diffs, snapshots, uploads
	defaultPeerWriteTimeout   = 10 * time.Second
	defaultPeerRPCTimeout     = 60 * time.Second
	defaultPeerPingInterval   = 15 * time.Second
	defaultRemoteSubBufSize   = 128
	defaultHelloTimeout       = 10 * time.Second
	defaultPeerMaxUploadBytes = 25 << 20
)

// HubConfig configures the stateless Peer Hub tunnel router.
type HubConfig struct {
	Auth            *auth.Service
	LocalNodeIDFunc func(ctx context.Context) (string, error)
	WriteTimeout    time.Duration
	RPCTimeout      time.Duration
	PingInterval    time.Duration
	MaxUploadBytes  int64
	Logger          *slog.Logger
}

// Hub accepts outbound WebSocket tunnels from remote nodes (/api/peer/connect)
// and statelessly proxies RPC commands and shell/session subscriptions without
// ever persisting remote session data into local SQLite.
type Hub struct {
	auth           *auth.Service
	localNodeIDFn  func(ctx context.Context) (string, error)
	writeTimeout   time.Duration
	rpcTimeout     time.Duration
	pingInterval   time.Duration
	maxUploadBytes int64
	logger         *slog.Logger

	revokeMu  sync.Mutex
	mu        sync.RWMutex
	peers     map[string]*peerConn
	lastInfo  map[string]domain.NodeInfo
	listeners map[uint64]HubEventListener
	nextSubID uint64
	closed    bool
}

// NewHub creates a stateless Peer Hub.
func NewHub(cfg HubConfig) *Hub {
	writeTimeout := cfg.WriteTimeout
	if writeTimeout <= 0 {
		writeTimeout = defaultPeerWriteTimeout
	}
	rpcTimeout := cfg.RPCTimeout
	if rpcTimeout <= 0 {
		rpcTimeout = defaultPeerRPCTimeout
	}
	pingInterval := cfg.PingInterval
	if pingInterval <= 0 {
		pingInterval = defaultPeerPingInterval
	}
	maxUpload := cfg.MaxUploadBytes
	if maxUpload <= 0 {
		maxUpload = defaultPeerMaxUploadBytes
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Hub{
		auth:           cfg.Auth,
		localNodeIDFn:  cfg.LocalNodeIDFunc,
		writeTimeout:   writeTimeout,
		rpcTimeout:     rpcTimeout,
		pingInterval:   pingInterval,
		maxUploadBytes: maxUpload,
		logger:         logger,
		peers:          make(map[string]*peerConn),
		lastInfo:       make(map[string]domain.NodeInfo),
		listeners:      make(map[uint64]HubEventListener),
	}
}

// SubscribeHubEvents registers an in-memory listener for peer online/offline and remote shell events.
func (h *Hub) SubscribeHubEvents(fn HubEventListener) func() {
	h.mu.Lock()
	h.nextSubID++
	id := h.nextSubID
	h.listeners[id] = fn
	h.mu.Unlock()

	return func() {
		h.mu.Lock()
		delete(h.listeners, id)
		h.mu.Unlock()
	}
}

func (h *Hub) broadcastEvent(ev HubEvent) {
	h.mu.RLock()
	listeners := make([]HubEventListener, 0, len(h.listeners))
	for _, fn := range h.listeners {
		listeners = append(listeners, fn)
	}
	h.mu.RUnlock()

	for _, fn := range listeners {
		fn(ev)
	}
}

// OnlineNodeIDs returns the currently connected peer node IDs with their latest epochs.
func (h *Hub) OnlineNodeIDs() []domain.NodeInfo {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]domain.NodeInfo, 0, len(h.peers))
	for _, pc := range h.peers {
		out = append(out, pc.nodeInfoSnapshot())
	}
	return out
}

// ListPeerNodes merges persisted non-revoked peers from AuthPeerStore with live connected tunnel state.
func (h *Hub) ListPeerNodes(ctx context.Context) ([]domain.NodeInfo, error) {
	var stored []domain.Peer
	if h.auth != nil {
		var err error
		stored, err = h.auth.ListPeers(ctx)
		if err != nil {
			return nil, err
		}
	}

	h.mu.RLock()
	live := make(map[string]domain.NodeInfo, len(h.peers))
	for id, pc := range h.peers {
		live[id] = pc.nodeInfoSnapshot()
	}
	cached := make(map[string]domain.NodeInfo, len(h.lastInfo))
	for id, info := range h.lastInfo {
		cached[id] = info
	}
	h.mu.RUnlock()

	seen := make(map[string]struct{}, len(stored)+len(live))
	out := make([]domain.NodeInfo, 0, len(stored)+len(live))

	for _, p := range stored {
		if p.RevokedAt != nil {
			continue
		}
		seen[p.PeerID] = struct{}{}
		if info, online := live[p.PeerID]; online {
			if info.Name == "" {
				info.Name = p.Name
			}
			if info.LastSeenAt == nil && p.LastSeenAt != nil {
				t := *p.LastSeenAt
				info.LastSeenAt = &t
			}
			out = append(out, info)
			continue
		}

		info := domain.NodeInfo{
			NodeID:       p.PeerID,
			Name:         p.Name,
			Role:         domain.NodeRoleNode,
			State:        domain.NodeStateOffline,
			LastSeenAt:   p.LastSeenAt,
			Capabilities: []domain.Capabilities{},
		}
		if prev, ok := cached[p.PeerID]; ok {
			info.NodeEpoch = prev.NodeEpoch
			if len(prev.Capabilities) > 0 {
				info.Capabilities = prev.Capabilities
			}
		}
		if info.Name == "" {
			info.Name = p.PeerID
		}
		out = append(out, info)
	}

	for id, info := range live {
		if _, ok := seen[id]; ok {
			continue
		}
		out = append(out, info)
	}

	return out, nil
}

// DisconnectPeer immediately terminates any active tunnel for peerID (e.g. on RevokePeer).
func (h *Hub) DisconnectPeer(peerID string) {
	h.revokeMu.Lock()
	h.mu.RLock()
	pc := h.peers[peerID]
	h.mu.RUnlock()
	h.revokeMu.Unlock()
	if pc != nil {
		pc.closeWithReason(websocket.StatusPolicyViolation, "peer revoked", true)
	}
}

// Close closes all active peer tunnels.
func (h *Hub) Close() error {
	h.mu.Lock()
	h.closed = true
	conns := make([]*peerConn, 0, len(h.peers))
	for _, pc := range h.peers {
		conns = append(conns, pc)
	}
	h.peers = make(map[string]*peerConn)
	h.mu.Unlock()

	for _, pc := range conns {
		pc.closeWithReason(websocket.StatusGoingAway, "hub shutting down", false)
	}
	return nil
}

// HandlePeerConnect authenticates a remote node via peer credential and upgrades /api/peer/connect.
func (h *Hub) HandlePeerConnect(w http.ResponseWriter, r *http.Request) {
	if h.auth == nil {
		convert.WriteError(w, domain.ErrUnauthorized)
		return
	}
	cred := auth.ExtractPeerCredential(r)
	if cred == "" {
		convert.WriteError(w, domain.ErrUnauthorized)
		return
	}
	peerRecord, err := h.auth.VerifyPeerCredential(r.Context(), cred)
	if err != nil {
		convert.WriteError(w, err)
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(defaultTunnelReadLimit)

	h.servePeerConn(r.Context(), conn, *peerRecord, cred)
}

func (h *Hub) servePeerConn(ctx context.Context, conn *websocket.Conn, peerRecord domain.Peer, cred string) {
	helloCtx, cancelHello := context.WithTimeout(ctx, defaultHelloTimeout)
	_, raw, err := conn.Read(helloCtx)
	cancelHello()
	if err != nil {
		_ = conn.Close(websocket.StatusProtocolError, "hello timeout or read error")
		return
	}

	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Type != FrameHello {
		_ = conn.Close(websocket.StatusProtocolError, "expected hello frame")
		return
	}

	var hp helloPayload
	if len(env.Payload) > 0 {
		if err := json.Unmarshal(env.Payload, &hp); err != nil {
			_ = conn.Close(websocket.StatusProtocolError, "invalid hello payload")
			return
		}
	}

	now := time.Now().UTC()
	info := hp.NodeInfo
	info.NodeID = peerRecord.PeerID
	if peerRecord.Name != "" {
		info.Name = peerRecord.Name
	} else if info.Name == "" {
		info.Name = peerRecord.PeerID
	}
	info.Role = domain.NodeRoleNode
	info.State = domain.NodeStateOnline
	info.LastSeenAt = &now
	if info.Capabilities == nil {
		info.Capabilities = []domain.Capabilities{}
	}

	var hubNodeID string
	if h.localNodeIDFn != nil {
		if id, idErr := h.localNodeIDFn(ctx); idErr == nil {
			hubNodeID = id
		}
	}
	ackPayload, _ := marshalPayload(helloAckPayload{
		PeerID:    peerRecord.PeerID,
		HubNodeID: hubNodeID,
	})

	pc := newPeerConn(h, peerRecord.PeerID, cred, conn, info)

	// Hold pc.writeMu across atomic registration and FrameHelloAck write so:
	// 1. FrameHelloAck is guaranteed to be the very first frame written to the tunnel
	//    (any concurrent RPC or subscription write waits on pc.writeMu until hello.ack finishes).
	// 2. Once the peer receives FrameHelloAck (WaitConnected), pc is already published in h.peers.
	// 3. Registration is serialized with DisconnectPeer via h.revokeMu after re-verifying cred.
	pc.writeMu.Lock()

	h.revokeMu.Lock()
	if _, err := h.auth.VerifyPeerCredential(ctx, cred); err != nil {
		h.revokeMu.Unlock()
		pc.writeMu.Unlock()
		_ = conn.Close(websocket.StatusPolicyViolation, "peer revoked")
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		h.revokeMu.Unlock()
		pc.writeMu.Unlock()
		_ = conn.Close(websocket.StatusGoingAway, "hub closed")
		return
	}
	prev := h.peers[peerRecord.PeerID]
	h.peers[peerRecord.PeerID] = pc
	h.lastInfo[peerRecord.PeerID] = info
	h.mu.Unlock()
	h.revokeMu.Unlock()

	if pc.isClosed() {
		pc.writeMu.Unlock()
		return
	}
	if err := pc.writeEnvelopeLocked(ctx, Envelope{Type: FrameHelloAck, Payload: ackPayload}); err != nil {
		h.mu.Lock()
		if h.peers[peerRecord.PeerID] == pc {
			if !h.closed && !pc.isClosed() && prev != nil {
				if prevInfo, ok := prev.snapshotIfOpen(); ok {
					h.peers[peerRecord.PeerID] = prev
					h.lastInfo[peerRecord.PeerID] = prevInfo
				} else {
					delete(h.peers, peerRecord.PeerID)
				}
			} else {
				delete(h.peers, peerRecord.PeerID)
			}
		}
		h.mu.Unlock()
		pc.closeWithReason(websocket.StatusInternalError, "hello ack write failed", false)
		pc.writeMu.Unlock()
		return
	}
	pc.writeMu.Unlock()

	if prev != nil {
		prev.closeWithReason(websocket.StatusNormalClosure, "replaced by new tunnel", false)
	}

	_ = h.auth.TouchPeer(ctx, peerRecord.PeerID)

	if pc.isClosed() {
		return
	}

	// Notify browser WS listeners that peer is online so open session feeds can immediately re-subscribe.
	h.broadcastEvent(HubEvent{
		Type:      HubEventPeerOnline,
		NodeID:    peerRecord.PeerID,
		NodeEpoch: info.NodeEpoch,
	})

	// Start stateless shell stream over the tunnel (never persisted locally).
	if err := pc.writeEnvelope(ctx, Envelope{Type: FrameSubShellStart, ID: "shell"}); err != nil {
		pc.closeWithReason(websocket.StatusInternalError, "shell sub start failed", true)
		return
	}

	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		pc.pingLoop()
	}()

	pc.readLoop()
	pc.closeWithReason(websocket.StatusNormalClosure, "tunnel closed", true)
	<-pingDone
}
