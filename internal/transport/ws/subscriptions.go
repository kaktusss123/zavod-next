package ws

import (
	"context"
	"errors"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

func (c *client) handleSubscribeShell() {
	subCtx, cancel := context.WithCancel(c.ctx)

	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		cancel()
		return
	}
	c.shellSubscribed = true
	if c.localShellStop != nil {
		c.localShellStop()
	}
	c.localShellStop = cancel
	if c.h.engine != nil {
		c.wg.Add(1)
	}
	if c.h.peers != nil {
		c.wg.Add(1)
	}
	c.mu.Unlock()

	if c.h.engine != nil {
		go func() {
			defer c.wg.Done()
			defer cancel()
			c.runLocalShellSub(subCtx)
		}()
	}

	if c.h.peers != nil {
		go func() {
			defer c.wg.Done()
			c.sendInitialPeerShells(subCtx)
		}()
	}
}

func (c *client) runLocalShellSub(ctx context.Context) {
	sub, err := c.h.engine.SubscribeShell(ctx)
	if err != nil {
		return
	}
	defer sub.Close()

	if raw, err := encodeShellSnapshot(sub.Snapshot()); err == nil {
		if !c.enqueue(raw, nil) {
			return
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case delta, ok := <-sub.Events():
			if !ok {
				return
			}
			raw, err := encodeShellDelta(delta)
			if err != nil {
				continue
			}
			if !c.enqueue(raw, nil) {
				return
			}
		}
	}
}

func (c *client) sendInitialPeerShells(ctx context.Context) {
	nodes, err := c.h.peers.ListPeerNodes(ctx)
	if err != nil {
		return
	}
	for _, node := range nodes {
		if ctx.Err() != nil {
			return
		}
		if raw, err := encodeNodeStatus(node.NodeID, node.State, node.NodeEpoch); err == nil {
			if !c.enqueue(raw, nil) {
				return
			}
		}
		if node.State == domain.NodeStateOnline {
			snap, err := c.h.peers.FetchShellSnapshot(ctx, node.NodeID)
			if err != nil {
				continue
			}
			if raw, err := encodeShellSnapshot(snap); err == nil {
				if !c.enqueue(raw, nil) {
					return
				}
			}
		}
	}
}

func (c *client) handleSubscribeSession(req api.SubscribeSessionFrame) {
	if req.SubId == "" || req.NodeId == "" || req.SessionId == "" {
		return
	}

	localID := c.h.localNodeID(c.ctx)
	isLocal := req.NodeId == "local" || (localID != "" && req.NodeId == localID)
	targetNodeID := req.NodeId
	if isLocal && localID != "" {
		targetNodeID = localID
	}

	afterEpoch := ""
	if req.AfterEpoch != nil {
		afterEpoch = *req.AfterEpoch
	}
	var afterSeq int64
	if req.AfterSeq != nil {
		afterSeq = *req.AfterSeq
	}

	subCtx, cancel := context.WithCancel(c.ctx)

	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		cancel()
		return
	}
	if prev, ok := c.sessionSubs[req.SubId]; ok && prev.cancel != nil {
		prev.cancel()
	}
	c.nextGen++
	entry := &activeSessionSub{
		subID:        req.SubId,
		clientNodeID: req.NodeId,
		targetNodeID: targetNodeID,
		isLocal:      isLocal,
		sessionID:    req.SessionId,
		generation:   c.nextGen,
		cancel:       cancel,
	}
	c.sessionSubs[req.SubId] = entry
	c.wg.Add(1)
	c.mu.Unlock()

	c.launchSessionSub(subCtx, entry, afterEpoch, afterSeq, false)
}

func (c *client) handleUnsubscribeSession(subID string) {
	c.mu.Lock()
	if entry, ok := c.sessionSubs[subID]; ok {
		if entry.cancel != nil {
			entry.cancel()
		}
		delete(c.sessionSubs, subID)
	}
	c.mu.Unlock()
}

