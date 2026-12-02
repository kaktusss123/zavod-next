package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func (s *Store) LookupReceipt(
	ctx context.Context,
	commandID, op, targetID, bodyHash string,
) (*domain.CommandReceipt, error) {
	return lookupReceiptTx(ctx, db.New(s.readers), commandID, op, targetID, bodyHash)
}

func (s *Store) BeginDirectInput(
	ctx context.Context,
	req domain.BeginDirectInputReq,
) (domain.DirectInputLease, error) {
	var lease domain.DirectInputLease

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		if _, err := q.GetSessionActiveLaunch(ctx, req.SessionID); err != nil {
			return mapSQLiteErr(err, "begin direct input session lookup")
		}

		if req.CommandID != "" {
			receipt, err := lookupReceiptTx(ctx, q, req.CommandID, opSubmitInput, req.SessionID, req.BodyHash)
			if err != nil {
				return err
			}
			if receipt != nil {
				attempt, err := attemptFromReceiptTx(ctx, q, receipt)
				if err != nil {
					return err
				}
				lease = domain.DirectInputLease{
					Replayed: true,
					Receipt:  *receipt,
					Attempt:  attempt,
					Event:    nil,
				}
				return nil
			}
		}

		now := s.now()
		nowStr := formatTime(now)
		attemptID := req.AttemptID
		if attemptID == "" {
			attemptID = uuid.NewString()
		}
		sourceID := req.CommandID
		if sourceID == "" {
			sourceID = attemptID
		}

		if err := q.InsertDeliveryAttempt(ctx, db.InsertDeliveryAttemptParams{
			AttemptID:     attemptID,
			SessionID:     req.SessionID,
			SourceKind:    string(domain.DeliverySourceInput),
			SourceID:      sourceID,
			SourceVersion: 1,
			State:         string(domain.DeliveryStateDispatching),
			ErrorCode:     "",
			CreatedAt:     nowStr,
		}); err != nil {
			return mapSQLiteErr(err, "insert direct input delivery attempt")
		}

		attempt := domain.DeliveryAttempt{
			AttemptID:     attemptID,
			SessionID:     req.SessionID,
			SourceKind:    domain.DeliverySourceInput,
			SourceID:      sourceID,
			SourceVersion: 1,
			State:         domain.DeliveryStateDispatching,
			CreatedAt:     now,
		}

		ev, err := s.appendEventTx(ctx, q, req.SessionID, req.StreamID, req.TurnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind:              domain.StreamEventKindMessage,
			Role:              "user",
			Text:              req.Text,
			Attachments:       req.Attachments,
			DeliveryAttemptID: attemptID,
			DeliveryState:     domain.DeliveryStateDispatching,
		}, now)
		if err != nil {
			return err
		}

		var receipt domain.CommandReceipt
		if req.CommandID != "" {
			rawAttempt, err := json.Marshal(attempt)
			if err != nil {
				return fmt.Errorf("marshal direct input receipt: %w", err)
			}
			if err := q.InsertCommandReceipt(ctx, db.InsertCommandReceiptParams{
				CommandID:  req.CommandID,
				SessionID:  req.SessionID,
				Operation:  opSubmitInput,
				TargetID:   req.SessionID,
				BodyHash:   req.BodyHash,
				ResultJson: string(rawAttempt),
				CreatedAt:  nowStr,
			}); err != nil {
				return mapSQLiteErr(err, "insert direct input receipt")
			}
			receipt = domain.CommandReceipt{
				CommandID:  req.CommandID,
				SessionID:  req.SessionID,
				Operation:  opSubmitInput,
				TargetID:   req.SessionID,
				BodyHash:   req.BodyHash,
				ResultJSON: json.RawMessage(rawAttempt),
				CreatedAt:  now,
			}
		}

		if err := q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
			UpdatedAt: nowStr,
			ID:        req.SessionID,
		}); err != nil {
			return mapSQLiteErr(err, "touch session updated_at")
		}

		lease = domain.DirectInputLease{
			Replayed: false,
			Receipt:  receipt,
			Attempt:  attempt,
			Event:    &ev,
		}
		return nil
	})
	return lease, err
}

