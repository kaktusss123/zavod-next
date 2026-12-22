package peer

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/history"
)

type rpcResult struct {
	payload      json.RawMessage
	err          error
	disconnected bool
}

type peerConn struct {
	scheduleVersion int
	hub             *Hub
	peerID          string
	cred            string
	conn            *websocket.Conn
	ctx             context.Context
	cancel          context.CancelFunc

	// Protected by hub.mu until hello.ack commits the replacement.
	handshaking bool
	previous    *peerConn

	binaryFrames bool
	historyPages bool
	fileStreams  bool
	outbound     bool
	outboundID   string
	writeMu      sync.Mutex

	responder   *localResponder
	responderWG sync.WaitGroup

	// Protected by hub.eventMu. The peer sends the shell baseline before deltas.
	shellEpoch string
	shellSeq   int64
	shellReady bool

	mu            sync.Mutex
	closed        bool
	info          domain.NodeInfo
	pendingRPC    map[string]chan rpcResult
	sessionSubs   map[string]*remoteSessionSub
	activeStreams map[string]*peerCallerStream
}

func newPeerConn(hub *Hub, peerID, cred string, conn *websocket.Conn, info domain.NodeInfo) *peerConn {
	return newPeerConnWithContext(context.Background(), hub, peerID, cred, conn, info)
}

func newPeerConnWithContext(parent context.Context, hub *Hub, peerID, cred string, conn *websocket.Conn, info domain.NodeInfo) *peerConn {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	return &peerConn{
		hub:           hub,
		peerID:        peerID,
		cred:          cred,
		conn:          conn,
		ctx:           ctx,
		cancel:        cancel,
		info:          info,
		shellEpoch:    info.NodeEpoch,
		pendingRPC:    make(map[string]chan rpcResult),
		sessionSubs:   make(map[string]*remoteSessionSub),
		activeStreams: make(map[string]*peerCallerStream),
	}
}

func (pc *peerConn) attachResponder(engine domain.EngineService, binaryFrames, historyPages bool) {
	if engine == nil {
		return
	}
	_, hasHistory := engine.(domain.SessionHistorySource)
	pc.responder = newLocalResponder(
		pc.ctx,
		engine,
		func(ctx context.Context, gate <-chan struct{}, messageType websocket.MessageType, raw []byte) error {
			_, err := pc.writeFrameGated(ctx, gate, messageType, raw)
			return err
		},
		func() {
			_ = pc.conn.CloseNow()
		},
		pc.hub.writeTimeout,
		binaryFrames,
		historyPages && binaryFrames && hasHistory,
	)
	pc.responder.devices = pc.hub.localDevices
}

// acceptShellEvent advances the shell cursor for this confirmed tunnel.
// The caller holds hub.eventMu.
func (pc *peerConn) acceptShellEvent(ev *HubEvent) bool {
	if ev.NodeEpoch == "" || (pc.shellEpoch != "" && pc.shellEpoch != ev.NodeEpoch) {
		return false
	}
	switch ev.Type {
	case HubEventShellSnapshot:
		if ev.ShellSnapshot.Seq < pc.shellSeq {
			return false
		}
		pc.shellEpoch = ev.NodeEpoch
		pc.shellSeq = ev.ShellSnapshot.Seq
		pc.shellReady = true
	case HubEventShellDelta:
		delta := ev.ShellDelta
		if !pc.shellReady || delta.Seq <= pc.shellSeq {
			return false
		}
		pc.shellSeq = delta.Seq
		if len(delta.RemovedIDs) != 0 {
			ev.RemovedSessionIDs = make(map[string]struct{}, len(delta.RemovedIDs))
			for _, id := range delta.RemovedIDs {
				ev.RemovedSessionIDs[id] = struct{}{}
			}
			for _, session := range delta.Upserts {
				delete(ev.RemovedSessionIDs, session.ID)
			}
		}
	}
	return true
}

func (pc *peerConn) isClosed() bool {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.closed
}

func (pc *peerConn) nodeInfoSnapshot() domain.NodeInfo {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.info
}

func (pc *peerConn) supportsFirstSendRecovery() bool {
	return pc.nodeInfoSnapshot().SupportsFirstSendRecovery
}

func (pc *peerConn) supportsGuardedDelivery() bool {
	return pc.nodeInfoSnapshot().SupportsGuardedDelivery
}

func (pc *peerConn) supportsGuardedResume() bool {
	return pc.nodeInfoSnapshot().SupportsGuardedResume
}

func (pc *peerConn) supportsProjectDiscovery() bool {
	return pc.nodeInfoSnapshot().SupportsProjectDiscovery
}

