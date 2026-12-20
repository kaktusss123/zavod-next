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
	ScheduleRequest(context.Context, string, string) (string, error)
	ScheduleState(context.Context, string) (domain.SessionSchedules, error)
	ScheduleResult(context.Context, string, string, int64) (domain.ScheduleResult, error)
	WakeWatches(context.Context) error
	NextSchedule(context.Context, string, map[string]int64) (*domain.Schedule, int64, error)
	UpdateSchedule(context.Context, string, *domain.IntakeIdentity, func(domain.SessionSchedules) (domain.ScheduleUpdate, error)) ([]domain.StreamEvent, error)
}

type reviewChecker interface {
	CheckReview(context.Context, string) (string, bool, error)
}

func (e *Engine) SessionSchedules(ctx context.Context, id string) (domain.SessionSchedules, error) {
	if e.schedules == nil {
		return domain.SessionSchedules{}, domain.ErrUnsupportedCapability
	}
	state, err := e.schedules.SessionSchedules(ctx, id)
	if err == nil {
		e.analysisOffer(ctx, &state)
	}
	return state, err
}

func (e *Engine) SchedulePage(ctx context.Context, id string, before int64) (domain.SessionSchedules, error) {
	if e.schedules == nil {
		return domain.SessionSchedules{}, domain.ErrUnsupportedCapability
	}
	if before <= 0 {
		return domain.SessionSchedules{}, domain.ErrBadRequest
	}
	state, err := e.schedules.SchedulePage(ctx, id, before)
	if err == nil {
		e.analysisOffer(ctx, &state)
	}
	return state, err
}

