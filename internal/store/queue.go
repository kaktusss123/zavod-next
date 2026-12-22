package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func (s *Store) EnqueueMessage(
	ctx context.Context,
	cmd domain.EnqueueCmd,
) (domain.QueuedMessage, *domain.CommandReceipt, *domain.StreamEvent, error) {
	var (
		msg     domain.QueuedMessage
		receipt *domain.CommandReceipt
		ev      *domain.StreamEvent
	)

	err := s.withIntakeTx(ctx, cmd.Intake, domain.IntakeInput, func(q *db.Queries) error {
		queuePausedInt, err := q.GetSessionQueuePaused(ctx, cmd.SessionID)
		if err != nil {
			return mapSQLiteErr(err, "enqueue message session lookup")
		}
		queuePaused := queuePausedInt != 0

		if cmd.CommandID != "" {
			existing, err := lookupInputReceiptTx(ctx, q, domain.SubmitInputCmd{
				CommandID: cmd.CommandID, SessionID: cmd.SessionID, Mode: domain.InputModeQueue,
			}, cmd.BodyHash, false)
			if err != nil {
				return err
			}
			if existing != nil {
				msg, err = queuedMessageFromReceipt(existing)
				receipt = existing
				return err
			}
		}

		pos, err := q.GetNextQueuePosition(ctx, cmd.SessionID)
		if err != nil {
			return fmt.Errorf("get next queue position: %w", err)
		}

		now := s.now()
		nowStr := formatTime(now)
		msgID := cmd.MessageID
		if msgID == "" {
			msgID = uuid.NewString()
		}
		attachmentsJSON, err := marshalAttachments(cmd.Attachments)
		if err != nil {
			return fmt.Errorf("marshal queue attachments: %w", err)
		}
		secretFilesJSON, err := marshalSecretFileRefs(cmd.SecretFiles)
		if err != nil {
			return fmt.Errorf("marshal queue secret files: %w", err)
		}

		initialState := domain.QueuedMessageStateQueued
		if queuePaused {
			initialState = domain.QueuedMessageStatePaused
		}

		if err := q.InsertQueuedMessage(ctx, db.InsertQueuedMessageParams{
			ID:              msgID,
			SessionID:       cmd.SessionID,
			Position:        pos,
			IntakeCommandID: cmd.CommandID,
			Version:         1,
			Text:            cmd.Text,
			AttachmentsJson: attachmentsJSON,
			SecretFilesJson: secretFilesJSON,
			Origin:          "",
			State:           string(initialState),
			CreatedAt:       nowStr,
			UpdatedAt:       nowStr,
		}); err != nil {
			return mapSQLiteErr(err, "insert queued message")
		}

		attachments := cmd.Attachments
		if attachments == nil {
			attachments = []domain.AttachmentRef{}
		}
		msg = domain.QueuedMessage{
			ID:              msgID,
			SessionID:       cmd.SessionID,
			Position:        pos,
			IntakeCommandID: cmd.CommandID,
			Version:         1,
			Text:            cmd.Text,
			Attachments:     attachments,
			SecretFiles:     cmd.SecretFiles,
			State:           initialState,
			CreatedAt:       now,
			UpdatedAt:       now,
		}

		restored, err := restoreSessionFromArchiveTx(ctx, q, cmd.SessionID, nowStr)
		if err != nil {
			return err
		}
		if _, err := clearSessionSnoozeTx(ctx, q, cmd.SessionID, nowStr); err != nil {
			return err
		}

		createdEv, err := s.appendEventTx(ctx, q, cmd.SessionID, rootStreamID(cmd.SessionID), "", domain.StreamEventKindQueue, domain.QueueEventPayload{
			Kind:                domain.StreamEventKindQueue,
			Action:              domain.QueueActionEnqueued,
			QueuePaused:         queuePaused,
			Message:             &msg,
			MessageID:           msg.ID,
			RestoredFromArchive: restored,
		}, now)
		if err != nil {
			return err
		}

		if cmd.Intake == nil && cmd.CommandID != "" {
			rawMsg, err := json.Marshal(msg)
			if err != nil {
				return fmt.Errorf("marshal enqueue receipt: %w", err)
			}
			if err := q.InsertCommandReceipt(ctx, db.InsertCommandReceiptParams{
				CommandID:  cmd.CommandID,
				SessionID:  cmd.SessionID,
				Operation:  opEnqueueMessage,
				TargetID:   cmd.SessionID,
				BodyHash:   cmd.BodyHash,
				ResultJson: string(rawMsg),
				CreatedAt:  nowStr,
			}); err != nil {
				return mapSQLiteErr(err, "insert enqueue receipt")
			}
		}

		if !restored {
			if err := q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
				UpdatedAt: nowStr,
				ID:        cmd.SessionID,
			}); err != nil {
				return mapSQLiteErr(err, "touch session updated_at")
			}
		}

		ev = &createdEv
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: cmd.SessionID, ResultID: msg.ID, Seq: ev.Seq}
	})
	return msg, receipt, ev, err
}

