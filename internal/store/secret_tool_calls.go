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

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const (
	secretSubagentTitle                 = "Subagent"
	uncertainSecretToolSummary          = "Данные инструмента скрыты: предыдущий запуск завершился аварийно, подтвердить отсутствие секретных меток невозможно"
	uncertainSecretDialogReason         = "crash_recovery_uncertain"
	uncertainSecretDialogPayload        = `{"isSecret":true,"redactionReason":"` + uncertainSecretDialogReason + `"}`
	uncertainSecretStreamTitle          = "Subagent (заголовок скрыт после аварийного завершения)"
	ambiguousAddressSecretToolSummary   = "Данные инструмента скрыты: протокол не подтверждает принадлежность секретного сигнала конкретному ходу"
	ambiguousAddressSecretDialogReason  = "address_attribution_uncertain"
	ambiguousAddressSecretDialogPayload = `{"isSecret":true,"redactionReason":"` + ambiguousAddressSecretDialogReason + `"}`
	ambiguousAddressSecretStreamTitle   = "Subagent (заголовок скрыт: не подтверждён ход секретного сигнала)"
)

type secretToolCallKey struct {
	streamID   string
	turnID     string
	toolCallID string
}

type secretToolCallSet map[secretToolCallKey]struct{}

type secretSeqWindow struct {
	afterSeq  int64
	beforeSeq int64
}

type secretRedaction uint8

const (
	secretRedactionNone secretRedaction = iota
	secretRedactionExplicit
	secretRedactionUncertain
	secretRedactionAddressUncertain
)

func (r secretRedaction) isRedacted() bool { return r != secretRedactionNone }

func (r secretRedaction) toolSummary() string {
	switch r {
	case secretRedactionUncertain:
		return uncertainSecretToolSummary
	case secretRedactionAddressUncertain:
		return ambiguousAddressSecretToolSummary
	default:
		return ""
	}
}

func (r secretRedaction) dialogPayload() string {
	switch r {
	case secretRedactionUncertain:
		return uncertainSecretDialogPayload
	case secretRedactionAddressUncertain:
		return ambiguousAddressSecretDialogPayload
	default:
		return `{"isSecret":true}`
	}
}

// Explicit durable marks always win over cautious redaction; narrow address
// ambiguity takes precedence over broad crash-window redaction.
func (r secretRedaction) merge(other secretRedaction) secretRedaction {
	if r == secretRedactionExplicit || other == secretRedactionExplicit {
		return secretRedactionExplicit
	}
	if r == secretRedactionAddressUncertain || other == secretRedactionAddressUncertain {
		return secretRedactionAddressUncertain
	}
	if r == secretRedactionUncertain || other == secretRedactionUncertain {
		return secretRedactionUncertain
	}
	return secretRedactionNone
}

type secretProjectionState struct {
	keys                 secretToolCallSet
	uncertainKeys        secretToolCallSet
	uncertainWindows     []secretSeqWindow
	uncertainDialogIDs   map[string]struct{}
	secretChildStreams   map[string]secretRedaction
	invalidateThroughSeq int64
	hasVolatile          bool
}

func (st secretProjectionState) requiresBaseline(afterSeq int64) bool {
	if afterSeq <= 0 {
		return false
	}
	return st.hasVolatile || afterSeq <= st.invalidateThroughSeq
}

func (st secretProjectionState) isSeqUncertain(seq int64) bool {
	for _, w := range st.uncertainWindows {
		if seq > w.afterSeq && seq < w.beforeSeq {
			return true
		}
	}
	return false
}

func (st secretProjectionState) hasDialogUncertain(requestID string) bool {
	if requestID == "" || len(st.uncertainDialogIDs) == 0 {
		return false
	}
	_, ok := st.uncertainDialogIDs[requestID]
	return ok
}

