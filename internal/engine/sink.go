package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var (
	_ domain.DriverEventSink       = (*driverSink)(nil)
	_ domain.SecretFileCaptureSink = (*driverSink)(nil)
)

type driverSink struct {
	engine          *Engine
	rt              *sessionRuntime
	sessionID       string
	launchAttemptID int64
}

func newDriverSink(engine *Engine, rt *sessionRuntime, launchAttemptID int64) *driverSink {
	return &driverSink{
		engine:          engine,
		rt:              rt,
		sessionID:       rt.sessionID,
		launchAttemptID: launchAttemptID,
	}
}

func (s *driverSink) isStale() bool {
	s.rt.mu.Lock()
	defer s.rt.mu.Unlock()
	return s.rt.deleted || s.rt.activeLaunchID != s.launchAttemptID
}

func (s *driverSink) CaptureSecretToolOutput(ctx context.Context, name, sourceRef string, data []byte) (domain.SecretFileRef, error) {
	if s.isStale() {
		return domain.SecretFileRef{}, domain.ErrLaunchSuperseded
	}
	return s.engine.CaptureToolOutputSecret(ctx, s.sessionID, name, sourceRef, data)
}

func (s *driverSink) OnStreamUpsert(ctx context.Context, stream domain.Stream) error {
	s.engine.commitPublishMu.Lock()
	defer s.engine.commitPublishMu.Unlock()
	if s.isStale() {
		return nil
	}
	stream.SessionID = s.sessionID
	stream.ID = normalizeStreamID(s.sessionID, stream.ID)
	event, err := s.engine.store.UpsertStream(ctx, stream)
	if err != nil {
		return err
	}
	if event != nil {
		s.trackSubagentStream(stream)
		s.engine.publishSessionAndShell(*event)
	}
	return nil
}

func (s *driverSink) trackSubagentStream(stream domain.Stream) {
	s.rt.mu.Lock()
	defer s.rt.mu.Unlock()
	if stream.Status == "" || stream.Status == domain.StreamStatusRunning {
		if s.rt.runningSubagents == nil {
			s.rt.runningSubagents = make(map[string]int64)
		}
		s.rt.runningSubagents[stream.ID] = s.launchAttemptID
	} else {
		delete(s.rt.runningSubagents, stream.ID)
	}
}

func isSecretMarkEvent(event domain.NewStreamEvent) bool {
	return (strings.TrimSpace(event.SecretToolCallID) != "" && strings.TrimSpace(event.TurnID) != "") ||
		len(event.SecretUncertainTargets) > 0
}

func (s *driverSink) OnEvent(ctx context.Context, event domain.NewStreamEvent) error {
	s.engine.commitPublishMu.Lock()
	defer s.engine.commitPublishMu.Unlock()
	event.StreamID = normalizeStreamID(s.sessionID, event.StreamID)
	if s.isStale() {
		if isSecretMarkEvent(event) {
			return s.recordClosingSecretMarkLocked(ctx, event)
		}
		return s.recordClosingTurn(ctx, event)
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}

	var (
		rootTurn   domain.TurnEventPayload
		isRootTurn bool
	)
	if event.Kind == domain.StreamEventKindTurn && event.StreamID == rootStreamID(s.sessionID) {
		rootTurn, isRootTurn = decodeRootLifecycleTurn(event.PayloadJSON)
	}
	if isRootTurn && isTerminalTurnStatus(rootTurn.Status) {
		if err := s.pauseQueueBeforeTerminalLocked(ctx, event.TurnID); err != nil {
			return err
		}
	}

	isSecretMark := isSecretMarkEvent(event)
	committed, err := s.appendEventLocked(ctx, event, isSecretMark)
	if err != nil {
		if isSecretMark {
			s.engine.broker.InvalidateSession(s.sessionID, domain.ResyncReasonSeqGap)
		}
		return err
	}
	invalidate := (isSecretMark && len(committed) > 0) || slices.ContainsFunc(committed, func(ev domain.StreamEvent) bool {
		return ev.SecretMarkRecorded
	})
	var shellSyncSeq int64
	for _, ev := range committed {
		if ev.Kind == domain.StreamEventKindStream {
			var lifecycle domain.StreamLifecycleEventPayload
			if json.Unmarshal(ev.PayloadJSON, &lifecycle) == nil {
				s.trackSubagentStream(lifecycle.Stream)
			}
			shellSyncSeq = ev.Seq
		}
		if !invalidate {
			s.engine.broker.PublishSessionEvent(ev)
		}
	}
	if invalidate {
		// Force active and activating subscribers to reload the redacted projection
		// instead of keeping pre-mark fields in their cached history or technical JSON.
		s.engine.broker.InvalidateSession(s.sessionID, domain.ResyncReasonSeqGap)
	}

	publishedShell := false
	if isRootTurn {
		publishedShell = s.handleRootTurnEvent(ctx, event.TurnID, rootTurn)
		if !publishedShell && len(committed) > 0 {
			shellSyncSeq = committed[len(committed)-1].Seq
		}
	}
	if !publishedShell && shellSyncSeq > 0 {
		s.engine.publishShellUpsert(s.sessionID, shellSyncSeq)
	}
	return nil
}