func queuedMessageFromReceipt(receipt *domain.CommandReceipt) (domain.QueuedMessage, error) {
	var message domain.QueuedMessage
	if err := json.Unmarshal(receipt.ResultJSON, &message); err != nil {
		return domain.QueuedMessage{}, fmt.Errorf("unmarshal enqueue receipt: %w", err)
	}
	return message, nil
}

func (s *Store) GetQueuedMessage(ctx context.Context, sessionID, msgID string) (domain.QueuedMessage, error) {
	row, err := db.New(s.readers).GetQueuedMessage(ctx, db.GetQueuedMessageParams{
		ID: msgID, SessionID: sessionID,
	})
	if err != nil {
		return domain.QueuedMessage{}, mapSQLiteErr(err, "get queued message")
	}
	return queuedMessageFromRow(row)
}

func (s *Store) UpdateQueuedMessage(
	ctx context.Context,
	sessionID, msgID, text string,
) (domain.QueuedMessage, domain.StreamEvent, error) {
	return s.updateQueuedMessage(ctx, sessionID, msgID, nil, text, nil)
}

func (s *Store) UpdateQueuedMessageVersion(
	ctx context.Context,
	sessionID, msgID string,
	expectedVersion int64,
	text string,
) (domain.QueuedMessage, domain.StreamEvent, error) {
	return s.UpdateQueuedMessageCommand(ctx, sessionID, msgID, expectedVersion, text, nil)
}

func (s *Store) UpdateQueuedMessageCommand(ctx context.Context, sessionID, msgID string, expectedVersion int64, text string, intake *domain.IntakeIdentity) (domain.QueuedMessage, domain.StreamEvent, error) {
	if expectedVersion < 1 {
		return domain.QueuedMessage{}, domain.StreamEvent{}, fmt.Errorf("%w: expected version must be >= 1", domain.ErrBadRequest)
	}
	return s.updateQueuedMessage(ctx, sessionID, msgID, &expectedVersion, text, intake)
}

func (s *Store) updateQueuedMessage(
	ctx context.Context,
	sessionID, msgID string,
	expectedVersion *int64,
	text string,
	intake *domain.IntakeIdentity,
) (domain.QueuedMessage, domain.StreamEvent, error) {
	var (
		updated domain.QueuedMessage
		ev      domain.StreamEvent
	)

	err := s.withIntakeTx(ctx, intake, domain.IntakeEditQueue, func(q *db.Queries) error {
		row, err := q.GetQueuedMessage(ctx, db.GetQueuedMessageParams{
			ID:        msgID,
			SessionID: sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "get queued message")
		}
		prevState := domain.QueuedMessageState(row.State)
		state := prevState
		if state != domain.QueuedMessageStateQueued && state != domain.QueuedMessageStatePaused && state != domain.QueuedMessageStateOversized {
			return fmt.Errorf("queued message %q in state %q cannot be updated: %w", msgID, state, domain.ErrConflict)
		}
		if expectedVersion != nil && row.Version != *expectedVersion {
			return fmt.Errorf("queued message %q version %d does not match expected %d: %w", msgID, row.Version, *expectedVersion, domain.ErrConflict)
		}

		queuePausedInt, err := q.GetSessionQueuePaused(ctx, sessionID)
		if err != nil {
			return mapSQLiteErr(err, "get session queue_paused")
		}
		if state == domain.QueuedMessageStateOversized {
			state = domain.QueuedMessageStateQueued
			if queuePausedInt != 0 {
				state = domain.QueuedMessageStatePaused
			}
		}
		becameRunnable := prevState != domain.QueuedMessageStateQueued && state == domain.QueuedMessageStateQueued

		now := s.now()
		nowStr := formatTime(now)
		affected, err := q.UpdateQueuedMessageText(ctx, db.UpdateQueuedMessageTextParams{
			Text:      text,
			State:     string(state),
			UpdatedAt: nowStr,
			ID:        msgID,
			SessionID: sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "update queued message text")
		}
		if affected == 0 {
			return fmt.Errorf("update queued message %q: %w", msgID, domain.ErrNotFound)
		}

		reloaded, err := q.GetQueuedMessage(ctx, db.GetQueuedMessageParams{
			ID:        msgID,
			SessionID: sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "reload queued message")
		}
		updated, err = queuedMessageFromRow(reloaded)
		if err != nil {
			return err
		}

		var restored bool
		if becameRunnable {
			restored, err = restoreSessionFromArchiveTx(ctx, q, sessionID, nowStr)
			if err != nil {
				return err
			}
		}
		if state == domain.QueuedMessageStateQueued {
			if _, err := clearSessionSnoozeTx(ctx, q, sessionID, nowStr); err != nil {
				return err
			}
		}

		ev, err = s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindQueue, domain.QueueEventPayload{
			Kind:                domain.StreamEventKindQueue,
			Action:              domain.QueueActionUpdated,
			QueuePaused:         queuePausedInt != 0,
			Message:             &updated,
			MessageID:           updated.ID,
			RestoredFromArchive: restored,
		}, now)
		if err != nil {
			return err
		}

		if !restored {
			return mapSQLiteErr(q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
				UpdatedAt: nowStr,
				ID:        sessionID,
			}), "touch session updated_at")
		}
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: sessionID, ResultID: msgID, Seq: ev.Seq}
	})
	return updated, ev, err
}

