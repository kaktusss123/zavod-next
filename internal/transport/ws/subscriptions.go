package ws

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

const (
	peerShellRetryMaxAttempts = 5
	peerShellRetryBaseDelay   = 100 * time.Millisecond
	peerShellRetryMaxDelay    = 2 * time.Second
)

func isStaleShellSnapshot(st *peerShellState, snap domain.ShellSnapshot) bool {
	return st != nil &&
		st.phase == peerShellLive &&
		st.epoch != "" &&
		snap.NodeEpoch == st.epoch &&
		snap.Seq < st.lastSeq
}

func (c *client) handleSubscribeShell() {
	subCtx, cancel := context.WithCancel(c.ctx)

	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		cancel()
		return
	}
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

	var peerGen uint64
	if c.h.peers != nil {
		c.peerShellMu.Lock()
		if subCtx.Err() == nil {
			c.peerShellActive = true
			c.peerShellGen++
			peerGen = c.peerShellGen
			if c.peerShells == nil {
				c.peerShells = make(map[string]*peerShellState)
			} else {
				for nodeID, st := range c.peerShells {
					if st == nil {
						delete(c.peerShells, nodeID)
						continue
					}
					if st.retryCancel != nil {
						st.retryCancel()
						st.retryCancel = nil
					}
					if st.phase != peerShellLive {
						delete(c.peerShells, nodeID)
					}
				}
			}
		}
		c.peerShellMu.Unlock()
	}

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
			c.sendInitialPeerShells(subCtx, peerGen)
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

func (c *client) sendInitialPeerShells(ctx context.Context, gen uint64) {
	nodes, err := c.h.peers.ListPeerNodes(ctx)
	if err != nil {
		return
	}
	for _, node := range nodes {
		if ctx.Err() != nil {
			return
		}
		if node.State != domain.NodeStateOnline {
			rawStatus, encErr := encodeNodeStatus(node.NodeID, node.State, node.NodeEpoch)
			if encErr != nil {
				continue
			}
			c.peerShellMu.Lock()
			if !c.peerShellActive || c.peerShellGen != gen {
				c.peerShellMu.Unlock()
				return
			}
			if st := c.peerShells[node.NodeID]; st != nil && st.phase == peerShellLive {
				c.peerShellMu.Unlock()
				continue
			}
			ok := c.enqueue(rawStatus, nil)
			c.peerShellMu.Unlock()
			if !ok {
				return
			}
			continue
		}

		// Phase 1: buffer incoming live shell.delta frames for nodeID before FetchShellSnapshot
		// so no delta can overtake the snapshot or be dropped in the fetch window.
		// If the node is already live, preserve its live state across the snapshot refresh.
		c.peerShellMu.Lock()
		if !c.peerShellActive || c.peerShellGen != gen {
			c.peerShellMu.Unlock()
			return
		}
		st := c.peerShells[node.NodeID]
		wasLive := st != nil && st.phase == peerShellLive
		var initGen uint64
		if !wasLive {
			if st == nil {
				st = &peerShellState{}
				c.peerShells[node.NodeID] = st
			}
			if st.retryCancel != nil {
				st.retryCancel()
				st.retryCancel = nil
			}
			st.initGen++
			initGen = st.initGen
			st.phase = peerShellBuffering
			st.buffered = nil
		}
		c.peerShellMu.Unlock()

		snap, err := c.h.peers.FetchShellSnapshot(ctx, node.NodeID)
		if err != nil {
			if !wasLive {
				c.schedulePeerShellRetry(ctx, gen, node, initGen)
			}
			continue
		}

		// Phase 2: emit node.status + shell.snapshot (unless stale), flush buffered deltas with
		// epoch == snap.NodeEpoch && seq > snap.Seq in ascending seq order, then go live.
		if !c.applyFetchedShellSnapshot(ctx, gen, node, initGen, snap) {
			return
		}
	}
}