func (s *driverSink) appendEventLocked(ctx context.Context, event domain.NewStreamEvent, retrySecret bool) ([]domain.StreamEvent, error) {
	attempts := 1
	if retrySecret {
		attempts = 3
	}
	var err error
	for attempt := range attempts {
		var committed []domain.StreamEvent
		committed, err = s.engine.store.AppendEvents(ctx, s.sessionID, []domain.NewStreamEvent{event})
		if err == nil || !retrySecret || attempt+1 == attempts ||
			errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrBadRequest) {
			return committed, err
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, err
		case <-timer.C:
		}
	}
	return nil, err
}

// A closing launch may still deliver a late secret mark for an address it
// already persisted before Stop completed. Never relay the stale payload, open
// new records, or mutate runtime status.
func (s *driverSink) recordClosingSecretMarkLocked(ctx context.Context, event domain.NewStreamEvent) error {
	s.rt.mu.Lock()
	ownsClosing := !s.rt.deleted && s.rt.closingLaunchID == s.launchAttemptID
	s.rt.mu.Unlock()
	if !ownsClosing {
		return nil
	}

	if len(event.SecretUncertainTargets) > 0 {
		mark := domain.NewStreamEvent{
			StreamID:               event.StreamID,
			Kind:                   domain.StreamEventKindSession,
			CreatedAt:              event.CreatedAt,
			SecretUncertainTargets: event.SecretUncertainTargets,
		}
		if mark.CreatedAt.IsZero() {
			mark.CreatedAt = time.Now().UTC()
		}
		committed, err := s.appendEventLocked(ctx, mark, true)
		if err != nil {
			s.engine.broker.InvalidateSession(s.sessionID, domain.ResyncReasonSeqGap)
			return err
		}
		if len(committed) > 0 {
			s.engine.broker.InvalidateSession(s.sessionID, domain.ResyncReasonSeqGap)
		}
		return nil
	}

	mark := domain.NewStreamEvent{
		StreamID:               event.StreamID,
		TurnID:                 event.TurnID,
		Kind:                   domain.StreamEventKindToolCall,
		CreatedAt:              event.CreatedAt,
		SecretToolCallID:       event.SecretToolCallID,
		SecretMarkExistingOnly: true,
	}
	if mark.CreatedAt.IsZero() {
		mark.CreatedAt = time.Now().UTC()
	}
	if _, err := s.appendEventLocked(ctx, mark, true); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil
		}
		s.engine.broker.InvalidateSession(s.sessionID, domain.ResyncReasonSeqGap)
		return err
	}
	s.engine.broker.InvalidateSession(s.sessionID, domain.ResyncReasonSeqGap)
	return nil
}

