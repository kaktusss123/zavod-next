package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

const (
	subagentWatchInitialBackoff = 200 * time.Millisecond
	subagentWatchMaxBackoff     = 5 * time.Second
	subagentCascadeStopTimeout  = 15 * time.Second
	subagentWakeOpTimeout       = 15 * time.Second
	subagentSummaryTailLimit    = 4
	maxSubagentWakeSummaryRunes = 4000
)

type subagentWatcherKey struct {
	parentSessionID string
	streamID        string
}

type subagentWatcher struct {
	cancel          context.CancelFunc
	targetNodeID    string
	targetSessionID string
	rewatchPending  bool
}

// SubagentCoordinator tracks external subagent child sessions (local or on paired peers),
// mirrors pending-dialog state onto the parent's stream row, delivers idempotent wake
// messages when a subagent completes, and cascades parent stops to active children.
type SubagentCoordinator struct {
	host   domain.SubagentHostService
	router *NodeRouter
	peers  *peer.Hub
	logger *slog.Logger

	mu         sync.Mutex
	ctx        context.Context
	cancel     context.CancelFunc
	unsubHub   func()
	watchers   map[subagentWatcherKey]*subagentWatcher
	peerOnline map[string]chan struct{}
	closed     bool
	wg         sync.WaitGroup
}

// NewSubagentCoordinator creates a SubagentCoordinator bound to the local host engine,
// NodeRouter, and optional PeerHub.
func NewSubagentCoordinator(
	host domain.SubagentHostService,
	router *NodeRouter,
	peers *peer.Hub,
	logger *slog.Logger,
) *SubagentCoordinator {
	if logger == nil {
		logger = slog.Default()
	}
	return &SubagentCoordinator{
		host:       host,
		router:     router,
		peers:      peers,
		logger:     logger,
		watchers:   make(map[subagentWatcherKey]*subagentWatcher),
		peerOnline: make(map[string]chan struct{}),
	}
}

// Start subscribes to peer online events and recovers watchers for any running external
// subagent streams persisted before restart.
func (c *SubagentCoordinator) Start(ctx context.Context) error {
	if c == nil || c.host == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.ensureLifecycleLocked(ctx)
	c.mu.Unlock()

	streams, err := c.host.ListRunningExternalSubagentStreams(ctx)
	if err != nil {
		return err
	}
	for _, st := range streams {
		c.startWatcher(st)
	}
	return nil
}

// Close stops all active subagent watchers and waits for background goroutines to exit.
func (c *SubagentCoordinator) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	cancel := c.cancel
	unsub := c.unsubHub
	c.unsubHub = nil
	for key, w := range c.watchers {
		w.cancel()
		delete(c.watchers, key)
	}
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if unsub != nil {
		unsub()
	}
	c.wg.Wait()
	return nil
}

func (c *SubagentCoordinator) ensureLifecycleLocked(base context.Context) {
	if c.ctx == nil {
		if base == nil {
			base = context.Background()
		}
		c.ctx, c.cancel = context.WithCancel(base)
	}
	if c.peers != nil && c.unsubHub == nil {
		c.unsubHub = c.peers.SubscribeHubEvents(c.onHubEvent)
	}
}

func (c *SubagentCoordinator) onHubEvent(ev peer.HubEvent) {
	if ev.Type != peer.HubEventPeerOnline || strings.TrimSpace(ev.NodeID) == "" {
		return
	}
	c.mu.Lock()
	ch, ok := c.peerOnline[ev.NodeID]
	if ok {
		close(ch)
		delete(c.peerOnline, ev.NodeID)
	}
	c.mu.Unlock()
}

func (c *SubagentCoordinator) peerOnlineSignal(nodeID string) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch, ok := c.peerOnline[nodeID]
	if !ok {
		ch = make(chan struct{})
		c.peerOnline[nodeID] = ch
	}
	return ch
}

