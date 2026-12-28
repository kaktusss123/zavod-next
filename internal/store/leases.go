package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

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

		stillValid = true
		return nil
	})
	return stillValid, err
}

func (s *Store) RevokeLaunch(ctx context.Context, sessionID string, dialogIDs []string, pauseQueue bool) ([]domain.StreamEvent, error) {
	return s.RevokeLaunchCommand(ctx, sessionID, dialogIDs, pauseQueue, nil)
}

func (s *Store) InterruptSessionRunningSubagents(ctx context.Context, sessionID string) ([]domain.StreamEvent, error) {
	var events []domain.StreamEvent
	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		events = events[:0]
		streams, err := q.ListStreamsBySession(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("list streams for stop %q: %w", sessionID, err)
		}
		now := s.now()
		for _, st := range streams {
			if st.Role != string(domain.StreamRoleSubagent) || st.Status != string(domain.StreamStatusRunning) || st.TargetSessionID != "" {
				continue
			}
			row, err := q.InterruptSubagentStream(ctx, db.InterruptSubagentStreamParams{
				SessionID:  sessionID,
				ID:         st.ID,
				FinishedAt: ptrTimeToNull(&now),
			})
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("interrupt subagent stream %q: %w", st.ID, err)
			}
			childEvents, err := s.appendSubagentInterruptionTx(ctx, q, row, "", now)
			if err != nil {
				return err
			}
			events = append(events, childEvents...)
		}
		return nil
	})
	return events, err
}

func (s *Store) RevokeLaunchCommand(ctx context.Context, sessionID string, dialogIDs []string, pauseQueue bool, intake *domain.IntakeIdentity) ([]domain.StreamEvent, error) {
	var events []domain.StreamEvent
	operation, state := domain.IntakeStop, domain.IntakeApplied
	if !pauseQueue {
		operation, state = domain.IntakeRestart, domain.IntakeAccepted
	}
	err := s.withIntakeTxSQL(ctx, intake, operation, func(tx *sql.Tx, q *db.Queries) error {
		now := s.now()
		affected, err := q.RevokeSessionLaunch(ctx, db.RevokeSessionLaunchParams{
			PauseQueue: boolToInt64(pauseQueue),
			UpdatedAt:  formatTime(now),
			ID:         sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "revoke launch")
		}
		if affected == 0 {
			return fmt.Errorf("revoke launch %q: %w", sessionID, domain.ErrNotFound)
		}
		events, err = s.cancelPendingDialogsTx(ctx, q, sessionID, dialogIDs, now)
		if err != nil {
			return err
		}
		// Guarded queue resume relies on every Stop (including repeated Stops while
		// already paused without a live process) appending a session event in this transaction.
		ev, err := s.appendSessionUpdateTx(ctx, tx, q, sessionID, now)
		events = append(events, ev)
		if err != nil || !pauseQueue {
			return err
		}
		if err := stopUnwrittenScheduleTx(ctx, q, sessionID, ev.Seq); err != nil {
			return err
		}
		return s.pauseWorkTx(ctx, tx, q, sessionID, ev.Seq)
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: sessionID, State: state, Seq: events[len(events)-1].Seq}
	})
	return events, err
}

func (s *Store) FinalizeRuntime(ctx context.Context, req domain.RuntimeFinalization) ([]domain.StreamEvent, error) {
	var events []domain.StreamEvent
	err := s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		events = events[:0]
		now := s.now()
		if req.ConfirmedLaunch > 0 {
			if err := s.clearRuntimeLeaseTx(ctx, q, req.SessionID, req.ConfirmedLaunch); err != nil {
				return err
			}
		}

		var err error
		events, err = s.cancelPendingDialogsTx(ctx, q, req.SessionID, req.DialogIDs, now)
		if err != nil {
			return err
		}
		if req.ConfirmedLaunch > 0 {
			for _, id := range req.ChildStreamIDs {
				row, err := q.InterruptSubagentStream(ctx, db.InterruptSubagentStreamParams{
					SessionID:  req.SessionID,
					ID:         id,
					FinishedAt: ptrTimeToNull(&now),
				})
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				if err != nil {
					return fmt.Errorf("interrupt subagent stream %q: %w", id, err)
				}
				childEvents, err := s.appendSubagentInterruptionTx(ctx, q, row, "", now)
				if err != nil {
					return err
				}
				events = append(events, childEvents...)
			}
		}
		if terminal := req.Terminal; terminal != nil {
			ev, err := s.appendEventTx(ctx, q, req.SessionID, terminal.StreamID, terminal.TurnID, terminal.Kind, terminal.PayloadJSON, now)
			if err != nil {
				return err
			}
			events = append(events, ev)
		}
		if req.Status != "" {
			if err := s.updateSessionStatusTx(ctx, tx, q, req.SessionID, req.Status, now); err != nil {
				return err
			}
		}
		if req.Status != "" || req.NotifySandboxReset {
			ev, err := s.appendSessionUpdateTx(ctx, tx, q, req.SessionID, now)
			if err != nil {
				return err
			}
			events = append(events, ev)
		}
		return nil
	})
	if err == nil && isQuiescentSessionStatus(req.Status) {
		s.scheduleHistoryCompaction(req.SessionID)
	}
	return events, err
}

