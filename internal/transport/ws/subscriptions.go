package ws

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
	"github.com/kaktusss123/zavod-next/internal/transport/history"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

const (
	localShellRetryDelay      = 100 * time.Millisecond
	peerShellRetryMaxAttempts = 5
	peerShellRetryBaseDelay   = 100 * time.Millisecond
	peerShellRetryMaxDelay    = 2 * time.Second
	peerUpdateFetchTimeout    = 5 * time.Second
)

type peerUpdateReader interface {
	GetUpdateStatus(ctx context.Context, nodeID string) (domain.NodeUpdateStatus, error)
}

type peerProjectCloneReader interface {
	ListProjectClones(ctx context.Context, nodeID string) ([]domain.ProjectCloneJob, error)
}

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
	if c.shellStop != nil {
		c.shellStop()
	}
	c.shellStop = cancel
	updSvc, hasLocalUpdates := c.h.engine.(domain.NodeUpdateService)
	cloneSvc, hasLocalClones := c.h.engine.(domain.ProjectCloneJobService)
	capSvc, hasLocalCaps := c.h.engine.(domain.NodeCapabilitiesService)
	if c.h.engine != nil {
		c.wg.Add(1)
	}
	if hasLocalUpdates {
		c.wg.Add(1)
	}
	if hasLocalClones {
		c.wg.Add(1)
	}
	if hasLocalCaps {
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
			c.peerShellCtx = subCtx
			c.peerShellGen++
			peerGen = c.peerShellGen
			for _, st := range c.peerShells {
				if st.retryCancel != nil {
					st.retryCancel()
					st.retryCancel = nil
				}
				st.initGen++
				st.recoveryInFlight = false
				st.nextRecoveryAt = time.Time{}
				st.seenDeltaSeq = 0
				if st.phase == peerShellBuffering {
					st.phase = peerShellAwaiting
					st.buffered = nil
					st.bufferedTitleStates = nil
				}
			}
		}
		c.peerShellMu.Unlock()
	}

	if c.h.engine != nil {
		go func() {
			defer c.wg.Done()
			c.runLocalShellSub(subCtx)
		}()
	}

	if hasLocalUpdates {
		go func() {
			defer c.wg.Done()
			c.runLocalUpdateSub(subCtx, updSvc)
		}()
	}

	if hasLocalClones {
		go func() {
			defer c.wg.Done()
			c.runLocalProjectCloneSub(subCtx, cloneSvc)
		}()
	}

	if hasLocalCaps {
		go func() {
			defer c.wg.Done()
			c.runLocalCapabilitiesSub(subCtx, capSvc)
		}()
	}

	if c.h.peers != nil {
		go func() {
			defer c.wg.Done()
			c.sendInitialPeerShells(subCtx, peerGen)
		}()
	}
}

func (c *client) runLocalUpdateSub(ctx context.Context, svc domain.NodeUpdateService) {
	sub, err := svc.SubscribeUpdates(ctx)
	if err != nil {
		return
	}
	defer sub.Close()

	nodeID := c.h.localNodeID(ctx)
	if nodeID == "" {
		return
	}

	send := func(status domain.NodeUpdateStatus) bool {
		raw, encErr := encodeNodeUpdate(nodeID, status)
		if encErr != nil {
			return true
		}
		return c.enqueueSubscription(ctx, raw, nil)
	}

	if !send(sub.Initial()) {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case status, ok := <-sub.Events():
			if !ok {
				return
			}
			if !send(status) {
				return
			}
		}
	}
}

func (c *client) runLocalProjectCloneSub(ctx context.Context, svc domain.ProjectCloneJobService) {
	sub, err := svc.SubscribeProjectClones(ctx)
	if err != nil {
		return
	}
	defer sub.Close()

	nodeID := c.h.localNodeID(ctx)
	if nodeID == "" {
		return
	}

	send := func(jobs []domain.ProjectCloneJob) bool {
		raw, encErr := encodeNodeProjectClones(nodeID, jobs)
		if encErr != nil {
			return true
		}
		return c.enqueueSubscription(ctx, raw, nil)
	}

	if !send(sub.Initial()) {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case jobs, ok := <-sub.Events():
			if !ok {
				return
			}
			if !send(jobs) {
				return
			}
		}
	}
}