// RegisterExternalSubagent records an external subagent stream in the parent session and
// starts watching the child session when hasInitialPrompt is true.
func (c *SubagentCoordinator) RegisterExternalSubagent(
	ctx context.Context,
	parentSessionID, targetNodeID, targetSessionID, title, harness, parentToolCallID string,
	hasInitialPrompt bool,
) (string, error) {
	if c == nil || c.host == nil {
		return "", fmt.Errorf("%w: subagent coordinator is not configured", domain.ErrUnsupportedCapability)
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	targetNodeID = strings.TrimSpace(targetNodeID)
	targetSessionID = strings.TrimSpace(targetSessionID)
	if parentSessionID == "" || targetSessionID == "" {
		return "", fmt.Errorf("%w: parentSessionId and targetSessionId are required", domain.ErrBadRequest)
	}
	streamID := "ext:" + targetSessionID
	parentToolCallID = strings.TrimSpace(parentToolCallID)
	if parentToolCallID == "" {
		parentToolCallID = streamID
	}

	now := time.Now().UTC()
	status := domain.StreamStatusRunning
	var finishedAt *time.Time
	if !hasInitialPrompt {
		status = domain.StreamStatusCompleted
		finishedAt = &now
	}

	st := domain.Stream{
		ID:               streamID,
		SessionID:        parentSessionID,
		ParentStreamID:   parentSessionID + ":root",
		ParentToolCallID: parentToolCallID,
		Role:             domain.StreamRoleSubagent,
		Title:            strings.TrimSpace(title),
		Harness:          strings.TrimSpace(harness),
		Status:           status,
		StartedAt:        now,
		FinishedAt:       finishedAt,
		TargetNodeID:     targetNodeID,
		TargetSessionID:  targetSessionID,
	}
	if err := c.host.UpsertExternalStream(ctx, st); err != nil {
		return "", err
	}
	if hasInitialPrompt {
		c.startWatcher(st)
	}
	return streamID, nil
}

// MarkSubagentLaunchFailed cancels any active watcher for streamID and marks the parent
// stream failed when sending the initial prompt to a newly created subagent fails.
func (c *SubagentCoordinator) MarkSubagentLaunchFailed(ctx context.Context, parentSessionID, streamID string) error {
	if c == nil || c.host == nil {
		return nil
	}
	c.cancelWatcher(parentSessionID, streamID)
	st, err := c.host.GetSessionStream(ctx, parentSessionID, streamID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil
		}
		return err
	}
	now := time.Now().UTC()
	st.Status = domain.StreamStatusFailed
	st.HasPendingDialog = false
	st.FinishedAt = &now
	return c.host.UpsertExternalStream(ctx, st)
}

// RewatchSubagent re-arms an existing parent external stream linking parentSessionID to
// (targetNodeID, targetSessionID) after a follow-up message is delivered to the child.
// Existing WakeDeliveredTurnID is preserved so a slow follow-up does not wake on the
// previous turn while a fast follow-up turn with a new ID is still caught on snapshot.
func (c *SubagentCoordinator) RewatchSubagent(
	ctx context.Context,
	parentSessionID, targetNodeID, targetSessionID string,
) (bool, error) {
	if c == nil || c.host == nil {
		return false, nil
	}
	streams, err := c.host.ListExternalStreamsByParentTarget(ctx, parentSessionID, targetNodeID, targetSessionID)
	if err != nil {
		return false, err
	}
	if len(streams) == 0 {
		return false, nil
	}
	st := streams[0]
	key := subagentWatcherKey{parentSessionID: st.SessionID, streamID: st.ID}

	c.mu.Lock()
	if w, active := c.watchers[key]; active && st.Status == domain.StreamStatusRunning {
		w.rewatchPending = true
		c.mu.Unlock()
		return true, nil
	}
	c.mu.Unlock()

	if fresh, getErr := c.host.GetSessionStream(ctx, st.SessionID, st.ID); getErr == nil {
		st = fresh
	}
	st.Status = domain.StreamStatusRunning
	st.FinishedAt = nil
	st.HasPendingDialog = false
	if err := c.host.UpsertExternalStream(ctx, st); err != nil {
		return false, err
	}
	c.startWatcher(st)
	return true, nil
}

