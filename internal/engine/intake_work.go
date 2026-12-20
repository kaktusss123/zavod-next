package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// Start accepted work while the publication lock still orders it with engine
// shutdown. The peer connection and the HTTP request no longer own its lifetime.
func (e *Engine) startIntakeWorkLocked(run func(context.Context)) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		run(e.baseCtx)
	}()
}

func (e *Engine) markIntakeWritePossible(ctx context.Context, identity *domain.IntakeIdentity) error {
	if identity == nil {
		return nil
	}
	marked, err := e.intakeRecovery.MarkIntakeWritePossible(ctx, identity.Address)
	if err != nil {
		return err
	}
	if !marked {
		return domain.ErrLaunchSuperseded
	}
	return nil
}

func (e *Engine) finishUnsentIntake(attemptID, reason string) domain.DeliveryState {
	ctx, cancel := newFinalizationContext()
	defer cancel()
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	events, err := e.store.FinishDelivery(ctx, attemptID, domain.DeliveryStateNotSent, reason)
	if err == nil {
		e.publishEventsBySession(events...)
		return domain.DeliveryStateNotSent
	}
	if !errors.Is(err, domain.ErrNotFound) {
		e.cfg.Logger.Warn("finish intake without a write", "attemptId", attemptID, "reason", reason, "err", err)
	}
	return ""
}

func (e *Engine) recoverIntakeWork(ctx context.Context) error {
	if !e.supportsIntake() {
		return nil
	}
	if err := e.intakeRecovery.PauseRestoredIntakeQueues(ctx); err != nil {
		return err
	}
	pending, err := e.intakeRecovery.PendingIntakeWork(ctx)
	if err != nil {
		return err
	}
	if uploads, ok := e.workspace.(domain.IntakeUploadWorkspace); ok {
		if err := uploads.PruneIntakeUploadStages(ctx, pending); err != nil {
			e.cfg.Logger.Warn("prune unused upload stages", "err", err)
		}
	}
	for _, p := range pending {
		switch p.Operation {
		case domain.IntakeInput:
			if p.ResultID == "" {
				e.recoverIntakeInput(ctx, p)
			} else if err := e.reconcileClaimedQueue(ctx, p); err != nil {
				return err
			}
		case domain.IntakeUpload:
			if err := e.recoverIntakeUpload(ctx, p); err != nil {
				return err
			}
		case domain.IntakeRestart:
			if err := e.recoverIntakeRestart(ctx, p); err != nil {
				return err
			}
		}
	}
	queues, err := e.intakeRecovery.ListRunnableIntakeQueues(ctx)
	if err != nil {
		return err
	}
	for _, sessionID := range queues {
		e.startQueueDispatch(sessionID, true)
	}
	return nil
}

