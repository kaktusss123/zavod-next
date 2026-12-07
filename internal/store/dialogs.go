package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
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
		ev, evErr = s.appendEventTx(ctx, q, d.SessionID, d.StreamID, "", domain.StreamEventKindDialog, domain.DialogEventPayload{
			Kind:                domain.StreamEventKindDialog,
			Dialog:              d,
			RestoredFromArchive: restored,
		}, now)
		if evErr != nil {
			return evErr
		}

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

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		// Step 1: Always check command_receipts FIRST so retries in the owning session
		// never fail with false 409, while never returning or probing receipts from another session.
		if req.CommandID != "" {
			receipt, err := findReceiptTx(ctx, q, req.CommandID, opRespondDialog, req.RequestID)
			if err != nil {
				return err
			}
			if receipt != nil && receipt.SessionID == req.SessionID {
				if receipt.BodyHash != req.BodyHash {
					return receiptConflict(req.CommandID)
				}
				dlg, att, err := s.dialogReceiptStateTx(ctx, q, receipt)
				if err != nil {
					return err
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
		existingDlg, err := dialogFromRow(existingRow)
		if err != nil {
			return err
		}
		if existingDlg.State != domain.DialogStatePending {
			return fmt.Errorf("dialog %q is not pending: %w", req.RequestID, domain.ErrConflict)
		}
		if err := validateDialogAnswer(existingDlg, req.AnswerJSON); err != nil {
			return err
		}

		// Step 2: Atomic pending -> answering transition.
		answerStr := string(bytes.TrimSpace(req.AnswerJSON))
		affected, err := q.MarkDialogAnswering(ctx, db.MarkDialogAnsweringParams{
			AnswerJson: sql.NullString{String: answerStr, Valid: true},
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
		dlg, err := dialogFromRow(dlgRow)
		if err != nil {
			return err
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
		if req.CommandID != "" {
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
	})
	return lease, err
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
		dlg, err := dialogFromRow(updatedRow)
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

	dlg, err := dialogFromRow(dlgRow)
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

	dlg := saved.Dialog
	if dlg.RequestID != "" {
		row, err := q.GetDialogByRequestID(ctx, dlg.RequestID)
		if err == nil {
			reloaded, convErr := dialogFromRow(row)
			if convErr != nil {
				return domain.Dialog{}, domain.DeliveryAttempt{}, convErr
			}
			dlg = reloaded
		} else if !errors.Is(err, sql.ErrNoRows) {
			return domain.Dialog{}, domain.DeliveryAttempt{}, fmt.Errorf("reload dialog for receipt: %w", err)
		}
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

func dialogFromRow(r db.Dialog) (domain.Dialog, error) {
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

func validateDialogAnswer(dlg domain.Dialog, rawAnswer json.RawMessage) error {
	schema := decodeOptionalJSONObject(dlg.SchemaJSON)
	payload := decodeOptionalJSONObject(dlg.PayloadJSON)
	requiredFields := stringSliceField(schema, "required")
	kind := strings.ToLower(strings.TrimSpace(dlg.Kind))

	if (kind == "user_input" || slices.Contains(requiredFields, "answers")) && hasSecretUserInputQuestion(payload) {
		return fmt.Errorf("user_input dialog with isSecret question cannot be answered in plaintext store: %w", domain.ErrForbidden)
	}

	trimmed := bytes.TrimSpace(rawAnswer)
	if len(trimmed) == 0 {
		return fmt.Errorf("dialog answer must be a JSON object: %w", domain.ErrBadRequest)
	}
	var answer map[string]any
	if err := json.Unmarshal(trimmed, &answer); err != nil || answer == nil {
		return fmt.Errorf("dialog answer must be a JSON object: %w", domain.ErrBadRequest)
	}

	// Older Codex sessions stored these requests as confirm dialogs.
	if kind == domain.DialogKindMCPElicitation || (kind == "confirm" && payload["serverName"] != nil && payload["mode"] != nil) {
		return domain.ValidateMCPElicitationAnswer(payload, answer)
	}

	for _, field := range requiredFields {
		val, exists := answer[field]
		if !exists || val == nil {
			return fmt.Errorf("dialog answer missing required field %q: %w", field, domain.ErrBadRequest)
		}
	}

	switch {
	case kind == "user_input" || slices.Contains(requiredFields, "answers"):
		_, err := domain.NormalizeQuestionAnswers(payload, answer)
		return err
	case kind == "permissions":
		return validatePermissionsAnswer(answer, schema, payload)
	case kind == "confirm" || kind == "approval" || strings.Contains(kind, "approval"):
		return validateApprovalAnswer(answer, schema, payload)
	default:
		return nil
	}
}

func hasSecretUserInputQuestion(payload map[string]any) bool {
	if payload == nil {
		return false
	}
	questions, ok := payload["questions"].([]any)
	if !ok {
		return false
	}
	for _, qItem := range questions {
		qObj, ok := qItem.(map[string]any)
		if !ok || qObj == nil {
			continue
		}
		if isSecret, ok := qObj["isSecret"].(bool); ok && isSecret {
			return true
		}
		if isSecret, ok := qObj["is_secret"].(bool); ok && isSecret {
			return true
		}
	}
	return false
}

func validatePermissionsAnswer(answer, schema, payload map[string]any) error {
	permsRaw, ok := answer["permissions"]
	if !ok {
		return fmt.Errorf("permissions dialog answer requires permissions object: %w", domain.ErrBadRequest)
	}
	permsObj, ok := permsRaw.(map[string]any)
	if !ok || permsObj == nil {
		return fmt.Errorf("permissions dialog answer.permissions must be a JSON object: %w", domain.ErrBadRequest)
	}

	scopeRaw, ok := answer["scope"]
	if !ok {
		return fmt.Errorf("permissions dialog answer requires scope: %w", domain.ErrBadRequest)
	}
	scope, ok := scopeRaw.(string)
	if !ok || strings.TrimSpace(scope) == "" {
		return fmt.Errorf("permissions dialog answer.scope must be a non-empty string: %w", domain.ErrBadRequest)
	}

	if allowedScopes := schemaPropertyEnum(schema, "scope"); len(allowedScopes) > 0 {
		if !matchesAnyJSONValue(scope, allowedScopes) {
			return fmt.Errorf("permissions dialog answer.scope %q is not allowed: %w", scope, domain.ErrBadRequest)
		}
	} else if scope != "turn" && scope != "session" {
		return fmt.Errorf("permissions dialog answer.scope must be \"turn\" or \"session\": %w", domain.ErrBadRequest)
	}

	requested, _ := payload["permissions"].(map[string]any)
	return domain.ValidatePermissionGrant(permsObj, requested)
}

func validateApprovalAnswer(answer, schema, payload map[string]any) error {
	decisionVal, ok := answer["decision"]
	if !ok || decisionVal == nil {
		return fmt.Errorf("approval dialog answer requires decision field: %w", domain.ErrBadRequest)
	}
	if s, ok := decisionVal.(string); ok && strings.TrimSpace(s) == "" {
		return fmt.Errorf("approval dialog answer.decision must not be empty: %w", domain.ErrBadRequest)
	}

	if avail, ok := payload["availableDecisions"].([]any); ok {
		if !matchesApprovalDecision(decisionVal, avail) {
			return fmt.Errorf("approval dialog decision is not in availableDecisions: %w", domain.ErrBadRequest)
		}
		return nil
	}

	if allowed := schemaPropertyEnum(schema, "decision"); len(allowed) > 0 {
		if !matchesApprovalDecision(decisionVal, allowed) {
			return fmt.Errorf("approval dialog decision is not in schema enum: %w", domain.ErrBadRequest)
		}
		return nil
	}

	switch v := decisionVal.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("approval dialog answer.decision must not be empty: %w", domain.ErrBadRequest)
		}
		return nil
	case map[string]any:
		if len(v) == 0 {
			return fmt.Errorf("approval dialog answer.decision object must not be empty: %w", domain.ErrBadRequest)
		}
		if _, hasDenied := v["denied"]; hasDenied && !isLegacyDeniedDecision(v) {
			return fmt.Errorf("approval dialog answer.decision legacy denied object is malformed: %w", domain.ErrBadRequest)
		}
		return nil
	default:
		return fmt.Errorf("approval dialog answer.decision must be a string or policy object: %w", domain.ErrBadRequest)
	}
}

func matchesApprovalDecision(decisionVal any, allowed []any) bool {
	if m, ok := decisionVal.(map[string]any); ok {
		if _, hasDenied := m["denied"]; hasDenied {
			if !isLegacyDeniedDecision(m) {
				return false
			}
			for _, candidate := range allowed {
				if reflect.DeepEqual(m, candidate) {
					return true
				}
				if cs, ok := candidate.(string); ok && cs == "denied" {
					return true
				}
				if cm, ok := candidate.(map[string]any); ok && isLegacyDeniedDecision(cm) {
					return true
				}
			}
			return false
		}
	}
	return matchesAnyJSONValue(decisionVal, allowed)
}

func isLegacyDeniedDecision(m map[string]any) bool {
	if len(m) != 1 {
		return false
	}
	rawDenied, ok := m["denied"]
	if !ok || rawDenied == nil {
		return false
	}
	inner, ok := rawDenied.(map[string]any)
	if !ok || len(inner) != 1 {
		return false
	}
	rej, ok := inner["rejection"]
	if !ok {
		return false
	}
	_, ok = rej.(string)
	return ok
}

func decodeOptionalJSONObject(raw json.RawMessage) map[string]any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil
	}
	return obj
}

func stringSliceField(obj map[string]any, key string) []string {
	if obj == nil {
		return nil
	}
	raw, ok := obj[key].([]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func schemaPropertyEnum(schema map[string]any, prop string) []any {
	if schema == nil {
		return nil
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok || props == nil {
		return nil
	}
	propSchema, ok := props[prop].(map[string]any)
	if !ok || propSchema == nil {
		return nil
	}
	enumVals, ok := propSchema["enum"].([]any)
	if !ok || len(enumVals) == 0 {
		return nil
	}
	return enumVals
}

func matchesAnyJSONValue(val any, allowed []any) bool {
	for _, candidate := range allowed {
		if reflect.DeepEqual(val, candidate) {
			return true
		}
	}
	return false
}