// OnParentStopped cancels all active watchers for parentSessionID and asynchronously
// stops every running child subagent session, marking its parent stream interrupted.
func (c *SubagentCoordinator) OnParentStopped(parentSessionID string) {
	if c == nil || c.host == nil {
		return
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return
	}

	type stopTarget struct {
		streamID        string
		targetNodeID    string
		targetSessionID string
	}
	targets := make(map[string]stopTarget)

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.ensureLifecycleLocked(context.Background())
	rootCtx := c.ctx
	for key, w := range c.watchers {
		if key.parentSessionID != parentSessionID {
			continue
		}
		w.cancel()
		delete(c.watchers, key)
		targets[key.streamID] = stopTarget{
			streamID:        key.streamID,
			targetNodeID:    w.targetNodeID,
			targetSessionID: w.targetSessionID,
		}
	}
	c.wg.Add(1)
	c.mu.Unlock()

	go func() {
		defer c.wg.Done()
		listCtx, cancelList := context.WithTimeout(rootCtx, 5*time.Second)
		running, err := c.host.ListRunningExternalSubagentStreams(listCtx)
		cancelList()
		if err == nil {
			for _, st := range running {
				if st.SessionID != parentSessionID {
					continue
				}
				if _, alreadyCancelled := targets[st.ID]; !alreadyCancelled {
					c.cancelWatcher(parentSessionID, st.ID)
				}
				targets[st.ID] = stopTarget{
					streamID:        st.ID,
					targetNodeID:    st.TargetNodeID,
					targetSessionID: st.TargetSessionID,
				}
			}
		}
		if len(targets) == 0 {
			return
		}

		var stopWG sync.WaitGroup
		for _, t := range targets {
			target := t
			stopWG.Add(1)
			go func() {
				defer stopWG.Done()
				stopCtx, cancel := context.WithTimeout(rootCtx, subagentCascadeStopTimeout)
				defer cancel()
				if c.router != nil {
					if stopErr := c.router.StopSession(stopCtx, target.targetNodeID, target.targetSessionID); stopErr != nil &&
						!errors.Is(stopErr, domain.ErrNotFound) {
						c.logger.Warn("cascade stop external subagent failed",
							"parentSessionId", parentSessionID,
							"targetNodeId", target.targetNodeID,
							"targetSessionId", target.targetSessionID,
							"err", stopErr,
						)
					}
				}
				cur, getErr := c.host.GetSessionStream(stopCtx, parentSessionID, target.streamID)
				if getErr != nil {
					return
				}
				if cur.Status == domain.StreamStatusRunning || cur.HasPendingDialog {
					now := time.Now().UTC()
					cur.Status = domain.StreamStatusInterrupted
					cur.HasPendingDialog = false
					if cur.FinishedAt == nil {
						cur.FinishedAt = &now
					}
					_ = c.host.UpsertExternalStream(stopCtx, cur)
				}
			}()
		}
		stopWG.Wait()
	}()
}

func (c *SubagentCoordinator) cancelWatcher(parentSessionID, streamID string) {
	key := subagentWatcherKey{parentSessionID: parentSessionID, streamID: streamID}
	c.mu.Lock()
	w, ok := c.watchers[key]
	if ok {
		delete(c.watchers, key)
	}
	c.mu.Unlock()
	if ok {
		w.cancel()
	}
}

func (c *SubagentCoordinator) startWatcher(st domain.Stream) {
	if c == nil || c.host == nil || c.router == nil {
		return
	}
	if strings.TrimSpace(st.SessionID) == "" || strings.TrimSpace(st.ID) == "" || strings.TrimSpace(st.TargetSessionID) == "" {
		return
	}

	key := subagentWatcherKey{parentSessionID: st.SessionID, streamID: st.ID}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.ensureLifecycleLocked(context.Background())
	if existing, ok := c.watchers[key]; ok {
		existing.cancel()
	}
	watchCtx, cancel := context.WithCancel(c.ctx)
	entry := &subagentWatcher{
		cancel:          cancel,
		targetNodeID:    st.TargetNodeID,
		targetSessionID: st.TargetSessionID,
	}
	c.watchers[key] = entry
	c.wg.Add(1)
	c.mu.Unlock()

	go func() {
		defer c.wg.Done()
		defer func() {
			cancel()
			c.mu.Lock()
			if c.watchers[key] == entry {
				delete(c.watchers, key)
			}
			c.mu.Unlock()
		}()
		c.watchStream(watchCtx, key, entry, st)
	}()
}

type subagentTerminalEvent struct {
	turnStatus domain.TurnStatus
	wakeToken  string
	errDetail  string
	deleted    bool
}

