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

// For a watch, due_at is the next internal wakeup. The optional user deadline
// survives unavailable sources and disappears after the first decision.
type storedWatch struct {
	domain.ScheduleWatch
	Published []string
	Deadline  *time.Time
}

func marshalWatch(r *domain.Schedule) (string, error) {
	raw, err := json.Marshal(storedWatch{*r.Watch, r.Watch.Seen, r.NextAt})
	return string(raw), err
}

func watchAlert(ctx context.Context, q *db.Queries, id string) (string, error) {
	alert, err := q.WatchAlert(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return alert, err
}

type storedScheduleSpec struct {
	FilterScope string `json:"filterScope,omitempty"`
	domain.ScheduleSpec
	AfterTurn string               `json:"afterTurn,omitempty"`
	Work      *domain.ScheduleWork `json:"work,omitempty"`
}

// Stop and a revoked permission must survive a later manual message, which
// is allowed to clear an empty queue's pause.
func (s *Store) pauseWorkTx(ctx context.Context, tx *sql.Tx, q *db.Queries, id string, seq int64) error {
	var hadWait int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM session_schedules
 WHERE session_id=? AND state='active'
   AND (json_extract(spec,'$.work') IS NOT NULL OR json_extract(spec,'$.filterScope') IS NOT NULL OR playback<>'')
   AND (COALESCE(json_extract(spec,'$.afterTurn'),'')<>'' OR json_extract(spec,'$.work.pending') IS NOT NULL)
)`, id).Scan(&hadWait); err != nil {
		return err
	}
	rows, err := tx.ExecContext(ctx, `UPDATE session_schedules SET state='paused',seq=?,
 spec=json_remove(spec,'$.afterTurn'),
 due_at=CASE WHEN playback<>'' THEN 0 ELSE due_at END,
 playback=CASE WHEN playback<>'' THEN json_set(playback,'$.Grant.revoked',json('true')) ELSE playback END
 WHERE session_id=? AND state='active' AND (json_extract(spec,'$.work') IS NOT NULL OR json_extract(spec,'$.filterScope') IS NOT NULL OR playback<>'')`, seq, id)
	if err != nil {
		return err
	}
	count, err := rows.RowsAffected()
	if err != nil || count == 0 {
		return err
	}
	if hadWait != 0 {
		if _, err = clearActiveSessionSnoozeTx(ctx, q, id, formatTime(s.now())); err != nil {
			return err
		}
	}
	return q.InvalidateScheduleChecks(ctx, db.InvalidateScheduleChecksParams{SessionID: id, Seq: seq})
}

// A result arriving during this turn wins over every new wait, even if
// already dismissed or followed by another registration in the same turn.
func snoozeAfterRegistration(ctx context.Context, tx *sql.Tx, id, turn string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO session_snoozes(session_id,snooze_indefinite,updated_at)
 SELECT s.id,1,? FROM session_schedule_access a JOIN sessions s ON a.session_id=s.id
 WHERE a.session_id=? AND a.enabled=1 AND s.archived_at IS NULL AND s.queue_paused=0
 AND EXISTS (SELECT 1 FROM session_schedules r WHERE r.session_id=s.id
   AND r.state='active' AND json_extract(r.spec,'$.afterTurn')=?)
 AND NOT EXISTS (SELECT 1 FROM session_schedules r WHERE r.session_id=s.id AND r.state='active'
   AND json_extract(r.spec,'$.work.pending') IS NOT NULL)
 AND NOT EXISTS (SELECT 1 FROM session_schedule_results h WHERE h.session_id=s.id
   AND h.seq > (SELECT min(seq) FROM stream_events WHERE stream_id=? AND turn_id=?))
 AND NOT EXISTS (SELECT 1 FROM queued_messages WHERE session_id=s.id)
 ON CONFLICT(session_id) DO NOTHING`, formatTime(now), id, turn, rootStreamID(id), turn)
	return err
}

