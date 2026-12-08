package store

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const (
	secretSubagentTitle          = "Subagent"
	uncertainSecretToolSummary   = "Данные инструмента скрыты: предыдущий запуск завершился аварийно, подтвердить отсутствие секретных меток невозможно"
	uncertainSecretDialogReason  = "crash_recovery_uncertain"
	uncertainSecretDialogPayload = `{"isSecret":true,"redactionReason":"` + uncertainSecretDialogReason + `"}`
	uncertainSecretStreamTitle   = "Subagent (заголовок скрыт после аварийного завершения)"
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
)

func (r secretRedaction) isRedacted() bool  { return r != secretRedactionNone }
func (r secretRedaction) isUncertain() bool { return r == secretRedactionUncertain }

// Explicit durable marks always win over cautious crash-window redaction for
// the same identity.
func (r secretRedaction) merge(other secretRedaction) secretRedaction {
	if r == secretRedactionExplicit || other == secretRedactionExplicit {
		return secretRedactionExplicit
	}
	if r == secretRedactionUncertain || other == secretRedactionUncertain {
		return secretRedactionUncertain
	}
	return secretRedactionNone
}

type secretProjectionState struct {
	keys                 secretToolCallSet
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

func (st secretProjectionState) dialogRedaction(
	seq int64,
	streamID, requestID string,
	payloadJSON, schemaJSON, answerJSON []byte,
) secretRedaction {
	if hasDirectDialogSecretMarker(payloadJSON, schemaJSON, answerJSON) ||
		isDialogKeyInSet(streamID, schemaJSON, st.keys) {
		return secretRedactionExplicit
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
		domain.HasSecretMarkerJSON([]byte(payload.RawArguments)) ||
		domain.HasSecretMarkerJSON([]byte(payload.Output)) {
		return secretRedactionExplicit
	}
	if st.isSeqUncertain(seq) {
		return secretRedactionUncertain
	}
	return secretRedactionNone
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

func extractSecretToolCallKeys(sessionID string, events []domain.NewStreamEvent) []secretToolCallKey {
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
	return keys
}

func (s *Store) recordVolatileSecretToolCalls(sessionID string, events []domain.NewStreamEvent) {
	keys := extractSecretToolCallKeys(sessionID, events)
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
	s.clearVolatileSecretKeys(sessionID, extractSecretToolCallKeys(sessionID, events))
}

func (s *Store) clearVolatileSecretKeys(sessionID string, keys []secretToolCallKey) {
	if len(keys) == 0 {
		return
	}
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	set := s.volatileSecrets[sessionID]
	if len(set) == 0 {
		return
	}
	for _, k := range keys {
		delete(set, k)
	}
	if len(set) == 0 {
		delete(s.volatileSecrets, sessionID)
	}
}

func (s *Store) snapshotVolatileSecretKeys(sessionID string) []secretToolCallKey {
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	set := s.volatileSecrets[sessionID]
	if len(set) == 0 {
		return nil
	}
	keys := make([]secretToolCallKey, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b secretToolCallKey) int {
		if c := cmp.Compare(a.streamID, b.streamID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.turnID, b.turnID); c != 0 {
			return c
		}
		return cmp.Compare(a.toolCallID, b.toolCallID)
	})
	return keys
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
	windowRows, err := q.ListSecretUncertainWindowsBySession(ctx, sessionID)
	if err != nil {
		return secretProjectionState{}, fmt.Errorf("list secret uncertain windows for session %q: %w", sessionID, err)
	}

	var (
		set                  secretToolCallSet
		invalidateThroughSeq int64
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
	merged, hasVolatile := s.mergeVolatileSecretToolCalls(sessionID, set)

	state := secretProjectionState{
		keys:                 merged,
		invalidateThroughSeq: invalidateThroughSeq,
		hasVolatile:          hasVolatile,
	}
	if len(windowRows) > 0 {
		state.uncertainWindows = make([]secretSeqWindow, 0, len(windowRows))
		for _, r := range windowRows {
			state.uncertainWindows = append(state.uncertainWindows, secretSeqWindow{
				afterSeq:  r.SecretUncertainAfterSeq,
				beforeSeq: r.Seq,
			})
			if thresh := max(r.Seq-1, 0); thresh > state.invalidateThroughSeq {
				state.invalidateThroughSeq = thresh
			}
		}
		if err := populateUncertainDialogIDsTx(ctx, q, sessionID, &state); err != nil {
			return secretProjectionState{}, err
		}
	}
	if includeChildStreams && (len(state.keys) > 0 || len(state.uncertainWindows) > 0) {
		if err := populateSecretChildStreamsTx(ctx, q, sessionID, &state); err != nil {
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
) error {
	hasSubagents, err := q.HasSubagentStreams(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("check subagent streams for session %q: %w", sessionID, err)
	}
	if hasSubagents == 0 {
		return nil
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
	if stream.Role != domain.StreamRoleSubagent || stream.ID == rootStreamID(stream.SessionID) {
		return stream, nil
	}
	secrets, err := s.loadSecretProjectionTx(ctx, q, stream.SessionID, true)
	if err != nil {
		return domain.Stream{}, err
	}
	return secrets.sanitizeStream(stream), nil
}

func (s *Store) isDialogSecretTx(ctx context.Context, q *db.Queries, sessionID string, d domain.Dialog) (secretRedaction, error) {
	if hasDirectDialogSecretMarker(d.PayloadJSON, d.SchemaJSON, d.AnswerJSON) {
		return secretRedactionExplicit, nil
	}
	if turnID, toolCallID, ok := extractPermissionSchemaKey(d.SchemaJSON); ok {
		streamID := resolveStreamID(sessionID, d.StreamID)
		if s.hasVolatileSecretToolCall(sessionID, streamID, turnID, toolCallID) {
			return secretRedactionExplicit, nil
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
	}
	if d.RequestID == "" {
		return secretRedactionNone, nil
	}
	windowRows, err := q.ListSecretUncertainWindowsBySession(ctx, sessionID)
	if err != nil {
		return secretRedactionNone, fmt.Errorf("list uncertain windows for dialog %q: %w", d.RequestID, err)
	}
	for _, w := range windowRows {
		rows, err := q.ListDialogEventsInSeqRange(ctx, db.ListDialogEventsInSeqRangeParams{
			SessionID: sessionID,
			AfterSeq:  w.SecretUncertainAfterSeq,
			BeforeSeq: w.Seq,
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
	summary := ""
	if redaction.isUncertain() {
		summary = uncertainSecretToolSummary
	}
	redacted, err := json.Marshal(domain.ToolCallEventPayload{
		Kind:          kind,
		ToolCallID:    payload.ToolCallID,
		Name:          "tool",
		Category:      payload.Category,
		Status:        payload.Status,
		Summary:       summary,
		ChildStreamID: payload.ChildStreamID,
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
) (*domain.StreamEvent, bool, error) {
	if strings.TrimSpace(ne.SecretToolCallID) == "" || strings.TrimSpace(ne.TurnID) == "" {
		return nil, false, nil
	}
	existing, err := lookupExistingSecretAddressTx(ctx, q, sessionID, streamID, ne.TurnID, ne.SecretToolCallID)
	if err != nil {
		return nil, false, err
	}
	if !existing.found {
		return nil, false, domain.ErrNotFound
	}
	if existing.toolCall != nil {
		safePayload, err := marshalRedactedToolCallPayload(*existing.toolCall, secretRedactionExplicit)
		if err != nil {
			return nil, true, err
		}
		committed, err := s.appendEventWithSecretMetaTx(
			ctx, q, sessionID, streamID, ne.TurnID,
			domain.StreamEventKindToolCall, safePayload, createdAt,
			ne.SecretToolCallID, -1,
		)
		if err != nil {
			return nil, true, err
		}
		return &committed, true, nil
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
			return nil, true, err
		}
		return &committed, true, nil
	}
	return nil, false, domain.ErrNotFound
}

func (s *Store) flushVolatileSecretsTx(
	ctx context.Context,
	q *db.Queries,
	sessionID string,
	now time.Time,
) ([]secretToolCallKey, int64, error) {
	keys := s.snapshotVolatileSecretKeys(sessionID)
	if len(keys) == 0 {
		return nil, 0, nil
	}
	flushed := make([]secretToolCallKey, 0, len(keys))
	var maxSeq int64
	for _, k := range keys {
		ev, _, err := s.applyExistingSecretMarkTx(ctx, q, sessionID, k.streamID, domain.NewStreamEvent{
			StreamID:               k.streamID,
			TurnID:                 k.turnID,
			Kind:                   domain.StreamEventKindToolCall,
			SecretToolCallID:       k.toolCallID,
			SecretMarkExistingOnly: true,
		}, now)
		if errors.Is(err, domain.ErrNotFound) {
			flushed = append(flushed, k)
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		if ev != nil && ev.Seq > maxSeq {
			maxSeq = ev.Seq
		}
		flushed = append(flushed, k)
	}
	return flushed, maxSeq, nil
}
