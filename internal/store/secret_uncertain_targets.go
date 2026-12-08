package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const secretUncertainTargetsField = `"secretUncertainTargets"`

type secretUncertainSessionEventPayload struct {
	domain.SessionEventPayload
	SecretUncertainTargets []domain.SecretToolCallAddress `json:"secretUncertainTargets,omitempty"`
}

func parseSecretUncertainTargets(payloadJSON string) ([]domain.SecretToolCallAddress, bool) {
	if !strings.Contains(payloadJSON, secretUncertainTargetsField) {
		return nil, false
	}
	var payload secretUncertainSessionEventPayload
	if json.Unmarshal([]byte(payloadJSON), &payload) != nil || len(payload.SecretUncertainTargets) == 0 {
		return nil, false
	}
	return payload.SecretUncertainTargets, true
}

func stripInternalSessionSecretMeta(raw json.RawMessage) json.RawMessage {
	if !bytes.Contains(raw, []byte(secretUncertainTargetsField)) {
		return raw
	}
	var payload domain.SessionEventPayload
	if json.Unmarshal(raw, &payload) != nil {
		return raw
	}
	cleaned, err := json.Marshal(payload)
	if err != nil {
		return raw
	}
	return cleaned
}

func normalizeUncertainTargets(sessionID string, targets []domain.SecretToolCallAddress) []secretToolCallKey {
	if len(targets) == 0 {
		return nil
	}
	seen := make(secretToolCallSet, len(targets))
	out := make([]secretToolCallKey, 0, len(targets))
	for _, t := range targets {
		if strings.TrimSpace(t.TurnID) == "" || strings.TrimSpace(t.ToolCallID) == "" {
			continue
		}
		key := secretToolCallKey{
			streamID:   resolveStreamID(sessionID, t.StreamID),
			turnID:     t.TurnID,
			toolCallID: t.ToolCallID,
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	return out
}

func (s *Store) loadUncertainSecretStateTx(
	ctx context.Context,
	q *db.Queries,
	sessionID string,
) (uncertainKeys secretToolCallSet, windows []secretSeqWindow, invalidateThroughSeq int64, err error) {
	windowRows, err := q.ListSecretUncertainWindowsBySession(ctx, sessionID)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("list secret uncertain windows for session %q: %w", sessionID, err)
	}
	for _, r := range windowRows {
		if thresh := max(r.Seq-1, 0); thresh > invalidateThroughSeq {
			invalidateThroughSeq = thresh
		}
		if targets, isNarrow := parseSecretUncertainTargets(r.PayloadJson); isNarrow {
			if uncertainKeys == nil {
				uncertainKeys = make(secretToolCallSet, len(targets))
			}
			for _, t := range targets {
				if strings.TrimSpace(t.TurnID) == "" || strings.TrimSpace(t.ToolCallID) == "" {
					continue
				}
				uncertainKeys[secretToolCallKey{
					streamID:   resolveStreamID(sessionID, t.StreamID),
					turnID:     t.TurnID,
					toolCallID: t.ToolCallID,
				}] = struct{}{}
			}
			continue
		}
		windows = append(windows, secretSeqWindow{
			afterSeq:  r.SecretUncertainAfterSeq,
			beforeSeq: r.Seq,
		})
	}
	return uncertainKeys, windows, invalidateThroughSeq, nil
}

func (s *Store) applyUncertainSecretMarkTx(
	ctx context.Context,
	tx *sql.Tx,
	q *db.Queries,
	sessionID string,
	ne domain.NewStreamEvent,
	createdAt time.Time,
) (*domain.StreamEvent, error) {
	candidates := normalizeUncertainTargets(sessionID, ne.SecretUncertainTargets)
	if len(candidates) == 0 {
		return nil, nil
	}

	existingUncertain, _, _, err := s.loadUncertainSecretStateTx(ctx, q, sessionID)
	if err != nil {
		return nil, err
	}

	var fresh []domain.SecretToolCallAddress
	for _, k := range candidates {
		if existingUncertain.contains(k.streamID, k.turnID, k.toolCallID) {
			continue
		}
		marked, err := q.HasSecretToolCall(ctx, db.HasSecretToolCallParams{
			SessionID:  sessionID,
			StreamID:   k.streamID,
			TurnID:     k.turnID,
			ToolCallID: k.toolCallID,
		})
		if err != nil {
			return nil, fmt.Errorf("check exact secret mark for uncertain target %q: %w", k.toolCallID, err)
		}
		if marked != 0 {
			continue
		}
		fresh = append(fresh, domain.SecretToolCallAddress{
			StreamID:   k.streamID,
			TurnID:     k.turnID,
			ToolCallID: k.toolCallID,
		})
	}
	if len(fresh) == 0 {
		return nil, nil
	}

	sess, err := getSessionTx(ctx, q, sessionID)
	if err != nil {
		return nil, err
	}

	// Compute the earliest seq across candidate turns so older binaries reading
	// only secret_uncertain_after_seq fail closed over the candidate range.
	var minSeq int64
	for _, t := range fresh {
		var turnMin int64
		if err := tx.QueryRowContext(
			ctx,
			`SELECT COALESCE(MIN(seq), 0) FROM stream_events WHERE session_id = ? AND stream_id = ? AND turn_id = ?`,
			sessionID, t.StreamID, t.TurnID,
		).Scan(&turnMin); err != nil {
			return nil, mapSQLiteErr(err, "lookup earliest seq for uncertain target")
		}
		if turnMin > 0 && (minSeq == 0 || turnMin < minSeq) {
			minSeq = turnMin
		}
	}
	afterSeq := int64(0)
	if minSeq > 0 {
		afterSeq = minSeq - 1
	}

	payload := secretUncertainSessionEventPayload{
		SessionEventPayload: domain.SessionEventPayload{
			Kind:    domain.StreamEventKindSession,
			Action:  domain.SessionMutationUpdated,
			Session: &sess,
		},
		SecretUncertainTargets: fresh,
	}
	committed, err := s.appendEventWithSecretMetaTx(
		ctx, q, sessionID, rootStreamID(sessionID), "",
		domain.StreamEventKindSession, payload, createdAt, "", afterSeq,
	)
	if err != nil {
		return nil, err
	}
	committed.PayloadJSON = stripInternalSessionSecretMeta(committed.PayloadJSON)
	committed.SecretMarkRecorded = true
	return &committed, nil
}

// LoadRootToolCallHistory returns prior root-stream toolCallID -> turnIDs and
// previously secret/uncertain toolCallIDs for a session being resumed on its
// existing native session ID.
func (s *Store) LoadRootToolCallHistory(
	ctx context.Context,
	sessionID string,
) (turnsByTool map[string][]string, secretToolIDs []string, err error) {
	tx, err := s.readers.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, fmt.Errorf("begin read tx for root tool call history: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	root := rootStreamID(sessionID)
	addTurn := func(toolCallID, turnID string) {
		if strings.TrimSpace(toolCallID) == "" || strings.TrimSpace(turnID) == "" {
			return
		}
		if turnsByTool == nil {
			turnsByTool = make(map[string][]string)
		}
		if !slices.Contains(turnsByTool[toolCallID], turnID) {
			turnsByTool[toolCallID] = append(turnsByTool[toolCallID], turnID)
		}
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT turn_id, CAST(json_extract(payload_json, '$.toolCallId') AS TEXT) AS tool_call_id
		FROM stream_events
		WHERE session_id = ?
		  AND stream_id = ?
		  AND turn_id <> ''
		  AND kind = 'tool_call'
		  AND CASE WHEN json_valid(payload_json)
		      THEN COALESCE(json_extract(payload_json, '$.toolCallId'), '') <> ''
		      ELSE 0 END
		GROUP BY turn_id, CAST(json_extract(payload_json, '$.toolCallId') AS TEXT)
		ORDER BY MIN(seq) ASC
	`, sessionID, root)
	if err != nil {
		return nil, nil, mapSQLiteErr(err, "list root tool call turns")
	}
	for rows.Next() {
		var turnID, toolCallID string
		if scanErr := rows.Scan(&turnID, &toolCallID); scanErr != nil {
			_ = rows.Close()
			return nil, nil, fmt.Errorf("scan root tool call turn: %w", scanErr)
		}
		addTurn(toolCallID, turnID)
	}
	if closeErr := rows.Close(); closeErr != nil {
		return nil, nil, fmt.Errorf("close root tool call turns: %w", closeErr)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate root tool call turns: %w", err)
	}

	q := db.New(tx)
	dialogRows, err := q.ListDialogsBySessionAndStream(ctx, db.ListDialogsBySessionAndStreamParams{
		SessionID: sessionID,
		StreamID:  root,
	})
	if err != nil {
		return nil, nil, mapSQLiteErr(err, "list root dialogs for tool call history")
	}
	for _, r := range dialogRows {
		if dTurnID, dToolCallID, ok := extractPermissionSchemaKey([]byte(r.SchemaJson)); ok {
			addTurn(dToolCallID, dTurnID)
		}
	}

	secrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, false)
	if err != nil {
		return nil, nil, err
	}
	secretSet := make(map[string]struct{})
	for k := range secrets.keys {
		if k.streamID == root && k.toolCallID != "" {
			addTurn(k.toolCallID, k.turnID)
			secretSet[k.toolCallID] = struct{}{}
		}
	}
	for k := range secrets.uncertainKeys {
		if k.streamID == root && k.toolCallID != "" {
			addTurn(k.toolCallID, k.turnID)
			secretSet[k.toolCallID] = struct{}{}
		}
	}
	if len(secretSet) > 0 {
		secretToolIDs = make([]string, 0, len(secretSet))
		for id := range secretSet {
			secretToolIDs = append(secretToolIDs, id)
		}
		slices.Sort(secretToolIDs)
	}
	return turnsByTool, secretToolIDs, nil
}

func (s *Store) recordVolatileUncertainTargets(sessionID string, events []domain.NewStreamEvent) {
	var keys []secretToolCallKey
	for _, ne := range events {
		keys = append(keys, normalizeUncertainTargets(sessionID, ne.SecretUncertainTargets)...)
	}
	if len(keys) == 0 {
		return
	}
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	if s.volatileUncertainSecrets == nil {
		s.volatileUncertainSecrets = make(map[string]secretToolCallSet)
	}
	set := s.volatileUncertainSecrets[sessionID]
	if set == nil {
		set = make(secretToolCallSet, len(keys))
		s.volatileUncertainSecrets[sessionID] = set
	}
	for _, k := range keys {
		set[k] = struct{}{}
	}
}

func (s *Store) clearVolatileUncertainTargets(sessionID string, events []domain.NewStreamEvent) {
	var keys []secretToolCallKey
	for _, ne := range events {
		keys = append(keys, normalizeUncertainTargets(sessionID, ne.SecretUncertainTargets)...)
	}
	if len(keys) == 0 {
		return
	}
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	set := s.volatileUncertainSecrets[sessionID]
	if len(set) == 0 {
		return
	}
	for _, k := range keys {
		delete(set, k)
	}
	if len(set) == 0 {
		delete(s.volatileUncertainSecrets, sessionID)
	}
}

func (s *Store) overlayVolatileUncertainKeys(sessionID string, dst secretToolCallSet) (secretToolCallSet, bool) {
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	set := s.volatileUncertainSecrets[sessionID]
	if len(set) == 0 {
		return dst, false
	}
	if dst == nil {
		dst = make(secretToolCallSet, len(set))
	}
	for k := range set {
		dst[k] = struct{}{}
	}
	return dst, true
}

func (s *Store) isVolatileUncertain(sessionID, streamID, turnID, toolCallID string) bool {
	if streamID == "" || turnID == "" || toolCallID == "" {
		return false
	}
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	return s.volatileUncertainSecrets[sessionID].contains(streamID, turnID, toolCallID)
}
