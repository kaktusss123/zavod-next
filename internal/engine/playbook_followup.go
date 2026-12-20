package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// Shared background-target follow-up path for explicit retries after proven
// not_sent deliveries and explicit update analyses in the same living session.
func followUpPlan(
	s domain.SessionSchedules,
	r domain.Schedule,
	proj domain.ProjectRef,
	target domain.Session,
	prevSeq int64,
	objectID, version, hash, mode string,
) string {
	b := *r.Instruction
	b.RunPlan = ""
	return fingerprint([]any{
		"playbook-followup-v1",
		s.NodeID, s.NodeEpoch, s.SessionID, target.ID,
		r.ID, r.Revision, r.Playback.Generation,
		proj.BindingID, proj.CanonicalPath, proj.Kind,
		b, target.Analysis,
		prevSeq, objectID, version, hash, mode,
	})
}

func followUpMode(res domain.ScheduleResult, pos domain.InboxPosition) (string, bool) {
	if res.Object == nil || res.Analysis == nil || res.Analysis.AttemptID == "" || res.Analysis.Status == "deleted" {
		return "", false
	}
	switch domain.DeliveryState(res.Analysis.DeliveryState) {
	case domain.DeliveryStateNotSent:
		return "retry", true
	case domain.DeliveryStateDelivered:
		if pos.Fingerprint != pos.Original {
			return "update", true
		}
	}
	return "", false
}

func sameInboxProfile(owner, target domain.Session) bool {
	return owner.Analysis == nil && target.Analysis == nil && owner.Harness == target.Harness &&
		owner.ModelID == target.ModelID && owner.ThinkingLevel == target.ThinkingLevel &&
		owner.ServiceTier == target.ServiceTier && owner.PermissionMode == target.PermissionMode
}

func (e *Engine) verifyBackgroundTarget(ctx context.Context, owner, target domain.Session, r domain.Schedule) string {
	if target.DeletedAt != nil {
		return "target_deleted"
	}
	if target.ArchivedAt != nil {
		return "target_archived"
	}
	if target.Kind != domain.SessionKindUser || !target.Background {
		return "configuration"
	}
	if r.Spec.WorkingInbox {
		if r.Playback.Target != nil || !sameInboxProfile(owner, target) {
			return "plan_changed"
		}
		return ""
	}
	approvedOwner := r.Playback.Target
	if target.Analysis == nil || !target.Analysis.Fresh {
		return "configuration"
	}
	if target.Harness != "pi" || approvedOwner == nil || *approvedOwner != *target.Analysis {
		return domain.DeliveryErrorAnalysisTargetChanged
	}
	t, reason := e.separateTarget(owner)
	if reason != "" {
		return reason
	}
	if t != *target.Analysis {
		return domain.DeliveryErrorAnalysisTargetChanged
	}
	if err := e.compatibleInstallation(ctx, target); err != nil {
		return domain.DeliveryErrorAnalysisTargetChanged
	}
	return ""
}

