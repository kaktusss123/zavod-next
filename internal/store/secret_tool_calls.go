package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const secretSubagentTitle = "Subagent"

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

type secretProjectionState struct {
	keys                 secretToolCallSet
	secretChildStreams   map[string]struct{}
	invalidateThroughSeq int64
}

func (st secretProjectionState) requiresBaseline(afterSeq int64) bool {
	return afterSeq > 0 && afterSeq <= st.invalidateThroughSeq
}

func (st secretProjectionState) isDialogSecret(streamID string, payloadJSON, schemaJSON, answerJSON []byte) bool {
	return hasDirectDialogSecretMarker(payloadJSON, schemaJSON, answerJSON) ||
		isDialogKeyInSet(streamID, schemaJSON, st.keys)
}

func (st secretProjectionState) isToolCallSecret(streamID, turnID string, payload domain.ToolCallEventPayload) bool {
	return st.keys.contains(streamID, turnID, payload.ToolCallID) ||
		hasDirectToolCallSecretMarker(nil, payload)
}

func (st secretProjectionState) sanitizeStream(stream domain.Stream) domain.Stream {
	if stream.Role != domain.StreamRoleSubagent || len(st.secretChildStreams) == 0 {
		return stream
	}
	if _, ok := st.secretChildStreams[stream.ID]; ok {
		stream.Title = secretSubagentTitle
		stream.ActiveActivity = nil
	}
	return stream
}

func hasDirectToolCallSecretMarker(rawPayload json.RawMessage, payload domain.ToolCallEventPayload) bool {
	return domain.HasSecretMarkerJSON([]byte(payload.RawArguments)) ||
		domain.HasSecretMarkerJSON([]byte(payload.Output)) ||
		domain.HasSecretMarkerJSON(rawPayload)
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
	obj, present, err := domain.DecodeJSONObjectWithNumbers(trimmed)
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

func (s *Store) loadSecretProjectionTx(
	ctx context.Context,
	q *db.Queries,
	sessionID string,
	includeChildStreams bool,
) (secretProjectionState, error) {
	markRows, err := q.ListSecretMarksBySession(ctx, sessionID)
	if err != nil {
		return secretProjectionState{}, fmt.Errorf("list secret marks for session %q: %w", sessionID, err)
	}
	if len(markRows) == 0 {
		return secretProjectionState{}, nil
	}

	state := secretProjectionState{
		keys: make(secretToolCallSet, len(markRows)),
	}
	for _, r := range markRows {
		state.keys[secretToolCallKey{
			streamID:   r.StreamID,
			turnID:     r.TurnID,
			toolCallID: r.ToolCallID,
		}] = struct{}{}
		if r.InvalidateThroughSeq > state.invalidateThroughSeq {
			state.invalidateThroughSeq = r.InvalidateThroughSeq
		}
	}
	if includeChildStreams {
		if err := populateSecretChildStreamsTx(ctx, q, sessionID, &state, true); err != nil {
			return secretProjectionState{}, err
		}
	}
	return state, nil
}

func populateSecretChildStreamsTx(
	ctx context.Context,
	q *db.Queries,
	sessionID string,
	state *secretProjectionState,
	checkSubagentRows bool,
) error {
	if checkSubagentRows {
		hasSubagents, err := q.HasSubagentStreams(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("check subagent streams for session %q: %w", sessionID, err)
		}
		if hasSubagents == 0 {
			return nil
		}
	}
	durableChildren, err := q.ListSecretChildStreamsBySession(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("list durable secret child streams for session %q: %w", sessionID, err)
	}
	for _, childID := range durableChildren {
		if childID == "" {
			continue
		}
		if state.secretChildStreams == nil {
			state.secretChildStreams = make(map[string]struct{})
		}
		state.secretChildStreams[childID] = struct{}{}
	}
	for k := range state.keys {
		childIDs, err := q.ListChildStreamsByToolCallAddress(ctx, db.ListChildStreamsByToolCallAddressParams{
			StreamID:   k.streamID,
			SessionID:  sessionID,
			TurnID:     k.turnID,
			ToolCallID: k.toolCallID,
		})
		if err != nil {
			return fmt.Errorf("list child streams for secret tool call %q: %w", k.toolCallID, err)
		}
		for _, childID := range childIDs {
			if childID == "" {
				continue
			}
			if state.secretChildStreams == nil {
				state.secretChildStreams = make(map[string]struct{})
			}
			state.secretChildStreams[childID] = struct{}{}
		}
	}
	return nil
}

func (s *Store) sanitizeStreamTx(ctx context.Context, q *db.Queries, stream domain.Stream) (domain.Stream, error) {
	return s.sanitizeStreamWithCheckTx(ctx, q, stream, true)
}

func (s *Store) isDialogSecretTx(ctx context.Context, q *db.Queries, sessionID string, d domain.Dialog) (bool, error) {
	if hasDirectDialogSecretMarker(d.PayloadJSON, d.SchemaJSON, d.AnswerJSON) {
		return true, nil
	}
	turnID, toolCallID, hasPermKey := extractPermissionSchemaKey(d.SchemaJSON)
	if !hasPermKey {
		return false, nil
	}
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

func (s *Store) dialogFromRowTx(ctx context.Context, q *db.Queries, r db.Dialog) (domain.Dialog, error) {
	d, err := parseDialogRow(r)
	if err != nil {
		return domain.Dialog{}, err
	}
	return s.redactDialogIfSecretTx(ctx, q, d.SessionID, d)
}

func (s *Store) redactDialogIfSecretTx(ctx context.Context, q *db.Queries, sessionID string, d domain.Dialog) (domain.Dialog, error) {
	isSecret, err := s.isDialogSecretTx(ctx, q, sessionID, d)
	if err != nil {
		return domain.Dialog{}, err
	}
	if isSecret {
		return redactDialog(d), nil
	}
	return d, nil
}

func marshalRedactedToolCallPayload(payload domain.ToolCallEventPayload) (json.RawMessage, error) {
	kind := payload.Kind
	if kind == "" {
		kind = domain.StreamEventKindToolCall
	}
	var secretFile *domain.SecretFileRef
	if payload.SecretFile != nil {
		ref := *payload.SecretFile
		secretFile = &ref
	}
	redacted, err := json.Marshal(domain.ToolCallEventPayload{
		Kind:          kind,
		ToolCallID:    payload.ToolCallID,
		Name:          "tool",
		Category:      payload.Category,
		Status:        payload.Status,
		ChildStreamID: payload.ChildStreamID,
		SecretFile:    secretFile,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal redacted tool_call event: %w", err)
	}
	return redacted, nil
}
