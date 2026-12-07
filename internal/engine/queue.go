package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) UpdateQueuedMessage(ctx context.Context, sessionID, msgID, text string) (domain.QueuedMessage, error) {
	return e.updateQueuedMessage(ctx, sessionID, msgID, nil, text)
}

func (e *Engine) UpdateQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64, text string) (domain.QueuedMessage, error) {
	if expectedVersion < 1 {
		return domain.QueuedMessage{}, fmt.Errorf("%w: expected version must be >= 1", domain.ErrBadRequest)
	}
	return e.updateQueuedMessage(ctx, sessionID, msgID, &expectedVersion, text)
}

func (e *Engine) updateQueuedMessage(ctx context.Context, sessionID, msgID string, expectedVersion *int64, text string) (domain.QueuedMessage, error) {
	if sessionID == "" || msgID == "" {
		return domain.QueuedMessage{}, fmt.Errorf("%w: sessionId and msgId are required", domain.ErrBadRequest)
	}
	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return domain.QueuedMessage{}, err
	}
	if _, ok := e.drivers[sess.Harness].(inputSizer); ok {
		msg, err := e.store.GetQueuedMessage(ctx, sessionID, msgID)
		if err != nil {
			return domain.QueuedMessage{}, err
		}
		if _, err := e.prepareInput(ctx, sess, domain.InputModeSend, text, msg.Attachments); err != nil {
			return domain.QueuedMessage{}, err
		}
	}
	e.commitPublishMu.Lock()

	previous, err := e.store.GetQueuedMessage(ctx, sessionID, msgID)
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.QueuedMessage{}, err
	}
	var (
		msg domain.QueuedMessage
		ev  domain.StreamEvent
	)
	if expectedVersion != nil {
		msg, ev, err = e.store.UpdateQueuedMessageVersion(ctx, sessionID, msgID, *expectedVersion, text)
	} else {
		msg, ev, err = e.store.UpdateQueuedMessage(ctx, sessionID, msgID, text)
	}
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.QueuedMessage{}, err
	}
	e.publishSessionAndShell(ctx, ev, nil)
	e.commitPublishMu.Unlock()

	if previous.State == domain.QueuedMessageStateOversized && msg.State == domain.QueuedMessageStateQueued {
		e.triggerQueueDispatch(sessionID)
	}
	return msg, nil
}

func (e *Engine) DeleteQueuedMessage(ctx context.Context, sessionID, msgID string) error {
	return e.deleteQueuedMessage(ctx, sessionID, msgID, nil)
}

func (e *Engine) DeleteQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64) error {
	if expectedVersion < 1 {
		return fmt.Errorf("%w: expected version must be >= 1", domain.ErrBadRequest)
	}
	return e.deleteQueuedMessage(ctx, sessionID, msgID, &expectedVersion)
}

func (e *Engine) deleteQueuedMessage(ctx context.Context, sessionID, msgID string, expectedVersion *int64) error {
	if sessionID == "" || msgID == "" {
		return fmt.Errorf("%w: sessionId and msgId are required", domain.ErrBadRequest)
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	var (
		ev  domain.StreamEvent
		err error
	)
	if expectedVersion != nil {
		ev, err = e.store.DeleteQueuedMessageVersion(ctx, sessionID, msgID, *expectedVersion)
	} else {
		ev, err = e.store.DeleteQueuedMessage(ctx, sessionID, msgID)
	}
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
	return e.resumeQueue(ctx, sessionID, nil)
}

func (e *Engine) ResumeQueueGuarded(ctx context.Context, cmd domain.ResumeQueueGuardedCmd) error {
	if err := cmd.Validate(); err != nil {
		return err
	}
	return e.resumeQueue(ctx, cmd.SessionID, &cmd)
}

func (e *Engine) resumeQueue(ctx context.Context, sessionID string, guarded *domain.ResumeQueueGuardedCmd) error {
	e.commitPublishMu.Lock()
	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		e.commitPublishMu.Unlock()
		return err
	}
	if e.sessionDriverNeedsRestart(sessionID) {
		e.commitPublishMu.Unlock()
		return errProcessRestartRequired()
	}
	var ev domain.StreamEvent
	if guarded != nil {
		ev, err = e.store.ResumeQueueGuarded(ctx, *guarded)
	} else {
		ev, err = e.store.SetQueuePaused(ctx, sessionID, false)
	}
	if err != nil {
		e.commitPublishMu.Unlock()
		return err
	}

	rt := e.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	rt.syncFromStoreLocked(sess)
	rt.queuePaused = false
	if rt.dispatching {
		// Resume may arrive after finalization while the dispatch worker still owns the claim.
		rt.queuePending = true
	}
	rt.mu.Unlock()

	e.publishSessionAndShell(ctx, ev, nil)
	e.commitPublishMu.Unlock()

	e.triggerQueueDispatch(sessionID)
	return nil
}

