package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func (s *Store) ReserveLaunch(ctx context.Context, sessionID string) (domain.LaunchReservation, error) {
	var res domain.LaunchReservation

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		launchID, err := q.ReserveSessionLaunch(ctx, db.ReserveSessionLaunchParams{
			UpdatedAt: formatTime(s.now()),
			ID:        sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "reserve session launch")
		}
		res = domain.LaunchReservation{
			SessionID:       sessionID,
			LaunchAttemptID: launchID,
		}
		return nil
	})
	return res, err
}

func (s *Store) RecordRuntimeLease(
	ctx context.Context,
	res domain.LaunchReservation,
	lease domain.RuntimeLease,
) (bool, error) {
	var stillValid bool

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		activeLaunchID, err := q.GetSessionActiveLaunch(ctx, res.SessionID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				stillValid = false
				return nil
			}
			return fmt.Errorf("get active launch id: %w", err)
		}
		if activeLaunchID != res.LaunchAttemptID {
			stillValid = false
			return nil
		}

		existingLaunchID, err := q.GetRuntimeLeaseLaunchBySession(ctx, res.SessionID)
		if err == nil {
			if existingLaunchID != res.LaunchAttemptID {
				stillValid = false
				return fmt.Errorf("%w: unconfirmed runtime lease still exists for session %s (launch=%d)", domain.ErrConflict, res.SessionID, existingLaunchID)
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("get existing runtime lease: %w", err)
		}

		startedAt := lease.StartedAt
		if startedAt.IsZero() {
			startedAt = s.now()
		}
		if err := q.UpsertRuntimeLease(ctx, db.UpsertRuntimeLeaseParams{
			SessionID:       res.SessionID,
			LaunchAttemptID: res.LaunchAttemptID,
			Pid:             int64(lease.PID),
			Pgid:            int64(lease.PGID),
			ProcessIdentity: lease.ProcessIdentity,
			StartedAt:       formatTime(startedAt),
		}); err != nil {
			return mapSQLiteErr(err, "upsert runtime lease")
		}

		if err := q.SetSessionSandboxRestartRequired(ctx, db.SetSessionSandboxRestartRequiredParams{
			SandboxRestartRequired: 0,
			UpdatedAt:              formatTime(s.now()),
			ID:                     res.SessionID,
		}); err != nil {
			return mapSQLiteErr(err, "reset sandbox_restart_required")
		}

		stillValid = true
		return nil
	})
	return stillValid, err
}

func (s *Store) RevokeLaunchAndPause(ctx context.Context, sessionID string) (domain.StreamEvent, error) {
	var ev domain.StreamEvent

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		now := s.now()
		affected, err := q.RevokeSessionLaunchAndPause(ctx, db.RevokeSessionLaunchAndPauseParams{
			UpdatedAt: formatTime(now),
			ID:        sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "revoke launch and pause")
		}
		if affected == 0 {
			return fmt.Errorf("revoke launch and pause %q: %w", sessionID, domain.ErrNotFound)
		}

		sess, err := getSessionTx(ctx, q, sessionID)
		if err != nil {
			return err
		}

		ev, err = s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindSession, domain.SessionEventPayload{
			Kind:    domain.StreamEventKindSession,
			Action:  domain.SessionMutationUpdated,
			Session: &sess,
		}, now)
		return err
	})
	return ev, err
}

func (s *Store) ClearRuntimeLease(ctx context.Context, sessionID string, launchID int64) error {
	return s.withWriterTx(ctx, func(q *db.Queries) error {
		var err error
		if launchID > 0 {
			_, err = q.DeleteRuntimeLeaseByLaunch(ctx, db.DeleteRuntimeLeaseByLaunchParams{
				SessionID:       sessionID,
				LaunchAttemptID: launchID,
			})
		} else {
			_, err = q.DeleteRuntimeLeaseBySession(ctx, sessionID)
		}
		if err != nil {
			return fmt.Errorf("clear runtime lease: %w", err)
		}

		hasLease, err := q.HasRuntimeLease(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("check remaining runtime lease: %w", err)
		}
		if hasLease == 0 {
			if err := q.SetSessionSandboxRestartRequired(ctx, db.SetSessionSandboxRestartRequiredParams{
				SandboxRestartRequired: 0,
				UpdatedAt:              formatTime(s.now()),
				ID:                     sessionID,
			}); err != nil {
				return fmt.Errorf("clear sandbox_restart_required: %w", err)
			}
		}
		return nil
	})
}

func (s *Store) ListStaleLeases(ctx context.Context) ([]domain.RuntimeLease, error) {
	rows, err := db.New(s.readers).ListRuntimeLeases(ctx)
	if err != nil {
		return nil, fmt.Errorf("list runtime leases: %w", err)
	}
	out := make([]domain.RuntimeLease, 0, len(rows))
	for _, r := range rows {
		startedAt, err := parseTime(r.StartedAt)
		if err != nil {
			return nil, fmt.Errorf("parse lease started_at: %w", err)
		}
		out = append(out, domain.RuntimeLease{
			SessionID:       r.SessionID,
			LaunchAttemptID: r.LaunchAttemptID,
			PID:             int(r.Pid),
			PGID:            int(r.Pgid),
			ProcessIdentity: r.ProcessIdentity,
			StartedAt:       startedAt,
		})
	}
	return out, nil
}
