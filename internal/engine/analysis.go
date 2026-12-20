package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func analysisPlan(state domain.SessionSchedules, r domain.Schedule, target domain.AnalysisTarget, scope string) string {
	return fingerprint([]any{state.NodeID, state.NodeEpoch, state.SessionID, r.ID, r.Spec, target, scope})
}

func ownerScope(s domain.Session) string {
	return fingerprint([]any{s.ID, s.Harness, s.ModelID, s.ThinkingLevel, s.ServiceTier, s.PermissionMode, s.NativeSessionID})
}

// Only the node's designated Pi can create a restricted analysis. The
// working driver, process, workspace and native history stay with the owner.
func (e *Engine) separateTarget(owner domain.Session) (domain.AnalysisTarget, string) {
	if owner.NativeSessionID == "" {
		return domain.AnalysisTarget{}, "history_required"
	}
	d, ok := e.drivers["pi"].(freshAnalysisDriver)
	if !ok {
		return domain.AnalysisTarget{}, "unsupported"
	}
	t, err := d.NewAnalysisTarget(owner)
	if err != nil || !t.Fresh {
		return domain.AnalysisTarget{}, analysisSetupReason(err)
	}
	return t, ""
}

func analysisSetupReason(err error) string {
	switch {
	case errors.Is(err, domain.ErrAnalysisPathMismatch):
		return "pi_path_mismatch"
	case errors.Is(err, domain.ErrAnalysisLaunchOverride):
		return "pi_launch_override"
	case errors.Is(err, domain.ErrAnalysisInstallation):
		return "pi_installation"
	default:
		return "configuration"
	}
}

// An approved separate profile can disappear on upgrade. Keep its history
// and budget, but require fresh consent before running again.
func pauseUnconfiguredAnalysis(r *domain.Schedule, reason string) {
	if reason != "configuration" || r.Spec.WorkingInbox {
		return
	}
	r.State, r.NextAt = domain.SchedulePaused, nil
	r.Analysis.Revoked = true
	// An empty inbox has no result of its own to signal the pause.
	if r.Alert == "" {
		r.Alert = "analysis_blocked"
	}
}

func (e *Engine) analysisOffer(ctx context.Context, state *domain.SessionSchedules) {
	if state.Archived || domain.IsAgent(ctx) || domain.IsLegacyPeer(ctx) || state.Background != nil && !state.AnalysisOnly {
		return
	}
	if !state.AnalysisOnly && len(state.Playbooks) == 0 && (!state.Enabled || !slices.ContainsFunc(state.Rules, func(r domain.Schedule) bool {
		return r.Work == nil && r.Watch != nil && r.State == domain.ScheduleActive
	})) {
		return
	}
	s, err := e.store.GetSession(ctx, state.SessionID)
	if err != nil {
		return
	}
	if state.AnalysisOnly {
		e.offerReplacement(ctx, s, state)
		if state.Background != nil || state.AnalysisReason != "" {
			return
		}
	}
	scope := ownerScope(s)
	if state.Enabled && !state.AnalysisOnly && s.NativeSessionID != "" {
		for i, r := range state.Rules {
			if !r.Spec.WorkingInbox || r.Instruction == nil {
				continue
			}
			if r.State == domain.SchedulePaused && inboxProject(*state, r.Spec.BindingID) != nil {
				state.Rules[i].AnalysisPlan = playPlan(*state, r, *r.Instruction, nil, scope)
			} else if r.State == domain.ScheduleActive && r.Playback.Scope != scope {
				state.Rules[i].AnalysisIssue = &domain.AnalysisIssue{Reason: "plan_changed"}
			}
		}
	}
	t, reason := e.separateTarget(s)
	if reason != "" {
		state.AnalysisReason = reason
		e.offerBackgroundFollowUps(ctx, state, s, reason)
		return
	}
	state.AnalysisTarget = &t
	for i, b := range state.Playbooks {
		state.Playbooks[i].RunPlan = playPlan(*state, domain.Schedule{}, b, &t, scope)
	}
	if state.Enabled {
		for i, r := range state.Rules {
			if r.Work != nil || r.Spec.WorkingInbox {
				continue
			}
			if issue := e.ruleAnalysisIssue(ctx, *state, r, t, scope); issue != nil {
				state.Rules[i].AnalysisIssue = issue
				continue
			}
			if r.Instruction != nil && r.State == domain.SchedulePaused && (r.Spec.BindingID == "" || inboxProject(*state, r.Spec.BindingID) != nil) {
				if r.Spec.BindingID != "" || r.Analysis == nil || r.Analysis.Limit-r.Analysis.Remaining < 10 {
					state.Rules[i].AnalysisPlan = playPlan(*state, r, *r.Instruction, &t, scope)
				}
			}
			if r.Watch != nil && r.State == domain.ScheduleActive && !r.Watch.Unavailable && sameTarget(*state, *state, r.Spec) {
				state.Rules[i].AnalysisPlan = analysisPlan(*state, r, t, scope)
			}
		}
	}
	e.offerBackgroundFollowUps(ctx, state, s, "")
}

