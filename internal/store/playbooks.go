package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func loadPlaybooks(ctx context.Context, tx *sql.Tx, state *domain.SessionSchedules) error {
	state.SupportsPlaybooks = state.Background == nil
	state.Playbooks = []domain.Playbook{}
	rows, err := tx.QueryContext(ctx, `SELECT id,version,name,instruction FROM session_playbooks p
 WHERE session_id=? AND version=(SELECT MAX(version) FROM session_playbooks WHERE session_id=p.session_id AND id=p.id) ORDER BY name,id`, state.SessionID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var b domain.Playbook
		if err = rows.Scan(&b.ID, &b.Version, &b.Name, &b.Text); err != nil {
			return err
		}
		state.Playbooks = append(state.Playbooks, b)
	}
	return rows.Err()
}

func redactPlaybooks(state *domain.SessionSchedules) {
	for i := range state.Playbooks {
		state.Playbooks[i].Text = ""
	}
	for i := range state.Rules {
		r := &state.Rules[i]
		if r.Spec.PlaybookID != "" {
			r.Instruction = nil
			r.Analysis = nil
			r.LastCheck = nil
			r.Playback = domain.Playback{}
		}
	}
}

func loadPlayback(ctx context.Context, tx *sql.Tx, r *domain.Schedule, raw string) error {
	if err := json.Unmarshal([]byte(raw), &r.Playback); err != nil {
		return err
	}
	b := domain.Playbook{ID: r.Spec.PlaybookID, Version: r.Spec.PlaybookVersion}
	if err := tx.QueryRowContext(ctx, "SELECT name,instruction FROM session_playbooks WHERE session_id=? AND id=? AND version=?", r.SessionID, b.ID, b.Version).Scan(&b.Name, &b.Text); err != nil {
		return err
	}
	r.Instruction = &b
	r.LastCheck, r.Analysis = r.Playback.Check, r.Playback.Grant
	if g := r.Analysis; g != nil {
		rows, err := tx.QueryContext(ctx, "SELECT attempt_id,charge FROM playbook_attempts WHERE rule_id=? AND (charge IS NULL OR charge=1)", r.ID)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		g.Remaining = g.Limit
		for rows.Next() {
			var attempt string
			var charge sql.NullInt64
			if err = rows.Scan(&attempt, &charge); err != nil {
				return err
			}
			if charge.Valid {
				g.Remaining--
			} else {
				r.Playback.Pending = append(r.Playback.Pending, attempt)
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
		g.Reserved = len(r.Playback.Pending)
		if r.Spec.BindingID != "" {
			g.Created = len(r.Playback.Positions)
		}
	}
	return nil
}

// The shell chooses a problem by priority, which may be outside the first
// history page. Resolve that exact turn on the same read snapshot.
func loadProblem(ctx context.Context, tx *sql.Tx, q *db.Queries, state *domain.SessionSchedules) error {
	signals, err := scheduleSignals(ctx, tx, q, state.SessionID)
	if err != nil {
		return err
	}
	signal := signals[state.SessionID]
	if signal.Alert != "analysis_failed" && signal.Alert != "analysis_uncertain" {
		return nil
	}
	var run domain.AnalysisRun
	if err = json.Unmarshal([]byte(signal.Run), &run); err != nil {
		return err
	}
	var res domain.ScheduleResult
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT seq,result FROM session_schedule_results WHERE session_id=? AND signal='changed'
 AND json_extract(result,'$.analysis.turnId') IS NOT NULL AND CAST(json_extract(result,'$.analysis.turnId') AS TEXT)=?`, state.SessionID, run.TurnID).Scan(&res.Seq, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = json.Unmarshal([]byte(raw), &res); err != nil {
		return err
	}
	state.Problem = &res
	return projectAnalysis(ctx, tx, q, state.SessionID, res.Analysis)
}

func (s *Store) savePlayback(ctx context.Context, tx *sql.Tx, q *db.Queries, state domain.SessionSchedules, event domain.StreamEvent, change domain.ScheduleUpdate) ([]domain.StreamEvent, error) {
	owner := state.SessionID
	events := []domain.StreamEvent{event}
	if r := change.Rule; r != nil {
		if r.Spec.BindingID != "" && len(r.Playback.Positions) > 10 {
			return nil, domain.ErrConflict
		}
		if err := saveSchedule(ctx, q, owner, event.Seq, r, nil); err != nil {
			return nil, err
		}
	}
	for i, run := range change.Runs {
		if i > 0 {
			var err error
			event, err = s.appendEventTx(ctx, q, owner, rootStreamID(owner), "", domain.StreamEventKindSession, domain.SessionEventPayload{Kind: domain.StreamEventKindSession, Action: domain.SessionMutationUpdated}, s.now())
			if err != nil {
				return nil, err
			}
			events = append(events, event)
			if err = q.InvalidateScheduleChecks(ctx, db.InvalidateScheduleChecksParams{SessionID: owner, Seq: event.Seq}); err != nil {
				return nil, err
			}
		}
		result := run.Result
		reuse := run.Create == nil && result.TargetSessionID != "" && result.TargetSessionID != owner
		raw, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		row := db.AddScheduleResultParams{Seq: event.Seq, SessionID: owner, Result: string(raw), WatchID: result.RuleID}
		if run.Create != nil || reuse {
			// Keep the target's signal out of the owner's analysis index.
			row.Signal = "background"
		} else if result.RuleID != "" {
			row.Signal = domain.ScheduleChanged
		}
		if err = q.AddScheduleResult(ctx, row); err != nil {
			return nil, err
		}
		switch {
		case run.Create != nil:
			if change.Rule == nil || change.Rule.Analysis == nil || change.Rule.Analysis.Limit > 10 || len(change.Rule.Playback.Positions) > change.Rule.Analysis.Limit {
				return nil, domain.ErrConflict
			}
			ev, err := s.createBackground(ctx, tx, q, state, run, event.Seq)
			if err != nil {
				return nil, err
			}
			events = append(events, ev)
		case reuse:
			ev, err := s.reuseBackground(ctx, tx, q, owner, run, event.Seq)
			if err != nil {
				return nil, err
			}
			events = append(events, ev)
		case result.TargetSessionID != owner:
			return nil, domain.ErrConflict
		}
		if r := change.Rule; r != nil && result.Object != nil && (run.Create != nil || reuse) {
			if pos, ok := r.Playback.Positions[result.Object.ID]; ok {
				pos.LastResultSeq = event.Seq
				r.Playback.Positions[result.Object.ID] = pos
			}
		}
		req := run.Input
		if req == nil {
			if result.Analysis == nil || result.Analysis.Status != "blocked" || run.Create != nil || reuse {
				return nil, domain.ErrConflict
			}
			continue
		}
		if req.Intake == nil || req.SessionID != result.TargetSessionID || req.Mode != domain.InputModeSend || req.Origin != domain.MessageOriginScheduleAnalysis || result.Analysis == nil || req.AttemptID == "" || req.AttemptID != result.Analysis.AttemptID || req.TurnID == "" || req.TurnID != result.Analysis.TurnID {
			return nil, domain.ErrConflict
		}
		if result.RuleID != "" {
			if change.Rule == nil || change.Rule.ID != result.RuleID || change.Rule.Analysis == nil || change.Rule.Analysis.Revoked || change.Rule.Analysis.Remaining-change.Rule.Analysis.Reserved < len(change.Runs) {
				return nil, domain.ErrConflict
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO playbook_attempts(attempt_id,rule_id) VALUES(?,?)", req.AttemptID, result.RuleID); err != nil {
				return nil, err
			}
		}
		lease, err := s.beginDirectInputTx(ctx, q, *req)
		if err != nil {
			return nil, err
		}
		if lease.Replayed || lease.Event == nil {
			return nil, domain.ErrConflict
		}
		events = append(events, *lease.Event)
	}
	if r := change.Rule; r != nil {
		if r.Spec.BindingID == "" && r.Alert == "" && len(change.Runs) == 0 {
			alert, err := watchAlert(ctx, q, r.ID)
			if err != nil {
				return nil, err
			}
			if alert != "" {
				r.Alert = alert
				if err := saveSchedule(ctx, q, owner, event.Seq, r, nil); err != nil {
					return nil, err
				}
			}
		}
		r.Playback.Grant, r.Playback.Check = r.Analysis, r.LastCheck
		raw, err := json.Marshal(r.Playback)
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE session_schedules SET playback=? WHERE id=? AND session_id=?", string(raw), r.ID, owner); err != nil {
			return nil, err
		}
	}
	return events, nil
}

func (s *Store) reuseBackground(ctx context.Context, tx *sql.Tx, q *db.Queries, owner string, run domain.PlaybookRun, seq int64) (domain.StreamEvent, error) {
	var zero domain.StreamEvent
	res := run.Result
	id := res.TargetSessionID
	if id == "" || id == owner || res.RuleID == "" || res.PreviousResultSeq <= 0 || res.Object == nil || res.Analysis == nil || res.Playbook == nil {
		return zero, domain.ErrConflict
	}
	sess, err := q.GetSessionByID(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return zero, domain.ErrConflict
		}
		return zero, mapSQLiteErr(err, "read background target")
	}
	if sess.Kind != string(domain.SessionKindUser) || sess.ArchivedAt.Valid {
		return zero, domain.ErrConflict
	}
	access, err := q.ScheduleAccess(ctx, id)
	if err != nil || access.Analysis == "" || access.Background == "" {
		return zero, domain.ErrConflict
	}
	var prev domain.Background
	if err := json.Unmarshal([]byte(access.Background), &prev); err != nil {
		return zero, domain.ErrConflict
	}
	if prev.OwnerSessionID != owner || prev.RuleID != res.RuleID || prev.ObjectID != res.Object.ID || prev.ResultSeq != res.PreviousResultSeq {
		return zero, domain.ErrConflict
	}
	nextBg, err := json.Marshal(domain.Background{
		OwnerSessionID:  owner,
		RuleID:          res.RuleID,
		ResultSeq:       seq,
		TurnID:          res.Analysis.TurnID,
		ObjectID:        res.Object.ID,
		ObjectVersion:   res.Object.Version,
		PlaybookVersion: res.Playbook.Version,
	})
	if err != nil {
		return zero, err
	}
	ev, err := s.appendEventTx(ctx, q, id, rootStreamID(id), "", domain.StreamEventKindSession, domain.SessionEventPayload{Kind: domain.StreamEventKindSession, Action: domain.SessionMutationUpdated}, s.now())
	if err != nil {
		return zero, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE session_schedule_access SET seq=?, background=? WHERE session_id=?`, ev.Seq, string(nextBg), id); err != nil {
		return zero, err
	}
	return ev, nil
}

// Pause any active playbook rule whose actual charged runs have reached its
// limit with zero temporary reserves left, raising a single analysis_limit signal.
func (s *Store) settleExhaustedPlaybookRulesTx(
	ctx context.Context,
	tx *sql.Tx,
	q *db.Queries,
	ruleID string,
	sameSessionID string,
	sameSessionSeq int64,
	now time.Time,
	emitOwnerEvent bool,
) ([]domain.StreamEvent, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, session_id, playback FROM session_schedules
 WHERE playback<>'' AND state='active' AND (?='' OR id=?)`, ruleID, ruleID)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		id, sessionID, playback string
	}
	var items []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.sessionID, &c.playback); err != nil {
			_ = rows.Close()
			return nil, err
		}
		items = append(items, c)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	var events []domain.StreamEvent
	for _, c := range items {
		var pb domain.Playback
		if err := json.Unmarshal([]byte(c.playback), &pb); err != nil || pb.Grant == nil || pb.Grant.Revoked || pb.Grant.Limit <= 0 {
			continue
		}
		var spent, reserved int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(CASE WHEN charge=1 THEN 1 ELSE 0 END), 0),
 COALESCE(SUM(CASE WHEN charge IS NULL THEN 1 ELSE 0 END), 0)
 FROM playbook_attempts WHERE rule_id=?`, c.id).Scan(&spent, &reserved); err != nil {
			return nil, err
		}
		if spent < pb.Grant.Limit || reserved > 0 {
			continue
		}
		ruleSeq := sameSessionSeq
		if emitOwnerEvent && c.sessionID != sameSessionID {
			ev, err := s.appendEventTx(ctx, q, c.sessionID, rootStreamID(c.sessionID), "", domain.StreamEventKindSession, domain.SessionEventPayload{
				Kind: domain.StreamEventKindSession, Action: domain.SessionMutationUpdated,
			}, now)
			if err != nil {
				return nil, err
			}
			if err := q.InvalidateScheduleChecks(ctx, db.InvalidateScheduleChecksParams{SessionID: c.sessionID, Seq: ev.Seq}); err != nil {
				return nil, err
			}
			ruleSeq = ev.Seq
			events = append(events, ev)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE session_schedules SET state='paused', due_at=0, alert='analysis_limit', seq=? WHERE id=? AND session_id=? AND state='active'`, ruleSeq, c.id, c.sessionID); err != nil {
			return nil, err
		}
	}
	return events, nil
}

func (s *Store) createBackground(ctx context.Context, tx *sql.Tx, q *db.Queries, state domain.SessionSchedules, run domain.PlaybookRun, seq int64) (domain.StreamEvent, error) {
	var zero domain.StreamEvent
	c, res := run.Create, run.Result
	id := c.SessionID
	if id == "" || id != res.TargetSessionID || c.Kind != domain.SessionKindUser || run.Target == nil || res.Object == nil || res.Analysis == nil || res.Playbook == nil {
		return zero, domain.ErrConflict
	}
	now := s.now()
	if err := insertSessionRoot(ctx, q, id, *c, formatTime(now)); err != nil {
		return zero, err
	}
	target, err := json.Marshal(run.Target)
	if err != nil {
		return zero, err
	}
	bg, err := json.Marshal(domain.Background{OwnerSessionID: state.SessionID, RuleID: res.RuleID, ResultSeq: seq, TurnID: res.Analysis.TurnID, ObjectID: res.Object.ID, ObjectVersion: res.Object.Version, PlaybookVersion: res.Playbook.Version})
	if err != nil {
		return zero, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO session_schedule_access(session_id,node_id,node_epoch,enabled,seq,analysis,background) VALUES(?,?,?,0,?,?,?)`, id, state.NodeID, state.NodeEpoch, seq, string(target), string(bg)); err != nil {
		return zero, err
	}
	return s.appendEventTx(ctx, q, id, rootStreamID(id), "", domain.StreamEventKindSession, domain.SessionEventPayload{Kind: domain.StreamEventKindSession, Action: domain.SessionMutationUpdated}, now)
}
