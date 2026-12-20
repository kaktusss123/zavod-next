package ws

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/history"
)

const (
	backpressureNoticeTimeout = 100 * time.Millisecond
	maxBufferedShellDeltas    = 4096
	maxBufferedTitleStates    = 256
)

type bufferedTitleState struct {
	nodeEpoch string
	state     domain.SessionTitleState
}

type peerShellPhase int

const (
	peerShellAwaiting peerShellPhase = iota
	peerShellBuffering
	peerShellLive
	peerShellOffline
)

type peerShellState struct {
	phase               peerShellPhase
	announcedEpoch      string
	initGen             uint64
	epoch               string
	lastSeq             int64
	buffered            []domain.ShellDelta
	bufferedTitleStates []bufferedTitleState
	retryCancel         context.CancelFunc
	recoveryInFlight    bool
	nextRecoveryAt      time.Time
	seenDeltaSeq        int64
}

type outboundFrame struct {
	raw         []byte
	subCtx      context.Context
	invalidated <-chan struct{}
}

type resyncHint struct {
	subID     string
	nodeID    string
	sessionID string
}

type activeSessionSub struct {
	subID           string
	clientNodeID    string
	targetNodeID    string
	isLocal         bool
	sessionID       string
	cancel          context.CancelFunc
	historyPages    bool
	deferToolBodies bool
	historyAck      history.Ack
	terminal        bool
}

type client struct {
	h    *Handler
	conn *websocket.Conn

	ctx    context.Context
	cancel context.CancelFunc

	drainCtx    context.Context
	drainCancel context.CancelFunc

	sendCh chan outboundFrame

	bpOnce  sync.Once
	bpCh    chan struct{}
	bpMu    sync.Mutex
	bpFrame []byte

	mu          sync.Mutex
	closing     bool
	closeCode   websocket.StatusCode
	closeReason string
	shellStop   context.CancelFunc
	sessionSubs map[string]*activeSessionSub

	peerShellMu   sync.Mutex
	peerShellCtx  context.Context
	peerShellGen  uint64
	peerShells    map[string]*peerShellState
	peerUpdateSeq map[string]uint64
	peerCloneSeq  map[string]uint64

	wg sync.WaitGroup
}

func newClient(h *Handler, conn *websocket.Conn) *client {
	ctx, cancel := context.WithCancel(context.Background())
	drainCtx, drainCancel := context.WithCancel(context.Background())
	return &client{
		h:             h,
		conn:          conn,
		ctx:           ctx,
		cancel:        cancel,
		drainCtx:      drainCtx,
		drainCancel:   drainCancel,
		sendCh:        make(chan outboundFrame, h.sendBufferSize),
		bpCh:          make(chan struct{}),
		sessionSubs:   make(map[string]*activeSessionSub),
		peerShells:    make(map[string]*peerShellState),
		peerUpdateSeq: make(map[string]uint64),
		peerCloneSeq:  make(map[string]uint64),
	}
}

func (c *client) run(reqCtx context.Context) {
	ctxStop := context.AfterFunc(reqCtx, func() {
		c.cancel()
	})
	defer ctxStop()

	var unsubHub func()
	if c.h.peers != nil {
		unsubHub = c.h.peers.SubscribeHubEvents(c.handleHubEvent)
	}
	defer func() {
		if unsubHub != nil {
			unsubHub()
		}
		c.cancel()
		c.drainCancel()
		c.stopAllSubscriptions()
		c.wg.Wait()
	}()

	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		c.writeLoop()
	}()

	c.readLoop()
	c.cancel()
	c.drainCancel()
	<-writeDone
}

func (c *client) shutdown(code websocket.StatusCode, reason string) {
	c.mu.Lock()
	if !c.closing {
		c.closing = true
		c.closeCode = code
		c.closeReason = reason
	}
	c.mu.Unlock()
	c.cancel()
}

func (c *client) closeForReconnect(subCtx context.Context, reason string) {
	select {
	case <-c.bpCh:
		return
	default:
	}
	c.mu.Lock()
	if c.closing || subCtx.Err() != nil || c.ctx.Err() != nil {
		c.mu.Unlock()
		return
	}
	c.closing = true
	c.closeCode = websocket.StatusGoingAway
	c.closeReason = reason
	c.mu.Unlock()
	c.cancel()
}

func (c *client) finishClose() {
	c.mu.Lock()
	code, reason := c.closeCode, c.closeReason
	c.mu.Unlock()
	if code == 0 {
		code = websocket.StatusNormalClosure
		reason = "closed"
	}
	_ = c.conn.Close(code, reason)
}