func (s *Store) FinishDelivery(
	ctx context.Context,
	attemptID string,
	state domain.DeliveryState,
	errCode string,
) (domain.StreamEvent, error) {
	var ev domain.StreamEvent

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		attemptRow, err := q.GetDeliveryAttempt(ctx, attemptID)
		if err != nil {
			return mapSQLiteErr(err, "get delivery attempt")
		}

		now := s.now()
		nowStr := formatTime(now)
		if _, err := q.UpdateDeliveryAttemptState(ctx, db.UpdateDeliveryAttemptStateParams{
			State:      string(state),
			ErrorCode:  errCode,
			FinishedAt: sql.NullString{String: nowStr, Valid: true},
			AttemptID:  attemptID,
		}); err != nil {
			return mapSQLiteErr(err, "update delivery attempt state")
		}

		if domain.DeliverySourceKind(attemptRow.SourceKind) == domain.DeliverySourceQueue {
			streamID := rootStreamID(attemptRow.SessionID)
			turnID := ""
			if msgMeta, lookupErr := q.GetMessageEventTurnByAttempt(ctx, db.GetMessageEventTurnByAttemptParams{
				SessionID: attemptRow.SessionID,
				AttemptID: attemptID,
			}); lookupErr == nil {
				if msgMeta.StreamID != "" {
					streamID = msgMeta.StreamID
				}
				turnID = msgMeta.TurnID
			} else if !errors.Is(lookupErr, sql.ErrNoRows) {
				return fmt.Errorf("lookup queued message turn by attempt: %w", lookupErr)
			}

			if _, err := s.appendEventTx(ctx, q, attemptRow.SessionID, streamID, turnID, domain.StreamEventKindTurn, domain.TurnEventPayload{
				Kind:              domain.StreamEventKindTurn,
				Status:            turnStatusForDelivery(state),
				DeliveryAttemptID: attemptID,
				DeliveryState:     state,
				ErrorCode:         errCode,
			}, now); err != nil {
				return err
			}

			ev, err = s.finalizeQueuedDeliveryTx(ctx, q, attemptRow.SessionID, attemptRow.SourceID, state, now)
			if err != nil {
				return err
			}
		} else {
			ev, err = s.appendEventTx(ctx, q, attemptRow.SessionID, rootStreamID(attemptRow.SessionID), "", domain.StreamEventKindTurn, domain.TurnEventPayload{
				Kind:              domain.StreamEventKindTurn,
				Status:            turnStatusForDelivery(state),
				DeliveryAttemptID: attemptID,
				DeliveryState:     state,
				ErrorCode:         errCode,
			}, now)
			if err != nil {
				return err
			}
		}

		return mapSQLiteErr(q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
			UpdatedAt: nowStr,
			ID:        attemptRow.SessionID,
		}), "touch session updated_at")
	})
	return ev, err
}

func (s *Store) MarkInflightUncertain(ctx context.Context) (int64, error) {
	var total int64

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		nowStr := formatTime(s.now())
		nowNull := sql.NullString{String: nowStr, Valid: true}

		n1, err := q.MarkDispatchingAttemptsUncertain(ctx, nowNull)
		if err != nil {
			return fmt.Errorf("mark dispatching attempts uncertain: %w", err)
		}
		n2, err := q.MarkDispatchingQueuedUncertain(ctx, nowStr)
		if err != nil {
			return fmt.Errorf("mark dispatching queued uncertain: %w", err)
		}
		n3, err := q.MarkAnsweringDialogsUncertain(ctx, nowNull)
		if err != nil {
			return fmt.Errorf("mark answering dialogs uncertain: %w", err)
		}
		n4, err := q.MarkPendingDialogsExpired(ctx, nowNull)
		if err != nil {
			return fmt.Errorf("mark pending dialogs expired: %w", err)
		}
		n5, err := q.MarkActiveSessionsInterrupted(ctx, nowStr)
		if err != nil {
			return fmt.Errorf("mark active sessions interrupted: %w", err)
		}

		total = n1 + n2 + n3 + n4 + n5
		if total > 0 {
			if _, err := q.IncrementLastSeq(ctx); err != nil {
				return fmt.Errorf("increment seq after mark inflight uncertain: %w", err)
			}
		}
		return nil
	})
	return total, err
}

func (s *Store) finalizeQueuedDeliveryTx(
	ctx context.Context,
	q *db.Queries,
	sessionID, msgID string,
	state domain.DeliveryState,
	now time.Time,
) (domain.StreamEvent, error) {
	queuePausedInt, err := q.GetSessionQueuePaused(ctx, sessionID)
	if err != nil {
		return domain.StreamEvent{}, mapSQLiteErr(err, "get session queue_paused")
	}
	queuePaused := queuePausedInt != 0
	nowStr := formatTime(now)

	switch state {
	case domain.DeliveryStateDelivered:
		if _, err := q.DeleteQueuedMessageByID(ctx, db.DeleteQueuedMessageByIDParams{
			ID:        msgID,
			SessionID: sessionID,
		}); err != nil {
			return domain.StreamEvent{}, mapSQLiteErr(err, "delete delivered queued message")
		}
		return s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindQueue, domain.QueueEventPayload{
			Kind:        domain.StreamEventKindQueue,
			Action:      domain.QueueActionDeleted,
			QueuePaused: queuePaused,
			MessageID:   msgID,
		}, now)

	case domain.DeliveryStateNotSent:
		nextState := domain.QueuedMessageStateQueued
		if queuePaused {
			nextState = domain.QueuedMessageStatePaused
		}
		if _, err := q.UpdateQueuedMessageState(ctx, db.UpdateQueuedMessageStateParams{
			State:     string(nextState),
			UpdatedAt: nowStr,
			ID:        msgID,
			SessionID: sessionID,
		}); err != nil {
			return domain.StreamEvent{}, mapSQLiteErr(err, "restore not_sent queued message")
		}
		msgPtr, err := loadOptionalQueuedMessageTx(ctx, q, sessionID, msgID)
		if err != nil {
			return domain.StreamEvent{}, err
		}
		return s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindQueue, domain.QueueEventPayload{
			Kind:        domain.StreamEventKindQueue,
			Action:      domain.QueueActionUpdated,
			QueuePaused: queuePaused,
			Message:     msgPtr,
			MessageID:   msgID,
		}, now)

	default:
		if _, err := q.UpdateQueuedMessageState(ctx, db.UpdateQueuedMessageStateParams{
			State:     string(domain.QueuedMessageStateUncertain),
			UpdatedAt: nowStr,
			ID:        msgID,
			SessionID: sessionID,
		}); err != nil {
			return domain.StreamEvent{}, mapSQLiteErr(err, "mark queued message uncertain")
		}
		msgPtr, err := loadOptionalQueuedMessageTx(ctx, q, sessionID, msgID)
		if err != nil {
			return domain.StreamEvent{}, err
		}
		return s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindQueue, domain.QueueEventPayload{
			Kind:        domain.StreamEventKindQueue,
			Action:      domain.QueueActionUncertain,
			QueuePaused: queuePaused,
			Message:     msgPtr,
			MessageID:   msgID,
		}, now)
	}
}

