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

	e.commitPublishMu.Lock()
	return e.respondDialogLocked(ctx, cmd)
}

// respondDialogLocked takes ownership of commitPublishMu and releases it
// before delivery.
func (e *Engine) respondDialogLocked(ctx context.Context, cmd domain.RespondDialogCmd) (domain.RespondDialogResult, error) {
	bodyHash := cmd.BodyHash
	if bodyHash == "" {
		bodyHash = computeBodyHash(cmd.AnswerJSON)
	}

	rt := e.getOrCreateRuntime(cmd.SessionID)
	rt.mu.Lock()
	target := dialogDeliveryTarget{
		runtime: rt, driver: rt.driverSession, launchID: rt.activeLaunchID,
		stopGen: rt.stopGen, blocked: rt.deleted || rt.stopping,
	}
	generation, open := rt.openDialogs[cmd.RequestID]
	rt.mu.Unlock()
	if cmd.Intake != nil && (!open || target.blocked || target.driver == nil || target.launchID == 0 || generation != target.launchID) {
		e.commitPublishMu.Unlock()
		return domain.RespondDialogResult{}, fmt.Errorf("%w: request is no longer open on this process", domain.ErrConflict)
	}
	lease, err := e.store.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		Intake:       cmd.Intake,
		CommandID:    cmd.CommandID,
		BodyHash:     bodyHash,
		SessionID:    cmd.SessionID,
		RequestID:    cmd.RequestID,
		AttemptID:    newID(),
		AnswerJSON:   cmd.AnswerJSON,
		ExactNumbers: cmd.ExactNumbers,
	})
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.RespondDialogResult{}, err
	}
	if lease.Replayed {
		e.commitPublishMu.Unlock()
		return decodeDialogReplay(cmd.CommandID, cmd.RequestID, lease), nil
	}
	if lease.Event != nil {
		e.publishSessionAndShell(*lease.Event)
	}
	if cmd.Intake != nil {
		e.startIntakeWorkLocked(func(workCtx context.Context) {
			_, _ = e.runDialogDelivery(workCtx, cmd, lease, target)
		})
	}
	e.commitPublishMu.Unlock()
	if cmd.Intake != nil {
		return domain.RespondDialogResult{
			CommandID: cmd.CommandID, RequestID: cmd.RequestID, State: domain.DialogStateAnswering,
			DeliveryAttemptID: lease.Attempt.AttemptID, DeliveryState: domain.DeliveryStateDispatching,
		}, nil
	}
	return e.runDialogDelivery(ctx, cmd, lease, target)
}

type dialogDeliveryTarget struct {
	runtime  *sessionRuntime
	driver   domain.DriverSession
	launchID int64
	stopGen  uint64
	blocked  bool
}

func (e *Engine) runDialogDelivery(ctx context.Context, cmd domain.RespondDialogCmd, lease domain.DialogAnswerLease, target dialogDeliveryTarget) (domain.RespondDialogResult, error) {
	rt, ds, launchID, stopGen := target.runtime, target.driver, target.launchID, target.stopGen
	if err := e.hitFailpoint(ctx, FailpointBeforeDriverDialog, cmd.SessionID); err != nil {
		return domain.RespondDialogResult{}, err
	}

	outcome := domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "no_active_process"}
	if !target.blocked && ds != nil && launchID != 0 {
		if err := e.markIntakeWritePossible(ctx, cmd.Intake); err != nil {
			outcome.ErrorCode = "write_not_authorized"
		} else {
			guard := e.deliveryGuard(rt, launchID, lease.Attempt.AttemptID, func() error {
				if rt.deleted || rt.stopping || rt.activeLaunchID != launchID || rt.stopGen != stopGen {
					return domain.ErrLaunchSuperseded
				}
				return nil
			})
			outcome = ds.RespondDialog(ctx, cmd.RequestID, cmd.AnswerJSON, guard)
		}
	}

	if err := e.hitFailpoint(ctx, FailpointAfterDriverDialog, cmd.SessionID); err != nil {
		return domain.RespondDialogResult{}, err
	}

	deliveryState := normalizeDeliveryState(outcome.State)
	dialogState := mapDeliveryToDialogState(deliveryState)

	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()

	e.commitPublishMu.Lock()
	reopenPending := false
	if deliveryState == domain.DeliveryStateNotSent && !isDialogGoneErrorCode(outcome.ErrorCode) {
		rt.mu.Lock()
		reopenPending = !rt.deleted && !rt.stopping &&
			rt.activeLaunchID == launchID && rt.stopGen == stopGen &&
			rt.openDialogs[cmd.RequestID] == launchID
		rt.mu.Unlock()
		if reopenPending {
			dialogState = domain.DialogStatePending
		}
	}

	finEv, err := e.store.FinishDialogAnswer(finCtx, lease, dialogState, outcome.ErrorCode)
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.RespondDialogResult{}, err
	}

	var nextStatus domain.SessionStatus
	rt.mu.Lock()
	if reopenPending {
		if !rt.deleted && !rt.stopping && rt.activeLaunchID == launchID && rt.stopGen == stopGen &&
			rt.openDialogs[cmd.RequestID] == launchID && rt.status != domain.SessionStatusWaitingInput {
			rt.status = domain.SessionStatusWaitingInput
			nextStatus = domain.SessionStatusWaitingInput
		}
	} else {
		delete(rt.openDialogs, cmd.RequestID)
		// An uncertain answer is terminal too. The active turn can continue
		// without an actionable form even when its acknowledgement was lost.
		if (dialogState == domain.DialogStateAnswered || (rt.turnActive && dialogState == domain.DialogStateUncertain)) &&
			len(rt.openDialogs) == 0 &&
			rt.status == domain.SessionStatusWaitingInput &&
			!rt.stopping && !rt.deleted && rt.activeLaunchID == launchID {
			rt.status = domain.SessionStatusRunning
			nextStatus = domain.SessionStatusRunning
		}
	}
	rt.mu.Unlock()

	e.publishSessionAndShell(finEv)
	if nextStatus != "" {
		_, _, _ = e.updateSessionRuntimeLocked(finCtx, cmd.SessionID, nextStatus)
	}
	e.commitPublishMu.Unlock()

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

func isDialogGoneErrorCode(code string) bool {
	switch code {
	case "dialog_not_found", "dialog_not_pending", "no_active_process", "transport_closed", "frame_discarded":
		return true
	default:
		return false
	}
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