func (c *SubagentCoordinator) watchStream(
	watchCtx context.Context,
	key subagentWatcherKey,
	entry *subagentWatcher,
	st domain.Stream,
) {
	curStream := st
	backoff := subagentWatchInitialBackoff
	rootStreamID := curStream.TargetSessionID + ":root"

	for watchCtx.Err() == nil {
		onlineCh := c.peerOnlineSignal(curStream.TargetNodeID)
		term, needBackoff, subErr := c.watchUntilTerminal(watchCtx, rootStreamID, &curStream)
		if watchCtx.Err() != nil {
			return
		}
		if term == nil && errors.Is(subErr, domain.ErrNotFound) {
			term = &subagentTerminalEvent{
				turnStatus: domain.TurnStatusInterrupted,
				wakeToken:  "deleted:" + curStream.TargetSessionID,
				deleted:    true,
			}
		}
		if term != nil {
			cont, wakeErr := c.completeAndWake(watchCtx, key, entry, &curStream, *term)
			if wakeErr != nil {
				if errors.Is(wakeErr, domain.ErrLaunchSuperseded) {
					return
				}
				backoff = waitReconnectBackoff(watchCtx, onlineCh, backoff)
				continue
			}
			backoff = subagentWatchInitialBackoff
			if cont {
				continue
			}
			return
		}
		if needBackoff {
			backoff = waitReconnectBackoff(watchCtx, onlineCh, backoff)
			continue
		}
		backoff = subagentWatchInitialBackoff
	}
}

func (c *SubagentCoordinator) watchUntilTerminal(
	watchCtx context.Context,
	rootStreamID string,
	curStream *domain.Stream,
) (*subagentTerminalEvent, bool, error) {
	sub, err := c.router.SubscribeSession(watchCtx, curStream.TargetNodeID, curStream.TargetSessionID, "", 0)
	if err != nil {
		return nil, true, err
	}
	defer sub.Close()

	init := sub.Initial()
	if init.Snapshot == nil {
		return nil, true, nil
	}

	openDialogs, term := inspectSubagentSnapshot(init.Snapshot, rootStreamID, curStream.WakeDeliveredTurnID)
	c.syncPendingDialog(watchCtx, curStream, len(openDialogs) > 0)
	if term != nil {
		return term, false, nil
	}

	waitingOnQueue := isTerminalChildSessionStatus(init.Snapshot.Session.Status) && hasActiveQueuedMessages(init.Snapshot.Queue)
	term, subErr := c.consumeLiveEvents(watchCtx, sub, rootStreamID, curStream, openDialogs, waitingOnQueue)
	if term != nil {
		return term, false, nil
	}
	return nil, errors.Is(subErr, domain.ErrNodeOffline), subErr
}

func waitReconnectBackoff(ctx context.Context, onlineCh <-chan struct{}, backoff time.Duration) time.Duration {
	timer := time.NewTimer(backoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return backoff
	case <-onlineCh:
		return subagentWatchInitialBackoff
	case <-timer.C:
		next := backoff * 2
		if next > subagentWatchMaxBackoff {
			next = subagentWatchMaxBackoff
		}
		return next
	}
}

func inspectSubagentSnapshot(
	snap *domain.SessionSnapshot,
	rootStreamID string,
	wakeDeliveredTurnID string,
) (map[string]struct{}, *subagentTerminalEvent) {
	openDialogs := make(map[string]struct{})
	for _, d := range snap.Dialogs {
		if isOpenDialogState(d.State) {
			openDialogs[d.RequestID] = struct{}{}
		}
	}

	var (
		lastTurnSeq    int64
		lastTurnToken  string
		lastTurnStatus domain.TurnStatus
		lastTurnErr    string
	)
	for _, ev := range snap.Events {
		if ev.Kind != domain.StreamEventKindTurn || !isSubagentRootStream(ev.StreamID, rootStreamID) {
			continue
		}
		var p domain.TurnEventPayload
		if json.Unmarshal(ev.PayloadJSON, &p) != nil || isDeliveryTurnEvent(p) {
			continue
		}
		token := ev.TurnID
		if token == "" {
			token = fmt.Sprintf("seq:%d", ev.Seq)
		}
		lastTurnSeq = ev.Seq
		lastTurnToken = token
		lastTurnStatus = p.Status
		lastTurnErr = firstNonEmpty(p.ErrorMessage, p.ErrorCode)
	}

	if !isTerminalTurnStatus(lastTurnStatus) ||
		lastTurnToken == "" ||
		!isTerminalChildSessionStatus(snap.Session.Status) {
		return openDialogs, nil
	}
	if lastTurnToken == wakeDeliveredTurnID &&
		(hasActiveQueuedMessages(snap.Queue) || hasPendingTurnAfterSeq(snap.Events, rootStreamID, lastTurnSeq, lastTurnToken)) {
		return openDialogs, nil
	}
	return openDialogs, &subagentTerminalEvent{
		turnStatus: lastTurnStatus,
		wakeToken:  lastTurnToken,
		errDetail:  lastTurnErr,
	}
}

