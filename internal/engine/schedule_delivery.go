package engine

import (
	"context"
	"errors"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func ownerScope(s domain.Session) string {
	return fingerprint([]any{s.ID, s.Harness, s.ModelID, s.ThinkingLevel, s.ServiceTier, s.PermissionMode, s.NativeSessionID})
}

// Called under commitPublishMu for both the owner and an existing target.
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
		if reason == "target_archived" {
			return "session_changed"
		}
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

func (e *Engine) startObservationLocked(ctx context.Context, r domain.Schedule, result domain.ScheduleResult, cmd domain.SubmitInputCmd, proj *domain.ProjectRef) {
	run := result.Execution
	s, err := e.store.GetSession(context.WithoutCancel(ctx), result.TargetSessionID)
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
	var ownerGen uint64
	if r.SessionID != "" && r.SessionID != s.ID {
		ownerRT := e.getOrCreateRuntime(r.SessionID)
		ownerRT.mu.Lock()
		ownerGen = ownerRT.stopGen
		ownerRT.mu.Unlock()
	}
	work := directSendWork{cmd: cmd, session: s, rt: rt, stopGen: gen, ownerStopGen: ownerGen, turnID: run.TurnID, attemptID: run.AttemptID, scheduleRule: &r}
	if result.Object != nil {
		ref := *result.Object
		work.inboxRef = &ref
		if p, ok := r.Playback.Positions[ref.ID]; ok {
			work.inboxHash = p.Original
		}
		if proj != nil {
			work.inboxProject = *proj
		}
	}
	e.startIntakeWorkLocked(func(ctx context.Context) {
		res, _ := e.runDirectSend(ctx, work)
		// An unsent turn has no completion event to wake a later manual entry.
		if res.DeliveryState == domain.DeliveryStateNotSent {
			e.triggerQueueDispatch(cmd.SessionID)
		}
	})
}

var errScheduleRevoked = errors.New("scheduled work revoked")
var errObservationChanged = errors.New("observation changed or unavailable")

func (e *Engine) checkScheduleWrite(ctx context.Context, w directSendWork) error {
	r := w.scheduleRule
	if r.Work != nil && w.rt.reservedRuleID != r.ID {
		return errScheduleRevoked
	}
	state, err := e.schedules.ScheduleState(ctx, r.SessionID)
	if err != nil || state.Archived || state.NodeEpoch != w.cmd.Intake.Address.NodeEpoch {
		return errScheduleRevoked
	}
	owner, err := e.store.GetSession(ctx, r.SessionID)
	if r.Work != nil {
		if err != nil {
			return err
		}
		return e.checkContinuationWrite(ctx, owner, state, *r)
	}
	if err != nil || ownerScope(owner) != r.Playback.Scope || e.scheduleBlock(ctx, owner) != "" {
		return errScheduleRevoked
	}
	rt := e.getOrCreateRuntime(r.SessionID)
	rt.mu.Lock()
	stopped := rt.stopGen != w.ownerStopGen
	rt.mu.Unlock()
	if stopped {
		return errScheduleRevoked
	}
	summary, err := e.store.GetShellSession(ctx, state.NodeID, w.session.ID)
	if err != nil || summary.ArchivedAt != nil || summary.QueuePaused || summary.PendingDialogsCount != 0 || summary.HasUncertain {
		return domain.ErrForbidden
	}
	bg := summary.Background
	if bg == nil || bg.OwnerSessionID != r.SessionID || bg.RuleID != r.ID || bg.TurnID != w.turnID {
		return errScheduleRevoked
	}

	current, err := e.store.GetSession(ctx, w.session.ID)
	if err != nil || w.inboxRef == nil || w.inboxRef.ID != bg.ObjectID || !sameInboxProfile(owner, current) {
		return errScheduleRevoked
	}
	return checkPlayWrite(state, w)
}
