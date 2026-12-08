package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

type dialogAnswerReceiptPayload struct {
	Dialog  domain.Dialog          `json:"dialog"`
	Attempt domain.DeliveryAttempt `json:"attempt"`
}

func (s *Store) OpenDialog(ctx context.Context, d domain.Dialog) (domain.StreamEvent, error) {
	var ev domain.StreamEvent

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		if _, err := q.GetSessionActiveLaunch(ctx, d.SessionID); err != nil {
			return mapSQLiteErr(err, "open dialog session lookup")
		}

		now := s.now()
		if d.RequestID == "" {
			d.RequestID = uuid.NewString()
		}
		d.StreamID = resolveStreamID(d.SessionID, d.StreamID)
		if d.State == "" {
			d.State = domain.DialogStatePending
		}
		if d.CreatedAt.IsZero() {
			d.CreatedAt = now
		} else {
			d.CreatedAt = d.CreatedAt.UTC()
		}
		schemaStr := normalizeJSONObject(d.SchemaJSON)
		payloadStr := normalizeJSONObject(d.PayloadJSON)
		d.SchemaJSON = json.RawMessage(schemaStr)
		d.PayloadJSON = json.RawMessage(payloadStr)
		permTurnID, permToolCallID, hasPermKey := extractPermissionSchemaKey(d.SchemaJSON)
		if hasPermKey {
			if err := s.proveVolatileSecretAddressesTx(ctx, q, d.SessionID); err != nil {
				return err
			}
		}

		directSecret := hasDirectDialogSecretMarker(d.PayloadJSON, d.SchemaJSON, d.AnswerJSON)
		var (
			alreadyDurable bool
			addrRedaction  secretRedaction
		)
		if hasPermKey {
			var checkErr error
			alreadyDurable, addrRedaction, checkErr = s.isToolCallAddressSecretTx(ctx, q, d.SessionID, d.StreamID, permTurnID, permToolCallID, nil)
			if checkErr != nil {
				return checkErr
			}
		}
		var (
			evTurnID    string
			secretID    string
			newlyMarked bool
		)
		redaction := addrRedaction
		if directSecret {
			redaction = secretRedactionExplicit
		}
		if redaction.isRedacted() {
			d = redactDialogWithReason(d, redaction)
			schemaStr = string(d.SchemaJSON)
			payloadStr = string(d.PayloadJSON)
			if directSecret && hasPermKey && !alreadyDurable {
				evTurnID = permTurnID
				secretID = permToolCallID
				newlyMarked = true
			}
		}

		var answerNull sql.NullString
		if len(d.AnswerJSON) > 0 {
			answerNull = sql.NullString{String: string(d.AnswerJSON), Valid: true}
		}

		if err := q.InsertDialog(ctx, db.InsertDialogParams{
			RequestID:   d.RequestID,
			SessionID:   d.SessionID,
			StreamID:    d.StreamID,
			Kind:        d.Kind,
			SchemaJson:  schemaStr,
			PayloadJson: payloadStr,
			State:       string(d.State),
			AnswerJson:  answerNull,
			CreatedAt:   formatTime(d.CreatedAt),
			ResolvedAt:  ptrTimeToNull(d.ResolvedAt),
		}); err != nil {
			return mapSQLiteErr(err, "insert dialog")
		}

		nowStr := formatTime(now)
		restored, err := restoreSessionFromArchiveTx(ctx, q, d.SessionID, nowStr)
		if err != nil {
			return err
		}

		var evErr error
		ev, evErr = s.appendEventWithSecretMetaTx(ctx, q, d.SessionID, d.StreamID, evTurnID, domain.StreamEventKindDialog, domain.DialogEventPayload{
			Kind:                domain.StreamEventKindDialog,
			Dialog:              d,
			RestoredFromArchive: restored,
		}, now, secretID, -1)
		if evErr != nil {
			return evErr
		}
		ev.SecretMarkRecorded = newlyMarked

		if !restored {
			return mapSQLiteErr(q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
				UpdatedAt: nowStr,
				ID:        d.SessionID,
			}), "touch session updated_at")
		}
		return nil
	})
	return ev, err
}

