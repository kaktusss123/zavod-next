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
		r.Analysis = nil
		if r.Spec.PlaybookID != "" {
			r.Instruction = nil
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
	var res domain.ScheduleResult
	if err = json.Unmarshal([]byte(signal.Run), &res); err != nil {
		return err
	}
	// Inbox targets surface their own result through the background link.
	if res.Object != nil {
		return nil
	}
	state.Problem = &res
	return projectAnalysis(ctx, tx, q, analysisSession(state.SessionID, res), res.Analysis)
}

// Save an observation and its delivery lease in the same transaction. The
// owner gets the result, the background session gets the actual message.
func (s *Store) saveScheduleRuns(ctx context.Context, tx *sql.Tx, q *db.Queries, state domain.SessionSchedules, event domain.StreamEvent, change domain.ScheduleUpdate) ([]domain.StreamEvent, error) {
	owner, r := state.SessionID, change.Rule
	events := []domain.StreamEvent{event}
	watch := r != nil && r.Watch != nil
	if r != nil {
		var observation *domain.ScheduleResult
		if watch {
			if len(change.Runs) != 1 || change.Runs[0].Input == nil || r.Analysis == nil ||
				r.Analysis.Pending != change.Runs[0].Input.AttemptID {
				return nil, domain.ErrConflict
			}
			observation = &change.Runs[0].Result
		}
		if len(r.Playback.Positions) > 10 {
			return nil, domain.ErrConflict
		}
		if err := saveSchedule(ctx, q, owner, event.Seq, r, observation); err != nil {
			return nil, err
		}
	}
	for i, run := range change.Runs {
		if i > 0 {
			var err error
			event, err = s.invalidateSchedulesTx(ctx, q, owner)
			if err != nil {
				return nil, err
			}
			events = append(events, event)
		}
		res, req := run.Result, run.Input
		if !watch {
			raw, err := json.Marshal(res)
			if err != nil {
				return nil, err
			}
			row := db.AddScheduleResultParams{Seq: event.Seq, SessionID: owner, Result: string(raw), WatchID: res.RuleID}
			if res.Object != nil {
				row.Signal = "background"
			} else if res.RuleID != "" {
				row.Signal = domain.ScheduleChanged
			}
			if err = q.AddScheduleResult(ctx, row); err != nil {
				return nil, err
			}
		}
		if req == nil {
			if res.Analysis == nil || res.Analysis.Status != "blocked" || run.Create != nil {
				return nil, domain.ErrConflict
			}
			continue
		}
		target := res.TargetSessionID
		if target == "" && watch {
			target = owner // Earlier observations recorded no explicit target.
		}
		if req.Intake == nil || req.SessionID != target || req.Mode != domain.InputModeSend ||
			req.Origin != domain.MessageOriginScheduleAnalysis || res.Analysis == nil ||
			req.AttemptID == "" || req.AttemptID != res.Analysis.AttemptID || req.TurnID == "" || req.TurnID != res.Analysis.TurnID {
			return nil, domain.ErrConflict
		}
		if res.RuleID != "" {
			if r == nil || r.ID != res.RuleID || r.Analysis == nil || r.Analysis.Revoked ||
				r.Analysis.Remaining-r.Analysis.Reserved < len(change.Runs) || r.Analysis.Limit > 10 {
				return nil, domain.ErrConflict
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO playbook_attempts(attempt_id,rule_id) VALUES(?,?)", req.AttemptID, res.RuleID); err != nil {
				return nil, err
			}
		}
		if res.Object != nil {
			if r == nil || r.Analysis == nil || run.Create != nil && len(r.Playback.Positions) > r.Analysis.Limit {
				return nil, domain.ErrConflict
			}
			if pos, ok := r.Playback.Positions[res.Object.ID]; ok {
				pos.LastResultSeq = event.Seq
				r.Playback.Positions[res.Object.ID] = pos
			}
		}
		if target != owner {
			var ev domain.StreamEvent
			var err error
			if run.Create != nil {
				ev, err = s.createBackground(ctx, tx, q, state, run, event.Seq)
			} else {
				ev, err = s.reuseBackground(ctx, tx, q, owner, run, event.Seq)
			}
			if err != nil {
				return nil, err
			}
			events = append(events, ev)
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
	if r != nil && !watch {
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
		if _, err := tx.ExecContext(ctx, "UPDATE session_schedules SET playback=? WHERE id=? AND session_id=?", string(raw), r.ID, owner); err != nil {
			return nil, err
		}
	}
	return events, nil
}

func (s *Store) reuseBackground(ctx context.Context, tx *sql.Tx, q *db.Queries, owner string, run domain.ScheduleRun, seq int64) (domain.StreamEvent, error) {
	var zero domain.StreamEvent
	res := run.Result
	id := res.TargetSessionID
	if id == "" || id == owner || res.RuleID == "" || res.Analysis == nil || res.Object != nil && res.PreviousResultSeq <= 0 {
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
	next := backgroundFor(owner, seq, res)
	if prev.OwnerSessionID != owner || prev.RuleID != next.RuleID || prev.ObjectID != next.ObjectID ||
		res.Object != nil && prev.ResultSeq != res.PreviousResultSeq {
		return zero, domain.ErrConflict
	}
	nextBg, err := json.Marshal(next)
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

func (s *Store) invalidateSchedulesTx(ctx context.Context, q *db.Queries, id string) (domain.StreamEvent, error) {
	ev, err := s.appendEventTx(ctx, q, id, rootStreamID(id), "", domain.StreamEventKindSession, domain.SessionEventPayload{
		Kind: domain.StreamEventKindSession, Action: domain.SessionMutationUpdated,
	}, s.now())
	if err != nil {
		return ev, err
	}
	return ev, q.InvalidateScheduleChecks(ctx, db.InvalidateScheduleChecksParams{SessionID: id, Seq: ev.Seq})
}

func backgroundFor(owner string, seq int64, res domain.ScheduleResult) domain.Background {
	bg := domain.Background{OwnerSessionID: owner, RuleID: res.RuleID, ResultSeq: seq, TurnID: res.Analysis.TurnID}
	if res.Playbook != nil {
		bg.PlaybookVersion = res.Playbook.Version
	}
	if res.Object != nil {
		bg.ObjectID, bg.ObjectVersion = res.Object.ID, res.Object.Version
	}
	return bg
}

func (s *Store) createBackground(ctx context.Context, tx *sql.Tx, q *db.Queries, state domain.SessionSchedules, run domain.ScheduleRun, seq int64) (domain.StreamEvent, error) {
	var zero domain.StreamEvent
	c, res := run.Create, run.Result
	id := c.SessionID
	if id == "" || id != res.TargetSessionID || c.Kind != domain.SessionKindUser || c.Harness != "pi" || run.Target == nil || !run.Target.Fresh || res.Analysis == nil {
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
	bg, err := json.Marshal(backgroundFor(state.SessionID, seq, res))
	if err != nil {
		return zero, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO session_schedule_access(session_id,node_id,node_epoch,enabled,seq,analysis,background) VALUES(?,?,?,0,?,?,?)`, id, state.NodeID, state.NodeEpoch, seq, string(target), string(bg)); err != nil {
		return zero, err
	}
	return s.appendEventTx(ctx, q, id, rootStreamID(id), "", domain.StreamEventKindSession, domain.SessionEventPayload{Kind: domain.StreamEventKindSession, Action: domain.SessionMutationUpdated}, now)
}
