package engine

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type projectHeadReader interface {
	ProjectHead(context.Context, domain.ProjectRef) (string, error)
}
type reviewSnapshotReader interface {
	ReviewSnapshot(context.Context, string) (domain.SourceSnapshot, error)
}

func gitTarget(state domain.SessionSchedules, id string) *domain.ProjectRef {
	for _, target := range state.GitTargets {
		if target.BindingID == id {
			return &target.Project
		}
	}
	return nil
}

func sameTarget(before, after domain.SessionSchedules, spec domain.ScheduleSpec) bool {
	if spec.BindingID == "" {
		return hasReviewTarget(before, spec) && hasReviewTarget(after, spec)
	}
	a, b := gitTarget(before, spec.BindingID), gitTarget(after, spec.BindingID)
	return a != nil && b != nil && a.CanonicalPath == b.CanonicalPath && a.Kind == b.Kind
}

func (e *Engine) readSource(ctx context.Context, state domain.SessionSchedules, spec domain.ScheduleSpec) (domain.SourceSnapshot, error) {
	if spec.Discussion != "" {
		if reader, ok := e.forge.(discussionReader); ok && hasReviewTarget(state, spec) {
			return reader.DiscussionSnapshot(ctx, state.Discussions[spec.ReviewURL])
		}
		return domain.SourceSnapshot{}, domain.ErrForbidden
	}
	if spec.BindingID != "" {
		p := gitTarget(state, spec.BindingID)
		if reader, ok := e.workspace.(projectHeadReader); ok && p != nil {
			head, err := reader.ProjectHead(ctx, *p)
			return domain.SourceSnapshot{Head: head}, err
		}
	} else if reader, ok := e.forge.(reviewSnapshotReader); ok && slices.Contains(state.ReviewTargets, spec.ReviewURL) {
		return reader.ReviewSnapshot(ctx, spec.ReviewURL)
	}
	return domain.SourceSnapshot{}, domain.ErrForbidden
}

func (e *Engine) watchLane(spec domain.ScheduleSpec) *scheduleLane {
	if spec.BindingID != "" {
		return e.scheduleLanes["git"]
	}
	return e.scheduleLanes["github"]
}

func (e *Engine) watchCommand(ctx context.Context, id string, c domain.ScheduleChange, intake *domain.IntakeIdentity) error {
	state, err := e.schedules.ScheduleState(ctx, id)
	if err != nil {
		return err
	}
	candidate, err := e.prepareSchedule(ctx, state, c, intake != nil, time.Now())
	if err != nil {
		return err
	}
	return e.watchLane(candidate.Rule.Spec).run(ctx, func() error {
		if c.Action == "check" {
			_, err := e.checkSchedule(ctx, *candidate.Rule, c.ExpectedSeq, intake, true)
			return err
		}
		// Read once before registration. The persisted immediate poll closes the
		// window even when the owner dies immediately after accepting the command.
		before, err := e.schedules.ScheduleState(ctx, id)
		if err != nil {
			return err
		}
		started := time.Now().UTC()
		if _, err = e.prepareSchedule(ctx, before, c, intake != nil, started); err != nil {
			return err
		}
		snap, err := e.readSource(ctx, before, *c.Spec)
		if err != nil {
			return fmt.Errorf("%w: watch source unavailable or incomplete", domain.ErrBadRequest)
		}
		return e.applySchedule(ctx, id, intake, func(current domain.SessionSchedules) (domain.ScheduleUpdate, error) {
			if current.NodeID != before.NodeID || current.NodeEpoch != before.NodeEpoch || !sameTarget(before, current, *c.Spec) {
				return domain.ScheduleUpdate{}, domain.ErrConflict
			}
			change, err := e.registerSchedule(ctx, current, c, intake != nil, started)
			if err != nil {
				return change, err
			}
			w := change.Rule.Watch
			w.InitialHead, w.Head, w.Seen = snap.Head, snap.Head, snap.Published
			if p := gitTarget(current, c.Spec.BindingID); p != nil {
				w.ProjectName = p.Name
			}
			return change, nil
		})
	})
}