func (c *client) applyFetchedShellSnapshot(
	ctx context.Context,
	gen uint64,
	node domain.NodeInfo,
	initGen uint64,
	snap domain.ShellSnapshot,
) bool {
	epoch := snap.NodeEpoch
	if epoch == "" {
		epoch = node.NodeEpoch
	}
	rawStatus, statusErr := encodeNodeStatus(node.NodeID, domain.NodeStateOnline, epoch)
	rawSnap, snapErr := encodeShellSnapshot(snap)
	if statusErr != nil || snapErr != nil {
		return true
	}

	c.peerShellMu.Lock()
	if !c.peerShellActive || c.peerShellGen != gen || ctx.Err() != nil {
		c.peerShellMu.Unlock()
		return false
	}
	cur := c.peerShells[node.NodeID]
	if cur == nil {
		c.peerShellMu.Unlock()
		return true
	}

	switch cur.phase {
	case peerShellLive:
		if isStaleShellSnapshot(cur, snap) {
			c.peerShellMu.Unlock()
			return true
		}
		if !c.enqueue(rawStatus, nil) {
			c.peerShellMu.Unlock()
			return false
		}
		if !c.enqueue(rawSnap, nil) {
			c.peerShellMu.Unlock()
			return false
		}
		cur.initGen++
		cur.epoch = snap.NodeEpoch
		cur.lastSeq = snap.Seq
		c.peerShellMu.Unlock()
		return true

	case peerShellBuffering:
		if cur.initGen != initGen {
			c.peerShellMu.Unlock()
			return true
		}
		if !c.enqueue(rawStatus, nil) {
			c.peerShellMu.Unlock()
			return false
		}
		if !c.enqueue(rawSnap, nil) {
			c.peerShellMu.Unlock()
			return false
		}
		lastSeq, ok := c.flushBufferedShellDeltasLocked(snap, cur.buffered)
		if !ok {
			c.peerShellMu.Unlock()
			return false
		}
		if cur.retryCancel != nil {
			cur.retryCancel()
			cur.retryCancel = nil
		}
		cur.phase = peerShellLive
		cur.epoch = snap.NodeEpoch
		cur.lastSeq = lastSeq
		cur.buffered = nil
		c.peerShellMu.Unlock()
		return true

	default:
		c.peerShellMu.Unlock()
		return true
	}
}

func (c *client) schedulePeerShellRetry(ctx context.Context, gen uint64, node domain.NodeInfo, initGen uint64) {
	c.peerShellMu.Lock()
	if !c.peerShellActive || c.peerShellGen != gen || ctx.Err() != nil {
		c.peerShellMu.Unlock()
		return
	}
	cur := c.peerShells[node.NodeID]
	if cur == nil || cur.phase != peerShellBuffering || cur.initGen != initGen {
		c.peerShellMu.Unlock()
		return
	}
	if cur.retryCancel != nil {
		cur.retryCancel()
	}
	retryCtx, retryCancel := context.WithCancel(ctx)
	cur.retryCancel = retryCancel
	c.wg.Add(1)
	c.peerShellMu.Unlock()

	go func() {
		defer c.wg.Done()
		defer retryCancel()
		c.runPeerShellRetry(retryCtx, gen, node, initGen)
	}()
}

func (c *client) runPeerShellRetry(ctx context.Context, gen uint64, node domain.NodeInfo, initGen uint64) {
	delay := peerShellRetryBaseDelay
	for attempt := 0; attempt < peerShellRetryMaxAttempts; attempt++ {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		c.peerShellMu.Lock()
		cur := c.peerShells[node.NodeID]
		stillNeeded := c.peerShellActive &&
			c.peerShellGen == gen &&
			ctx.Err() == nil &&
			cur != nil &&
			cur.phase == peerShellBuffering &&
			cur.initGen == initGen
		c.peerShellMu.Unlock()
		if !stillNeeded {
			return
		}

		snap, err := c.h.peers.FetchShellSnapshot(ctx, node.NodeID)
		if err != nil {
			delay = min(delay*2, peerShellRetryMaxDelay)
			continue
		}

		c.applyFetchedShellSnapshot(ctx, gen, node, initGen, snap)
		return
	}
}

