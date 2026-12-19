package engine

import (
	"context"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// A protected history can be resumed with a replacement Pi only by the
// operator. The model, endpoint and history are not transferable.
func (e *Engine) installedTarget(ctx context.Context, s domain.Session) (domain.AnalysisTarget, error) {
	d, ok := e.drivers[s.Harness].(domain.AnalysisDriver)
	if !ok || s.Analysis == nil || s.Harness != "pi" {
		return domain.AnalysisTarget{}, domain.ErrForbidden
	}
	target, err := d.AnalysisTarget(s)
	if err != nil && s.Analysis.Fresh {
		// A cancelled first write can leave a native ID with no history yet.
		empty, checkErr := e.store.CanReplaceMissingNativeSession(ctx, s.ID, "")
		if fresh, ok := d.(freshAnalysisDriver); ok && checkErr == nil && empty {
			return fresh.NewAnalysisTarget(s)
		}
	}
	return target, err
}

func (e *Engine) compatibleInstallation(ctx context.Context, s domain.Session) error {
	if s.Analysis == nil {
		return nil
	}
	t, err := e.installedTarget(ctx, s)
	if err != nil || t != *s.Analysis {
		return domain.ErrAnalysisTargetChanged
	}
	return nil
}

// Installation identity can change independently of the approved model and history.
func sameAnalysisProfile(saved, current domain.AnalysisTarget) bool {
	saved.Identity = current.Identity
	return saved == current
}

// Only a new installation can be confirmed in the previous conversation.
func analysisIssueReason(reason string, saved, current *domain.AnalysisTarget) string {
	if reason == domain.DeliveryErrorAnalysisTargetChanged && saved != nil && current != nil && !sameAnalysisProfile(*saved, *current) {
		return "analysis_profile_changed"
	}
	return reason
}

func replacementPlan(s domain.SessionSchedules, installed domain.AnalysisTarget) string {
	if s.AnalysisTarget == nil || installed.Identity == "" || installed.Identity == s.AnalysisTarget.Identity {
		return ""
	}
	if !sameAnalysisProfile(*s.AnalysisTarget, installed) {
		return ""
	}
	return fingerprint([]any{"replace-pi", s.NodeID, s.NodeEpoch, s.SessionID, s.AnalysisTarget, installed})
}

func (e *Engine) offerReplacement(ctx context.Context, s domain.Session, state *domain.SessionSchedules) {
	target, err := e.installedTarget(ctx, s)
	switch {
	case err != nil:
		state.AnalysisReason = analysisSetupReason(err)
	case state.AnalysisTarget == nil || *state.AnalysisTarget != target:
		state.AnalysisReason = domain.DeliveryErrorAnalysisTargetChanged
		state.ReplacementPlan = replacementPlan(*state, target)
	}
}

func (e *Engine) confirmReplacement(ctx context.Context, id string, c domain.ScheduleChange, intake *domain.IntakeIdentity) error {
	if intake == nil || domain.IsAgent(ctx) || domain.IsLegacyPeer(ctx) {
		return domain.ErrForbidden
	}
	if c.Plan == "" || c != (domain.ScheduleChange{Action: "confirm_analysis_target", Plan: c.Plan, ExpectedSeq: c.ExpectedSeq}) {
		return domain.ErrBadRequest
	}
	before, err := e.store.GetSession(ctx, id)
	if err != nil {
		return err
	}
	installed, err := e.installedTarget(ctx, before)
	if err != nil {
		return err
	}
	var closed <-chan struct{}
	defer func() { waitForRetirement(ctx, closed) }()
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	current, err := e.store.GetSession(ctx, id)
	if err != nil {
		return err
	}
	if !samePlayOwner(before, current) || e.analysisBlock(ctx, current) != "" {
		return domain.ErrConflict
	}
	err = e.applyScheduleLocked(ctx, id, intake, func(state domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		if state.Seq != c.ExpectedSeq || state.Archived || !state.AnalysisOnly || c.Plan != replacementPlan(state, installed) {
			return domain.ScheduleUpdate{}, domain.ErrConflict
		}
		return domain.ScheduleUpdate{Enabled: state.Enabled, Replacement: &installed}, nil
	})
	if err == nil {
		closed = e.retireForAnalysis(id)
	}
	return err
}