func storedUncertainDialogRedaction(payloadJSON []byte) secretRedaction {
	trimmed := bytes.TrimSpace(payloadJSON)
	switch {
	case bytes.Equal(trimmed, []byte(uncertainSecretDialogPayload)):
		return secretRedactionUncertain
	case bytes.Equal(trimmed, []byte(ambiguousAddressSecretDialogPayload)):
		return secretRedactionAddressUncertain
	default:
		return secretRedactionNone
	}
}

func (st secretProjectionState) dialogRedaction(
	seq int64,
	streamID, requestID string,
	payloadJSON, schemaJSON, answerJSON []byte,
) secretRedaction {
	storedUncertain := secretRedactionNone
	if !domain.HasSecretMarkerJSON(schemaJSON) && !domain.HasSecretMarkerJSON(answerJSON) {
		storedUncertain = storedUncertainDialogRedaction(payloadJSON)
	}
	if (storedUncertain == secretRedactionNone && hasDirectDialogSecretMarker(payloadJSON, schemaJSON, answerJSON)) ||
		isDialogKeyInSet(streamID, schemaJSON, st.keys) {
		return secretRedactionExplicit
	}
	if isDialogKeyInSet(streamID, schemaJSON, st.uncertainKeys) {
		return secretRedactionAddressUncertain
	}
	if storedUncertain != secretRedactionNone {
		return storedUncertain
	}
	if st.hasDialogUncertain(requestID) || (seq > 0 && st.isSeqUncertain(seq)) {
		return secretRedactionUncertain
	}
	return secretRedactionNone
}

func (st secretProjectionState) toolCallRedaction(
	seq int64,
	streamID, turnID string,
	payload domain.ToolCallEventPayload,
) secretRedaction {
	if st.keys.contains(streamID, turnID, payload.ToolCallID) ||
		hasDirectToolCallSecretMarker(nil, payload) {
		return secretRedactionExplicit
	}
	if st.uncertainKeys.contains(streamID, turnID, payload.ToolCallID) {
		return secretRedactionAddressUncertain
	}
	if st.isSeqUncertain(seq) {
		return secretRedactionUncertain
	}
	return secretRedactionNone
}

func hasDirectToolCallSecretMarker(rawPayload json.RawMessage, payload domain.ToolCallEventPayload) bool {
	return domain.HasSecretMarkerJSON([]byte(payload.RawArguments)) ||
		domain.HasSecretMarkerJSON([]byte(payload.Output)) ||
		domain.HasSecretMarkerJSON(rawPayload)
}