// OwnSchedules is only for the local bridge. It receives the caller identity
// from the bridge, never a target node or session supplied in tool arguments.
func (e *Engine) OwnSchedules(ctx context.Context, id string, change *domain.ScheduleChange) (domain.SessionSchedules, error) {
	ctx = domain.AgentContext(ctx)
	if change != nil {
		if err := e.changeSchedule(ctx, id, *change, nil); err != nil {
			return domain.SessionSchedules{}, err
		}
	}
	state, err := e.SessionSchedules(ctx, id)
	if err != nil {
		return domain.SessionSchedules{}, err
	}
	if state.Archived {
		return domain.SessionSchedules{}, fmt.Errorf("%w: session is archived; only the operator can unarchive this session and enable schedules via «Поручения» → «Включить поручения»", domain.ErrForbidden)
	}
	// Report effective access for this turn. A read does not opt the session in.
	if state.Unconfigured && e.activeScheduleTurn(id) != "" {
		state.Enabled = true
	}
	if !state.Enabled {
		return domain.SessionSchedules{}, fmt.Errorf("%w: schedules are disabled for this session; only the operator can enable them in the current active session via «Поручения» → «Включить поручения»", domain.ErrForbidden)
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
	if c.WorkingInbox && (c.RuleID == "" || c.Action != "approve_analysis" && c.Action != "rerun_playbook") {
		return domain.ErrBadRequest
	}
	if c.Action == "confirm_analysis_target" {
		return e.confirmReplacement(ctx, id, c, intake)
	}
	if c.Spec != nil && c.Spec.WorkingInbox && (domain.IsLegacySchedulePeer(ctx) || c.Spec.BindingID == "" || c.Spec.PlaybookID == "" || c.Action != "create" && c.Action != "edit") {
		return domain.ErrBadRequest
	}
	if domain.IsLegacyPeer(ctx) || c.Action == "save_playbook" || c.Action == "run_playbook" || c.Action == "rerun_playbook" || c.Playbook != nil || c.PlaybookID != "" || c.PlaybookVersion != 0 || c.Spec != nil && (c.Spec.PlaybookID != "" || c.Spec.PlaybookVersion != 0) || c.RuleID != "" {
		state, err := e.schedules.ScheduleState(ctx, id)
		if err != nil {
			return err
		}
		if domain.IsLegacyPeer(ctx) && (state.Background != nil || len(state.Playbooks) > 0) {
			return domain.ErrUnsupportedCapability
		}
		var selected domain.Schedule
		for _, r := range state.Rules {
			if r.ID == c.RuleID {
				selected = r
				break
			}
		}
		if (selected.Work != nil || selected.Spec.WorkingInbox) && domain.IsLegacySchedulePeer(ctx) && c.Action != "pause" && c.Action != "cancel" {
			return domain.ErrUnsupportedCapability
		}
		// An older tab can echo a valid plan while promising a tool-free Pi run.
		if (c.Action == "approve_analysis" || c.Action == "rerun_playbook") && selected.Spec.WorkingInbox != c.WorkingInbox {
			return domain.ErrConflict
		}
		working := c.Action == "run_agent" || selected.Work != nil
		if c.Action == "save_playbook" || c.Action == "run_playbook" || c.Action == "rerun_playbook" ||
			!working && (selected.Instruction != nil || c.Spec != nil && c.Spec.PlaybookID != "") {
			return e.changePlaybook(ctx, state, selected, c, intake)
		}
		if c.Playbook != nil || c.PlaybookID != "" || c.PlaybookVersion != 0 || c.Spec != nil && (c.Spec.PlaybookID == "") != (c.Spec.PlaybookVersion == 0) {
			return domain.ErrBadRequest
		}
	}
	if c.Action == "approve_analysis" || c.Action == "revoke_analysis" {
		return e.changeAnalysis(ctx, id, c, intake)
	}
	if c.Limit != 0 || c.Plan != "" {
		return domain.ErrBadRequest
	}
	// Older hubs also tag operator commands as agent reads. Only MCP lacks an intake.
	if intake == nil && domain.IsAgent(ctx) && (c.Action == "run_agent" || c.Action == "create" || c.Action == "watch") {
		c.OriginTurn = e.activeScheduleTurn(id)
	}
	if c.Action == "run_agent" && (c.OriginTurn == "" || c.Spec == nil) {
		return domain.ErrForbidden
	}
	if c.Action == "watch" || c.Action == "check" || c.Action == "run_agent" && (c.Spec.ReviewURL != "" || c.Spec.BindingID != "") {
		return e.watchCommand(ctx, id, c, intake)
	}
	return e.applySchedule(ctx, id, intake, func(state domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		return e.registerSchedule(ctx, state, c, intake != nil, time.Now())
	})
}

func (e *Engine) applySchedule(ctx context.Context, id string, intake *domain.IntakeIdentity, transition func(domain.SessionSchedules) (domain.ScheduleUpdate, error)) error {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	return e.applyScheduleLocked(ctx, id, intake, transition)
}

func (e *Engine) applyScheduleLocked(ctx context.Context, id string, intake *domain.IntakeIdentity, transition func(domain.SessionSchedules) (domain.ScheduleUpdate, error)) error {
	if e.isAdmissionClosed() {
		return domain.ErrLaunchSuperseded
	}
	events, err := e.schedules.UpdateSchedule(ctx, id, intake, transition)
	if err != nil {
		return err
	}
	if len(events) != 0 {
		e.publishEventsBySession(events...)
		e.wakeSchedules()
	}
	return nil
}

// publishSessionAndShell broadcasts a contiguous batch of events for one
// session and emits one ShellDelta at its final seq (including a background
// session's live owner summary when present). Preserve the transaction's
// sequence order when one commit updates multiple sessions.
func (e *Engine) publishEventsBySession(events ...domain.StreamEvent) int64 {
	var lastSeq int64
	for len(events) > 0 {
		n := 1
		for n < len(events) && events[n].SessionID == events[0].SessionID {
			n++
		}
		lastSeq = e.publishSessionAndShell(events[:n]...)
		events = events[n:]
	}
	return lastSeq
}

func checkScheduleCapacity(rules []domain.Schedule) error {
	open := 0
	for _, r := range rules {
		if r.State == domain.ScheduleActive || r.State == domain.SchedulePaused || r.Alert != "" {
			open++
		}
	}
	if open >= 32 {
		return &domain.ConflictError{Reason: domain.ConflictReasonScheduleLimit, Message: "at most 32 open schedules or alerts"}
	}
	return nil
}

func scheduleChange(state domain.SessionSchedules, c domain.ScheduleChange, operator bool, now time.Time) (domain.ScheduleUpdate, error) {
	if !operator && state.Unconfigured && c.OriginTurn != "" {
		// An explicit disable always has an access row, including across restarts.
		state.Enabled = true
	}
	runAgent := c.Action == "run_agent"
	if runAgent {
		if operator || c.OriginTurn == "" || c.Spec == nil {
			return domain.ScheduleUpdate{}, domain.ErrForbidden
		}
		c.Action = "create"
		if c.Spec.BindingID != "" || c.Spec.ReviewURL != "" {
			c.Action = "watch"
		}
	}
	update := domain.ScheduleUpdate{Enabled: state.Enabled}
	grant := c.Action == "enable" || c.Action == "disable"
	if !operator && (state.AnalysisOnly || !state.Enabled || state.Archived || grant || c.Action == "dismiss" || c.Action == "ack") {
		return update, domain.ErrForbidden
	}
	if c.ExpectedSeq != state.Seq {
		return update, fmt.Errorf("%w: refresh schedules before changing them", domain.ErrConflict)
	}
	create := c.Action == "create" || c.Action == "watch"
	manualDismiss := c.Action == "dismiss" && c.RuleID == "" && c.ResultSeq > 0 && c.VersionID == ""
	if (create || c.Action == "edit") != (c.Spec != nil) || (grant || create || manualDismiss) != (c.RuleID == "") {
		return update, domain.ErrBadRequest
	}
	if c.Action == "ack" || c.ResultSeq != 0 || c.VersionID != "" {
		validMark := c.Action == "ack" && c.VersionID != "" || c.Action == "dismiss" && c.VersionID == ""
		if c.ResultSeq <= 0 || !validMark {
			return update, domain.ErrBadRequest
		}
		update.Mark = &c
		return update, nil
	}
	if c.Spec != nil && c.Action == "create" && c.Spec.BindingID != "" {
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
	if create {
		if err := checkScheduleCapacity(state.Rules); err != nil {
			return update, err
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
	case "watch":
		if c.Spec.Daily || (c.Spec.BindingID == "") == (c.Spec.ReviewURL == "") {
			return update, domain.ErrBadRequest
		}
		rule.Spec = *c.Spec
		if err := setWatchDeadline(&rule, now); err != nil {
			return update, err
		}
		rule.Watch = &domain.ScheduleWatch{}
	case "check":
		if rule.Watch == nil || rule.State != domain.ScheduleActive {
			return update, domain.ErrConflict
		}
	case "edit", "create":
		if c.Spec.BindingID != rule.Spec.BindingID || c.Spec.WorkingInbox || rule.Work != nil && rule.Work.Pending != nil {
			return update, domain.ErrBadRequest
		}
		if rule.Watch != nil {
			if c.Spec.ReviewURL != rule.Spec.ReviewURL || c.Spec.Daily || rule.Work == nil && (c.Spec.Reason != rule.Spec.Reason || rule.NextAt == nil) {
				return update, domain.ErrConflict
			}
			rule.PollAt = time.Time{}
		}
		if rule.Work != nil && (rule.Spec.ReviewURL != c.Spec.ReviewURL ||
			rule.Spec.PlaybookID != c.Spec.PlaybookID || rule.Spec.PlaybookVersion != c.Spec.PlaybookVersion) {
			return update, domain.ErrConflict
		}
		// Plain reminders keep their alert on the rule. A continuation
		// has an independent unread receipt for each past instruction.
		if rule.Work == nil && rule.Alert != "" && (rule.Spec.Reason != c.Spec.Reason || rule.Spec.ReviewURL != c.Spec.ReviewURL) {
			if !operator {
				return update, fmt.Errorf("%w: operator must dismiss the alert before replacing its subject", domain.ErrForbidden)
			}
			rule.Alert = ""
		}
		old := rule.Spec
		rule.Spec = *c.Spec
		if rule.Watch != nil {
			// Copying the rule to edit its instruction must not re-arm a deadline.
			if rule.NextAt == nil && old.At == rule.Spec.At && old.Zone == rule.Spec.Zone {
				rule.Spec.At, rule.Spec.Zone = "", ""
			}
			if err := setWatchDeadline(&rule, now); err != nil {
				return update, err
			}
			break
		}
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
		rule.PollAt = time.Time{}
	case "cancel":
		if rule.Work != nil {
			rule.Work.Pending = nil
		}
		rule.State = domain.ScheduleCancelled
		rule.NextAt = nil
	case "dismiss":
		if rule.Watch != nil || rule.Work != nil {
			return update, domain.ErrBadRequest
		}
		rule.Alert = ""
	default:
		return update, domain.ErrBadRequest
	}
	if (c.Spec != nil || c.Action == "resume") && rule.Spec.ReviewURL != "" && !slices.Contains(state.ReviewTargets, rule.Spec.ReviewURL) {
		return update, fmt.Errorf("%w: select a manually linked GitHub pull request", domain.ErrForbidden)
	}
	if (c.Spec != nil || c.Action == "resume") && rule.Spec.BindingID != "" && gitTarget(state, rule.Spec.BindingID) == nil {
		return update, domain.ErrForbidden
	}
	if rule.Analysis != nil && (c.Action == "edit" || c.Action == "cancel" || c.Action == "pause") {
		rule.Analysis.Revoked = true
	}
	if runAgent || rule.Work != nil && rule.State == domain.ScheduleActive && (c.Action == "edit" || c.Action == "resume") {
		if runAgent && rule.Spec.PlaybookID != "" && currentBook(state, rule.Spec.PlaybookID, rule.Spec.PlaybookVersion) == nil {
			return update, fmt.Errorf("%w: choose the current instruction version", domain.ErrConflict)
		}
		for _, r := range state.Rules {
			if r.Work != nil && r.ID != rule.ID && r.State == domain.ScheduleActive && workTrigger(r) == workTrigger(rule) {
				return update, fmt.Errorf("%w: this task is already active (%s); no retry needed", domain.ErrConflict, r.ID)
			}
		}
	}
	update.Rule = &rule
	return update, nil
}

func setWatchDeadline(r *domain.Schedule, now time.Time) error {
	if r.Spec.At == "" && r.Spec.Zone == "" {
		r.NextAt = nil
		return r.Spec.ValidateSubject()
	}
	when, err := r.Spec.Next(now)
	if err == nil {
		r.NextAt = &when
	}
	return err
}

// Each lane serializes requests from both the scheduler and interactive callers.
// No source I/O runs in the timer lane or under commitPublishMu.
type scheduleLane struct {
	wake chan struct{}
	busy chan struct{}
}

func newScheduleLanes() map[string]*scheduleLane {
	lanes := map[string]*scheduleLane{}
	for _, name := range []string{"timer", "git", "github"} {
		lanes[name] = &scheduleLane{make(chan struct{}, 1), make(chan struct{}, 1)}
	}
	return lanes
}

func (l *scheduleLane) run(ctx context.Context, f func() error) error {
	select {
	case l.busy <- struct{}{}:
		defer func() { <-l.busy }()
		return f()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Engine) wakeSchedules() {
	for _, lane := range e.scheduleLanes {
		select {
		case lane.wake <- struct{}{}:
		default:
		}
	}
}

func (e *Engine) startSchedules() {
	if e.schedules == nil {
		return
	}
	if err := e.schedules.WakeWatches(e.baseCtx); err != nil {
		e.cfg.Logger.Warn("wake observations", "err", err)
	}
	for name, lane := range e.scheduleLanes {
		if !e.admitWorker() {
			return
		}
		go e.runSchedules(name, lane)
	}
}

func (e *Engine) runSchedules(name string, lane *scheduleLane) {
	defer e.wg.Done()
	ctx := e.baseCtx
	// Only unchanged automatic reads can sleep in memory. The access revision
	// invalidates an old sleep on edits, re-enabling or restoring a session.
	type sleep struct {
		seq   int64
		until time.Time
	}
	idle := make(map[string]sleep)
	for ctx.Err() == nil {
		wait := time.Minute
		sleeping := make(map[string]int64, len(idle))
		for id, check := range idle {
			if left := time.Until(check.until); left > 0 {
				wait = min(wait, left)
				sleeping[id] = check.seq
			} else {
				delete(idle, id)
			}
		}
		rule, seq, err := e.schedules.NextSchedule(ctx, name, sleeping)
		if err == nil && rule != nil {
			wait = min(wait, time.Until(rule.PollAt))
			if wait <= 0 {
				err = lane.run(ctx, func() error {
					next, checkErr := e.checkSchedule(ctx, *rule, seq, nil, false)
					if checkErr == nil && !next.IsZero() {
						idle[rule.ID] = sleep{seq, next}
					}
					return checkErr
				})
				if err == nil || errors.Is(err, domain.ErrConflict) || errors.Is(err, domain.ErrNotFound) {
					continue
				}
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			e.cfg.Logger.Warn("schedule check failed", "err", err)
			wait = 5 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-lane.wake:
		case <-time.After(wait):
		}
	}
}

func (e *Engine) checkSchedule(ctx context.Context, rule domain.Schedule, seq int64, intake *domain.IntakeIdentity, manual bool) (time.Time, error) {
	state, err := e.schedules.ScheduleState(ctx, rule.SessionID)
	if err != nil {
		return time.Time{}, err
	}
	if !state.Enabled || state.Archived || state.Seq != seq {
		return time.Time{}, domain.ErrConflict
	}
	if rule.Watch != nil {
		return e.checkWatch(ctx, state, rule, intake, manual)
	}
	if rule.Spec.PlaybookID != "" {
		// The scheduler's due row lacks the pinned instruction text.
		idx := slices.IndexFunc(state.Rules, func(r domain.Schedule) bool { return r.ID == rule.ID })
		if idx < 0 {
			return time.Time{}, domain.ErrConflict
		}
		rule = state.Rules[idx]
		if rule.Work == nil {
			return time.Time{}, e.runPlaybook(ctx, state, rule, intake, false)
		}
	}
	if rule.Work != nil {
		return e.checkWorkTimer(ctx, state, rule)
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
	return time.Time{}, e.applySchedule(ctx, rule.SessionID, nil, func(current domain.SessionSchedules) (domain.ScheduleUpdate, error) {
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
}