func (c *client) runLocalCapabilitiesSub(ctx context.Context, svc domain.NodeCapabilitiesService) {
	sub, err := svc.SubscribeCapabilities(ctx)
	if err != nil {
		return
	}
	defer sub.Close()

	nodeID := c.h.localNodeID(ctx)
	if nodeID == "" {
		return
	}

	for {
		select {
		case <-ctx.Done():
			return
		case caps, ok := <-sub.Events():
			if !ok {
				return
			}
			raw, encErr := encodeNodeCapabilities(nodeID, caps)
			if encErr != nil {
				continue
			}
			if !c.enqueueSubscription(ctx, raw, nil) {
				return
			}
		}
	}
}

func (c *client) runLocalShellSub(ctx context.Context) {
	for ctx.Err() == nil && c.forwardLocalShell(ctx) {
		// Limit the retry rate if the broker overflows again while rebuilding the feed.
		timer := time.NewTimer(localShellRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-c.bpCh:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (c *client) forwardLocalShell(ctx context.Context) (needsResync bool) {
	// Subscribe to ephemeral title-generation notifications BEFORE opening the
	// shell snapshot so any stop/start transition during snapshot assembly is
	// buffered and delivered strictly after shell.snapshot.
	var (
		titleSub    domain.TitleStateSubscription
		titleEvents <-chan domain.SessionTitleState
	)
	if titleSvc, ok := c.h.engine.(domain.SessionTitleStateService); ok {
		ts, err := titleSvc.SubscribeTitleState(ctx)
		if err == nil {
			titleSub = ts
			titleEvents = ts.Events()
			defer titleSub.Close()
		}
	}

	sub, err := c.h.engine.SubscribeShell(ctx)
	if err != nil {
		c.closeForReconnect(ctx, "local shell subscribe failed")
		return false
	}
	defer sub.Close()

	snap := sub.Snapshot()
	nodeID := snap.NodeID
	if nodeID == "" {
		nodeID = c.h.localNodeID(ctx)
	}
	raw, err := encodeShellSnapshot(snap)
	if err != nil {
		c.closeForReconnect(ctx, "local shell snapshot encode failed")
		return false
	}
	if !c.enqueueSubscription(ctx, raw, nil) {
		return false
	}

	for {
		select {
		case <-ctx.Done():
			return false
		case delta, ok := <-sub.Events():
			if !ok {
				return sub.NeedsResync()
			}
			raw, err := encodeShellDelta(delta)
			if err != nil {
				c.closeForReconnect(ctx, "local shell delta encode failed")
				return false
			}
			if !c.enqueueSubscription(ctx, raw, nil) {
				return false
			}
		case state, ok := <-titleEvents:
			if !ok {
				titleEvents = nil
				continue
			}
			if nodeID == "" {
				continue
			}
			raw, encErr := encodeSessionTitleState(nodeID, state)
			if encErr != nil {
				continue
			}
			if !c.enqueueSubscription(ctx, raw, nil) {
				return false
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
			if c.peerShellCtx == nil || c.peerShellGen != gen {
				c.peerShellMu.Unlock()
				return
			}
			if st := c.peerShells[node.NodeID]; st != nil && st.phase != peerShellOffline {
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

		c.peerShellMu.Lock()
		if c.peerShellCtx == nil || c.peerShellGen != gen || ctx.Err() != nil {
			c.peerShellMu.Unlock()
			return
		}
		st := c.peerShells[node.NodeID]
		if st == nil {
			st = &peerShellState{}
			c.peerShells[node.NodeID] = st
		}
		if st.phase == peerShellOffline {
			c.peerShellMu.Unlock()
			continue
		}
		wasLive := st.phase == peerShellLive
		if !wasLive {
			if st.retryCancel != nil {
				st.retryCancel()
				st.retryCancel = nil
			}
			st.phase = peerShellBuffering
			st.recoveryInFlight = false
			st.nextRecoveryAt = time.Time{}
			st.seenDeltaSeq = 0
		}
		st.initGen++
		initGen := st.initGen
		c.peerShellMu.Unlock()

		complete, keepGoing := c.fetchPeerShell(ctx, gen, node.NodeID, st, initGen)
		if !keepGoing {
			return
		}
		if !complete && !wasLive {
			c.schedulePeerShellRetry(ctx, gen, node.NodeID, st, initGen)
		}
		if node.SupportsUpdates {
			c.fetchInitialPeerUpdate(ctx, gen, node.NodeID)
		}
		if node.SupportsProjectCloneJobs {
			c.fetchInitialPeerProjectClones(ctx, gen, node.NodeID)
		}
	}
}

func (c *client) fetchInitialPeerUpdate(ctx context.Context, gen uint64, nodeID string) {
	updPeers, ok := c.h.peers.(peerUpdateReader)
	if !ok {
		return
	}
	c.peerShellMu.Lock()
	if c.peerShellCtx == nil || c.peerShellGen != gen || ctx.Err() != nil {
		c.peerShellMu.Unlock()
		return
	}
	startSeq := c.peerUpdateSeq[nodeID]
	c.wg.Add(1)
	c.peerShellMu.Unlock()

	go func() {
		defer c.wg.Done()
		reqCtx, cancel := context.WithTimeout(ctx, peerUpdateFetchTimeout)
		defer cancel()
		status, err := updPeers.GetUpdateStatus(reqCtx, nodeID)
		if err != nil {
			return
		}
		raw, encErr := encodeNodeUpdate(nodeID, status)
		if encErr != nil {
			return
		}
		c.peerShellMu.Lock()
		if c.peerShellCtx == nil || c.peerShellGen != gen || ctx.Err() != nil || c.peerUpdateSeq[nodeID] != startSeq {
			c.peerShellMu.Unlock()
			return
		}
		c.enqueueSubscription(ctx, raw, nil)
		c.peerShellMu.Unlock()
	}()
}

func (c *client) fetchInitialPeerProjectClones(ctx context.Context, gen uint64, nodeID string) {
	clonePeers, ok := c.h.peers.(peerProjectCloneReader)
	if !ok {
		return
	}
	c.peerShellMu.Lock()
	if c.peerShellCtx == nil || c.peerShellGen != gen || ctx.Err() != nil {
		c.peerShellMu.Unlock()
		return
	}
	startSeq := c.peerCloneSeq[nodeID]
	c.wg.Add(1)
	c.peerShellMu.Unlock()

	go func() {
		defer c.wg.Done()
		reqCtx, cancel := context.WithTimeout(ctx, peerUpdateFetchTimeout)
		defer cancel()
		jobs, err := clonePeers.ListProjectClones(reqCtx, nodeID)
		if err != nil {
			return
		}
		raw, encErr := encodeNodeProjectClones(nodeID, jobs)
		if encErr != nil {
			return
		}
		c.peerShellMu.Lock()
		if c.peerShellCtx == nil || c.peerShellGen != gen || ctx.Err() != nil || c.peerCloneSeq[nodeID] != startSeq {
			c.peerShellMu.Unlock()
			return
		}
		c.enqueueSubscription(ctx, raw, nil)
		c.peerShellMu.Unlock()
	}()
}

// A shell fetch only owns the state it opened. A lifecycle event replaces that state,
// and a pushed snapshot takes ownership by advancing its generation.
func (c *client) fetchPeerShell(
	ctx context.Context,
	gen uint64,
	nodeID string,
	st *peerShellState,
	initGen uint64,
) (complete, keepGoing bool) {
	snap, err := c.h.peers.FetchShellSnapshot(ctx, nodeID)

	c.peerShellMu.Lock()
	defer c.peerShellMu.Unlock()
	if c.peerShellCtx == nil || c.peerShellGen != gen || ctx.Err() != nil {
		return true, false
	}
	if c.peerShells[nodeID] != st || st.initGen != initGen {
		return true, true
	}
	if err != nil || (st.announcedEpoch != "" && snap.NodeEpoch != st.announcedEpoch) {
		return false, true
	}
	if st.phase == peerShellLive && (snap.NodeEpoch != st.epoch || isStaleShellSnapshot(st, snap)) {
		return true, true
	}
	rawStatus, statusErr := encodeNodeStatus(nodeID, domain.NodeStateOnline, snap.NodeEpoch)
	rawSnap, snapErr := encodeShellSnapshot(snap)
	if statusErr != nil || snapErr != nil {
		return false, true
	}
	if !c.enqueue(rawStatus, nil) || !c.enqueue(rawSnap, nil) {
		return true, false
	}
	return true, c.finishPeerShellSnapshot(nodeID, st, snap)
}

func (c *client) finishPeerShellSnapshot(nodeID string, st *peerShellState, snap domain.ShellSnapshot) bool {
	lastSeq, ok := c.flushBufferedShellDeltasLocked(snap, st.buffered)
	if !ok {
		return false
	}
	if !c.flushBufferedTitleStatesLocked(nodeID, snap, st.bufferedTitleStates) {
		return false
	}
	if st.retryCancel != nil {
		st.retryCancel()
		st.retryCancel = nil
	}
	needCatchup := st.seenDeltaSeq > lastSeq
	sameEpochFollowUp := st.epoch != "" && st.epoch == snap.NodeEpoch
	nextAt := st.nextRecoveryAt
	st.seenDeltaSeq = 0
	st.recoveryInFlight = false
	st.nextRecoveryAt = time.Time{}
	st.initGen++
	st.epoch = snap.NodeEpoch
	st.lastSeq = lastSeq
	st.buffered = nil
	st.bufferedTitleStates = nil
	if needCatchup && c.peerShellCtx != nil && c.peerShellCtx.Err() == nil {
		// Unbuffered deltas arrived past the fetched snapshot sequence; keep awaiting
		// so later deltas cannot skip past the gap before a catch-up snapshot arrives.
		st.phase = peerShellAwaiting
		now := time.Now()
		var delay time.Duration
		if sameEpochFollowUp && !nextAt.IsZero() && now.Before(nextAt) {
			delay = min(nextAt.Sub(now), peerShellRetryMaxDelay)
		}
		c.spawnPeerShellRecoveryLocked(c.peerShellCtx, c.peerShellGen, nodeID, st, now, delay)
		return true
	}
	st.phase = peerShellLive
	return true
}

func (c *client) maybeStartPeerShellRecoveryLocked(nodeID string, st *peerShellState, now time.Time) {
	if c.peerShellCtx == nil || c.peerShellCtx.Err() != nil {
		return
	}
	if st.recoveryInFlight || (!st.nextRecoveryAt.IsZero() && now.Before(st.nextRecoveryAt)) {
		return
	}
	c.spawnPeerShellRecoveryLocked(c.peerShellCtx, c.peerShellGen, nodeID, st, now, 0)
}

func (c *client) spawnPeerShellRecoveryLocked(
	ctx context.Context,
	gen uint64,
	nodeID string,
	st *peerShellState,
	now time.Time,
	delay time.Duration,
) {
	if st.retryCancel != nil {
		st.retryCancel()
		st.retryCancel = nil
	}
	recCtx, recCancel := context.WithCancel(ctx)
	st.retryCancel = recCancel
	st.recoveryInFlight = true
	st.nextRecoveryAt = now.Add(delay + peerShellRetryMaxDelay)
	st.initGen++
	initGen := st.initGen
	c.wg.Add(1)

	go func() {
		defer func() {
			recCancel()
			c.peerShellMu.Lock()
			if c.peerShells[nodeID] == st && st.initGen == initGen {
				st.recoveryInFlight = false
				st.retryCancel = nil
			}
			c.peerShellMu.Unlock()
			c.wg.Done()
		}()
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-recCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		c.fetchPeerShell(recCtx, gen, nodeID, st, initGen)
	}()
}

func (c *client) schedulePeerShellRetry(ctx context.Context, gen uint64, nodeID string, st *peerShellState, initGen uint64) {
	c.peerShellMu.Lock()
	if !c.needsPeerShellRetry(ctx, gen, nodeID, st, initGen) {
		c.peerShellMu.Unlock()
		return
	}
	retryCtx, retryCancel := context.WithCancel(ctx)
	st.retryCancel = retryCancel
	c.wg.Add(1)
	c.peerShellMu.Unlock()

	go func() {
		defer c.wg.Done()
		defer retryCancel()
		c.runPeerShellRetry(retryCtx, gen, nodeID, st, initGen)
	}()
}

func (c *client) needsPeerShellRetry(ctx context.Context, gen uint64, nodeID string, st *peerShellState, initGen uint64) bool {
	return c.peerShellCtx != nil &&
		c.peerShellGen == gen &&
		ctx.Err() == nil &&
		c.peerShells[nodeID] == st &&
		st.phase == peerShellBuffering &&
		st.initGen == initGen
}

func (c *client) runPeerShellRetry(ctx context.Context, gen uint64, nodeID string, st *peerShellState, initGen uint64) {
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
		stillNeeded := c.needsPeerShellRetry(ctx, gen, nodeID, st, initGen)
		c.peerShellMu.Unlock()
		if !stillNeeded {
			return
		}

		complete, _ := c.fetchPeerShell(ctx, gen, nodeID, st, initGen)
		if complete {
			return
		}
		delay = min(delay*2, peerShellRetryMaxDelay)
	}

	c.peerShellMu.Lock()
	defer c.peerShellMu.Unlock()
	if c.needsPeerShellRetry(ctx, gen, nodeID, st, initGen) {
		st.phase = peerShellAwaiting
		st.buffered = nil
		st.bufferedTitleStates = nil
		st.retryCancel = nil
		st.recoveryInFlight = false
		st.nextRecoveryAt = time.Time{}
		st.seenDeltaSeq = 0
	}
}

func (c *client) flushBufferedTitleStatesLocked(nodeID string, snap domain.ShellSnapshot, buffered []bufferedTitleState) bool {
	if len(buffered) == 0 {
		return true
	}
	targetNodeID := nodeID
	if targetNodeID == "" {
		targetNodeID = snap.NodeID
	}
	for _, b := range buffered {
		if b.nodeEpoch != "" && snap.NodeEpoch != "" && b.nodeEpoch != snap.NodeEpoch {
			continue
		}
		raw, err := encodeSessionTitleState(targetNodeID, b.state)
		if err != nil {
			continue
		}
		if !c.enqueue(raw, nil) {
			return false
		}
	}
	return true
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
	entry := &activeSessionSub{
		subID:           req.SubId,
		clientNodeID:    req.NodeId,
		targetNodeID:    targetNodeID,
		isLocal:         isLocal,
		sessionID:       req.SessionId,
		cancel:          cancel,
		historyPages:    req.HistoryPages != nil && *req.HistoryPages,
		deferToolBodies: req.DeferToolBodies != nil && *req.DeferToolBodies,
	}
	c.sessionSubs[req.SubId] = entry
	c.wg.Add(1)
	c.mu.Unlock()

	c.launchSessionSub(subCtx, entry, afterEpoch, afterSeq)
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

func (c *client) launchSessionSub(subCtx context.Context, entry *activeSessionSub, afterEpoch string, afterSeq int64) {
	go func() {
		defer c.wg.Done()

		var (
			sub domain.SessionSubscription
			err error
		)
		hint := &resyncHint{
			subID:     entry.subID,
			nodeID:    entry.clientNodeID,
			sessionID: entry.sessionID,
		}

		streamed := false
		send := func(pageCtx context.Context, page domain.SessionHistoryPage) error {
			streamed = true
			return c.sendSessionHistory(pageCtx, entry, page, hint)
		}
		sub, err = c.openSessionSub(subCtx, entry, afterEpoch, afterSeq, send)

		sendError := func(err error) {
			_, response := convert.MapError(err)
			if response.Code == api.ErrorCodeNotFound {
				var terminalCtx context.Context
				c.mu.Lock()
				if subCtx.Err() == nil && c.sessionSubs[entry.subID] == entry {
					terminalCtx = c.markSessionMissingLocked(entry)
				}
				c.mu.Unlock()
				if terminalCtx != nil {
					c.sendSessionMissing(terminalCtx, entry)
				}
				return
			}
			if raw, encErr := encodeSessionSubscriptionError(hint.subID, hint.nodeID, hint.sessionID, response.Code); encErr == nil {
				c.enqueueSubscription(subCtx, raw, hint)
			}
		}
		if err != nil {
			sendError(err)
			return
		}
		defer sub.Close()
		defer func() {
			if err := sub.Err(); err != nil {
				sendError(err)
			}
		}()
		if sub.Err() != nil {
			return
		}

		invalidated := history.Invalidated(sub)
		sendPendingResync := func() {
			if reason := sub.Initial().ResyncReason; reason != "" {
				if raw, encErr := encodeSessionResync(entry.subID, entry.clientNodeID, entry.sessionID, reason); encErr == nil {
					c.enqueueSubscription(subCtx, raw, hint)
				}
				return
			}
			select {
			case reason, ok := <-sub.Resync():
				if ok && reason != "" {
					if raw, encErr := encodeSessionResync(entry.subID, entry.clientNodeID, entry.sessionID, reason); encErr == nil {
						c.enqueueSubscription(subCtx, raw, hint)
					}
				}
			case <-subCtx.Done():
			}
		}

		init := sub.Initial()
		nodeEpoch := init.NodeEpoch
		switch {
		case init.ResyncReason != "":
			raw, encErr := encodeSessionResync(entry.subID, entry.clientNodeID, entry.sessionID, init.ResyncReason)
			if encErr == nil {
				c.enqueueSubscription(subCtx, raw, hint)
			}
			return
		case streamed:
			// The completed pages already initialized this subscription.
		case init.Snapshot != nil:
			if nodeEpoch == "" {
				nodeEpoch = init.Snapshot.NodeEpoch
			}
			raw, encErr := encodeSessionSnapshot(entry.subID, entry.clientNodeID, *init.Snapshot)
			if encErr != nil {
				return
			}
			if !c.enqueueSessionData(subCtx, invalidated, raw, hint) {
				if history.IsInvalidated(invalidated) {
					sendPendingResync()
				}
				return
			}
		default:
			// A batch with no new events still acknowledges successful catch-up.
			raw, encErr := encodeSessionEvents(entry.subID, entry.clientNodeID, entry.sessionID, nodeEpoch, init.Events)
			if encErr != nil {
				return
			}
			if !c.enqueueSessionData(subCtx, invalidated, raw, hint) {
				if history.IsInvalidated(invalidated) {
					sendPendingResync()
				}
				return
			}
		}

		for {
			select {
			case <-subCtx.Done():
				return
			case reason, ok := <-sub.Resync():
				if ok && reason != "" {
					if raw, encErr := encodeSessionResync(entry.subID, entry.clientNodeID, entry.sessionID, reason); encErr == nil {
						c.enqueueSubscription(subCtx, raw, hint)
					}
				}
				return
			case ev, ok := <-sub.Events():
				if !ok {
					select {
					case reason, rok := <-sub.Resync():
						if rok && reason != "" {
							if raw, encErr := encodeSessionResync(entry.subID, entry.clientNodeID, entry.sessionID, reason); encErr == nil {
								c.enqueueSubscription(subCtx, raw, hint)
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
				if !c.enqueueSessionData(subCtx, invalidated, raw, hint) {
					if history.IsInvalidated(invalidated) {
						sendPendingResync()
					}
					return
				}
			}
		}
	}()
}

// Stop the stream, but keep its terminal frame valid until this subscription
// ID is unsubscribed or reused. The caller holds c.mu.
func (c *client) markSessionMissingLocked(entry *activeSessionSub) context.Context {
	if entry.terminal {
		return nil
	}
	entry.terminal = true
	entry.cancel()
	terminalCtx, cancel := context.WithCancel(c.ctx)
	entry.cancel = cancel
	return terminalCtx
}

func (c *client) sendSessionMissing(ctx context.Context, entry *activeSessionSub) {
	hint := &resyncHint{subID: entry.subID, nodeID: entry.clientNodeID, sessionID: entry.sessionID}
	if raw, err := encodeSessionSubscriptionError(hint.subID, hint.nodeID, hint.sessionID, api.ErrorCodeNotFound); err == nil {
		c.enqueueSubscription(ctx, raw, hint)
	}
}

func (c *client) closeRemovedSessionSubs(nodeID string, removedIDs map[string]struct{}) {
	type notice struct {
		ctx context.Context
		sub *activeSessionSub
	}
	var notices []notice
	c.mu.Lock()
	for _, sub := range c.sessionSubs {
		if _, removed := removedIDs[sub.sessionID]; removed && !sub.isLocal && sub.targetNodeID == nodeID {
			if ctx := c.markSessionMissingLocked(sub); ctx != nil {
				notices = append(notices, notice{ctx: ctx, sub: sub})
			}
		}
	}
	c.mu.Unlock()
	for _, n := range notices {
		c.sendSessionMissing(n.ctx, n.sub)
	}
}

// handleHubEvent handles asynchronous peer node online/offline and shell fan-out events,
// including automatic recovery of open session subscriptions without browser WS reconnect.
func (c *client) handleHubEvent(ev peer.HubEvent) {
	if c.ctx.Err() != nil {
		return
	}

	switch ev.Type {
	case peer.HubEventPeerOffline, peer.HubEventPeerOnline:
		// Invalidate older session frames before publishing the new node state.
		c.mu.Lock()
		for _, sub := range c.sessionSubs {
			if !sub.terminal && !sub.isLocal && sub.targetNodeID == ev.NodeID {
				sub.cancel()
			}
		}
		c.mu.Unlock()

		state := domain.NodeStateOnline
		next := &peerShellState{announcedEpoch: ev.NodeEpoch}
		if ev.Type == peer.HubEventPeerOffline {
			state = domain.NodeStateOffline
			next.phase = peerShellOffline
		}

		c.peerShellMu.Lock()
		if c.ctx.Err() != nil {
			c.peerShellMu.Unlock()
			return
		}
		if st := c.peerShells[ev.NodeID]; st != nil && st.retryCancel != nil {
			st.retryCancel()
		}
		c.peerShells[ev.NodeID] = next
		c.peerUpdateSeq[ev.NodeID]++
		c.peerCloneSeq[ev.NodeID]++
		ctx, gen := c.peerShellCtx, c.peerShellGen
		if state == domain.NodeStateOnline && ctx != nil {
			next.phase = peerShellBuffering
		}
		raw, err := encodeNodeStatus(ev.NodeID, state, ev.NodeEpoch)
		ok := err == nil && c.enqueue(raw, nil)
		c.peerShellMu.Unlock()

		if ok && state == domain.NodeStateOnline {
			c.reissueRemoteSessionSubs(ev.NodeID)
			if ctx != nil {
				// The tunnel normally pushes its baseline first. Fall back to an
				// explicit snapshot fetch if that startup subscription fails.
				c.schedulePeerShellRetry(ctx, gen, ev.NodeID, next, 0)
			}
		}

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
		if c.peerShellCtx == nil {
			c.peerShellMu.Unlock()
			return
		}
		st := c.peerShells[ev.NodeID]
		if st == nil {
			st = &peerShellState{}
			c.peerShells[ev.NodeID] = st
		}
		if st.phase == peerShellOffline ||
			(st.announcedEpoch != "" && st.announcedEpoch != snap.NodeEpoch) ||
			isStaleShellSnapshot(st, snap) {
			c.peerShellMu.Unlock()
			return
		}
		if c.enqueue(raw, nil) {
			c.finishPeerShellSnapshot(ev.NodeID, st, snap)
		}
		c.peerShellMu.Unlock()

	case peer.HubEventShellDelta:
		if ev.ShellDelta == nil {
			return
		}
		if len(ev.RemovedSessionIDs) != 0 {
			// Older peers close the feed without a reason. The shell stream
			// confirms deletion even for clients without a shell subscription.
			c.closeRemovedSessionSubs(ev.NodeID, ev.RemovedSessionIDs)
		}
		delta := *ev.ShellDelta
		c.peerShellMu.Lock()
		if c.peerShellCtx == nil {
			c.peerShellMu.Unlock()
			return
		}
		st := c.peerShells[ev.NodeID]
		if st == nil || (st.announcedEpoch != "" && st.announcedEpoch != delta.NodeEpoch) {
			c.peerShellMu.Unlock()
			return
		}
		switch st.phase {
		case peerShellBuffering:
			if len(st.buffered) >= maxBufferedShellDeltas {
				st.buffered = nil
				st.bufferedTitleStates = nil
				c.peerShellMu.Unlock()
				c.triggerBackpressure(nil)
				return
			}
			st.buffered = append(st.buffered, delta)
			c.peerShellMu.Unlock()
		case peerShellLive:
			if delta.NodeEpoch != st.epoch || delta.Seq <= st.lastSeq {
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
			st.lastSeq = delta.Seq
			c.peerShellMu.Unlock()
		case peerShellAwaiting:
			if (st.epoch == "" || delta.NodeEpoch == st.epoch) && delta.Seq > st.seenDeltaSeq {
				st.seenDeltaSeq = delta.Seq
			}
			c.maybeStartPeerShellRecoveryLocked(ev.NodeID, st, time.Now())
			c.peerShellMu.Unlock()
		default:
			c.peerShellMu.Unlock()
		}

	case peer.HubEventNodeUpdate:
		if ev.UpdateStatus == nil {
			return
		}
		raw, err := encodeNodeUpdate(ev.NodeID, *ev.UpdateStatus)
		if err != nil {
			return
		}
		c.peerShellMu.Lock()
		if c.peerShellCtx == nil {
			c.peerShellMu.Unlock()
			return
		}
		c.peerUpdateSeq[ev.NodeID]++
		c.enqueue(raw, nil)
		c.peerShellMu.Unlock()

	case peer.HubEventNodeProjectClones:
		if ev.ProjectClones == nil {
			return
		}
		raw, err := encodeNodeProjectClones(ev.NodeID, ev.ProjectClones)
		if err != nil {
			return
		}
		c.peerShellMu.Lock()
		if c.peerShellCtx == nil {
			c.peerShellMu.Unlock()
			return
		}
		c.peerCloneSeq[ev.NodeID]++
		c.enqueue(raw, nil)
		c.peerShellMu.Unlock()

	case peer.HubEventNodeCapabilities:
		if ev.Capabilities == nil {
			return
		}
		c.peerShellMu.Lock()
		subscribed := c.peerShellCtx != nil
		c.peerShellMu.Unlock()
		if !subscribed {
			return
		}
		raw, err := encodeNodeCapabilities(ev.NodeID, ev.Capabilities)
		if err != nil {
			return
		}
		c.enqueue(raw, nil)

	case peer.HubEventSessionTitleState:
		if ev.TitleState == nil || ev.TitleState.SessionID == "" {
			return
		}
		state := *ev.TitleState
		c.peerShellMu.Lock()
		if c.peerShellCtx == nil {
			c.peerShellMu.Unlock()
			return
		}
		st := c.peerShells[ev.NodeID]
		if st == nil || (st.announcedEpoch != "" && ev.NodeEpoch != "" && st.announcedEpoch != ev.NodeEpoch) {
			c.peerShellMu.Unlock()
			return
		}
		switch st.phase {
		case peerShellBuffering:
			if len(st.bufferedTitleStates) >= maxBufferedTitleStates {
				st.buffered = nil
				st.bufferedTitleStates = nil
				c.peerShellMu.Unlock()
				c.triggerBackpressure(nil)
				return
			}
			st.bufferedTitleStates = append(st.bufferedTitleStates, bufferedTitleState{
				nodeEpoch: ev.NodeEpoch,
				state:     state,
			})
			c.peerShellMu.Unlock()
		case peerShellLive:
			if st.epoch != "" && ev.NodeEpoch != "" && ev.NodeEpoch != st.epoch {
				c.peerShellMu.Unlock()
				return
			}
			raw, err := encodeSessionTitleState(ev.NodeID, state)
			if err != nil {
				c.peerShellMu.Unlock()
				return
			}
			c.enqueue(raw, nil)
			c.peerShellMu.Unlock()
		case peerShellAwaiting:
			// Suppress title state before a baseline snapshot while allowing rate-limited recovery.
			c.maybeStartPeerShellRecoveryLocked(ev.NodeID, st, time.Now())
			c.peerShellMu.Unlock()
		default:
			c.peerShellMu.Unlock()
		}
	}
}

func (c *client) reissueRemoteSessionSubs(nodeID string) {
	type relaunch struct {
		ctx         context.Context
		entry       *activeSessionSub
		restartInUI bool
	}
	var toRelaunch []relaunch
	historySource, historySupported := c.h.peers.(remoteHistorySource)
	pagedTunnel := historySupported && historySource.SupportsSessionHistory(nodeID)

	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		return
	}
	for subID, entry := range c.sessionSubs {
		if entry.terminal || entry.isLocal || entry.targetNodeID != nodeID {
			continue
		}
		if entry.cancel != nil {
			entry.cancel()
		}
		subCtx, cancel := context.WithCancel(c.ctx)
		next := &activeSessionSub{
			subID:           entry.subID,
			clientNodeID:    entry.clientNodeID,
			targetNodeID:    entry.targetNodeID,
			isLocal:         false,
			sessionID:       entry.sessionID,
			cancel:          cancel,
			historyPages:    entry.historyPages,
			deferToolBodies: entry.deferToolBodies,
		}
		c.sessionSubs[subID] = next
		restartInUI := next.historyPages && pagedTunnel
		if !restartInUI {
			c.wg.Add(1)
		}
		toRelaunch = append(toRelaunch, relaunch{ctx: subCtx, entry: next, restartInUI: restartInUI})
	}
	c.mu.Unlock()

	for _, r := range toRelaunch {
		if r.restartInUI {
			// Only the browser knows which epoch it assembled completely.
			// It opens a new subId using that cursor on this same WebSocket.
			hint := &resyncHint{subID: r.entry.subID, nodeID: r.entry.clientNodeID, sessionID: r.entry.sessionID}
			raw, err := encodeSessionResync(hint.subID, hint.nodeID, hint.sessionID, domain.ResyncReasonNodeReconnected)
			if err == nil {
				c.enqueueSubscription(r.ctx, raw, hint)
			}
			continue
		}
		c.launchSessionSub(r.ctx, r.entry, "", 0)
	}
}