func (st secretProjectionState) sanitizeStream(stream domain.Stream) domain.Stream {
	if stream.Role != domain.StreamRoleSubagent || len(st.secretChildStreams) == 0 {
		return stream
	}
	switch st.secretChildStreams[stream.ID] {
	case secretRedactionExplicit:
		stream.Title = secretSubagentTitle
	case secretRedactionUncertain:
		stream.Title = uncertainSecretStreamTitle
	case secretRedactionAddressUncertain:
		stream.Title = ambiguousAddressSecretStreamTitle
	}
	return stream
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
	uncertainKeys, uncertainWindows, uncertainInvalidateSeq, err := s.loadUncertainSecretStateTx(ctx, q, sessionID)
	if err != nil {
		return secretProjectionState{}, err
	}

	var (
		set                  secretToolCallSet
		invalidateThroughSeq = uncertainInvalidateSeq
	)
	if len(markRows) > 0 {
		set = make(secretToolCallSet, len(markRows))
		for _, r := range markRows {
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
	merged, hasVolatile, err := s.resolveVolatileSecretToolCallsTx(ctx, q, sessionID, set)
	if err != nil {
		return secretProjectionState{}, err
	}
	uncertainKeys, hasVolatileUncertain := s.overlayVolatileUncertainKeys(sessionID, uncertainKeys)
	hasVolatile = hasVolatile || hasVolatileUncertain

	state := secretProjectionState{
		keys:                 merged,
		uncertainKeys:        uncertainKeys,
		uncertainWindows:     uncertainWindows,
		invalidateThroughSeq: invalidateThroughSeq,
		hasVolatile:          hasVolatile,
	}
	if len(state.uncertainWindows) > 0 {
		if err := populateUncertainDialogIDsTx(ctx, q, sessionID, &state); err != nil {
			return secretProjectionState{}, err
		}
	}
	if includeChildStreams && (len(state.keys) > 0 || len(state.uncertainKeys) > 0 || len(state.uncertainWindows) > 0) {
		if err := populateSecretChildStreamsTx(ctx, q, sessionID, &state, true); err != nil {
			return secretProjectionState{}, err
		}
	}
	return state, nil
}

func populateUncertainDialogIDsTx(
	ctx context.Context,
	q *db.Queries,
	sessionID string,
	state *secretProjectionState,
) error {
	for _, w := range state.uncertainWindows {
		rows, err := q.ListDialogEventsInSeqRange(ctx, db.ListDialogEventsInSeqRangeParams{
			SessionID: sessionID,
			AfterSeq:  w.afterSeq,
			BeforeSeq: w.beforeSeq,
		})
		if err != nil {
			return fmt.Errorf("list dialog events in uncertain window: %w", err)
		}
		for _, r := range rows {
			var payload domain.DialogEventPayload
			if json.Unmarshal([]byte(r.PayloadJson), &payload) != nil || payload.Dialog.RequestID == "" {
				continue
			}
			if state.uncertainDialogIDs == nil {
				state.uncertainDialogIDs = make(map[string]struct{})
			}
			state.uncertainDialogIDs[payload.Dialog.RequestID] = struct{}{}
		}
	}
	return nil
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
	markChild := func(streamID string, level secretRedaction) {
		if streamID == "" || !level.isRedacted() {
			return
		}
		if state.secretChildStreams == nil {
			state.secretChildStreams = make(map[string]secretRedaction)
		}
		state.secretChildStreams[streamID] = state.secretChildStreams[streamID].merge(level)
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
			markChild(childID, secretRedactionExplicit)
		}
	}
	for k := range state.uncertainKeys {
		childIDs, err := q.ListChildStreamsByToolCallAddress(ctx, db.ListChildStreamsByToolCallAddressParams{
			StreamID:   k.streamID,
			SessionID:  sessionID,
			TurnID:     k.turnID,
			ToolCallID: k.toolCallID,
		})
		if err != nil {
			return fmt.Errorf("list child streams for uncertain tool call %q: %w", k.toolCallID, err)
		}
		for _, childID := range childIDs {
			markChild(childID, secretRedactionAddressUncertain)
		}
	}
	root := rootStreamID(sessionID)
	for _, w := range state.uncertainWindows {
		childIDs, err := q.ListToolCallChildStreamsInSeqRange(ctx, db.ListToolCallChildStreamsInSeqRangeParams{
			SessionID: sessionID,
			AfterSeq:  w.afterSeq,
			BeforeSeq: w.beforeSeq,
		})
		if err != nil {
			return fmt.Errorf("list tool call child streams in uncertain window: %w", err)
		}
		for _, childID := range childIDs {
			markChild(childID, secretRedactionUncertain)
		}
		streamIDs, err := q.ListSubagentLifecycleStreamsInSeqRange(ctx, db.ListSubagentLifecycleStreamsInSeqRangeParams{
			SessionID:    sessionID,
			AfterSeq:     w.afterSeq,
			BeforeSeq:    w.beforeSeq,
			RootStreamID: root,
		})
		if err != nil {
			return fmt.Errorf("list subagent lifecycle streams in uncertain window: %w", err)
		}
		for _, streamID := range streamIDs {
			markChild(streamID, secretRedactionUncertain)
		}
	}
	return nil
}

func (s *Store) sanitizeStreamTx(ctx context.Context, q *db.Queries, stream domain.Stream) (domain.Stream, error) {
	return s.sanitizeStreamWithCheckTx(ctx, q, stream, true)
}

func (s *Store) isDialogSecretTx(ctx context.Context, q *db.Queries, sessionID string, d domain.Dialog) (secretRedaction, error) {
	storedUncertain := secretRedactionNone
	if !domain.HasSecretMarkerJSON(d.SchemaJSON) && !domain.HasSecretMarkerJSON(d.AnswerJSON) {
		storedUncertain = storedUncertainDialogRedaction(d.PayloadJSON)
	}
	if storedUncertain == secretRedactionNone && hasDirectDialogSecretMarker(d.PayloadJSON, d.SchemaJSON, d.AnswerJSON) {
		return secretRedactionExplicit, nil
	}
	turnID, toolCallID, hasPermKey := extractPermissionSchemaKey(d.SchemaJSON)
	streamID := resolveStreamID(sessionID, d.StreamID)
	if hasPermKey {
		if needsProof, tracked := s.volatileSecretProof(sessionID, streamID, turnID, toolCallID); tracked {
			if !needsProof {
				return secretRedactionExplicit, nil
			}
			proof, err := lookupExistingSecretAddressTx(ctx, q, sessionID, streamID, turnID, toolCallID)
			if err != nil {
				return secretRedactionNone, err
			}
			if proof.found {
				return secretRedactionExplicit, nil
			}
		}
		marked, err := q.HasSecretToolCall(ctx, db.HasSecretToolCallParams{
			SessionID:  sessionID,
			StreamID:   streamID,
			TurnID:     turnID,
			ToolCallID: toolCallID,
		})
		if err != nil {
			return secretRedactionNone, fmt.Errorf("check secret tool call for dialog %q: %w", d.RequestID, err)
		}
		if marked != 0 {
			return secretRedactionExplicit, nil
		}
		if s.isVolatileUncertain(sessionID, streamID, turnID, toolCallID) {
			return secretRedactionAddressUncertain, nil
		}
	}
	uncertainKeys, uncertainWindows, _, err := s.loadUncertainSecretStateTx(ctx, q, sessionID)
	if err != nil {
		return secretRedactionNone, fmt.Errorf("list uncertain state for dialog %q: %w", d.RequestID, err)
	}
	if hasPermKey && uncertainKeys.contains(streamID, turnID, toolCallID) {
		return secretRedactionAddressUncertain, nil
	}
	if storedUncertain != secretRedactionNone {
		return storedUncertain, nil
	}
	if d.RequestID == "" {
		return secretRedactionNone, nil
	}
	for _, w := range uncertainWindows {
		rows, err := q.ListDialogEventsInSeqRange(ctx, db.ListDialogEventsInSeqRangeParams{
			SessionID: sessionID,
			AfterSeq:  w.afterSeq,
			BeforeSeq: w.beforeSeq,
		})
		if err != nil {
			return secretRedactionNone, fmt.Errorf("check dialog %q in uncertain window: %w", d.RequestID, err)
		}
		for _, r := range rows {
			var payload domain.DialogEventPayload
			if json.Unmarshal([]byte(r.PayloadJson), &payload) == nil && payload.Dialog.RequestID == d.RequestID {
				return secretRedactionUncertain, nil
			}
		}
	}
	return secretRedactionNone, nil
}

func (s *Store) dialogFromRowTx(ctx context.Context, q *db.Queries, r db.Dialog) (domain.Dialog, error) {
	d, err := parseDialogRow(r)
	if err != nil {
		return domain.Dialog{}, err
	}
	return s.redactDialogIfSecretTx(ctx, q, d.SessionID, d)
}

func (s *Store) redactDialogIfSecretTx(ctx context.Context, q *db.Queries, sessionID string, d domain.Dialog) (domain.Dialog, error) {
	redaction, err := s.isDialogSecretTx(ctx, q, sessionID, d)
	if err != nil {
		return domain.Dialog{}, err
	}
	if redaction.isRedacted() {
		return redactDialogWithReason(d, redaction), nil
	}
	return d, nil
}

type existingSecretAddress struct {
	found    bool
	toolCall *domain.ToolCallEventPayload
	dialog   *domain.Dialog
}

func marshalRedactedToolCallPayload(payload domain.ToolCallEventPayload, redaction secretRedaction) (json.RawMessage, error) {
	kind := payload.Kind
	if kind == "" {
		kind = domain.StreamEventKindToolCall
	}
	summary := redaction.toolSummary()
	var secretFile *domain.SecretFileRef
	if redaction == secretRedactionExplicit && payload.SecretFile != nil {
		ref := *payload.SecretFile
		secretFile = &ref
	}
	redacted, err := json.Marshal(domain.ToolCallEventPayload{
		Kind:          kind,
		ToolCallID:    payload.ToolCallID,
		Name:          "tool",
		Category:      payload.Category,
		Status:        payload.Status,
		Summary:       summary,
		ChildStreamID: payload.ChildStreamID,
		SecretFile:    secretFile,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal redacted tool_call event: %w", err)
	}
	return redacted, nil
}

func lookupExistingSecretAddressTx(
	ctx context.Context,
	q *db.Queries,
	sessionID, streamID, turnID, toolCallID string,
) (existingSecretAddress, error) {
	payloadJSON, err := q.GetLatestToolCallPayloadByAddress(ctx, db.GetLatestToolCallPayloadByAddressParams{
		StreamID:   streamID,
		SessionID:  sessionID,
		TurnID:     turnID,
		ToolCallID: toolCallID,
	})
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

	dialogRows, err := q.ListDialogsBySessionAndStream(ctx, db.ListDialogsBySessionAndStreamParams{
		SessionID: sessionID,
		StreamID:  streamID,
	})
	if err != nil {
		return existingSecretAddress{}, mapSQLiteErr(err, "lookup existing secret dialogs")
	}
	for _, r := range dialogRows {
		dTurnID, dToolCallID, ok := extractPermissionSchemaKey([]byte(r.SchemaJson))
		if ok && dTurnID == turnID && dToolCallID == toolCallID {
			dlg, parseErr := parseDialogRow(r)
			if parseErr != nil {
				return existingSecretAddress{}, parseErr
			}
			return existingSecretAddress{found: true, dialog: &dlg}, nil
		}
	}
	return existingSecretAddress{found: false}, nil
}

func (s *Store) applyExistingSecretMarkTx(
	ctx context.Context,
	q *db.Queries,
	sessionID, streamID string,
	ne domain.NewStreamEvent,
	createdAt time.Time,
) (*domain.StreamEvent, error) {
	if strings.TrimSpace(ne.SecretToolCallID) == "" || strings.TrimSpace(ne.TurnID) == "" {
		return nil, nil
	}
	existing, err := lookupExistingSecretAddressTx(ctx, q, sessionID, streamID, ne.TurnID, ne.SecretToolCallID)
	if err != nil {
		return nil, err
	}
	if !existing.found {
		return nil, domain.ErrNotFound
	}
	if existing.toolCall != nil {
		safePayload, err := marshalRedactedToolCallPayload(*existing.toolCall, secretRedactionExplicit)
		if err != nil {
			return nil, err
		}
		committed, err := s.appendEventWithSecretMetaTx(
			ctx, q, sessionID, streamID, ne.TurnID,
			domain.StreamEventKindToolCall, safePayload, createdAt,
			ne.SecretToolCallID, -1,
		)
		if err != nil {
			return nil, err
		}
		return &committed, nil
	}
	if existing.dialog != nil {
		redacted := redactDialog(*existing.dialog)
		committed, err := s.appendEventWithSecretMetaTx(
			ctx, q, sessionID, streamID, ne.TurnID,
			domain.StreamEventKindDialog,
			domain.DialogEventPayload{Kind: domain.StreamEventKindDialog, Dialog: redacted},
			createdAt, ne.SecretToolCallID, -1,
		)
		if err != nil {
			return nil, err
		}
		return &committed, nil
	}
	return nil, domain.ErrNotFound
}
