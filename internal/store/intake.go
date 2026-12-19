package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func (s *Store) GetIntakeReceipt(ctx context.Context, address domain.IntakeAddress) (domain.IntakeReceipt, string, error) {
	var receipt domain.IntakeReceipt
	var fingerprint string
	err := s.withReaderTx(ctx, func(q *db.Queries) error {
		row, err := q.GetCommandIntake(ctx, address.CommandID)
		if err != nil {
			return mapSQLiteErr(err, "get command receipt")
		}
		if row.NodeID != address.NodeID || row.NodeEpoch != address.NodeEpoch {
			return fmt.Errorf("command receipt belongs to another generation: %w", domain.ErrNotFound)
		}
		acceptedAt, err := parseTime(row.CreatedAt)
		if err != nil {
			return fmt.Errorf("load command receipt time: %w", err)
		}
		receipt = domain.IntakeReceipt{
			Address: address, Operation: domain.IntakeOperation(row.Operation), AcceptedAt: acceptedAt,
			IntakeResult: domain.IntakeResult{
				SessionID: row.SessionID, ResultID: row.ResultID, AttemptID: row.AttemptID,
				State: domain.IntakeState(row.State), Seq: row.Seq, TargetDeleted: row.TargetDeleted != 0,
				DeliveryState: domain.DeliveryState(row.DeliveryState), Reason: row.Reason,
			},
		}
		fingerprint = row.Fingerprint
		if row.AttemptID != "" && !receipt.TargetDeleted {
			attempt, err := q.GetDeliveryAttempt(ctx, row.AttemptID)
			if err != nil {
				return mapSQLiteErr(err, "get command delivery attempt")
			}
			receipt.DeliveryState = domain.DeliveryState(attempt.State)
			receipt.Reason = attempt.ErrorCode
		}
		if row.Operation == string(domain.IntakeInput) && row.ResultID != "" {
			// The receipt for an enqueue proves that the item entered the
			// queue. The associated dispatch attempt is a separate fact.
			return nil
		}
		switch receipt.DeliveryState {
		case domain.DeliveryStateDispatching:
			receipt.State = domain.IntakeAccepted
		case domain.DeliveryStateUncertain:
			receipt.State = domain.IntakeUncertain
		case domain.DeliveryStateNotSent:
			receipt.State = domain.IntakeFailed
		case domain.DeliveryStateDelivered:
			receipt.State = domain.IntakeApplied
		}
		if receipt.TargetDeleted && receipt.State == domain.IntakeAccepted {
			receipt.State = domain.IntakeUncertain
			receipt.Reason = "target_deleted"
		}
		return nil
	})
	return receipt, fingerprint, err
}

func (s *Store) withIntakeTx(
	ctx context.Context,
	identity *domain.IntakeIdentity,
	operation domain.IntakeOperation,
	mutate func(*db.Queries) error,
	result func() domain.IntakeResult,
) error {
	return s.withIntakeTxSQL(ctx, identity, operation, func(_ *sql.Tx, q *db.Queries) error {
		return mutate(q)
	}, result)
}

func (s *Store) withIntakeTxSQL(
	ctx context.Context,
	identity *domain.IntakeIdentity,
	operation domain.IntakeOperation,
	mutate func(*sql.Tx, *db.Queries) error,
	result func() domain.IntakeResult,
) error {
	return s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		return s.applyIntakeTx(ctx, q, identity, operation, func() error {
			return mutate(tx, q)
		}, result)
	})
}

