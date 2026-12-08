package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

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

type secretToolCallState struct {
	keys                 secretToolCallSet
	invalidateThroughSeq int64
	hasVolatile          bool
}

func (st secretToolCallState) requiresBaseline(afterSeq int64) bool {
	if afterSeq <= 0 {
		return false
	}
	return st.hasVolatile || afterSeq <= st.invalidateThroughSeq
}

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

func (s *Store) recordVolatileSecretToolCalls(sessionID string, events []domain.NewStreamEvent) {
	var keys []secretToolCallKey
	for _, ne := range events {
		if strings.TrimSpace(ne.SecretToolCallID) == "" || strings.TrimSpace(ne.TurnID) == "" {
			continue
		}
		keys = append(keys, secretToolCallKey{
			streamID:   resolveStreamID(sessionID, ne.StreamID),
			turnID:     ne.TurnID,
			toolCallID: ne.SecretToolCallID,
		})
	}
	if len(keys) == 0 {
		return
	}
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	if s.volatileSecrets == nil {
		s.volatileSecrets = make(map[string]secretToolCallSet)
	}
	set := s.volatileSecrets[sessionID]
	if set == nil {
		set = make(secretToolCallSet, len(keys))
		s.volatileSecrets[sessionID] = set
	}
	for _, k := range keys {
		set[k] = struct{}{}
	}
}

func (s *Store) clearVolatileSecretToolCalls(sessionID string, events []domain.NewStreamEvent) {
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	set := s.volatileSecrets[sessionID]
	if len(set) == 0 {
		return
	}
	for _, ne := range events {
		if strings.TrimSpace(ne.SecretToolCallID) == "" || strings.TrimSpace(ne.TurnID) == "" {
			continue
		}
		delete(set, secretToolCallKey{
			streamID:   resolveStreamID(sessionID, ne.StreamID),
			turnID:     ne.TurnID,
			toolCallID: ne.SecretToolCallID,
		})
	}
	if len(set) == 0 {
		delete(s.volatileSecrets, sessionID)
	}
}

func (s *Store) clearSessionVolatileSecrets(sessionID string) {
	s.secretMu.Lock()
	delete(s.volatileSecrets, sessionID)
	s.secretMu.Unlock()
}

func (s *Store) hasVolatileSecretToolCall(sessionID, streamID, turnID, toolCallID string) bool {
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	return s.volatileSecrets[sessionID].contains(streamID, turnID, toolCallID)
}

func (s *Store) mergeVolatileSecretToolCalls(sessionID string, set secretToolCallSet) (secretToolCallSet, bool) {
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	volatile := s.volatileSecrets[sessionID]
	if len(volatile) == 0 {
		return set, false
	}
	if set == nil {
		set = make(secretToolCallSet, len(volatile))
	}
	for k := range volatile {
		set[k] = struct{}{}
	}
	return set, true
}

func (s *Store) loadSecretToolCallsTx(ctx context.Context, q *db.Queries, sessionID string) (secretToolCallState, error) {
	rows, err := q.ListSecretToolCallsBySession(ctx, sessionID)
	if err != nil {
		return secretToolCallState{}, fmt.Errorf("list secret tool calls for session %q: %w", sessionID, err)
	}
	var (
		set                  secretToolCallSet
		invalidateThroughSeq int64
	)
	if len(rows) > 0 {
		set = make(secretToolCallSet, len(rows))
		for _, r := range rows {
			set[secretToolCallKey{
				streamID:   r.StreamID,
				turnID:     r.TurnID,
				toolCallID: r.ToolCallID,
			}] = struct{}{}
			if r.InvalidateThroughSeq > invalidateThroughSeq {
				invalidateThroughSeq = r.InvalidateThroughSeq
			}
		}
	}
	merged, hasVolatile := s.mergeVolatileSecretToolCalls(sessionID, set)
	return secretToolCallState{
		keys:                 merged,
		invalidateThroughSeq: invalidateThroughSeq,
		hasVolatile:          hasVolatile,
	}, nil
}

