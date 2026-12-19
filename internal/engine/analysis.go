package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func analysisPlan(state domain.SessionSchedules, r domain.Schedule, target domain.AnalysisTarget) string {
	return fingerprint([]any{state.NodeID, state.NodeEpoch, state.SessionID, r.ID, r.Spec, target})
}

func currentAnalysisTarget(d domain.AnalysisDriver, s domain.Session, approved *domain.AnalysisTarget) (domain.AnalysisTarget, string) {
	t, err := d.AnalysisTarget(s)
	if err != nil {
		return domain.AnalysisTarget{}, "configuration"
	}
	if approved != nil && *approved != t {
		return domain.AnalysisTarget{}, domain.DeliveryErrorAnalysisTargetChanged
	}
	return t, ""
}

func (e *Engine) analysisOffer(ctx context.Context, state *domain.SessionSchedules) {
	if state.Archived || domain.IsAgent(ctx) {
		return
	}
	if !state.AnalysisOnly && len(state.Playbooks) == 0 && (!state.Enabled || !slices.ContainsFunc(state.Rules, func(r domain.Schedule) bool { return r.Watch != nil && r.State == domain.ScheduleActive })) {
		return
	}
	s, err := e.store.GetSession(ctx, state.SessionID)
	if err != nil {
		return
	}
	d, ok := e.drivers[s.Harness].(domain.AnalysisDriver)
	if !ok {
		state.AnalysisReason = "unsupported"
		return
	}
	if s.NativeSessionID == "" {
		state.AnalysisReason = "history_required"
		return
	}
	t, reason := currentAnalysisTarget(d, s, s.Analysis)
	if reason != "" || state.Background != nil {
		state.AnalysisReason = reason
		e.offerBackgroundFollowUps(ctx, state, s, reason)
		return
	}
	state.AnalysisTarget = &t
	for i, b := range state.Playbooks {
		state.Playbooks[i].RunPlan = playPlan(*state, domain.Schedule{}, b, t)
	}
	if state.Enabled {
		for i, r := range state.Rules {
			if r.Instruction != nil && r.State == domain.SchedulePaused && (r.Spec.BindingID == "" || inboxProject(*state, r.Spec.BindingID) != nil) {
				used := 0
				if r.Analysis != nil {
					used = r.Analysis.Limit - r.Analysis.Remaining
				}
				if used < 10 {
					state.Rules[i].AnalysisPlan = playPlan(*state, r, *r.Instruction, t)
				}
			}
			if r.Watch != nil && r.State == domain.ScheduleActive && !r.Watch.Unavailable && sameTarget(*state, *state, r.Spec) {
				state.Rules[i].AnalysisPlan = analysisPlan(*state, r, t)
			}
		}
	}
	e.offerBackgroundFollowUps(ctx, state, s, "")
}

// Called under commitPublishMu, before reserving a turn. An idle process
// may be retired, but an existing conversation must never be interrupted.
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
	if summary.PendingDialogsCount > 0 {
		return "dialog"
	}
	if summary.QueuedCount > 0 {
		return "queue"
	}
	if summary.RunningSubagentCount != nil && *summary.RunningSubagentCount > 0 {
		return "busy"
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
	// A pending project restart belongs to the ordinary process. The first
	// approval retires it before any analysis can use the new configuration.
	if rt.dispatching || rt.queuePending || rt.queuePaused || rt.titleGeneratingLocked() || driverNeedsRestart(rt.driverSession) {
		return "busy"
	}
	return ""
}

