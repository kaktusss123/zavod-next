package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

var _ domain.SessionHandoffStore = (*Store)(nil)

func (s *Store) GetSessionHarnessThread(ctx context.Context, sessionID, harness string) (*domain.SessionHarnessThread, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(harness) == "" {
		return nil, fmt.Errorf("%w: sessionId and harness are required", domain.ErrBadRequest)
	}
	row, err := db.New(s.readers).GetSessionHarnessThread(ctx, db.GetSessionHarnessThreadParams{
		SessionID: sessionID,
		Harness:   harness,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, mapSQLiteErr(err, "get session harness thread")
	}
	updatedAt, err := parseTime(row.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("parse session_harness_threads updated_at: %w", err)
	}
	return &domain.SessionHarnessThread{
		SessionID:       row.SessionID,
		Harness:         row.Harness,
		NativeSessionID: row.NativeSessionID,
		LastSeenSeq:     row.LastSeenSeq,
		UpdatedAt:       updatedAt,
	}, nil
}

func (s *Store) HasSessionNativeThread(ctx context.Context, sessionID, harness, nativeSessionID string) (bool, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(harness) == "" || strings.TrimSpace(nativeSessionID) == "" {
		return false, nil
	}
	has, err := db.New(s.readers).HasSessionNativeThread(ctx, db.HasSessionNativeThreadParams{
		SessionID:       sessionID,
		Harness:         harness,
		NativeSessionID: nativeSessionID,
	})
	if err != nil {
		return false, mapSQLiteErr(err, "check session native thread")
	}
	return has != 0, nil
}

func (s *Store) CommitSessionHandoff(
	ctx context.Context,
	cmd domain.CommitSessionHandoffCmd,
) (domain.Session, []domain.StreamEvent, error) {
	if strings.TrimSpace(cmd.SessionID) == "" || strings.TrimSpace(cmd.ToHarness) == "" {
		return domain.Session{}, nil, fmt.Errorf("%w: sessionId and toHarness are required", domain.ErrBadRequest)
	}

	var (
		updated domain.Session
		events  []domain.StreamEvent
	)
	err := s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		events = events[:0]
		now := s.now()
		nowStr := formatTime(now)

		current, err := getSessionAtTx(ctx, tx, q, cmd.SessionID, now)
		if err != nil {
			return err
		}
		if cmd.FromHarness != "" && current.Harness != cmd.FromHarness {
			return fmt.Errorf("%w: session harness changed concurrently", domain.ErrConflict)
		}
		if current.Harness == cmd.ToHarness {
			return fmt.Errorf("%w: target harness must differ from current harness", domain.ErrBadRequest)
		}

		maxSeq, err := q.GetMaxSessionEventSeq(ctx, cmd.SessionID)
		if err != nil {
			return mapSQLiteErr(err, "get max session event seq for handoff")
		}

		outgoingNativeID := current.NativeSessionID
		if outgoingNativeID == "" && cmd.FromNativeID != "" {
			outgoingNativeID = cmd.FromNativeID
		}
		if outgoingNativeID != "" {
			// If the outgoing harness still had an undelivered handoff brief, it never
			// observed intermediate turns; preserve its prior last_seen_seq instead of advancing it.
			if current.PendingHandoffPath == "" {
				if err := q.AdvanceSessionHarnessThreadSeq(ctx, db.AdvanceSessionHarnessThreadSeqParams{
					SessionID:       cmd.SessionID,
					Harness:         current.Harness,
					NativeSessionID: outgoingNativeID,
					LastSeenSeq:     maxSeq,
					UpdatedAt:       nowStr,
				}); err != nil {
					return mapSQLiteErr(err, "save outgoing session harness thread")
				}
			} else {
				if err := q.SyncOpenedSessionHarnessThread(ctx, db.SyncOpenedSessionHarnessThreadParams{
					SessionID:       cmd.SessionID,
					Harness:         current.Harness,
					NativeSessionID: outgoingNativeID,
					UpdatedAt:       nowStr,
				}); err != nil {
					return mapSQLiteErr(err, "preserve outgoing session harness thread")
				}
			}
		}

		affected, err := q.UpdateSessionHandoff(ctx, db.UpdateSessionHandoffParams{
			Harness:            cmd.ToHarness,
			ModelID:            cmd.ToModelID,
			ThinkingLevel:      cmd.ToThinkingLevel,
			ServiceTier:        cmd.ToServiceTier,
			PermissionMode:     cmd.ToPermissionMode,
			NativeSessionID:    cmd.ToNativeID,
			PendingHandoffPath: cmd.PendingHandoffPath,
			Status:             string(domain.SessionStatusIdle),
			UpdatedAt:          nowStr,
			ID:                 cmd.SessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "update session for handoff")
		}
		if affected == 0 {
			return fmt.Errorf("handoff session %q: %w", cmd.SessionID, domain.ErrNotFound)
		}

		if err := q.UpdateRootStreamHarness(ctx, db.UpdateRootStreamHarnessParams{
			Harness:   cmd.ToHarness,
			ModelID:   cmd.ToModelID,
			ID:        rootStreamID(cmd.SessionID),
			SessionID: cmd.SessionID,
		}); err != nil {
			return mapSQLiteErr(err, "update root stream harness")
		}

		if cmd.ToNativeID == "" {
			if err := q.DeleteNativeSessionOrigin(ctx, cmd.SessionID); err != nil {
				return mapSQLiteErr(err, "clear native session origin on handoff")
			}
		} else {
			if err := q.RecordOpenedNativeSession(ctx, db.RecordOpenedNativeSessionParams{
				SessionID:       cmd.SessionID,
				NativeSessionID: cmd.ToNativeID,
			}); err != nil {
				return mapSQLiteErr(err, "sync native session origin on delta handoff")
			}
		}

		if cmd.PauseQueue && !current.QueuePaused {
			hasQueued, err := q.HasQueuedMessages(ctx, cmd.SessionID)
			if err != nil {
				return mapSQLiteErr(err, "check queued messages on handoff")
			}
			if hasQueued != 0 {
				pauseEv, err := s.setQueuePausedTx(ctx, q, cmd.SessionID, true)
				if err != nil {
					return err
				}
				events = append(events, pauseEv)
			}
		}

		payload := cmd.EventPayload
		payload.Kind = domain.StreamEventKindHandoff
		if payload.FromHarness == "" {
			payload.FromHarness = current.Harness
		}
		if payload.ToHarness == "" {
			payload.ToHarness = cmd.ToHarness
		}
		handoffEv, err := s.appendEventTx(ctx, q, cmd.SessionID, rootStreamID(cmd.SessionID), "", domain.StreamEventKindHandoff, payload, now)
		if err != nil {
			return err
		}
		events = append(events, handoffEv)

		sess, sessEv, err := s.appendSessionUpdateWithSessionTx(ctx, tx, q, cmd.SessionID, now)
		if err != nil {
			return err
		}
		updated = sess
		events = append(events, sessEv)
		return nil
	})
	if err != nil {
		return domain.Session{}, nil, err
	}
	return updated, events, nil
}

