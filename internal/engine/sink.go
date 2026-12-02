package engine

import (
	"context"
	"encoding/json"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.DriverEventSink = (*driverSink)(nil)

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
	if s.rt.deleted {
		return true
	}
	return s.rt.activeLaunchID != 0 && s.rt.activeLaunchID != s.launchAttemptID
}

func (s *driverSink) OnStreamUpsert(ctx context.Context, stream domain.Stream) error {
	s.engine.commitPublishMu.Lock()
	defer s.engine.commitPublishMu.Unlock()
	if s.isStale() {
		return nil
	}
	stream.SessionID = s.sessionID
	stream.ID = normalizeStreamID(s.sessionID, stream.ID)
	return s.engine.store.UpsertStream(ctx, stream)
}

func (s *driverSink) OnEvent(ctx context.Context, event domain.NewStreamEvent) error {
	s.engine.commitPublishMu.Lock()
	defer s.engine.commitPublishMu.Unlock()
	if s.isStale() {
		return nil
	}

	event.StreamID = normalizeStreamID(s.sessionID, event.StreamID)
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}

	committed, err := s.engine.store.AppendEvents(ctx, s.sessionID, []domain.NewStreamEvent{event})
	if err != nil {
		return err
	}
	for _, ev := range committed {
		s.engine.broker.PublishSessionEvent(ev)
	}

	if event.Kind == domain.StreamEventKindTurn && event.StreamID == rootStreamID(s.sessionID) {
		s.handleRootTurnEvent(ctx, event.TurnID, event.PayloadJSON)
	}
	return nil
}

func (s *driverSink) handleRootTurnEvent(ctx context.Context, turnID string, raw json.RawMessage) {
	var payload domain.TurnEventPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return
	}

	switch payload.Status {
	case domain.TurnStatusStarted:
		s.rt.mu.Lock()
		updateToRunning := !s.rt.deleted && !s.rt.stopping && s.rt.activeLaunchID == s.launchAttemptID &&
			(turnID == "" || s.rt.turnID == turnID)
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
			_, _, _ = s.engine.updateSessionRuntimeLocked(ctx, s.sessionID, domain.SessionStatusRunning)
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

		s.rt.mu.Lock()
		applicable := !s.rt.deleted && !s.rt.stopping && s.rt.activeLaunchID == s.launchAttemptID &&
			(turnID == "" || s.rt.turnID == turnID)
		var shouldDispatch bool
		if applicable {
			s.rt.turnActive = false
			s.rt.turnID = ""
			s.rt.status = nextStatus
			shouldDispatch = !s.rt.queuePaused
		}
		s.rt.mu.Unlock()

		if applicable {
			_, _, _ = s.engine.updateSessionRuntimeLocked(ctx, s.sessionID, nextStatus)
		}
		if shouldDispatch {
			s.engine.triggerQueueDispatch(s.sessionID)
		}
	}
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
	s.rt.openDialogs[dialog.RequestID] = struct{}{}
	shouldWait := !s.rt.deleted && !s.rt.stopping && s.rt.status != domain.SessionStatusWaitingInput
	if shouldWait {
		s.rt.status = domain.SessionStatusWaitingInput
	}
	s.rt.mu.Unlock()

	s.engine.publishSessionAndShell(ctx, ev, nil)

	if shouldWait {
		_, _, _ = s.engine.updateSessionRuntimeLocked(ctx, s.sessionID, domain.SessionStatusWaitingInput)
	}
	return nil
}