func (s *Store) DeleteQueuedMessage(
	ctx context.Context,
	sessionID, msgID string,
) (domain.StreamEvent, error) {
	return s.deleteQueuedMessage(ctx, sessionID, msgID, nil, nil)
}

func (s *Store) DeleteQueuedMessageVersion(
	ctx context.Context,
	sessionID, msgID string,
	expectedVersion int64,
) (domain.StreamEvent, error) {
	return s.DeleteQueuedMessageCommand(ctx, sessionID, msgID, expectedVersion, nil)
}

func (s *Store) DeleteQueuedMessageCommand(ctx context.Context, sessionID, msgID string, expectedVersion int64, intake *domain.IntakeIdentity) (domain.StreamEvent, error) {
	if expectedVersion < 1 {
		return domain.StreamEvent{}, fmt.Errorf("%w: expected version must be >= 1", domain.ErrBadRequest)
	}
	return s.deleteQueuedMessage(ctx, sessionID, msgID, &expectedVersion, intake)
}

func (s *Store) deleteQueuedMessage(
	ctx context.Context,
	sessionID, msgID string,
	expectedVersion *int64,
	intake *domain.IntakeIdentity,
) (domain.StreamEvent, error) {
	var ev domain.StreamEvent

	err := s.withIntakeTx(ctx, intake, domain.IntakeDeleteQueue, func(q *db.Queries) error {
		row, err := q.GetQueuedMessage(ctx, db.GetQueuedMessageParams{
			ID:        msgID,
			SessionID: sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "get queued message for delete")
		}
		if domain.QueuedMessageState(row.State) == domain.QueuedMessageStateDispatching {
			return fmt.Errorf("queued message %q is dispatching: %w", msgID, domain.ErrConflict)
		}
		if expectedVersion != nil && row.Version != *expectedVersion {
			return fmt.Errorf("queued message %q version %d does not match expected %d: %w", msgID, row.Version, *expectedVersion, domain.ErrConflict)
		}

		affected, err := q.DeleteQueuedMessageByID(ctx, db.DeleteQueuedMessageByIDParams{
			ID:        msgID,
			SessionID: sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "delete queued message")
		}
		if affected == 0 {
			return fmt.Errorf("delete queued message %q: %w", msgID, domain.ErrNotFound)
		}

		queuePausedInt, err := q.GetSessionQueuePaused(ctx, sessionID)
		if err != nil {
			return mapSQLiteErr(err, "get session queue_paused")
		}

		now := s.now()
		ev, err = s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindQueue, domain.QueueEventPayload{
			Kind:        domain.StreamEventKindQueue,
			Action:      domain.QueueActionDeleted,
			QueuePaused: queuePausedInt != 0,
			MessageID:   msgID,
		}, now)
		if err != nil {
			return err
		}

		return mapSQLiteErr(q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
			UpdatedAt: formatTime(now),
			ID:        sessionID,
		}), "touch session updated_at")
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: sessionID, ResultID: msgID, Seq: ev.Seq}
	})
	return ev, err
}