func (c *SubagentCoordinator) consumeLiveEvents(
	watchCtx context.Context,
	sub domain.SessionSubscription,
	rootStreamID string,
	curStream *domain.Stream,
	openDialogs map[string]struct{},
	waitingOnQueue bool,
) (*subagentTerminalEvent, error) {
	for {
		select {
		case <-watchCtx.Done():
			return nil, watchCtx.Err()
		case <-sub.Resync():
			return nil, sub.Err()
		case ev, ok := <-sub.Events():
			if !ok {
				return nil, sub.Err()
			}
			switch ev.Kind {
			case domain.StreamEventKindQueue:
				// An in-flight nested steer can settle after the child finishes
				// without starting another turn. Recheck the snapshot in that case.
				if waitingOnQueue {
					return nil, nil
				}
			case domain.StreamEventKindDialog:
				var p domain.DialogEventPayload
				if json.Unmarshal(ev.PayloadJSON, &p) == nil && p.Dialog.RequestID != "" {
					if isOpenDialogState(p.Dialog.State) {
						openDialogs[p.Dialog.RequestID] = struct{}{}
					} else {
						delete(openDialogs, p.Dialog.RequestID)
					}
					c.syncPendingDialog(watchCtx, curStream, len(openDialogs) > 0)
				}
			case domain.StreamEventKindTurn:
				if !isSubagentRootStream(ev.StreamID, rootStreamID) {
					continue
				}
				var p domain.TurnEventPayload
				if json.Unmarshal(ev.PayloadJSON, &p) != nil || isDeliveryTurnEvent(p) {
					continue
				}
				if !isTerminalTurnStatus(p.Status) {
					continue
				}
				token := ev.TurnID
				if token == "" {
					token = fmt.Sprintf("seq:%d", ev.Seq)
				}
				if token == curStream.WakeDeliveredTurnID {
					continue
				}
				return &subagentTerminalEvent{
					turnStatus: p.Status,
					wakeToken:  token,
					errDetail:  firstNonEmpty(p.ErrorMessage, p.ErrorCode),
				}, nil
			}
		}
	}
}

func (c *SubagentCoordinator) syncPendingDialog(ctx context.Context, curStream *domain.Stream, hasPending bool) {
	if curStream.HasPendingDialog == hasPending {
		return
	}
	curStream.HasPendingDialog = hasPending
	opCtx, cancel := context.WithTimeout(ctx, subagentWakeOpTimeout)
	defer cancel()
	if err := c.host.UpsertExternalStream(opCtx, *curStream); err != nil && !errors.Is(err, domain.ErrNotFound) {
		c.logger.Warn("sync external subagent pending dialog state failed",
			"parentSessionId", curStream.SessionID,
			"streamId", curStream.ID,
			"hasPendingDialog", hasPending,
			"err", err,
		)
	}
}