// A schedule check and the input it causes have distinct command identities
// but must commit together. Apply each receipt against the caller's transaction.
func (s *Store) applyIntakeTx(ctx context.Context, q *db.Queries, identity *domain.IntakeIdentity,
	operation domain.IntakeOperation, mutate func() error, result func() domain.IntakeResult) error {
	if identity == nil {
		return mutate()
	}
	if identity.Operation != operation {
		return fmt.Errorf("command operation %q cannot commit through %q", identity.Operation, operation)
	}

	meta, err := q.GetNodeMeta(ctx)
	if err != nil {
		return fmt.Errorf("load command owner: %w", err)
	}
	if meta.NodeID != identity.Address.NodeID || meta.NodeEpoch != identity.Address.NodeEpoch {
		return fmt.Errorf("%w: command belongs to a different node generation", domain.ErrConflict)
	}
	key := identity.Address.CommandID
	if _, err := q.GetCommandIntake(ctx, key); err == nil {
		return domain.IntakeConflict()
	} else if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check command key: %w", err)
	}
	occupied, err := q.HasOldCommandKey(ctx, key)
	if err != nil {
		return fmt.Errorf("check old command key: %w", err)
	}
	if occupied.Bool {
		return domain.IntakeConflict()
	}
	if err := mutate(); err != nil {
		return err
	}
	r := result()
	if r.State == "" {
		r.State = domain.IntakeApplied
	}
	var fence int64
	if r.State == domain.IntakeAccepted && r.SessionID != "" {
		fence, err = q.GetSessionIntakeFence(ctx, r.SessionID)
		if err != nil {
			return mapSQLiteErr(err, "get command target generation")
		}
	}
	return mapSQLiteErr(q.InsertCommandIntake(ctx, db.InsertCommandIntakeParams{
		CommandID: key, NodeID: meta.NodeID, NodeEpoch: meta.NodeEpoch, Operation: string(operation), SessionID: r.SessionID, Fingerprint: identity.Fingerprint,
		State: string(r.State), ResultID: r.ResultID, AttemptID: r.AttemptID,
		DeliveryState: string(r.DeliveryState), Seq: r.Seq, Reason: r.Reason, TargetDeleted: boolToInt64(r.TargetDeleted), CreatedAt: formatTime(s.now()), Fence: fence,
	}), "insert command receipt")
}

func checkNewCommandKey(ctx context.Context, q *db.Queries, key string) error {
	if key == "" {
		return nil
	}
	if _, err := q.GetCommandIntake(ctx, key); err == nil {
		return domain.IntakeConflict()
	} else if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check command key: %w", err)
	}
	return nil
}

func (s *Store) MarkIntakeWritePossible(ctx context.Context, address domain.IntakeAddress) (bool, error) {
	var marked bool
	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		row, err := q.GetCommandIntake(ctx, address.CommandID)
		if err != nil {
			return mapSQLiteErr(err, "load command write boundary")
		}
		if row.NodeID != address.NodeID || row.NodeEpoch != address.NodeEpoch {
			return domain.IntakeConflict()
		}
		affected, err := q.MarkCommandWritePossible(ctx, address.CommandID)
		marked = affected != 0
		return mapSQLiteErr(err, "mark possible driver write")
	})
	return marked, err
}

func (s *Store) PendingIntakeWork(ctx context.Context) ([]domain.PendingIntake, error) {
	var pending []domain.PendingIntake
	err := s.withReaderTx(ctx, func(q *db.Queries) error {
		rows, err := q.ListPendingCommandWork(ctx)
		if err != nil {
			return fmt.Errorf("list accepted command work: %w", err)
		}
		for _, row := range rows {
			fence, err := q.GetSessionIntakeFence(ctx, row.SessionID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("check accepted command target: %w", err)
			}
			pending = append(pending, domain.PendingIntake{
				Address:   domain.IntakeAddress{NodeID: row.NodeID, NodeEpoch: row.NodeEpoch, CommandID: row.CommandID},
				Operation: domain.IntakeOperation(row.Operation), SessionID: row.SessionID, AttemptID: row.AttemptID, ResultID: row.ResultID,
				WritePossible: row.WritePossible != 0, TargetCurrent: err == nil && row.Fence == fence,
			})
		}
		return nil
	})
	return pending, err
}

func (s *Store) GetAcceptedInput(ctx context.Context, sessionID, attemptID string) (domain.AcceptedInput, error) {
	row, err := db.New(s.readers).GetMessageEventTurnByAttempt(ctx, db.GetMessageEventTurnByAttemptParams{
		SessionID: sessionID, AttemptID: attemptID,
	})
	if err != nil {
		return domain.AcceptedInput{}, mapSQLiteErr(err, "load accepted user input")
	}
	var data domain.MessageEventPayload
	if err := json.Unmarshal([]byte(row.PayloadJson), &data); err != nil {
		return domain.AcceptedInput{}, fmt.Errorf("load accepted input payload: %w", err)
	}
	return domain.AcceptedInput{Origin: data.Origin, TurnID: row.TurnID, Text: data.Text, Attachments: data.Attachments, SecretFiles: data.SecretFiles}, nil
}