func (pc *peerConn) supportsProjectCloneJobs() bool {
	return pc.nodeInfoSnapshot().SupportsProjectCloneJobs
}

func (pc *peerConn) registerPendingRPC(reqID string, ch chan rpcResult) bool {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if pc.closed {
		return false
	}
	pc.pendingRPC[reqID] = ch
	return true
}

func (pc *peerConn) removePendingRPC(reqID string) {
	pc.mu.Lock()
	delete(pc.pendingRPC, reqID)
	pc.mu.Unlock()
}

func (pc *peerConn) registerSessionSub(sub *remoteSessionSub) bool {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if pc.closed {
		return false
	}
	pc.sessionSubs[sub.id] = sub
	return true
}

func (pc *peerConn) removeSessionSub(subID string, notifyPeer bool) {
	pc.mu.Lock()
	_, existed := pc.sessionSubs[subID]
	delete(pc.sessionSubs, subID)
	closed := pc.closed
	pc.mu.Unlock()

	if existed && notifyPeer && !closed {
		go func() {
			_ = pc.writeEnvelope(pc.ctx, Envelope{Type: FrameSubSessionStop, ID: subID})
		}()
	}
}

func (pc *peerConn) writeEnvelope(ctx context.Context, env Envelope) error {
	_, err := pc.writeChecked(ctx, env)
	return err
}

// writeChecked distinguishes failures BEFORE starting socket write (sent=false -> 503 node_offline)
// from failures DURING/AFTER socket write (sent=true -> 502 peer_outcome_uncertain).
func (pc *peerConn) writeChecked(ctx context.Context, env Envelope) (sent bool, err error) {
	raw, err := json.Marshal(env)
	if err != nil {
		return false, err
	}

	return pc.writeFrame(ctx, websocket.MessageText, raw)
}

func (pc *peerConn) writeFrame(ctx context.Context, messageType websocket.MessageType, raw []byte) (bool, error) {
	return pc.writeFrameGated(ctx, nil, messageType, raw)
}

func (pc *peerConn) writeFrameGated(ctx context.Context, gate <-chan struct{}, messageType websocket.MessageType, raw []byte) (bool, error) {
	pc.writeMu.Lock()
	defer pc.writeMu.Unlock()

	return pc.writeRawLocked(ctx, gate, messageType, raw)
}

func (pc *peerConn) writeEnvelopeLocked(ctx context.Context, env Envelope) error {
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	_, err = pc.writeRawLocked(ctx, nil, websocket.MessageText, raw)
	return err
}

func (pc *peerConn) writeRawLocked(ctx context.Context, gate <-chan struct{}, messageType websocket.MessageType, raw []byte) (sent bool, err error) {
	if len(raw) > defaultTunnelReadLimit {
		return false, domain.ErrPayloadTooLarge
	}
	if pc.isClosed() {
		return false, domain.ErrNodeOffline
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if history.IsInvalidated(gate) {
		return false, errDeliveryInvalidated
	}

	writeCtx, cancel := context.WithTimeout(pc.ctx, pc.hub.writeTimeout)
	defer cancel()

	// Once conn.Write begins, bytes may hit the wire; any error from here is uncertain.
	if err := pc.conn.Write(writeCtx, messageType, raw); err != nil {
		return true, err
	}
	return true, nil
}

func (pc *peerConn) pingLoop() {
	ticker := time.NewTicker(pc.hub.pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-pc.ctx.Done():
			return
		case <-ticker.C:
			if !pc.outbound && pc.hub.auth != nil {
				verifyCtx, vCancel := context.WithTimeout(pc.ctx, pc.hub.writeTimeout)
				_, verifyErr := pc.hub.auth.VerifyPeerCredential(verifyCtx, pc.cred)
				vCancel()
				if verifyErr != nil {
					if pc.ctx.Err() != nil {
						return
					}
					pc.closeWithReason(websocket.StatusPolicyViolation, "peer revoked", true)
					return
				}
			}
			pingCtx, cancel := context.WithTimeout(pc.ctx, pc.hub.writeTimeout)
			err := pc.conn.Ping(pingCtx)
			cancel()
			if err != nil {
				pc.closeWithReason(websocket.StatusGoingAway, "ping timeout", true)
				return
			}
			if !pc.outbound && pc.hub.auth != nil {
				_ = pc.hub.auth.TouchPeer(pc.ctx, pc.peerID)
			}
		}
	}
}