func (s *Store) SetQueuePaused(ctx context.Context, sessionID string, paused bool) (domain.StreamEvent, error) {
	var ev domain.StreamEvent

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		var txErr error
		ev, txErr = s.setQueuePausedTx(ctx, q, sessionID, paused)
		return txErr
	})
	return ev, err
}

// ResumeQueueGuarded unpauses a session queue only when nodeEpoch matches,
// 1 <= seq <= node_meta.last_seq, the queue is still paused, and no newer
// session or queue events exist for this session after seq.
// Invariant: every Stop/RevokeLaunch appends a session event and every other
// pause or queue mutation appends a queue event in the same write transaction.
func (s *Store) ResumeQueueGuarded(ctx context.Context, cmd domain.ResumeQueueGuardedCmd) (domain.StreamEvent, error) {
	if err := cmd.Validate(); err != nil {
		return domain.StreamEvent{}, err
	}

	var ev domain.StreamEvent
	err := s.withIntakeTxSQL(ctx, cmd.Intake, domain.IntakeResumeQueue, func(tx *sql.Tx, q *db.Queries) error {
		meta, err := q.GetNodeMeta(ctx)
		if err != nil {
			return fmt.Errorf("get node meta for guarded resume: %w", err)
		}
		if meta.NodeEpoch == "" || cmd.NodeEpoch != meta.NodeEpoch {
			return fmt.Errorf("%w: stale nodeEpoch %q (current %q); resync required", domain.ErrConflict, cmd.NodeEpoch, meta.NodeEpoch)
		}
		queuePausedInt, err := q.GetSessionQueuePaused(ctx, cmd.SessionID)
		if err != nil {
			return mapSQLiteErr(err, "guarded resume session lookup")
		}
		if cmd.Seq > meta.LastSeq {
			return fmt.Errorf("%w: cursor seq %d exceeds current node seq %d; resync required", domain.ErrConflict, cmd.Seq, meta.LastSeq)
		}
		if queuePausedInt == 0 {
			return fmt.Errorf("%w: session queue is not paused", domain.ErrConflict)
		}
		hasNewer, err := q.HasSessionOrQueueEventsAfter(ctx, db.HasSessionOrQueueEventsAfterParams{
			SessionID: cmd.SessionID,
			Seq:       cmd.Seq,
		})
		if err != nil {
			return fmt.Errorf("check newer session or queue events: %w", err)
		}
		if hasNewer == 0 {
			sealedNewer, err := hasSealedSessionOrQueueEventsAfterTx(ctx, tx, cmd.SessionID, cmd.Seq)
			if err != nil {
				return fmt.Errorf("check newer sealed session or queue events: %w", err)
			}
			if sealedNewer {
				hasNewer = 1
			}
		}
		if hasNewer != 0 {
			return fmt.Errorf("%w: session or queue state changed after seq %d; resync required", domain.ErrConflict, cmd.Seq)
		}

		ev, err = s.setQueuePausedTx(ctx, q, cmd.SessionID, false)
		return err
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: cmd.SessionID, Seq: ev.Seq}
	})
	return ev, err
}

func (s *Store) setQueuePausedTx(ctx context.Context, q *db.Queries, sessionID string, paused bool) (domain.StreamEvent, error) {
	now := s.now()
	nowStr := formatTime(now)
	affected, err := q.SetSessionQueuePaused(ctx, db.SetSessionQueuePausedParams{
		QueuePaused: boolToInt64(paused),
		UpdatedAt:   nowStr,
		ID:          sessionID,
	})
	if err != nil {
		return domain.StreamEvent{}, mapSQLiteErr(err, "set session queue_paused")
	}
	if affected == 0 {
		return domain.StreamEvent{}, fmt.Errorf("set queue paused for %q: %w", sessionID, domain.ErrNotFound)
	}

	var restored bool
	if !paused {
		if _, err := q.ResumePausedQueuedMessages(ctx, db.ResumePausedQueuedMessagesParams{
			UpdatedAt: nowStr,
			SessionID: sessionID,
		}); err != nil {
			return domain.StreamEvent{}, mapSQLiteErr(err, "resume paused queued messages")
		}
		if _, err := q.GetFirstQueuedForDispatch(ctx, sessionID); err == nil {
			restored, err = restoreSessionFromArchiveTx(ctx, q, sessionID, nowStr)
			if err != nil {
				return domain.StreamEvent{}, err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return domain.StreamEvent{}, fmt.Errorf("check runnable queued messages on resume: %w", err)
		}
		if _, err := clearSessionSnoozeTx(ctx, q, sessionID, nowStr); err != nil {
			return domain.StreamEvent{}, err
		}
	}

	action := domain.QueueActionResumed
	if paused {
		action = domain.QueueActionPaused
	}

	return s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindQueue, domain.QueueEventPayload{
		Kind:                domain.StreamEventKindQueue,
		Action:              action,
		QueuePaused:         paused,
		RestoredFromArchive: restored,
	}, now)
}