func (s *Store) ClearPendingHandoff(ctx context.Context, sessionID, expectedPath string) error {
	if strings.TrimSpace(sessionID) == "" || expectedPath == "" {
		return nil
	}
	return s.withWriterTx(ctx, func(q *db.Queries) error {
		_, err := q.ClearSessionPendingHandoff(ctx, db.ClearSessionPendingHandoffParams{
			ID:                 sessionID,
			PendingHandoffPath: expectedPath,
		})
		return mapSQLiteErr(err, "clear pending handoff path")
	})
}

func (s *Store) ResetStaleDeltaHandoff(
	ctx context.Context,
	sessionID, harness, newPendingHandoffPath string,
) (domain.Session, domain.StreamEvent, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(harness) == "" {
		return domain.Session{}, domain.StreamEvent{}, fmt.Errorf("%w: sessionId and harness are required", domain.ErrBadRequest)
	}
	var (
		updated domain.Session
		ev      domain.StreamEvent
	)
	err := s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		now := s.now()
		if err := q.DeleteSessionHarnessThread(ctx, db.DeleteSessionHarnessThreadParams{
			SessionID: sessionID,
			Harness:   harness,
		}); err != nil {
			return mapSQLiteErr(err, "delete stale session harness thread")
		}
		if err := q.DeleteNativeSessionOrigin(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "delete stale native session origin")
		}
		affected, err := q.ResetSessionStaleNativeThread(ctx, db.ResetSessionStaleNativeThreadParams{
			PendingHandoffPath: newPendingHandoffPath,
			UpdatedAt:          formatTime(now),
			ID:                 sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "reset stale native thread")
		}
		if affected == 0 {
			return fmt.Errorf("reset stale native thread %q: %w", sessionID, domain.ErrNotFound)
		}
		sess, sessEv, err := s.appendSessionUpdateWithSessionTx(ctx, tx, q, sessionID, now)
		if err != nil {
			return err
		}
		updated = sess
		ev = sessEv
		return nil
	})
	return updated, ev, err
}