func (c *client) flushBufferedShellDeltasLocked(snap domain.ShellSnapshot, buffered []domain.ShellDelta) (int64, bool) {
	lastSeq := snap.Seq
	if len(buffered) == 0 {
		return lastSeq, true
	}
	filtered := make([]domain.ShellDelta, 0, len(buffered))
	for _, d := range buffered {
		if d.NodeEpoch == snap.NodeEpoch && d.Seq > snap.Seq {
			filtered = append(filtered, d)
		}
	}
	slices.SortFunc(filtered, func(a, b domain.ShellDelta) int {
		return cmp.Compare(a.Seq, b.Seq)
	})
	for _, d := range filtered {
		if d.Seq <= lastSeq {
			continue
		}
		raw, err := encodeShellDelta(d)
		if err != nil {
			continue
		}
		if !c.enqueue(raw, nil) {
			return lastSeq, false
		}
		lastSeq = d.Seq
	}
	return lastSeq, true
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
// including automatic recovery of open session subscriptions without browser WS reconnect.
func (c *client) handleHubEvent(ev peer.HubEvent) {
	if c.ctx.Err() != nil {
		return
	}

	switch ev.Type {
	case peer.HubEventPeerOffline:
		raw, err := encodeNodeStatus(ev.NodeID, domain.NodeStateOffline, "")
		c.peerShellMu.Lock()
		if st := c.peerShells[ev.NodeID]; st != nil && st.retryCancel != nil {
			st.retryCancel()
		}
		delete(c.peerShells, ev.NodeID)
		if err == nil {
			c.enqueue(raw, nil)
		}
		c.peerShellMu.Unlock()

	case peer.HubEventPeerOnline:
		raw, err := encodeNodeStatus(ev.NodeID, domain.NodeStateOnline, ev.NodeEpoch)
		c.peerShellMu.Lock()
		if st := c.peerShells[ev.NodeID]; st != nil && st.retryCancel != nil {
			st.retryCancel()
		}
		delete(c.peerShells, ev.NodeID)
		ok := true
		if err == nil {
			ok = c.enqueue(raw, nil)
		}
		c.peerShellMu.Unlock()
		if !ok {
			return
		}
		c.reissueRemoteSessionSubs(ev.NodeID)

	case peer.HubEventShellSnapshot:
		if ev.ShellSnapshot == nil {
			return
		}
		snap := *ev.ShellSnapshot
		raw, err := encodeShellSnapshot(snap)
		if err != nil {
			return
		}
		c.peerShellMu.Lock()
		if !c.peerShellActive {
			c.peerShellMu.Unlock()
			return
		}
		st := c.peerShells[ev.NodeID]
		if isStaleShellSnapshot(st, snap) {
			c.peerShellMu.Unlock()
			return
		}
		var buffered []domain.ShellDelta
		if st == nil {
			st = &peerShellState{}
			c.peerShells[ev.NodeID] = st
		} else if st.phase == peerShellBuffering {
			buffered = st.buffered
		}
		if !c.enqueue(raw, nil) {
			c.peerShellMu.Unlock()
			return
		}
		lastSeq, ok := c.flushBufferedShellDeltasLocked(snap, buffered)
		if !ok {
			c.peerShellMu.Unlock()
			return
		}
		if st.retryCancel != nil {
			st.retryCancel()
			st.retryCancel = nil
		}
		st.initGen++
		st.phase = peerShellLive
		st.epoch = snap.NodeEpoch
		st.lastSeq = lastSeq
		st.buffered = nil
		c.peerShellMu.Unlock()

	case peer.HubEventShellDelta:
		if ev.ShellDelta == nil {
			return
		}
		delta := *ev.ShellDelta
		c.peerShellMu.Lock()
		if !c.peerShellActive {
			c.peerShellMu.Unlock()
			return
		}
		st := c.peerShells[ev.NodeID]
		if st == nil {
			c.peerShellMu.Unlock()
			return
		}
		switch st.phase {
		case peerShellBuffering:
			if len(st.buffered) >= maxBufferedShellDeltas {
				st.buffered = nil
				c.peerShellMu.Unlock()
				c.triggerBackpressure(nil)
				return
			}
			st.buffered = append(st.buffered, delta)
			c.peerShellMu.Unlock()
		case peerShellLive:
			if st.epoch != "" && delta.NodeEpoch == st.epoch && delta.Seq <= st.lastSeq {
				c.peerShellMu.Unlock()
				return
			}
			raw, err := encodeShellDelta(delta)
			if err != nil {
				c.peerShellMu.Unlock()
				return
			}
			if !c.enqueue(raw, nil) {
				c.peerShellMu.Unlock()
				return
			}
			if delta.NodeEpoch != "" {
				st.epoch = delta.NodeEpoch
			}
			st.lastSeq = delta.Seq
			c.peerShellMu.Unlock()
		default:
			c.peerShellMu.Unlock()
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
