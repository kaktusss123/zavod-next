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
	if s.isStale() {
		return nil
	}
	stream.SessionID = s.sessionID
	stream.ID = normalizeStreamID(s.sessionID, stream.ID)
	return s.engine.store.UpsertStream(ctx, stream)
}

func (s *driverSink) OnEvent(ctx context.Context, event domain.NewStreamEvent) error {
	if s.isStale() {
		return nil
	}

	event.StreamID = normalizeStreamID(s.sessionID, event.StreamID)
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}

	s.engine.commitPublishMu.Lock()
	committed, err := s.engine.store.AppendEvents(ctx, s.sessionID, []domain.NewStreamEvent{event})
	if err != nil {
		s.engine.commitPublishMu.Unlock()
		return err
	}
	for _, ev := range committed {
		s.engine.broker.PublishSessionEvent(ev)
	}
	s.engine.commitPublishMu.Unlock()

	if event.Kind == domain.StreamEventKindTurn && event.StreamID == rootStreamID(s.sessionID) {
		s.handleRootTurnEvent(ctx, event.PayloadJSON)
	}
	return nil
}

func (s *driverSink) handleRootTurnEvent(ctx context.Context, raw json.RawMessage) {
	var payload domain.TurnEventPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return
	}

	switch payload.Status {
	case domain.TurnStatusStarted:
		s.rt.mu.Lock()
		updateToRunning := !s.rt.deleted && !s.rt.stopping && s.rt.activeLaunchID == s.launchAttemptID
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
			_, _, _ = s.engine.updateSessionRuntimeAndPublish(ctx, s.sessionID, domain.SessionStatusRunning, nil)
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
		applicable := !s.rt.deleted && !s.rt.stopping && s.rt.activeLaunchID == s.launchAttemptID
		var shouldDispatch bool
		if applicable {
			s.rt.turnActive = false
			s.rt.status = nextStatus
			shouldDispatch = !s.rt.queuePaused
		}
		s.rt.mu.Unlock()

		if applicable {
			_, _, _ = s.engine.updateSessionRuntimeAndPublish(ctx, s.sessionID, nextStatus, nil)
		}
		if shouldDispatch {
			s.engine.triggerQueueDispatch(s.sessionID)
		}
	}
}

func (s *driverSink) OnDialogOpen(ctx context.Context, dialog domain.Dialog) error {
	if s.isStale() {
		return nil
	}

	dialog.SessionID = s.sessionID
	dialog.StreamID = normalizeStreamID(s.sessionID, dialog.StreamID)
	if dialog.State == "" {
		dialog.State = domain.DialogStatePending
	}
	if dialog.CreatedAt.IsZero() {
		dialog.CreatedAt = time.Now().UTC()
	}

	s.engine.commitPublishMu.Lock()
	ev, err := s.engine.store.OpenDialog(ctx, dialog)
	if err != nil {
		s.engine.commitPublishMu.Unlock()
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
	s.engine.commitPublishMu.Unlock()

	if shouldWait {
		_, _, _ = s.engine.updateSessionRuntimeAndPublish(ctx, s.sessionID, domain.SessionStatusWaitingInput, nil)
	}
	return nil
}

func (s *driverSink) OnDialogCancel(ctx context.Context, requestID string) error {
	if s.isStale() {
		return nil
	}

	s.engine.commitPublishMu.Lock()
	ev, err := s.engine.store.CancelDialog(ctx, requestID)
	if err != nil {
		s.engine.commitPublishMu.Unlock()
		return err
	}

	s.rt.mu.Lock()
	delete(s.rt.openDialogs, requestID)
	var nextStatus domain.SessionStatus
	shouldUpdate := !s.rt.deleted && !s.rt.stopping &&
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
	s.engine.commitPublishMu.Unlock()

	if shouldUpdate {
		_, _, _ = s.engine.updateSessionRuntimeAndPublish(ctx, s.sessionID, nextStatus, nil)
	}
	return nil
}

func (s *driverSink) OnProcessExit(_ context.Context, launchAttemptID int64, exitErr error) {
	if launchAttemptID <= 0 {
		launchAttemptID = s.launchAttemptID
	}

	s.rt.mu.Lock()
	isUnconfirmed := !s.rt.stopping && s.rt.unconfirmedExit && s.rt.unconfirmedLaunchID == launchAttemptID
	isCurrent := !s.rt.deleted && !s.rt.stopping && s.rt.activeLaunchID == launchAttemptID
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
		wasTurnActive := s.rt.turnActive
		s.rt.driverSession = nil
		s.rt.activeLaunchID = 0
		s.rt.sandboxRestartRequired = false
		s.rt.turnActive = false

		switch {
		case exitErr != nil:
			nextStatus = domain.SessionStatusError
			shouldUpdate = true
		case wasTurnActive:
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

	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()
	_ = s.engine.store.ClearRuntimeLease(finCtx, s.sessionID, launchAttemptID)

	if shouldUpdate && !s.engine.isShuttingDown() {
		_, _, _ = s.engine.updateSessionRuntimeAndPublish(finCtx, s.sessionID, nextStatus, nil)
	}
	if shouldDispatch && !s.engine.isShuttingDown() {
		s.engine.triggerQueueDispatch(s.sessionID)
	}
}
