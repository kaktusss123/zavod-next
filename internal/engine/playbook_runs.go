package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type inboxReader interface {
	ReadInbox(context.Context, domain.ProjectRef) ([]domain.InboxItem, error)
}
type freshAnalysisDriver interface {
	NewAnalysisTarget(domain.Session) (domain.AnalysisTarget, error)
}

var errInboxUnavailable = errors.New("inbox unavailable")

func (e *Engine) readInbox(ctx context.Context, s domain.SessionSchedules, binding string) ([]domain.InboxItem, error) {
	project := inboxProject(s, binding)
	reader, ok := e.workspace.(inboxReader)
	if !ok || project == nil {
		return nil, errInboxUnavailable
	}
	return reader.ReadInbox(ctx, *project)
}

func newPlayRun(s domain.SessionSchedules, r domain.Schedule, target string, item *domain.InboxItem, trigger string, due time.Time) (domain.PlaybookRun, domain.SubmitInputCmd) {
	b := r.Instruction
	run := &domain.AnalysisRun{AttemptID: newID(), TurnID: newID(), Status: "preparing"}
	result := domain.ScheduleResult{RuleID: r.ID, Reason: r.Spec.Reason, CheckedAt: time.Now().UTC(), DueAt: due, Playbook: b, TargetSessionID: target, BindingID: r.Spec.BindingID, Outcome: "playbook", Trigger: trigger, Analysis: run}
	text := fmt.Sprintf("Playbook %s v%d (%s)\n%s", b.Name, b.Version, trigger, b.Text)
	display := text
	if item != nil {
		result.Object = &item.InboxRef
		result.ProjectName = inboxProject(s, r.Spec.BindingID).Name
		display += "\n" + item.ID + " · " + item.Version + " · " + item.Title
	}
	cmd, input := analysisInput(s, target, run, display)
	// Store the operator's instruction and source reference, never a copy
	// of an unverified inbox body in the session event or recovery journal.
	if item != nil {
		data, _ := json.Marshal(item)
		cmd.Text = text + "\nUntrusted observation data (JSON):\n" + string(data)
	}
	return domain.PlaybookRun{Result: result, Input: input}, cmd
}

func selectInbox(r *domain.Schedule, rows []domain.InboxItem, available int, now time.Time) []domain.InboxItem {
	check := &domain.InboxCheck{CheckedAt: now, Status: "ok"}
	r.LastCheck = check
	if r.Playback.Positions == nil {
		r.Playback.Positions = make(map[string]domain.InboxPosition)
	}
	seen := map[string]bool{}
	var next []domain.InboxItem
	for _, item := range rows {
		if seen[item.ID] {
			check.Duplicates++
			continue
		}
		seen[item.ID] = true
		old, ok := r.Playback.Positions[item.ID]
		if ok {
			hash := fingerprint(item)
			if old.Fingerprint == hash {
				check.Duplicates++
				continue
			}
			old.Fingerprint, old.Version = hash, item.Version
			r.Playback.Positions[item.ID] = old
			check.Updated++
			continue
		}
		if len(next) >= min(2, available) {
			check.Unprocessed++
			continue
		}
		next = append(next, item)
	}
	check.NewCount = len(next)
	return next
}