func (c *client) readLoop() {
	for {
		_, raw, err := c.conn.Read(c.drainCtx)
		if err != nil {
			return
		}
		if c.ctx.Err() != nil {
			continue
		}
		var frame api.WSClientFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			continue
		}
		disc, err := frame.Discriminator()
		if err != nil {
			continue
		}
		switch disc {
		case string(api.SubscribeShellFrameTypeSubscribeShell):
			if _, err := frame.AsSubscribeShellFrame(); err == nil {
				c.handleSubscribeShell()
			}
		case string(api.SubscribeSessionFrameTypeSubscribeSession):
			if subFrame, err := frame.AsSubscribeSessionFrame(); err == nil {
				c.handleSubscribeSession(subFrame)
			}
		case string(api.SessionHistoryAckFrameTypeSessionHistoryAck):
			if ack, err := frame.AsSessionHistoryAckFrame(); err == nil {
				c.handleSessionHistoryAck(ack)
			}
		case string(api.UnsubscribeSessionFrameTypeUnsubscribeSession):
			if unsubFrame, err := frame.AsUnsubscribeSessionFrame(); err == nil {
				c.handleUnsubscribeSession(unsubFrame.SubId)
			}
		}
	}
}

func (c *client) writeLoop() {
	defer c.drainCancel()
	for {
		select {
		case <-c.bpCh:
			c.finishBackpressure(false)
			return
		case <-c.ctx.Done():
			c.finishClose()
			return
		case frame := <-c.sendCh:
			select {
			case <-c.bpCh:
				c.finishBackpressure(false)
				return
			default:
			}
			if c.ctx.Err() != nil {
				c.finishClose()
				return
			}
			if frame.subCtx != nil && frame.subCtx.Err() != nil {
				continue
			}
			if history.IsInvalidated(frame.invalidated) {
				continue
			}
			wCtx, cancel := context.WithTimeout(c.drainCtx, c.h.writeTimeout)
			err := c.conn.Write(wCtx, websocket.MessageText, frame.raw)
			cancel()
			if err != nil {
				select {
				case <-c.bpCh:
					c.finishBackpressure(true)
					return
				default:
				}
				c.cancel()
				_ = c.conn.Close(websocket.StatusGoingAway, "write failed")
				return
			}
		}
	}
}

func (c *client) finishBackpressure(writeFailed bool) {
	if !writeFailed {
		c.bpMu.Lock()
		frame := c.bpFrame
		c.bpMu.Unlock()
		if len(frame) > 0 {
			wCtx, cancel := context.WithTimeout(context.Background(), backpressureNoticeTimeout)
			_ = c.conn.Write(wCtx, websocket.MessageText, frame)
			cancel()
		}
	}
	_ = c.conn.Close(websocket.StatusPolicyViolation, "backpressure")
	c.cancel()
}

func (c *client) enqueue(raw []byte, hint *resyncHint) bool {
	return c.enqueueFrame(outboundFrame{raw: raw}, hint)
}

func (c *client) enqueueSubscription(subCtx context.Context, raw []byte, hint *resyncHint) bool {
	return c.enqueueFrame(outboundFrame{raw: raw, subCtx: subCtx}, hint)
}

func (c *client) enqueueSessionData(subCtx context.Context, invalidated <-chan struct{}, raw []byte, hint *resyncHint) bool {
	return c.enqueueFrame(outboundFrame{raw: raw, subCtx: subCtx, invalidated: invalidated}, hint)
}

func (c *client) enqueueFrame(frame outboundFrame, hint *resyncHint) bool {
	if c.ctx.Err() != nil || (frame.subCtx != nil && frame.subCtx.Err() != nil) || history.IsInvalidated(frame.invalidated) {
		return false
	}
	select {
	case <-c.bpCh:
		return false
	case <-c.ctx.Done():
		return false
	case c.sendCh <- frame:
		return true
	default:
		c.triggerBackpressure(hint)
		return false
	}
}

func (c *client) triggerBackpressure(hint *resyncHint) {
	c.bpOnce.Do(func() {
		if hint == nil {
			hint = c.firstActiveSessionHint()
		}
		if hint != nil {
			if raw, err := encodeSessionResync(hint.subID, hint.nodeID, hint.sessionID, domain.ResyncReasonBackpressure); err == nil {
				c.bpMu.Lock()
				c.bpFrame = raw
				c.bpMu.Unlock()
			}
		}
		close(c.bpCh)
	})
}

func (c *client) firstActiveSessionHint() *resyncHint {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, sub := range c.sessionSubs {
		if sub.terminal {
			continue
		}
		return &resyncHint{
			subID:     sub.subID,
			nodeID:    sub.clientNodeID,
			sessionID: sub.sessionID,
		}
	}
	return nil
}

func (c *client) stopAllSubscriptions() {
	c.mu.Lock()
	c.closing = true
	if c.shellStop != nil {
		c.shellStop()
		c.shellStop = nil
	}
	for id, entry := range c.sessionSubs {
		if entry.cancel != nil {
			entry.cancel()
		}
		delete(c.sessionSubs, id)
	}
	c.mu.Unlock()

	c.peerShellMu.Lock()
	c.peerShellCtx = nil
	for _, st := range c.peerShells {
		if st != nil && st.retryCancel != nil {
			st.retryCancel()
		}
	}
	c.peerShells = nil
	clear(c.peerUpdateSeq)
	clear(c.peerCloneSeq)
	c.peerShellMu.Unlock()
}
