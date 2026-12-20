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

func pendingAnalysis(status string) bool {
	return status == "preparing" || status == "dispatching" || status == "delivered"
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
		var writePossible int64
		err = tx.QueryRowContext(ctx, `SELECT delivery_state, write_possible
 FROM command_intake
 WHERE session_id=? AND attempt_id=? AND attempt_id<>'' AND operation='submit_input' AND target_deleted=1`, id, run.AttemptID).Scan(&state, &writePossible)
		if errors.Is(err, sql.ErrNoRows) {
			run.Status, run.Reason = "interrupted", "before_intake"
			return nil
		}
		if err != nil {
			return err
		}
		run.Status, run.Reason = "deleted", string(domain.DeliveryStateUncertain)
		switch domain.DeliveryState(state) {
		case domain.DeliveryStateNotSent:
			run.Reason = string(domain.DeliveryStateNotSent)
		case domain.DeliveryStateDispatching:
			if writePossible == 0 {
				run.Reason = string(domain.DeliveryStateNotSent)
			}
		case domain.DeliveryStateDelivered:
			run.Reason = string(domain.DeliveryStateDelivered)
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
