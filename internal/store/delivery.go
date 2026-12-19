package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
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

func (s *Store) LookupInputReplay(ctx context.Context, cmd domain.SubmitInputCmd, bodyHash string) (*domain.SubmitInputResult, error) {
	var result *domain.SubmitInputResult
	err := s.withReaderTx(ctx, func(q *db.Queries) error {
		receipt, err := lookupInputReceiptTx(ctx, q, cmd, bodyHash, true)
		if receipt == nil || err != nil {
			return err
		}
		replay := domain.SubmitInputResult{
			CommandID: cmd.CommandID, Mode: cmd.Mode, Accepted: true, Replayed: true,
		}
		if cmd.Mode == domain.InputModeQueue {
			msg, err := queuedMessageFromReceipt(receipt)
			if err != nil {
				return err
			}
			replay.QueuedMessage = &msg
		} else {
			attempt, err := attemptFromReceiptTx(ctx, q, receipt)
			if err != nil {
				return err
			}
			replay.DeliveryAttemptID = attempt.AttemptID
			replay.DeliveryState = attempt.State
		}
		result = &replay
		return nil
	})
	return result, err
}

func (s *Store) LookupInputReceipt(ctx context.Context, sessionID, commandID string) (domain.InputReceipt, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(commandID) == "" {
		return domain.InputReceipt{}, fmt.Errorf("%w: sessionId and commandId are required", domain.ErrBadRequest)
	}
	var out domain.InputReceipt
	err := s.withReaderTx(ctx, func(q *db.Queries) error {
		var receipt *domain.CommandReceipt
		for _, op := range []string{opSubmitInput, "direct_input"} {
			r, err := findReceiptTx(ctx, q, commandID, op, sessionID)
			if err != nil {
				return err
			}
			if r != nil && r.SessionID == sessionID {
				receipt = r
				break
			}
		}
		if receipt == nil {
			return fmt.Errorf("input command receipt %q: %w", commandID, domain.ErrNotFound)
		}
		attempt, err := attemptFromReceiptTx(ctx, q, receipt)
		if err != nil {
			return err
		}
		out = domain.InputReceipt{
			SessionID:         receipt.SessionID,
			DeliveryAttemptID: attempt.AttemptID,
			DeliveryState:     attempt.State,
		}
		return nil
	})
	return out, err
}

// All modes share the input endpoint's command scope. Keep the persisted
// operation names so a previously accepted command can still be found.
func lookupInputReceiptTx(
	ctx context.Context,
	q *db.Queries,
	cmd domain.SubmitInputCmd,
	bodyHash string,
	allowLegacyHash bool,
) (*domain.CommandReceipt, error) {
	operations := []string{opSubmitInput, "direct_input", opEnqueueMessage}
	if cmd.Mode == domain.InputModeQueue {
		operations = []string{opEnqueueMessage, opSubmitInput, "direct_input"}
	}
	for _, op := range operations {
		receipt, err := findReceiptTx(ctx, q, cmd.CommandID, op, cmd.SessionID)
		if err != nil {
			return nil, err
		}
		if receipt == nil {
			continue
		}
		if (op == opEnqueueMessage) == (cmd.Mode == domain.InputModeQueue) {
			if receipt.BodyHash == bodyHash {
				return receipt, nil
			}
			if allowLegacyHash && cmd.BodyHash == "" && domain.IsInputV2BodyHash(bodyHash) && domain.UsesLegacyInputBodyHash(receipt.BodyHash) {
				matches, err := matchesLegacyInputReceipt(ctx, q, cmd, receipt)
				if err != nil {
					return nil, err
				}
				if matches {
					return receipt, nil
				}
			}
		}
		return nil, receiptConflict(cmd.CommandID)
	}
	return nil, nil
}

