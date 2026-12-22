package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

// snoozeTimeFormat is fixed-width UTC RFC3339 (24 chars) so SQLite string
// comparisons (`<=` and `ORDER BY`) always match chronological order.
const snoozeTimeFormat = "2006-01-02T15:04:05.000Z"

func formatSnoozeTime(t time.Time) string {
	return t.UTC().Format(snoozeTimeFormat)
}

func ptrSnoozeTimeToNull(t *time.Time) sql.NullString {
	if t == nil || t.IsZero() {
		return sql.NullString{}
	}
	return sql.NullString{String: formatSnoozeTime(*t), Valid: true}
}

func isWakeSessionStatus(status domain.SessionStatus) bool {
	return status == domain.SessionStatusWaitingInput || status == domain.SessionStatusError
}

func isMissingSnoozeTableErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table: session_snoozes")
}

func attachSessionSnoozeTx(ctx context.Context, q *db.Queries, sess *domain.Session, now time.Time) error {
	row, err := q.GetSessionSnooze(ctx, sess.ID)
	if errors.Is(err, sql.ErrNoRows) || isMissingSnoozeTableErr(err) {
		return nil
	}
	if err != nil {
		return mapSQLiteErr(err, "get session snooze")
	}
	if sess.ArchivedAt != nil {
		return nil
	}
	if row.SnoozeIndefinite != 0 {
		sess.SnoozeIndefinite = true
		sess.SnoozedUntil = nil
		return nil
	}
	until, err := nullTimeToPtr(row.SnoozedUntil)
	if err != nil {
		return fmt.Errorf("parse session snoozed_until: %w", err)
	}
	if row.Woken != 0 || (until != nil && !now.IsZero() && !until.After(now.UTC())) {
		sess.SnoozeWokenAt = until
		return nil
	}
	sess.SnoozedUntil = until
	sess.SnoozeIndefinite = false
	return nil
}

// maybeAutoWakeOnStatusTx clears snooze when a non-archived session enters a
// new attention-requiring status (e.g. running -> waiting_input, running -> error,
// or waiting_input -> error). Repeating the exact same status preserves a manual snooze.
func maybeAutoWakeOnStatusTx(
	ctx context.Context,
	q *db.Queries,
	current domain.Session,
	nextStatus domain.SessionStatus,
	updatedAt string,
) (bool, error) {
	if current.ArchivedAt != nil || !isWakeSessionStatus(nextStatus) || nextStatus == current.Status {
		return false, nil
	}
	return clearActiveSessionSnoozeTx(ctx, q, current.ID, updatedAt)
}

func applySnoozePatch(
	cmd domain.PatchSessionCmd,
	current *domain.Session,
	now time.Time,
) error {
	// Archiving a session clears any active snooze so archived sessions never hold dangling alarms.
	if current.ArchivedAt != nil {
		if cmd.Snooze != nil && cmd.Snooze.Mode != domain.SessionSnoozeModeNone {
			return fmt.Errorf("%w: archived session cannot be snoozed", domain.ErrConflict)
		}
		current.SnoozedUntil = nil
		current.SnoozeIndefinite = false
		return nil
	}
	if cmd.Snooze == nil {
		return nil
	}
	switch cmd.Snooze.Mode {
	case domain.SessionSnoozeModeAck:
		if current.SnoozeWokenAt == nil || !current.SnoozeWokenAt.Equal(*cmd.Snooze.Until) {
			return fmt.Errorf("%w: reminder deadline no longer matches", domain.ErrConflict)
		}
		current.SnoozeWokenAt = nil
	case domain.SessionSnoozeModeNone:
		current.SnoozedUntil = nil
		current.SnoozeIndefinite = false
	case domain.SessionSnoozeModeForever:
		current.SnoozedUntil = nil
		current.SnoozeIndefinite = true
	case domain.SessionSnoozeModeTimed:
		if cmd.Snooze.Until == nil || cmd.Snooze.Until.IsZero() {
			return fmt.Errorf("%w: snooze.until is required for mode timed", domain.ErrBadRequest)
		}
		until := cmd.Snooze.Until.UTC().Truncate(time.Millisecond)
		if !until.After(now.UTC()) {
			return fmt.Errorf("%w: snooze.until must be in the future", domain.ErrBadRequest)
		}
		if until.Sub(now.UTC()) > domain.MaxSessionSnoozeDuration {
			return fmt.Errorf("%w: snooze.until exceeds maximum duration", domain.ErrBadRequest)
		}
		current.SnoozedUntil = &until
		current.SnoozeIndefinite = false
	default:
		return fmt.Errorf("%w: unsupported snooze.mode %q", domain.ErrBadRequest, cmd.Snooze.Mode)
	}
	return nil
}

