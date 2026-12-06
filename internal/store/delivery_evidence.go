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

// validateTurnEventForAppendTx ensures that any delivery-addressed turn event
// written through AppendEvents is a well-formed delivery evidence observation
// whose session, stream, turn, and attempt match the authoritative intake record.
func validateTurnEventForAppendTx(
	ctx context.Context,
	q *db.Queries,
	sessionID, resolvedStreamID string,
	ne domain.NewStreamEvent,
) error {
	if ne.Kind != domain.StreamEventKindTurn {
		return nil
	}
	var payload domain.TurnEventPayload
	if err := json.Unmarshal(ne.PayloadJSON, &payload); err != nil {
		return fmt.Errorf("%w: invalid turn event payload", domain.ErrBadRequest)
	}
	if payload.DeliveryAttemptID == "" && payload.DeliveryEvidence == "" && payload.DeliveryState == "" {
		return nil
	}
	if payload.Kind != domain.StreamEventKindTurn {
		return fmt.Errorf("%w: delivery evidence payload must have kind=turn", domain.ErrBadRequest)
	}
	if payload.Status != domain.TurnStatusStarted {
		return fmt.Errorf("%w: delivery evidence payload must have status=started", domain.ErrBadRequest)
	}
	if payload.DeliveryState != "" {
		return fmt.Errorf("%w: delivery evidence payload must not set deliveryState", domain.ErrBadRequest)
	}
	if payload.DeliveryAttemptID == "" || strings.TrimSpace(payload.DeliveryAttemptID) != payload.DeliveryAttemptID {
		return fmt.Errorf("%w: delivery evidence requires valid deliveryAttemptId", domain.ErrBadRequest)
	}
	if !payload.DeliveryEvidence.Valid() {
		return fmt.Errorf("%w: unsupported deliveryEvidence %q", domain.ErrBadRequest, payload.DeliveryEvidence)
	}
	if !domain.IsSafeDeliveryErrorCode(payload.ErrorCode) {
		return fmt.Errorf("%w: invalid delivery evidence errorCode", domain.ErrBadRequest)
	}
	if payload.ErrorMessage != "" || payload.Usage != nil {
		return fmt.Errorf("%w: delivery evidence payload must not include errorMessage or usage", domain.ErrBadRequest)
	}
	if ne.TurnID == "" || strings.TrimSpace(ne.TurnID) != ne.TurnID {
		return fmt.Errorf("%w: delivery evidence requires turnId", domain.ErrBadRequest)
	}

	attemptRow, err := q.GetDeliveryAttempt(ctx, payload.DeliveryAttemptID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: unknown delivery attempt %q", domain.ErrBadRequest, payload.DeliveryAttemptID)
		}
		return fmt.Errorf("lookup delivery attempt for evidence: %w", err)
	}
	if attemptRow.SessionID != sessionID {
		return fmt.Errorf("%w: delivery attempt %q does not belong to session", domain.ErrBadRequest, payload.DeliveryAttemptID)
	}

	origin, err := q.GetMessageEventTurnByAttempt(ctx, db.GetMessageEventTurnByAttemptParams{
		SessionID: sessionID,
		AttemptID: payload.DeliveryAttemptID,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: missing intake message for delivery attempt %q", domain.ErrBadRequest, payload.DeliveryAttemptID)
		}
		return fmt.Errorf("lookup message turn for delivery evidence: %w", err)
	}
	if origin.StreamID != resolvedStreamID || origin.TurnID == "" || origin.TurnID != ne.TurnID {
		return fmt.Errorf("%w: delivery evidence address mismatch for attempt %q", domain.ErrBadRequest, payload.DeliveryAttemptID)
	}
	return nil
}