func (pc *peerConn) readLoop() error {
	for {
		if pc.isClosed() {
			return domain.ErrNodeOffline
		}
		messageType, raw, err := pc.conn.Read(pc.ctx)
		if err != nil {
			return err
		}
		if pc.isClosed() {
			return domain.ErrNodeOffline
		}
		if messageType == websocket.MessageBinary {
			if pc.binaryFrames {
				pc.handleBinaryMessage(raw)
			}
			continue
		}
		var env Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		if env.Type == FrameStreamReady || env.Type == FrameStreamCredit || env.Type == FrameStreamClose {
			if pc.handleStreamFrame(env) {
				continue
			}
		}
		if pc.responder != nil && pc.responder.handleFrame(pc.ctx, env, &pc.responderWG) {
			continue
		}
		pc.handleIncoming(env)
	}
}

func (pc *peerConn) handleBinaryMessage(raw []byte) {
	if pc.isClosed() {
		return
	}
	header, data, err := decodeBinaryFrame(raw)
	if err != nil {
		return
	}
	if header.Type == FrameStreamData {
		if pc.handleBinaryStreamData(header, data) {
			return
		}
		if pc.responder != nil {
			pc.responder.handleBinaryStream(header, data)
		}
		return
	}
	if isBinaryUploadRPC(header) {
		if pc.responder != nil {
			pc.responder.handleBinaryRPC(pc.ctx, header.Envelope, data, &pc.responderWG)
		}
		return
	}
	pc.handleSessionPartDecoded(header, data)
}

func (pc *peerConn) handleSessionPart(raw []byte) {
	header, data, err := decodeBinaryFrame(raw)
	if err != nil {
		return
	}
	pc.handleSessionPartDecoded(header, data)
}

func (pc *peerConn) handleSessionPartDecoded(header binaryHeader, data []byte) {
	if header.ID == "" {
		return
	}
	pc.mu.Lock()
	sub := pc.sessionSubs[header.ID]
	pc.mu.Unlock()
	if sub == nil {
		return
	}
	payload, err := sub.appendInitialPart(header, data)
	if err != nil {
		pc.removeSessionSub(header.ID, true)
		sub.closeLocal(err)
		return
	}
	if payload != nil {
		if header.Type == FrameSessionHistory {
			pc.hub.sessionInitBytes.Add(-int64(cap(payload)))
			pc.handleHistoryData(sub, payload)
			return
		}
		defer pc.hub.sessionInitBytes.Add(-int64(cap(payload)))
		header.Payload = payload
		if err := pc.handleSessionData(sub, header.Envelope); err != nil {
			pc.removeSessionSub(header.ID, true)
			sub.closeLocal(err)
		}
	}
}