// Pause the entire FIFO after a restore changes owner generation. Keeping
// all entries together preserves order when the user explicitly resumes.
func (s *Store) PauseRestoredIntakeQueues(ctx context.Context) error {
	return s.withWriterTx(ctx, func(q *db.Queries) error {
		sessions, err := q.ListRestoredIntakeQueues(ctx)
		if err != nil {
			return err
		}
		for _, sessionID := range sessions {
			if _, err := s.setQueuePausedTx(ctx, q, sessionID, true); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) ListRunnableIntakeQueues(ctx context.Context) ([]string, error) {
	return db.New(s.readers).ListRunnableIntakeQueues(ctx)
}

func (s *Store) CompleteStandaloneIntake(ctx context.Context, address domain.IntakeAddress, state domain.IntakeState, reason string) error {
	return s.withWriterTx(ctx, func(q *db.Queries) error {
		_, err := q.CompleteStandaloneIntake(ctx, db.CompleteStandaloneIntakeParams{
			CommandKey: address.CommandID, NextState: string(state), Reason: reason,
		})
		return mapSQLiteErr(err, "complete external command outcome")
	})
}

func (s *Store) BeginIntakeUpload(ctx context.Context, identity domain.IntakeIdentity, sessionID, attachmentID string) error {
	return s.withIntakeTx(ctx, &identity, domain.IntakeUpload, func(q *db.Queries) error {
		_, err := q.GetSessionByID(ctx, sessionID)
		return mapSQLiteErr(err, "validate attachment session")
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: sessionID, ResultID: attachmentID, State: domain.IntakeAccepted}
	})
}

func bindQueuedCommandAttemptTx(ctx context.Context, q *db.Queries, message domain.QueuedMessage, attemptID string) (*domain.IntakeIdentity, error) {
	owner, err := q.BindQueuedCommandAttempt(ctx, db.BindQueuedCommandAttemptParams{
		AttemptID: attemptID, CommandID: message.IntakeCommandID, SessionID: message.SessionID, MessageID: message.ID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, mapSQLiteErr(err, "bind queued command to delivery attempt")
	}
	return &domain.IntakeIdentity{
		Address:   domain.IntakeAddress{CommandID: message.IntakeCommandID, NodeID: owner.NodeID, NodeEpoch: owner.NodeEpoch},
		Operation: domain.IntakeInput,
	}, nil
}

func (s *Store) GetUnwrittenQueuedLease(ctx context.Context, sessionID string) (*domain.QueuedDispatchLease, error) {
	var lease *domain.QueuedDispatchLease
	err := s.withReaderTx(ctx, func(q *db.Queries) error {
		var err error
		lease, err = getUnwrittenQueuedLeaseTx(ctx, q, sessionID)
		return err
	})
	return lease, err
}

func getUnwrittenQueuedLeaseTx(ctx context.Context, q *db.Queries, sessionID string) (*domain.QueuedDispatchLease, error) {
	address, err := q.GetUnwrittenQueuedCommand(ctx, sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, mapSQLiteErr(err, "find unwritten queued command")
	}
	message, err := loadOptionalQueuedMessageTx(ctx, q, sessionID, address.MessageID)
	if err != nil {
		return nil, err
	}
	if message == nil {
		return nil, fmt.Errorf("load claimed queue message: %w", domain.ErrNotFound)
	}
	event, err := q.GetMessageEventTurnByAttempt(ctx, db.GetMessageEventTurnByAttemptParams{
		SessionID: sessionID, AttemptID: address.AttemptID,
	})
	if err != nil {
		return nil, mapSQLiteErr(err, "load accepted queue dispatch message")
	}
	return &domain.QueuedDispatchLease{
		Intake: &domain.IntakeIdentity{
			Address:   domain.IntakeAddress{NodeID: address.NodeID, NodeEpoch: address.NodeEpoch, CommandID: address.CommandID},
			Operation: domain.IntakeInput,
		},
		Message: *message, AttemptID: address.AttemptID, TurnID: event.TurnID,
	}, nil
}