func (s *Store) BeginDialogAnswer(
	ctx context.Context,
	req domain.BeginDialogAnswerReq,
) (domain.DialogAnswerLease, error) {
	var lease domain.DialogAnswerLease

	err := s.withIntakeTx(ctx, req.Intake, domain.IntakeRespond, func(q *db.Queries) error {
		// Step 1: Always check command_receipts FIRST so retries in the owning session
		// never fail with false 409, while never returning or probing receipts from another session.
		if req.CommandID != "" {
			receipt, err := findReceiptTx(ctx, q, req.CommandID, opRespondDialog, req.RequestID)
			if err != nil {
				return err
			}
			if receipt != nil && receipt.SessionID == req.SessionID {
				exactMatch := receipt.BodyHash == req.BodyHash
				if !exactMatch && (req.ExactNumbers || !matchesLegacyDialogHash(receipt.BodyHash, req.AnswerJSON)) {
					return receiptConflict(req.CommandID)
				}
				dlg, att, err := s.dialogReceiptStateTx(ctx, q, receipt)
				if err != nil {
					return err
				}
				// Old HTTP clients used binary64 to encode MCP content. Exact
				// permission choices can have a different native meaning.
				if !exactMatch && dlg.Kind != domain.DialogKindMCPElicitation {
					return receiptConflict(req.CommandID)
				}
				lease = domain.DialogAnswerLease{
					Replayed: true,
					Receipt:  *receipt,
					Dialog:   dlg,
					Attempt:  att,
					Event:    nil,
				}
				return nil
			}
		}

		// Step 1.5: Load dialog, verify pending state, and validate answer against schema/payload
		// BEFORE transitioning pending -> answering or writing any receipt.
		existingRow, err := q.GetDialogByRequestAndSession(ctx, db.GetDialogByRequestAndSessionParams{
			RequestID: req.RequestID,
			SessionID: req.SessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "get dialog for answer")
		}
		existingRaw, err := parseDialogRow(existingRow)
		if err != nil {
			return err
		}
		existingRedaction, err := s.isDialogSecretTx(ctx, q, existingRaw.SessionID, existingRaw)
		if err != nil {
			return err
		}
		existingDlg := existingRaw
		if existingRedaction.isRedacted() {
			existingDlg = redactDialogWithReason(existingDlg, existingRedaction)
		}
		if existingDlg.State != domain.DialogStatePending {
			return fmt.Errorf("dialog %q is not pending: %w", req.RequestID, domain.ErrConflict)
		}
		if err := validateDialogAnswer(existingDlg, req.AnswerJSON, req.ExactNumbers); err != nil {
			return err
		}

		// Step 2: Atomic pending -> answering transition.
		answerStr := string(bytes.TrimSpace(req.AnswerJSON))
		answerSecret := domain.HasSecretMarkerJSON(req.AnswerJSON)
		answerNull := sql.NullString{String: answerStr, Valid: true}
		if existingRedaction.isRedacted() || answerSecret {
			answerNull = sql.NullString{}
		}
		affected, err := q.MarkDialogAnswering(ctx, db.MarkDialogAnsweringParams{
			AnswerJson: answerNull,
			RequestID:  req.RequestID,
			SessionID:  req.SessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "mark dialog answering")
		}
		if affected == 0 {
			return fmt.Errorf("dialog %q is not pending: %w", req.RequestID, domain.ErrConflict)
		}

		dlgRow, err := q.GetDialogByRequestAndSession(ctx, db.GetDialogByRequestAndSessionParams{
			RequestID: req.RequestID,
			SessionID: req.SessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "reload answering dialog")
		}
		dlg, err := parseDialogRow(dlgRow)
		if err != nil {
			return err
		}
		if answerSecret || domain.HasSecretMarkerJSON(dlg.AnswerJSON) {
			dlg = redactDialog(dlg)
		} else if existingRedaction.isRedacted() {
			dlg = redactDialogWithReason(dlg, existingRedaction)
		}

		now := s.now()
		nowStr := formatTime(now)
		attemptID := req.AttemptID
		if attemptID == "" {
			attemptID = uuid.NewString()
		}

		if err := q.InsertDeliveryAttempt(ctx, db.InsertDeliveryAttemptParams{
			AttemptID:     attemptID,
			SessionID:     req.SessionID,
			SourceKind:    string(domain.DeliverySourceDialog),
			SourceID:      req.RequestID,
			SourceVersion: 1,
			State:         string(domain.DeliveryStateDispatching),
			ErrorCode:     "",
			CreatedAt:     nowStr,
		}); err != nil {
			return mapSQLiteErr(err, "insert dialog delivery attempt")
		}

		att := domain.DeliveryAttempt{
			AttemptID:     attemptID,
			SessionID:     req.SessionID,
			SourceKind:    domain.DeliverySourceDialog,
			SourceID:      req.RequestID,
			SourceVersion: 1,
			State:         domain.DeliveryStateDispatching,
			CreatedAt:     now,
		}

		restored, err := restoreSessionFromArchiveTx(ctx, q, req.SessionID, nowStr)
		if err != nil {
			return err
		}

		ev, err := s.appendEventTx(ctx, q, req.SessionID, dlg.StreamID, "", domain.StreamEventKindDialog, domain.DialogEventPayload{
			Kind:                domain.StreamEventKindDialog,
			Dialog:              dlg,
			CommandID:           req.CommandID,
			DeliveryAttemptID:   attemptID,
			RestoredFromArchive: restored,
		}, now)
		if err != nil {
			return err
		}

		var receipt domain.CommandReceipt
		if req.Intake == nil && req.CommandID != "" {
			rawReceipt, err := json.Marshal(dialogAnswerReceiptPayload{
				Dialog:  dlg,
				Attempt: att,
			})
			if err != nil {
				return fmt.Errorf("marshal dialog answer receipt: %w", err)
			}
			if err := q.InsertCommandReceipt(ctx, db.InsertCommandReceiptParams{
				CommandID:  req.CommandID,
				SessionID:  req.SessionID,
				Operation:  opRespondDialog,
				TargetID:   req.RequestID,
				BodyHash:   req.BodyHash,
				ResultJson: string(rawReceipt),
				CreatedAt:  nowStr,
			}); err != nil {
				return mapSQLiteErr(err, "insert dialog answer receipt")
			}
			receipt = domain.CommandReceipt{
				CommandID:  req.CommandID,
				SessionID:  req.SessionID,
				Operation:  opRespondDialog,
				TargetID:   req.RequestID,
				BodyHash:   req.BodyHash,
				ResultJSON: json.RawMessage(rawReceipt),
				CreatedAt:  now,
			}
		}

		if !restored {
			if err := q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
				UpdatedAt: nowStr,
				ID:        req.SessionID,
			}); err != nil {
				return mapSQLiteErr(err, "touch session updated_at")
			}
		}

		lease = domain.DialogAnswerLease{
			Replayed: false,
			Receipt:  receipt,
			Dialog:   dlg,
			Attempt:  att,
			Event:    &ev,
		}
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{
			SessionID: req.SessionID, ResultID: req.RequestID, State: domain.IntakeAccepted,
			AttemptID: lease.Attempt.AttemptID, Seq: lease.Event.Seq, DeliveryState: domain.DeliveryStateDispatching,
		}
	})
	return lease, err
}