func (pc *peerConn) handleIncoming(env Envelope) {
	switch env.Type {
	case FrameRPCResponse:
		pc.mu.Lock()
		ch, ok := pc.pendingRPC[env.ID]
		delete(pc.pendingRPC, env.ID)
		pc.mu.Unlock()
		if ok {
			ch <- rpcResult{
				payload: env.Payload,
				err:     decodeRPCError(env.Error),
			}
		}

	case FrameShellSnapshot:
		var snap domain.ShellSnapshot
		if err := json.Unmarshal(env.Payload, &snap); err != nil {
			pc.closeWithReason(websocket.StatusProtocolError, "invalid shell snapshot", true)
			return
		}
		snap = normalizeShellSnapshot(pc.peerID, snap)
		pc.hub.broadcastPeerEvent(pc, HubEvent{
			Type:          HubEventShellSnapshot,
			NodeID:        pc.peerID,
			NodeEpoch:     snap.NodeEpoch,
			ShellSnapshot: &snap,
		})

	case FrameShellDelta:
		var delta domain.ShellDelta
		if err := json.Unmarshal(env.Payload, &delta); err != nil {
			pc.closeWithReason(websocket.StatusProtocolError, "invalid shell delta", true)
			return
		}
		delta = normalizeShellDelta(pc.peerID, delta)
		pc.hub.broadcastPeerEvent(pc, HubEvent{
			Type:       HubEventShellDelta,
			NodeID:     pc.peerID,
			NodeEpoch:  delta.NodeEpoch,
			ShellDelta: &delta,
		})

	case FrameNodeUpdate:
		var status domain.NodeUpdateStatus
		if err := json.Unmarshal(env.Payload, &status); err != nil {
			return
		}
		pc.hub.broadcastPeerEvent(pc, HubEvent{
			Type:         HubEventNodeUpdate,
			NodeID:       pc.peerID,
			NodeEpoch:    pc.nodeInfoSnapshot().NodeEpoch,
			UpdateStatus: &status,
		})

	case FrameNodeProjectClones:
		var jobs []domain.ProjectCloneJob
		if err := json.Unmarshal(env.Payload, &jobs); err != nil {
			return
		}
		if jobs == nil {
			jobs = []domain.ProjectCloneJob{}
		}
		pc.hub.broadcastPeerEvent(pc, HubEvent{
			Type:          HubEventNodeProjectClones,
			NodeID:        pc.peerID,
			NodeEpoch:     pc.nodeInfoSnapshot().NodeEpoch,
			ProjectClones: jobs,
		})

	case FrameNodeCapabilities:
		var caps []domain.Capabilities
		if err := json.Unmarshal(env.Payload, &caps); err != nil {
			return
		}
		if caps == nil {
			caps = []domain.Capabilities{}
		}
		pc.hub.broadcastPeerEvent(pc, HubEvent{
			Type:         HubEventNodeCapabilities,
			NodeID:       pc.peerID,
			NodeEpoch:    pc.nodeInfoSnapshot().NodeEpoch,
			Capabilities: caps,
		})

	case FrameSessionTitleState:
		var state domain.SessionTitleState
		if err := json.Unmarshal(env.Payload, &state); err != nil || state.SessionID == "" {
			return
		}
		pc.hub.broadcastPeerEvent(pc, HubEvent{
			Type:       HubEventSessionTitleState,
			NodeID:     pc.peerID,
			NodeEpoch:  pc.nodeInfoSnapshot().NodeEpoch,
			TitleState: &state,
		})

	case FrameSessionHistory:
		pc.mu.Lock()
		sub := pc.sessionSubs[env.ID]
		pc.mu.Unlock()
		if sub != nil {
			pc.handleHistoryData(sub, env.Payload)
		}

	case FrameSessionSnapshot, FrameSessionEvents:
		pc.mu.Lock()
		sub := pc.sessionSubs[env.ID]
		pc.mu.Unlock()
		if sub != nil {
			_ = pc.handleSessionData(sub, env)
		}

	case FrameSessionResync:
		var p sessionResyncPayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return
		}
		pc.mu.Lock()
		sub := pc.sessionSubs[env.ID]
		pc.mu.Unlock()
		if sub != nil {
			sub.deliverResyncFrame(p.NodeEpoch, p.Reason)
		}

	case FrameSessionError:
		pc.mu.Lock()
		sub := pc.sessionSubs[env.ID]
		delete(pc.sessionSubs, env.ID)
		pc.mu.Unlock()
		if sub != nil {
			err := decodeRPCError(env.Error)
			if err == nil {
				err = errors.New("remote session subscription error")
			}
			sub.closeLocal(err)
		}

	case FrameSessionClosed:
		pc.mu.Lock()
		sub := pc.sessionSubs[env.ID]
		delete(pc.sessionSubs, env.ID)
		pc.mu.Unlock()
		if sub != nil {
			sub.closeLocal(domain.ErrNodeOffline)
		}
	}
}

func (pc *peerConn) handleHistoryData(sub *remoteSessionSub, raw json.RawMessage) {
	if !sub.deliverHistory(raw) {
		pc.removeSessionSub(sub.id, true)
		sub.closeLocal(errors.New("peer session history page exceeds receive credit"))
	}
}

func (pc *peerConn) handleSessionData(sub *remoteSessionSub, env Envelope) error {
	if env.Type == FrameSessionSnapshot {
		if sub.historyCh != nil {
			return errors.New("unexpected peer session snapshot")
		}
		var snap domain.SessionSnapshot
		if err := json.Unmarshal(env.Payload, &snap); err != nil {
			return err
		}
		snap.NodeID = pc.peerID
		sub.deliverInit(domain.SessionSyncInit{
			NodeID:    pc.peerID,
			NodeEpoch: snap.NodeEpoch,
			Snapshot:  &snap,
		}, nil)
		return nil
	}

	var p sessionEventsPayload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		return err
	}
	if sub.historyCh != nil || !sub.deliverInit(domain.SessionSyncInit{
		NodeID:    pc.peerID,
		NodeEpoch: p.NodeEpoch,
		Events:    p.Events,
	}, nil) {
		sub.deliverEvents(p.Events)
	}
	return nil
}

func (pc *peerConn) updateEpoch(epoch string) domain.NodeInfo {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if epoch != "" {
		now := time.Now().UTC()
		pc.info.NodeEpoch = epoch
		pc.info.LastSeenAt = &now
	}
	return pc.info
}

func (pc *peerConn) updateCapabilities(caps []domain.Capabilities) domain.NodeInfo {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	now := time.Now().UTC()
	if caps == nil {
		caps = []domain.Capabilities{}
	}
	pc.info.Capabilities = caps
	pc.info.State = domain.NodeStateOnline
	pc.info.LastSeenAt = &now
	return pc.info
}