func syncSessionSnoozeTx(ctx context.Context, q *db.Queries, sess domain.Session, updatedAt string) error {
	if !sess.SnoozeIndefinite && sess.SnoozedUntil == nil {
		_, err := q.ClearSessionSnooze(ctx, sess.ID)
		if isMissingSnoozeTableErr(err) {
			return nil
		}
		return mapSQLiteErr(err, "clear session snooze")
	}
	err := q.UpsertSessionSnooze(ctx, db.UpsertSessionSnoozeParams{
		SessionID:        sess.ID,
		SnoozedUntil:     ptrSnoozeTimeToNull(sess.SnoozedUntil),
		SnoozeIndefinite: boolToInt64(sess.SnoozeIndefinite),
		UpdatedAt:        updatedAt,
	})
	return mapSQLiteErr(err, "upsert session snooze")
}

func clearSessionSnoozeTx(ctx context.Context, q *db.Queries, sessionID, updatedAt string) (bool, error) {
	affected, err := q.ClearSessionSnooze(ctx, sessionID)
	return finishSnoozeClearTx(ctx, q, sessionID, updatedAt, affected, err)
}

// Background activity may end a snooze, but cannot acknowledge a due reminder.
func clearActiveSessionSnoozeTx(ctx context.Context, q *db.Queries, sessionID, updatedAt string) (bool, error) {
	affected, err := q.ClearActiveSessionSnooze(ctx, db.ClearActiveSessionSnoozeParams{SessionID: sessionID, Now: updatedAt})
	return finishSnoozeClearTx(ctx, q, sessionID, updatedAt, affected, err)
}

func finishSnoozeClearTx(ctx context.Context, q *db.Queries, sessionID, updatedAt string, affected int64, err error) (bool, error) {
	if isMissingSnoozeTableErr(err) {
		return false, nil
	}
	if err != nil {
		return false, mapSQLiteErr(err, "clear session snooze")
	}
	if affected > 0 && updatedAt != "" {
		if err := q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
			UpdatedAt: updatedAt,
			ID:        sessionID,
		}); err != nil {
			return false, mapSQLiteErr(err, "touch session updated_at on snooze clear")
		}
	}
	return affected > 0, nil
}

// WakeExpiredSnoozes atomically marks timed snoozes whose deadline has elapsed
// and appends a session.updated event for each woken session so shell subscribers
// receive live deltas.
func (s *Store) WakeExpiredSnoozes(ctx context.Context) ([]domain.StreamEvent, error) {
	var events []domain.StreamEvent
	err := s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		now := s.now()
		ids, err := q.ListExpiredSnoozeSessionIDs(ctx, sql.NullString{
			String: formatSnoozeTime(now),
			Valid:  true,
		})
		if err != nil {
			return mapSQLiteErr(err, "list expired snoozes")
		}
		if len(ids) == 0 {
			return nil
		}
		nowStr := formatTime(now)
		events = make([]domain.StreamEvent, 0, len(ids))
		for _, id := range ids {
			if err := q.MarkSessionSnoozeWoken(ctx, db.MarkSessionSnoozeWokenParams{
				SessionID: id, UpdatedAt: nowStr,
			}); err != nil {
				return mapSQLiteErr(err, "mark snooze woken")
			}
			if err := q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{ID: id, UpdatedAt: nowStr}); err != nil {
				return mapSQLiteErr(err, "touch session on snooze expiry")
			}
			sess, err := getSessionAtTx(ctx, tx, q, id, now)
			if err != nil {
				return err
			}
			ev, err := s.appendEventTx(ctx, q, id, rootStreamID(id), "", domain.StreamEventKindSession, domain.SessionEventPayload{
				Kind:    domain.StreamEventKindSession,
				Action:  domain.SessionMutationUpdated,
				Session: &sess,
			}, now)
			if err != nil {
				return err
			}
			events = append(events, ev)
		}
		return nil
	})
	return events, err
}

// NextSnoozeExpiry returns the earliest active timed snooze deadline, or nil if none exist.
func (s *Store) NextSnoozeExpiry(ctx context.Context) (*time.Time, error) {
	raw, err := db.New(s.readers).GetNextSnoozeExpiry(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, mapSQLiteErr(err, "get next snooze expiry")
	}
	return nullTimeToPtr(raw)
}
