package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

var _ domain.IntakeStore = (*Store)(nil)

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
		receipt = domain.IntakeReceipt{
			Address:   address,
			Operation: domain.IntakeOperation(row.Operation),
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
	if identity == nil {
		return s.withWriterTx(ctx, mutate)
	}
	if identity.Operation != operation {
		return fmt.Errorf("command operation %q cannot commit through %q", identity.Operation, operation)
	}

	return s.withWriterTx(ctx, func(q *db.Queries) error {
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
		if err := mutate(q); err != nil {
			return err
		}
		r := result()
		if r.State == "" {
			r.State = domain.IntakeApplied
		}
		return mapSQLiteErr(q.InsertCommandIntake(ctx, db.InsertCommandIntakeParams{
			CommandID: key, NodeID: meta.NodeID, NodeEpoch: meta.NodeEpoch, Operation: string(operation), SessionID: r.SessionID, Fingerprint: identity.Fingerprint,
			State: string(r.State), ResultID: r.ResultID, AttemptID: r.AttemptID,
			DeliveryState: string(r.DeliveryState), Seq: r.Seq, Reason: r.Reason, TargetDeleted: boolToInt64(r.TargetDeleted), CreatedAt: formatTime(s.now()),
		}), "insert command receipt")
	})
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
