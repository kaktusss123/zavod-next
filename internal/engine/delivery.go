package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) SubmitInput(ctx context.Context, cmd domain.SubmitInputCmd) (domain.SubmitInputResult, error) {
	if cmd.SessionID == "" {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if cmd.CommandID == "" {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: commandId is required", domain.ErrBadRequest)
	}

	sess, err := e.store.GetSession(ctx, cmd.SessionID)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	verified, err := e.verifyAttachments(ctx, sess.WorkspaceDir, cmd.Attachments)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	if len(cmd.Attachments) > 0 {
		cmd.Attachments = verified
	}

	bodyHash := cmd.BodyHash
	if bodyHash == "" {
		bodyHash = computeBodyHash(struct {
			Mode        domain.InputMode
			Text        string
			Attachments []domain.AttachmentRef
		}{
			Mode:        cmd.Mode,
			Text:        cmd.Text,
			Attachments: cmd.Attachments,
		})
	}

	if err := e.validateInputSize(ctx, sess, cmd.Mode, cmd.Text, verified); err != nil {
		if errors.Is(err, domain.ErrPayloadTooLarge) {
			res, found, lookupErr := e.lookupOversizedInputReplay(ctx, cmd, bodyHash)
			if lookupErr != nil || found {
				return res, lookupErr
			}
		}
		return domain.SubmitInputResult{}, err
	}

	switch cmd.Mode {
	case domain.InputModeQueue:
		return e.submitQueuedInput(ctx, cmd, bodyHash)
	case domain.InputModeSend:
		return e.submitDirectSend(ctx, cmd, bodyHash)
	case domain.InputModeSteer:
		return e.submitSteerInput(ctx, cmd, bodyHash)
	default:
		return domain.SubmitInputResult{}, fmt.Errorf("%w: unsupported input mode %q", domain.ErrBadRequest, cmd.Mode)
	}
}

// A command accepted before the current frame limit still has a durable receipt.
func (e *Engine) lookupOversizedInputReplay(ctx context.Context, cmd domain.SubmitInputCmd, bodyHash string) (domain.SubmitInputResult, bool, error) {
	switch cmd.Mode {
	case domain.InputModeSend, domain.InputModeSteer:
		return e.lookupDirectInputReplay(ctx, cmd, bodyHash)
	case domain.InputModeQueue:
		receipt, err := e.store.LookupReceipt(ctx, cmd.CommandID, "enqueue_message", cmd.SessionID, bodyHash)
		if receipt == nil || err != nil {
			return domain.SubmitInputResult{}, false, err
		}
		var msg domain.QueuedMessage
		if err := json.Unmarshal(receipt.ResultJSON, &msg); err != nil {
			return domain.SubmitInputResult{}, false, err
		}
		return domain.SubmitInputResult{
			CommandID: cmd.CommandID, Mode: cmd.Mode, Accepted: true, Replayed: true, QueuedMessage: &msg,
		}, true, nil
	default:
		return domain.SubmitInputResult{}, false, nil
	}
}

type inputValidator interface {
	ValidateInput(domain.TurnInput, domain.LaunchSpec, domain.InputMode) error
}

func (e *Engine) validateInputSize(ctx context.Context, sess domain.Session, mode domain.InputMode, text string, attachments []domain.AttachmentRef) error {
	validator, ok := e.drivers[sess.Harness].(inputValidator)
	if !ok {
		return nil
	}
	projects, err := e.store.ListProjects(ctx, sess.ID)
	if err != nil {
		return err
	}
	spec := domain.LaunchSpec{
		WorkspaceDir:   sess.WorkspaceDir,
		ModelID:        sess.ModelID,
		ThinkingLevel:  sess.ThinkingLevel,
		PermissionMode: sess.PermissionMode,
		Projects:       projects,
	}
	return validator.ValidateInput(domain.TurnInput{Text: text, Attachments: attachments}, spec, mode)
}

func (e *Engine) verifyAttachments(ctx context.Context, sessionDir string, attachments []domain.AttachmentRef) ([]domain.AttachmentRef, error) {
	if len(attachments) == 0 {
		return nil, nil
	}
	if e.workspace == nil || strings.TrimSpace(sessionDir) == "" {
		return nil, fmt.Errorf("%w: workspace inspector is required to verify attachments", domain.ErrForbidden)
	}

	verified := make([]domain.AttachmentRef, 0, len(attachments))
	for _, att := range attachments {
		if !isSafeAttachmentID(att.ID) {
			return nil, fmt.Errorf("%w: invalid attachment id", domain.ErrForbidden)
		}
		ref, data, err := e.workspace.ResolveUpload(ctx, sessionDir, att.ID)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, domain.ErrForbidden) {
				return nil, err
			}
			return nil, fmt.Errorf("%w: attachment verification failed: %w", domain.ErrForbidden, err)
		}
		if ref.ID != att.ID || !isSafeUploadRelativePath(ref.RelativePath) {
			return nil, fmt.Errorf("%w: attachment metadata mismatch", domain.ErrForbidden)
		}
		ref.Data = append([]byte(nil), data...)
		verified = append(verified, ref)
	}
	return verified, nil
}

