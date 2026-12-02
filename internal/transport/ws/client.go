package ws

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

const (
	backpressureNoticeTimeout = 100 * time.Millisecond
	maxBufferedShellDeltas    = 4096
)

type peerShellPhase int

const (
	_ peerShellPhase = iota
	peerShellBuffering
	peerShellLive
)

type peerShellState struct {
	phase       peerShellPhase
	initGen     uint64
	epoch       string
	lastSeq     int64
	buffered    []domain.ShellDelta
	retryCancel context.CancelFunc
}

type resyncHint struct {
	subID     string
	nodeID    string
	sessionID string
}

type activeSessionSub struct {
	subID        string
	clientNodeID string
	targetNodeID string
	isLocal      bool
	sessionID    string
	generation   uint64
	cancel       context.CancelFunc
}

type client struct {
	h    *Handler
	conn *websocket.Conn

	ctx    context.Context
	cancel context.CancelFunc

	drainCtx    context.Context
	drainCancel context.CancelFunc

	sendCh chan []byte

	bpOnce  sync.Once
	bpCh    chan struct{}
	bpMu    sync.Mutex
	bpFrame []byte

	mu             sync.Mutex
	closing        bool
	localShellStop context.CancelFunc
	nextGen        uint64
	sessionSubs    map[string]*activeSessionSub

	peerShellMu     sync.Mutex
	peerShellActive bool
	peerShellGen    uint64
	peerShells      map[string]*peerShellState

	wg sync.WaitGroup
}

func newClient(h *Handler, conn *websocket.Conn) *client {
	ctx, cancel := context.WithCancel(context.Background())
	drainCtx, drainCancel := context.WithCancel(ctx)
	return &client{
		h:           h,
		conn:        conn,
		ctx:         ctx,
		cancel:      cancel,
		drainCtx:    drainCtx,
		drainCancel: drainCancel,
		sendCh:      make(chan []byte, h.sendBufferSize),
		bpCh:        make(chan struct{}),
		sessionSubs: make(map[string]*activeSessionSub),
		peerShells:  make(map[string]*peerShellState),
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
	c.cancel()
	c.drainCancel()
	_ = c.conn.Close(code, reason)
}

func (c *client) readLoop() {
	for {
		_, raw, err := c.conn.Read(c.ctx)
		if err != nil {
			return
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
		case string(api.UnsubscribeSessionFrameTypeUnsubscribeSession):
			if unsubFrame, err := frame.AsUnsubscribeSessionFrame(); err == nil {
				c.handleUnsubscribeSession(unsubFrame.SubId)
			}
		}
	}
}

func (c *client) writeLoop() {
	for {
		select {
		case <-c.bpCh:
			c.finishBackpressure(false)
			return
		case <-c.ctx.Done():
			_ = c.conn.Close(websocket.StatusNormalClosure, "closed")
			return
		case raw := <-c.sendCh:
			select {
			case <-c.bpCh:
				c.finishBackpressure(false)
				return
			default:
			}
			wCtx, cancel := context.WithTimeout(c.drainCtx, c.h.writeTimeout)
			err := c.conn.Write(wCtx, websocket.MessageText, raw)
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
	if c.ctx.Err() != nil {
		return false
	}
	select {
	case <-c.bpCh:
		return false
	case <-c.ctx.Done():
		return false
	case c.sendCh <- raw:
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
	if c.localShellStop != nil {
		c.localShellStop()
		c.localShellStop = nil
	}
	for id, entry := range c.sessionSubs {
		if entry.cancel != nil {
			entry.cancel()
		}
		delete(c.sessionSubs, id)
	}
	c.mu.Unlock()

	c.peerShellMu.Lock()
	c.peerShellActive = false
	for _, st := range c.peerShells {
		if st != nil && st.retryCancel != nil {
			st.retryCancel()
		}
	}
	c.peerShells = nil
	c.peerShellMu.Unlock()
}
