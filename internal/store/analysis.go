package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

// Check visibility inside the same transaction that reads or changes history.
func checkAnalysisAccess(ctx context.Context, q *db.Queries, id string) error {
	if !domain.IsAgent(ctx) && !domain.IsLegacyPeer(ctx) {
		return nil
	}
	a, err := q.ScheduleAccess(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || domain.IsAgent(ctx) && a.Analysis != "" || domain.IsLegacyPeer(ctx) && a.Background != "" {
		return domain.ErrForbidden
	}
	return nil
}

// An observer must never see a reserved result without its delivery attempt.
// A failed intake also rolls back the source position and schedule receipt.
func (s *Store) beginObservationTx(ctx context.Context, q *db.Queries, id string, change domain.ScheduleUpdate) (*domain.StreamEvent, error) {
	req := change.Input
	if change.Result == nil || change.Result.Analysis == nil || change.Result.Analysis.AttemptID == "" {
		if req != nil {
			return nil, domain.ErrConflict
		}
		return nil, nil
	}
	run := change.Result.Analysis
	if req == nil || req.Intake == nil || req.SessionID != id || req.Mode != domain.InputModeSend || req.Origin != domain.MessageOriginScheduleAnalysis ||
		req.TurnID == "" || req.TurnID != run.TurnID || req.AttemptID != run.AttemptID ||
		change.Rule.Analysis == nil || change.Rule.Analysis.Pending != req.AttemptID {
		return nil, domain.ErrConflict
	}
	lease, err := s.beginDirectInputTx(ctx, q, *req)
	if err != nil {
		return nil, err
	}
	if lease.Replayed || lease.Event == nil {
		return nil, domain.ErrConflict
	}
	return lease.Event, nil
}

// Delivery and completion are independent. Never infer success from an ACK.
func projectAnalysis(ctx context.Context, tx *sql.Tx, q *db.Queries, id string, run *domain.AnalysisRun) error {
	if run == nil || run.AttemptID == "" {
		return nil
	}
	a, err := q.GetDeliveryAttempt(ctx, run.AttemptID)
	if errors.Is(err, sql.ErrNoRows) {
		run.TurnID = ""
		var state string
		var charge int
		err = tx.QueryRowContext(ctx, `SELECT c.delivery_state, p.charge
 FROM command_intake c JOIN playbook_attempts p ON c.attempt_id=p.attempt_id
 WHERE c.session_id=? AND c.attempt_id=? AND c.attempt_id<>'' AND c.target_deleted=1`, id, run.AttemptID).Scan(&state, &charge)
		if errors.Is(err, sql.ErrNoRows) {
			run.Status, run.Reason = "interrupted", "before_intake"
			return nil
		}
		if err != nil {
			return err
		}
		run.Status, run.Reason = "deleted", string(domain.DeliveryStateUncertain)
		if charge == 0 {
			run.Reason = string(domain.DeliveryStateNotSent)
		} else if state == string(domain.DeliveryStateDelivered) {
			run.Reason = state
		}
		run.DeliveryState = run.Reason
		return nil
	}
	if err != nil {
		return err
	}
	if a.SessionID != id {
		return domain.ErrForbidden
	}
	run.Status = a.State
	run.DeliveryState = a.State
	switch domain.DeliveryState(a.State) {
	case domain.DeliveryStateNotSent:
		run.Status, run.Reason = "blocked", a.ErrorCode
	case domain.DeliveryStateDelivered:
		var payload string
		err = tx.QueryRowContext(ctx, `SELECT payload_json FROM stream_events WHERE session_id=? AND turn_id=? AND kind='turn'
 AND json_extract(payload_json,'$.deliveryAttemptId') IS NULL
 AND json_extract(payload_json,'$.deliveryState') IS NULL
 AND json_extract(payload_json,'$.deliveryEvidence') IS NULL
 AND json_extract(payload_json,'$.status') IN ('completed','failed','interrupted','uncertain')
 ORDER BY seq DESC LIMIT 1`, id, run.TurnID).Scan(&payload)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var turn domain.TurnEventPayload
		if err = json.Unmarshal([]byte(payload), &turn); err != nil {
			return err
		}
		run.Status, run.Reason = string(turn.Status), turn.ErrorCode
	}
	return nil
}