// A matching plan does not guarantee that its conversation is still available.
func (e *Engine) ruleAnalysisIssue(ctx context.Context, state domain.SessionSchedules, r domain.Schedule, target domain.AnalysisTarget, scope string) *domain.AnalysisIssue {
	g := r.Analysis
	if g == nil || r.State == domain.ScheduleCancelled || r.State == domain.ScheduleCompleted {
		return nil
	}
	if id := r.Playback.SessionID; id != "" {
		if child, reason := e.analysisHistory(ctx, id, target); reason != "" {
			reason = analysisIssueReason(reason, child.Analysis, &target)
			return &domain.AnalysisIssue{Reason: reason, TargetSessionID: id}
		}
	}
	if r.State == domain.ScheduleActive && !g.Revoked && g.Remaining > 0 {
		if r.Watch != nil && analysisPlan(state, r, target, scope) == g.Plan {
			return nil
		}
		if r.Instruction != nil && r.Playback.Target != nil && *r.Playback.Target == target && r.Playback.Scope == scope {
			return nil
		}
		return &domain.AnalysisIssue{Reason: "plan_changed"}
	}
	return nil
}

// Called under commitPublishMu for both the owner and an existing target.
func (e *Engine) analysisBlock(ctx context.Context, s domain.Session) string {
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

func findWatchForAnalysis(base, state domain.SessionSchedules, c domain.ScheduleChange, target domain.AnalysisTarget, scope string) (domain.Schedule, bool) {
	if state.Seq != c.ExpectedSeq || !state.Enabled || state.Archived {
		return domain.Schedule{}, false
	}
	for _, r := range state.Rules {
		if r.ID != c.RuleID || r.Work != nil || r.State != domain.ScheduleActive || r.Watch == nil || r.Watch.Unavailable ||
			!sameTarget(base, state, r.Spec) || analysisPlan(state, r, target, scope) != c.Plan {
			continue
		}
		if r.Analysis != nil && (r.Analysis.Pending != "" || !r.Analysis.Revoked && r.Analysis.Remaining > 0) {
			return domain.Schedule{}, false
		}
		return r, true
	}
	return domain.Schedule{}, false
}

func (e *Engine) changeAnalysis(ctx context.Context, id string, c domain.ScheduleChange, intake *domain.IntakeIdentity) error {
	if intake == nil || domain.IsAgent(ctx) {
		return domain.ErrForbidden
	}
	if c.Spec != nil || c.RuleID == "" || c.ResultSeq != 0 || c.VersionID != "" {
		return domain.ErrBadRequest
	}
	if c.Action == "revoke_analysis" {
		return e.applySchedule(ctx, id, intake, func(state domain.SessionSchedules) (domain.ScheduleUpdate, error) {
			for _, r := range state.Rules {
				if state.Seq == c.ExpectedSeq && r.ID == c.RuleID && r.Analysis != nil {
					r.Analysis.Revoked = true
					return domain.ScheduleUpdate{Enabled: state.Enabled, Rule: &r}, nil
				}
			}
			return domain.ScheduleUpdate{}, domain.ErrConflict
		})
	}
	if domain.IsLegacyPeer(ctx) {
		return domain.ErrUnsupportedCapability
	}
	if c.Limit < 1 || c.Limit > 10 || c.Plan == "" {
		return domain.ErrBadRequest
	}
	state, err := e.schedules.ScheduleState(ctx, id)
	if err != nil {
		return err
	}
	before, err := e.store.GetSession(ctx, id)
	if err != nil {
		return err
	}
	if state.Background != nil {
		return domain.ErrForbidden
	}
	target, reason := e.separateTarget(before)
	if reason != "" {
		return domain.ErrForbidden
	}
	if err := e.compatibleInstallation(ctx, before); err != nil {
		return err
	}
	scope := ownerScope(before)
	rule, ok := findWatchForAnalysis(state, state, c, target, scope)
	if !ok {
		return domain.ErrConflict
	}
	return e.watchLane(rule.Spec).run(ctx, func() error {
		beforeState, err := e.schedules.ScheduleState(ctx, id)
		if err != nil {
			return err
		}
		r, ok := findWatchForAnalysis(state, beforeState, c, target, scope)
		if !ok {
			return domain.ErrConflict
		}
		started := time.Now().UTC()
		snap, readErr := e.readSource(ctx, beforeState, r.Spec)
		if readErr != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		update := observe(r, snap, readErr == nil, started, time.Now().UTC())
		if readErr != nil || update.Result != nil {
			if err := e.commitObservation(ctx, beforeState, update, nil); err != nil && !errors.Is(err, domain.ErrConflict) {
				return err
			}
			return domain.ErrConflict
		}
		e.commitPublishMu.Lock()
		defer e.commitPublishMu.Unlock()
		s, err := e.store.GetSession(ctx, id)
		if err != nil {
			return err
		}
		if !samePlayOwner(before, s) || e.analysisBlock(ctx, s) != "" || e.checkTargetLocked(ctx, r.Playback.SessionID, target) != "" {
			return domain.ErrConflict
		}
		return e.applyScheduleLocked(ctx, id, intake, func(now domain.SessionSchedules) (domain.ScheduleUpdate, error) {
			cur, ok := findWatchForAnalysis(beforeState, now, c, target, scope)
			if !ok {
				return domain.ScheduleUpdate{}, domain.ErrConflict
			}
			w := *cur.Watch
			w.Head = update.Rule.Watch.Head
			w.Seen = slices.Clone(update.Rule.Watch.Seen)
			w.Unavailable = false
			cur.Watch = &w
			cur.PollAt = update.Rule.PollAt
			cur.Analysis = &domain.AnalysisGrant{Plan: c.Plan, Limit: c.Limit, Remaining: c.Limit}
			return domain.ScheduleUpdate{Enabled: true, Rule: &cur}, nil
		})
	})
}

// Rebinding a protected conversation closes its old idle process. Never
// hold commitPublishMu while waiting for the process to exit.
func waitForRetirement(ctx context.Context, closed <-chan struct{}) {
	if closed != nil {
		select {
		case <-closed:
		case <-ctx.Done():
		}
	}
}

func (e *Engine) retireForAnalysis(id string) <-chan struct{} {
	var closed <-chan struct{}
	rt := e.getOrCreateRuntime(id)
	rt.lockWriteState()
	rt.autoRenameTriggered = true
	if rt.driverSession != nil {
		e.wg.Add(1)
		e.closeIdleLocked(rt, rt.driverSession, rt.activeLaunchID)
		closed = rt.stopDone
	}
	rt.unlockWriteState()
	e.broker.InvalidateSession(id, domain.ResyncReasonEpochChanged)
	return closed
}

// Resolve an existing background only if the same restricted process and
// history are still usable. Never replace a deleted or archived target on a tick.
func (e *Engine) checkTargetLocked(ctx context.Context, id string, target domain.AnalysisTarget) string {
	if id == "" {
		return ""
	}
	s, reason := e.analysisHistory(ctx, id, target)
	if reason != "" {
		return reason
	}
	return e.analysisBlock(ctx, s)
}

func (e *Engine) analysisHistory(ctx context.Context, id string, target domain.AnalysisTarget) (domain.Session, string) {
	s, err := e.store.GetSession(ctx, id)
	switch {
	case errors.Is(err, domain.ErrNotFound) || s.DeletedAt != nil:
		return s, "target_deleted"
	case err != nil:
		return s, "unavailable"
	case s.ArchivedAt != nil:
		return s, "target_archived"
	case s.Analysis == nil || *s.Analysis != target || !target.Fresh || s.Harness != "pi":
		return s, domain.DeliveryErrorAnalysisTargetChanged
	}
	return s, ""
}

// An observation is never queued behind human work. Reserve its only
// attempt in the same transaction as the new source position.
// Revoked or exhausted grants fall back to ordinary free changed notifications.
func (e *Engine) commitObservation(ctx context.Context, state domain.SessionSchedules, u domain.ScheduleUpdate, intake *domain.IntakeIdentity) error {
	r, res := u.Rule, u.Result
	active := res != nil && res.Outcome == domain.ScheduleChanged &&
		r.Analysis != nil && !r.Analysis.Revoked && (r.Analysis.Remaining > 0 || r.Analysis.Pending != "")
	var owner domain.Session
	var target domain.AnalysisTarget
	var reason string
	if active {
		if r.Analysis.Pending != "" {
			reason = "busy"
		} else {
			var err error
			owner, err = e.store.GetSession(ctx, state.SessionID)
			if err != nil {
				return err
			}
			target, reason = e.separateTarget(owner)
			if reason == "" && analysisPlan(state, *r, target, ownerScope(owner)) != r.Analysis.Plan {
				reason = "plan_changed"
			}
		}
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	var cmd domain.SubmitInputCmd
	if active {
		if reason == "" {
			current, err := e.store.GetSession(ctx, owner.ID)
			if err != nil {
				return err
			}
			switch {
			case !samePlayOwner(owner, current):
				reason = "configuration"
			default:
				reason = e.analysisBlock(ctx, current)
				if reason == "" {
					if domain.IsAgent(ctx) {
						return fmt.Errorf("%w: protected automatic analysis cannot be started by an MCP check; the server will check the source on its next poll, no retry is needed", domain.ErrForbidden)
					}
					reason = e.checkTargetLocked(ctx, r.Playback.SessionID, target)
				}
			}
		}
		res.TargetSessionID = r.Playback.SessionID
		res.Analysis = &domain.AnalysisRun{Status: "blocked", Reason: reason, Plan: r.Analysis.Plan}
		pauseUnconfiguredAnalysis(r, reason)
		if reason == "" {
			res.Analysis.Status = "preparing"
			res.Analysis.AttemptID = newID()
			res.Analysis.TurnID = newID()
			r.Analysis.Pending = res.Analysis.AttemptID
			r.Playback.Scope = ownerScope(owner)
			create := analysisDestination(owner, r, target)
			res.TargetSessionID = r.Playback.SessionID
			var input *domain.BeginDirectInputReq
			cmd, input = observationInput(state, *r, *res)
			u.Runs = []domain.ScheduleRun{{Result: *res, Input: input, Create: create, Target: &target}}
			u.Result = nil
		}
	}
	err := e.applyScheduleLocked(ctx, state.SessionID, intake, func(current domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		if current.NodeID != state.NodeID || current.NodeEpoch != state.NodeEpoch || current.Seq != state.Seq || !current.Enabled || current.Archived {
			return domain.ScheduleUpdate{}, domain.ErrConflict
		}
		if !r.Watch.Unavailable && !sameTarget(state, current, r.Spec) {
			return domain.ScheduleUpdate{}, domain.ErrConflict
		}
		return u, nil
	})
	if err == nil && len(u.Runs) != 0 {
		e.startObservationLocked(ctx, *r, *res, cmd, nil)
	}
	return err
}

func observationInput(state domain.SessionSchedules, r domain.Schedule, result domain.ScheduleResult) (domain.SubmitInputCmd, *domain.BeginDirectInputReq) {
	run := result.Analysis
	raw, _ := json.Marshal(map[string]any{"goal": r.Spec.Reason, "project": result.ProjectName, "reviewUrl": result.ReviewURL, "initialHead": r.Watch.InitialHead, "head": result.Head, "versions": result.Versions})
	return analysisInput(state, result.TargetSessionID, run, "Observation data (JSON):\n"+string(raw))
}
func analysisInput(state domain.SessionSchedules, target string, run *domain.AnalysisRun, text string) (domain.SubmitInputCmd, *domain.BeginDirectInputReq) {
	cmd := domain.SubmitInputCmd{SessionID: target, CommandID: newID(), Mode: domain.InputModeSend, Origin: domain.MessageOriginScheduleAnalysis, Text: text}
	hash, _ := cmd.RequestBodyHash()
	cmd.Intake = &domain.IntakeIdentity{Address: domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: cmd.CommandID}, Operation: domain.IntakeInput, Fingerprint: hash}
	return cmd, &domain.BeginDirectInputReq{
		Intake: cmd.Intake, CommandID: cmd.CommandID, BodyHash: hash, SessionID: cmd.SessionID, StreamID: rootStreamID(cmd.SessionID),
		TurnID: run.TurnID, AttemptID: run.AttemptID, Mode: cmd.Mode, Text: cmd.Text, Origin: cmd.Origin,
	}
}

func (e *Engine) startObservationLocked(ctx context.Context, r domain.Schedule, result domain.ScheduleResult, cmd domain.SubmitInputCmd, proj *domain.ProjectRef) {
	run := result.Analysis
	s, err := e.store.GetSession(context.WithoutCancel(ctx), result.TargetSessionID)
	if err != nil {
		e.startIntakeWorkLocked(func(context.Context) { e.finishUnsentIntake(run.AttemptID, "launch_unavailable") })
		return
	}
	rt := e.getOrCreateRuntime(s.ID)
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
	work := directSendWork{cmd: cmd, session: s, rt: rt, stopGen: gen, ownerStopGen: ownerGen, turnID: run.TurnID, attemptID: run.AttemptID, analysisRule: &r, versions: result.Versions}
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
		if s.Analysis == nil && res.DeliveryState == domain.DeliveryStateNotSent {
			e.triggerQueueDispatch(cmd.SessionID)
		}
	})
}