func (e *Engine) sessionDriverNeedsRestart(sessionID string) bool {
	e.sessionsMu.Lock()
	rt, ok := e.sessions[sessionID]
	e.sessionsMu.Unlock()
	if !ok {
		return false
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return driverNeedsRestart(rt.driverSession)
}

func (e *Engine) triggerQueueDispatch(sessionID string) {
	if e.isShuttingDown() {
		return
	}
	rt := e.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	if rt.deleted || rt.stopping || rt.restarting || rt.unconfirmedExit || rt.queuePaused || rt.turnActive || driverNeedsRestart(rt.driverSession) {
		rt.mu.Unlock()
		return
	}
	if rt.dispatching {
		// A claim can still be unwinding after Stop invalidates its generation.
		// Let that worker check the resumed queue once more after releasing the claim.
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
		if !rt.queuePending || rt.deleted || rt.stopping || rt.restarting || rt.unconfirmedExit || rt.queuePaused || rt.turnActive || driverNeedsRestart(rt.driverSession) || e.isShuttingDown() {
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

	lease, stopGen, turnID, lastPublishedSeq := e.claimQueuedForDispatch(ctx, rt, sess)
	if lease == nil {
		return
	}

	releaseTurn := true
	defer func() {
		if releaseTurn {
			rt.releaseTurn(turnID)
		}
	}()

	resolvedAttachments, err := e.prepareInput(ctx, sess, domain.InputModeSend, lease.Message.Text, lease.Message.Attachments)
	if err != nil {
		finCtx, cancelFin := newFinalizationContext()
		defer cancelFin()
		code := "input_preparation_failed"
		switch {
		case errors.Is(err, domain.ErrPayloadTooLarge):
			code = domain.DeliveryErrorPayloadTooLarge
		case errors.Is(err, domain.ErrForbidden) && len(lease.Message.Attachments) > 0:
			code = domain.DeliveryErrorAttachmentVerificationFailed
		default:
			e.cfg.Logger.Warn("prepare queued input", "sessionId", rt.sessionID, "messageId", lease.Message.ID, "err", err)
		}
		e.finishAndPublishQueuedDelivery(finCtx, rt, lease.AttemptID, domain.DeliveryStateNotSent, code, lastPublishedSeq)
		return
	}

	ds, launchID, err := e.ensureDriverSession(ctx, rt, sess, stopGen, lease.AttemptID)
	if err != nil {
		finCtx, cancelFin := newFinalizationContext()
		e.finishAndPublishQueuedDelivery(finCtx, rt, lease.AttemptID, domain.DeliveryStateNotSent, "launch_failed", lastPublishedSeq)
		cancelFin()
		return
	}

	runCtx, cancelRun := newFinalizationContext()
	e.markSessionRunningIfCurrent(runCtx, rt, launchID, stopGen, turnID)
	cancelRun()

	if err := e.hitFailpoint(ctx, FailpointBeforeDriverSend, rt.sessionID); err != nil {
		return
	}

	guard := e.deliveryGuard(rt, launchID, lease.AttemptID, func() error {
		if !rt.isCurrentTurnLocked(launchID, stopGen, turnID) {
			return domain.ErrLaunchSuperseded
		}
		if driverNeedsRestart(rt.driverSession) {
			return errProcessRestartRequired()
		}
		if rt.queuePaused {
			return domain.ErrQueuePaused
		}
		return nil
	})

	releaseTurn = false
	outcome := ds.SendInput(ctx, domain.TurnInput{
		TurnID:      turnID,
		Text:        lease.Message.Text,
		Attachments: resolvedAttachments,
	}, guard)

	state := normalizeDeliveryState(outcome.State)
	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()
	if state == domain.DeliveryStateNotSent {
		defer e.handleUnsentTurn(finCtx, rt, launchID, stopGen, turnID)
	}

	if err := e.hitFailpoint(ctx, FailpointAfterDriverSend, rt.sessionID); err != nil {
		return
	}

	e.finishAndPublishQueuedDelivery(finCtx, rt, lease.AttemptID, state, outcome.ErrorCode, lastPublishedSeq)
}

// claimQueuedForDispatch serializes queue claim checks, SQLite claim, turn
// reservation, and event publication under commitPublishMu so neither
// PatchSession nor direct sends can interleave mid-claim.
func (e *Engine) claimQueuedForDispatch(
	ctx context.Context,
	rt *sessionRuntime,
	sess domain.Session,
) (*domain.QueuedDispatchLease, uint64, string, int64) {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	rt.mu.Lock()
	rt.syncFromStoreLocked(sess)
	if rt.deleted || rt.stopping || rt.restarting || rt.unconfirmedExit || rt.queuePaused || rt.turnActive ||
		driverNeedsRestart(rt.driverSession) ||
		rt.status == domain.SessionStatusRunning ||
		rt.status == domain.SessionStatusStopping ||
		rt.status == domain.SessionStatusWaitingInput ||
		e.isShuttingDown() {
		rt.mu.Unlock()
		return nil, 0, "", 0
	}
	stopGen := rt.stopGen
	rt.mu.Unlock()

	lease, err := e.store.ClaimNextQueuedForDispatch(ctx, rt.sessionID)
	if err != nil || lease == nil {
		return nil, 0, "", 0
	}

	turnID := lease.TurnID
	if turnID == "" {
		turnID = lease.AttemptID
	}
	if turnID == "" {
		turnID = newID()
	}

	rt.mu.Lock()
	rt.turnActive = true
	rt.turnID = turnID
	rt.recordedTurnID = turnID
	rt.mu.Unlock()

	pubCtx, cancelPub := newFinalizationContext()
	defer cancelPub()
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
	return lease, stopGen, turnID, lastPublishedSeq
}

func (e *Engine) finishAndPublishQueuedDelivery(
	ctx context.Context,
	rt *sessionRuntime,
	attemptID string,
	state domain.DeliveryState,
	errCode string,
	lastPublishedSeq int64,
) {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	beforeSeq := e.latestSessionEventSeq(ctx, rt.sessionID, lastPublishedSeq)
	finEv, err := e.store.FinishDelivery(ctx, attemptID, state, errCode)
	if err != nil {
		return
	}
	if state == domain.DeliveryStateNotSent &&
		(errCode == domain.DeliveryErrorAttachmentVerificationFailed || errCode == domain.DeliveryErrorPayloadTooLarge) {
		// The rejected item is no longer eligible, so the worker can claim the next one.
		rt.mu.Lock()
		rt.queuePending = true
		rt.mu.Unlock()
	}
	evs, _, readErr := e.store.ReadEventsAfter(ctx, rt.sessionID, beforeSeq, 16)
	if readErr == nil && len(evs) > 0 {
		for _, ev := range evs {
			e.publishSessionAndShell(ctx, ev, nil)
		}
		return
	}
	e.publishSessionAndShell(ctx, finEv, nil)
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