func stripAttachmentData(attachments []domain.AttachmentRef) []domain.AttachmentRef {
	if len(attachments) == 0 {
		return nil
	}
	out := make([]domain.AttachmentRef, len(attachments))
	for i, att := range attachments {
		att.Data = nil
		out[i] = att
	}
	return out
}

func cloneAttachmentsWithData(attachments []domain.AttachmentRef) []domain.AttachmentRef {
	if len(attachments) == 0 {
		return nil
	}
	out := make([]domain.AttachmentRef, len(attachments))
	for i, att := range attachments {
		if len(att.Data) > 0 {
			att.Data = append([]byte(nil), att.Data...)
		} else {
			att.Data = nil
		}
		out[i] = att
	}
	return out
}

func isSafeAttachmentID(id string) bool {
	if id == "" || id == "." || id == ".." || strings.TrimSpace(id) != id {
		return false
	}
	if strings.Contains(id, "..") || strings.ContainsAny(id, `/\`) {
		return false
	}
	for _, r := range id {
		if r == 0 || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func isSafeUploadRelativePath(rel string) bool {
	if !strings.HasPrefix(rel, "uploads/") || len(rel) <= len("uploads/") {
		return false
	}
	if strings.Contains(rel, "..") || strings.ContainsAny(rel, "\\\x00") {
		return false
	}
	if strings.HasSuffix(rel, "/") || strings.HasSuffix(rel, ".meta.json") {
		return false
	}
	return path.Clean(rel) == rel
}

func (e *Engine) submitQueuedInput(ctx context.Context, cmd domain.SubmitInputCmd, bodyHash string) (domain.SubmitInputResult, error) {
	e.commitPublishMu.Lock()
	msg, receipt, ev, err := e.store.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID:   cmd.CommandID,
		BodyHash:    bodyHash,
		SessionID:   cmd.SessionID,
		MessageID:   newID(),
		Text:        cmd.Text,
		Attachments: stripAttachmentData(cmd.Attachments),
	})
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, err
	}

	replayed := ev == nil && receipt != nil
	res := domain.SubmitInputResult{
		CommandID: cmd.CommandID,
		Mode:      domain.InputModeQueue,
		Accepted:  true,
		Replayed:  replayed,
	}
	if msg.ID != "" {
		m := msg
		res.QueuedMessage = &m
	}
	if ev != nil {
		res.Seq = ev.Seq
		finCtx, cancelFin := newFinalizationContext()
		e.publishSessionAndShell(finCtx, *ev, nil)
		cancelFin()
	}
	e.commitPublishMu.Unlock()

	if !replayed {
		e.triggerQueueDispatch(cmd.SessionID)
	}
	return res, nil
}

func (e *Engine) submitDirectSend(ctx context.Context, cmd domain.SubmitInputCmd, bodyHash string) (domain.SubmitInputResult, error) {
	var (
		sess             domain.Session
		rt               *sessionRuntime
		wasPausedAtStart bool
		stopGen          uint64
		turnID           = newID()
		err              error
	)
	for {
		sess, err = e.store.GetSession(ctx, cmd.SessionID)
		if err != nil {
			return domain.SubmitInputResult{}, err
		}

		rt = e.getOrCreateRuntime(cmd.SessionID)
		rt.mu.Lock()
		rt.syncFromStoreLocked(sess)
		if rt.deleted {
			rt.mu.Unlock()
			return domain.SubmitInputResult{}, domain.ErrNotFound
		}
		if rt.stopDone != nil {
			stopCh := rt.stopDone
			rt.mu.Unlock()
			select {
			case <-stopCh:
				continue
			case <-ctx.Done():
				return domain.SubmitInputResult{}, ctx.Err()
			}
		}
		if rt.unconfirmedExit {
			unconfirmedLaunchID := rt.unconfirmedLaunchID
			rt.mu.Unlock()
			return domain.SubmitInputResult{}, fmt.Errorf("%w: previous process exit unconfirmed (launch=%d)", domain.ErrConflict, unconfirmedLaunchID)
		}
		if rt.claiming && rt.claimDone != nil {
			claimCh := rt.claimDone
			rt.mu.Unlock()
			select {
			case <-claimCh:
				continue
			case <-ctx.Done():
				return domain.SubmitInputResult{}, ctx.Err()
			}
		}
		busy := rt.stopping || rt.turnActive || rt.claiming ||
			rt.status == domain.SessionStatusRunning ||
			rt.status == domain.SessionStatusStopping ||
			rt.status == domain.SessionStatusWaitingInput
		if busy {
			rt.mu.Unlock()
			if replayed, ok, rErr := e.lookupDirectInputReplay(ctx, cmd, bodyHash); rErr != nil {
				return domain.SubmitInputResult{}, rErr
			} else if ok {
				return replayed, nil
			}
			return domain.SubmitInputResult{}, fmt.Errorf("%w: session is busy", domain.ErrConflict)
		}
		rt.turnActive = true
		rt.turnID = turnID
		stopGen = rt.stopGen
		wasPausedAtStart = rt.queuePaused
		rt.mu.Unlock()
		break
	}

	releaseTurn := true
	defer func() {
		if releaseTurn {
			rt.releaseTurn(turnID)
		}
	}()

	ds, launchID, err := e.ensureDriverSession(ctx, rt, sess, stopGen, "")
	if err != nil {
		return domain.SubmitInputResult{}, err
	}

	attemptID := newID()
	e.commitPublishMu.Lock()
	if !e.isCurrentTurn(rt, launchID, stopGen, turnID) {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, domain.ErrLaunchSuperseded
	}
	lease, err := e.store.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID:   cmd.CommandID,
		BodyHash:    bodyHash,
		SessionID:   cmd.SessionID,
		StreamID:    rootStreamID(cmd.SessionID),
		TurnID:      turnID,
		AttemptID:   attemptID,
		Mode:        domain.InputModeSend,
		Text:        cmd.Text,
		Attachments: stripAttachmentData(cmd.Attachments),
	})
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, err
	}
	if lease.Replayed {
		e.commitPublishMu.Unlock()
		return decodeDirectInputReplay(cmd.CommandID, domain.InputModeSend, lease), nil
	}
	if lease.Event != nil {
		pubCtx, cancelPub := newFinalizationContext()
		e.publishSessionAndShell(pubCtx, *lease.Event, nil)
		cancelPub()
	}
	e.commitPublishMu.Unlock()

	runCtx, cancelRun := newFinalizationContext()
	e.markSessionRunningIfCurrent(runCtx, rt, launchID, stopGen, turnID)
	cancelRun()

	if err := e.hitFailpoint(ctx, FailpointBeforeDriverSend, cmd.SessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	guard := domain.DeliveryGuard{
		LaunchAttemptID:   launchID,
		DeliveryAttemptID: lease.Attempt.AttemptID,
		BeforeWrite: func() error {
			rt.mu.Lock()
			defer rt.mu.Unlock()
			if !rt.isCurrentTurnLocked(launchID, stopGen, turnID) || e.isShuttingDown() {
				return domain.ErrLaunchSuperseded
			}
			if !wasPausedAtStart && rt.queuePaused {
				return domain.ErrQueuePaused
			}
			return nil
		},
	}

	// Keep turnActive owned by turn completion once we enter the driver call; if delivery is not Delivered we release below.
	releaseTurn = false
	outcome := ds.SendInput(ctx, domain.TurnInput{
		TurnID:      turnID,
		Text:        cmd.Text,
		Attachments: cloneAttachmentsWithData(cmd.Attachments),
	}, guard)

	if err := e.hitFailpoint(ctx, FailpointAfterDriverSend, cmd.SessionID); err != nil {
		rt.releaseTurn(turnID)
		return domain.SubmitInputResult{}, err
	}

	state := normalizeDeliveryState(outcome.State)
	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()

	e.commitPublishMu.Lock()
	finEv, err := e.store.FinishDelivery(finCtx, lease.Attempt.AttemptID, state, outcome.ErrorCode)
	if err != nil {
		e.commitPublishMu.Unlock()
		if state != domain.DeliveryStateDelivered {
			rt.releaseTurn(turnID)
		}
		return domain.SubmitInputResult{}, err
	}
	e.publishSessionAndShell(finCtx, finEv, nil)
	e.commitPublishMu.Unlock()

	if state != domain.DeliveryStateDelivered {
		e.handleFailedDeliveryTransition(finCtx, rt, launchID, stopGen, turnID, state)
	}

	return domain.SubmitInputResult{
		CommandID:         cmd.CommandID,
		Mode:              domain.InputModeSend,
		Accepted:          true,
		Replayed:          false,
		DeliveryAttemptID: lease.Attempt.AttemptID,
		DeliveryState:     state,
		Seq:               finEv.Seq,
	}, nil
}

func (e *Engine) submitSteerInput(ctx context.Context, cmd domain.SubmitInputCmd, bodyHash string) (domain.SubmitInputResult, error) {
	sess, err := e.store.GetSession(ctx, cmd.SessionID)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}

	drv, ok := e.drivers[sess.Harness]
	if !ok {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: unknown harness %q", domain.ErrUnsupportedCapability, sess.Harness)
	}
	caps, err := drv.Capabilities(ctx)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	if !caps.SupportsSteer {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: harness %q does not support steer", domain.ErrUnsupportedCapability, sess.Harness)
	}

	rt := e.getOrCreateRuntime(cmd.SessionID)
	rt.mu.Lock()
	rt.syncFromStoreLocked(sess)
	if rt.deleted {
		rt.mu.Unlock()
		return domain.SubmitInputResult{}, domain.ErrNotFound
	}
	if rt.unconfirmedExit {
		unconfirmedLaunchID := rt.unconfirmedLaunchID
		rt.mu.Unlock()
		return domain.SubmitInputResult{}, fmt.Errorf("%w: previous process exit unconfirmed (launch=%d)", domain.ErrConflict, unconfirmedLaunchID)
	}
	ds := rt.driverSession
	launchID := rt.activeLaunchID
	stopGen := rt.stopGen
	turnID := rt.turnID
	stopping := rt.stopping
	rt.mu.Unlock()

	if stopping || ds == nil || launchID == 0 || turnID == "" {
		if replayed, found, rErr := e.lookupDirectInputReplay(ctx, cmd, bodyHash); rErr != nil {
			return domain.SubmitInputResult{}, rErr
		} else if found {
			return replayed, nil
		}
		return domain.SubmitInputResult{}, fmt.Errorf("%w: no active session process to steer", domain.ErrConflict)
	}

	e.commitPublishMu.Lock()
	if !e.isCurrentTurn(rt, launchID, stopGen, turnID) {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, domain.ErrLaunchSuperseded
	}
	lease, err := e.store.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID:   cmd.CommandID,
		BodyHash:    bodyHash,
		SessionID:   cmd.SessionID,
		StreamID:    rootStreamID(cmd.SessionID),
		TurnID:      turnID,
		AttemptID:   newID(),
		Mode:        domain.InputModeSteer,
		Text:        cmd.Text,
		Attachments: stripAttachmentData(cmd.Attachments),
	})
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, err
	}
	if lease.Replayed {
		e.commitPublishMu.Unlock()
		return decodeDirectInputReplay(cmd.CommandID, domain.InputModeSteer, lease), nil
	}
	if lease.Event != nil {
		pubCtx, cancelPub := newFinalizationContext()
		e.publishSessionAndShell(pubCtx, *lease.Event, nil)
		cancelPub()
	}
	e.commitPublishMu.Unlock()

	if err := e.hitFailpoint(ctx, FailpointBeforeDriverSend, cmd.SessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	guard := domain.DeliveryGuard{
		LaunchAttemptID:   launchID,
		DeliveryAttemptID: lease.Attempt.AttemptID,
		BeforeWrite: func() error {
			rt.mu.Lock()
			defer rt.mu.Unlock()
			if !rt.isCurrentTurnLocked(launchID, stopGen, turnID) || e.isShuttingDown() {
				return domain.ErrLaunchSuperseded
			}
			return nil
		},
	}

	outcome := ds.Steer(ctx, domain.TurnInput{
		TurnID:      turnID,
		Text:        cmd.Text,
		Attachments: cloneAttachmentsWithData(cmd.Attachments),
	}, guard)

	if err := e.hitFailpoint(ctx, FailpointAfterDriverSend, cmd.SessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	state := normalizeDeliveryState(outcome.State)
	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()

	e.commitPublishMu.Lock()
	finEv, err := e.store.FinishDelivery(finCtx, lease.Attempt.AttemptID, state, outcome.ErrorCode)
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, err
	}
	e.publishSessionAndShell(finCtx, finEv, nil)
	e.commitPublishMu.Unlock()

	return domain.SubmitInputResult{
		CommandID:         cmd.CommandID,
		Mode:              domain.InputModeSteer,
		Accepted:          true,
		Replayed:          false,
		DeliveryAttemptID: lease.Attempt.AttemptID,
		DeliveryState:     state,
		Seq:               finEv.Seq,
	}, nil
}

func (rt *sessionRuntime) isCurrentTurnLocked(launchID int64, stopGen uint64, turnID string) bool {
	return !rt.deleted && !rt.stopping && rt.activeLaunchID == launchID &&
		rt.stopGen == stopGen && rt.turnActive && rt.turnID == turnID
}

func (rt *sessionRuntime) releaseTurn(turnID string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.turnID == turnID {
		rt.turnActive = false
		rt.turnID = ""
	}
}

func (e *Engine) isCurrentTurn(rt *sessionRuntime, launchID int64, stopGen uint64, turnID string) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.isCurrentTurnLocked(launchID, stopGen, turnID) && !e.isShuttingDown()
}

func (e *Engine) markSessionRunningIfCurrent(ctx context.Context, rt *sessionRuntime, launchID int64, stopGen uint64, turnID string) {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	rt.mu.Lock()
	canRun := rt.isCurrentTurnLocked(launchID, stopGen, turnID) && !e.isShuttingDown()
	if canRun {
		rt.status = domain.SessionStatusRunning
	}
	rt.mu.Unlock()

	if canRun {
		_, _, _ = e.updateSessionRuntimeLocked(ctx, rt.sessionID, domain.SessionStatusRunning)
	}
}

func (e *Engine) handleFailedDeliveryTransition(ctx context.Context, rt *sessionRuntime, launchID int64, stopGen uint64, turnID string, state domain.DeliveryState) {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	rt.mu.Lock()
	shouldUpdate := rt.isCurrentTurnLocked(launchID, stopGen, turnID) && !e.isShuttingDown()
	var nextStatus domain.SessionStatus
	if shouldUpdate {
		rt.turnActive = false
		rt.turnID = ""
		switch state {
		case domain.DeliveryStateNotSent:
			if rt.queuePaused {
				nextStatus = domain.SessionStatusInterrupted
			} else {
				nextStatus = domain.SessionStatusIdle
			}
		default:
			nextStatus = domain.SessionStatusError
		}
		rt.status = nextStatus
	}
	rt.mu.Unlock()

	if shouldUpdate {
		_, _, _ = e.updateSessionRuntimeLocked(ctx, rt.sessionID, nextStatus)
	}
}

func (e *Engine) lookupDirectInputReplay(ctx context.Context, cmd domain.SubmitInputCmd, bodyHash string) (domain.SubmitInputResult, bool, error) {
	for _, op := range []string{"direct_input", "submit_input"} {
		receipt, err := e.store.LookupReceipt(ctx, cmd.CommandID, op, cmd.SessionID, bodyHash)
		if err != nil {
			return domain.SubmitInputResult{}, false, err
		}
		if receipt != nil {
			res := domain.SubmitInputResult{
				CommandID: cmd.CommandID,
				Mode:      cmd.Mode,
				Accepted:  true,
				Replayed:  true,
			}
			applyReceiptJSONToInputResult(receipt.ResultJSON, &res)
			return res, true, nil
		}
	}
	return domain.SubmitInputResult{}, false, nil
}

func decodeDirectInputReplay(commandID string, mode domain.InputMode, lease domain.DirectInputLease) domain.SubmitInputResult {
	res := domain.SubmitInputResult{
		CommandID:         commandID,
		Mode:              mode,
		Accepted:          true,
		Replayed:          true,
		DeliveryAttemptID: lease.Attempt.AttemptID,
		DeliveryState:     lease.Attempt.State,
	}
	if lease.Event != nil {
		res.Seq = lease.Event.Seq
	}
	applyReceiptJSONToInputResult(lease.Receipt.ResultJSON, &res)
	return res
}

func applyReceiptJSONToInputResult(raw json.RawMessage, res *domain.SubmitInputResult) {
	if len(raw) == 0 {
		return
	}
	var saved struct {
		DeliveryAttemptID string               `json:"deliveryAttemptId"`
		AttemptID         string               `json:"attemptId"`
		DeliveryState     domain.DeliveryState `json:"deliveryState"`
		Seq               int64                `json:"seq"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		return
	}
	if res.DeliveryAttemptID == "" {
		if saved.DeliveryAttemptID != "" {
			res.DeliveryAttemptID = saved.DeliveryAttemptID
		} else if saved.AttemptID != "" {
			res.DeliveryAttemptID = saved.AttemptID
		}
	}
	if res.DeliveryState == "" && saved.DeliveryState != "" {
		res.DeliveryState = saved.DeliveryState
	}
	if res.Seq == 0 && saved.Seq > 0 {
		res.Seq = saved.Seq
	}
}

func normalizeDeliveryState(state domain.DeliveryState) domain.DeliveryState {
	switch state {
	case domain.DeliveryStateDelivered, domain.DeliveryStateNotSent, domain.DeliveryStateUncertain:
		return state
	default:
		return domain.DeliveryStateUncertain
	}
}