func findWatchForAnalysis(base, state domain.SessionSchedules, c domain.ScheduleChange, target domain.AnalysisTarget) (domain.Schedule, bool) {
	if state.Seq != c.ExpectedSeq || !state.Enabled || state.Archived {
		return domain.Schedule{}, false
	}
	for _, r := range state.Rules {
		if r.ID != c.RuleID || r.State != domain.ScheduleActive || r.Watch == nil || r.Watch.Unavailable ||
			!sameTarget(base, state, r.Spec) || analysisPlan(state, r, target) != c.Plan {
			continue
		}
		if r.Analysis != nil && !r.Analysis.Revoked && r.Analysis.Remaining > 0 {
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
	d, ok := e.drivers[before.Harness].(domain.AnalysisDriver)
	if !ok {
		return domain.ErrForbidden
	}
	target, err := d.AnalysisTarget(before)
	if err != nil {
		return domain.ErrForbidden
	}
	rule, ok := findWatchForAnalysis(state, state, c, target)
	if !ok {
		return domain.ErrConflict
	}
	var closed <-chan struct{}
	defer func() { waitForRetirement(ctx, closed) }()
	return e.watchLane(rule.Spec).run(ctx, func() error {
		beforeState, err := e.schedules.ScheduleState(ctx, id)
		if err != nil {
			return err
		}
		r, ok := findWatchForAnalysis(state, beforeState, c, target)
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
		if e.isAdmissionClosed() || s.NativeSessionID != before.NativeSessionID || s.Harness != before.Harness ||
			s.ThinkingLevel != before.ThinkingLevel || s.ServiceTier != before.ServiceTier || s.ModelID != target.ModelID ||
			s.Analysis != nil && *s.Analysis != target || e.analysisBlock(ctx, s) != "" {
			return domain.ErrConflict
		}
		first := s.Analysis == nil
		err = e.applyScheduleLocked(ctx, id, intake, func(now domain.SessionSchedules) (domain.ScheduleUpdate, error) {
			cur, ok := findWatchForAnalysis(beforeState, now, c, target)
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
			u := domain.ScheduleUpdate{Enabled: true, Rule: &cur}
			if first {
				u.Target = &target
			}
			return u, nil
		})
		if err != nil || !first {
			return err
		}
		closed = e.retireForAnalysis(id)
		return nil
	})
}

// Wait outside commitPublishMu. After the first grant, immediate actions
// such as archiving must not collide with the previous idle process.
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

func analysisReason(state domain.SessionSchedules, r domain.Schedule) string {
	switch {
	case r.Analysis.Revoked:
		return "revoked"
	case r.Analysis.Remaining <= 0:
		return "limit"
	case state.AnalysisTarget == nil || !state.AnalysisOnly || analysisPlan(state, r, *state.AnalysisTarget) != r.Analysis.Plan:
		return "plan_changed"
	}
	return ""
}

// An observation is never queued behind human work. Reserve its only
// attempt in the same transaction as the new source position.
func (e *Engine) commitObservation(ctx context.Context, state domain.SessionSchedules, u domain.ScheduleUpdate, intake *domain.IntakeIdentity) error {
	r, res := u.Rule, u.Result
	var s domain.Session
	var reason string
	active := res != nil && res.Outcome == domain.ScheduleChanged && r.Analysis != nil
	if active {
		reason = analysisReason(state, *r)
		if reason == "" {
			var err error
			s, err = e.store.GetSession(ctx, state.SessionID)
			if err != nil {
				return err
			}
			d, ok := e.drivers[s.Harness].(domain.AnalysisDriver)
			if !ok || s.Analysis == nil {
				reason = "configuration"
			} else {
				_, reason = currentAnalysisTarget(d, s, s.Analysis)
			}
		}
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	if active && reason == "" {
		current, err := e.store.GetSession(ctx, s.ID)
		if err != nil {
			return err
		}
		s = current
		if e.isAdmissionClosed() || s.Analysis == nil || state.AnalysisTarget == nil || *s.Analysis != *state.AnalysisTarget {
			reason = "configuration"
		} else {
			reason = e.analysisBlock(ctx, s)
		}
	}
	var cmd domain.SubmitInputCmd
	if active {
		res.Analysis = &domain.AnalysisRun{Status: "blocked", Reason: reason, Plan: r.Analysis.Plan}
		if reason == "" {
			res.Analysis.Status = "preparing"
			res.Analysis.AttemptID = newID()
			res.Analysis.TurnID = newID()
			r.Analysis.Pending = res.Analysis.AttemptID
			cmd, u.Input = observationInput(state, *r, *res)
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
	if err != nil || u.Input == nil {
		return err
	}
	e.startObservationLocked(s, *r, *res, cmd, nil)
	return nil
}

func observationInput(state domain.SessionSchedules, r domain.Schedule, result domain.ScheduleResult) (domain.SubmitInputCmd, *domain.BeginDirectInputReq) {
	run := result.Analysis
	raw, _ := json.Marshal(map[string]any{"goal": r.Spec.Reason, "project": result.ProjectName, "reviewUrl": result.ReviewURL, "initialHead": r.Watch.InitialHead, "head": result.Head, "versions": result.Versions})
	return analysisInput(state, state.SessionID, run, "Observation data (JSON):\n"+string(raw))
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

func (e *Engine) startObservationLocked(s domain.Session, r domain.Schedule, result domain.ScheduleResult, cmd domain.SubmitInputCmd, proj *domain.ProjectRef) {
	run := result.Analysis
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
	e.startIntakeWorkLocked(func(ctx context.Context) { _, _ = e.runDirectSend(ctx, work) })
}

var errAnalysisRevoked = errors.New("analysis approval revoked")
var errObservationChanged = errors.New("observation changed or unavailable")

// After Pi is ready, re-read the actual source outside write authorization.
// The short, serialized check below still guards the grant and attachment.
func (e *Engine) verifyObservation(ctx context.Context, w directSendWork) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if w.analysisRule.Spec.PlaybookID != "" {
		return e.verifyPlaySource(ctx, w)
	}
	state, err := e.schedules.ScheduleState(ctx, w.session.ID)
	r := w.analysisRule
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
	if w.analysisRule.Spec.PlaybookID != "" {
		return e.checkPlayWrite(ctx, w)
	}
	state, err := e.schedules.ScheduleState(ctx, w.session.ID)
	if err != nil || !state.Enabled || state.Archived || state.AnalysisTarget == nil || *state.AnalysisTarget != *w.session.Analysis {
		return domain.ErrForbidden
	}
	summary, err := e.store.GetShellSession(ctx, state.NodeID, w.session.ID)
	if err != nil || summary.QueuePaused || summary.QueuedCount != 0 || summary.PendingDialogsCount != 0 || summary.HasUncertain {
		return domain.ErrForbidden
	}
	for _, r := range state.Rules {
		if r.ID != w.analysisRule.ID {
			continue
		}
		if r.State != domain.ScheduleActive || r.Analysis == nil || r.Analysis.Revoked || *r.Analysis != *w.analysisRule.Analysis {
			return errAnalysisRevoked
		}
		if r.Watch == nil || r.Watch.Unavailable || r.Watch.Head != w.analysisRule.Watch.Head ||
			!slices.Equal(r.Watch.Seen, w.analysisRule.Watch.Seen) || !sameTarget(state, state, r.Spec) {
			return errObservationChanged
		}
		if analysisPlan(state, r, *state.AnalysisTarget) != r.Analysis.Plan {
			return domain.ErrForbidden
		}
		return nil
	}
	return domain.ErrForbidden
}
