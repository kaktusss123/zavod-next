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
	Grant             *domain.AnalysisGrant
	Published         []string
	Deadline          *time.Time
	AnalysisSessionID string `json:",omitempty"`
}

func marshalWatch(r *domain.Schedule) (string, error) {
	raw, err := json.Marshal(storedWatch{*r.Watch, r.Analysis, r.Watch.Seen, r.NextAt, r.Playback.SessionID})
	return string(raw), err
}

func watchAlert(ctx context.Context, q *db.Queries, id string) (string, error) {
	alert, err := q.WatchAlert(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return alert, err
}

func saveSchedule(ctx context.Context, q *db.Queries, id string, seq int64, r *domain.Schedule, result *domain.ScheduleResult) error {
	spec, err := json.Marshal(r.Spec)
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
		if r.Watch != nil {
			row.WatchID = r.ID
			row.Signal = result.Outcome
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
	if c.RuleID == "" && (c.Action != "dismiss" || result.RuleID != "" || result.Playbook == nil) {
		return "", domain.ErrBadRequest
	}
	if c.Action == "dismiss" {
		if result.Analysis != nil {
			// Dismissal covers the whole result. Check the live outcome without
			// writing a transient delivery state back into the observation.
			run := *result.Analysis
			if err := projectAnalysis(ctx, tx, q, analysisSession(id, result), &run); err != nil {
				return "", err
			}
			if pendingAnalysis(run.Status) {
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
	if c.RuleID == "" {
		return "", nil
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
