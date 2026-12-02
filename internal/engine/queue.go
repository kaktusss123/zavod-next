package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) UpdateQueuedMessage(ctx context.Context, sessionID, msgID, text string) (domain.QueuedMessage, error) {
	if sessionID == "" || msgID == "" {
		return domain.QueuedMessage{}, fmt.Errorf("%w: sessionId and msgId are required", domain.ErrBadRequest)
	}
	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return domain.QueuedMessage{}, err
	}
	if _, ok := e.drivers[sess.Harness].(inputValidator); ok {
		msg, err := e.store.GetQueuedMessage(ctx, sessionID, msgID)
		if err != nil {
			return domain.QueuedMessage{}, err
		}
		attachments, err := e.verifyAttachments(ctx, sess.WorkspaceDir, msg.Attachments)
		if err != nil {
			return domain.QueuedMessage{}, err
		}
		if err := e.validateInputSize(ctx, sess, domain.InputModeSend, text, attachments); err != nil {
			return domain.QueuedMessage{}, err
		}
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
	if rt.deleted || rt.stopping || rt.unconfirmedExit || rt.queuePaused || rt.turnActive || rt.claiming {
		rt.mu.Unlock()
		return
	}
	if rt.dispatching {
		rt.queuePending = true
		rt.mu.Unlock()
		return
	}
	if !e.admitWorker() {
		rt.mu.Unlock()
		return
	}
	rt.dispatching = true
	rt.mu.Unlock()
	go func() {
		defer e.wg.Done()
		e.runQueueDispatch(rt)
	}()
}