func (e *Engine) recoverIntakeInput(ctx context.Context, p domain.PendingIntake) {
	meta, err := e.nodeMeta(ctx)
	if err != nil || meta.NodeID != p.Address.NodeID || meta.NodeEpoch != p.Address.NodeEpoch || !p.TargetCurrent || p.WritePossible {
		e.finishUnsentIntake(p.AttemptID, "target_superseded")
		return
	}
	input, err := e.intakeRecovery.GetAcceptedInput(ctx, p.SessionID, p.AttemptID)
	if err != nil || input.TurnID == "" {
		e.finishUnsentIntake(p.AttemptID, "input_unavailable")
		return
	}
	sess, err := e.store.GetSession(ctx, p.SessionID)
	if err != nil {
		e.finishUnsentIntake(p.AttemptID, "target_unavailable")
		return
	}
	if input.Origin == domain.MessageOriginScheduleAnalysis {
		e.finishUnsentIntake(p.AttemptID, "analysis_interrupted")
		return
	}
	secretIDs := secretFileIDsFromRefs(input.SecretFiles)
	_, resolvedSecrets, err := e.resolveSecretFilesForUse(ctx, p.SessionID, secretIDs)
	if err != nil {
		e.finishUnsentIntake(p.AttemptID, domain.DeliveryErrorSecretFileUnavailable)
		return
	}
	baseDriverText := formatDriverInputText(input.Text, resolvedSecrets)
	handoffPath := sess.PendingHandoffPath
	handoffBrief, err := e.readPendingHandoffBrief(sess.WorkspaceDir, handoffPath)
	if err != nil {
		e.finishUnsentIntake(p.AttemptID, "input_no_longer_available")
		return
	}
	driverText := combineHandoffBrief(handoffBrief, baseDriverText)
	attachments, err := e.prepareInput(ctx, sess, domain.InputModeSend, driverText, input.Attachments)
	if err != nil {
		code := "input_no_longer_available"
		if errors.Is(err, domain.ErrPayloadTooLarge) {
			code = domain.DeliveryErrorPayloadTooLarge
		}
		e.finishUnsentIntake(p.AttemptID, code)
		return
	}
	rt, target := e.snapshotDirectInputTarget(p.SessionID)
	paused := false
	_, reserved, err := e.tryReserveDirectSendTurn(sess, &rt, target.stopGen, input.TurnID, &paused)
	if err != nil || !reserved {
		e.finishUnsentIntake(p.AttemptID, "target_superseded")
		return
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	rt.mu.Lock()
	rt.recordedTurnID = input.TurnID
	rt.mu.Unlock()
	e.startIntakeWorkLocked(func(workCtx context.Context) {
		_, err := e.runDirectSend(workCtx, directSendWork{
			cmd: domain.SubmitInputCmd{
				Intake:        &domain.IntakeIdentity{Address: p.Address, Operation: p.Operation},
				SessionID:     p.SessionID,
				CommandID:     p.Address.CommandID,
				Mode:          domain.InputModeSend,
				Text:          input.Text,
				Attachments:   attachments,
				SecretFileIDs: secretIDs,
			},
			session: sess, rt: rt, stopGen: target.stopGen, turnID: input.TurnID,
			paused: paused, attemptID: p.AttemptID,
			handoffPath: handoffPath, handoffBrief: handoffBrief,
		})
		if err != nil && !errors.Is(err, domain.ErrLaunchSuperseded) {
			e.cfg.Logger.Warn("continue accepted input", "commandId", p.Address.CommandID, "err", err)
		}
	})
}

func (e *Engine) recoverIntakeRestart(ctx context.Context, p domain.PendingIntake) error {
	if p.WritePossible {
		return e.intakeRecovery.CompleteStandaloneIntake(ctx, p.Address, domain.IntakeUncertain, "restart_may_have_started")
	}
	meta, err := e.nodeMeta(ctx)
	if err != nil {
		return err
	}
	if !p.TargetCurrent || meta.NodeID != p.Address.NodeID || meta.NodeEpoch != p.Address.NodeEpoch {
		return e.intakeRecovery.CompleteStandaloneIntake(ctx, p.Address, domain.IntakeFailed, "target_superseded")
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	rt := e.getOrCreateRuntime(p.SessionID)
	rt.mu.Lock()
	rt.restarting = true
	stopGen := rt.stopGen
	rt.mu.Unlock()
	e.scheduleIntakeRestartLocked(p.SessionID, rt, stopGen, false, &domain.IntakeIdentity{Address: p.Address, Operation: p.Operation})
	return nil
}

func (e *Engine) recoverIntakeOnStart(ctx context.Context) error {
	if err := e.recoverIntakeWork(ctx); err != nil {
		return fmt.Errorf("recover accepted commands: %w", err)
	}
	return nil
}

func (e *Engine) reconcileClaimedQueue(ctx context.Context, command domain.PendingIntake) error {
	meta, err := e.nodeMeta(ctx)
	if err != nil {
		return err
	}
	session, err := e.store.GetSession(ctx, command.SessionID)
	if err != nil {
		return err
	}
	if command.TargetCurrent && !session.QueuePaused &&
		meta.NodeID == command.Address.NodeID && meta.NodeEpoch == command.Address.NodeEpoch {
		return nil
	}
	_, err = e.store.FinishDelivery(ctx, command.AttemptID, domain.DeliveryStateNotSent, "target_superseded")
	return err
}
