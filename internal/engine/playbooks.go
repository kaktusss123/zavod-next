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

// Previously a check could launch at most two items in total. An old
// approval must not silently opt into spending the entire remaining budget.
func inboxScope(s domain.Session) string {
	return fingerprint([]string{"drain-inbox", ownerScope(s)})
}

func playPlan(s domain.SessionSchedules, r domain.Schedule, b domain.Playbook, scope string) string {
	return fingerprint([]any{"playbook-v1", s.NodeID, s.NodeEpoch, s.SessionID, r.ID, r.Revision, r.Spec, b, scope})
}

// An inbox approval covers the source, instruction revision and the
// current session profile. Re-read that profile at approval and delivery.
func (e *Engine) offerInbox(ctx context.Context, state *domain.SessionSchedules) {
	if state.Archived || state.Background != nil || domain.IsAgent(ctx) || len(state.Playbooks) == 0 {
		return
	}
	s, err := e.store.GetSession(ctx, state.SessionID)
	if err != nil || s.NativeSessionID == "" {
		return
	}
	scope := inboxScope(s)
	for i, r := range state.Rules {
		if !state.Enabled || !r.IsInbox() || r.Instruction == nil {
			continue
		}
		if r.State == domain.SchedulePaused && inboxProject(*state, r.Spec.BindingID) != nil {
			state.Rules[i].ApprovalPlan = playPlan(*state, r, *r.Instruction, scope)
		} else if r.State == domain.ScheduleActive && r.Playback.Scope != scope {
			state.Rules[i].GrantChanged = true
		}
	}
	e.offerBackgroundFollowUps(ctx, state, s)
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
	if b == nil || strings.TrimSpace(b.Text) == "" || strings.TrimSpace(b.Name) == "" || utf8.RuneCountInString(b.Name) > 100 || utf8.RuneCountInString(b.Text) > 4000 || strings.ContainsAny(b.Name, "\r\n") || strings.ContainsRune(b.Name+b.Text, 0) {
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
	if intake != nil && !operator || s.Background != nil && c.Action != "save_playbook" {
		return domain.ErrForbidden
	}
	if !operator {
		if s.Archived {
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
	if c.VersionID != "" && c.Action != "rerun_inbox" ||
		c.ResultSeq != 0 && c.Action != "dismiss" && c.Action != "rerun_inbox" ||
		c.Limit != 0 && c.Action != "approve_inbox" ||
		c.Plan != "" && c.Action != "approve_inbox" && c.Action != "rerun_inbox" ||
		(c.Action == "create" || c.Action == "edit") != (c.Spec != nil) ||
		(c.Action == "save_playbook") != (c.Playbook != nil) ||
		c.Action == "rerun_inbox" && (c.RuleID == "" || c.ResultSeq <= 0 || c.VersionID == "" || c.Plan == "") {
		return domain.ErrBadRequest
	}
	if s.Archived && c.Action != "cancel" && c.Action != "pause" && c.Action != "dismiss" {
		return domain.ErrConflict
	}
	if (c.Action == "save_playbook" || c.Action == "create") != (c.RuleID == "") {
		return domain.ErrBadRequest
	}
	if c.RuleID != "" && (!r.IsInbox() || r.Instruction == nil) {
		return domain.ErrConflict
	}
	if c.Action == "check" {
		_, err := e.runPlaybook(ctx, s, r, intake)
		return err
	}
	if c.Action == "rerun_inbox" {
		return e.rerunPlaybook(ctx, s, r, c, intake)
	}
	if c.Action == "approve_inbox" {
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
			now.Enabled = now.Enabled || now.Unconfigured
			return saveBook(now, c.Playbook)
		}
		if c.Action == "dismiss" {
			if c.ResultSeq > 0 {
				u.Mark = &c
				return u, nil
			}
			if r.Alert == domain.ScheduleChanged || r.Alert == "inbox_blocked" {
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
			if inboxProject(now, c.Spec.BindingID) == nil {
				return u, domain.ErrForbidden
			}
			if c.Action == "create" {
				if err := checkScheduleCapacity(now.Rules); err != nil {
					return u, err
				}
				r.ID, r.SessionID = newID(), now.SessionID
			} else if c.Spec.BindingID != r.Spec.BindingID {
				return u, domain.ErrBadRequest
			}
			r.Spec = *c.Spec
		case "pause":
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
		if r.Grant != nil {
			r.Grant.Revoked = true
		}
		u.Rule = &r
		return u, nil
	})
}

func (e *Engine) confirmPlaybook(ctx context.Context, state domain.SessionSchedules, r domain.Schedule, c domain.ScheduleChange, intake *domain.IntakeIdentity) error {
	if r.Instruction == nil || c.Plan == "" || !state.Enabled || r.State != domain.SchedulePaused {
		return domain.ErrConflict
	}
	// Renew a cumulative ceiling without losing the positions of prior items.
	used := 0
	if r.Grant != nil {
		if r.Grant.Reserved != 0 {
			return domain.ErrConflict
		}
		used = r.Grant.Limit - r.Grant.Remaining
	}
	if c.Limit <= used || c.Limit-used > 10 || c.Limit < len(r.Playback.Positions) {
		return domain.ErrBadRequest
	}
	id := state.SessionID
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	owner, err := e.store.GetSession(ctx, id)
	if err != nil {
		return err
	}
	scope := inboxScope(owner)
	if owner.NativeSessionID == "" || playPlan(state, r, *r.Instruction, scope) != c.Plan || e.scheduleBlock(ctx, owner) != "" {
		return domain.ErrConflict
	}
	r.Playback.Scope = scope
	return e.applyScheduleLocked(ctx, id, intake, func(s domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		u := domain.ScheduleUpdate{Enabled: s.Enabled}
		if s.Seq != c.ExpectedSeq || s.Archived || s.NodeEpoch != state.NodeEpoch || s.Enabled != state.Enabled {
			return u, domain.ErrConflict
		}
		if inboxProject(s, r.Spec.BindingID) == nil {
			return u, domain.ErrForbidden
		}
		next, err := r.Spec.Next(time.Now())
		if err != nil {
			return u, err
		}
		r.State, r.NextAt = domain.ScheduleActive, &next
		if r.Alert == "inbox_limit" || r.Alert == "inbox_blocked" {
			r.Alert = ""
		}
		r.Grant = &domain.InboxGrant{Limit: c.Limit, Remaining: c.Limit - used}
		r.Playback.Generation = newID()
		u.Rule = &r
		return u, nil
	})
}

func samePlayOwner(a, b domain.Session) bool {
	return ownerScope(a) == ownerScope(b)
}