func matchesLegacyDialogHash(bodyHash string, raw json.RawMessage) bool {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return false
	}
	encoded, err := json.Marshal(obj)
	return err == nil && fmt.Sprintf("%x", sha256.Sum256(encoded)) == bodyHash
}

func (s *Store) FinishDialogAnswer(
	ctx context.Context,
	lease domain.DialogAnswerLease,
	state domain.DialogState,
	errCode string,
) (domain.StreamEvent, error) {
	requestID := lease.Dialog.RequestID
	sessionID := lease.Dialog.SessionID
	attemptID := lease.Attempt.AttemptID
	commandID := lease.Receipt.CommandID
	if lease.Replayed || requestID == "" || sessionID == "" || attemptID == "" {
		return domain.StreamEvent{}, fmt.Errorf("%w: active dialog answer lease is required", domain.ErrBadRequest)
	}
	if lease.Attempt.SessionID != sessionID ||
		lease.Attempt.SourceKind != domain.DeliverySourceDialog ||
		lease.Attempt.SourceID != requestID {
		return domain.StreamEvent{}, fmt.Errorf("%w: dialog answer attempt does not match lease", domain.ErrBadRequest)
	}
	if commandID != "" && (lease.Receipt.SessionID != sessionID ||
		lease.Receipt.TargetID != requestID ||
		lease.Receipt.Operation != opRespondDialog) {
		return domain.StreamEvent{}, fmt.Errorf("%w: dialog answer receipt does not match lease", domain.ErrBadRequest)
	}

	var ev domain.StreamEvent

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		dlgRow, err := q.GetDialogByRequestID(ctx, requestID)
		if err != nil {
			return mapSQLiteErr(err, "get dialog for finish")
		}
		if dlgRow.SessionID != sessionID {
			return fmt.Errorf("%w: dialog answer lease session mismatch", domain.ErrBadRequest)
		}

		now := s.now()
		nowStr := formatTime(now)
		nowNull := sql.NullString{String: nowStr, Valid: true}

		if _, err := q.UpdateDialogResolved(ctx, db.UpdateDialogResolvedParams{
			State:      string(state),
			ResolvedAt: nowNull,
			RequestID:  requestID,
		}); err != nil {
			return mapSQLiteErr(err, "update dialog resolved")
		}

		if _, err := q.UpdateDeliveryAttemptState(ctx, db.UpdateDeliveryAttemptStateParams{
			State:      string(deliveryStateForDialog(state)),
			ErrorCode:  errCode,
			FinishedAt: nowNull,
			AttemptID:  attemptID,
		}); err != nil {
			return mapSQLiteErr(err, "update dialog delivery attempt")
		}

		updatedRow, err := q.GetDialogByRequestID(ctx, requestID)
		if err != nil {
			return mapSQLiteErr(err, "reload finished dialog")
		}
		dlg, err := s.dialogFromRowTx(ctx, q, updatedRow)
		if err != nil {
			return err
		}

		ev, err = s.appendEventTx(ctx, q, dlgRow.SessionID, dlg.StreamID, "", domain.StreamEventKindDialog, domain.DialogEventPayload{
			Kind:              domain.StreamEventKindDialog,
			Dialog:            dlg,
			CommandID:         commandID,
			DeliveryAttemptID: attemptID,
		}, now)
		if err != nil {
			return err
		}

		return mapSQLiteErr(q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
			UpdatedAt: nowStr,
			ID:        dlgRow.SessionID,
		}), "touch session updated_at")
	})
	return ev, err
}

