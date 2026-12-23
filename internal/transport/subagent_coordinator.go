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
	"unicode"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

const (
	subagentWatchInitialBackoff    = 200 * time.Millisecond
	subagentWatchMaxBackoff        = 5 * time.Second
	subagentCascadeStopTimeout     = 15 * time.Second
	subagentWakeOpTimeout          = 15 * time.Second
	subagentSummaryTailLimit       = 4
	maxSubagentWakeSummaryRunes    = 4000
	defaultActivityThrottle        = 4 * time.Second
	thinkingUpdateInterval         = 250 * time.Millisecond
	maxSubagentActivitySummaryRune = 160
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
	host             domain.SubagentHostService
	router           *NodeRouter
	peers            *peer.Hub
	logger           *slog.Logger
	activityThrottle time.Duration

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
		host:             host,
		router:           router,
		peers:            peers,
		logger:           logger,
		activityThrottle: defaultActivityThrottle,
		watchers:         make(map[subagentWatcherKey]*subagentWatcher),
		peerOnline:       make(map[string]chan struct{}),
	}
}

// SetActivityThrottle overrides the minimum interval between mirrored live
// activity updates for external subagents.
func (c *SubagentCoordinator) SetActivityThrottle(d time.Duration) {
	if c == nil || d <= 0 {
		return
	}
	c.mu.Lock()
	c.activityThrottle = d
	c.mu.Unlock()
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
// starts watching the child session when spec.HasInitialPrompt is true.
func (c *SubagentCoordinator) RegisterExternalSubagent(
	ctx context.Context,
	spec domain.ExternalSubagentSpec,
) (string, error) {
	if c == nil || c.host == nil {
		return "", fmt.Errorf("%w: subagent coordinator is not configured", domain.ErrUnsupportedCapability)
	}
	parentSessionID := strings.TrimSpace(spec.ParentSessionID)
	targetNodeID := strings.TrimSpace(spec.TargetNodeID)
	targetSessionID := strings.TrimSpace(spec.TargetSessionID)
	if parentSessionID == "" || targetSessionID == "" {
		return "", fmt.Errorf("%w: parentSessionId and targetSessionId are required", domain.ErrBadRequest)
	}
	streamID := "ext:" + targetSessionID
	parentToolCallID := strings.TrimSpace(spec.ParentToolCallID)
	if parentToolCallID == "" {
		parentToolCallID = streamID
	}

	now := time.Now().UTC()
	status := domain.StreamStatusRunning
	var finishedAt *time.Time
	if !spec.HasInitialPrompt {
		status = domain.StreamStatusCompleted
		finishedAt = &now
	}

	st := domain.Stream{
		ID:               streamID,
		SessionID:        parentSessionID,
		ParentStreamID:   parentSessionID + ":root",
		ParentToolCallID: parentToolCallID,
		Role:             domain.StreamRoleSubagent,
		Title:            strings.TrimSpace(spec.Title),
		Harness:          strings.TrimSpace(spec.Harness),
		ModelID:          strings.TrimSpace(spec.ModelID),
		ThinkingLevel:    strings.TrimSpace(spec.ThinkingLevel),
		Status:           status,
		StartedAt:        now,
		FinishedAt:       finishedAt,
		TargetNodeID:     targetNodeID,
		TargetSessionID:  targetSessionID,
	}
	if err := c.host.UpsertExternalStream(ctx, st); err != nil {
		return "", err
	}
	if spec.HasInitialPrompt {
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
	st.ActiveActivity = nil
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
					cur.ActiveActivity = nil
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

	snapInfo := inspectSubagentSnapshot(init.Snapshot, rootStreamID, curStream.WakeDeliveredTurnID)
	if snapInfo.term != nil {
		c.syncStreamMetadata(watchCtx, curStream, snapInfo.modelID, snapInfo.thinkingLevel, len(snapInfo.openDialogs) > 0, nil)
		return snapInfo.term, false, nil
	}
	c.syncStreamMetadata(
		watchCtx,
		curStream,
		snapInfo.modelID,
		snapInfo.thinkingLevel,
		len(snapInfo.openDialogs) > 0,
		snapInfo.activity.current(),
	)

	waitingOnQueue := isTerminalChildSessionStatus(init.Snapshot.Session.Status) && hasActiveQueuedMessages(init.Snapshot.Queue)
	term, subErr := c.consumeLiveEvents(watchCtx, sub, rootStreamID, curStream, snapInfo.openDialogs, &snapInfo.activity, waitingOnQueue)
	if term != nil {
		return term, false, nil
	}
	return nil, errors.Is(subErr, domain.ErrNodeOffline), subErr
}

type subagentActivityTracker struct {
	runningTools []domain.StreamActiveActivity
	lastTool     *domain.StreamActiveActivity
	lastThinking *thinkingActivity
}

func (t *subagentActivityTracker) reset() {
	t.runningTools = nil
	t.lastTool = nil
	t.lastThinking = nil
}

func (t *subagentActivityTracker) current() *domain.StreamActiveActivity {
	if len(t.runningTools) > 0 {
		cp := t.runningTools[len(t.runningTools)-1]
		return &cp
	}
	if t.lastThinking != nil {
		cp := t.lastThinking.StreamActiveActivity
		return &cp
	}
	if t.lastTool != nil {
		cp := *t.lastTool
		return &cp
	}
	return nil
}

func (t *subagentActivityTracker) observeToolCall(ev domain.StreamEvent, p domain.ToolCallEventPayload) {
	if p.ToolCallID == "" {
		return
	}
	t.lastThinking = nil
	startedAt := p.StartedAt
	if startedAt == nil && !ev.CreatedAt.IsZero() {
		ts := ev.CreatedAt
		startedAt = &ts
	}
	act := domain.StreamActiveActivity{
		Kind:      "tool_call",
		ID:        p.ToolCallID,
		Name:      strings.TrimSpace(p.Name),
		Category:  p.Category,
		Summary:   compactActivitySummary(p.Summary, maxSubagentActivitySummaryRune),
		StartedAt: startedAt,
	}
	if p.Status == domain.ToolCallStatusRunning {
		for i := range t.runningTools {
			if t.runningTools[i].ID == act.ID {
				if act.Summary == "" {
					act.Summary = t.runningTools[i].Summary
				}
				if act.StartedAt == nil {
					act.StartedAt = t.runningTools[i].StartedAt
				}
				t.runningTools[i] = act
				cp := act
				t.lastTool = &cp
				return
			}
		}
		t.runningTools = append(t.runningTools, act)
		cp := act
		t.lastTool = &cp
		return
	}
	for i := range t.runningTools {
		if t.runningTools[i].ID == act.ID {
			if act.Summary == "" {
				act.Summary = t.runningTools[i].Summary
			}
			t.runningTools = append(t.runningTools[:i], t.runningTools[i+1:]...)
			break
		}
	}
	cp := act
	t.lastTool = &cp
}

func (t *subagentActivityTracker) observeThinking(ev domain.StreamEvent, p domain.ThinkingEventPayload) *domain.StreamActiveActivity {
	if p.Finished {
		finished := t.lastThinking
		t.lastThinking = nil
		if finished == nil {
			return nil
		}
		finished.update(p)
		return &finished.StreamActiveActivity
	}
	if t.lastThinking == nil {
		a := &thinkingActivity{}
		a.Kind = "thinking"
		a.ID = fmt.Sprintf("think-%d", ev.Seq)
		if !ev.CreatedAt.IsZero() {
			ts := ev.CreatedAt
			a.StartedAt = &ts
		}
		t.lastThinking = a
	}
	t.lastThinking.update(p)
	return nil
}

func compactActivitySummary(raw string, maxRunes int) string {
	collapsed := strings.Join(strings.Fields(raw), " ")
	if collapsed == "" {
		return ""
	}
	truncated, _ := truncateSubagentRunes(collapsed, maxRunes)
	return truncated
}

// Keep only the first useful line. Preserve whitespace across delta boundaries
// so a split word and a split sentence both render like a single update.
type thinkingActivity struct {
	domain.StreamActiveActivity
	line     []rune
	complete bool
}

func (a *thinkingActivity) update(p domain.ThinkingEventPayload) {
	if !p.Delta && p.Text != "" {
		a.line = a.line[:0]
		a.complete = false
	}
	if a.complete {
		return
	}
	for _, r := range p.Text {
		if r == '\n' && len(a.line) > 0 {
			a.complete = true
			break
		}
		if unicode.IsSpace(r) {
			if len(a.line) == 0 || a.line[len(a.line)-1] == ' ' {
				continue
			}
			r = ' '
		}
		if len(a.line) == 0 && strings.ContainsRune("#*-•>", r) {
			continue
		}
		a.line = append(a.line, r)
		if len(a.line) > maxSubagentActivitySummaryRune {
			a.complete = true
			break
		}
	}
	a.Summary = compactActivitySummary(strings.TrimRight(string(a.line), " *"), maxSubagentActivitySummaryRune)
}

func extractRuntimeSettingsModelAndThinking(rs *domain.RuntimeSettings) (string, string) {
	if rs == nil {
		return "", ""
	}
	var modelID, thinking string
	for _, src := range []*domain.ExecutionSettings{rs.Observed, rs.Sent, rs.Launch} {
		if src == nil {
			continue
		}
		if modelID == "" {
			modelID = strings.TrimSpace(src.ModelID)
		}
		if thinking == "" {
			thinking = strings.TrimSpace(src.ThinkingLevel)
		}
	}
	return modelID, thinking
}

type subagentSnapshotInspection struct {
	openDialogs   map[string]struct{}
	term          *subagentTerminalEvent
	modelID       string
	thinkingLevel string
	activity      subagentActivityTracker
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
) subagentSnapshotInspection {
	openDialogs := make(map[string]struct{})
	for _, d := range snap.Dialogs {
		if isOpenDialogState(d.State) {
			openDialogs[d.RequestID] = struct{}{}
		}
	}

	modelID := strings.TrimSpace(snap.Session.ModelID)
	thinkingLevel := strings.TrimSpace(snap.Session.ThinkingLevel)
	for _, st := range snap.Streams {
		if isSubagentRootStream(st.ID, rootStreamID) {
			if modelID == "" {
				modelID = strings.TrimSpace(st.ModelID)
			}
			if thinkingLevel == "" {
				thinkingLevel = strings.TrimSpace(st.ThinkingLevel)
			}
			break
		}
	}

	var (
		lastTurnSeq    int64
		lastTurnToken  string
		lastTurnStatus domain.TurnStatus
		lastTurnErr    string
		activity       subagentActivityTracker
	)
	for _, ev := range snap.Events {
		if !isSubagentRootStream(ev.StreamID, rootStreamID) {
			continue
		}
		switch ev.Kind {
		case domain.StreamEventKindToolCall:
			var p domain.ToolCallEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil {
				activity.observeToolCall(ev, p)
			}
		case domain.StreamEventKindThinking:
			var p domain.ThinkingEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil {
				activity.observeThinking(ev, p)
			}
		case domain.StreamEventKindTurn:
			var p domain.TurnEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) != nil || isDeliveryTurnEvent(p) {
				continue
			}
			if m, th := extractRuntimeSettingsModelAndThinking(p.RuntimeSettings); m != "" || th != "" {
				if m != "" {
					modelID = m
				}
				if th != "" {
					thinkingLevel = th
				}
			}
			if p.Status == domain.TurnStatusStarted {
				activity.reset()
			} else if isTerminalTurnStatus(p.Status) {
				activity.reset()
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
	}

	res := subagentSnapshotInspection{
		openDialogs:   openDialogs,
		modelID:       modelID,
		thinkingLevel: thinkingLevel,
		activity:      activity,
	}
	if !isTerminalTurnStatus(lastTurnStatus) ||
		lastTurnToken == "" ||
		!isTerminalChildSessionStatus(snap.Session.Status) {
		return res
	}
	if lastTurnToken == wakeDeliveredTurnID &&
		(hasActiveQueuedMessages(snap.Queue) || hasPendingTurnAfterSeq(snap.Events, rootStreamID, lastTurnSeq, lastTurnToken)) {
		return res
	}
	res.term = &subagentTerminalEvent{
		turnStatus: lastTurnStatus,
		wakeToken:  lastTurnToken,
		errDetail:  lastTurnErr,
	}
	return res
}

func (c *SubagentCoordinator) consumeLiveEvents(
	watchCtx context.Context,
	sub domain.SessionSubscription,
	rootStreamID string,
	curStream *domain.Stream,
	openDialogs map[string]struct{},
	activity *subagentActivityTracker,
	waitingOnQueue bool,
) (*subagentTerminalEvent, error) {
	c.mu.Lock()
	throttle := c.activityThrottle
	c.mu.Unlock()
	if throttle <= 0 {
		throttle = defaultActivityThrottle
	}
	var (
		lastActivitySync time.Time
		pendingActivity  *domain.StreamActiveActivity
		hasPendingAct    bool
		flushTimer       *time.Timer
		flushCh          <-chan time.Time
	)
	if curStream.ActiveActivity != nil {
		lastActivitySync = time.Now()
	}
	stopFlushTimer := func() {
		if flushTimer != nil {
			if !flushTimer.Stop() {
				select {
				case <-flushTimer.C:
				default:
				}
			}
			flushTimer = nil
			flushCh = nil
		}
	}
	defer stopFlushTimer()

	scheduleActivity := func(next *domain.StreamActiveActivity) {
		if curStream.ActiveActivity.Equal(next) {
			hasPendingAct = false
			pendingActivity = nil
			stopFlushTimer()
			return
		}
		now := time.Now()
		current := curStream.ActiveActivity
		wait := throttle - now.Sub(lastActivitySync)
		// Coalesce initial tokens and refresh the same thought promptly.
		// Switching between actions still uses the normal hold interval.
		switch {
		case current == nil && next != nil && next.Kind == "thinking":
			if hasPendingAct {
				pendingActivity = next
				return
			}
			wait = min(throttle, thinkingUpdateInterval)
		case current == nil:
			wait = 0
		case next != nil && next.Kind == "thinking" && next.ID == current.ID:
			wait = min(throttle, thinkingUpdateInterval) - now.Sub(lastActivitySync)
		}
		if wait <= 0 {
			hasPendingAct = false
			pendingActivity = nil
			stopFlushTimer()
			c.syncActiveActivity(watchCtx, curStream, next)
			lastActivitySync = now
			return
		}
		pendingActivity = next
		hasPendingAct = true
		if flushTimer == nil {
			flushTimer = time.NewTimer(wait)
			flushCh = flushTimer.C
		} else {
			flushTimer.Reset(wait)
		}
	}

	for {
		select {
		case <-watchCtx.Done():
			return nil, watchCtx.Err()
		case <-sub.Resync():
			return nil, sub.Err()
		case <-flushCh:
			flushTimer = nil
			flushCh = nil
			if hasPendingAct {
				next := pendingActivity
				hasPendingAct = false
				pendingActivity = nil
				c.syncActiveActivity(watchCtx, curStream, next)
				lastActivitySync = time.Now()
			}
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
			case domain.StreamEventKindSession:
				var p domain.SessionEventPayload
				if json.Unmarshal(ev.PayloadJSON, &p) == nil {
					nextModel := strings.TrimSpace(p.Session.ModelID)
					nextThinking := strings.TrimSpace(p.Session.ThinkingLevel)
					if (nextModel != "" && nextModel != curStream.ModelID) ||
						(nextThinking != "" && nextThinking != curStream.ThinkingLevel) {
						act := curStream.ActiveActivity
						if hasPendingAct {
							act = pendingActivity
							hasPendingAct = false
							pendingActivity = nil
							stopFlushTimer()
							lastActivitySync = time.Now()
						}
						c.syncStreamMetadata(watchCtx, curStream, nextModel, nextThinking, len(openDialogs) > 0, act)
					}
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
			case domain.StreamEventKindToolCall:
				if !isSubagentRootStream(ev.StreamID, rootStreamID) {
					continue
				}
				var p domain.ToolCallEventPayload
				if json.Unmarshal(ev.PayloadJSON, &p) == nil {
					activity.observeToolCall(ev, p)
					scheduleActivity(activity.current())
				}
			case domain.StreamEventKindThinking:
				if !isSubagentRootStream(ev.StreamID, rootStreamID) {
					continue
				}
				var p domain.ThinkingEventPayload
				if json.Unmarshal(ev.PayloadJSON, &p) == nil {
					finished := activity.observeThinking(ev, p)
					// A fast finish can overtake the refresh timer. Complete the
					// visible caption before scheduling its removal or replacement.
					if finished != nil && curStream.ActiveActivity != nil && curStream.ActiveActivity.ID == finished.ID {
						c.syncActiveActivity(watchCtx, curStream, finished)
					}
					scheduleActivity(activity.current())
				}
			case domain.StreamEventKindTurn:
				if !isSubagentRootStream(ev.StreamID, rootStreamID) {
					continue
				}
				var p domain.TurnEventPayload
				if json.Unmarshal(ev.PayloadJSON, &p) != nil || isDeliveryTurnEvent(p) {
					continue
				}
				if m, th := extractRuntimeSettingsModelAndThinking(p.RuntimeSettings); m != "" || th != "" {
					if (m != "" && m != curStream.ModelID) || (th != "" && th != curStream.ThinkingLevel) {
						c.syncStreamMetadata(watchCtx, curStream, m, th, len(openDialogs) > 0, curStream.ActiveActivity)
					}
				}
				if p.Status == domain.TurnStatusStarted {
					activity.reset()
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

func (c *SubagentCoordinator) syncStreamMetadata(
	ctx context.Context,
	curStream *domain.Stream,
	modelID, thinkingLevel string,
	hasPending bool,
	activeActivity *domain.StreamActiveActivity,
) {
	changed := false
	if modelID = strings.TrimSpace(modelID); modelID != "" && curStream.ModelID != modelID {
		curStream.ModelID = modelID
		changed = true
	}
	if thinkingLevel = strings.TrimSpace(thinkingLevel); thinkingLevel != "" && curStream.ThinkingLevel != thinkingLevel {
		curStream.ThinkingLevel = thinkingLevel
		changed = true
	}
	if curStream.HasPendingDialog != hasPending {
		curStream.HasPendingDialog = hasPending
		changed = true
	}
	if curStream.Status == domain.StreamStatusRunning && !curStream.ActiveActivity.Equal(activeActivity) {
		curStream.ActiveActivity = activeActivity
		changed = true
	}
	if !changed {
		return
	}
	opCtx, cancel := context.WithTimeout(ctx, subagentWakeOpTimeout)
	defer cancel()
	if err := c.host.UpsertExternalStream(opCtx, *curStream); err != nil && !errors.Is(err, domain.ErrNotFound) {
		c.logger.Warn("sync external subagent stream state failed",
			"parentSessionId", curStream.SessionID,
			"streamId", curStream.ID,
			"err", err,
		)
	}
}

func (c *SubagentCoordinator) syncActiveActivity(ctx context.Context, curStream *domain.Stream, activeActivity *domain.StreamActiveActivity) {
	if curStream.Status != domain.StreamStatusRunning || curStream.ActiveActivity.Equal(activeActivity) {
		return
	}
	curStream.ActiveActivity = activeActivity
	opCtx, cancel := context.WithTimeout(ctx, subagentWakeOpTimeout)
	defer cancel()
	if err := c.host.UpsertExternalStream(opCtx, *curStream); err != nil && !errors.Is(err, domain.ErrNotFound) {
		c.logger.Warn("sync external subagent active activity failed",
			"parentSessionId", curStream.SessionID,
			"streamId", curStream.ID,
			"err", err,
		)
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
	curStream.ActiveActivity = nil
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
