package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func pendingExecution(status string) bool {
	return status == "preparing" || status == "dispatching" || status == "delivered"
}

// recordScheduleTurnEventTx persists terminal root turn outcomes directly onto
// session_schedule_results and bumps schedule access seq while the turn event
// is written, so signal queries and execution projection never depend on
// uncompacted stream_events rows after history chunk sealing.
func recordScheduleTurnEventTx(ctx context.Context, q *db.Queries, ev domain.StreamEvent) error {
	if ev.StreamID != rootStreamID(ev.SessionID) || ev.TurnID == "" {
		return nil
	}
	var tp domain.TurnEventPayload
	if err := json.Unmarshal(ev.PayloadJSON, &tp); err != nil || tp.Status == "" || tp.Status == domain.TurnStatusStarted {
		return nil
	}
	if tp.DeliveryAttemptID != "" || tp.DeliveryState != "" || tp.DeliveryEvidence != "" {
		return q.SignalScheduleChange(ctx, db.SignalScheduleChangeParams{
			SessionID: ev.SessionID,
			TurnID:    ev.TurnID,
			Seq:       ev.Seq,
		})
	}
	if tp.OutcomeConfidence == domain.TurnOutcomeConfidenceObserved {
		return nil
	}
	switch tp.Status {
	case domain.TurnStatusCompleted, domain.TurnStatusFailed, domain.TurnStatusInterrupted, domain.TurnStatusUncertain:
	default:
		return nil
	}
	stopped := tp.Status == domain.TurnStatusInterrupted && tp.ErrorCode == "stopped"
	ruleID, err := q.RecordScheduleTurnOutcome(ctx, db.RecordScheduleTurnOutcomeParams{
		SessionID:  ev.SessionID,
		TurnID:     ev.TurnID,
		TurnStatus: string(tp.Status),
		TurnError:  tp.ErrorCode,
		Stopped:    boolToInt64(stopped),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if stopped {
		if err := refreshWatchAlert(ctx, q, ev.SessionID, ruleID, ev.Seq); err != nil {
			return err
		}
	}
	return q.InvalidateScheduleChecks(ctx, db.InvalidateScheduleChecksParams{SessionID: ev.SessionID, Seq: ev.Seq})
}

// Delivery and completion are independent. Never infer success from an ACK.
func projectExecution(ctx context.Context, q *db.Queries, id string, run *domain.ScheduleExecution, turnStatus, turnError string) error {
	if run == nil || run.AttemptID == "" {
		return nil
	}
	a, err := q.GetDeliveryAttempt(ctx, run.AttemptID)
	if errors.Is(err, sql.ErrNoRows) {
		run.TurnID = ""
		run.Status, run.Reason = "blocked", "before_intake"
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
	case domain.DeliveryStateDelivered, domain.DeliveryStateUncertain:
		// The driver can report the exact turn's outcome after the delivery
		// receipt was lost. Keep the receipt and its safety guards intact.
		if turnStatus != "" {
			run.Status, run.Reason = turnStatus, turnError
		}
	}
	return nil
}