func (e *Engine) runQueueDispatch(rt *sessionRuntime) {
	for {
		e.dispatchOneQueued(rt)

		rt.mu.Lock()
		if !rt.queuePending || rt.deleted || rt.stopping || rt.unconfirmedExit || rt.queuePaused || rt.turnActive || rt.claiming || e.isShuttingDown() {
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
	if rt.deleted || rt.stopping || rt.unconfirmedExit || rt.queuePaused || rt.turnActive || rt.claiming ||
		rt.status == domain.SessionStatusRunning ||
		rt.status == domain.SessionStatusStopping ||
		rt.status == domain.SessionStatusWaitingInput {
		rt.mu.Unlock()
		return
	}
	claimDone := make(chan struct{})
	rt.claiming = true
	rt.claimDone = claimDone
	stopGen := rt.stopGen
	rt.mu.Unlock()

	stillClaiming := true
	releaseTurn := false
	var turnID string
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
			if releaseTurn && rt.turnID == turnID {
				rt.turnActive = false
				rt.turnID = ""
			}
			rt.mu.Unlock()
		}
	}()

	e.commitPublishMu.Lock()
	rt.mu.Lock()
	superseded := rt.stopGen != stopGen || rt.deleted || rt.stopping || rt.queuePaused || e.isShuttingDown()
	rt.mu.Unlock()
	if superseded {
		e.commitPublishMu.Unlock()
		return
	}
	lease, err := e.store.ClaimNextQueuedForDispatch(ctx, rt.sessionID)
	if err != nil || lease == nil {
		e.commitPublishMu.Unlock()
		return
	}

	turnID = lease.TurnID
	if turnID == "" {
		turnID = lease.AttemptID
	}
	if turnID == "" {
		turnID = newID()
	}

	rt.mu.Lock()
	rt.claiming = false
	if rt.claimDone == claimDone {
		rt.claimDone = nil
	}
	close(claimDone)
	stillClaiming = false
	rt.turnActive = true
	rt.turnID = turnID
	releaseTurn = true
	rt.mu.Unlock()
	pubCtx, cancelPub := newFinalizationContext()
	lastPublishedSeq := lease.Event.Seq
	if lease.MessageEvent != nil {
		if lease.MessageEvent.Seq > lastPublishedSeq {
			lastPublishedSeq = lease.MessageEvent.Seq
		}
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

	var resolvedAttachments []domain.AttachmentRef
	if len(lease.Message.Attachments) > 0 {
		var attErr error
		resolvedAttachments, attErr = e.verifyAttachments(ctx, sess.WorkspaceDir, lease.Message.Attachments)
		if attErr != nil {
			finCtx, cancelFin := newFinalizationContext()
			_ = e.finishAndPublishQueuedDelivery(finCtx, rt.sessionID, lease.AttemptID, domain.DeliveryStateNotSent, "attachment_verification_failed", lastPublishedSeq)
			cancelFin()
			return
		}
	}

	if err := e.validateInputSize(ctx, sess, domain.InputModeSend, lease.Message.Text, resolvedAttachments); err != nil {
		finCtx, cancelFin := newFinalizationContext()
		defer cancelFin()
		code := "invalid_input"
		if errors.Is(err, domain.ErrPayloadTooLarge) {
			code = "payload_too_large"
		}
		_ = e.finishAndPublishQueuedDelivery(finCtx, rt.sessionID, lease.AttemptID, domain.DeliveryStateNotSent, code, lastPublishedSeq)
		return
	}

	ds, launchID, err := e.ensureDriverSession(ctx, rt, sess, stopGen, lease.AttemptID)
	if err != nil {
		finCtx, cancelFin := newFinalizationContext()
		_ = e.finishAndPublishQueuedDelivery(finCtx, rt.sessionID, lease.AttemptID, domain.DeliveryStateNotSent, "launch_failed", lastPublishedSeq)
		cancelFin()
		return
	}

	runCtx, cancelRun := newFinalizationContext()
	e.markSessionRunningIfCurrent(runCtx, rt, launchID, stopGen, turnID)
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
			if !rt.isCurrentTurnLocked(launchID, stopGen, turnID) || e.isShuttingDown() {
				return domain.ErrLaunchSuperseded
			}
			if rt.queuePaused {
				return domain.ErrQueuePaused
			}
			return nil
		},
	}

	releaseTurn = false
	outcome := ds.SendInput(ctx, domain.TurnInput{
		TurnID:      turnID,
		Text:        lease.Message.Text,
		Attachments: resolvedAttachments,
	}, guard)

	if err := e.hitFailpoint(ctx, FailpointAfterDriverSend, rt.sessionID); err != nil {
		rt.releaseTurn(turnID)
		return
	}

	state := normalizeDeliveryState(outcome.State)
	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()

	_ = e.finishAndPublishQueuedDelivery(finCtx, rt.sessionID, lease.AttemptID, state, outcome.ErrorCode, lastPublishedSeq)
	if state != domain.DeliveryStateDelivered {
		e.handleFailedDeliveryTransition(finCtx, rt, launchID, stopGen, turnID, state)
	}
}

func (e *Engine) finishAndPublishQueuedDelivery(
	ctx context.Context,
	sessionID string,
	attemptID string,
	state domain.DeliveryState,
	errCode string,
	lastPublishedSeq int64,
) error {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	beforeSeq := e.latestSessionEventSeq(ctx, sessionID, lastPublishedSeq)
	finEv, err := e.store.FinishDelivery(ctx, attemptID, state, errCode)
	if err != nil {
		return err
	}
	evs, _, readErr := e.store.ReadEventsAfter(ctx, sessionID, beforeSeq, 16)
	if readErr == nil && len(evs) > 0 {
		for _, ev := range evs {
			e.publishSessionAndShell(ctx, ev, nil)
		}
		return nil
	}
	e.publishSessionAndShell(ctx, finEv, nil)
	return nil
}

func (e *Engine) latestSessionEventSeq(ctx context.Context, sessionID string, startSeq int64) int64 {
	cur := startSeq
	for {
		evs, hasMore, err := e.store.ReadEventsAfter(ctx, sessionID, cur, 100)
		if err != nil || len(evs) == 0 {
			return cur
		}
		last := evs[len(evs)-1].Seq
		if last <= cur {
			return cur
		}
		cur = last
		if !hasMore {
			return cur
		}
	}
}