// A revoked driver can finish the interrupted turn until its close owner
// commits a fallback terminal. Other callbacks from that generation are stale.
func (s *driverSink) recordClosingTurn(ctx context.Context, event domain.NewStreamEvent) error {
	if event.Kind != domain.StreamEventKindTurn || event.StreamID != rootStreamID(s.sessionID) {
		return nil
	}
	payload, ok := decodeRootLifecycleTurn(event.PayloadJSON)
	if !ok || !isTerminalTurnStatus(payload.Status) {
		return nil
	}

	s.rt.mu.Lock()
	turnID := s.rt.closingTurnID
	ownsTurn := !s.rt.deleted && s.rt.closingLaunchID == s.launchAttemptID &&
		turnID != "" && (event.TurnID == "" || turnID == event.TurnID)
	s.rt.mu.Unlock()
	if !ownsTurn {
		return nil
	}

	event.TurnID = turnID
	events, err := s.engine.store.AppendEvents(ctx, s.sessionID, []domain.NewStreamEvent{event})
	if err != nil {
		return err
	}
	s.rt.mu.Lock()
	s.rt.closingTurnID = ""
	s.rt.mu.Unlock()
	s.engine.publishSessionAndShell(events...)
	return nil
}

func decodeRootLifecycleTurn(raw json.RawMessage) (domain.TurnEventPayload, bool) {
	var payload domain.TurnEventPayload
	if err := json.Unmarshal(raw, &payload); err != nil ||
		payload.DeliveryAttemptID != "" || payload.DeliveryEvidence != "" || payload.DeliveryState != "" {
		return domain.TurnEventPayload{}, false
	}
	return payload, true
}

func isTerminalTurnStatus(status domain.TurnStatus) bool {
	switch status {
	case domain.TurnStatusCompleted, domain.TurnStatusInterrupted, domain.TurnStatusFailed, domain.TurnStatusUncertain:
		return true
	default:
		return false
	}
}

func (s *driverSink) isApplicableRootTurnLocked(turnID string) bool {
	return !s.rt.deleted && !s.rt.stopping && s.rt.activeLaunchID == s.launchAttemptID &&
		(turnID == "" || s.rt.turnID == turnID)
}

// pauseQueueBeforeTerminalLocked durably pauses the queue before appending or
// publishing a terminal root turn event when the live process needs a restart.
// Caller must hold commitPublishMu and must not hold rt.mu.
func (s *driverSink) pauseQueueBeforeTerminalLocked(ctx context.Context, turnID string) error {
	s.rt.mu.Lock()
	shouldPause := s.isApplicableRootTurnLocked(turnID) &&
		driverNeedsRestart(s.rt.driverSession) &&
		!s.rt.queuePaused
	s.rt.mu.Unlock()
	if !shouldPause {
		return nil
	}

	pauseEv, err := s.engine.store.SetQueuePaused(ctx, s.sessionID, true)
	if err != nil {
		return err
	}
	s.rt.mu.Lock()
	s.rt.queuePaused = true
	s.rt.mu.Unlock()
	s.engine.publishSessionAndShell(pauseEv)
	return nil
}

func (s *driverSink) handleRootTurnEvent(ctx context.Context, turnID string, payload domain.TurnEventPayload) bool {
	switch payload.Status {
	case domain.TurnStatusStarted:
		s.rt.mu.Lock()
		updateToRunning := s.isApplicableRootTurnLocked(turnID)
		if updateToRunning {
			s.rt.turnActive = true
			if s.rt.status == domain.SessionStatusRunning {
				updateToRunning = false
			} else {
				s.rt.status = domain.SessionStatusRunning
			}
		}
		s.rt.mu.Unlock()
		if updateToRunning {
			_, _, err := s.engine.updateSessionRuntimeLocked(ctx, s.sessionID, domain.SessionStatusRunning)
			return err == nil
		}

	case domain.TurnStatusCompleted, domain.TurnStatusInterrupted, domain.TurnStatusFailed, domain.TurnStatusUncertain:
		var nextStatus domain.SessionStatus
		switch payload.Status {
		case domain.TurnStatusCompleted:
			nextStatus = domain.SessionStatusIdle
		case domain.TurnStatusInterrupted:
			nextStatus = domain.SessionStatusInterrupted
		default:
			nextStatus = domain.SessionStatusError
		}

		s.rt.lockWriteState()
		applicable := s.isApplicableRootTurnLocked(turnID)
		var shouldDispatch bool
		if applicable {
			s.rt.turnActive = false
			s.rt.turnID = ""
			s.rt.status = nextStatus
			shouldDispatch = !s.rt.queuePaused && !driverNeedsRestart(s.rt.driverSession)
		}
		s.rt.unlockWriteState()

		published := false
		if applicable {
			_, _, err := s.engine.updateSessionRuntimeLocked(ctx, s.sessionID, nextStatus)
			published = err == nil
		}
		if shouldDispatch {
			s.engine.triggerQueueDispatch(s.sessionID)
		}
		return published
	}
	return false
}

