package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func (s *Store) promoteQueuedForDirectInputTx(
	ctx context.Context,
	q *db.Queries,
	sessionID string,
	ref domain.SteerQueuedMessageRef,
	now time.Time,
) (domain.QueuedMessage, domain.StreamEvent, error) {
	if ref.ID == "" || strings.TrimSpace(ref.ID) != ref.ID || ref.Version < 1 {
		return domain.QueuedMessage{}, domain.StreamEvent{}, fmt.Errorf("%w: invalid queuedMessage reference", domain.ErrBadRequest)
	}
	row, err := q.GetQueuedMessage(ctx, db.GetQueuedMessageParams{
		ID:        ref.ID,
		SessionID: sessionID,
	})
	if err != nil {
		return domain.QueuedMessage{}, domain.StreamEvent{}, mapSQLiteErr(err, "get queued message for steer")
	}
	state := domain.QueuedMessageState(row.State)
	if state != domain.QueuedMessageStateQueued && state != domain.QueuedMessageStatePaused {
		return domain.QueuedMessage{}, domain.StreamEvent{}, fmt.Errorf("queued message %q in state %q cannot be promoted: %w", ref.ID, state, domain.ErrConflict)
	}
	if row.Version != ref.Version {
		return domain.QueuedMessage{}, domain.StreamEvent{}, fmt.Errorf("queued message %q version %d does not match expected %d: %w", ref.ID, row.Version, ref.Version, domain.ErrConflict)
	}
	ambiguous, err := q.HasQueuedAmbiguousAttempt(ctx, db.HasQueuedAmbiguousAttemptParams{
		SessionID: sessionID,
		SourceID:  ref.ID,
	})
	if err != nil {
		return domain.QueuedMessage{}, domain.StreamEvent{}, fmt.Errorf("check queued ambiguous attempts: %w", err)
	}
	if ambiguous != 0 {
		return domain.QueuedMessage{}, domain.StreamEvent{}, fmt.Errorf("queued message %q has an ambiguous delivery attempt: %w", ref.ID, domain.ErrConflict)
	}
	msg, err := queuedMessageFromRow(row)
	if err != nil {
		return domain.QueuedMessage{}, domain.StreamEvent{}, err
	}
	if !domain.HasInputContent(msg.Text, msg.Attachments) && len(msg.SecretFiles) == 0 {
		return domain.QueuedMessage{}, domain.StreamEvent{}, fmt.Errorf("%w: queued message %q has no text, attachments, or secret files to steer", domain.ErrBadRequest, ref.ID)
	}
	affected, err := q.DeleteQueuedMessageByID(ctx, db.DeleteQueuedMessageByIDParams{
		ID:        ref.ID,
		SessionID: sessionID,
	})
	if err != nil {
		return domain.QueuedMessage{}, domain.StreamEvent{}, mapSQLiteErr(err, "delete promoted queued message")
	}
	if affected == 0 {
		return domain.QueuedMessage{}, domain.StreamEvent{}, fmt.Errorf("delete promoted queued message %q: %w", ref.ID, domain.ErrNotFound)
	}
	queuePausedInt, err := q.GetSessionQueuePaused(ctx, sessionID)
	if err != nil {
		return domain.QueuedMessage{}, domain.StreamEvent{}, mapSQLiteErr(err, "get session queue_paused")
	}
	qEv, err := s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindQueue, domain.QueueEventPayload{
		Kind:        domain.StreamEventKindQueue,
		Action:      domain.QueueActionDeleted,
		QueuePaused: queuePausedInt != 0,
		MessageID:   msg.ID,
	}, now)
	if err != nil {
		return domain.QueuedMessage{}, domain.StreamEvent{}, err
	}
	return msg, qEv, nil
}
