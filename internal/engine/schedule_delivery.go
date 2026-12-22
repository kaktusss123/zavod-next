package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func fingerprint(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func ownerScope(s domain.Session) string {
	return fingerprint([]any{s.ID, s.Harness, s.ModelID, s.ThinkingLevel, s.ServiceTier, s.PermissionMode, s.NativeSessionID})
}

func shellBlockReason(summary domain.SessionSummary) string {
	switch {
	case summary.ArchivedAt != nil:
		return "session_changed"
	case summary.QueuePaused:
		return "paused"
	case summary.HasUncertain:
		return "uncertain"
	case summary.PendingDialogsCount > 0:
		return "dialog"
	case summary.QueuedCount > 0:
		return "queue"
	case summary.RunningSubagentCount != nil && *summary.RunningSubagentCount > 0:
		return "busy"
	case summary.Status == domain.SessionStatusRunning || summary.Status == domain.SessionStatusStopping || summary.Status == domain.SessionStatusWaitingInput:
		return "busy"
	default:
		return ""
	}
}

// Called under commitPublishMu for the owning session.
func (e *Engine) scheduleBlock(ctx context.Context, s domain.Session) string {
	if s.ArchivedAt != nil || s.Kind != domain.SessionKindUser || s.PendingHandoffPath != "" || s.DeletedAt != nil {
		return "session_changed"
	}
	if s.QueuePaused {
		return "paused"
	}
	if s.HasUncertain {
		return "uncertain"
	}
	summary, err := e.store.GetShellSession(ctx, "", s.ID)
	if err != nil {
		return "unavailable"
	}
	if reason := shellBlockReason(summary); reason != "" {
		return reason
	}
	if _, busy := e.liveArchiveBlockReasonLocked(s.ID); busy {
		return "busy"
	}
	if pending, err := e.sessionHasPendingOrUncertainDelivery(ctx, s.ID); err != nil || pending {
		return "uncertain"
	}
	rt := e.getOrCreateRuntime(s.ID)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.syncFromStoreLocked(s)
	// A worker can still be polling an empty queue. Under commitPublishMu
	// the checks above cover both queued messages and claimed turns.
	if rt.queuePaused || rt.titleGeneratingLocked() || driverNeedsRestart(rt.driverSession) {
		return "busy"
	}
	return ""
}

func scheduleInput(state domain.SessionSchedules, target string, run *domain.ScheduleExecution, text string) (domain.SubmitInputCmd, *domain.BeginDirectInputReq) {
	cmd := domain.SubmitInputCmd{SessionID: target, CommandID: newID(), Mode: domain.InputModeSend, Origin: domain.MessageOriginSchedule, Text: text}
	hash, _ := cmd.RequestBodyHash()
	cmd.Intake = &domain.IntakeIdentity{Address: domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: cmd.CommandID}, Operation: domain.IntakeInput, Fingerprint: hash}
	return cmd, &domain.BeginDirectInputReq{
		Intake: cmd.Intake, CommandID: cmd.CommandID, BodyHash: hash, SessionID: cmd.SessionID, StreamID: rootStreamID(cmd.SessionID),
		TurnID: run.TurnID, AttemptID: run.AttemptID, Mode: cmd.Mode, Text: cmd.Text, Origin: cmd.Origin,
	}
}

func (e *Engine) startObservationLocked(ctx context.Context, r domain.Schedule, result domain.ScheduleResult, cmd domain.SubmitInputCmd) {
	run := result.Execution
	s, err := e.store.GetSession(context.WithoutCancel(ctx), r.SessionID)
	if err != nil {
		e.startIntakeWorkLocked(func(context.Context) { e.finishUnsentIntake(run.AttemptID, "launch_unavailable") })
		return
	}
	rt := e.getOrCreateRuntime(s.ID)
	if r.Work != nil {
		rt.reservedRuleID = r.ID
	}
	rt.mu.Lock()
	rt.syncFromStoreLocked(s)
	rt.turnActive, rt.turnID, rt.recordedTurnID = true, run.TurnID, run.TurnID
	gen := rt.stopGen
	rt.mu.Unlock()
	work := directSendWork{cmd: cmd, session: s, rt: rt, stopGen: gen, turnID: run.TurnID, attemptID: run.AttemptID, scheduleRule: &r}
	e.startIntakeWorkLocked(func(ctx context.Context) {
		res, _ := e.runDirectSend(ctx, work)
		// An unsent turn has no completion event to wake a later manual entry.
		if res.DeliveryState == domain.DeliveryStateNotSent {
			e.triggerQueueDispatch(cmd.SessionID)
		}
	})
}

var errScheduleRevoked = errors.New("scheduled work revoked")

func (e *Engine) checkScheduleWrite(ctx context.Context, w directSendWork) error {
	r := w.scheduleRule
	if r.Work == nil || w.rt.reservedRuleID != r.ID {
		return errScheduleRevoked
	}
	state, err := e.schedules.ScheduleState(ctx, r.SessionID)
	if err != nil || state.Archived || state.NodeEpoch != w.cmd.Intake.Address.NodeEpoch {
		return errScheduleRevoked
	}
	owner, err := e.store.GetSession(ctx, r.SessionID)
	if err != nil {
		return err
	}
	return e.checkContinuationWrite(ctx, owner, state, *r)
}
