package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type scheduleStore interface {
	domain.ScheduleReader
	NextSchedule(context.Context) (*domain.Schedule, int64, error)
	UpdateSchedule(context.Context, string, *domain.IntakeIdentity, func(domain.SessionSchedules) (domain.ScheduleUpdate, error)) (domain.StreamEvent, error)
}

type reviewChecker interface {
	CheckReview(context.Context, string) (string, bool, error)
}

func (e *Engine) SessionSchedules(ctx context.Context, id string) (domain.SessionSchedules, error) {
	if e.schedules == nil {
		return domain.SessionSchedules{}, domain.ErrUnsupportedCapability
	}
	return e.schedules.SessionSchedules(ctx, id)
}

// OwnSchedules is only for the local bridge. It receives the caller identity
// from the bridge, never a target node or session supplied in tool arguments.
func (e *Engine) OwnSchedules(ctx context.Context, id string, change *domain.ScheduleChange) (domain.SessionSchedules, error) {
	if change != nil {
		if err := e.changeSchedule(ctx, id, *change, nil); err != nil {
			return domain.SessionSchedules{}, err
		}
	}
	state, err := e.SessionSchedules(ctx, id)
	if err != nil {
		return domain.SessionSchedules{}, err
	}
	if !state.Enabled || state.Archived {
		return domain.SessionSchedules{}, fmt.Errorf("%w: operator must enable notifications in the active session", domain.ErrForbidden)
	}
	return state, nil
}