func (s *Store) ClaimNextQueuedForDispatch(
	ctx context.Context,
	sessionID string,
) (*domain.QueuedDispatchLease, error) {
	var lease *domain.QueuedDispatchLease

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		savedSettings, queuePaused, err := getSessionInputSettingsTx(ctx, q, sessionID)
		if err != nil {
			return err
		}
		if queuePaused {
			return nil
		}
		row, err := q.GetFirstQueuedForDispatch(ctx, sessionID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("get first queued message: %w", err)
		}

		now := s.now()
		nowStr := formatTime(now)
		affected, err := q.ClaimQueuedMessageByID(ctx, db.ClaimQueuedMessageByIDParams{
			UpdatedAt: nowStr,
			ID:        row.ID,
		})
		if err != nil {
			return mapSQLiteErr(err, "claim queued message")
		}
		if affected == 0 {
			return nil
		}

		msg, err := queuedMessageFromRow(row)
		if err != nil {
			return err
		}
		msg.State = domain.QueuedMessageStateDispatching
		msg.UpdatedAt = now

		lease, err = s.beginQueuedDeliveryTx(ctx, q, msg, savedSettings, uuid.NewString(), domain.InputModeQueue)
		return err
	})
	return lease, err
}

// The queue row stays dispatching until FinishDelivery settles the attempt.
// A steer joins an existing turn, while normal dispatch starts a new one.
func (s *Store) beginQueuedDeliveryTx(
	ctx context.Context, q *db.Queries, msg domain.QueuedMessage,
	savedSettings *domain.ExecutionSettings, turnID string, mode domain.InputMode,
) (*domain.QueuedDispatchLease, error) {
	sessionID, now := msg.SessionID, msg.UpdatedAt
	nowStr := formatTime(now)
	attemptID := uuid.NewString()
	if err := q.InsertDeliveryAttempt(ctx, db.InsertDeliveryAttemptParams{
		AttemptID:     attemptID,
		SessionID:     sessionID,
		SourceKind:    string(domain.DeliverySourceQueue),
		SourceID:      msg.ID,
		SourceVersion: msg.Version,
		State:         string(domain.DeliveryStateDispatching),
		ErrorCode:     "",
		CreatedAt:     nowStr,
	}); err != nil {
		return nil, mapSQLiteErr(err, "insert queue delivery attempt")
	}

	restored, err := restoreSessionFromArchiveTx(ctx, q, sessionID, nowStr)
	if err != nil {
		return nil, err
	}
	if _, err := clearActiveSessionSnoozeTx(ctx, q, sessionID, nowStr); err != nil {
		return nil, err
	}

	queueEv, err := s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindQueue, domain.QueueEventPayload{
		Kind:                domain.StreamEventKindQueue,
		Action:              domain.QueueActionDispatched,
		QueuePaused:         false,
		Message:             &msg,
		MessageID:           msg.ID,
		RestoredFromArchive: restored,
	}, now)
	if err != nil {
		return nil, err
	}

	msgEv, err := s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), turnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind:              domain.StreamEventKindMessage,
		Role:              "user",
		Text:              msg.Text,
		Origin:            msg.Origin,
		Attachments:       msg.Attachments,
		SecretFiles:       msg.SecretFiles,
		DeliveryAttemptID: attemptID,
		DeliveryState:     domain.DeliveryStateDispatching,
		InputMode:         mode,
		CommandID:         msg.IntakeCommandID,
		QueueMessageID:    msg.ID,
		SavedSettings:     savedSettings,
	}, now)
	if err != nil {
		return nil, err
	}

	if !restored {
		if err := q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
			UpdatedAt: nowStr,
			ID:        sessionID,
		}); err != nil {
			return nil, mapSQLiteErr(err, "touch session updated_at")
		}
	}

	intake, err := bindQueuedCommandAttemptTx(ctx, q, msg, attemptID)
	if err != nil {
		return nil, err
	}
	return &domain.QueuedDispatchLease{
		Intake:       intake,
		Message:      msg,
		AttemptID:    attemptID,
		TurnID:       turnID,
		Event:        queueEv,
		MessageEvent: &msgEv,
	}, nil
}