func matchesLegacyInputReceipt(ctx context.Context, q *db.Queries, cmd domain.SubmitInputCmd, receipt *domain.CommandReceipt) (bool, error) {
	if len(cmd.Attachments) == 0 {
		return cmd.MatchesLegacyBodyHash(receipt.BodyHash, nil) ||
			cmd.MatchesLegacyBodyHash(receipt.BodyHash, []domain.AttachmentRef{}), nil
	}
	var saved []domain.AttachmentRef
	if cmd.Mode == domain.InputModeQueue {
		message, err := queuedMessageFromReceipt(receipt)
		if err != nil {
			return false, err
		}
		saved = message.Attachments
	} else {
		attempt, err := attemptFromReceiptTx(ctx, q, receipt)
		if err != nil {
			return false, err
		}
		event, err := q.GetMessageEventTurnByAttempt(ctx, db.GetMessageEventTurnByAttemptParams{
			SessionID: cmd.SessionID, AttemptID: attempt.AttemptID,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("load input receipt message: %w", err)
		}
		var payload domain.MessageEventPayload
		if err := json.Unmarshal([]byte(event.PayloadJson), &payload); err != nil {
			return false, fmt.Errorf("unmarshal input receipt message: %w", err)
		}
		saved = payload.Attachments
	}
	return cmd.MatchesLegacyBodyHash(receipt.BodyHash, saved), nil
}

func (s *Store) BeginDirectInput(
	ctx context.Context,
	req domain.BeginDirectInputReq,
) (domain.DirectInputLease, error) {
	var lease domain.DirectInputLease
	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		var err error
		lease, err = s.beginDirectInputTx(ctx, q, req)
		return err
	})
	return lease, err
}