func loadOptionalQueuedMessageTx(
	ctx context.Context,
	q *db.Queries,
	sessionID, msgID string,
) (*domain.QueuedMessage, error) {
	row, err := q.GetQueuedMessage(ctx, db.GetQueuedMessageParams{
		ID:        msgID,
		SessionID: sessionID,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, mapSQLiteErr(err, "load queued message")
	}
	msg, err := queuedMessageFromRow(row)
	if err != nil {
		return nil, err
	}
	return &msg, nil
}

func lookupReceiptTx(
	ctx context.Context,
	q *db.Queries,
	commandID, op, targetID, bodyHash string,
) (*domain.CommandReceipt, error) {
	row, err := q.GetCommandReceipt(ctx, db.GetCommandReceiptParams{
		CommandID: commandID,
		Operation: op,
		TargetID:  targetID,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get command receipt: %w", err)
	}
	if row.BodyHash != bodyHash {
		return nil, fmt.Errorf("command receipt body_hash mismatch for %q: %w", commandID, domain.ErrConflict)
	}
	createdAt, err := parseTime(row.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("parse receipt created_at: %w", err)
	}
	return &domain.CommandReceipt{
		CommandID:  row.CommandID,
		SessionID:  row.SessionID,
		Operation:  row.Operation,
		TargetID:   row.TargetID,
		BodyHash:   row.BodyHash,
		ResultJSON: json.RawMessage(row.ResultJson),
		CreatedAt:  createdAt,
	}, nil
}

func attemptFromReceiptTx(
	ctx context.Context,
	q *db.Queries,
	receipt *domain.CommandReceipt,
) (domain.DeliveryAttempt, error) {
	var saved domain.DeliveryAttempt
	if err := json.Unmarshal(receipt.ResultJSON, &saved); err != nil {
		return domain.DeliveryAttempt{}, fmt.Errorf("unmarshal delivery attempt receipt: %w", err)
	}
	if saved.AttemptID != "" {
		row, err := q.GetDeliveryAttempt(ctx, saved.AttemptID)
		if err == nil {
			return deliveryAttemptFromRow(row)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return domain.DeliveryAttempt{}, fmt.Errorf("reload delivery attempt: %w", err)
		}
	}
	return saved, nil
}

func deliveryAttemptFromRow(r db.DeliveryAttempt) (domain.DeliveryAttempt, error) {
	createdAt, err := parseTime(r.CreatedAt)
	if err != nil {
		return domain.DeliveryAttempt{}, fmt.Errorf("parse delivery attempt created_at: %w", err)
	}
	finishedAt, err := nullTimeToPtr(r.FinishedAt)
	if err != nil {
		return domain.DeliveryAttempt{}, fmt.Errorf("parse delivery attempt finished_at: %w", err)
	}
	return domain.DeliveryAttempt{
		AttemptID:     r.AttemptID,
		SessionID:     r.SessionID,
		SourceKind:    domain.DeliverySourceKind(r.SourceKind),
		SourceID:      r.SourceID,
		SourceVersion: r.SourceVersion,
		State:         domain.DeliveryState(r.State),
		ErrorCode:     r.ErrorCode,
		CreatedAt:     createdAt,
		FinishedAt:    finishedAt,
	}, nil
}

func turnStatusForDelivery(state domain.DeliveryState) domain.TurnStatus {
	switch state {
	case domain.DeliveryStateDelivered:
		return domain.TurnStatusStarted
	case domain.DeliveryStateUncertain:
		return domain.TurnStatusUncertain
	case domain.DeliveryStateNotSent:
		return domain.TurnStatusFailed
	default:
		return domain.TurnStatusFailed
	}
}