func (s *Store) CountQueuedMessages(ctx context.Context, sessionID string) (int, error) {
	count, err := db.New(s.readers).CountQueuedMessagesBySession(ctx, sessionID)
	if err != nil {
		return 0, fmt.Errorf("count queued messages: %w", err)
	}
	return int(count), nil
}

func (s *Store) CoalesceSubagentWake(
	ctx context.Context,
	cmd domain.CoalesceSubagentWakeCmd,
) (domain.CoalesceSubagentWakeResult, error) {
	if cmd.ParentSessionID == "" {
		return domain.CoalesceSubagentWakeResult{}, fmt.Errorf("%w: parentSessionId is required", domain.ErrBadRequest)
	}
	if cmd.Text == "" {
		return domain.CoalesceSubagentWakeResult{}, fmt.Errorf("%w: wake text is required", domain.ErrBadRequest)
	}

	var res domain.CoalesceSubagentWakeResult
	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		savedSettings, queuePaused, err := getSessionInputSettingsTx(ctx, q, cmd.ParentSessionID)
		if err != nil {
			return err
		}

		if cmd.StreamID != "" && cmd.WakeToken != "" {
			stRow, err := q.GetSessionStream(ctx, db.GetSessionStreamParams{
				SessionID: cmd.ParentSessionID,
				ID:        cmd.StreamID,
			})
			if err == nil && stRow.WakeDeliveredTurnID == cmd.WakeToken {
				res = domain.CoalesceSubagentWakeResult{
					AlreadyDelivered: true,
					QueuePaused:      queuePaused,
				}
				return nil
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return mapSQLiteErr(err, "check stream wake delivered")
			}
		}

		now := s.now()
		nowStr := formatTime(now)
		var (
			msg       domain.QueuedMessage
			ev        domain.StreamEvent
			coalesced bool
			restored  bool
		)

		steer := cmd.SteerTurnID != "" && !queuePaused
		var existing db.QueuedMessage
		if !steer {
			existing, err = q.FindCoalesceableSubagentWake(ctx, cmd.ParentSessionID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("find coalesceable subagent wake: %w", err)
			}
		}
		if existing.ID != "" {
			coalesced = true
			mergedText := existing.Text + "\n\n---\n\n" + cmd.Text
			affected, uErr := q.UpdateQueuedMessageText(ctx, db.UpdateQueuedMessageTextParams{
				Text:      mergedText,
				State:     existing.State,
				UpdatedAt: nowStr,
				ID:        existing.ID,
				SessionID: cmd.ParentSessionID,
			})
			if uErr != nil {
				return mapSQLiteErr(uErr, "coalesce subagent wake text")
			}
			if affected == 0 {
				return fmt.Errorf("coalesce subagent wake %q: %w", existing.ID, domain.ErrNotFound)
			}
			reloaded, rErr := q.GetQueuedMessage(ctx, db.GetQueuedMessageParams{
				ID:        existing.ID,
				SessionID: cmd.ParentSessionID,
			})
			if rErr != nil {
				return mapSQLiteErr(rErr, "reload coalesced subagent wake")
			}
			msg, err = queuedMessageFromRow(reloaded)
			if err != nil {
				return err
			}
		} else {
			pos, pErr := q.GetNextQueuePosition(ctx, cmd.ParentSessionID)
			if pErr != nil {
				return fmt.Errorf("get next queue position for subagent wake: %w", pErr)
			}
			msgID := cmd.MessageID
			if msgID == "" {
				msgID = uuid.NewString()
			}
			initialState := domain.QueuedMessageStateQueued
			if queuePaused {
				initialState = domain.QueuedMessageStatePaused
			} else if steer {
				initialState = domain.QueuedMessageStateDispatching
			}
			if iErr := q.InsertQueuedMessage(ctx, db.InsertQueuedMessageParams{
				ID:              msgID,
				SessionID:       cmd.ParentSessionID,
				Position:        pos,
				IntakeCommandID: "",
				Version:         1,
				Text:            cmd.Text,
				AttachmentsJson: "[]",
				SecretFilesJson: "[]",
				Origin:          string(domain.MessageOriginSubagentWake),
				State:           string(initialState),
				CreatedAt:       nowStr,
				UpdatedAt:       nowStr,
			}); iErr != nil {
				return mapSQLiteErr(iErr, "insert subagent wake queued message")
			}
			msg = domain.QueuedMessage{
				ID:          msgID,
				SessionID:   cmd.ParentSessionID,
				Position:    pos,
				Version:     1,
				Text:        cmd.Text,
				Origin:      domain.MessageOriginSubagentWake,
				Attachments: []domain.AttachmentRef{},
				State:       initialState,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
		}

		if cmd.StreamID != "" && cmd.WakeToken != "" {
			if _, err := q.UpdateStreamWakeDelivered(ctx, db.UpdateStreamWakeDeliveredParams{
				WakeDeliveredTurnID: cmd.WakeToken,
				SessionID:           cmd.ParentSessionID,
				ID:                  cmd.StreamID,
			}); err != nil {
				return mapSQLiteErr(err, "mark stream wake delivered")
			}
		}

		if steer {
			lease, err := s.beginQueuedDeliveryTx(ctx, q, msg, savedSettings, cmd.SteerTurnID, domain.InputModeSteer)
			if err != nil {
				return err
			}
			res = domain.CoalesceSubagentWakeResult{Steer: lease}
			return nil
		}

		if !queuePaused && msg.State == domain.QueuedMessageStateQueued {
			restored, err = restoreSessionFromArchiveTx(ctx, q, cmd.ParentSessionID, nowStr)
			if err != nil {
				return err
			}
			if _, err := clearActiveSessionSnoozeTx(ctx, q, cmd.ParentSessionID, nowStr); err != nil {
				return err
			}
		}
		action := domain.QueueActionEnqueued
		if coalesced {
			action = domain.QueueActionUpdated
		}
		ev, err = s.appendEventTx(ctx, q, cmd.ParentSessionID, rootStreamID(cmd.ParentSessionID), "", domain.StreamEventKindQueue, domain.QueueEventPayload{
			Kind:                domain.StreamEventKindQueue,
			Action:              action,
			QueuePaused:         queuePaused,
			Message:             &msg,
			MessageID:           msg.ID,
			RestoredFromArchive: restored,
		}, now)
		if err != nil {
			return err
		}

		if !restored {
			if err := q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
				UpdatedAt: nowStr,
				ID:        cmd.ParentSessionID,
			}); err != nil {
				return mapSQLiteErr(err, "touch session updated_at")
			}
		}

		res = domain.CoalesceSubagentWakeResult{
			Coalesced:   coalesced,
			QueuePaused: queuePaused,
			Message:     msg,
			Event:       &ev,
		}
		return nil
	})
	return res, err
}