func (pc *peerConn) updateNodeInfo(fresh domain.NodeInfo) domain.NodeInfo {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	now := time.Now().UTC()
	if fresh.Capabilities != nil {
		pc.info.Capabilities = fresh.Capabilities
	}
	if fresh.NodeEpoch != "" {
		pc.info.NodeEpoch = fresh.NodeEpoch
	}
	if fresh.Name != "" && pc.info.Name == "" {
		pc.info.Name = fresh.Name
	}
	pc.info.DisplayName = fresh.DisplayName
	pc.info.Icon = fresh.Icon
	pc.info.Color = fresh.Color
	if fresh.Platform != "" {
		pc.info.Platform = fresh.Platform
	}
	if fresh.SupportsUpdates {
		pc.info.SupportsUpdates = true
	}
	if fresh.SupportsProjectCloneJobs {
		pc.info.SupportsProjectCloneJobs = true
	}
	if fresh.SupportsQuotas {
		pc.info.SupportsQuotas = true
	}
	if fresh.SupportsSessionHandoff {
		pc.info.SupportsSessionHandoff = true
	}
	if fresh.SupportsSessionFork {
		pc.info.SupportsSessionFork = true
	}
	if fresh.SupportsSessionTask {
		pc.info.SupportsSessionTask = true
	}
	if fresh.SupportsSessionReadAPI {
		pc.info.SupportsSessionReadAPI = true
	}
	if fresh.SupportsSubagentSessions {
		pc.info.SupportsSubagentSessions = true
	}
	if fresh.SupportsLiveTurnSettings {
		pc.info.SupportsLiveTurnSettings = true
	}
	pc.info.AutoRenameEnabled = fresh.AutoRenameEnabled
	pc.info.NewSessionDefaults = fresh.NewSessionDefaults
	pc.info.Workspace = fresh.Workspace.Clone()
	pc.info.State = domain.NodeStateOnline
	pc.info.LastSeenAt = &now
	return pc.info
}

func (pc *peerConn) stop() bool {
	pc.mu.Lock()
	if pc.closed {
		pc.mu.Unlock()
		return false
	}
	pc.closed = true
	pending := pc.pendingRPC
	pc.pendingRPC = nil
	subs := pc.sessionSubs
	pc.sessionSubs = nil
	streams := pc.activeStreams
	pc.activeStreams = nil
	pc.mu.Unlock()

	if pc.responder != nil {
		pc.responder.stopAllSubs()
	}
	// Requests already written to the tunnel have an uncertain outcome.
	for _, ch := range pending {
		ch <- rpcResult{disconnected: true}
	}
	for _, sub := range subs {
		sub.closeLocal(domain.ErrPeerUncertain)
	}
	for _, st := range streams {
		st.deliverClose(nil, nil, true)
	}
	return true
}

func (pc *peerConn) closeWithReason(code websocket.StatusCode, reason string, emitOffline bool) {
	if !pc.stop() {
		return
	}
	pc.hub.mu.Lock()
	removedCurrent := pc.hub.peers[pc.peerID] == pc
	if removedCurrent {
		delete(pc.hub.peers, pc.peerID)
	}
	pc.hub.mu.Unlock()

	if emitOffline && removedCurrent {
		pc.hub.broadcastPeerEvent(pc, HubEvent{Type: HubEventPeerOffline, NodeID: pc.peerID})
	}
	pc.finishClose(code, reason)
}

func (pc *peerConn) finishClose(code websocket.StatusCode, reason string) {
	// Send the RFC 6455 Close frame before cancelling the reader's context.
	if pc.conn != nil {
		_ = pc.conn.Close(code, reason)
	}
	pc.cancel()
}

func normalizeShellSnapshot(nodeID string, snap domain.ShellSnapshot) domain.ShellSnapshot {
	snap.NodeID = nodeID
	if snap.Items == nil {
		snap.Items = []domain.SessionSummary{}
	}
	for i := range snap.Items {
		snap.Items[i].NodeID = nodeID
	}
	return snap
}

func normalizeShellDelta(nodeID string, delta domain.ShellDelta) domain.ShellDelta {
	delta.NodeID = nodeID
	if delta.Upserts == nil {
		delta.Upserts = []domain.SessionSummary{}
	}
	for i := range delta.Upserts {
		delta.Upserts[i].NodeID = nodeID
	}
	if delta.RemovedIDs == nil {
		delta.RemovedIDs = []string{}
	}
	return delta
}