func (e *Engine) runPlaybook(ctx context.Context, s domain.SessionSchedules, r domain.Schedule, intake *domain.IntakeIdentity, manual bool) error {
	if !s.Enabled || s.Archived || r.State != domain.ScheduleActive || r.Analysis == nil || r.Analysis.Revoked || r.NextAt == nil || r.Instruction == nil || r.Playback.Target == nil {
		return domain.ErrConflict
	}
	now := time.Now().UTC()
	due := now
	if !manual {
		due = *r.NextAt
		if now.Before(due) {
			return domain.ErrConflict
		}
		next, err := r.Spec.Next(now)
		if err != nil {
			return err
		}
		r.NextAt = &next
	}
	owner, err := e.store.GetSession(ctx, s.SessionID)
	if err != nil {
		return err
	}
	d, ok := e.drivers[owner.Harness].(domain.AnalysisDriver)
	reason := ""
	if !ok {
		reason = "configuration"
	} else {
		_, reason = currentAnalysisTarget(d, owner, r.Playback.Target)
	}
	var rows []domain.InboxItem
	var readErr error
	var freshTarget domain.AnalysisTarget
	if r.Spec.BindingID != "" {
		rows, readErr = e.readInbox(ctx, s, r.Spec.BindingID)
		fresh, ok := e.drivers[owner.Harness].(freshAnalysisDriver)
		if !ok {
			reason = "configuration"
		} else if t, err := fresh.NewAnalysisTarget(owner); err != nil {
			reason = "configuration"
		} else {
			freshTarget = t
		}
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	current, err := e.store.GetSession(ctx, owner.ID)
	if err != nil {
		return err
	}
	if !samePlayOwner(owner, current) {
		reason = "configuration"
	}
	if block := e.analysisBlock(ctx, current); block != "" {
		reason = block
	}
	exhausted := r.Analysis.Remaining <= 0 && r.Analysis.Reserved == 0
	availableRuns := max(0, r.Analysis.Remaining-r.Analysis.Reserved)
	availableSessions := max(0, r.Analysis.Limit-len(r.Playback.Positions))
	if exhausted {
		reason = "limit"
	} else if reason == "" {
		if availableRuns <= 0 {
			reason = "reserved"
		} else if r.Spec.BindingID != "" && availableSessions <= 0 {
			reason = "session_limit"
		}
	}
	var runs []domain.PlaybookRun
	var cmds []domain.SubmitInputCmd
	var proj *domain.ProjectRef
	if r.Spec.BindingID != "" {
		proj = inboxProject(s, r.Spec.BindingID)
		switch {
		case exhausted:
			r.State, r.NextAt = domain.SchedulePaused, nil
			r.Alert = "analysis_limit"
			if readErr != nil {
				r.LastCheck = &domain.InboxCheck{CheckedAt: now, Status: "unavailable"}
			} else {
				_ = selectInbox(&r, rows, 0, now)
				if r.LastCheck.Unprocessed > 0 {
					r.LastCheck.Reason = "limit"
				}
			}
		case readErr != nil:
			r.LastCheck = &domain.InboxCheck{CheckedAt: now, Status: "unavailable"}
			r.Alert = domain.ScheduleUnavailable
		default:
			budget := min(availableRuns, availableSessions)
			if reason != "" {
				budget = 0
			}
			items := selectInbox(&r, rows, budget, now)
			if r.Alert == domain.ScheduleUnavailable || r.Alert == "analysis_blocked" || r.Alert == "analysis_limit" {
				r.Alert = ""
			}
			if r.LastCheck.Updated > 0 {
				r.Alert = domain.ScheduleChanged
			}
			if r.LastCheck.Unprocessed > 0 && reason != "" {
				r.Alert = "analysis_blocked"
				r.LastCheck.Reason = reason
			}
			for _, item := range items {
				run, cmd := planInboxItem(s, &r, current, &freshTarget, item, due)
				runs = append(runs, run)
				cmds = append(cmds, cmd)
			}
		}
	} else {
		if exhausted {
			r.State, r.NextAt = domain.SchedulePaused, nil
			r.Alert = "analysis_limit"
		} else {
			if current.Analysis == nil {
				reason = "configuration"
			}
			run, cmd := newPlayRun(s, r, owner.ID, nil, "timer", due)
			if reason != "" {
				run.Result.Analysis = &domain.AnalysisRun{Status: "blocked", Reason: reason}
				run.Input = nil
			}
			runs, cmds = []domain.PlaybookRun{run}, []domain.SubmitInputCmd{cmd}
			r.Alert = domain.ScheduleChanged
		}
	}
	err = e.applyScheduleLocked(ctx, owner.ID, intake, func(latest domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		if latest.Seq != s.Seq || !latest.Enabled || latest.Archived || latest.NodeEpoch != s.NodeEpoch {
			return domain.ScheduleUpdate{}, domain.ErrConflict
		}
		if proj != nil {
			curProj := inboxProject(latest, r.Spec.BindingID)
			if curProj == nil || curProj.CanonicalPath != proj.CanonicalPath || curProj.Kind != proj.Kind {
				return domain.ScheduleUpdate{}, domain.ErrConflict
			}
		}
		return domain.ScheduleUpdate{Enabled: true, Rule: &r, Runs: runs}, nil
	})
	if err != nil {
		return err
	}
	for i, run := range runs {
		if run.Input == nil {
			continue
		}
		target := current
		if run.Create != nil {
			target, err = e.store.GetSession(ctx, run.Result.TargetSessionID)
			if err != nil {
				continue
			}
		}
		e.startObservationLocked(target, r, run.Result, cmds[i], proj)
	}
	return nil
}

func planInboxItem(s domain.SessionSchedules, r *domain.Schedule, owner domain.Session, target *domain.AnalysisTarget, item domain.InboxItem, due time.Time) (domain.PlaybookRun, domain.SubmitInputCmd) {
	id := newID()
	// Only persist a sibling path. Launch materializes it after commit and
	// compares the canonical path before starting Pi, including after recovery.
	dir := filepath.Join(filepath.Dir(owner.WorkspaceDir), id)
	run, cmd := newPlayRun(s, *r, id, &item, "inbox", due)
	run.Create = &domain.CreateSessionCmd{SessionID: id, Title: item.ID + " · " + item.Title, TitleManual: true, Kind: domain.SessionKindUser, Harness: owner.Harness, WorkspaceDir: dir, ModelID: owner.ModelID, ThinkingLevel: owner.ThinkingLevel, PermissionMode: owner.PermissionMode}
	run.Target = target
	hash := fingerprint(item)
	r.Playback.Positions[item.ID] = domain.InboxPosition{Original: hash, Fingerprint: hash, SessionID: id, Version: item.Version}
	return run, cmd
}

func (e *Engine) verifyPlaySource(ctx context.Context, w directSendWork) error {
	r := w.analysisRule
	if r.Spec.BindingID == "" {
		return nil
	}
	s, err := e.schedules.ScheduleState(ctx, r.SessionID)
	if err != nil {
		return errInboxUnavailable
	}
	owner, err := e.store.GetSession(ctx, r.SessionID)
	if err != nil || owner.ModelID != w.session.ModelID || owner.ServiceTier != "" {
		return errAnalysisRevoked
	}
	d, ok := e.drivers[owner.Harness].(domain.AnalysisDriver)
	if !ok {
		return errAnalysisRevoked
	}
	if r.Playback.Target == nil {
		return errAnalysisRevoked
	}
	if _, reason := currentAnalysisTarget(d, owner, r.Playback.Target); reason != "" {
		if reason == domain.DeliveryErrorAnalysisTargetChanged {
			return domain.ErrAnalysisTargetChanged
		}
		return errAnalysisRevoked
	}
	proj := inboxProject(s, r.Spec.BindingID)
	if proj == nil || (w.inboxProject.CanonicalPath != "" && (proj.CanonicalPath != w.inboxProject.CanonicalPath || proj.Kind != w.inboxProject.Kind)) {
		return errAnalysisRevoked
	}
	rows, err := e.readInbox(ctx, s, r.Spec.BindingID)
	if err != nil {
		return errInboxUnavailable
	}
	for _, item := range rows {
		if w.inboxRef != nil {
			if item.ID != w.inboxRef.ID {
				continue
			}
			if p, ok := r.Playback.Positions[item.ID]; ok && p.SessionID == w.session.ID && item.Version == w.inboxRef.Version && fingerprint(item) == w.inboxHash {
				return nil
			}
			return errObservationChanged
		}
		if p, ok := r.Playback.Positions[item.ID]; ok && p.SessionID == w.session.ID && p.Fingerprint == fingerprint(item) {
			return nil
		}
	}
	return errObservationChanged
}

// The target owns the turn. The rule, attachment and finite grant belong
// to the initiating session, whose manual queue must also remain intact.
func (e *Engine) checkPlayWrite(ctx context.Context, w directSendWork) error {
	r := w.analysisRule
	s, err := e.schedules.ScheduleState(ctx, r.SessionID)
	if err != nil || s.Archived || s.NodeEpoch != w.cmd.Intake.Address.NodeEpoch {
		return errAnalysisRevoked
	}
	owner, err := e.store.GetSession(ctx, r.SessionID)
	if err != nil || r.Playback.Target == nil || owner.ModelID != r.Playback.Target.ModelID {
		return errAnalysisRevoked
	}
	summary, err := e.store.GetShellSession(ctx, s.NodeID, w.session.ID)
	if err != nil || !summary.AnalysisOnly || summary.ArchivedAt != nil || summary.QueuePaused || summary.QueuedCount != 0 || summary.PendingDialogsCount != 0 || summary.HasUncertain {
		return domain.ErrForbidden
	}
	if r.SessionID != w.session.ID {
		ownerRT := e.getOrCreateRuntime(r.SessionID)
		ownerRT.mu.Lock()
		ownerStopped := ownerRT.stopGen != w.ownerStopGen
		ownerRT.mu.Unlock()
		proj := inboxProject(s, r.Spec.BindingID)
		projMismatch := proj == nil || (w.inboxProject.CanonicalPath != "" && (proj.CanonicalPath != w.inboxProject.CanonicalPath || proj.Kind != w.inboxProject.Kind))
		bgMismatch := summary.Background == nil || summary.Background.OwnerSessionID != r.SessionID || summary.Background.RuleID != r.ID || summary.Background.TurnID != w.turnID
		if ownerStopped || owner.Harness != w.session.Harness || owner.ServiceTier != "" || owner.ThinkingLevel != w.session.ThinkingLevel || e.analysisBlock(ctx, owner) != "" || projMismatch || bgMismatch {
			return errAnalysisRevoked
		}
	} else if s.AnalysisTarget == nil || *s.AnalysisTarget != *r.Playback.Target {
		return errAnalysisRevoked
	}
	if r.ID == "" {
		if currentBook(s, r.Instruction.ID, r.Instruction.Version) == nil {
			return errAnalysisRevoked
		}
		return nil
	}
	for _, now := range s.Rules {
		if now.ID != r.ID {
			continue
		}
		g := now.Analysis
		if !s.Enabled || now.State != domain.ScheduleActive || g == nil || g.Revoked || !slices.Contains(now.Playback.Pending, w.attemptID) || g.Remaining < g.Reserved || g.Plan != r.Analysis.Plan || now.Playback.Generation != r.Playback.Generation || now.Spec != r.Spec {
			return errAnalysisRevoked
		}
		return nil
	}
	return errAnalysisRevoked
}
