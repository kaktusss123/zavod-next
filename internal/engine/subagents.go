package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.SubagentHostService = (*Engine)(nil)

// SetOnSessionStop registers a post-unlock hook invoked whenever a session is
// explicitly stopped or deleted (never on RestartSession).
func (e *Engine) SetOnSessionStop(fn func(sessionID string)) {
	e.stateMu.Lock()
	e.onSessionStop = fn
	e.stateMu.Unlock()
}

func (e *Engine) invokeOnSessionStop(sessionID string) {
	if sessionID == "" {
		return
	}
	e.stateMu.RLock()
	fn := e.onSessionStop
	e.stateMu.RUnlock()
	if fn != nil {
		fn(sessionID)
	}
}

func (e *Engine) UpsertExternalStream(ctx context.Context, st domain.Stream) error {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	if e.isAdmissionClosed() {
		return domain.ErrLaunchSuperseded
	}
	ev, err := e.store.UpsertStream(ctx, st)
	if err != nil {
		return err
	}
	if ev != nil {
		e.publishSessionAndShell(*ev)
	}
	return nil
}

func (e *Engine) GetSessionStream(ctx context.Context, sessionID, streamID string) (domain.Stream, error) {
	if e.subagentWakeStore == nil {
		return domain.Stream{}, domain.ErrUnsupportedCapability
	}
	return e.subagentWakeStore.GetSessionStream(ctx, sessionID, streamID)
}

func (e *Engine) ListRunningExternalSubagentStreams(ctx context.Context) ([]domain.Stream, error) {
	if e.subagentWakeStore == nil {
		return nil, domain.ErrUnsupportedCapability
	}
	return e.subagentWakeStore.ListRunningExternalSubagentStreams(ctx)
}

func (e *Engine) ListExternalStreamsByParentTarget(
	ctx context.Context,
	parentSessionID, targetNodeID, targetSessionID string,
) ([]domain.Stream, error) {
	if e.subagentWakeStore == nil {
		return nil, domain.ErrUnsupportedCapability
	}
	return e.subagentWakeStore.ListExternalStreamsByParentTarget(ctx, parentSessionID, targetNodeID, targetSessionID)
}

// Prepare outside commitPublishMu: checking capabilities may probe a CLI.
// The captured turn must still own the process when we reserve delivery.
func (e *Engine) subagentSteerTarget(ctx context.Context, req domain.SubagentWakeRequest) directInputTarget {
	_, target := e.snapshotDirectInputTarget(req.ParentSessionID)
	if validateSteerTarget(target, "") != nil {
		return directInputTarget{}
	}
	sess, err := e.store.GetSession(ctx, req.ParentSessionID)
	if err != nil || e.checkDriverSupportsSteer(ctx, sess.Harness) != nil {
		return directInputTarget{}
	}
	if _, err := e.prepareInput(ctx, sess, domain.InputModeSteer, req.Text, nil); err != nil {
		return directInputTarget{}
	}
	return target
}

