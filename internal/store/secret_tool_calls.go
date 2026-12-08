package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pressly/goose/v3"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const secretToolCallsBackfillVersion int64 = 9

type secretToolCallAddr struct {
	sessionID string
	secretToolCallKey
}

type secretToolCallKey struct {
	streamID   string
	turnID     string
	toolCallID string
}

type secretToolCallSet map[secretToolCallKey]struct{}

func (s secretToolCallSet) contains(streamID, turnID, toolCallID string) bool {
	if len(s) == 0 || streamID == "" || turnID == "" || toolCallID == "" {
		return false
	}
	_, ok := s[secretToolCallKey{streamID: streamID, turnID: turnID, toolCallID: toolCallID}]
	return ok
}

func hasDirectDialogSecretMarker(payloadJSON, schemaJSON, answerJSON []byte) bool {
	return domain.HasSecretMarkerJSON(payloadJSON) ||
		domain.HasSecretMarkerJSON(schemaJSON) ||
		domain.HasSecretMarkerJSON(answerJSON)
}

func extractPermissionSchemaKey(schemaJSON []byte) (turnID, toolCallID string, ok bool) {
	trimmed := bytes.TrimSpace(schemaJSON)
	if len(trimmed) == 0 ||
		(!bytes.Contains(trimmed, []byte("x-zavod-permission")) && !bytes.Contains(trimmed, []byte(`\u`))) {
		return "", "", false
	}
	obj, present, err := decodeJSONObjectWithNumbers(trimmed)
	if err != nil || !present {
		return "", "", false
	}
	meta, ok := obj["x-zavod-permission"].(map[string]any)
	if !ok || meta == nil {
		return "", "", false
	}
	turnID, _ = meta["turnId"].(string)
	toolCallID, _ = meta["toolCallId"].(string)
	if strings.TrimSpace(turnID) == "" || strings.TrimSpace(toolCallID) == "" {
		return "", "", false
	}
	return turnID, toolCallID, true
}

func isDialogKeyInSet(streamID string, schemaJSON []byte, secrets secretToolCallSet) bool {
	if len(secrets) == 0 || streamID == "" {
		return false
	}
	turnID, toolCallID, ok := extractPermissionSchemaKey(schemaJSON)
	return ok && secrets.contains(streamID, turnID, toolCallID)
}

