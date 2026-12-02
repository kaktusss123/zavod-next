package engine

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) RespondDialog(ctx context.Context, cmd domain.RespondDialogCmd) (domain.RespondDialogResult, error) {
	if cmd.SessionID == "" || cmd.RequestID == "" || cmd.CommandID == "" {
		return domain.RespondDialogResult{}, fmt.Errorf("%w: sessionId, requestId, and commandId are required", domain.ErrBadRequest)
	}
	if len(cmd.AnswerJSON) == 0 || !json.Valid(cmd.AnswerJSON) {
		return domain.RespondDialogResult{}, fmt.Errorf("%w: valid answerJson is required", domain.ErrBadRequest)
	}

	bodyHash := cmd.BodyHash
	if bodyHash == "" {
		bodyHash = computeBodyHash(cmd.AnswerJSON)
	}

	lease, err := e.store.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  cmd.CommandID,
		BodyHash:   bodyHash,
		SessionID:  cmd.SessionID,
		RequestID:  cmd.RequestID,
		AttemptID:  newID(),
		AnswerJSON: cmd.AnswerJSON,
	})
	if err != nil {
		return domain.RespondDialogResult{}, err
	}
	if lease.Replayed {
		return decodeDialogReplay(cmd.CommandID, cmd.RequestID, lease), nil
	}
	if lease.Event != nil {
		e.publishSessionAndShell(ctx, *lease.Event, nil)
	}

	if err := e.hitFailpoint(ctx, FailpointBeforeDriverDialog, cmd.SessionID); err != nil {
		return domain.RespondDialogResult{}, err
	}

	rt := e.getOrCreateRuntime(cmd.SessionID)
	rt.mu.Lock()
	ds := rt.driverSession
	launchID := rt.activeLaunchID
	blocked := rt.deleted || rt.stopping
	rt.mu.Unlock()

	if blocked || ds == nil || launchID == 0 {
		finEv, finErr := e.store.FinishDialogAnswer(ctx, cmd.RequestID, lease.Attempt.AttemptID, domain.DialogStateFailed, "no_active_process")
		if finErr != nil {
			return domain.RespondDialogResult{}, finErr
		}
		e.publishSessionAndShell(ctx, finEv, nil)
		return domain.RespondDialogResult{
			CommandID:         cmd.CommandID,
			RequestID:         cmd.RequestID,
			Replayed:          false,
			State:             domain.DialogStateFailed,
			DeliveryAttemptID: lease.Attempt.AttemptID,
			DeliveryState:     domain.DeliveryStateNotSent,
		}, nil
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

	outcome := ds.RespondDialog(ctx, cmd.RequestID, cmd.AnswerJSON, guard)

	if err := e.hitFailpoint(ctx, FailpointAfterDriverDialog, cmd.SessionID); err != nil {
		return domain.RespondDialogResult{}, err
	}

	deliveryState := normalizeDeliveryState(outcome.State)
	dialogState := mapDeliveryToDialogState(deliveryState)

	finEv, err := e.store.FinishDialogAnswer(ctx, cmd.RequestID, lease.Attempt.AttemptID, dialogState, outcome.ErrorCode)
	if err != nil {
		return domain.RespondDialogResult{}, err
	}

	rt.mu.Lock()
	delete(rt.openDialogs, cmd.RequestID)
	resumeRunning := dialogState == domain.DialogStateAnswered &&
		len(rt.openDialogs) == 0 &&
		rt.status == domain.SessionStatusWaitingInput &&
		!rt.stopping && !rt.deleted
	if resumeRunning {
		rt.status = domain.SessionStatusRunning
	}
	rt.mu.Unlock()

	e.publishSessionAndShell(ctx, finEv, nil)

	if resumeRunning {
		if updated, statusEv, uErr := e.store.UpdateSessionRuntime(ctx, cmd.SessionID, domain.SessionStatusRunning, nil); uErr == nil {
			e.publishSessionAndShell(ctx, statusEv, &updated)
		}
	}

	return domain.RespondDialogResult{
		CommandID:         cmd.CommandID,
		RequestID:         cmd.RequestID,
		Replayed:          false,
		State:             dialogState,
		DeliveryAttemptID: lease.Attempt.AttemptID,
		DeliveryState:     deliveryState,
	}, nil
}

func decodeDialogReplay(commandID, requestID string, lease domain.DialogAnswerLease) domain.RespondDialogResult {
	res := domain.RespondDialogResult{
		CommandID:         commandID,
		RequestID:         requestID,
		Replayed:          true,
		State:             lease.Dialog.State,
		DeliveryAttemptID: lease.Attempt.AttemptID,
		DeliveryState:     lease.Attempt.State,
	}
	if len(lease.Receipt.ResultJSON) > 0 {
		var saved struct {
			State             domain.DialogState   `json:"state"`
			DeliveryAttemptID string               `json:"deliveryAttemptId"`
			AttemptID         string               `json:"attemptId"`
			DeliveryState     domain.DeliveryState `json:"deliveryState"`
		}
		if err := json.Unmarshal(lease.Receipt.ResultJSON, &saved); err == nil {
			if res.State == "" && saved.State != "" {
				res.State = saved.State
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
		}
	}
	return res
}

func mapDeliveryToDialogState(state domain.DeliveryState) domain.DialogState {
	switch state {
	case domain.DeliveryStateDelivered:
		return domain.DialogStateAnswered
	case domain.DeliveryStateNotSent:
		return domain.DialogStateFailed
	default:
		return domain.DialogStateUncertain
	}
}
