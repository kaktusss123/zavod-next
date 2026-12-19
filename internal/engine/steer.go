package engine

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type steerDeliveryParams struct {
	intake        *domain.IntakeIdentity
	commandID     string
	bodyHash      string
	sessionID     string
	text          string
	attachments   []domain.AttachmentRef
	secretRefs    []domain.SecretFileRef
	secretFileIDs []string
	queuedMessage *domain.SteerQueuedMessageRef
	rt            *sessionRuntime
	target        directInputTarget
	finishIntake  func()
	subagentWake  bool
}

// SteerSession delivers a turn-guarded steer directly or by atomically promoting
// an exact pending queued message version into the active turn.
func (e *Engine) SteerSession(ctx context.Context, cmd domain.SteerSessionCmd) (domain.SubmitInputResult, error) {
	if err := cmd.Validate(); err != nil {
		return domain.SubmitInputResult{}, err
	}

	// Bind fresh steer to the runtime observed at intake. Receipt replay below
	// remains valid even when Stop or turn completion has since superseded it.
	rt, target := e.snapshotDirectInputTarget(cmd.SessionID)

	bodyHash, err := cmd.RequestBodyHash()
	if err != nil {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: invalid steer request: %w", domain.ErrBadRequest, err)
	}

	finishIntake, err := e.claimInputIntake(ctx, inputIntakeKey{sessionID: cmd.SessionID, commandID: cmd.CommandID})
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	defer finishIntake()

	replay, err := e.store.LookupInputReplay(ctx, domain.SubmitInputCmd{
		CommandID: cmd.CommandID,
		SessionID: cmd.SessionID,
		Mode:      domain.InputModeSteer,
	}, bodyHash)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	if replay != nil {
		return *replay, nil
	}

	sess, err := e.store.GetSession(ctx, cmd.SessionID)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	if sess.Analysis != nil {
		return domain.SubmitInputResult{}, domain.ErrForbidden
	}
	if err := e.checkDriverSupportsSteer(ctx, sess.Harness); err != nil {
		return domain.SubmitInputResult{}, err
	}
	if err := validateSteerTarget(target, cmd.ExpectedTurnID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	text, rawAttachments, secretIDs := cmd.TextValue(), cmd.Attachments, cmd.SecretFileIDs
	if cmd.QueuedMessage != nil {
		queued, err := e.loadPromotableQueuedMessage(ctx, cmd.SessionID, *cmd.QueuedMessage)
		if err != nil {
			return domain.SubmitInputResult{}, err
		}
		text, rawAttachments = queued.Text, queued.Attachments
		secretIDs = secretFileIDsFromRefs(queued.SecretFiles)
	}
	secretRefs, resolvedSecrets, err := e.resolveSecretFilesForUse(ctx, sess.ID, secretIDs)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	attachments, err := e.prepareInput(ctx, sess, domain.InputModeSteer, formatDriverInputText(text, resolvedSecrets), rawAttachments)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}

	return e.executeSteerDelivery(ctx, steerDeliveryParams{
		intake:        cmd.Intake,
		commandID:     cmd.CommandID,
		bodyHash:      bodyHash,
		sessionID:     cmd.SessionID,
		text:          text,
		attachments:   attachments,
		secretRefs:    secretRefs,
		secretFileIDs: secretIDs,
		queuedMessage: cmd.QueuedMessage,
		rt:            rt,
		target:        target,
		finishIntake:  finishIntake,
	})
}

func (e *Engine) loadPromotableQueuedMessage(
	ctx context.Context,
	sessionID string,
	ref domain.SteerQueuedMessageRef,
) (domain.QueuedMessage, error) {
	queued, err := e.store.GetQueuedMessage(ctx, sessionID, ref.ID)
	if err != nil {
		return domain.QueuedMessage{}, err
	}
	if queued.State != domain.QueuedMessageStateQueued && queued.State != domain.QueuedMessageStatePaused {
		return domain.QueuedMessage{}, fmt.Errorf("queued message %q in state %q cannot be promoted: %w", queued.ID, queued.State, domain.ErrConflict)
	}
	if queued.Version != ref.Version {
		return domain.QueuedMessage{}, fmt.Errorf("queued message %q version %d does not match expected %d: %w", queued.ID, queued.Version, ref.Version, domain.ErrConflict)
	}
	if !domain.HasInputContent(queued.Text, queued.Attachments) && len(queued.SecretFiles) == 0 {
		return domain.QueuedMessage{}, fmt.Errorf("%w: queued message %q has no text, attachments, or secret files to steer", domain.ErrBadRequest, queued.ID)
	}
	return queued, nil
}

func (e *Engine) checkDriverSupportsSteer(ctx context.Context, harness string) error {
	drv, ok := e.drivers[harness]
	if !ok {
		return fmt.Errorf("%w: unknown harness %q", domain.ErrUnsupportedCapability, harness)
	}
	caps, err := drv.Capabilities(ctx)
	if err != nil {
		return err
	}
	if !caps.SupportsSteer {
		return fmt.Errorf("%w: harness %q does not support steer", domain.ErrUnsupportedCapability, harness)
	}
	return nil
}

func validateSteerTarget(target directInputTarget, expectedTurnID string) error {
	if target.driver == nil || target.launchID == 0 || !target.turnActive || target.turnID == "" {
		return fmt.Errorf("%w: no active session process to steer", domain.ErrConflict)
	}
	if expectedTurnID != "" && target.turnID != expectedTurnID {
		return fmt.Errorf("%w: active turn %q does not match expected turn %q", domain.ErrConflict, target.turnID, expectedTurnID)
	}
	if driverNeedsRestart(target.driver) {
		return errProcessRestartRequired()
	}
	return nil
}