var errAnalysisRevoked = errors.New("analysis approval revoked")
var errObservationChanged = errors.New("observation changed or unavailable")

// After Pi is ready, re-read the actual source outside write authorization.
// The short, serialized check below still guards the grant and attachment.
func (e *Engine) verifyObservation(ctx context.Context, w directSendWork) error {
	// A continuation delivers the recorded event (even when another review
	// has since arrived). Validate the binding at the actual write below.
	if w.analysisRule.Work != nil {
		return nil
	}
	if w.session.Analysis != nil {
		d, ok := e.drivers["pi"].(freshAnalysisDriver)
		if !ok {
			return domain.ErrForbidden
		}
		t, err := d.NewAnalysisTarget(w.session)
		if err != nil || t != *w.session.Analysis {
			return domain.ErrAnalysisTargetChanged
		}
	}
	if w.analysisRule.Spec.PlaybookID != "" {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return e.verifyPlaySource(ctx, w)
	}
	r := w.analysisRule
	state, err := e.schedules.ScheduleState(ctx, r.SessionID)
	if err != nil || state.Archived {
		return domain.ErrForbidden
	}
	if !state.Enabled {
		return errAnalysisRevoked
	}
	if !sameTarget(state, state, r.Spec) {
		return errObservationChanged
	}
	var snap domain.SourceSnapshot
	// As in polling, the Git and GitHub adapters start their own timeouts
	// after acquiring the lane. Waiting for another watch must not shorten a read.
	err = e.watchLane(r.Spec).run(ctx, func() error {
		var readErr error
		snap, readErr = e.readSource(ctx, state, r.Spec)
		return readErr
	})
	if err != nil || snap.Head != r.Watch.Head {
		return errObservationChanged
	}
	if r.Spec.ReviewURL != "" {
		for _, v := range w.versions {
			if !slices.ContainsFunc(snap.Versions, func(now domain.ScheduleVersion) bool {
				return v.ID == now.ID && v.State == now.State
			}) {
				return errObservationChanged
			}
		}
	}
	return nil
}