func (s *Store) beginDirectInputTx(ctx context.Context, q *db.Queries, req domain.BeginDirectInputReq) (domain.DirectInputLease, error) {
	var lease domain.DirectInputLease

	operation := domain.IntakeInput
	if req.Mode == domain.InputModeSteer {
		operation = domain.IntakeSteer
	}
	err := s.applyIntakeTx(ctx, q, req.Intake, operation, func() error {
		if err := checkAnalysisAccess(ctx, q, req.SessionID); err != nil {
			return err
		}
		savedSettings, queuePaused, err := getSessionInputSettingsTx(ctx, q, req.SessionID)
		if err != nil {
			return err
		}

		if req.WakeStreamID != "" && req.WakeToken != "" {
			stRow, err := q.GetSessionStream(ctx, db.GetSessionStreamParams{
				SessionID: req.SessionID,
				ID:        req.WakeStreamID,
			})
			if err == nil && stRow.WakeDeliveredTurnID == req.WakeToken {
				lease = domain.DirectInputLease{
					WakeAlreadyDelivered: true,
				}
				return nil
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return mapSQLiteErr(err, "check stream wake delivered")
			}
		}

		if req.CommandID != "" {
			receipt, err := lookupInputReceiptTx(ctx, q, domain.SubmitInputCmd{
				CommandID: req.CommandID, SessionID: req.SessionID, Mode: req.Mode,
			}, req.BodyHash, false)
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
		text := req.Text
		effectiveOrigin := req.Origin
		attachments := req.Attachments
		secretFiles := req.SecretFiles
		var (
			queueMessageID string
			queueEv        *domain.StreamEvent
		)
		if req.QueuedMessage != nil {
			if req.Mode != domain.InputModeSteer {
				return fmt.Errorf("%w: queuedMessage promotion is only valid for steer mode", domain.ErrBadRequest)
			}
			promoted, qEv, err := s.promoteQueuedForDirectInputTx(ctx, q, req.SessionID, *req.QueuedMessage, now)
			if err != nil {
				return err
			}
			text = promoted.Text
			if effectiveOrigin == "" {
				effectiveOrigin = promoted.Origin
			}
			attachments = promoted.Attachments
			secretFiles = promoted.SecretFiles
			queueMessageID = promoted.ID
			queueEv = &qEv
		}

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

		restored := false
		if effectiveOrigin != domain.MessageOriginScheduleAnalysis {
			restored, err = restoreSessionFromArchiveTx(ctx, q, req.SessionID, nowStr)
			if err != nil {
				return err
			}
			if _, err := clearSessionSnoozeTx(ctx, q, req.SessionID, nowStr); err != nil {
				return err
			}
		}
		clearedEmptyPause := false
		// StopSession always sets queue_paused=true even when the queue is empty
		// to block concurrent enqueues and preserve stop history. Once the user
		// explicitly starts a new direct turn with an empty queue, clear that
		// stale pause so future queued messages and delivery guards behave normally.
		// Synthetic system turns (update_resume, subagent_wake) never unpause a queue.
		if queuePaused && req.Mode == domain.InputModeSend && effectiveOrigin == "" {
			queued, err := q.ListQueuedMessagesBySession(ctx, req.SessionID)
			if err != nil {
				return fmt.Errorf("check queued messages before clearing empty pause: %w", err)
			}
			if len(queued) == 0 {
				if _, err := q.SetSessionQueuePaused(ctx, db.SetSessionQueuePausedParams{
					QueuePaused: 0,
					UpdatedAt:   nowStr,
					ID:          req.SessionID,
				}); err != nil {
					return mapSQLiteErr(err, "clear empty queue_paused on direct send")
				}
				resumedEv, err := s.appendEventTx(ctx, q, req.SessionID, rootStreamID(req.SessionID), "", domain.StreamEventKindQueue, domain.QueueEventPayload{
					Kind:        domain.StreamEventKindQueue,
					Action:      domain.QueueActionResumed,
					QueuePaused: false,
				}, now)
				if err != nil {
					return err
				}
				queueEv = &resumedEv
				clearedEmptyPause = true
			}
		}

		ev, err := s.appendEventTx(ctx, q, req.SessionID, req.StreamID, req.TurnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind:                domain.StreamEventKindMessage,
			Role:                "user",
			Text:                text,
			Origin:              effectiveOrigin,
			Attachments:         attachments,
			SecretFiles:         secretFiles,
			DeliveryAttemptID:   attemptID,
			DeliveryState:       domain.DeliveryStateDispatching,
			InputMode:           req.Mode,
			CommandID:           req.CommandID,
			QueueMessageID:      queueMessageID,
			RestoredFromArchive: restored,
			SavedSettings:       savedSettings,
		}, now)
		if err != nil {
			return err
		}

		var receipt domain.CommandReceipt
		if req.Intake == nil && req.CommandID != "" {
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

		if req.WakeStreamID != "" && req.WakeToken != "" {
			if _, err := q.UpdateStreamWakeDelivered(ctx, db.UpdateStreamWakeDeliveredParams{
				WakeDeliveredTurnID: req.WakeToken,
				SessionID:           req.SessionID,
				ID:                  req.WakeStreamID,
			}); err != nil {
				return mapSQLiteErr(err, "mark stream wake delivered")
			}
		}

		if !restored && !clearedEmptyPause {
			if err := q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
				UpdatedAt: nowStr,
				ID:        req.SessionID,
			}); err != nil {
				return mapSQLiteErr(err, "touch session updated_at")
			}
		}

		lease = domain.DirectInputLease{
			Replayed:   false,
			Receipt:    receipt,
			Attempt:    attempt,
			Event:      &ev,
			QueueEvent: queueEv,
		}
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{
			SessionID: req.SessionID, State: domain.IntakeAccepted, AttemptID: lease.Attempt.AttemptID,
			Seq: lease.Event.Seq, DeliveryState: domain.DeliveryStateDispatching,
		}
	})
	return lease, err
}