func queuedMessageFromRow(r db.QueuedMessage) (domain.QueuedMessage, error) {
	createdAt, err := parseTime(r.CreatedAt)
	if err != nil {
		return domain.QueuedMessage{}, fmt.Errorf("parse queued created_at: %w", err)
	}
	updatedAt, err := parseTime(r.UpdatedAt)
	if err != nil {
		return domain.QueuedMessage{}, fmt.Errorf("parse queued updated_at: %w", err)
	}
	attachments, err := unmarshalAttachments(r.AttachmentsJson)
	if err != nil {
		return domain.QueuedMessage{}, fmt.Errorf("unmarshal queued attachments: %w", err)
	}
	secretFiles, err := unmarshalSecretFileRefs(r.SecretFilesJson)
	if err != nil {
		return domain.QueuedMessage{}, fmt.Errorf("unmarshal queued secret files: %w", err)
	}
	return domain.QueuedMessage{
		ID:              r.ID,
		SessionID:       r.SessionID,
		Position:        r.Position,
		IntakeCommandID: r.IntakeCommandID,
		Version:         r.Version,
		Text:            r.Text,
		Origin:          domain.MessageOrigin(r.Origin),
		Attachments:     attachments,
		SecretFiles:     secretFiles,
		State:           domain.QueuedMessageState(r.State),
		CreatedAt:       createdAt,
		UpdatedAt:       updatedAt,
	}, nil
}