func (s *Store) CancelDialog(ctx context.Context, requestID string) (domain.StreamEvent, error) {
	var ev domain.StreamEvent
	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		var err error
		ev, err = s.cancelPendingDialogTx(ctx, q, "", requestID, s.now())
		return err
	})
	return ev, err
}

func (s *Store) cancelPendingDialogTx(ctx context.Context, q *db.Queries, sessionID, requestID string, now time.Time) (domain.StreamEvent, error) {
	dlgRow, err := q.GetDialogByRequestID(ctx, requestID)
	if err != nil {
		return domain.StreamEvent{}, mapSQLiteErr(err, "get dialog for cancel")
	}
	// Once an answer has started, the delivery result owns the dialog outcome.
	if (sessionID != "" && dlgRow.SessionID != sessionID) || dlgRow.State != string(domain.DialogStatePending) {
		return domain.StreamEvent{}, nil
	}

	dlg, err := s.dialogFromRowTx(ctx, q, dlgRow)
	if err != nil {
		return domain.StreamEvent{}, err
	}
	dlg.State = domain.DialogStateCancelled
	dlg.ResolvedAt = &now
	if _, err := q.UpdateDialogResolved(ctx, db.UpdateDialogResolvedParams{
		State:      string(dlg.State),
		ResolvedAt: ptrTimeToNull(dlg.ResolvedAt),
		RequestID:  requestID,
	}); err != nil {
		return domain.StreamEvent{}, mapSQLiteErr(err, "cancel dialog")
	}

	ev, err := s.appendEventTx(ctx, q, dlg.SessionID, dlg.StreamID, "", domain.StreamEventKindDialog, domain.DialogEventPayload{
		Kind: domain.StreamEventKindDialog, Dialog: dlg,
	}, now)
	if err != nil {
		return domain.StreamEvent{}, err
	}
	return ev, mapSQLiteErr(q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
		UpdatedAt: formatTime(now),
		ID:        dlg.SessionID,
	}), "touch session updated_at")
}

func (s *Store) cancelPendingDialogsTx(ctx context.Context, q *db.Queries, sessionID string, ids []string, now time.Time) ([]domain.StreamEvent, error) {
	var events []domain.StreamEvent
	for _, id := range ids {
		event, err := s.cancelPendingDialogTx(ctx, q, sessionID, id, now)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if event.SessionID != "" {
			events = append(events, event)
		}
	}
	return events, nil
}