func (s *Store) isDialogSecretTx(ctx context.Context, q *db.Queries, sessionID string, d domain.Dialog) (bool, error) {
	if hasDirectDialogSecretMarker(d.PayloadJSON, d.SchemaJSON, d.AnswerJSON) {
		return true, nil
	}
	if turnID, toolCallID, ok := extractPermissionSchemaKey(d.SchemaJSON); ok {
		streamID := resolveStreamID(sessionID, d.StreamID)
		if s.hasVolatileSecretToolCall(sessionID, streamID, turnID, toolCallID) {
			return true, nil
		}
		marked, err := q.HasSecretToolCall(ctx, db.HasSecretToolCallParams{
			SessionID:  sessionID,
			StreamID:   streamID,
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

func (s *Store) dialogFromRowTx(ctx context.Context, q *db.Queries, r db.Dialog) (domain.Dialog, error) {
	d, err := parseDialogRow(r)
	if err != nil {
		return domain.Dialog{}, err
	}
	return s.redactDialogIfSecretTx(ctx, q, d.SessionID, d)
}

func (s *Store) redactDialogIfSecretTx(ctx context.Context, q *db.Queries, sessionID string, d domain.Dialog) (domain.Dialog, error) {
	secret, err := s.isDialogSecretTx(ctx, q, sessionID, d)
	if err != nil {
		return domain.Dialog{}, err
	}
	if secret {
		return redactDialog(d), nil
	}
	return d, nil
}

type existingSecretAddress struct {
	found    bool
	toolCall *domain.ToolCallEventPayload
}

const (
	lookupExistingToolCallSQL = `SELECT payload_json
FROM stream_events
WHERE stream_id = ?
  AND session_id = ?
  AND turn_id = ?
  AND kind = 'tool_call'
  AND CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.toolCallId') END = ?
ORDER BY seq DESC
LIMIT 1`

	lookupExistingDialogsByStreamSQL = `SELECT schema_json
FROM dialogs
WHERE session_id = ?
  AND stream_id = ?`
)

func marshalRedactedToolCallPayload(payload domain.ToolCallEventPayload) (json.RawMessage, error) {
	kind := payload.Kind
	if kind == "" {
		kind = domain.StreamEventKindToolCall
	}
	redacted, err := json.Marshal(domain.ToolCallEventPayload{
		Kind:          kind,
		ToolCallID:    payload.ToolCallID,
		Name:          "tool",
		Category:      payload.Category,
		Status:        payload.Status,
		ChildStreamID: payload.ChildStreamID,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal redacted tool_call event: %w", err)
	}
	return redacted, nil
}

func lookupExistingSecretAddressTx(
	ctx context.Context,
	tx *sql.Tx,
	sessionID, streamID, turnID, toolCallID string,
) (existingSecretAddress, error) {
	var payloadJSON string
	err := tx.QueryRowContext(ctx, lookupExistingToolCallSQL, streamID, sessionID, turnID, toolCallID).Scan(&payloadJSON)
	if err == nil {
		var tc domain.ToolCallEventPayload
		if unmarshalErr := json.Unmarshal([]byte(payloadJSON), &tc); unmarshalErr != nil {
			return existingSecretAddress{}, fmt.Errorf("unmarshal existing tool_call payload: %w", unmarshalErr)
		}
		if tc.ToolCallID == toolCallID {
			return existingSecretAddress{found: true, toolCall: &tc}, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return existingSecretAddress{}, mapSQLiteErr(err, "lookup existing secret tool call")
	}

	rows, err := tx.QueryContext(ctx, lookupExistingDialogsByStreamSQL, sessionID, streamID)
	if err != nil {
		return existingSecretAddress{}, mapSQLiteErr(err, "lookup existing secret dialogs")
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var schemaJSON string
		if err := rows.Scan(&schemaJSON); err != nil {
			return existingSecretAddress{}, fmt.Errorf("scan existing secret dialog schema: %w", err)
		}
		dTurnID, dToolCallID, ok := extractPermissionSchemaKey([]byte(schemaJSON))
		if ok && dTurnID == turnID && dToolCallID == toolCallID {
			return existingSecretAddress{found: true}, nil
		}
	}
	if err := rows.Err(); err != nil {
		return existingSecretAddress{}, fmt.Errorf("iterate existing secret dialogs: %w", err)
	}
	return existingSecretAddress{found: false}, nil
}

func (s *Store) applyExistingSecretMarkTx(
	ctx context.Context,
	tx *sql.Tx,
	q *db.Queries,
	sessionID, streamID string,
	ne domain.NewStreamEvent,
	createdAt time.Time,
) (*domain.StreamEvent, bool, error) {
	if strings.TrimSpace(ne.SecretToolCallID) == "" || strings.TrimSpace(ne.TurnID) == "" {
		return nil, false, nil
	}
	existing, err := lookupExistingSecretAddressTx(ctx, tx, sessionID, streamID, ne.TurnID, ne.SecretToolCallID)
	if err != nil {
		return nil, false, err
	}
	if !existing.found {
		return nil, false, domain.ErrNotFound
	}
	if existing.toolCall != nil {
		safePayload, err := marshalRedactedToolCallPayload(*existing.toolCall)
		if err != nil {
			return nil, true, err
		}
		committed, err := s.appendEventTx(ctx, q, sessionID, streamID, ne.TurnID, domain.StreamEventKindToolCall, safePayload, createdAt)
		if err != nil {
			return nil, true, err
		}
		if err := q.InsertSecretToolCall(ctx, db.InsertSecretToolCallParams{
			SessionID:            sessionID,
			StreamID:             streamID,
			TurnID:               ne.TurnID,
			ToolCallID:           ne.SecretToolCallID,
			InvalidateThroughSeq: max(committed.Seq-1, 0),
		}); err != nil {
			return nil, true, mapSQLiteErr(err, "insert secret tool call")
		}
		return &committed, true, nil
	}
	meta, err := q.GetNodeMeta(ctx)
	if err != nil {
		return nil, true, fmt.Errorf("get node meta for secret dialog mark: %w", err)
	}
	if err := q.InsertSecretToolCall(ctx, db.InsertSecretToolCallParams{
		SessionID:            sessionID,
		StreamID:             streamID,
		TurnID:               ne.TurnID,
		ToolCallID:           ne.SecretToolCallID,
		InvalidateThroughSeq: meta.LastSeq,
	}); err != nil {
		return nil, true, mapSQLiteErr(err, "insert secret tool call")
	}
	return nil, true, nil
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