func (s *driverSink) OnDialogOpen(ctx context.Context, dialog domain.Dialog) error {
	s.engine.commitPublishMu.Lock()
	defer s.engine.commitPublishMu.Unlock()
	s.rt.mu.Lock()
	current := !s.rt.deleted && !s.rt.stopping && s.rt.activeLaunchID == s.launchAttemptID
	s.rt.mu.Unlock()
	if !current {
		return domain.ErrLaunchSuperseded
	}

	dialog.SessionID = s.sessionID
	dialog.StreamID = normalizeStreamID(s.sessionID, dialog.StreamID)
	if dialog.State == "" {
		dialog.State = domain.DialogStatePending
	}
	if dialog.CreatedAt.IsZero() {
		dialog.CreatedAt = time.Now().UTC()
	}

	ev, err := s.engine.store.OpenDialog(ctx, dialog)
	if err != nil {
		return err
	}

	s.rt.mu.Lock()
	s.rt.openDialogs[dialog.RequestID] = s.launchAttemptID
	shouldWait := !s.rt.deleted && !s.rt.stopping && s.rt.status != domain.SessionStatusWaitingInput
	if shouldWait {
		s.rt.status = domain.SessionStatusWaitingInput
	}
	s.rt.mu.Unlock()

	s.engine.publishSessionAndShell(ev)

	if shouldWait {
		_, _, _ = s.engine.updateSessionRuntimeLocked(ctx, s.sessionID, domain.SessionStatusWaitingInput)
	}
	return nil
}

func (s *driverSink) OnDialogCancel(ctx context.Context, requestID string) error {
	s.engine.commitPublishMu.Lock()
	defer s.engine.commitPublishMu.Unlock()
	s.rt.mu.Lock()
	ownsDialog := !s.rt.deleted && s.rt.activeLaunchID == s.launchAttemptID &&
		s.rt.openDialogs[requestID] == s.launchAttemptID
	s.rt.mu.Unlock()
	if !ownsDialog {
		return nil
	}

	ev, err := s.engine.store.CancelDialog(ctx, requestID)
	if err != nil {
		return err
	}

	s.rt.mu.Lock()
	delete(s.rt.openDialogs, requestID)
	var nextStatus domain.SessionStatus
	shouldUpdate := !s.rt.deleted && !s.rt.stopping &&
		s.rt.activeLaunchID == s.launchAttemptID &&
		s.rt.status == domain.SessionStatusWaitingInput &&
		len(s.rt.openDialogs) == 0
	if shouldUpdate {
		if s.rt.turnActive {
			nextStatus = domain.SessionStatusRunning
		} else {
			nextStatus = domain.SessionStatusIdle
		}
		s.rt.status = nextStatus
	}
	s.rt.mu.Unlock()

	s.engine.publishSessionAndShell(ev)

	if shouldUpdate {
		_, _, _ = s.engine.updateSessionRuntimeLocked(ctx, s.sessionID, nextStatus)
	}
	return nil
}