func isQuiescentSessionStatus(status domain.SessionStatus) bool {
	return status == domain.SessionStatusIdle ||
		status == domain.SessionStatusInterrupted ||
		status == domain.SessionStatusError
}

func (s *Store) CompleteRootTurn(
	ctx context.Context,
	sessionID string,
	event domain.NewStreamEvent,
	nextStatus domain.SessionStatus,
	pauseQueue bool,
) (domain.Session, []domain.StreamEvent, error) {
	var (
		updated domain.Session
		events  []domain.StreamEvent
	)
	err := s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		events = events[:0]
		if _, err := q.GetSessionActiveLaunch(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "complete root turn session lookup")
		}
		now := s.now()
		if pauseQueue {
			pauseEv, err := s.setQueuePausedTx(ctx, q, sessionID, true)
			if err != nil {
				return err
			}
			events = append(events, pauseEv)
		}
		createdAt := event.CreatedAt
		if createdAt.IsZero() {
			createdAt = now
		}
		turnEv, err := s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), event.TurnID, event.Kind, event.PayloadJSON, createdAt)
		if err != nil {
			return err
		}
		events = append(events, turnEv)
		if err := s.updateSessionStatusTx(ctx, tx, q, sessionID, nextStatus, now); err != nil {
			return err
		}
		if event.TurnID != "" && nextStatus == domain.SessionStatusIdle && !pauseQueue {
			if err := snoozeAfterRegistration(ctx, tx, sessionID, event.TurnID, now); err != nil {
				return err
			}
		}
		sess, sessEv, err := s.appendSessionUpdateWithSessionTx(ctx, tx, q, sessionID, now)
		if err != nil {
			return err
		}
		if sess.NativeSessionID != "" {
			if err := q.AdvanceSessionHarnessThreadSeq(ctx, db.AdvanceSessionHarnessThreadSeqParams{
				SessionID:       sessionID,
				Harness:         sess.Harness,
				NativeSessionID: sess.NativeSessionID,
				LastSeenSeq:     turnEv.Seq,
				UpdatedAt:       formatTime(now),
			}); err != nil {
				return mapSQLiteErr(err, "advance session harness thread seq")
			}
		}
		updated = sess
		events = append(events, sessEv)
		return nil
	})
	if err != nil {
		return domain.Session{}, nil, err
	}
	if isQuiescentSessionStatus(nextStatus) {
		s.scheduleHistoryCompaction(sessionID)
	}
	return updated, events, nil
}

func (s *Store) updateSessionStatusTx(
	ctx context.Context,
	tx *sql.Tx,
	q *db.Queries,
	sessionID string,
	status domain.SessionStatus,
	now time.Time,
) error {
	current, err := getSessionAtTx(ctx, tx, q, sessionID, now)
	if err != nil {
		return err
	}
	nowStr := formatTime(now)
	affected, err := q.UpdateSessionRuntime(ctx, db.UpdateSessionRuntimeParams{
		Status:          string(status),
		NativeSessionID: current.NativeSessionID,
		UpdatedAt:       nowStr,
		ID:              sessionID,
	})
	if err != nil {
		return mapSQLiteErr(err, "update session runtime")
	}
	if affected == 0 {
		return fmt.Errorf("update session runtime %q: %w", sessionID, domain.ErrNotFound)
	}
	_, err = maybeAutoWakeOnStatusTx(ctx, q, current, status, nowStr)
	return err
}

func (s *Store) appendSessionUpdateTx(ctx context.Context, dbtx db.DBTX, q *db.Queries, sessionID string, now time.Time) (domain.StreamEvent, error) {
	_, ev, err := s.appendSessionUpdateWithSessionTx(ctx, dbtx, q, sessionID, now)
	return ev, err
}

func (s *Store) appendSessionUpdateWithSessionTx(ctx context.Context, dbtx db.DBTX, q *db.Queries, sessionID string, now time.Time) (domain.Session, domain.StreamEvent, error) {
	sess, err := getSessionAtTx(ctx, dbtx, q, sessionID, now)
	if err != nil {
		return domain.Session{}, domain.StreamEvent{}, err
	}
	ev, err := s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindSession, domain.SessionEventPayload{
		Kind: domain.StreamEventKindSession, Action: domain.SessionMutationUpdated, Session: &sess,
	}, now)
	if err != nil {
		return domain.Session{}, domain.StreamEvent{}, err
	}
	return sess, ev, nil
}

func (s *Store) ClearRuntimeLease(ctx context.Context, sessionID string, launchID int64) error {
	return s.withWriterTx(ctx, func(q *db.Queries) error {
		return s.clearRuntimeLeaseTx(ctx, q, sessionID, launchID)
	})
}

func (s *Store) clearRuntimeLeaseTx(ctx context.Context, q *db.Queries, sessionID string, launchID int64) error {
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
		// Releasing a process is not user activity. Preserve the session's
		// sort position, including when the release clears stale project roots.
		row, err := q.GetSessionByID(ctx, sessionID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if row.SandboxRestartRequired == 0 {
			return nil
		}
		if err := q.SetSessionSandboxRestartRequired(ctx, db.SetSessionSandboxRestartRequiredParams{
			SandboxRestartRequired: 0,
			UpdatedAt:              row.UpdatedAt,
			ID:                     sessionID,
		}); err != nil {
			return fmt.Errorf("clear sandbox_restart_required: %w", err)
		}
	}
	return nil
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
