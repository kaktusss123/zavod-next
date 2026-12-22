package peer

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

const (
	defaultTunnelReadLimit  = 32 << 20 // 32 MiB per peer message
	defaultPeerWriteTimeout = 10 * time.Second
	defaultPeerRPCTimeout   = 60 * time.Second
	defaultPeerPingInterval = 15 * time.Second
	defaultRemoteSubBufSize = 128
	defaultHelloTimeout     = 10 * time.Second
)

// HubConfig configures the stateless Peer Hub tunnel router.
type HubConfig struct {
	PublicURL       string
	Auth            *auth.Service
	Engine          domain.EngineService
	LocalNodeIDFunc func(ctx context.Context) (string, error)
	OutboundLister  func() []domain.NodeInfo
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
	publicURL      string
	auth           *auth.Service
	engine         domain.EngineService
	localNodeIDFn  func(ctx context.Context) (string, error)
	writeTimeout   time.Duration
	rpcTimeout     time.Duration
	pingInterval   time.Duration
	maxUploadBytes int64
	logger         *slog.Logger

	// Includes in-flight session history parts across all connected peers.
	sessionInitBytes atomic.Int64

	revokeMu       sync.Mutex
	eventMu        sync.Mutex
	mu             sync.RWMutex
	outboundLister func() []domain.NodeInfo
	peers          map[string]*peerConn
	lastInfo       map[string]domain.NodeInfo
	listeners      map[uint64]HubEventListener
	nextSubID      uint64
	closed         bool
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
	if maxUpload < 0 {
		maxUpload = 0
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Hub{
		publicURL:      cfg.PublicURL,
		auth:           cfg.Auth,
		engine:         cfg.Engine,
		localNodeIDFn:  cfg.LocalNodeIDFunc,
		outboundLister: cfg.OutboundLister,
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

// SetOutboundLister sets a provider of configured outbound peers so offline/reconnecting
// outbound peers remain visible in ListPeerNodes.
func (h *Hub) SetOutboundLister(fn func() []domain.NodeInfo) {
	h.mu.Lock()
	h.outboundLister = fn
	h.mu.Unlock()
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

// Peer events are ordered before invoking listeners. A reader from a replaced
// tunnel may still be unwinding after the new connection is visible in h.peers.
func (h *Hub) broadcastPeerEvent(pc *peerConn, ev HubEvent) {
	h.eventMu.Lock()
	defer h.eventMu.Unlock()

	h.mu.Lock()
	current := h.peers[pc.peerID]
	if ev.Type == HubEventPeerOffline {
		if current != nil {
			h.mu.Unlock()
			return
		}
	} else {
		if confirmedPeerLocked(current) != pc {
			h.mu.Unlock()
			return
		}
		if ev.Type == HubEventShellSnapshot || ev.Type == HubEventShellDelta {
			if !pc.acceptShellEvent(&ev) {
				h.mu.Unlock()
				return
			}
			h.lastInfo[pc.peerID] = pc.updateEpoch(ev.NodeEpoch)
		} else if ev.Type == HubEventNodeCapabilities && ev.Capabilities != nil {
			h.lastInfo[pc.peerID] = pc.updateCapabilities(ev.Capabilities)
		}
	}
	listeners := make([]HubEventListener, 0, len(h.listeners))
	for _, fn := range h.listeners {
		listeners = append(listeners, fn)
	}
	h.mu.Unlock()

	for _, fn := range listeners {
		fn(ev)
	}
}

// The routing slot can contain a peer that is still writing hello.ack. Until
// that write succeeds, only its previous live tunnel is publicly visible.
// The caller holds h.mu.
func confirmedPeerLocked(pc *peerConn) *peerConn {
	if pc != nil && pc.handshaking {
		pc = pc.previous
	}
	if pc == nil || pc.isClosed() {
		return nil
	}
	return pc
}

// OnlineNodeIDs returns the currently connected peer node IDs with their latest epochs.
func (h *Hub) OnlineNodeIDs() []domain.NodeInfo {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]domain.NodeInfo, 0, len(h.peers))
	for _, pc := range h.peers {
		if visible := confirmedPeerLocked(pc); visible != nil {
			out = append(out, visible.nodeInfoSnapshot())
		}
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
		if visible := confirmedPeerLocked(pc); visible != nil {
			live[id] = visible.nodeInfoSnapshot()
		}
	}
	cached := make(map[string]domain.NodeInfo, len(h.lastInfo))
	for id, info := range h.lastInfo {
		cached[id] = info
	}
	outboundLister := h.outboundLister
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
			info.DisplayName = prev.DisplayName
			info.Icon = prev.Icon
			info.Color = prev.Color
			info.Platform = prev.Platform
			info.SupportsCommandIntake = prev.SupportsCommandIntake
			info.SupportsFirstSendRecovery = prev.SupportsFirstSendRecovery
			info.SupportsGuardedDelivery = prev.SupportsGuardedDelivery
			info.SupportsGuardedResume = prev.SupportsGuardedResume
			info.SupportsProjectDiscovery = prev.SupportsProjectDiscovery
			info.SupportsProjectCloneJobs = prev.SupportsProjectCloneJobs
			info.SupportsServerSnooze = prev.SupportsServerSnooze
			info.SupportsServerSearch = prev.SupportsServerSearch
			info.SupportsNodeSettings = prev.SupportsNodeSettings
			info.SupportsAgySharedPermissions = prev.SupportsAgySharedPermissions
			info.SupportsUpdates = prev.SupportsUpdates
			info.SupportsQuotas = prev.SupportsQuotas
			info.SupportsSessionHandoff = prev.SupportsSessionHandoff
			info.SupportsSessionFork = prev.SupportsSessionFork
			info.SupportsSessionTask = prev.SupportsSessionTask
			info.SupportsSessionReadAPI = prev.SupportsSessionReadAPI
			info.SupportsSubagentSessions = prev.SupportsSubagentSessions
			info.SupportsLiveTurnSettings = prev.SupportsLiveTurnSettings
			info.AutoRenameEnabled = prev.AutoRenameEnabled
			info.NewSessionDefaults = prev.NewSessionDefaults
			info.Workspace = prev.Workspace.Clone()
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
		seen[id] = struct{}{}
		out = append(out, info)
	}

	if outboundLister != nil {
		for _, info := range outboundLister() {
			if info.NodeID == "" {
				continue
			}
			if _, ok := seen[info.NodeID]; ok {
				continue
			}
			seen[info.NodeID] = struct{}{}
			info.State = domain.NodeStateOffline
			if prev, ok := cached[info.NodeID]; ok {
				if prev.NodeEpoch != "" {
					info.NodeEpoch = prev.NodeEpoch
				}
				if prev.Name != "" && (info.Name == "" || info.Name == info.NodeID) {
					info.Name = prev.Name
				}
				info.DisplayName = prev.DisplayName
				info.Icon = prev.Icon
				info.Color = prev.Color
				if prev.Platform != "" && info.Platform == "" {
					info.Platform = prev.Platform
				}
				if prev.Role != "" {
					info.Role = prev.Role
				}
				if prev.LastSeenAt != nil && info.LastSeenAt == nil {
					t := *prev.LastSeenAt
					info.LastSeenAt = &t
				}
				if len(prev.Capabilities) > 0 && len(info.Capabilities) == 0 {
					info.Capabilities = prev.Capabilities
				}
				if prev.SupportsCommandIntake {
					info.SupportsCommandIntake = true
				}
				if prev.SupportsFirstSendRecovery {
					info.SupportsFirstSendRecovery = true
				}
				if prev.SupportsGuardedDelivery {
					info.SupportsGuardedDelivery = true
				}
				if prev.SupportsGuardedResume {
					info.SupportsGuardedResume = true
				}
				if prev.SupportsProjectDiscovery {
					info.SupportsProjectDiscovery = true
				}
				if prev.SupportsProjectCloneJobs {
					info.SupportsProjectCloneJobs = true
				}
				if prev.SupportsServerSnooze {
					info.SupportsServerSnooze = true
				}
				if prev.SupportsServerSearch {
					info.SupportsServerSearch = true
				}
				if prev.SupportsNodeSettings {
					info.SupportsNodeSettings = true
				}
				if prev.SupportsAgySharedPermissions {
					info.SupportsAgySharedPermissions = true
				}
				if prev.SupportsUpdates {
					info.SupportsUpdates = true
				}
				if prev.SupportsSessionTask {
					info.SupportsSessionTask = true
				}
				if prev.SupportsSessionReadAPI {
					info.SupportsSessionReadAPI = true
				}
				if prev.SupportsSubagentSessions {
					info.SupportsSubagentSessions = true
				}
				if prev.SupportsLiveTurnSettings {
					info.SupportsLiveTurnSettings = true
				}
				if prev.SupportsQuotas {
					info.SupportsQuotas = true
				}
				if prev.SupportsSessionHandoff {
					info.SupportsSessionHandoff = true
				}
				if prev.SupportsSessionFork {
					info.SupportsSessionFork = true
				}
				info.AutoRenameEnabled = prev.AutoRenameEnabled
				info.NewSessionDefaults = prev.NewSessionDefaults
				info.Workspace = prev.Workspace.Clone()
			}
			if info.Role == "" {
				info.Role = domain.NodeRoleHub
			}
			if info.Name == "" {
				info.Name = info.NodeID
			}
			if info.Capabilities == nil {
				info.Capabilities = []domain.Capabilities{}
			}
			out = append(out, info)
		}
	}

	return out, nil
}

// DisconnectPeer immediately terminates any active tunnel for peerID (e.g. on RevokePeer).
func (h *Hub) DisconnectPeer(peerID string) {
	h.revokeMu.Lock()
	h.mu.Lock()
	pc, stopped := h.detachPeerLocked(peerID)
	h.mu.Unlock()
	h.revokeMu.Unlock()

	if pc != nil {
		h.broadcastPeerEvent(pc, HubEvent{Type: HubEventPeerOffline, NodeID: peerID})
	}
	for _, tunnel := range stopped {
		go tunnel.finishClose(websocket.StatusPolicyViolation, "peer revoked")
	}
}

// DisconnectPeerBinding closes only a tunnel authenticated by the revoked
// credential, even if the same peer ID has already been paired again.
func (h *Hub) DisconnectPeerBinding(peerID, bindingID string) {
	h.revokeMu.Lock()
	h.mu.Lock()
	current := h.peers[peerID]
	var stopped []*peerConn
	var offline *peerConn
	if current != nil {
		prev := current.previous
		prevMatches := prev != nil && !prev.outbound && domain.PeerBindingID(auth.HashToken(prev.cred)) == bindingID
		currMatches := !current.outbound && domain.PeerBindingID(auth.HashToken(current.cred)) == bindingID
		if prevMatches {
			current.previous = nil
			if prev.stop() {
				stopped = append(stopped, prev)
			}
		}
		if currMatches {
			if current.previous != nil && !current.previous.isClosed() {
				h.peers[peerID] = current.previous
				current.previous = nil
			} else {
				delete(h.peers, peerID)
				offline = current
			}
			if current.stop() {
				stopped = append(stopped, current)
			}
		}
	}
	h.mu.Unlock()
	h.revokeMu.Unlock()

	if offline != nil {
		h.broadcastPeerEvent(offline, HubEvent{Type: HubEventPeerOffline, NodeID: peerID})
	}
	for _, tunnel := range stopped {
		go tunnel.finishClose(websocket.StatusPolicyViolation, "peer revoked")
	}
}

// Close closes all active peer tunnels.
func (h *Hub) Close() error {
	h.mu.Lock()
	h.closed = true
	var stopped []*peerConn
	for id := range h.peers {
		_, tunnels := h.detachPeerLocked(id)
		stopped = append(stopped, tunnels...)
	}
	h.mu.Unlock()

	for _, pc := range stopped {
		pc.finishClose(websocket.StatusGoingAway, "hub shutting down")
	}
	return nil
}

// Remove both candidates from routing and stop new work before releasing h.mu.
// The caller closes their sockets separately so it never waits on the wire here.
func (h *Hub) detachPeerLocked(peerID string) (*peerConn, []*peerConn) {
	pc := h.peers[peerID]
	if pc == nil {
		return nil, nil
	}
	delete(h.peers, peerID)
	var stopped []*peerConn
	if pc.previous != nil && pc.previous.stop() {
		stopped = append(stopped, pc.previous)
	}
	if pc.stop() {
		stopped = append(stopped, pc)
	}
	return pc, stopped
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
		CompressionMode:    websocket.CompressionNoContextTakeover,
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
	var ackNodeInfo *domain.NodeInfo
	if h.engine != nil {
		if localInfo, infoErr := h.engine.NodeInfo(ctx); infoErr == nil {
			localInfo.State = domain.NodeStateOnline
			if localInfo.Capabilities == nil {
				localInfo.Capabilities = []domain.Capabilities{}
			}
			ackNodeInfo = &localInfo
			if hubNodeID == "" {
				hubNodeID = localInfo.NodeID
			}
		}
	}
	if strings.EqualFold(strings.TrimSpace(peerRecord.PeerID), "local") {
		_ = conn.Close(websocket.StatusPolicyViolation, "reserved peer node id")
		return
	}
	if hubNodeID != "" && peerRecord.PeerID == hubNodeID {
		_ = conn.Close(websocket.StatusPolicyViolation, "cannot connect a node to itself")
		return
	}

	bidirectional := hp.Bidirectional && h.engine != nil && ackNodeInfo != nil
	historyPages := hp.HistoryPages && hp.BinaryFrames
	if bidirectional {
		_, hubHasHistory := h.engine.(domain.SessionHistorySource)
		historyPages = historyPages && hubHasHistory
	}
	fileStreams := hp.FileStreams && hp.BinaryFrames

	ackPayload, _ := marshalPayload(helloAckPayload{
		ScheduleVersion: scheduleVersion,
		PeerID:          peerRecord.PeerID,
		HubNodeID:       hubNodeID,
		NodeInfo:        ackNodeInfo,
		BinaryFrames:    hp.BinaryFrames,
		HistoryPages:    historyPages,
		FileStreams:     fileStreams,
		Bidirectional:   bidirectional,
	})

	pc := newPeerConn(h, peerRecord.PeerID, cred, conn, info)
	pc.scheduleVersion = hp.ScheduleVersion
	pc.binaryFrames = hp.BinaryFrames
	pc.historyPages = historyPages
	pc.fileStreams = fileStreams
	if bidirectional {
		pc.attachResponder(h.engine, pc.binaryFrames, pc.historyPages)
		pc.responder.scheduleVersion = hp.ScheduleVersion
	}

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
	if prev != nil && prev.outbound {
		h.mu.Unlock()
		h.revokeMu.Unlock()
		pc.writeMu.Unlock()
		_ = conn.Close(websocket.StatusPolicyViolation, "peer node id conflict")
		return
	}
	if prev != nil && prev.handshaking {
		h.mu.Unlock()
		h.revokeMu.Unlock()
		pc.writeMu.Unlock()
		_ = conn.Close(websocket.StatusTryAgainLater, "peer handshake in progress")
		return
	}
	pc.handshaking = true
	pc.previous = prev
	h.peers[peerRecord.PeerID] = pc
	h.mu.Unlock()
	h.revokeMu.Unlock()

	ackErr := pc.writeEnvelopeLocked(ctx, Envelope{Type: FrameHelloAck, Payload: ackPayload})
	published, retired := h.finishHandshake(pc, ackErr)
	if !published {
		stopped := pc.stop()
		pc.writeMu.Unlock()
		if retired != nil {
			h.broadcastPeerEvent(retired, HubEvent{Type: HubEventPeerOffline, NodeID: retired.peerID})
		}
		if stopped {
			pc.finishClose(websocket.StatusInternalError, "hello ack write failed")
		}
		return
	}
	pc.writeMu.Unlock()

	if retired != nil {
		go retired.finishClose(websocket.StatusNormalClosure, "replaced by new tunnel")
	}

	_ = h.auth.TouchPeer(ctx, peerRecord.PeerID)

	if pc.isClosed() {
		return
	}

	// Notify browser WS listeners that peer is online so open session feeds can immediately re-subscribe.
	h.broadcastPeerEvent(pc, HubEvent{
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

	_ = pc.readLoop()
	pc.closeWithReason(websocket.StatusNormalClosure, "tunnel closed", true)
	<-pingDone
	pc.responderWG.Wait()
}

func (h *Hub) serveOutboundConn(
	ctx context.Context,
	conn *websocket.Conn,
	remoteInfo domain.NodeInfo,
	outboundID string,
	binaryFrames bool,
	historyPages bool,
	fileStreams bool,
	scheduleVersion int,
	responderEngine domain.EngineService,
	onReady func(),
) error {
	if responderEngine == nil {
		responderEngine = h.engine
	}

	now := time.Now().UTC()
	remoteInfo.State = domain.NodeStateOnline
	remoteInfo.LastSeenAt = &now
	if remoteInfo.Role == "" {
		remoteInfo.Role = domain.NodeRoleHub
	}
	if remoteInfo.Name == "" {
		remoteInfo.Name = remoteInfo.NodeID
	}
	if remoteInfo.Capabilities == nil {
		remoteInfo.Capabilities = []domain.Capabilities{}
	}

	pc := newPeerConnWithContext(ctx, h, remoteInfo.NodeID, "", conn, remoteInfo)
	pc.scheduleVersion = scheduleVersion
	pc.outbound = true
	pc.outboundID = strings.TrimSpace(outboundID)
	pc.binaryFrames = binaryFrames
	pc.historyPages = historyPages && binaryFrames
	pc.fileStreams = fileStreams && binaryFrames
	pc.attachResponder(responderEngine, pc.binaryFrames, pc.historyPages)
	if pc.responder != nil {
		pc.responder.scheduleVersion = scheduleVersion
	}

	h.eventMu.Lock()
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		h.eventMu.Unlock()
		pc.stop()
		pc.cancel()
		return domain.ErrNodeOffline
	}
	prev := h.peers[remoteInfo.NodeID]
	if prev != nil && (!prev.outbound || prev.outboundID != pc.outboundID) {
		h.mu.Unlock()
		h.eventMu.Unlock()
		pc.stop()
		pc.cancel()
		_ = conn.Close(websocket.StatusPolicyViolation, "peer node id conflict")
		return fmt.Errorf("%w: peer nodeId %q already belongs to another connection", domain.ErrConflict, remoteInfo.NodeID)
	}
	var retired []*peerConn
	if prev != nil {
		if prev.previous != nil && prev.previous.stop() {
			retired = append(retired, prev.previous)
		}
		if prev.stop() {
			retired = append(retired, prev)
		}
	}
	h.peers[remoteInfo.NodeID] = pc
	h.lastInfo[remoteInfo.NodeID] = remoteInfo
	h.mu.Unlock()
	h.eventMu.Unlock()

	for _, old := range retired {
		go old.finishClose(websocket.StatusNormalClosure, "replaced by new tunnel")
	}

	if onReady != nil {
		onReady()
	}

	h.broadcastPeerEvent(pc, HubEvent{
		Type:      HubEventPeerOnline,
		NodeID:    remoteInfo.NodeID,
		NodeEpoch: remoteInfo.NodeEpoch,
	})

	if err := pc.writeEnvelope(pc.ctx, Envelope{Type: FrameSubShellStart, ID: "shell"}); err != nil {
		pc.closeWithReason(websocket.StatusInternalError, "shell sub start failed", true)
		return err
	}

	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		pc.pingLoop()
	}()

	readErr := pc.readLoop()
	pc.closeWithReason(websocket.StatusNormalClosure, "tunnel closed", true)
	<-pingDone
	pc.responderWG.Wait()

	if ctx.Err() != nil {
		return ctx.Err()
	}
	return readErr
}

// Complete or roll back the registration together with the routing map update.
// Revocation detaches both tunnels first, so it cannot race with a rollback.
// Retired is the previous tunnel to close after success, or to report offline
// after failure if it disconnected while the handshake was in progress.
func (h *Hub) finishHandshake(pc *peerConn, ackErr error) (published bool, retired *peerConn) {
	// Deliver any accepted events from the previous tunnel before a new
	// session subscription can route to this one.
	h.eventMu.Lock()
	defer h.eventMu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.peers[pc.peerID] != pc {
		return false, nil
	}
	previous := pc.previous
	pc.previous = nil
	pc.handshaking = false
	if ackErr == nil && !pc.isClosed() {
		h.lastInfo[pc.peerID] = pc.nodeInfoSnapshot()
		if previous != nil && previous.stop() {
			retired = previous
		}
		return true, retired
	}

	if previous != nil && !previous.isClosed() {
		h.peers[pc.peerID] = previous
		return false, nil
	}
	delete(h.peers, pc.peerID)
	return false, previous
}