func (c *SubagentCoordinator) completeAndWake(
	watchCtx context.Context,
	key subagentWatcherKey,
	entry *subagentWatcher,
	curStream *domain.Stream,
	term subagentTerminalEvent,
) (bool, error) {
	if watchCtx.Err() != nil {
		return false, watchCtx.Err()
	}
	opCtx, cancel := context.WithTimeout(watchCtx, subagentWakeOpTimeout)
	defer cancel()

	streamStatus := term.turnStatus.SubagentStreamStatus()
	if term.deleted {
		streamStatus = domain.StreamStatusInterrupted
	}
	if streamStatus == "" {
		streamStatus = domain.StreamStatusCompleted
	}

	var finalAssistant string
	if !term.deleted {
		finalAssistant = c.fetchFinalAssistantSummary(opCtx, curStream.TargetNodeID, curStream.TargetSessionID, term.wakeToken)
	}
	wakeText := formatSubagentWakeText(*curStream, streamStatus, finalAssistant, term.errDetail, term.deleted)

	// Persist the wake (and wake_delivered_turn_id) BEFORE marking the parent stream terminal
	// so transient wake failures keep the stream running for retry/startup recovery.
	_, wakeErr := c.host.DeliverSubagentWake(opCtx, domain.SubagentWakeRequest{
		ParentSessionID: curStream.SessionID,
		StreamID:        curStream.ID,
		WakeToken:       term.wakeToken,
		Text:            wakeText,
	})
	parentMissing := errors.Is(wakeErr, domain.ErrNotFound)
	if wakeErr != nil && !parentMissing {
		c.logger.Warn("deliver subagent wake failed",
			"parentSessionId", curStream.SessionID,
			"streamId", curStream.ID,
			"wakeToken", term.wakeToken,
			"err", wakeErr,
		)
		return false, wakeErr
	}

	// A repeated terminal token came from a snapshot with no actionable
	// follow-up. QueuedCount also includes uncertain rows and would loop.
	fresh := curStream.WakeDeliveredTurnID != term.wakeToken
	curStream.WakeDeliveredTurnID = term.wakeToken
	if fresh && !term.deleted && !parentMissing && c.hasFollowUpWork(opCtx, curStream, entry) {
		curStream.Status = domain.StreamStatusRunning
		curStream.FinishedAt = nil
		curStream.HasPendingDialog = false
		if err := c.host.UpsertExternalStream(opCtx, *curStream); err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				return false, nil
			}
			c.logger.Warn("keep external subagent stream running for follow-up failed",
				"parentSessionId", curStream.SessionID,
				"streamId", curStream.ID,
				"err", err,
			)
		}
		return true, nil
	}

	now := time.Now().UTC()
	curStream.Status = streamStatus
	curStream.HasPendingDialog = false
	curStream.FinishedAt = &now
	if err := c.host.UpsertExternalStream(opCtx, *curStream); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return false, nil
		}
		c.logger.Warn("mark external subagent stream terminal failed",
			"parentSessionId", curStream.SessionID,
			"streamId", curStream.ID,
			"err", err,
		)
		return false, err
	}

	c.mu.Lock()
	if !term.deleted && !parentMissing && entry != nil && entry.rewatchPending {
		entry.rewatchPending = false
		c.mu.Unlock()
		curStream.Status = domain.StreamStatusRunning
		curStream.FinishedAt = nil
		curStream.HasPendingDialog = false
		if err := c.host.UpsertExternalStream(opCtx, *curStream); err != nil && !errors.Is(err, domain.ErrNotFound) {
			c.logger.Warn("re-arm external subagent stream after concurrent rewatch failed",
				"parentSessionId", curStream.SessionID,
				"streamId", curStream.ID,
				"err", err,
			)
		}
		return true, nil
	}
	if c.watchers[key] == entry {
		delete(c.watchers, key)
	}
	c.mu.Unlock()
	return false, nil
}

func (c *SubagentCoordinator) hasFollowUpWork(
	ctx context.Context,
	curStream *domain.Stream,
	entry *subagentWatcher,
) bool {
	c.mu.Lock()
	rewatch := entry != nil && entry.rewatchPending
	if rewatch {
		entry.rewatchPending = false
	}
	c.mu.Unlock()
	if rewatch {
		return true
	}
	if c.router == nil {
		return false
	}
	detail, err := c.router.GetSessionDetail(ctx, curStream.TargetNodeID, curStream.TargetSessionID)
	if err != nil {
		return false
	}
	// A fast fallback may have started and finished while the previous
	// summary was being delivered, leaving an idle session and an empty queue.
	return (detail.Result != nil && detail.Result.TurnID != "" && detail.Result.TurnID != curStream.WakeDeliveredTurnID) ||
		(detail.QueuedCount > 0 && !detail.Session.QueuePaused) ||
		detail.Session.Status == domain.SessionStatusRunning ||
		detail.Session.Status == domain.SessionStatusWaitingInput
}

func (c *SubagentCoordinator) fetchFinalAssistantSummary(ctx context.Context, nodeID, sessionID, wakeToken string) string {
	page, err := c.router.ReadSessionMessages(ctx, nodeID, sessionID, domain.ReadSessionMessagesOpts{
		Tail: subagentSummaryTailLimit,
	})
	if err != nil {
		return ""
	}
	for i := len(page.Messages) - 1; i >= 0; i-- {
		msg := page.Messages[i]
		if msg.Role != "assistant" || (msg.TurnID != "" && msg.TurnID != wakeToken) {
			continue
		}
		if text := strings.TrimSpace(msg.Text); text != "" {
			return text
		}
	}
	return ""
}

