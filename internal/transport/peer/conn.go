package peer

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type rpcResult struct {
	payload      json.RawMessage
	err          error
	disconnected bool
}

type peerConn struct {
	hub    *Hub
	peerID string
	cred   string
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	writeMu sync.Mutex

	mu          sync.Mutex
	closed      bool
	info        domain.NodeInfo
	pendingRPC  map[string]chan rpcResult
	sessionSubs map[string]*remoteSessionSub
}

func newPeerConn(hub *Hub, peerID, cred string, conn *websocket.Conn, info domain.NodeInfo) *peerConn {
	ctx, cancel := context.WithCancel(context.Background())
	return &peerConn{
		hub:         hub,
		peerID:      peerID,
		cred:        cred,
		conn:        conn,
		ctx:         ctx,
		cancel:      cancel,
		info:        info,
		pendingRPC:  make(map[string]chan rpcResult),
		sessionSubs: make(map[string]*remoteSessionSub),
	}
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

func (pc *peerConn) snapshotIfOpen() (domain.NodeInfo, bool) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if pc.closed {
		return domain.NodeInfo{}, false
	}
	return pc.info, true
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

	pc.writeMu.Lock()
	defer pc.writeMu.Unlock()

	return pc.writeRawLocked(ctx, raw)
}

func (pc *peerConn) writeEnvelopeLocked(ctx context.Context, env Envelope) error {
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	_, err = pc.writeRawLocked(ctx, raw)
	return err
}

func (pc *peerConn) writeRawLocked(ctx context.Context, raw []byte) (sent bool, err error) {
	if pc.isClosed() {
		return false, domain.ErrNodeOffline
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}

	writeCtx, cancel := context.WithTimeout(pc.ctx, pc.hub.writeTimeout)
	defer cancel()

	// Once conn.Write begins, bytes may hit the wire; any error from here is uncertain.
	if err := pc.conn.Write(writeCtx, websocket.MessageText, raw); err != nil {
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
			if pc.hub.auth != nil {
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
			if pc.hub.auth != nil {
				_ = pc.hub.auth.TouchPeer(pc.ctx, pc.peerID)
			}
		}
	}
}

func (pc *peerConn) readLoop() {
	for {
		_, raw, err := pc.conn.Read(pc.ctx)
		if err != nil {
			return
		}
		var env Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		pc.handleIncoming(env)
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
			return
		}
		snap = normalizeShellSnapshot(pc.peerID, snap)
		pc.updateEpoch(snap.NodeEpoch)
		pc.hub.broadcastEvent(HubEvent{
			Type:          HubEventShellSnapshot,
			NodeID:        pc.peerID,
			NodeEpoch:     snap.NodeEpoch,
			ShellSnapshot: &snap,
		})

	case FrameShellDelta:
		var delta domain.ShellDelta
		if err := json.Unmarshal(env.Payload, &delta); err != nil {
			return
		}
		delta = normalizeShellDelta(pc.peerID, delta)
		pc.updateEpoch(delta.NodeEpoch)
		pc.hub.broadcastEvent(HubEvent{
			Type:       HubEventShellDelta,
			NodeID:     pc.peerID,
			NodeEpoch:  delta.NodeEpoch,
			ShellDelta: &delta,
		})

	case FrameSessionSnapshot:
		var snap domain.SessionSnapshot
		if err := json.Unmarshal(env.Payload, &snap); err != nil {
			return
		}
		snap.NodeID = pc.peerID
		pc.mu.Lock()
		sub := pc.sessionSubs[env.ID]
		pc.mu.Unlock()
		if sub != nil {
			sub.deliverInit(domain.SessionSyncInit{
				NodeID:    pc.peerID,
				NodeEpoch: snap.NodeEpoch,
				Snapshot:  &snap,
			}, nil)
		}

	case FrameSessionEvents:
		var p sessionEventsPayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return
		}
		pc.mu.Lock()
		sub := pc.sessionSubs[env.ID]
		pc.mu.Unlock()
		if sub != nil {
			if !sub.deliverInit(domain.SessionSyncInit{
				NodeID:    pc.peerID,
				NodeEpoch: p.NodeEpoch,
				Events:    p.Events,
			}, nil) {
				sub.deliverEvents(p.Events)
			}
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
			if !sub.deliverInit(domain.SessionSyncInit{
				NodeID:       pc.peerID,
				NodeEpoch:    p.NodeEpoch,
				ResyncReason: p.Reason,
			}, nil) {
				sub.deliverResync(p.Reason)
			}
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

func (pc *peerConn) updateEpoch(epoch string) {
	if epoch == "" {
		return
	}
	now := time.Now().UTC()
	pc.mu.Lock()
	pc.info.NodeEpoch = epoch
	pc.info.LastSeenAt = &now
	info := pc.info
	pc.mu.Unlock()

	pc.hub.mu.Lock()
	pc.hub.lastInfo[pc.peerID] = info
	pc.hub.mu.Unlock()
}

func (pc *peerConn) closeWithReason(code websocket.StatusCode, reason string, emitOffline bool) {
	pc.mu.Lock()
	if pc.closed {
		pc.mu.Unlock()
		return
	}
	pc.closed = true
	pending := pc.pendingRPC
	pc.pendingRPC = nil
	subs := pc.sessionSubs
	pc.sessionSubs = nil
	pc.mu.Unlock()

	// Fail in-flight RPCs, subscriptions, and Hub registration immediately before the WS close handshake.
	// Every in-flight RPC that was already forwarded becomes 502 peer_outcome_uncertain.
	for _, ch := range pending {
		ch <- rpcResult{disconnected: true}
	}
	for _, sub := range subs {
		sub.closeLocal(domain.ErrPeerUncertain)
	}

	removedCurrent := false
	pc.hub.mu.Lock()
	if pc.hub.peers[pc.peerID] == pc {
		delete(pc.hub.peers, pc.peerID)
		removedCurrent = true
	}
	pc.hub.mu.Unlock()

	if emitOffline && removedCurrent {
		pc.hub.broadcastEvent(HubEvent{
			Type:   HubEventPeerOffline,
			NodeID: pc.peerID,
		})
	}

	// Close the WebSocket BEFORE cancelling pc.ctx so readLoop's context cancellation
	// does not race and abort the TCP socket before the RFC 6455 Close frame hits the wire.
	_ = pc.conn.Close(code, reason)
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