func loadSecretToolCallsTx(ctx context.Context, q *db.Queries, sessionID string) (secretToolCallSet, error) {
	rows, err := q.ListSecretToolCallsBySession(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list secret tool calls for session %q: %w", sessionID, err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	set := make(secretToolCallSet, len(rows))
	for _, r := range rows {
		set[secretToolCallKey{
			streamID:   r.StreamID,
			turnID:     r.TurnID,
			toolCallID: r.ToolCallID,
		}] = struct{}{}
	}
	return set, nil
}

func isDialogSecretTx(ctx context.Context, q *db.Queries, sessionID string, d domain.Dialog) (bool, error) {
	if hasDirectDialogSecretMarker(d.PayloadJSON, d.SchemaJSON, d.AnswerJSON) {
		return true, nil
	}
	if turnID, toolCallID, ok := extractPermissionSchemaKey(d.SchemaJSON); ok {
		marked, err := q.HasSecretToolCall(ctx, db.HasSecretToolCallParams{
			SessionID:  sessionID,
			StreamID:   resolveStreamID(sessionID, d.StreamID),
			TurnID:     turnID,
			ToolCallID: toolCallID,
		})
		if err != nil {
			return false, fmt.Errorf("check secret tool call for dialog %q: %w", d.RequestID, err)
		}
		return marked != 0, nil
	}
	return false, nil
}

func dialogFromRowTx(ctx context.Context, q *db.Queries, r db.Dialog) (domain.Dialog, error) {
	d, err := parseDialogRow(r)
	if err != nil {
		return domain.Dialog{}, err
	}
	return redactDialogIfSecretTx(ctx, q, d.SessionID, d)
}

func redactDialogIfSecretTx(ctx context.Context, q *db.Queries, sessionID string, d domain.Dialog) (domain.Dialog, error) {
	secret, err := isDialogSecretTx(ctx, q, sessionID, d)
	if err != nil {
		return domain.Dialog{}, err
	}
	if secret {
		return redactDialog(d), nil
	}
	return d, nil
}

func backfillSecretToolCallsMigration() *goose.Migration {
	return goose.NewGoMigration(
		secretToolCallsBackfillVersion,
		&goose.GoFunc{RunTx: backfillSecretToolCallsTx},
		&goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM secret_tool_calls`)
			return err
		}},
	)
}

func backfillSecretToolCallsTx(ctx context.Context, tx *sql.Tx) error {
	keys := make(map[secretToolCallAddr]struct{})
	addKey := func(sessionID, streamID, turnID, toolCallID string) {
		if strings.TrimSpace(sessionID) == "" ||
			strings.TrimSpace(streamID) == "" ||
			strings.TrimSpace(turnID) == "" ||
			strings.TrimSpace(toolCallID) == "" {
			return
		}
		keys[secretToolCallAddr{
			sessionID: sessionID,
			secretToolCallKey: secretToolCallKey{
				streamID:   streamID,
				turnID:     turnID,
				toolCallID: toolCallID,
			},
		}] = struct{}{}
	}

	if err := collectSecretEventKeysTx(ctx, tx, addKey); err != nil {
		return err
	}
	if err := collectSecretDialogKeysTx(ctx, tx, addKey); err != nil {
		return err
	}
	if len(keys) == 0 {
		return nil
	}

	stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO secret_tool_calls (
		session_id, stream_id, turn_id, tool_call_id
	) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare secret_tool_calls backfill insert: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	for addr := range keys {
		if _, err := stmt.ExecContext(ctx, addr.sessionID, addr.streamID, addr.turnID, addr.toolCallID); err != nil {
			return fmt.Errorf("insert backfilled secret_tool_calls key: %w", err)
		}
	}
	return nil
}

func collectSecretEventKeysTx(
	ctx context.Context,
	tx *sql.Tx,
	addKey func(sessionID, streamID, turnID, toolCallID string),
) error {
	rows, err := tx.QueryContext(ctx, `SELECT session_id, stream_id, turn_id, kind, payload_json
		FROM stream_events
		WHERE kind IN ('tool_call', 'dialog')`)
	if err != nil {
		return fmt.Errorf("scan candidate secret stream_events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var sessionID, streamID, turnID, kind, payloadJSON string
		if err := rows.Scan(&sessionID, &streamID, &turnID, &kind, &payloadJSON); err != nil {
			return fmt.Errorf("scan secret stream_event row: %w", err)
		}
		raw := []byte(payloadJSON)
		if !domain.MayContainSecretMarkerBytes(raw) {
			continue
		}
		switch domain.StreamEventKind(kind) {
		case domain.StreamEventKindToolCall:
			var payload domain.ToolCallEventPayload
			if err := json.Unmarshal(raw, &payload); err != nil {
				continue
			}
			if domain.HasSecretMarkerJSON([]byte(payload.RawArguments)) ||
				domain.HasSecretMarkerJSON([]byte(payload.Output)) {
				addKey(sessionID, streamID, turnID, payload.ToolCallID)
			}
		case domain.StreamEventKindDialog:
			var payload domain.DialogEventPayload
			if err := json.Unmarshal(raw, &payload); err != nil {
				continue
			}
			if !hasDirectDialogSecretMarker(payload.Dialog.PayloadJSON, payload.Dialog.SchemaJSON, payload.Dialog.AnswerJSON) {
				continue
			}
			if metaTurnID, toolCallID, ok := extractPermissionSchemaKey(payload.Dialog.SchemaJSON); ok {
				addKey(sessionID, streamID, metaTurnID, toolCallID)
			}
		}
	}
	return rows.Err()
}

func collectSecretDialogKeysTx(
	ctx context.Context,
	tx *sql.Tx,
	addKey func(sessionID, streamID, turnID, toolCallID string),
) error {
	rows, err := tx.QueryContext(ctx, `SELECT session_id, stream_id, schema_json, payload_json, answer_json
		FROM dialogs`)
	if err != nil {
		return fmt.Errorf("scan candidate secret dialogs: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			sessionID, streamID, schemaJSON, payloadJSON string
			answerJSON                                   sql.NullString
		)
		if err := rows.Scan(&sessionID, &streamID, &schemaJSON, &payloadJSON, &answerJSON); err != nil {
			return fmt.Errorf("scan secret dialog row: %w", err)
		}
		payloadRaw := []byte(payloadJSON)
		schemaRaw := []byte(schemaJSON)
		var answerRaw []byte
		if answerJSON.Valid {
			answerRaw = []byte(answerJSON.String)
		}
		if !domain.MayContainSecretMarkerBytes(payloadRaw) &&
			!domain.MayContainSecretMarkerBytes(schemaRaw) &&
			!domain.MayContainSecretMarkerBytes(answerRaw) {
			continue
		}
		if !hasDirectDialogSecretMarker(payloadRaw, schemaRaw, answerRaw) {
			continue
		}
		if turnID, toolCallID, ok := extractPermissionSchemaKey(schemaRaw); ok {
			addKey(sessionID, streamID, turnID, toolCallID)
		}
	}
	return rows.Err()
}
