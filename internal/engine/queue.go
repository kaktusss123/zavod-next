package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) UpdateQueuedMessage(ctx context.Context, sessionID, msgID, text string) (domain.QueuedMessage, error) {
	return e.updateQueuedMessage(ctx, sessionID, msgID, nil, text, nil)
}

func (e *Engine) UpdateQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64, text string) (domain.QueuedMessage, error) {
	if expectedVersion < 1 {
		return domain.QueuedMessage{}, fmt.Errorf("%w: expected version must be >= 1", domain.ErrBadRequest)
	}
	return e.updateQueuedMessage(ctx, sessionID, msgID, &expectedVersion, text, nil)
}

func (e *Engine) updateQueuedMessage(ctx context.Context, sessionID, msgID string, expectedVersion *int64, text string, intake *domain.IntakeIdentity) (domain.QueuedMessage, error) {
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
		_, resolvedSecrets, secretErr := e.resolveSecretFilesForUse(ctx, sessionID, secretFileIDsFromRefs(msg.SecretFiles))
		checkText := text
		if secretErr == nil {
			checkText = formatDriverInputText(text, resolvedSecrets)
		}
		if sess.PendingHandoffPath != "" {
			handoffBrief, briefErr := e.readPendingHandoffBrief(sess.WorkspaceDir, sess.PendingHandoffPath)
			if briefErr != nil {
				return domain.QueuedMessage{}, briefErr
			}
			checkText = combineHandoffBrief(handoffBrief, checkText)
		}
		if _, err := e.prepareInput(ctx, sess, domain.InputModeSend, checkText, msg.Attachments); err != nil {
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
	switch {
	case intake != nil:
		msg, ev, err = e.intakeCommands.UpdateQueuedMessageCommand(ctx, sessionID, msgID, *expectedVersion, text, intake)
	case expectedVersion != nil:
		msg, ev, err = e.store.UpdateQueuedMessageVersion(ctx, sessionID, msgID, *expectedVersion, text)
	default:
		msg, ev, err = e.store.UpdateQueuedMessage(ctx, sessionID, msgID, text)
	}
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.QueuedMessage{}, err
	}
	e.publishSessionAndShell(ev)
	e.commitPublishMu.Unlock()

	if previous.State == domain.QueuedMessageStateOversized && msg.State == domain.QueuedMessageStateQueued {
		e.triggerQueueDispatch(sessionID)
	}
	return msg, nil
}

func (e *Engine) DeleteQueuedMessage(ctx context.Context, sessionID, msgID string) error {
	return e.deleteQueuedMessage(ctx, sessionID, msgID, nil, nil)
}

func (e *Engine) DeleteQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64) error {
	if expectedVersion < 1 {
		return fmt.Errorf("%w: expected version must be >= 1", domain.ErrBadRequest)
	}
	return e.deleteQueuedMessage(ctx, sessionID, msgID, &expectedVersion, nil)
}