func formatSubagentWakeText(
	st domain.Stream,
	status domain.StreamStatus,
	finalAssistant string,
	errDetail string,
	deleted bool,
) string {
	title := strings.TrimSpace(st.Title)
	if title == "" {
		title = st.TargetSessionID
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Subagent %s] %q", status, title)
	var meta []string
	if st.Harness != "" {
		meta = append(meta, "harness="+st.Harness)
	}
	if st.TargetNodeID != "" {
		meta = append(meta, "node="+st.TargetNodeID)
	}
	if st.TargetSessionID != "" {
		meta = append(meta, "session="+st.TargetSessionID)
	}
	if len(meta) > 0 {
		fmt.Fprintf(&b, " (%s)", strings.Join(meta, ", "))
	}

	inspectHint := fmt.Sprintf(
		"zavod_get_session(nodeId=%q, sessionId=%q)",
		st.TargetNodeID,
		st.TargetSessionID,
	)

	switch {
	case deleted:
		b.WriteString("\n\nSubagent session was deleted before completing its turn.")
	case finalAssistant != "":
		truncated, wasTruncated := truncateSubagentRunes(finalAssistant, maxSubagentWakeSummaryRunes)
		b.WriteString("\n\n")
		b.WriteString(truncated)
		if wasTruncated {
			fmt.Fprintf(&b, "\n\n[Truncated — call %s for full output.]", inspectHint)
		}
		if errDetail != "" && status != domain.StreamStatusCompleted {
			fmt.Fprintf(&b, "\n\nError: %s", errDetail)
		}
	case errDetail != "":
		fmt.Fprintf(&b, "\n\nError: %s\n\nCall %s for details.", errDetail, inspectHint)
	default:
		fmt.Fprintf(&b, "\n\nNo final assistant text was recorded. Call %s for details.", inspectHint)
	}
	return b.String()
}

func truncateSubagentRunes(s string, maxRunes int) (string, bool) {
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i] + "…", true
		}
		count++
	}
	return s, false
}

func isOpenDialogState(state domain.DialogState) bool {
	return state == domain.DialogStatePending || state == domain.DialogStateAnswering
}

func isSubagentRootStream(streamID, rootStreamID string) bool {
	return streamID == "" || streamID == "root" || streamID == rootStreamID
}

func isDeliveryTurnEvent(payload domain.TurnEventPayload) bool {
	return payload.DeliveryAttemptID != "" ||
		payload.DeliveryEvidence != "" ||
		payload.DeliveryState != ""
}

func hasActiveQueuedMessages(queue []domain.QueuedMessage) bool {
	for _, q := range queue {
		if q.State == domain.QueuedMessageStateQueued || q.State == domain.QueuedMessageStateDispatching {
			return true
		}
	}
	return false
}

func hasPendingTurnAfterSeq(
	events []domain.StreamEvent,
	rootStreamID string,
	afterSeq int64,
	lastTurnToken string,
) bool {
	pendingAttempts := make(map[string]struct{})
	hasUnkeyed := false
	for _, ev := range events {
		if ev.Seq <= afterSeq || !isSubagentRootStream(ev.StreamID, rootStreamID) {
			continue
		}
		switch ev.Kind {
		case domain.StreamEventKindMessage:
			if ev.TurnID == "" || ev.TurnID == lastTurnToken {
				continue
			}
			var p domain.MessageEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) != nil || p.Role != "user" {
				continue
			}
			if p.DeliveryAttemptID != "" {
				pendingAttempts[p.DeliveryAttemptID] = struct{}{}
			} else {
				hasUnkeyed = true
			}
		case domain.StreamEventKindTurn:
			var p domain.TurnEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) != nil || p.DeliveryAttemptID == "" {
				continue
			}
			if p.DeliveryState == domain.DeliveryStateNotSent {
				delete(pendingAttempts, p.DeliveryAttemptID)
			}
		}
	}
	return hasUnkeyed || len(pendingAttempts) > 0
}

func isTerminalTurnStatus(status domain.TurnStatus) bool {
	return status == domain.TurnStatusCompleted ||
		status == domain.TurnStatusFailed ||
		status == domain.TurnStatusInterrupted
}

func isTerminalChildSessionStatus(status domain.SessionStatus) bool {
	return status == domain.SessionStatusIdle ||
		status == domain.SessionStatusError ||
		status == domain.SessionStatusInterrupted
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
