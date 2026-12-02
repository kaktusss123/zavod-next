package engine

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) UpdateQueuedMessage(ctx context.Context, sessionID, msgID, text string) (domain.QueuedMessage, error) {
	if sessionID == "" || msgID == "" {
		return domain.QueuedMessage{}, fmt.Errorf("%w: sessionId and msgId are required", domain.ErrBadRequest)
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	msg, ev, err := e.store.UpdateQueuedMessage(ctx, sessionID, msgID, text)
	if err != nil {
		return domain.QueuedMessage{}, err
	}
	e.publishSessionAndShell(ctx, ev, nil)
	return msg, nil
}

func (e *Engine) DeleteQueuedMessage(ctx context.Context, sessionID, msgID string) error {
	if sessionID == "" || msgID == "" {
		return fmt.Errorf("%w: sessionId and msgId are required", domain.ErrBadRequest)
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	ev, err := e.store.DeleteQueuedMessage(ctx, sessionID, msgID)
	if err != nil {
		return err
	}
	e.publishSessionAndShell(ctx, ev, nil)
	return nil
}

func (e *Engine) ResumeQueue(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	e.commitPublishMu.Lock()
	ev, err := e.store.SetQueuePaused(ctx, sessionID, false)
	if err != nil {
		e.commitPublishMu.Unlock()
		return err
	}

	rt := e.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	rt.initialized = true
	rt.queuePaused = false
	rt.mu.Unlock()

	e.publishSessionAndShell(ctx, ev, nil)
	e.commitPublishMu.Unlock()

	e.triggerQueueDispatch(sessionID)
	return nil
}

func (e *Engine) triggerQueueDispatch(sessionID string) {
	if e.isShuttingDown() {
		return
	}
	rt := e.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	if rt.deleted || rt.stopping || rt.queuePaused || rt.turnActive || rt.claiming {
		rt.mu.Unlock()
		return
	}
	if rt.dispatching {
		rt.queuePending = true
		rt.mu.Unlock()
		return
	}
	rt.dispatching = true
	rt.mu.Unlock()

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		e.runQueueDispatch(rt)
	}()
}

func (e *Engine) runQueueDispatch(rt *sessionRuntime) {
	for {
		e.dispatchOneQueued(rt)

		rt.mu.Lock()
		if !rt.queuePending || rt.deleted || rt.stopping || rt.queuePaused || rt.turnActive || rt.claiming || e.isShuttingDown() {
			rt.queuePending = false
			rt.dispatching = false
			rt.mu.Unlock()
			return
		}
		rt.queuePending = false
		rt.mu.Unlock()
	}
}

func (e *Engine) dispatchOneQueued(rt *sessionRuntime) {
	ctx := e.baseCtx
	if e.isShuttingDown() {
		return
	}

	sess, err := e.store.GetSession(ctx, rt.sessionID)
	if err != nil || sess.DeletedAt != nil {
		return
	}

	rt.mu.Lock()
	rt.syncFromStoreLocked(sess)
	if sess.QueuePaused {
		rt.queuePaused = true
	}
	if rt.deleted || rt.stopping || rt.queuePaused || rt.turnActive || rt.claiming ||
		sess.Status == domain.SessionStatusRunning ||
		sess.Status == domain.SessionStatusStopping ||
		sess.Status == domain.SessionStatusWaitingInput {
		rt.mu.Unlock()
		return
	}
	claimDone := make(chan struct{})
	rt.claiming = true
	rt.claimDone = claimDone
	rt.mu.Unlock()

	stillClaiming := true
	releaseTurn := false
	defer func() {
		if stillClaiming || releaseTurn {
			rt.mu.Lock()
			if stillClaiming {
				rt.claiming = false
				if rt.claimDone == claimDone {
					rt.claimDone = nil
				}
				close(claimDone)
			}
			if releaseTurn {
				rt.turnActive = false
			}
			rt.mu.Unlock()
		}
	}()

	e.commitPublishMu.Lock()
	lease, err := e.store.ClaimNextQueuedForDispatch(ctx, rt.sessionID)
	if err != nil || lease == nil {
		e.commitPublishMu.Unlock()
		return
	}

	rt.mu.Lock()
	rt.claiming = false
	if rt.claimDone == claimDone {
		rt.claimDone = nil
	}
	close(claimDone)
	stillClaiming = false
	rt.turnActive = true
	releaseTurn = true
	rt.mu.Unlock()
	pubCtx, cancelPub := newFinalizationContext()
	if lease.MessageEvent != nil {
		if lease.MessageEvent.Seq < lease.Event.Seq {
			e.publishSessionAndShell(pubCtx, *lease.MessageEvent, nil)
			e.publishSessionAndShell(pubCtx, lease.Event, nil)
		} else {
			e.publishSessionAndShell(pubCtx, lease.Event, nil)
			e.publishSessionAndShell(pubCtx, *lease.MessageEvent, nil)
		}
	} else {
		e.publishSessionAndShell(pubCtx, lease.Event, nil)
	}
	cancelPub()
	e.commitPublishMu.Unlock()

	ds, launchID, err := e.ensureDriverSession(ctx, rt, sess)
	if err != nil {
		finCtx, cancelFin := newFinalizationContext()
		e.commitPublishMu.Lock()
		if finEv, finErr := e.store.FinishDelivery(finCtx, lease.AttemptID, domain.DeliveryStateNotSent, "launch_failed"); finErr == nil {
			e.publishSessionAndShell(finCtx, finEv, nil)
		}
		e.commitPublishMu.Unlock()
		cancelFin()
		return
	}

	runCtx, cancelRun := newFinalizationContext()
	e.markSessionRunningIfCurrent(runCtx, rt, launchID)
	cancelRun()

	if err := e.hitFailpoint(ctx, FailpointBeforeDriverSend, rt.sessionID); err != nil {
		return
	}

	guard := domain.DeliveryGuard{
		LaunchAttemptID:   launchID,
		DeliveryAttemptID: lease.AttemptID,
		BeforeWrite: func() error {
			rt.mu.Lock()
			defer rt.mu.Unlock()
			if rt.deleted || rt.stopping || rt.activeLaunchID != launchID {
				return domain.ErrLaunchSuperseded
			}
			if rt.queuePaused {
				return domain.ErrQueuePaused
			}
			return nil
		},
	}

	turnID := lease.TurnID
	if turnID == "" {
		turnID = lease.AttemptID
	}
	if turnID == "" {
		turnID = newID()
	}

	releaseTurn = false
	outcome := ds.SendInput(ctx, domain.TurnInput{
		TurnID:      turnID,
		Text:        lease.Message.Text,
		Attachments: lease.Message.Attachments,
	}, guard)

	if err := e.hitFailpoint(ctx, FailpointAfterDriverSend, rt.sessionID); err != nil {
		rt.mu.Lock()
		rt.turnActive = false
		rt.mu.Unlock()
		return
	}

	state := normalizeDeliveryState(outcome.State)
	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()

	e.commitPublishMu.Lock()
	finEv, err := e.store.FinishDelivery(finCtx, lease.AttemptID, state, outcome.ErrorCode)
	if err == nil {
		e.publishSessionAndShell(finCtx, finEv, nil)
	}
	e.commitPublishMu.Unlock()
	if state != domain.DeliveryStateDelivered {
		e.handleFailedDeliveryTransition(finCtx, rt, launchID, state)
	}
}