func saveSchedule(ctx context.Context, q *db.Queries, id string, seq int64, r *domain.Schedule, result *domain.ScheduleResult) error {
	// Even if the user dismisses an early signal, the reply must not hide the chat again.
	if result != nil {
		r.AfterTurn = ""
	}
	spec, err := json.Marshal(storedScheduleSpec{ScheduleSpec: r.Spec, AfterTurn: r.AfterTurn, Work: r.Work, FilterScope: r.FilterScope})
	if err != nil {
		return err
	}
	args := db.WriteScheduleParams{ID: r.ID, SessionID: id, Spec: string(spec), State: r.State, Alert: r.Alert, Seq: seq}
	if r.NextAt != nil {
		args.DueAt = r.NextAt.Unix()
	}
	if result != nil {
		raw, err := json.Marshal(result)
		if err != nil {
			return err
		}
		row := db.AddScheduleResultParams{Seq: seq, SessionID: id, Result: string(raw)}
		if r.Watch != nil || r.Work != nil {
			row.WatchID = r.ID
			row.Signal = result.Outcome
			if result.Execution != nil {
				row.Signal = domain.ScheduleChanged
			}
		}
		if err = q.AddScheduleResult(ctx, row); err != nil {
			return err
		}
	}
	if r.Watch != nil {
		args.Watch, err = marshalWatch(r)
		if err != nil {
			return err
		}
		args.DueAt = 0
		if !r.PollAt.IsZero() && r.State == domain.ScheduleActive {
			args.DueAt = r.PollAt.Unix()
		}
		if !r.Watch.Unavailable {
			if err = q.ClearWatchFailure(ctx, r.ID); err != nil {
				return err
			}
		}
	}
	if r.Watch != nil || r.Work != nil {
		args.Alert, err = watchAlert(ctx, q, r.ID)
		if err != nil {
			return err
		}
	}
	n, err := q.WriteSchedule(ctx, args)
	if err != nil {
		return err
	}
	if n != 1 {
		return domain.ErrConflict
	}
	return nil
}

// Address the result directly, including after cancellation and beyond the
// window of recent rules. An acknowledgement cannot dismiss a newer signal.
func markWatchResult(ctx context.Context, tx *sql.Tx, q *db.Queries, id string, c *domain.ScheduleChange, seq int64) (string, error) {
	raw, err := q.ScheduleWatchResult(ctx, db.ScheduleWatchResultParams{SessionID: id, WatchID: c.RuleID, Seq: c.ResultSeq})
	if err != nil {
		return "", mapSQLiteErr(err, "read observation")
	}
	var result domain.ScheduleResult
	if err = json.Unmarshal([]byte(raw), &result); err != nil {
		return "", err
	}
	if c.Action == "dismiss" {
		if result.Execution != nil {
			// Dismissal covers the whole result. Check the live outcome without
			// writing a transient delivery state back into the observation.
			run := *result.Execution
			if err := projectExecution(ctx, tx, q, resultSession(id, result), &run); err != nil {
				return "", err
			}
			if pendingExecution(run.Status) {
				return "", domain.ErrConflict
			}
		}
		result.Hidden = true
	} else {
		found := false
		for i, v := range result.Versions {
			if v.ID == c.VersionID {
				result.Versions[i].Acknowledged = true
				found = true
			}
		}
		if !found {
			return "", domain.ErrNotFound
		}
	}
	b, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	if err = q.SaveWatchMark(ctx, db.SaveWatchMarkParams{SessionID: id, WatchID: c.RuleID, Seq: c.ResultSeq, Result: string(b), Hide: boolToInt64(result.Hidden)}); err != nil {
		return "", err
	}
	if result.TargetSessionID != "" && result.TargetSessionID != id && result.Object != nil {
		return result.TargetSessionID, nil
	}
	alert, err := watchAlert(ctx, q, c.RuleID)
	if err != nil {
		return "", err
	}
	return "", q.SetWatchAlert(ctx, db.SetWatchAlertParams{SessionID: id, ID: c.RuleID, Alert: alert, Seq: seq})
}