func (e *Engine) checkCurrentSteerTurn(rt *sessionRuntime, launchID int64, stopGen uint64, turnID string) error {
	if rt == nil {
		return domain.ErrLaunchSuperseded
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if e.isAdmissionClosed() || rt.deleted || rt.stopping || rt.activeLaunchID != launchID || rt.stopGen != stopGen {
		return domain.ErrLaunchSuperseded
	}
	if !rt.turnActive || rt.turnID != turnID {
		return fmt.Errorf("%w: active turn no longer matches %q", domain.ErrConflict, turnID)
	}
	if driverNeedsRestart(rt.driverSession) {
		return errProcessRestartRequired()
	}
	return nil
}

func (e *Engine) executeSteerDelivery(ctx context.Context, p steerDeliveryParams) (domain.SubmitInputResult, error) {
	launchID, stopGen, turnID := p.target.launchID, p.target.stopGen, p.target.turnID

	e.commitPublishMu.Lock()
	if err := e.checkCurrentSteerTurn(p.rt, launchID, stopGen, turnID); err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, err
	}
	lease, err := e.store.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		Intake:        p.intake,
		CommandID:     p.commandID,
		BodyHash:      p.bodyHash,
		SessionID:     p.sessionID,
		StreamID:      rootStreamID(p.sessionID),
		TurnID:        turnID,
		AttemptID:     newID(),
		Mode:          domain.InputModeSteer,
		Text:          p.text,
		Attachments:   stripAttachmentData(p.attachments),
		SecretFiles:   p.secretRefs,
		QueuedMessage: p.queuedMessage,
	})
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, err
	}
	if lease.Replayed {
		e.commitPublishMu.Unlock()
		return decodeDirectInputReplay(p.commandID, domain.InputModeSteer, lease), nil
	}
	e.publishDirectInputLeaseEvents(lease)
	if p.intake != nil {
		e.startIntakeWorkLocked(func(workCtx context.Context) {
			_, _ = e.runSteerDelivery(workCtx, p, lease.Attempt.AttemptID)
		})
	}
	e.commitPublishMu.Unlock()
	p.finishIntake()
	if p.intake != nil {
		return domain.SubmitInputResult{
			CommandID: p.commandID, Mode: domain.InputModeSteer, Accepted: true,
			DeliveryAttemptID: lease.Attempt.AttemptID, DeliveryState: domain.DeliveryStateDispatching,
		}, nil
	}
	return e.runSteerDelivery(ctx, p, lease.Attempt.AttemptID)
}

func (e *Engine) runSteerDelivery(ctx context.Context, p steerDeliveryParams, attemptID string) (domain.SubmitInputResult, error) {
	ds, launchID, stopGen, turnID := p.target.driver, p.target.launchID, p.target.stopGen, p.target.turnID
	if err := e.hitFailpoint(ctx, FailpointBeforeDriverSend, p.sessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	_, resolvedSecrets, err := e.resolveSecretFilesForUse(ctx, p.sessionID, p.secretFileIDs)
	if err != nil {
		e.finishUnsentIntake(attemptID, domain.DeliveryErrorSecretFileUnavailable)
		return domain.SubmitInputResult{}, err
	}

	if err := e.markIntakeWritePossible(ctx, p.intake); err != nil {
		e.finishUnsentIntake(attemptID, "write_not_authorized")
		return domain.SubmitInputResult{}, err
	}

	guard := e.deliveryGuard(p.rt, launchID, attemptID, func() error {
		if !p.rt.isCurrentTurnLocked(launchID, stopGen, turnID) {
			return domain.ErrLaunchSuperseded
		}
		if p.subagentWake && (p.rt.queuePaused || p.rt.status != domain.SessionStatusRunning) {
			return domain.ErrLaunchSuperseded
		}
		if driverNeedsRestart(p.rt.driverSession) {
			return errProcessRestartRequired()
		}
		return nil
	})

	outcome := ds.Steer(ctx, domain.TurnInput{
		TurnID:      turnID,
		Text:        formatDriverInputText(p.text, resolvedSecrets),
		Attachments: p.attachments,
	}, guard)

	if err := e.hitFailpoint(ctx, FailpointAfterDriverSend, p.sessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	state := normalizeDeliveryState(outcome.State)
	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()

	e.commitPublishMu.Lock()
	finEvents, err := e.store.FinishDelivery(finCtx, attemptID, state, outcome.ErrorCode)
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, err
	}
	seq := e.publishSessionAndShell(finEvents...)
	e.commitPublishMu.Unlock()

	return domain.SubmitInputResult{
		CommandID:         p.commandID,
		Mode:              domain.InputModeSteer,
		Accepted:          true,
		Replayed:          false,
		DeliveryAttemptID: attemptID,
		DeliveryState:     state,
		Seq:               seq,
	}, nil
}

func (e *Engine) publishDirectInputLeaseEvents(lease domain.DirectInputLease) {
	var events []domain.StreamEvent
	if lease.QueueEvent != nil {
		events = append(events, *lease.QueueEvent)
	}
	if lease.Event != nil {
		events = append(events, *lease.Event)
	}
	e.publishSessionAndShell(events...)
}
