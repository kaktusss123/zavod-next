package engine

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) SubmitInput(ctx context.Context, cmd domain.SubmitInputCmd) (domain.SubmitInputResult, error) {
	if cmd.SessionID == "" {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if cmd.CommandID == "" {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: commandId is required", domain.ErrBadRequest)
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

func (e *Engine) submitQueuedInput(ctx context.Context, cmd domain.SubmitInputCmd, bodyHash string) (domain.SubmitInputResult, error) {
	msg, receipt, ev, err := e.store.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID:   cmd.CommandID,
		BodyHash:    bodyHash,
		SessionID:   cmd.SessionID,
		MessageID:   newID(),
		Text:        cmd.Text,
		Attachments: cmd.Attachments,
	})
	if err != nil {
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
		e.publishSessionAndShell(ctx, *ev, nil)
	}
	if !replayed {
		e.triggerQueueDispatch(cmd.SessionID)
	}
	return res, nil
}

func (e *Engine) submitDirectSend(ctx context.Context, cmd domain.SubmitInputCmd, bodyHash string) (domain.SubmitInputResult, error) {
	sess, err := e.store.GetSession(ctx, cmd.SessionID)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}

	rt := e.getOrCreateRuntime(cmd.SessionID)
	rt.mu.Lock()
	rt.syncFromStoreLocked(sess)
	if rt.deleted {
		rt.mu.Unlock()
		return domain.SubmitInputResult{}, domain.ErrNotFound
	}
	busy := rt.stopping || rt.turnActive ||
		sess.Status == domain.SessionStatusRunning ||
		sess.Status == domain.SessionStatusStopping ||
		sess.Status == domain.SessionStatusWaitingInput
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
	wasPausedAtStart := rt.queuePaused
	rt.mu.Unlock()

	releaseTurn := true
	defer func() {
		if releaseTurn {
			rt.mu.Lock()
			rt.turnActive = false
			rt.mu.Unlock()
		}
	}()

	ds, launchID, err := e.ensureDriverSession(ctx, rt, sess)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}

	attemptID := newID()
	turnID := newID()
	lease, err := e.store.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID:   cmd.CommandID,
		BodyHash:    bodyHash,
		SessionID:   cmd.SessionID,
		StreamID:    rootStreamID(cmd.SessionID),
		TurnID:      turnID,
		AttemptID:   attemptID,
		Mode:        domain.InputModeSend,
		Text:        cmd.Text,
		Attachments: cmd.Attachments,
	})
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	if lease.Replayed {
		return decodeDirectInputReplay(cmd.CommandID, domain.InputModeSend, lease), nil
	}
	if lease.Event != nil {
		e.publishSessionAndShell(ctx, *lease.Event, nil)
	}

	e.markSessionRunningIfCurrent(ctx, rt, launchID)

	if err := e.hitFailpoint(ctx, FailpointBeforeDriverSend, cmd.SessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	guard := domain.DeliveryGuard{
		LaunchAttemptID:   launchID,
		DeliveryAttemptID: lease.Attempt.AttemptID,
		BeforeWrite: func() error {
			rt.mu.Lock()
			defer rt.mu.Unlock()
			if rt.deleted || rt.stopping || rt.activeLaunchID != launchID {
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
		Attachments: cmd.Attachments,
	}, guard)

	if err := e.hitFailpoint(ctx, FailpointAfterDriverSend, cmd.SessionID); err != nil {
		rt.mu.Lock()
		rt.turnActive = false
		rt.mu.Unlock()
		return domain.SubmitInputResult{}, err
	}

	state := normalizeDeliveryState(outcome.State)
	finEv, err := e.store.FinishDelivery(ctx, lease.Attempt.AttemptID, state, outcome.ErrorCode)
	if err != nil {
		if state != domain.DeliveryStateDelivered {
			rt.mu.Lock()
			rt.turnActive = false
			rt.mu.Unlock()
		}
		return domain.SubmitInputResult{}, err
	}
	e.publishSessionAndShell(ctx, finEv, nil)

	if state != domain.DeliveryStateDelivered {
		e.handleFailedDeliveryTransition(ctx, rt, launchID, state)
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
	ds := rt.driverSession
	launchID := rt.activeLaunchID
	stopping := rt.stopping
	rt.mu.Unlock()

	if stopping || ds == nil || launchID == 0 {
		if replayed, found, rErr := e.lookupDirectInputReplay(ctx, cmd, bodyHash); rErr != nil {
			return domain.SubmitInputResult{}, rErr
		} else if found {
			return replayed, nil
		}
		return domain.SubmitInputResult{}, fmt.Errorf("%w: no active session process to steer", domain.ErrConflict)
	}

	turnID := newID()
	lease, err := e.store.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID:   cmd.CommandID,
		BodyHash:    bodyHash,
		SessionID:   cmd.SessionID,
		StreamID:    rootStreamID(cmd.SessionID),
		TurnID:      turnID,
		AttemptID:   newID(),
		Mode:        domain.InputModeSteer,
		Text:        cmd.Text,
		Attachments: cmd.Attachments,
	})
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	if lease.Replayed {
		return decodeDirectInputReplay(cmd.CommandID, domain.InputModeSteer, lease), nil
	}
	if lease.Event != nil {
		e.publishSessionAndShell(ctx, *lease.Event, nil)
	}

	if err := e.hitFailpoint(ctx, FailpointBeforeDriverSend, cmd.SessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	guard := domain.DeliveryGuard{
		LaunchAttemptID:   launchID,
		DeliveryAttemptID: lease.Attempt.AttemptID,
		BeforeWrite: func() error {
			rt.mu.Lock()
			defer rt.mu.Unlock()
			if rt.deleted || rt.stopping || rt.activeLaunchID != launchID {
				return domain.ErrLaunchSuperseded
			}
			return nil
		},
	}

	outcome := ds.Steer(ctx, domain.TurnInput{
		TurnID:      turnID,
		Text:        cmd.Text,
		Attachments: cmd.Attachments,
	}, guard)

	if err := e.hitFailpoint(ctx, FailpointAfterDriverSend, cmd.SessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	state := normalizeDeliveryState(outcome.State)
	finEv, err := e.store.FinishDelivery(ctx, lease.Attempt.AttemptID, state, outcome.ErrorCode)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	e.publishSessionAndShell(ctx, finEv, nil)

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

func (e *Engine) markSessionRunningIfCurrent(ctx context.Context, rt *sessionRuntime, launchID int64) {
	rt.mu.Lock()
	canRun := !rt.deleted && !rt.stopping && rt.activeLaunchID == launchID
	if canRun {
		rt.status = domain.SessionStatusRunning
	}
	rt.mu.Unlock()

	if canRun {
		if updated, ev, err := e.store.UpdateSessionRuntime(ctx, rt.sessionID, domain.SessionStatusRunning, nil); err == nil {
			e.publishSessionAndShell(ctx, ev, &updated)
		}
	}
}

func (e *Engine) handleFailedDeliveryTransition(ctx context.Context, rt *sessionRuntime, launchID int64, state domain.DeliveryState) {
	rt.mu.Lock()
	rt.turnActive = false
	shouldUpdate := !rt.deleted && !rt.stopping && rt.activeLaunchID == launchID
	var nextStatus domain.SessionStatus
	if shouldUpdate {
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
		if updated, ev, err := e.store.UpdateSessionRuntime(ctx, rt.sessionID, nextStatus, nil); err == nil {
			e.publishSessionAndShell(ctx, ev, &updated)
		}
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
