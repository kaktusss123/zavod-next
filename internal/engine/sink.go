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

	committed, err := s.engine.store.AppendEvents(ctx, s.sessionID, []domain.NewStreamEvent{event})
	if err != nil {
		return err
	}
	for _, ev := range committed {
		s.engine.broker.PublishSessionEvent(ev)
	}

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
			if updated, ev, err := s.engine.store.UpdateSessionRuntime(ctx, s.sessionID, domain.SessionStatusRunning, nil); err == nil {
				s.engine.publishSessionAndShell(ctx, ev, &updated)
			}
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
		applicable := !s.rt.deleted && (s.rt.activeLaunchID == s.launchAttemptID || (s.rt.activeLaunchID == 0 && s.rt.stopping))
		var shouldDispatch bool
		if applicable {
			s.rt.turnActive = false
			s.rt.stopping = false
			s.rt.status = nextStatus
			shouldDispatch = !s.rt.queuePaused
		}
		s.rt.mu.Unlock()

		if applicable {
			if updated, ev, err := s.engine.store.UpdateSessionRuntime(ctx, s.sessionID, nextStatus, nil); err == nil {
				s.engine.publishSessionAndShell(ctx, ev, &updated)
			}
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
		if updated, statusEv, uErr := s.engine.store.UpdateSessionRuntime(ctx, s.sessionID, domain.SessionStatusWaitingInput, nil); uErr == nil {
			s.engine.publishSessionAndShell(ctx, statusEv, &updated)
		}
	}
	return nil
}

func (s *driverSink) OnDialogCancel(ctx context.Context, requestID string) error {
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
		if updated, statusEv, uErr := s.engine.store.UpdateSessionRuntime(ctx, s.sessionID, nextStatus, nil); uErr == nil {
			s.engine.publishSessionAndShell(ctx, statusEv, &updated)
		}
	}
	return nil
}

func (s *driverSink) OnProcessExit(ctx context.Context, launchAttemptID int64, exitErr error) {
	if launchAttemptID <= 0 {
		launchAttemptID = s.launchAttemptID
	}
	_ = s.engine.store.ClearRuntimeLease(context.Background(), s.sessionID, launchAttemptID)

	s.rt.mu.Lock()
	isCurrent := !s.rt.deleted && s.rt.activeLaunchID == launchAttemptID
	var nextStatus domain.SessionStatus
	shouldUpdate := false
	if isCurrent {
		wasTurnActive := s.rt.turnActive
		wasStopping := s.rt.stopping
		s.rt.driverSession = nil
		s.rt.activeLaunchID = 0
		s.rt.sandboxRestartRequired = false
		s.rt.turnActive = false
		s.rt.stopping = false

		switch {
		case wasStopping:
			nextStatus = domain.SessionStatusInterrupted
			shouldUpdate = true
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

	if shouldUpdate && !s.engine.isShuttingDown() {
		if updated, ev, err := s.engine.store.UpdateSessionRuntime(ctx, s.sessionID, nextStatus, nil); err == nil {
			s.engine.publishSessionAndShell(ctx, ev, &updated)
		}
	}
}