func (s *Store) dialogReceiptStateTx(
	ctx context.Context,
	q *db.Queries,
	receipt *domain.CommandReceipt,
) (domain.Dialog, domain.DeliveryAttempt, error) {
	var saved dialogAnswerReceiptPayload
	if err := json.Unmarshal(receipt.ResultJSON, &saved); err != nil {
		return domain.Dialog{}, domain.DeliveryAttempt{}, fmt.Errorf("unmarshal dialog answer receipt: %w", err)
	}

	var (
		dlg    domain.Dialog
		loaded bool
	)
	if saved.Dialog.RequestID != "" {
		row, err := q.GetDialogByRequestID(ctx, saved.Dialog.RequestID)
		if err == nil {
			reloaded, convErr := s.dialogFromRowTx(ctx, q, row)
			if convErr != nil {
				return domain.Dialog{}, domain.DeliveryAttempt{}, convErr
			}
			dlg = reloaded
			loaded = true
		} else if !errors.Is(err, sql.ErrNoRows) {
			return domain.Dialog{}, domain.DeliveryAttempt{}, fmt.Errorf("reload dialog for receipt: %w", err)
		}
	}
	if !loaded {
		redacted, err := s.redactDialogIfSecretTx(ctx, q, receipt.SessionID, saved.Dialog)
		if err != nil {
			return domain.Dialog{}, domain.DeliveryAttempt{}, err
		}
		dlg = redacted
	}

	att := saved.Attempt
	if att.AttemptID != "" {
		row, err := q.GetDeliveryAttempt(ctx, att.AttemptID)
		if err == nil {
			reloaded, convErr := deliveryAttemptFromRow(row)
			if convErr != nil {
				return domain.Dialog{}, domain.DeliveryAttempt{}, convErr
			}
			att = reloaded
		} else if !errors.Is(err, sql.ErrNoRows) {
			return domain.Dialog{}, domain.DeliveryAttempt{}, fmt.Errorf("reload attempt for dialog receipt: %w", err)
		}
	}

	return dlg, att, nil
}

func parseDialogRow(r db.Dialog) (domain.Dialog, error) {
	createdAt, err := parseTime(r.CreatedAt)
	if err != nil {
		return domain.Dialog{}, fmt.Errorf("parse dialog created_at: %w", err)
	}
	resolvedAt, err := nullTimeToPtr(r.ResolvedAt)
	if err != nil {
		return domain.Dialog{}, fmt.Errorf("parse dialog resolved_at: %w", err)
	}
	var answer json.RawMessage
	if r.AnswerJson.Valid && r.AnswerJson.String != "" {
		answer = json.RawMessage(r.AnswerJson.String)
	}
	return domain.Dialog{
		RequestID:   r.RequestID,
		SessionID:   r.SessionID,
		StreamID:    r.StreamID,
		Kind:        r.Kind,
		SchemaJSON:  json.RawMessage(r.SchemaJson),
		PayloadJSON: json.RawMessage(r.PayloadJson),
		State:       domain.DialogState(r.State),
		AnswerJSON:  answer,
		CreatedAt:   createdAt,
		ResolvedAt:  resolvedAt,
	}, nil
}

func dialogFromRow(r db.Dialog, secrets secretProjectionState) (domain.Dialog, error) {
	d, err := parseDialogRow(r)
	if err != nil {
		return domain.Dialog{}, err
	}
	if redaction := secrets.dialogRedaction(0, d.StreamID, d.RequestID, d.PayloadJSON, d.SchemaJSON, d.AnswerJSON); redaction.isRedacted() {
		return redactDialogWithReason(d, redaction), nil
	}
	return d, nil
}

func redactDialog(d domain.Dialog) domain.Dialog {
	return redactDialogWithReason(d, secretRedactionExplicit)
}

func redactDialogWithReason(d domain.Dialog, redaction secretRedaction) domain.Dialog {
	d.SchemaJSON = json.RawMessage(`{}`)
	d.PayloadJSON = json.RawMessage(redaction.dialogPayload())
	d.AnswerJSON = nil
	return d
}

func deliveryStateForDialog(state domain.DialogState) domain.DeliveryState {
	switch state {
	case domain.DialogStateAnswered:
		return domain.DeliveryStateDelivered
	case domain.DialogStateUncertain:
		return domain.DeliveryStateUncertain
	case domain.DialogStateFailed, domain.DialogStateCancelled, domain.DialogStateExpired:
		return domain.DeliveryStateNotSent
	default:
		return domain.DeliveryStateUncertain
	}
}