func (c *client) launchSessionSub(subCtx context.Context, entry *activeSessionSub, afterEpoch string, afterSeq int64, isReconnect bool) {
	go func() {
		defer c.wg.Done()

		var (
			sub domain.SessionSubscription
			err error
		)
		if entry.isLocal {
			if c.h.engine == nil {
				return
			}
			sub, err = c.h.engine.SubscribeSession(subCtx, entry.sessionID, afterEpoch, afterSeq)
		} else {
			if c.h.peers == nil {
				return
			}
			sub, err = c.h.peers.SubscribeSession(subCtx, entry.targetNodeID, entry.sessionID, afterEpoch, afterSeq)
		}

		if err != nil {
			if isReconnect && !errors.Is(err, domain.ErrNodeOffline) && subCtx.Err() == nil {
				if raw, encErr := encodeSessionResync(entry.subID, entry.clientNodeID, entry.sessionID, domain.ResyncReasonNodeReconnected); encErr == nil {
					c.enqueue(raw, &resyncHint{subID: entry.subID, nodeID: entry.clientNodeID, sessionID: entry.sessionID})
				}
			}
			return
		}
		defer sub.Close()

		hint := &resyncHint{
			subID:     entry.subID,
			nodeID:    entry.clientNodeID,
			sessionID: entry.sessionID,
		}

		init := sub.Initial()
		nodeEpoch := init.NodeEpoch
		switch {
		case init.Snapshot != nil:
			if nodeEpoch == "" {
				nodeEpoch = init.Snapshot.NodeEpoch
			}
			raw, encErr := encodeSessionSnapshot(entry.subID, entry.clientNodeID, *init.Snapshot)
			if encErr != nil || !c.enqueue(raw, hint) {
				return
			}
		case init.ResyncReason != "":
			raw, encErr := encodeSessionResync(entry.subID, entry.clientNodeID, entry.sessionID, init.ResyncReason)
			if encErr == nil {
				c.enqueue(raw, hint)
			}
			return
		default:
			if len(init.Events) > 0 {
				raw, encErr := encodeSessionEvents(entry.subID, entry.clientNodeID, entry.sessionID, nodeEpoch, init.Events)
				if encErr != nil || !c.enqueue(raw, hint) {
					return
				}
			}
		}

		for {
			select {
			case <-subCtx.Done():
				return
			case reason, ok := <-sub.Resync():
				if ok && reason != "" {
					if raw, encErr := encodeSessionResync(entry.subID, entry.clientNodeID, entry.sessionID, reason); encErr == nil {
						c.enqueue(raw, hint)
					}
				}
				return
			case ev, ok := <-sub.Events():
				if !ok {
					select {
					case reason, rok := <-sub.Resync():
						if rok && reason != "" {
							if raw, encErr := encodeSessionResync(entry.subID, entry.clientNodeID, entry.sessionID, reason); encErr == nil {
								c.enqueue(raw, hint)
							}
						}
					default:
					}
					return
				}
				raw, encErr := encodeSessionEvents(entry.subID, entry.clientNodeID, entry.sessionID, nodeEpoch, []domain.StreamEvent{ev})
				if encErr != nil {
					continue
				}
				if !c.enqueue(raw, hint) {
					return
				}
			}
		}
	}()
}

// handleHubEvent handles asynchronous peer node online/offline and shell fan-out events,
// including F2 automatic recovery of open session subscriptions without browser WS reconnect.
func (c *client) handleHubEvent(ev peer.HubEvent) {
	if c.ctx.Err() != nil {
		return
	}

	switch ev.Type {
	case peer.HubEventPeerOffline:
		if raw, err := encodeNodeStatus(ev.NodeID, domain.NodeStateOffline, ""); err == nil {
			c.enqueue(raw, nil)
		}

	case peer.HubEventPeerOnline:
		if raw, err := encodeNodeStatus(ev.NodeID, domain.NodeStateOnline, ev.NodeEpoch); err == nil {
			if !c.enqueue(raw, nil) {
				return
			}
		}
		c.reissueRemoteSessionSubs(ev.NodeID)

	case peer.HubEventShellSnapshot:
		if ev.ShellSnapshot == nil || !c.isShellSubscribed() {
			return
		}
		if raw, err := encodeShellSnapshot(*ev.ShellSnapshot); err == nil {
			c.enqueue(raw, nil)
		}

	case peer.HubEventShellDelta:
		if ev.ShellDelta == nil || !c.isShellSubscribed() {
			return
		}
		if raw, err := encodeShellDelta(*ev.ShellDelta); err == nil {
			c.enqueue(raw, nil)
		}
	}
}

func (c *client) reissueRemoteSessionSubs(nodeID string) {
	type relaunch struct {
		ctx   context.Context
		entry *activeSessionSub
	}
	var toRelaunch []relaunch

	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		return
	}
	for subID, entry := range c.sessionSubs {
		if entry.isLocal || entry.targetNodeID != nodeID {
			continue
		}
		if entry.cancel != nil {
			entry.cancel()
		}
		subCtx, cancel := context.WithCancel(c.ctx)
		c.nextGen++
		next := &activeSessionSub{
			subID:        entry.subID,
			clientNodeID: entry.clientNodeID,
			targetNodeID: entry.targetNodeID,
			isLocal:      false,
			sessionID:    entry.sessionID,
			generation:   c.nextGen,
			cancel:       cancel,
		}
		c.sessionSubs[subID] = next
		c.wg.Add(1)
		toRelaunch = append(toRelaunch, relaunch{ctx: subCtx, entry: next})
	}
	c.mu.Unlock()

	for _, r := range toRelaunch {
		// Re-subscribe with empty afterEpoch/afterSeq so remote node returns a fresh full session.snapshot
		// containing all offline turns, events, and queue edits on the same subId and same browser WS.
		c.launchSessionSub(r.ctx, r.entry, "", 0, true)
	}
}