func (s *driverSink) OnProcessExit(_ context.Context, launchAttemptID int64, exitErr error) {
	if launchAttemptID <= 0 {
		launchAttemptID = s.launchAttemptID
	}
	if launchAttemptID != s.launchAttemptID {
		return
	}

	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()
	s.engine.commitPublishMu.Lock()
	defer s.engine.commitPublishMu.Unlock()

	rt := s.rt
	rt.mu.Lock()
	if launchAttemptID < rt.exitedLaunchID {
		rt.mu.Unlock()
		return
	}
	rt.exitedLaunchID = launchAttemptID
	isUnconfirmed := !rt.stopping && rt.unconfirmedExit && rt.unconfirmedLaunchID == launchAttemptID
	isCurrent := !rt.deleted && !rt.stopping && rt.activeLaunchID == launchAttemptID
	req := rt.closingFinalizationLocked(launchAttemptID, "", true)
	shouldDispatch := false
	if isUnconfirmed {
		var status domain.SessionStatus
		if !rt.deleted {
			status = domain.SessionStatusInterrupted
			shouldDispatch = !rt.queuePaused
		}
		req = rt.closingFinalizationLocked(launchAttemptID, status, true)
	} else if isCurrent {
		wasAttached := rt.driverSession != nil
		switch {
		case wasAttached && exitErr != nil && !s.engine.isShuttingDown():
			req.Status = domain.SessionStatusError
		case (wasAttached && rt.turnActive) || rt.status == domain.SessionStatusWaitingInput:
			req.Status = domain.SessionStatusInterrupted
		case rt.sandboxRestartRequired:
			req.Status = rt.status
		}
		if wasAttached && rt.turnActive && rt.turnID == rt.recordedTurnID {
			req.Terminal = runtimeTerminal(rt.turnID, req.Status, exitErr)
		}
	}
	rt.mu.Unlock()

	if !isUnconfirmed && !isCurrent {
		// Stop, Delete and Shutdown settle their own retiring generations.
		return
	}
	if err := s.engine.finalizeRuntimeLocked(finCtx, req); err != nil {
		return
	}

	rt.lockWriteState()
	rt.clearClosingLocked(launchAttemptID, req)
	if isUnconfirmed {
		rt.unconfirmedExit = false
		rt.unconfirmedLaunchID = 0
		rt.unconfirmedDS = nil
	} else {
		wasAttached := rt.driverSession != nil
		rt.driverSession = nil
		rt.activeLaunchID = 0
		if wasAttached {
			rt.turnActive = false
			rt.turnID = ""
		}
	}
	rt.unlockWriteState()

	s.engine.forgetDeletedRuntime(rt)
	if shouldDispatch && !s.engine.isShuttingDown() {
		s.engine.triggerQueueDispatch(s.sessionID)
	}
}

func (rt *sessionRuntime) dialogIDsLocked(launchID int64) []string {
	var ids []string
	for id, generation := range rt.openDialogs {
		if generation == launchID {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (rt *sessionRuntime) clearDialogsLocked(launchID int64) {
	for id, generation := range rt.openDialogs {
		if generation == launchID {
			delete(rt.openDialogs, id)
		}
	}
}

func runtimeTerminal(turnID string, status domain.SessionStatus, exitErr error) *domain.NewStreamEvent {
	if turnID == "" {
		return nil
	}
	payload := domain.TurnEventPayload{
		Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusInterrupted,
	}
	if status == domain.SessionStatusError && exitErr != nil {
		payload.Status = domain.TurnStatusFailed
		payload.ErrorCode = "process_exited"
		payload.ErrorMessage = exitErr.Error()
		var turnErr *domain.DriverTurnExitError
		if errors.As(exitErr, &turnErr) && turnErr.TurnID == turnID {
			if turnErr.ErrorCode != "" {
				payload.ErrorCode = turnErr.ErrorCode
			}
			if turnErr.ErrorMessage != "" {
				payload.ErrorMessage = turnErr.ErrorMessage
			}
		}
	}
	raw, _ := json.Marshal(payload)
	return &domain.NewStreamEvent{TurnID: turnID, Kind: domain.StreamEventKindTurn, PayloadJSON: raw}
}

func (e *Engine) finalizeRuntimeLocked(ctx context.Context, req domain.RuntimeFinalization) error {
	events, err := e.store.FinalizeRuntime(ctx, req)
	if err != nil {
		e.cfg.Logger.Error("finalize driver runtime", "sessionId", req.SessionID, "err", err)
		return err
	}
	e.publishSessionAndShell(events...)
	return nil
}