func (s *Store) FinishDelivery(
	ctx context.Context,
	attemptID string,
	state domain.DeliveryState,
	errCode string,
) ([]domain.StreamEvent, error) {
	var events []domain.StreamEvent

	err := s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		events = nil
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

		turnEv, err := s.appendDeliveryEventTx(ctx, q, attemptRow, state, errCode, now)
		if err != nil {
			return err
		}
		events = append(events, turnEv)
		if domain.DeliverySourceKind(attemptRow.SourceKind) == domain.DeliverySourceQueue {
			queueEv, err := s.finalizeQueuedDeliveryTx(ctx, q, attemptRow.SessionID, attemptRow.SourceID, state, errCode, now)
			if err != nil {
				return err
			}
			events = append(events, queueEv)
		}
		if state == domain.DeliveryStateDelivered || state == domain.DeliveryStateUncertain {
			var ruleID string
			if err := tx.QueryRowContext(ctx, "SELECT rule_id FROM playbook_attempts WHERE attempt_id=?", attemptID).Scan(&ruleID); err == nil && ruleID != "" {
				ownerEvents, err := s.settleExhaustedPlaybookRulesTx(ctx, tx, q, ruleID, attemptRow.SessionID, turnEv.Seq, now, true)
				if err != nil {
					return err
				}
				events = append(events, ownerEvents...)
			} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}

		return mapSQLiteErr(q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
			UpdatedAt: nowStr,
			ID:        attemptRow.SessionID,
		}), "touch session updated_at")
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