func (e *Engine) checkWatch(ctx context.Context, state domain.SessionSchedules, rule domain.Schedule, intake *domain.IntakeIdentity, manual bool) (time.Time, error) {
	if !manual && rule.PollAt.After(time.Now()) {
		return time.Time{}, domain.ErrConflict
	}
	pending := rule.Work != nil && rule.Work.Pending != nil
	if pending {
		if rule.Spec.Discussion == "" {
			return e.continueSchedule(ctx, state, &rule, rule.Work.Pending, intake)
		}
		// Wait locally while busy. Revalidate the open MR before delivery.
		if !manual {
			s, err := e.store.GetSession(ctx, state.SessionID)
			if err != nil {
				return time.Time{}, err
			}
			if s.Status != domain.SessionStatusIdle {
				return time.Now().Add(2 * time.Second), nil
			}
		}
	}
	started := time.Now().UTC()
	snap, err := e.readSource(ctx, state, rule.Spec)
	update := observe(rule, snap, err == nil, started, time.Now().UTC())
	if err == nil && rule.Spec.Discussion != "" {
		if snap.Closed {
			update.Rule.State = domain.ScheduleCompleted
			if pending {
				update.Rule.Work.Pending = nil
			}
			update.Quiet = false
			update.Result = &domain.ScheduleResult{RuleID: rule.ID, ReviewURL: rule.Spec.ReviewURL, Reason: "Обсуждение завершено", StartedAt: &started, Outcome: domain.ScheduleChanged, CheckedAt: time.Now().UTC(), DueAt: started, Head: snap.Head}
			return time.Time{}, e.commitObservation(ctx, state, update, intake)
		}
		if pending {
			rule.Watch.Unavailable = false
			return e.continueSchedule(ctx, state, &rule, rule.Work.Pending, intake)
		}
		if update.Result != nil && rule.Spec.Condition != "" {
			if !e.filterDiscussion(ctx, state, &update, snap) {
				return time.Time{}, e.commitObservation(ctx, state, update, intake)
			}
		}
	}
	if rule.Work != nil && update.Result != nil && update.Result.Outcome == domain.ScheduleChanged {
		return e.continueSchedule(ctx, state, update.Rule, update.Result, intake)
	}
	// A quiet GitHub read may still advance the head or append review IDs.
	// Persist those positions, and always persist an operator's receipt.
	next := update.Rule.Watch
	if !manual && update.Quiet && next.Head == rule.Watch.Head && len(next.Seen) == len(rule.Watch.Seen) {
		return update.Rule.PollAt, nil
	}
	return time.Time{}, e.commitObservation(ctx, state, update, intake)
}

// One decision for a poll, a manual recheck and the first deadline. A negative
// read started before the deadline cannot settle it, even if it finished late.
func observe(rule domain.Schedule, snap domain.SourceSnapshot, available bool, started, finished time.Time) domain.ScheduleUpdate {
	position := *rule.Watch
	rule.Watch = &position
	w := rule.Watch
	wasUnavailable := w.Unavailable
	w.Unavailable = !available
	interval := time.Minute
	if rule.Spec.BindingID != "" {
		interval = 10 * time.Second
	}
	rule.PollAt = finished.Add(interval)
	update := domain.ScheduleUpdate{Enabled: true, Rule: &rule}
	result := domain.ScheduleResult{RuleID: rule.ID, Reason: rule.Spec.Reason, ReviewURL: rule.Spec.ReviewURL, ProjectName: w.ProjectName, StartedAt: &started, CheckedAt: finished, DueAt: started}
	if rule.NextAt != nil {
		result.DueAt = *rule.NextAt
	}
	if !available {
		if !wasUnavailable {
			result.Outcome = domain.ScheduleUnavailable
		}
	} else {
		result.Head = snap.Head
		if rule.Spec.BindingID != "" && snap.Head != w.Head {
			result.Versions = []domain.ScheduleVersion{{ID: snap.Head}}
		}
		for _, v := range snap.Versions {
			if !slices.Contains(w.Seen, v.ID) {
				result.Versions = append(result.Versions, v)
			}
		}
		for _, id := range snap.Published {
			if !slices.Contains(w.Seen, id) {
				w.Seen = append(w.Seen, id)
			}
		}
		w.Head = snap.Head
		switch {
		case len(result.Versions) > 0:
			result.Outcome = domain.ScheduleChanged
		case rule.NextAt != nil && !started.Before(*rule.NextAt):
			result.Outcome = domain.ScheduleUnchanged
		}
		if result.Outcome != "" {
			rule.NextAt = nil
		}
	}
	if rule.NextAt != nil && started.Before(*rule.NextAt) && rule.NextAt.Before(rule.PollAt) {
		rule.PollAt = *rule.NextAt
	}
	if result.Outcome != "" {
		update.Result = &result
	} else {
		update.Quiet = wasUnavailable == w.Unavailable
	}
	return update
}

func (e *Engine) commitObservation(ctx context.Context, state domain.SessionSchedules, u domain.ScheduleUpdate, intake *domain.IntakeIdentity) error {
	return e.applySchedule(ctx, state.SessionID, intake, func(current domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		if current.NodeID != state.NodeID || current.NodeEpoch != state.NodeEpoch || current.Seq != state.Seq || !current.Enabled || current.Archived {
			return domain.ScheduleUpdate{}, domain.ErrConflict
		}
		if !u.Rule.Watch.Unavailable && !sameTarget(state, current, u.Rule.Spec) {
			return domain.ScheduleUpdate{}, domain.ErrConflict
		}
		return u, nil
	})
}