func (e *Engine) changeSchedule(ctx context.Context, id string, c domain.ScheduleChange, intake *domain.IntakeIdentity) error {
	if id == "" {
		return domain.ErrBadRequest
	}
	if e.schedules == nil {
		return domain.ErrUnsupportedCapability
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	if e.isAdmissionClosed() {
		return domain.ErrLaunchSuperseded
	}
	ev, err := e.schedules.UpdateSchedule(ctx, id, intake, func(state domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		return scheduleChange(state, c, intake != nil, time.Now())
	})
	if err != nil {
		return err
	}
	e.publishSessionAndShell(ev)
	select {
	case e.scheduleChanged <- struct{}{}:
	default:
	}
	return nil
}

func scheduleChange(state domain.SessionSchedules, c domain.ScheduleChange, operator bool, now time.Time) (domain.ScheduleUpdate, error) {
	update := domain.ScheduleUpdate{Enabled: state.Enabled}
	grant := c.Action == "enable" || c.Action == "disable"
	if !operator && (!state.Enabled || state.Archived || grant || c.Action == "dismiss") {
		return update, domain.ErrForbidden
	}
	if c.ExpectedSeq != state.Seq {
		return update, fmt.Errorf("%w: refresh schedules before changing them", domain.ErrConflict)
	}
	if (c.Action == "create" || c.Action == "edit") != (c.Spec != nil) || (grant || c.Action == "create") != (c.RuleID == "") {
		return update, domain.ErrBadRequest
	}
	if grant {
		if c.Action == "enable" && state.Archived {
			return update, domain.ErrConflict
		}
		update.Enabled = c.Action == "enable"
		return update, nil
	}
	if (!state.Enabled || state.Archived) && c.Action != "cancel" && c.Action != "pause" && c.Action != "dismiss" {
		return update, domain.ErrForbidden
	}
	rule := domain.Schedule{ID: newID(), SessionID: state.SessionID, State: domain.ScheduleActive}
	if c.Action == "create" {
		open := 0
		for _, r := range state.Rules {
			if r.State == domain.ScheduleActive || r.State == domain.SchedulePaused || r.Alert != "" {
				open++
			}
		}
		if open >= 32 {
			return update, fmt.Errorf("%w: at most 32 open schedules or alerts", domain.ErrConflict)
		}
	} else {
		idx := slices.IndexFunc(state.Rules, func(r domain.Schedule) bool { return r.ID == c.RuleID })
		if idx < 0 {
			return update, domain.ErrNotFound
		}
		rule = state.Rules[idx]
		if c.Action != "dismiss" && (rule.State == domain.ScheduleCancelled || rule.State == domain.ScheduleCompleted) {
			return update, domain.ErrConflict
		}
	}
	switch c.Action {
	case "edit", "create":
		// An agent may adjust timing, but replacing the subject would also
		// acknowledge an operator's outstanding alert.
		if rule.Alert != "" && (rule.Spec.Reason != c.Spec.Reason || rule.Spec.ReviewURL != c.Spec.ReviewURL) {
			if !operator {
				return update, fmt.Errorf("%w: operator must dismiss the alert before replacing its subject", domain.ErrForbidden)
			}
			rule.Alert = ""
		}
		rule.Spec = *c.Spec
		when, err := rule.Spec.Next(now)
		if err != nil {
			return update, err
		}
		rule.NextAt = &when
	case "pause":
		if rule.State != domain.ScheduleActive {
			return update, domain.ErrConflict
		}
		rule.State = domain.SchedulePaused
	case "resume":
		if rule.State != domain.SchedulePaused {
			return update, domain.ErrConflict
		}
		rule.State = domain.ScheduleActive
	case "cancel":
		rule.State = domain.ScheduleCancelled
		rule.NextAt = nil
	case "dismiss":
		rule.Alert = ""
	default:
		return update, domain.ErrBadRequest
	}
	if (c.Spec != nil || c.Action == "resume") && rule.Spec.ReviewURL != "" && !slices.Contains(state.ReviewTargets, rule.Spec.ReviewURL) {
		return update, fmt.Errorf("%w: select a manually linked GitHub pull request", domain.ErrForbidden)
	}
	update.Rule = &rule
	return update, nil
}

// A single owner loop serializes checks, including two rules for the same PR.
// No CLI session, queue entry or model call is involved.
func (e *Engine) startSchedules() {
	if e.schedules == nil || !e.admitWorker() {
		return
	}
	go func() {
		defer e.wg.Done()
		for e.baseCtx.Err() == nil {
			rule, seq, err := e.schedules.NextSchedule(e.baseCtx)
			wait := time.Minute
			if err == nil && rule != nil {
				wait = min(wait, time.Until(*rule.NextAt))
				if wait <= 0 {
					err = e.checkSchedule(e.baseCtx, *rule, seq)
					if err == nil || errors.Is(err, domain.ErrConflict) || errors.Is(err, domain.ErrNotFound) {
						continue
					}
				}
			}
			if err != nil {
				if e.baseCtx.Err() != nil {
					return
				}
				e.cfg.Logger.Warn("schedule check failed", "err", err)
				wait = 5 * time.Second
			}
			select {
			case <-e.baseCtx.Done():
				return
			case <-e.scheduleChanged:
			case <-time.After(wait):
			}
		}
	}()
}

func (e *Engine) checkSchedule(ctx context.Context, rule domain.Schedule, seq int64) error {
	state, err := e.SessionSchedules(ctx, rule.SessionID)
	if err != nil {
		return err
	}
	if !state.Enabled || state.Archived || state.Seq != seq {
		return domain.ErrConflict
	}
	result := domain.ScheduleResult{RuleID: rule.ID, Reason: rule.Spec.Reason, ReviewURL: rule.Spec.ReviewURL, DueAt: *rule.NextAt, Outcome: domain.ScheduleReminder}
	if target := rule.Spec.ReviewURL; target != "" {
		result.Outcome = domain.ScheduleUnavailable
		if checker, ok := e.forge.(reviewChecker); ok && slices.Contains(state.ReviewTargets, target) {
			head, present, checkErr := checker.CheckReview(ctx, target)
			if checkErr == nil {
				result.Head = head
				result.Outcome = domain.ScheduleMissing
				if present {
					result.Outcome = domain.ScheduleReviewed
				}
			}
		}
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	if e.isAdmissionClosed() {
		return domain.ErrLaunchSuperseded
	}
	ev, err := e.schedules.UpdateSchedule(ctx, rule.SessionID, nil, func(current domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		if !current.Enabled || current.Archived || current.Seq != seq || current.NodeEpoch != state.NodeEpoch || current.NodeID != state.NodeID {
			return domain.ScheduleUpdate{}, domain.ErrConflict
		}
		if result.ReviewURL != "" && !slices.Contains(current.ReviewTargets, result.ReviewURL) {
			result.Outcome, result.Head = domain.ScheduleUnavailable, ""
		}
		result.CheckedAt = time.Now().UTC()
		if result.CheckedAt.Before(result.DueAt) {
			return domain.ScheduleUpdate{}, domain.ErrConflict
		}
		if rule.Spec.Daily {
			next, err := rule.Spec.Next(result.CheckedAt)
			if err != nil {
				return domain.ScheduleUpdate{}, err
			}
			rule.NextAt = &next
		} else {
			rule.NextAt = nil
			rule.State = domain.ScheduleCompleted
		}
		rule.Alert = ""
		if result.Outcome != domain.ScheduleReviewed {
			rule.Alert = result.Outcome
		}
		return domain.ScheduleUpdate{Enabled: true, Rule: &rule, Result: &result}, nil
	})
	if err != nil {
		return err
	}
	e.publishSessionAndShell(ev)
	return nil
}