func shellBlockReason(summary domain.SessionSummary) string {
	switch {
	case summary.ArchivedAt != nil:
		return "target_archived"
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

func (e *Engine) offerBackgroundFollowUps(ctx context.Context, state *domain.SessionSchedules, owner domain.Session, ownerReason string) {
	if state.Archived || state.Background != nil || domain.IsAgent(ctx) {
		return
	}
	rulesByID := make(map[string]domain.Schedule, len(state.Rules))
	for _, r := range state.Rules {
		if r.Instruction != nil && r.Spec.BindingID != "" {
			rulesByID[r.ID] = r
		}
	}
	if len(rulesByID) == 0 || len(state.Results) == 0 {
		return
	}
	ownerSummary, err := e.store.GetShellSession(ctx, state.NodeID, owner.ID)
	if err != nil || ownerSummary.ArchivedAt != nil {
		return
	}
	ownerBlock := shellBlockReason(ownerSummary)
	for i := range state.Results {
		res := &state.Results[i]
		if res.Object == nil || res.RuleID == "" || res.TargetSessionID == "" || res.TargetSessionID == state.SessionID {
			continue
		}
		r, ok := rulesByID[res.RuleID]
		if !ok {
			continue
		}
		pos, ok := r.Playback.Positions[res.Object.ID]
		if !ok || pos.SessionID != res.TargetSessionID {
			continue
		}
		if pos.LastResultSeq != 0 && pos.LastResultSeq != res.Seq {
			continue
		}
		mode, ok := followUpMode(*res, pos)
		if !ok {
			continue
		}
		targetSummary, err := e.store.GetShellSession(ctx, state.NodeID, res.TargetSessionID)
		if errors.Is(err, domain.ErrNotFound) {
			res.FollowUp = &domain.PlaybookFollowUp{Mode: mode, Version: pos.Version, PlaybookVersion: r.Instruction.Version, Reason: "target_deleted"}
			continue
		}
		if err != nil {
			continue
		}
		bg := targetSummary.Background
		if bg == nil || bg.OwnerSessionID != state.SessionID || bg.RuleID != r.ID || bg.ObjectID != res.Object.ID || bg.ResultSeq != res.Seq {
			continue
		}
		fu := &domain.PlaybookFollowUp{Mode: mode, Version: pos.Version, PlaybookVersion: r.Instruction.Version}
		proj := inboxProject(*state, r.Spec.BindingID)
		targetReason := shellBlockReason(targetSummary)
		switch {
		case targetSummary.ArchivedAt != nil:
			fu.Reason = "target_archived"
		case !state.Enabled || r.State == domain.SchedulePaused:
			if r.Analysis != nil && !r.Analysis.Revoked && r.Analysis.Remaining <= 0 && r.Analysis.Reserved == 0 {
				fu.Reason = "limit"
			} else {
				fu.Reason = "rule_paused"
			}
		case r.State != domain.ScheduleActive || r.Analysis == nil || r.Analysis.Revoked:
			fu.Reason = "revoked"
		case r.Analysis.Remaining <= 0:
			fu.Reason = "limit"
		case r.Analysis.Remaining-r.Analysis.Reserved <= 0:
			fu.Reason = "reserved"
		case proj == nil:
			fu.Reason = "project_detached"
		case res.Analysis.Status == "uncertain" || targetReason == "uncertain" || ownerBlock == "uncertain":
			fu.Reason = "uncertain"
		case pos.Missing:
			fu.Reason = "item_removed"
		case r.Playback.Scope != ownerScope(owner):
			fu.Reason = "plan_changed"
		case !r.Spec.WorkingInbox && ownerReason != "":
			fu.Reason = ownerReason
		case res.Analysis.Status == "delivered":
			fu.Reason = "busy"
		case targetReason != "":
			fu.Reason = targetReason
		case ownerBlock != "":
			fu.Reason = ownerBlock
		default:
			targetSess, gErr := e.store.GetSession(ctx, res.TargetSessionID)
			switch {
			case errors.Is(gErr, domain.ErrNotFound):
				fu.Reason = "target_deleted"
			case gErr != nil:
				fu.Reason = "unavailable"
			default:
				if reason := e.verifyBackgroundTarget(ctx, owner, targetSess, r); reason != "" {
					fu.Reason = analysisIssueReason(reason, targetSess.Analysis, state.AnalysisTarget)
				} else {
					fu.Plan = followUpPlan(*state, r, *proj, targetSess, res.Seq, res.Object.ID, pos.Version, pos.Fingerprint, mode)
				}
			}
		}
		res.FollowUp = fu
	}
}

func planBackgroundFollowUp(
	s domain.SessionSchedules,
	r *domain.Schedule,
	targetID string,
	item domain.InboxItem,
	itemHash string,
	prevSeq int64,
	mode string,
) (domain.ScheduleRun, domain.SubmitInputCmd) {
	trigger := "inbox_update"
	if mode == "retry" {
		trigger = "inbox_retry"
	}
	run, cmd := newPlayRun(s, *r, targetID, &item, trigger, time.Now().UTC())
	run.Result.PreviousResultSeq = prevSeq
	pos := r.Playback.Positions[item.ID]
	pos.Original = itemHash
	pos.Fingerprint = itemHash
	pos.Version = item.Version
	pos.Missing = false
	r.Playback.Positions[item.ID] = pos
	if r.Alert == domain.ScheduleChanged && !hasPendingInboxUpdate(r.Playback.Positions) {
		r.Alert = ""
	}
	return run, cmd
}

func (e *Engine) rerunPlaybook(ctx context.Context, state domain.SessionSchedules, r domain.Schedule, c domain.ScheduleChange, intake *domain.IntakeIdentity) error {
	if !state.Enabled || state.Archived || r.State != domain.ScheduleActive || r.Analysis == nil || r.Analysis.Revoked || r.Instruction == nil || r.Spec.BindingID == "" {
		return domain.ErrConflict
	}
	if r.Analysis.Remaining-r.Analysis.Reserved < 1 {
		return domain.ErrConflict
	}
	proj := inboxProject(state, r.Spec.BindingID)
	if proj == nil {
		return domain.ErrForbidden
	}
	prev, err := e.schedules.ScheduleResult(ctx, state.SessionID, r.ID, c.ResultSeq)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return domain.ErrConflict
		}
		return err
	}
	if prev.Object == nil || prev.TargetSessionID == "" || prev.TargetSessionID == state.SessionID || prev.Analysis == nil {
		return domain.ErrConflict
	}
	pos, ok := r.Playback.Positions[prev.Object.ID]
	if !ok || pos.Missing || pos.SessionID != prev.TargetSessionID || (pos.LastResultSeq != 0 && pos.LastResultSeq != prev.Seq) {
		return domain.ErrConflict
	}
	mode, ok := followUpMode(prev, pos)
	if !ok {
		return domain.ErrConflict
	}
	if mode == "update" && (prev.Analysis.Status == "delivered" || prev.Analysis.Status == "uncertain") {
		return domain.ErrConflict
	}

	rows, readErr := e.readInbox(ctx, state, r.Spec.BindingID)
	if readErr != nil {
		return fmt.Errorf("%w: inbox source unavailable", domain.ErrConflict)
	}
	var item domain.InboxItem
	found := false
	for _, row := range rows {
		if row.ID == prev.Object.ID {
			item = row
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("%w: inbox snapshot changed; run check first", domain.ErrConflict)
	}
	itemHash := fingerprint(item)
	if item.Version != c.VersionID || itemHash != pos.Fingerprint || item.Version != pos.Version {
		return fmt.Errorf("%w: inbox snapshot changed; run check first", domain.ErrConflict)
	}
	if mode == "update" && itemHash == pos.Original {
		return domain.ErrConflict
	}

	beforeOwner, err := e.store.GetSession(ctx, state.SessionID)
	if err != nil {
		return err
	}
	beforeTarget, err := e.store.GetSession(ctx, prev.TargetSessionID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return domain.ErrConflict
		}
		return err
	}
	if reason := e.verifyBackgroundTarget(ctx, beforeOwner, beforeTarget, r); reason != "" || r.Playback.Scope != ownerScope(beforeOwner) {
		return domain.ErrConflict
	}
	if followUpPlan(state, r, *proj, beforeTarget, prev.Seq, item.ID, item.Version, itemHash, mode) != c.Plan {
		return domain.ErrConflict
	}

	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	owner, err := e.store.GetSession(ctx, state.SessionID)
	if err != nil {
		return err
	}
	targetSess, err := e.store.GetSession(ctx, prev.TargetSessionID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return domain.ErrConflict
		}
		return err
	}
	if !samePlayOwner(beforeOwner, owner) || !samePlayOwner(beforeTarget, targetSess) ||
		r.Spec.WorkingInbox && targetSess.Analysis != nil ||
		!r.Spec.WorkingInbox && (targetSess.Analysis == nil || *beforeTarget.Analysis != *targetSess.Analysis) {
		return domain.ErrConflict
	}
	if e.analysisBlock(ctx, owner) != "" || e.analysisBlock(ctx, targetSess) != "" {
		return domain.ErrConflict
	}

	var committedRule domain.Schedule
	var committedRun domain.ScheduleRun
	var cmd domain.SubmitInputCmd
	err = e.applyScheduleLocked(ctx, owner.ID, intake, func(latest domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		u := domain.ScheduleUpdate{Enabled: latest.Enabled}
		if latest.Seq != c.ExpectedSeq || !latest.Enabled || latest.Archived || latest.NodeEpoch != state.NodeEpoch || latest.NodeID != state.NodeID {
			return u, domain.ErrConflict
		}
		var curRule domain.Schedule
		hasRule := false
		for _, candidate := range latest.Rules {
			if candidate.ID == r.ID {
				curRule = candidate
				hasRule = true
				break
			}
		}
		if !hasRule || curRule.State != domain.ScheduleActive || curRule.Analysis == nil || curRule.Analysis.Revoked ||
			curRule.Revision != r.Revision || curRule.Playback.Generation != r.Playback.Generation ||
			curRule.Spec != r.Spec || curRule.Instruction == nil || *curRule.Instruction != *r.Instruction {
			return u, domain.ErrConflict
		}
		if curRule.Analysis.Remaining-curRule.Analysis.Reserved < 1 {
			return u, domain.ErrConflict
		}
		curProj := inboxProject(latest, curRule.Spec.BindingID)
		if curProj == nil || curProj.CanonicalPath != proj.CanonicalPath || curProj.Kind != proj.Kind {
			return u, domain.ErrForbidden
		}
		curPos, ok := curRule.Playback.Positions[item.ID]
		if !ok || curPos.Missing || curPos.SessionID != targetSess.ID || (curPos.LastResultSeq != 0 && curPos.LastResultSeq != prev.Seq) ||
			curPos.Fingerprint != itemHash || curPos.Version != item.Version {
			return u, domain.ErrConflict
		}
		run, inputCmd := planBackgroundFollowUp(latest, &curRule, targetSess.ID, item, itemHash, prev.Seq, mode)
		committedRule = curRule
		committedRun = run
		cmd = inputCmd
		u.Rule = &curRule
		u.Runs = []domain.ScheduleRun{run}
		return u, nil
	})
	if err != nil {
		return err
	}
	e.startObservationLocked(ctx, committedRule, committedRun.Result, cmd, proj)
	return nil
}