func (e *Engine) checkAnalysisWrite(ctx context.Context, w directSendWork) error {
	r := w.analysisRule
	state, err := e.schedules.ScheduleState(ctx, r.SessionID)
	if err != nil || state.Archived || state.NodeEpoch != w.cmd.Intake.Address.NodeEpoch {
		return errAnalysisRevoked
	}
	owner, err := e.store.GetSession(ctx, r.SessionID)
	if r.Work != nil {
		if err != nil {
			return err
		}
		return e.checkContinuationWrite(ctx, owner, state, *r)
	}
	if err != nil || ownerScope(owner) != r.Playback.Scope || e.analysisBlock(ctx, owner) != "" {
		return errAnalysisRevoked
	}
	rt := e.getOrCreateRuntime(r.SessionID)
	rt.mu.Lock()
	stopped := rt.stopGen != w.ownerStopGen
	rt.mu.Unlock()
	if stopped {
		return errAnalysisRevoked
	}
	summary, err := e.store.GetShellSession(ctx, state.NodeID, w.session.ID)
	if err != nil || summary.ArchivedAt != nil || summary.QueuePaused || summary.PendingDialogsCount != 0 || summary.HasUncertain {
		return domain.ErrForbidden
	}
	bg := summary.Background
	if bg == nil || bg.OwnerSessionID != r.SessionID || bg.RuleID != r.ID || bg.TurnID != w.turnID {
		return errAnalysisRevoked
	}
	if r.Spec.WorkingInbox {
		// A manual queue entry added since reservation follows this turn.
		// A change to the actual receiving profile invalidates the approval.
		current, err := e.store.GetSession(ctx, w.session.ID)
		if err != nil || summary.AnalysisOnly || w.inboxRef == nil || w.inboxRef.ID != bg.ObjectID || !sameInboxProfile(owner, current) {
			return errAnalysisRevoked
		}
	} else if !summary.AnalysisOnly || summary.QueuedCount != 0 || w.session.Analysis == nil {
		return errAnalysisRevoked
	}
	if r.Spec.PlaybookID != "" {
		return checkPlayWrite(state, w)
	}
	for _, now := range state.Rules {
		if now.ID != r.ID {
			continue
		}
		if !state.Enabled || now.State != domain.ScheduleActive || now.Analysis == nil || now.Analysis.Revoked ||
			*now.Analysis != *r.Analysis || now.Playback.SessionID != w.session.ID {
			return errAnalysisRevoked
		}
		if now.Watch == nil || now.Watch.Unavailable || now.Watch.Head != r.Watch.Head ||
			!slices.Equal(now.Watch.Seen, r.Watch.Seen) || !sameTarget(state, state, now.Spec) {
			return errObservationChanged
		}
		if analysisPlan(state, now, *w.session.Analysis, r.Playback.Scope) != now.Analysis.Plan {
			return errAnalysisRevoked
		}
		return nil
	}
	return errAnalysisRevoked
}