// DeliverSubagentWake starts an idle parent, steers its running turn or
// coalesces pending wakes. Each path persists the wake token before delivery.
func (e *Engine) DeliverSubagentWake(
	ctx context.Context,
	req domain.SubagentWakeRequest,
) (domain.SubagentWakeResult, error) {
	if strings.TrimSpace(req.ParentSessionID) == "" {
		return domain.SubagentWakeResult{}, fmt.Errorf("%w: parentSessionId is required", domain.ErrBadRequest)
	}
	if strings.TrimSpace(req.Text) == "" {
		return domain.SubagentWakeResult{}, fmt.Errorf("%w: wake text is required", domain.ErrBadRequest)
	}
	if e.subagentWakeStore == nil {
		return domain.SubagentWakeResult{}, domain.ErrUnsupportedCapability
	}

	var target directInputTarget
	if e.subagentWakeMode() != "queue" {
		target = e.subagentSteerTarget(ctx, req)
	}
	e.commitPublishMu.Lock()
	if e.isAdmissionClosed() {
		e.commitPublishMu.Unlock()
		return domain.SubagentWakeResult{}, domain.ErrLaunchSuperseded
	}

	sess, err := e.store.GetSession(ctx, req.ParentSessionID)
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubagentWakeResult{}, err
	}
	if sess.DeletedAt != nil {
		e.commitPublishMu.Unlock()
		return domain.SubagentWakeResult{}, domain.ErrNotFound
	}

	queuedCount, err := e.subagentWakeStore.CountQueuedMessages(ctx, req.ParentSessionID)
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubagentWakeResult{}, err
	}

	rt := e.getOrCreateRuntime(req.ParentSessionID)
	rt.mu.Lock()
	rt.syncFromStoreLocked(sess)
	canDeliver := !rt.deleted &&
		!rt.launching &&
		!rt.stopping &&
		rt.stopDone == nil &&
		!rt.restarting &&
		!rt.unconfirmedExit &&
		!rt.queuePaused &&
		!driverNeedsRestart(rt.driverSession) &&
		strings.TrimSpace(sess.PendingHandoffPath) == ""

	if canDeliver && rt.status == domain.SessionStatusIdle && !rt.turnActive && queuedCount == 0 {
		if !e.admitWorker() {
			rt.mu.Unlock()
			e.commitPublishMu.Unlock()
			return domain.SubagentWakeResult{}, domain.ErrLaunchSuperseded
		}
		turnID := newID()
		stopGen := rt.stopGen
		rt.turnActive = true
		rt.turnID = turnID
		rt.mu.Unlock()

		cmd := domain.SubmitInputCmd{
			CommandID: "subagent-wake-" + turnID,
			SessionID: req.ParentSessionID,
			Mode:      domain.InputModeSend,
			Text:      req.Text,
			Origin:    domain.MessageOriginSubagentWake,
		}
		bodyHash, hashErr := cmd.RequestBodyHash()
		if hashErr != nil {
			e.commitPublishMu.Unlock()
			rt.releaseTurn(turnID)
			e.wg.Done()
			return domain.SubagentWakeResult{}, hashErr
		}
		lease, bErr := e.store.BeginDirectInput(ctx, domain.BeginDirectInputReq{
			CommandID:    cmd.CommandID,
			BodyHash:     bodyHash,
			SessionID:    req.ParentSessionID,
			StreamID:     rootStreamID(req.ParentSessionID),
			TurnID:       turnID,
			AttemptID:    newID(),
			Mode:         domain.InputModeSend,
			Text:         req.Text,
			Origin:       domain.MessageOriginSubagentWake,
			WakeStreamID: req.StreamID,
			WakeToken:    req.WakeToken,
		})
		if bErr != nil {
			e.commitPublishMu.Unlock()
			rt.releaseTurn(turnID)
			e.wg.Done()
			return domain.SubagentWakeResult{}, bErr
		}
		if lease.WakeAlreadyDelivered {
			e.commitPublishMu.Unlock()
			rt.releaseTurn(turnID)
			e.wg.Done()
			return domain.SubagentWakeResult{AlreadyDelivered: true}, nil
		}

		rt.mu.Lock()
		rt.recordedTurnID = turnID
		rt.mu.Unlock()
		e.publishDirectInputLeaseEvents(lease)
		work := directSendWork{
			cmd:       cmd,
			session:   sess,
			rt:        rt,
			stopGen:   stopGen,
			turnID:    turnID,
			paused:    false,
			attemptID: lease.Attempt.AttemptID,
		}
		e.commitPublishMu.Unlock()

		go func() {
			defer e.wg.Done()
			if _, sendErr := e.runDirectSend(e.baseCtx, work); sendErr != nil && !errors.Is(sendErr, domain.ErrLaunchSuperseded) {
				e.cfg.Logger.Warn("deliver direct subagent wake",
					"sessionId", req.ParentSessionID, "streamId", req.StreamID, "err", sendErr)
			}
		}()
		return domain.SubagentWakeResult{DeliveredDirect: true}, nil
	}

	var steerTurnID string
	if canDeliver && rt.status == domain.SessionStatusRunning && target.turnID != "" &&
		rt.isCurrentTurnLocked(target.launchID, target.stopGen, target.turnID) {
		steerTurnID = target.turnID
	}
	shouldDispatch := !rt.queuePaused &&
		!rt.turnActive &&
		!rt.stopping &&
		!rt.restarting &&
		!rt.unconfirmedExit &&
		!driverNeedsRestart(rt.driverSession)
	rt.mu.Unlock()

	qRes, err := e.subagentWakeStore.CoalesceSubagentWake(ctx, domain.CoalesceSubagentWakeCmd{
		ParentSessionID: req.ParentSessionID,
		StreamID:        req.StreamID,
		WakeToken:       req.WakeToken,
		MessageID:       newID(),
		SteerTurnID:     steerTurnID,
		Text:            req.Text,
	})
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubagentWakeResult{}, err
	}
	if qRes.AlreadyDelivered {
		e.commitPublishMu.Unlock()
		return domain.SubagentWakeResult{AlreadyDelivered: true}, nil
	}
	if lease := qRes.Steer; lease != nil {
		e.publishQueuedLeaseEvents(lease)
		e.startIntakeWorkLocked(func(workCtx context.Context) {
			res, err := e.runSteerDelivery(workCtx, steerDeliveryParams{
				sessionID: req.ParentSessionID, text: lease.Message.Text,
				rt: rt, target: target, subagentWake: true,
			}, lease.AttemptID)
			if err != nil {
				e.cfg.Logger.Warn("steer subagent wake", "sessionId", req.ParentSessionID, "err", err)
			} else if res.DeliveryState == domain.DeliveryStateNotSent {
				// Turn completion may already have checked the queue while this row was dispatching.
				e.triggerQueueDispatch(req.ParentSessionID)
			}
		})
		e.commitPublishMu.Unlock()
		return domain.SubagentWakeResult{DeliveredDirect: true}, nil
	}
	if qRes.Event != nil {
		e.publishSessionAndShell(*qRes.Event)
	}
	e.commitPublishMu.Unlock()

	if !qRes.QueuePaused && shouldDispatch {
		e.triggerQueueDispatch(req.ParentSessionID)
	}
	msgCopy := qRes.Message
	return domain.SubagentWakeResult{
		Coalesced:     qRes.Coalesced,
		QueuedMessage: &msgCopy,
	}, nil
}