// ReadHandoffSourceEvents reads root-stream events strictly after afterSeq,
// excluding all secret-marked payloads, secret tool calls, and secret dialogs
// using the session's authoritative secret projection.
func (s *Store) ReadHandoffSourceEvents(ctx context.Context, sessionID string, afterSeq int64) ([]domain.StreamEvent, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	var out []domain.StreamEvent
	err := s.withReaderTx(ctx, func(q *db.Queries) error {
		if _, err := q.GetSessionByID(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "read handoff source events session lookup")
		}
		secrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, true)
		if err != nil {
			return err
		}
		rows, err := q.ListRootStreamEventsAfter(ctx, db.ListRootStreamEventsAfterParams{
			SessionID: sessionID,
			StreamID:  rootStreamID(sessionID),
			Seq:       afterSeq,
		})
		if err != nil {
			return fmt.Errorf("list root stream events after %d: %w", afterSeq, err)
		}

		out = make([]domain.StreamEvent, 0, len(rows))
		for _, r := range rows {
			if r.SecretToolCallID != "" {
				continue
			}
			raw := []byte(r.PayloadJson)
			if domain.HasSecretMarkerJSON(raw) {
				continue
			}
			kind := domain.StreamEventKind(r.Kind)
			switch kind {
			case domain.StreamEventKindToolCall:
				var tc domain.ToolCallEventPayload
				if err := json.Unmarshal(raw, &tc); err != nil {
					continue
				}
				if secrets.isToolCallSecret(r.StreamID, r.TurnID, tc) || tc.SecretFile != nil {
					continue
				}
			case domain.StreamEventKindDialog:
				var dp domain.DialogEventPayload
				if err := json.Unmarshal(raw, &dp); err != nil {
					continue
				}
				if secrets.isDialogSecret(r.StreamID, dp.Dialog.PayloadJSON, dp.Dialog.SchemaJSON, dp.Dialog.AnswerJSON) {
					continue
				}
			}
			ev, err := streamEventFromRow(r, secrets)
			if err != nil {
				return err
			}
			out = append(out, ev)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ReadLatestSessionPlan returns the most recent non-secret root-stream plan payload, if any.
func (s *Store) ReadLatestSessionPlan(ctx context.Context, sessionID string) (*domain.PlanEventPayload, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	var latest *domain.PlanEventPayload
	err := s.withReaderTx(ctx, func(q *db.Queries) error {
		if _, err := q.GetSessionByID(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "read latest session plan lookup")
		}
		rows, err := q.ListRootPlanEventsDesc(ctx, db.ListRootPlanEventsDescParams{
			SessionID: sessionID,
			StreamID:  rootStreamID(sessionID),
		})
		if err != nil {
			return fmt.Errorf("list root plan events: %w", err)
		}
		for _, r := range rows {
			raw := []byte(r.PayloadJson)
			if domain.HasSecretMarkerJSON(raw) {
				continue
			}
			var payload domain.PlanEventPayload
			if err := json.Unmarshal(raw, &payload); err != nil {
				continue
			}
			if len(payload.Entries) > 0 {
				latest = &payload
				return nil
			}
		}
		return nil
	})
	return latest, err
}