func (e *Engine) deleteQueuedMessage(ctx context.Context, sessionID, msgID string, expectedVersion *int64, intake *domain.IntakeIdentity) error {
	if sessionID == "" || msgID == "" {
		return fmt.Errorf("%w: sessionId and msgId are required", domain.ErrBadRequest)
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	var (
		ev  domain.StreamEvent
		err error
	)
	switch {
	case intake != nil:
		ev, err = e.intakeCommands.DeleteQueuedMessageCommand(ctx, sessionID, msgID, *expectedVersion, intake)
	case expectedVersion != nil:
		ev, err = e.store.DeleteQueuedMessageVersion(ctx, sessionID, msgID, *expectedVersion)
	default:
		ev, err = e.store.DeleteQueuedMessage(ctx, sessionID, msgID)
	}
	if err != nil {
		return err
	}
	e.publishSessionAndShell(ev)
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

	e.publishSessionAndShell(ev)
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
	e.startQueueDispatch(sessionID, false)
}

func (e *Engine) startQueueDispatch(sessionID string, recovering bool) {
	if e.isAdmissionClosed() {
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
		e.runQueueDispatch(rt, recovering)
	}()
}

func (e *Engine) runQueueDispatch(rt *sessionRuntime, recovering bool) {
	for {
		e.dispatchOneQueued(rt, recovering)
		recovering = false

		rt.mu.Lock()
		if !rt.queuePending || rt.deleted || rt.stopping || rt.restarting || rt.unconfirmedExit || rt.queuePaused || rt.turnActive || driverNeedsRestart(rt.driverSession) || e.isAdmissionClosed() {
			rt.queuePending = false
			rt.dispatching = false
			rt.mu.Unlock()
			return
		}
		rt.queuePending = false
		rt.mu.Unlock()
	}
}

func (e *Engine) dispatchOneQueued(rt *sessionRuntime, recovering bool) {
	ctx := e.baseCtx
	if e.isAdmissionClosed() {
		return
	}

	sess, err := e.store.GetSession(ctx, rt.sessionID)
	if err != nil || sess.DeletedAt != nil {
		return
	}

	lease, stopGen, turnID := e.claimQueuedForDispatch(ctx, rt, sess, recovering)
	if lease == nil {
		return
	}

	releaseTurn := true
	defer func() {
		if releaseTurn {
			rt.releaseTurn(turnID)
		}
	}()

	if freshSess, gErr := e.store.GetSession(ctx, rt.sessionID); gErr == nil {
		sess = freshSess
	}

	secretIDs := secretFileIDsFromRefs(lease.Message.SecretFiles)
	_, resolvedSecrets, err := e.resolveSecretFilesForUse(ctx, rt.sessionID, secretIDs)
	if err != nil {
		finCtx, cancelFin := newFinalizationContext()
		defer cancelFin()
		e.markUnsentTurnErrorIfCurrent(finCtx, rt, stopGen, turnID)
		e.finishAndPublishQueuedDelivery(finCtx, rt, lease.AttemptID, domain.DeliveryStateNotSent, domain.DeliveryErrorSecretFileUnavailable)
		return
	}

	handoffPath := sess.PendingHandoffPath
	handoffBrief, err := e.readPendingHandoffBrief(sess.WorkspaceDir, handoffPath)
	if err != nil {
		finCtx, cancelFin := newFinalizationContext()
		defer cancelFin()
		e.cfg.Logger.Warn("read pending handoff brief for queued input", "sessionId", rt.sessionID, "messageId", lease.Message.ID, "err", err)
		e.markUnsentTurnErrorIfCurrent(finCtx, rt, stopGen, turnID)
		e.finishAndPublishQueuedDelivery(finCtx, rt, lease.AttemptID, domain.DeliveryStateNotSent, "input_preparation_failed")
		return
	}

	baseDriverText := formatDriverInputText(lease.Message.Text, resolvedSecrets)
	resolvedAttachments, err := e.prepareInput(ctx, sess, domain.InputModeSend, combineHandoffBrief(handoffBrief, baseDriverText), lease.Message.Attachments)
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
		e.markUnsentTurnErrorIfCurrent(finCtx, rt, stopGen, turnID)
		e.finishAndPublishQueuedDelivery(finCtx, rt, lease.AttemptID, domain.DeliveryStateNotSent, code)
		return
	}

	ds, launchID, err := e.ensureDriverSessionWithHandoffFallback(
		ctx, rt, &sess, stopGen, lease.AttemptID, turnID,
		&handoffPath, &handoffBrief, baseDriverText, lease.Message.Attachments,
	)
	if err != nil {
		finCtx, cancelFin := newFinalizationContext()
		code := "launch_failed"
		if errors.Is(err, domain.ErrPayloadTooLarge) {
			code = domain.DeliveryErrorPayloadTooLarge
		}
		if !errors.Is(err, domain.ErrLaunchSuperseded) && !errors.Is(err, domain.ErrNotFound) {
			e.markUnsentTurnErrorIfCurrent(finCtx, rt, stopGen, turnID)
		}
		e.finishAndPublishQueuedDelivery(finCtx, rt, lease.AttemptID, domain.DeliveryStateNotSent, code)
		cancelFin()
		return
	}

	runCtx, cancelRun := newFinalizationContext()
	e.markSessionRunningIfCurrent(runCtx, rt, launchID, stopGen, turnID)
	cancelRun()

	if err := e.hitFailpoint(ctx, FailpointBeforeDriverSend, rt.sessionID); err != nil {
		return
	}

	// Re-verify secret files right before write authorization in case expiry or deletion
	// occurred while launching the driver process.
	_, resolvedSecrets, err = e.resolveSecretFilesForUse(ctx, rt.sessionID, secretIDs)
	if err != nil {
		finCtx, cancelFin := newFinalizationContext()
		e.handleUnsentTurn(finCtx, rt, launchID, stopGen, turnID, true)
		e.finishAndPublishQueuedDelivery(finCtx, rt, lease.AttemptID, domain.DeliveryStateNotSent, domain.DeliveryErrorSecretFileUnavailable)
		cancelFin()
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

	if err := e.markIntakeWritePossible(ctx, lease.Intake); err != nil {
		finCtx, cancelFin := newFinalizationContext()
		e.finishAndPublishQueuedDelivery(finCtx, rt, lease.AttemptID, domain.DeliveryStateNotSent, "write_not_authorized")
		e.handleUnsentTurn(finCtx, rt, launchID, stopGen, turnID, !errors.Is(err, domain.ErrLaunchSuperseded))
		cancelFin()
		return
	}

	if freshSess, gErr := e.store.GetSession(ctx, rt.sessionID); gErr == nil {
		sess = freshSess
	}

	releaseTurn = false
	outcome := ds.SendInput(ctx, domain.TurnInput{
		TurnID:      turnID,
		Text:        combineHandoffBrief(handoffBrief, formatDriverInputText(lease.Message.Text, resolvedSecrets)),
		Attachments: resolvedAttachments,
		Settings: &domain.TurnSettings{
			ModelID:       sess.ModelID,
			ThinkingLevel: sess.ThinkingLevel,
			ServiceTier:   sess.ServiceTier,
		},
	}, guard)

	state := normalizeDeliveryState(outcome.State)
	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()
	if state == domain.DeliveryStateNotSent {
		defer e.handleUnsentTurn(finCtx, rt, launchID, stopGen, turnID, isUnsentDeliveryError(outcome))
	}

	if err := e.hitFailpoint(ctx, FailpointAfterDriverSend, rt.sessionID); err != nil {
		return
	}

	if handoffPath != "" && (state == domain.DeliveryStateDelivered || state == domain.DeliveryStateUncertain) {
		e.commitPublishMu.Lock()
		e.clearPendingHandoff(finCtx, rt.sessionID, handoffPath)
		e.commitPublishMu.Unlock()
	}

	e.finishAndPublishQueuedDelivery(finCtx, rt, lease.AttemptID, state, outcome.ErrorCode)
}

// claimQueuedForDispatch serializes queue claim checks, SQLite claim, turn
// reservation, and event publication under commitPublishMu so neither
// PatchSession nor direct sends can interleave mid-claim.
func (e *Engine) claimQueuedForDispatch(
	ctx context.Context,
	rt *sessionRuntime,
	sess domain.Session,
	recovering bool,
) (*domain.QueuedDispatchLease, uint64, string) {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	rt.mu.Lock()
	rt.syncFromStoreLocked(sess)
	if rt.deleted || rt.stopping || rt.restarting || rt.unconfirmedExit || rt.queuePaused || rt.turnActive ||
		driverNeedsRestart(rt.driverSession) ||
		rt.status == domain.SessionStatusRunning ||
		rt.status == domain.SessionStatusStopping ||
		rt.status == domain.SessionStatusWaitingInput ||
		e.isAdmissionClosed() {
		rt.mu.Unlock()
		return nil, 0, ""
	}
	stopGen := rt.stopGen
	rt.mu.Unlock()

	var lease *domain.QueuedDispatchLease
	var err error
	if recovering && e.intakeRecovery != nil {
		lease, err = e.intakeRecovery.GetUnwrittenQueuedLease(ctx, rt.sessionID)
	}
	if lease == nil && err == nil {
		lease, err = e.store.ClaimNextQueuedForDispatch(ctx, rt.sessionID)
	}
	if err != nil || lease == nil {
		return nil, 0, ""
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

	e.publishQueuedLeaseEvents(lease)
	return lease, stopGen, turnID
}

func (e *Engine) publishQueuedLeaseEvents(lease *domain.QueuedDispatchLease) {
	if lease.MessageEvent != nil {
		if lease.MessageEvent.Seq < lease.Event.Seq {
			e.publishSessionAndShell(*lease.MessageEvent, lease.Event)
		} else {
			e.publishSessionAndShell(lease.Event, *lease.MessageEvent)
		}
	} else if lease.Event.Seq > 0 {
		e.publishSessionAndShell(lease.Event)
	}
}

func (e *Engine) finishAndPublishQueuedDelivery(
	ctx context.Context,
	rt *sessionRuntime,
	attemptID string,
	state domain.DeliveryState,
	errCode string,
) {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	finEvents, err := e.store.FinishDelivery(ctx, attemptID, state, errCode)
	if err != nil {
		return
	}
	if state == domain.DeliveryStateNotSent &&
		(errCode == domain.DeliveryErrorAttachmentVerificationFailed ||
			errCode == domain.DeliveryErrorSecretFileUnavailable ||
			errCode == domain.DeliveryErrorPayloadTooLarge) {
		// The rejected item is no longer eligible, so the worker can claim the next one.
		rt.mu.Lock()
		rt.queuePending = true
		rt.mu.Unlock()
	}
	e.publishSessionAndShell(finEvents...)
}