func (s *driverSink) OnDialogCancel(ctx context.Context, requestID string) error {
	s.engine.commitPublishMu.Lock()
	defer s.engine.commitPublishMu.Unlock()
	if s.isStale() {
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

	s.engine.publishSessionAndShell(ctx, ev, nil)

	if shouldUpdate {
		_, _, _ = s.engine.updateSessionRuntimeLocked(ctx, s.sessionID, nextStatus)
	}
	return nil
}

func (s *driverSink) OnProcessExit(_ context.Context, launchAttemptID int64, exitErr error) {
	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()
	s.engine.commitPublishMu.Lock()
	defer s.engine.commitPublishMu.Unlock()

	if launchAttemptID <= 0 {
		launchAttemptID = s.launchAttemptID
	}
	if launchAttemptID != s.launchAttemptID {
		return
	}

	s.rt.mu.Lock()
	if launchAttemptID < s.rt.exitedLaunchID {
		s.rt.mu.Unlock()
		return
	}
	s.rt.exitedLaunchID = launchAttemptID
	isUnconfirmed := !s.rt.stopping && s.rt.unconfirmedExit && s.rt.unconfirmedLaunchID == launchAttemptID
	isCurrent := !s.rt.deleted && !s.rt.stopping && s.rt.activeLaunchID == launchAttemptID
	var exitedTurnID string
	var nextStatus domain.SessionStatus
	shouldUpdate := false
	shouldDispatch := false
	if isUnconfirmed {
		s.rt.unconfirmedExit = false
		s.rt.unconfirmedLaunchID = 0
		s.rt.unconfirmedDS = nil
		if !s.rt.deleted {
			nextStatus = domain.SessionStatusInterrupted
			s.rt.status = nextStatus
			shouldUpdate = true
			shouldDispatch = !s.rt.queuePaused
		}
	} else if isCurrent {
		wasAttached := s.rt.driverSession != nil
		wasTurnActive := s.rt.turnActive
		s.rt.driverSession = nil
		s.rt.activeLaunchID = 0
		s.rt.sandboxRestartRequired = false
		if wasAttached {
			if wasTurnActive && s.rt.turnID == s.rt.recordedTurnID {
				exitedTurnID = s.rt.turnID
			}
			s.rt.turnActive = false
			s.rt.turnID = ""
		}

		switch {
		case wasAttached && exitErr != nil && !s.engine.isShuttingDown():
			nextStatus = domain.SessionStatusError
			shouldUpdate = true
		case wasAttached && wasTurnActive:
			nextStatus = domain.SessionStatusInterrupted
			shouldUpdate = true
		}
		if shouldUpdate {
			s.rt.status = nextStatus
		}
	}
	s.rt.mu.Unlock()

	if !isUnconfirmed && !isCurrent {
		// stopDriverAsync / DeleteSession / Shutdown owns lease cleanup and status transitions.
		return
	}

	leaseErr := s.engine.store.ClearRuntimeLease(finCtx, s.sessionID, launchAttemptID)
	s.engine.forgetDeletedRuntime(s.rt)
	if leaseErr == nil && exitedTurnID != "" {
		s.recordExitedTurn(finCtx, exitedTurnID, nextStatus, exitErr)
	}

	if shouldUpdate {
		_, _, _ = s.engine.updateSessionRuntimeLocked(finCtx, s.sessionID, nextStatus)
	}
	if shouldDispatch && !s.engine.isShuttingDown() {
		s.engine.triggerQueueDispatch(s.sessionID)
	}
}

// recordExitedTurn persists a known active turn after its process and lease
// are gone. It publishes the event without requesting queue dispatch.
func (s *driverSink) recordExitedTurn(ctx context.Context, turnID string, status domain.SessionStatus, exitErr error) {
	payload := domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusInterrupted,
	}
	if status == domain.SessionStatusError {
		payload.Status = domain.TurnStatusFailed
		payload.ErrorCode = "process_exited"
		payload.ErrorMessage = exitErr.Error()
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	events, err := s.engine.store.AppendEvents(ctx, s.sessionID, []domain.NewStreamEvent{{
		StreamID:    rootStreamID(s.sessionID),
		TurnID:      turnID,
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: raw,
		CreatedAt:   time.Now().UTC(),
	}})
	if err == nil {
		for _, event := range events {
			s.engine.broker.PublishSessionEvent(event)
		}
	}
}
