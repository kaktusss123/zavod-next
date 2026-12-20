package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func fingerprint(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func playPlan(s domain.SessionSchedules, r domain.Schedule, b domain.Playbook, target *domain.AnalysisTarget, scope string) string {
	b.RunPlan = ""
	return fingerprint([]any{"playbook-v1", s.NodeID, s.NodeEpoch, s.SessionID, r.ID, r.Revision, r.Spec, b, target, scope})
}

// Only a new, explicitly approved inbox can open ordinary sessions.
// Old rules always need their original restricted Pi profile.
func (e *Engine) playTarget(owner domain.Session, r domain.Schedule) (*domain.AnalysisTarget, string) {
	if r.Spec.WorkingInbox {
		if owner.Analysis != nil || owner.NativeSessionID == "" || r.Spec.BindingID == "" {
			return nil, "configuration"
		}
		return nil, ""
	}
	t, reason := e.separateTarget(owner)
	return &t, reason
}

func currentBook(s domain.SessionSchedules, id string, version int) *domain.Playbook {
	for _, b := range s.Playbooks {
		if b.ID == id && b.Version == version {
			return &b
		}
	}
	return nil
}

func inboxProject(s domain.SessionSchedules, id string) *domain.ProjectRef {
	for _, p := range s.InboxTargets {
		if p.BindingID == id {
			return &p.Project
		}
	}
	return nil
}

func saveBook(s domain.SessionSchedules, b *domain.Playbook) (domain.ScheduleUpdate, error) {
	u := domain.ScheduleUpdate{Enabled: s.Enabled}
	if b == nil || b.RunPlan != "" || strings.TrimSpace(b.Text) == "" || strings.TrimSpace(b.Name) == "" || utf8.RuneCountInString(b.Name) > 100 || utf8.RuneCountInString(b.Text) > 4000 || strings.ContainsAny(b.Name, "\r\n") || strings.ContainsRune(b.Name+b.Text, 0) {
		return u, domain.ErrBadRequest
	}
	book := *b
	if book.ID == "" && book.Version == 0 {
		if len(s.Playbooks) >= 32 {
			return u, &domain.ConflictError{Reason: domain.ConflictReasonPlaybookLimit, Message: "at most 32 playbooks"}
		}
		book.ID = newID()
	} else if currentBook(s, book.ID, book.Version) == nil {
		return u, domain.ErrConflict
	}
	book.Version++
	book.Name = strings.TrimSpace(book.Name)
	u.Book = &book
	return u, nil
}

func (e *Engine) changePlaybook(ctx context.Context, s domain.SessionSchedules, r domain.Schedule, c domain.ScheduleChange, intake *domain.IntakeIdentity) error {
	operator := intake != nil && !domain.IsAgent(ctx)
	if domain.IsLegacyPeer(ctx) || intake != nil && !operator || !s.SupportsPlaybooks || s.Background != nil && c.Action != "save_playbook" {
		return domain.ErrForbidden
	}
	if !operator {
		if s.Archived || s.AnalysisOnly {
			return domain.ErrForbidden
		}
		if c.Action == "save_playbook" {
			c.OriginTurn = e.activeScheduleTurn(s.SessionID)
			if c.OriginTurn == "" || !s.Enabled && !s.Unconfigured {
				return domain.ErrForbidden
			}
		} else if c.Action != "create" || !s.Enabled {
			return domain.ErrForbidden
		}
	}
	if c.ExpectedSeq != s.Seq {
		return domain.ErrConflict
	}
	if c.VersionID != "" && c.Action != "rerun_playbook" ||
		c.ResultSeq != 0 && c.Action != "dismiss" && c.Action != "rerun_playbook" ||
		c.Limit != 0 && c.Action != "approve_analysis" ||
		c.Plan != "" && c.Action != "approve_analysis" && c.Action != "run_playbook" && c.Action != "rerun_playbook" ||
		(c.Action == "create" || c.Action == "edit") != (c.Spec != nil) ||
		(c.Action == "save_playbook") != (c.Playbook != nil) ||
		c.Action != "run_playbook" && (c.PlaybookID != "" || c.PlaybookVersion != 0) ||
		c.Action == "rerun_playbook" && (c.RuleID == "" || c.ResultSeq <= 0 || c.VersionID == "" || c.Plan == "") {
		return domain.ErrBadRequest
	}
	if s.Archived && c.Action != "cancel" && c.Action != "pause" && c.Action != "revoke_analysis" && c.Action != "dismiss" {
		return domain.ErrConflict
	}
	if (c.Action == "save_playbook" || c.Action == "run_playbook" || c.Action == "create") != (c.RuleID == "") {
		return domain.ErrBadRequest
	}
	if c.RuleID != "" && r.Instruction == nil {
		return domain.ErrConflict
	}
	if c.Action == "check" {
		if r.Spec.BindingID == "" {
			return domain.ErrBadRequest
		}
		return e.runPlaybook(ctx, s, r, intake, true)
	}
	if c.Action == "rerun_playbook" {
		return e.rerunPlaybook(ctx, s, r, c, intake)
	}
	if c.Action == "approve_analysis" || c.Action == "run_playbook" {
		return e.confirmPlaybook(ctx, s, r, c, intake)
	}
	return e.applySchedule(ctx, s.SessionID, intake, func(now domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		u := domain.ScheduleUpdate{Enabled: now.Enabled}
		if now.Seq != s.Seq || now.Archived != s.Archived || now.NodeEpoch != s.NodeEpoch || now.Enabled != s.Enabled {
			return u, domain.ErrConflict
		}
		if c.Action == "save_playbook" {
			if !operator && e.activeScheduleTurn(s.SessionID) != c.OriginTurn {
				return u, domain.ErrConflict
			}
			// Recording the first instruction must not turn the default
			// access of a fresh session into an explicit opt-out.
			now.Enabled = now.Enabled || now.Unconfigured && !domain.IsLegacySchedulePeer(ctx)
			return saveBook(now, c.Playbook)
		}
		if c.Action == "dismiss" {
			if c.ResultSeq > 0 {
				u.Mark = &c
				return u, nil
			}
			if r.Spec.BindingID == "" && r.Alert != "analysis_limit" && r.Alert != "analysis_blocked" {
				return u, domain.ErrBadRequest
			}
			if r.Alert == domain.ScheduleChanged || r.Alert == "analysis_blocked" {
				for id, pos := range r.Playback.Positions {
					pos.UpdateDismissed = pos.Fingerprint != pos.Original
					r.Playback.Positions[id] = pos
				}
			}
			r.Alert = ""
			u.Rule = &r
			return u, nil
		}
		if r.State == domain.ScheduleCancelled || r.State == domain.ScheduleCompleted {
			return u, domain.ErrConflict
		}
		switch c.Action {
		case "create", "edit":
			if !now.Enabled || c.Spec.ReviewURL != "" || !c.Spec.Daily || currentBook(now, c.Spec.PlaybookID, c.Spec.PlaybookVersion) == nil {
				return u, domain.ErrBadRequest
			}
			if _, err := c.Spec.Next(time.Now()); err != nil {
				return u, err
			}
			if c.Spec.BindingID != "" && inboxProject(now, c.Spec.BindingID) == nil {
				return u, domain.ErrForbidden
			}
			if c.Action == "create" {
				if err := checkScheduleCapacity(now.Rules); err != nil {
					return u, err
				}
				r.ID, r.SessionID = newID(), now.SessionID
			} else if c.Spec.BindingID != r.Spec.BindingID || c.Spec.WorkingInbox != r.Spec.WorkingInbox {
				return u, domain.ErrBadRequest
			}
			r.Spec = *c.Spec
		case "pause", "revoke_analysis":
			if r.State != domain.ScheduleActive {
				return u, domain.ErrConflict
			}
		case "cancel":
		default:
			return u, domain.ErrForbidden
		}
		r.State, r.NextAt = domain.SchedulePaused, nil
		if c.Action == "cancel" {
			r.State = domain.ScheduleCancelled
		}
		if r.Analysis != nil {
			r.Analysis.Revoked = true
		}
		u.Rule = &r
		return u, nil
	})
}

func (e *Engine) confirmPlaybook(ctx context.Context, state domain.SessionSchedules, r domain.Schedule, c domain.ScheduleChange, intake *domain.IntakeIdentity) error {
	id := state.SessionID
	manual := c.Action == "run_playbook"
	b := r.Instruction
	if manual {
		b = currentBook(state, c.PlaybookID, c.PlaybookVersion)
	}
	if !manual {
		// The request carries a cumulative ceiling. Renew the existing feed
		// without discarding its per-item conversations or granting more than ten turns.
		maximum := 10
		if r.Spec.BindingID != "" && r.Analysis != nil && !domain.IsLegacySchedulePeer(ctx) {
			maximum += r.Analysis.Limit - r.Analysis.Remaining
		}
		if c.Limit < 1 || c.Limit > maximum {
			return domain.ErrBadRequest
		}
	}
	if b == nil || c.Plan == "" || !manual && (!state.Enabled || r.State != domain.SchedulePaused) {
		return domain.ErrConflict
	}
	before, err := e.store.GetSession(ctx, id)
	if err != nil {
		return err
	}
	if state.Background != nil {
		return domain.ErrForbidden
	}
	target, reason := e.playTarget(before, r)
	scope := ownerScope(before)
	if reason != "" || playPlan(state, r, *b, target, scope) != c.Plan {
		return domain.ErrConflict
	}
	if err := e.compatibleInstallation(ctx, before); err != nil {
		return err
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	owner, err := e.store.GetSession(ctx, id)
	if err != nil {
		return err
	}
	if !samePlayOwner(before, owner) || e.analysisBlock(ctx, owner) != "" || target != nil && e.checkTargetLocked(ctx, r.Playback.SessionID, *target) != "" {
		return domain.ErrConflict
	}
	r.Playback.Scope = scope
	r.Playback.Target = target
	var cmd domain.SubmitInputCmd
	var result domain.ScheduleResult
	err = e.applyScheduleLocked(ctx, id, intake, func(s domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		u := domain.ScheduleUpdate{Enabled: s.Enabled}
		if s.Seq != c.ExpectedSeq || s.Archived || s.NodeEpoch != state.NodeEpoch || s.Enabled != state.Enabled {
			return u, domain.ErrConflict
		}
		if manual {
			r.SessionID = id
			r.Instruction = b
			r.Spec = domain.ScheduleSpec{PlaybookID: b.ID, PlaybookVersion: b.Version, Reason: b.Name}
			create := analysisDestination(owner, &r, *target)
			run, input := newPlayRun(s, r, r.Playback.SessionID, nil, "manual", time.Now())
			run.Create, run.Target = create, target
			result, cmd = run.Result, input
			u.Runs = []domain.ScheduleRun{run}
			return u, nil
		}
		if r.Spec.BindingID != "" && inboxProject(s, r.Spec.BindingID) == nil {
			return u, domain.ErrForbidden
		}
		used := 0
		if r.Analysis != nil {
			if r.Analysis.Reserved != 0 {
				return u, domain.ErrConflict
			}
			used = r.Analysis.Limit - r.Analysis.Remaining
		}
		if c.Limit <= used || c.Limit < len(r.Playback.Positions) {
			return u, domain.ErrConflict
		}
		next, err := r.Spec.Next(time.Now())
		if err != nil {
			return u, err
		}
		r.State, r.NextAt = domain.ScheduleActive, &next
		if r.Alert == "analysis_limit" || r.Alert == "analysis_blocked" {
			r.Alert = ""
		}
		r.Analysis = &domain.AnalysisGrant{Limit: c.Limit, Remaining: c.Limit - used, Plan: c.Plan}
		r.Playback.Generation = newID()
		u.Rule = &r
		return u, nil
	})
	if err != nil {
		return err
	}
	if manual {
		e.startObservationLocked(ctx, r, result, cmd, nil)
	}
	return nil
}

func samePlayOwner(a, b domain.Session) bool {
	return ownerScope(a) == ownerScope(b)
}
