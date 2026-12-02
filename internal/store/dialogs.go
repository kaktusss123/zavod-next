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

		var evErr error
		ev, evErr = s.appendEventTx(ctx, q, d.SessionID, d.StreamID, "", domain.StreamEventKindDialog, domain.DialogEventPayload{
			Kind:   domain.StreamEventKindDialog,
			Dialog: d,
		}, now)
		if evErr != nil {
			return evErr
		}

		return mapSQLiteErr(q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
			UpdatedAt: formatTime(now),
			ID:        d.SessionID,
		}), "touch session updated_at")
	})
	return ev, err
}

func (s *Store) BeginDialogAnswer(
	ctx context.Context,
	req domain.BeginDialogAnswerReq,
) (domain.DialogAnswerLease, error) {
	var lease domain.DialogAnswerLease

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		// Step 1: Always check command_receipts FIRST so retries never fail with false 409.
		if req.CommandID != "" {
			receipt, err := lookupReceiptTx(ctx, q, req.CommandID, opRespondDialog, req.RequestID, req.BodyHash)
			if err != nil {
				return err
			}
			if receipt != nil {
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

		ev, err := s.appendEventTx(ctx, q, req.SessionID, dlg.StreamID, "", domain.StreamEventKindDialog, domain.DialogEventPayload{
			Kind:   domain.StreamEventKindDialog,
			Dialog: dlg,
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

		if err := q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
			UpdatedAt: nowStr,
			ID:        req.SessionID,
		}); err != nil {
			return mapSQLiteErr(err, "touch session updated_at")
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
	requestID, attemptID string,
	state domain.DialogState,
	errCode string,
) (domain.StreamEvent, error) {
	var ev domain.StreamEvent

	err := s.withWriterTx(ctx, func(q *db.Queries) error {
		dlgRow, err := q.GetDialogByRequestID(ctx, requestID)
		if err != nil {
			return mapSQLiteErr(err, "get dialog for finish")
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

		if attemptID != "" {
			if _, err := q.UpdateDeliveryAttemptState(ctx, db.UpdateDeliveryAttemptStateParams{
				State:      string(deliveryStateForDialog(state)),
				ErrorCode:  errCode,
				FinishedAt: nowNull,
				AttemptID:  attemptID,
			}); err != nil {
				return mapSQLiteErr(err, "update dialog delivery attempt")
			}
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
			Kind:   domain.StreamEventKindDialog,
			Dialog: dlg,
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
		dlgRow, err := q.GetDialogByRequestID(ctx, requestID)
		if err != nil {
			return mapSQLiteErr(err, "get dialog for cancel")
		}

		now := s.now()
		nowStr := formatTime(now)
		if _, err := q.UpdateDialogResolved(ctx, db.UpdateDialogResolvedParams{
			State:      string(domain.DialogStateCancelled),
			ResolvedAt: sql.NullString{String: nowStr, Valid: true},
			RequestID:  requestID,
		}); err != nil {
			return mapSQLiteErr(err, "cancel dialog")
		}

		updatedRow, err := q.GetDialogByRequestID(ctx, requestID)
		if err != nil {
			return mapSQLiteErr(err, "reload cancelled dialog")
		}
		dlg, err := dialogFromRow(updatedRow)
		if err != nil {
			return err
		}

		ev, err = s.appendEventTx(ctx, q, dlgRow.SessionID, dlg.StreamID, "", domain.StreamEventKindDialog, domain.DialogEventPayload{
			Kind:   domain.StreamEventKindDialog,
			Dialog: dlg,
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

	for _, field := range requiredFields {
		val, exists := answer[field]
		if !exists || val == nil {
			return fmt.Errorf("dialog answer missing required field %q: %w", field, domain.ErrBadRequest)
		}
	}

	switch {
	case kind == "user_input" || slices.Contains(requiredFields, "answers"):
		return validateUserInputAnswer(answer, payload)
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

func validateUserInputAnswer(answer, payload map[string]any) error {
	answersRaw, ok := answer["answers"]
	if !ok {
		return fmt.Errorf("user_input dialog answer requires answers object: %w", domain.ErrBadRequest)
	}
	answersMap, ok := answersRaw.(map[string]any)
	if !ok || answersMap == nil {
		return fmt.Errorf("user_input dialog answer.answers must be a JSON object: %w", domain.ErrBadRequest)
	}

	for qID, entry := range answersMap {
		if err := validateUserInputAnswerEntry(qID, entry); err != nil {
			return err
		}
	}

	if questions, ok := payload["questions"].([]any); ok && len(questions) > 0 {
		sawQuestionID := false
		for _, qItem := range questions {
			qID := extractQuestionID(qItem)
			if qID == "" {
				continue
			}
			sawQuestionID = true
			entry, exists := answersMap[qID]
			if !exists {
				return fmt.Errorf("user_input dialog answer missing answer for question %q: %w", qID, domain.ErrBadRequest)
			}
			if err := validateUserInputAnswerEntry(qID, entry); err != nil {
				return err
			}
		}
		if !sawQuestionID && len(answersMap) == 0 {
			return fmt.Errorf("user_input dialog answer requires at least one answered question: %w", domain.ErrBadRequest)
		}
	}

	return nil
}

func validateUserInputAnswerEntry(qID string, entry any) error {
	entryObj, ok := entry.(map[string]any)
	if !ok || entryObj == nil {
		return fmt.Errorf("user_input answer for %q must be an object with non-empty answers array: %w", qID, domain.ErrBadRequest)
	}
	valsRaw, ok := entryObj["answers"]
	if !ok {
		return fmt.Errorf("user_input answer for %q missing answers array: %w", qID, domain.ErrBadRequest)
	}
	vals, ok := valsRaw.([]any)
	if !ok || len(vals) == 0 {
		return fmt.Errorf("user_input answer for %q must contain at least one non-empty string: %w", qID, domain.ErrBadRequest)
	}
	for _, item := range vals {
		s, ok := item.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return fmt.Errorf("user_input answer for %q must contain only non-empty strings: %w", qID, domain.ErrBadRequest)
		}
	}
	return nil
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

	return validateGrantedPermissions(permsObj, payload)
}

func validateGrantedPermissions(granted, payload map[string]any) error {
	if len(granted) == 0 {
		return nil
	}

	var requested map[string]any
	if payload != nil {
		requested, _ = payload["permissions"].(map[string]any)
	}

	for key, val := range granted {
		switch key {
		case "network":
			if err := validateGrantedNetworkPermission(val, requested); err != nil {
				return err
			}
		case "fileSystem":
			if err := validateGrantedFileSystemPermission(val, requested); err != nil {
				return err
			}
		default:
			return fmt.Errorf("permissions dialog answer contains unsupported permission key %q: %w", key, domain.ErrBadRequest)
		}
	}
	return nil
}

func validateGrantedNetworkPermission(val any, requested map[string]any) error {
	if val == nil {
		return nil
	}
	netObj, ok := val.(map[string]any)
	if !ok {
		return fmt.Errorf("permissions dialog answer.permissions.network must be a JSON object: %w", domain.ErrBadRequest)
	}
	for k, v := range netObj {
		if k != "enabled" {
			return fmt.Errorf("permissions dialog answer.permissions.network contains unsupported key %q: %w", k, domain.ErrBadRequest)
		}
		if v == nil {
			continue
		}
		enabled, ok := v.(bool)
		if !ok {
			return fmt.Errorf("permissions dialog answer.permissions.network.enabled must be a boolean: %w", domain.ErrBadRequest)
		}
		if enabled && !requestedNetworkEnabled(requested) {
			return fmt.Errorf("permissions dialog answer grants network.enabled=true which was not requested: %w", domain.ErrBadRequest)
		}
	}
	return nil
}

func requestedNetworkEnabled(requested map[string]any) bool {
	if requested == nil {
		return false
	}
	reqNet, ok := requested["network"].(map[string]any)
	if !ok || reqNet == nil {
		return false
	}
	enabled, ok := reqNet["enabled"].(bool)
	return ok && enabled
}

func validateGrantedFileSystemPermission(val any, requested map[string]any) error {
	if val == nil {
		return nil
	}
	fsObj, ok := val.(map[string]any)
	if !ok {
		return fmt.Errorf("permissions dialog answer.permissions.fileSystem must be a JSON object: %w", domain.ErrBadRequest)
	}

	var reqFS map[string]any
	if requested != nil {
		reqFS, _ = requested["fileSystem"].(map[string]any)
	}

	for mode, pathsRaw := range fsObj {
		if mode != "read" && mode != "write" {
			return fmt.Errorf("permissions dialog answer.permissions.fileSystem contains unsupported key %q: %w", mode, domain.ErrBadRequest)
		}
		if pathsRaw == nil {
			continue
		}
		paths, ok := pathsRaw.([]any)
		if !ok {
			return fmt.Errorf("permissions dialog answer.permissions.fileSystem.%s must be an array of strings: %w", mode, domain.ErrBadRequest)
		}
		if len(paths) == 0 {
			continue
		}
		allowedPaths := stringSetField(reqFS, mode)
		for _, item := range paths {
			p, ok := item.(string)
			if !ok || strings.TrimSpace(p) == "" {
				return fmt.Errorf("permissions dialog answer.permissions.fileSystem.%s must contain non-empty strings: %w", mode, domain.ErrBadRequest)
			}
			if _, exists := allowedPaths[p]; !exists {
				return fmt.Errorf("permissions dialog answer grants unrequested fileSystem.%s path %q: %w", mode, p, domain.ErrBadRequest)
			}
		}
	}
	return nil
}

func stringSetField(obj map[string]any, key string) map[string]struct{} {
	if obj == nil {
		return nil
	}
	raw, ok := obj[key].([]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out[s] = struct{}{}
		}
	}
	return out
}

func validateApprovalAnswer(answer, schema, payload map[string]any) error {
	decisionVal, ok := answer["decision"]
	if !ok || decisionVal == nil {
		return fmt.Errorf("approval dialog answer requires decision field: %w", domain.ErrBadRequest)
	}
	if s, ok := decisionVal.(string); ok && strings.TrimSpace(s) == "" {
		return fmt.Errorf("approval dialog answer.decision must not be empty: %w", domain.ErrBadRequest)
	}

	if avail, ok := payload["availableDecisions"].([]any); ok && len(avail) > 0 {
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
	if !ok || inner == nil {
		return false
	}
	for k, v := range inner {
		if k != "rejection" {
			return false
		}
		if v != nil {
			if _, ok := v.(string); !ok {
				return false
			}
		}
	}
	return true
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

func extractQuestionID(qItem any) string {
	switch v := qItem.(type) {
	case map[string]any:
		if id, ok := v["id"].(string); ok {
			return strings.TrimSpace(id)
		}
		return ""
	case string:
		return strings.TrimSpace(v)
	default:
		return ""
	}
}

func matchesAnyJSONValue(val any, allowed []any) bool {
	for _, candidate := range allowed {
		if reflect.DeepEqual(val, candidate) {
			return true
		}
	}
	return false
}