func (s *Store) appendDeliveryEventTx(
	ctx context.Context,
	q *db.Queries,
	attempt db.DeliveryAttempt,
	state domain.DeliveryState,
	errCode string,
	now time.Time,
) (domain.StreamEvent, error) {
	// The pending attempt belongs to a single approval. Consume it once, in
	// the same transaction as either normal delivery or crash recovery.
	if state == domain.DeliveryStateDelivered || state == domain.DeliveryStateUncertain || state == domain.DeliveryStateNotSent {
		if err := q.FinishPlaybookAttempt(ctx, db.FinishPlaybookAttemptParams{AttemptID: attempt.AttemptID, Charge: sql.NullInt64{Valid: true, Int64: boolToInt64(state != domain.DeliveryStateNotSent)}}); err != nil {
			return domain.StreamEvent{}, err
		}
		if err := q.SettleAnalysis(ctx, db.SettleAnalysisParams{
			SessionID: attempt.SessionID, AttemptID: attempt.AttemptID, Charge: boolToInt64(state != domain.DeliveryStateNotSent),
		}); err != nil {
			return domain.StreamEvent{}, err
		}
	}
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

	err := s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		// Repair reservations left behind by earlier versions on deletion.
		if err := q.SettleDeletedPlaybookAttempts(ctx, ""); err != nil {
			return fmt.Errorf("repair deleted playbook attempts: %w", err)
		}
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
		repairedChildren, err := s.repairSubagentTurnsTx(ctx, q, now)
		if err != nil {
			return err
		}
		subagents, err := q.InterruptRunningSubagents(ctx, nowNull)
		if err != nil {
			return fmt.Errorf("mark running subagent streams interrupted: %w", err)
		}

		for _, attempt := range attempts {
			if err := s.appendRecoveryEventsTx(ctx, q, attempt, now); err != nil {
				return err
			}
		}
		if _, err := s.settleExhaustedPlaybookRulesTx(ctx, tx, q, "", "", 0, now, true); err != nil {
			return err
		}
		for _, row := range expired {
			if err := s.appendDialogRecoveryEvent(ctx, q, row, now); err != nil {
				return err
			}
		}
		slices.SortFunc(subagents, func(a, b db.Stream) int { return cmp.Compare(a.ID, b.ID) })
		for _, row := range subagents {
			if _, err := s.appendSubagentInterruptionTx(ctx, q, row, "process_restarted", now); err != nil {
				return err
			}
		}
		for _, id := range interrupted {
			// A native start or delivered ACK confirms the last root turn.
			// An uncertain delivery event alone does not confirm execution.
			root := rootStreamID(id)
			turnID, err := q.GetLatestRootTurnToInterrupt(ctx, db.GetLatestRootTurnToInterruptParams{
				SessionID: id, StreamID: root,
			})
			if err == nil {
				if _, err := s.appendEventTx(ctx, q, id, root, turnID, domain.StreamEventKindTurn, domain.TurnEventPayload{
					Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusInterrupted, ErrorCode: "process_restarted",
				}, now); err != nil {
					return err
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("load latest root turn for crash recovery: %w", err)
			}
			if _, err := s.appendSessionUpdateTx(ctx, tx, q, id, now); err != nil {
				return err
			}
		}
		total = int64(len(attempts)+len(expired)+len(interrupted)+len(subagents)+repairedChildren) + queued + answering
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

	_, err := s.appendDeliveryEventTx(ctx, q, attempt, domain.DeliveryState(attempt.State), attempt.ErrorCode, now)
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
	dialog, err := s.dialogFromRowTx(ctx, q, row)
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
	errCode string,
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
		switch {
		case errCode == domain.DeliveryErrorAttachmentVerificationFailed || errCode == domain.DeliveryErrorSecretFileUnavailable:
			nextState = domain.QueuedMessageStateBlocked
		case errCode == domain.DeliveryErrorPayloadTooLarge:
			nextState = domain.QueuedMessageStateOversized
		case queuePaused:
			nextState = domain.QueuedMessageStatePaused
		}
		if _, err := q.UpdateQueuedMessageState(ctx, db.UpdateQueuedMessageStateParams{
			State:     string(nextState),
			UpdatedAt: nowStr,
			ID:        msgID,
			SessionID: sessionID,
		}); err != nil {
			return domain.StreamEvent{}, mapSQLiteErr(err, "update not_sent queued message")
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
	receipt, err := findReceiptTx(ctx, q, commandID, op, targetID)
	if receipt != nil && receipt.BodyHash != bodyHash {
		return nil, receiptConflict(commandID)
	}
	return receipt, err
}

func receiptConflict(commandID string) error {
	return &domain.ConflictError{
		Reason:  domain.ConflictReasonIdempotencyKeyConflict,
		Message: fmt.Sprintf("command receipt body_hash mismatch for %q", commandID),
	}
}

func findReceiptTx(
	ctx context.Context,
	q *db.Queries,
	commandID, op, targetID string,
) (*domain.CommandReceipt, error) {
	if err := checkNewCommandKey(ctx, q, commandID); err != nil {
		return nil, err
	}
	if op != opCreateSession && commandID != "" {
		_, err := q.GetDeletedCommandKey(ctx, db.GetDeletedCommandKeyParams{CommandID: commandID, Operation: op, TargetID: targetID})
		if err == nil {
			return nil, fmt.Errorf("command target was deleted: %w", domain.ErrNotFound)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("check deleted command key: %w", err)
		}
	}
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
	var saved struct {
		AttemptID         string
		DeliveryAttemptID string
	}
	if err := json.Unmarshal(receipt.ResultJSON, &saved); err != nil {
		return domain.DeliveryAttempt{}, fmt.Errorf("unmarshal delivery attempt receipt: %w", err)
	}
	attemptID := saved.AttemptID
	if attemptID == "" {
		attemptID = saved.DeliveryAttemptID
	}
	row, err := q.GetDeliveryAttempt(ctx, attemptID)
	if err != nil {
		return domain.DeliveryAttempt{}, fmt.Errorf("reload delivery attempt: %w", err)
	}
	if row.SessionID != receipt.SessionID || row.SourceKind != string(domain.DeliverySourceInput) || row.SourceID != receipt.CommandID {
		return domain.DeliveryAttempt{}, fmt.Errorf("delivery attempt does not match command receipt %q", receipt.CommandID)
	}
	return deliveryAttemptFromRow(row)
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
