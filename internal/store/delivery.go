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

		ev, err = s.appendDeliveryEventTx(ctx, q, attemptRow, state, errCode, now)
		if err != nil {
			return err
		}
		if domain.DeliverySourceKind(attemptRow.SourceKind) == domain.DeliverySourceQueue {
			ev, err = s.finalizeQueuedDeliveryTx(ctx, q, attemptRow.SessionID, attemptRow.SourceID, state, now)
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

func (s *Store) appendDeliveryEventTx(
	ctx context.Context,
	q *db.Queries,
	attempt db.DeliveryAttempt,
	state domain.DeliveryState,
	errCode string,
	now time.Time,
) (domain.StreamEvent, error) {
	streamID := rootStreamID(attempt.SessionID)
	turnID := ""
	msg, err := q.GetMessageEventTurnByAttempt(ctx, db.GetMessageEventTurnByAttemptParams{
		SessionID: attempt.SessionID,
		AttemptID: attempt.AttemptID,
	})
	if err == nil {
		streamID, turnID = msg.StreamID, msg.TurnID
	} else if !errors.Is(err, sql.ErrNoRows) {
		return domain.StreamEvent{}, fmt.Errorf("lookup message turn by delivery attempt: %w", err)
	}

	return s.appendEventTx(ctx, q, attempt.SessionID, streamID, turnID, domain.StreamEventKindTurn, domain.TurnEventPayload{
		Kind:              domain.StreamEventKindTurn,
		Status:            turnStatusForDelivery(state),
		DeliveryAttemptID: attempt.AttemptID,
		DeliveryState:     state,
		ErrorCode:         errCode,
	}, now)
}

func (s *Store) MarkInflightUncertain(ctx context.Context) (int64, error) {
	var total int64

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		now := s.now()
		nowStr := formatTime(now)
		nowNull := sql.NullString{String: nowStr, Valid: true}

		answering, err := q.MarkAnsweringDialogsUncertain(ctx, nowNull)
		if err != nil {
			return fmt.Errorf("mark answering dialogs uncertain: %w", err)
		}
		attempts, err := q.MarkDispatchingAttemptsUncertain(ctx, nowNull)
		if err != nil {
			return fmt.Errorf("mark dispatching attempts uncertain: %w", err)
		}
		queued, err := q.MarkDispatchingQueuedUncertain(ctx, nowStr)
		if err != nil {
			return fmt.Errorf("mark dispatching queued uncertain: %w", err)
		}
		expired, err := q.MarkPendingDialogsExpired(ctx, nowNull)
		if err != nil {
			return fmt.Errorf("mark pending dialogs expired: %w", err)
		}
		interrupted, err := q.MarkActiveSessionsInterrupted(ctx, nowStr)
		if err != nil {
			return fmt.Errorf("mark active sessions interrupted: %w", err)
		}

		for _, attempt := range attempts {
			if err := s.appendRecoveryEventsTx(ctx, q, attempt, now); err != nil {
				return err
			}
		}
		for _, row := range expired {
			if err := s.appendDialogRecoveryEvent(ctx, q, row, now); err != nil {
				return err
			}
		}
		for _, id := range interrupted {
			session, err := getSessionTx(ctx, q, id)
			if err != nil {
				return err
			}
			if _, err := s.appendEventTx(ctx, q, id, rootStreamID(id), "", domain.StreamEventKindSession, domain.SessionEventPayload{
				Kind: domain.StreamEventKindSession, Action: domain.SessionMutationUpdated, Session: &session,
			}, now); err != nil {
				return err
			}
		}
		total = int64(len(attempts)+len(expired)+len(interrupted)) + queued + answering
		return nil
	})
	return total, err
}

func (s *Store) appendRecoveryEventsTx(ctx context.Context, q *db.Queries, attempt db.DeliveryAttempt, now time.Time) error {
	if domain.DeliverySourceKind(attempt.SourceKind) == domain.DeliverySourceDialog {
		row, err := q.GetDialogByRequestID(ctx, attempt.SourceID)
		if err != nil {
			return mapSQLiteErr(err, "load dialog for crash recovery")
		}
		return s.appendDialogRecoveryEvent(ctx, q, row, now)
	}

	_, err := s.appendDeliveryEventTx(ctx, q, attempt, domain.DeliveryStateUncertain, attempt.ErrorCode, now)
	if err != nil || domain.DeliverySourceKind(attempt.SourceKind) != domain.DeliverySourceQueue {
		return err
	}
	msg, err := loadOptionalQueuedMessageTx(ctx, q, attempt.SessionID, attempt.SourceID)
	if err != nil {
		return err
	}
	paused, err := q.GetSessionQueuePaused(ctx, attempt.SessionID)
	if err != nil {
		return mapSQLiteErr(err, "load queue state for crash recovery")
	}
	_, err = s.appendEventTx(ctx, q, attempt.SessionID, rootStreamID(attempt.SessionID), "", domain.StreamEventKindQueue, domain.QueueEventPayload{
		Kind:        domain.StreamEventKindQueue,
		Action:      domain.QueueActionUncertain,
		QueuePaused: paused != 0,
		Message:     msg,
		MessageID:   attempt.SourceID,
	}, now)
	return err
}

func (s *Store) appendDialogRecoveryEvent(ctx context.Context, q *db.Queries, row db.Dialog, now time.Time) error {
	dialog, err := dialogFromRow(row)
	if err != nil {
		return err
	}
	_, err = s.appendEventTx(ctx, q, dialog.SessionID, dialog.StreamID, "", domain.StreamEventKindDialog, domain.DialogEventPayload{
		Kind: domain.StreamEventKindDialog, Dialog: dialog,
	}, now)
	return err
}

func (s *Store) CanReplaceMissingNativeSession(ctx context.Context, sessionID, preWriteAttemptID string) (bool, error) {
	allowed, err := db.New(s.readers).CanReplaceMissingNativeSession(ctx, db.CanReplaceMissingNativeSessionParams{
		SessionID: sessionID, PreWriteAttemptID: preWriteAttemptID,
	})
	return allowed.Bool, err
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
