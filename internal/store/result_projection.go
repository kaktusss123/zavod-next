package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const (
	// maxResultPreviewRunes bounds stored and serialized turn outcome previews
	// (enough for 2 lines on session cards and up to 6 lines in hover summaries).
	maxResultPreviewRunes = 320
	// maxResultDraftRunes adds slack for trailing whitespace before final trim.
	maxResultDraftRunes = maxResultPreviewRunes + 64
	// defaultResultRebuildPageSize bounds memory per query when backfilling
	// historical root stream events after schema upgrade.
	defaultResultRebuildPageSize = 128
)

// resultProjection aliases the sqlc row shape directly so live updates and
// rebuilds share the exact persisted schema without duplicating field mappers.
type resultProjection db.SessionResultProjection

func isResultProjectionEventKind(kind domain.StreamEventKind) bool {
	return kind == domain.StreamEventKindMessage ||
		kind == domain.StreamEventKindThinking ||
		kind == domain.StreamEventKindToolCall ||
		kind == domain.StreamEventKindTurn
}

func (s *Store) applyResultProjectionTx(ctx context.Context, q *db.Queries, ev domain.StreamEvent) error {
	if ev.StreamID != rootStreamID(ev.SessionID) || !isResultProjectionEventKind(ev.Kind) {
		return nil
	}

	row, err := q.GetSessionResultProjection(ctx, ev.SessionID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("get session result projection: %w", err)
	}
	state := resultProjection(row)

	changed, err := applyResultEventTx(ctx, q, &state, ev)
	if err != nil || !changed {
		return err
	}
	state.LastProcessedSeq = ev.Seq
	if err := upsertSessionResultProjectionTx(ctx, q, ev.SessionID, state); err != nil {
		return err
	}
	// Auto-wake a snoozed session when a live root turn ends in failure.
	if ev.Kind == domain.StreamEventKindTurn &&
		state.ResultStatus == string(domain.SessionResultStatusFailed) &&
		state.ResultTurnID == ev.TurnID {
		if _, err := clearActiveSessionSnoozeTx(ctx, q, ev.SessionID, formatTime(ev.CreatedAt)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) backfillSessionResults(ctx context.Context) error {
	return s.withWriterTx(ctx, func(q *db.Queries) error {
		sessionIDs, err := q.ListSessionsNeedingResultProjectionSync(ctx)
		if err != nil {
			return fmt.Errorf("list sessions needing result projection sync: %w", err)
		}
		for _, sessionID := range sessionIDs {
			row, err := q.GetSessionResultProjection(ctx, sessionID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("get session result projection for session %q: %w", sessionID, err)
			}
			state := resultProjection(row)
			state, err = advanceSessionResultProjectionTx(ctx, q, sessionID, state, defaultResultRebuildPageSize)
			if err != nil {
				return fmt.Errorf("sync result projection for session %q: %w", sessionID, err)
			}
			if err := upsertSessionResultProjectionTx(ctx, q, sessionID, state); err != nil {
				return err
			}
		}
		return nil
	})
}

func rebuildSessionResultProjectionTx(
	ctx context.Context,
	q *db.Queries,
	sessionID string,
	pageSize int,
) (resultProjection, error) {
	return advanceSessionResultProjectionTx(ctx, q, sessionID, resultProjection{}, pageSize)
}

func advanceSessionResultProjectionTx(
	ctx context.Context,
	q *db.Queries,
	sessionID string,
	state resultProjection,
	pageSize int,
) (resultProjection, error) {
	if pageSize <= 0 {
		pageSize = defaultResultRebuildPageSize
	}
	rootID := rootStreamID(sessionID)
	afterSeq := state.LastProcessedSeq

	for {
		rows, err := q.ListRootResultEventsPage(ctx, db.ListRootResultEventsPageParams{
			SessionID: sessionID,
			StreamID:  rootID,
			Seq:       afterSeq,
			Limit:     int64(pageSize),
		})
		if err != nil {
			return resultProjection{}, fmt.Errorf("list root result events after seq %d: %w", afterSeq, err)
		}
		for _, row := range rows {
			afterSeq = row.Seq
			ev := domain.StreamEvent{
				Seq:         row.Seq,
				SessionID:   sessionID,
				StreamID:    rootID,
				TurnID:      row.TurnID,
				Kind:        domain.StreamEventKind(row.Kind),
				PayloadJSON: json.RawMessage(row.PayloadJson),
			}
			if _, err := applyResultEventTx(ctx, q, &state, ev); err != nil {
				return resultProjection{}, err
			}
			state.LastProcessedSeq = row.Seq
		}
		if len(rows) < pageSize {
			break
		}
	}
	return state, nil
}

// applyResultEventTx is the single event-application path shared by live writes
// and historical rebuilds. Because HasEarlierRootTurnEvent strictly filters by
// seq < ActiveTurnFirstSeq (< ev.Seq), its answer depends only on events before
// the active turn and is identical during live ingestion and full rebuild.
func applyResultEventTx(
	ctx context.Context,
	q *db.Queries,
	state *resultProjection,
	ev domain.StreamEvent,
) (bool, error) {
	return state.apply(ev, func(turnID string) (bool, error) {
		if state.ActiveTurnFirstSeq <= 0 {
			return false, nil
		}
		earlier, err := q.HasEarlierRootTurnEvent(ctx, db.HasEarlierRootTurnEventParams{
			StreamID: ev.StreamID,
			TurnID:   turnID,
			Seq:      state.ActiveTurnFirstSeq,
		})
		if err != nil {
			return false, fmt.Errorf("check earlier root turn event: %w", err)
		}
		if earlier != 0 {
			return true, nil
		}
		chunks, err := q.ListSealedHistoryChunkPayloadsUpTo(ctx, db.ListSealedHistoryChunkPayloadsUpToParams{
			SessionID: ev.SessionID,
			FromSeq:   state.ActiveTurnFirstSeq,
		})
		if err != nil {
			return false, fmt.Errorf("check earlier sealed root turn event: %w", err)
		}
		for _, ch := range chunks {
			events, err := decodeHistoryChunkEvents(ev.SessionID, int(ch.FormatVersion), ch.PayloadFlate)
			if err != nil {
				return false, err
			}
			for _, ce := range events {
				if ce.Seq >= state.ActiveTurnFirstSeq {
					break
				}
				if ce.StreamID == ev.StreamID && ce.TurnID == turnID {
					return true, nil
				}
			}
		}
		return false, nil
	})
}

func upsertSessionResultProjectionTx(ctx context.Context, q *db.Queries, sessionID string, state resultProjection) error {
	state.SessionID = sessionID
	return mapSQLiteErr(
		q.UpsertSessionResultProjection(ctx, db.UpsertSessionResultProjectionParams(state)),
		"upsert session result projection",
	)
}

func (st *resultProjection) apply(ev domain.StreamEvent, isEarlierTurn func(turnID string) (bool, error)) (bool, error) {
	if ev.TurnID == "" {
		return false, nil
	}
	switch ev.Kind {
	case domain.StreamEventKindTurn:
		return st.applyTurn(ev, isEarlierTurn)
	case domain.StreamEventKindMessage:
		return st.applyMessage(ev, isEarlierTurn)
	case domain.StreamEventKindThinking, domain.StreamEventKindToolCall:
		return st.applyTurnBreaker(ev, isEarlierTurn)
	default:
		return false, nil
	}
}

func (st *resultProjection) ensureTurn(ev domain.StreamEvent, isEarlierTurn func(turnID string) (bool, error)) (ok bool, switched bool, err error) {
	if ev.TurnID == st.ActiveTurnID {
		return st.ActiveTurnClosed == 0, false, nil
	}
	if isEarlierTurn != nil {
		earlier, err := isEarlierTurn(ev.TurnID)
		if err != nil {
			return false, false, err
		}
		if earlier {
			return false, false, nil
		}
	}
	st.ActiveTurnID = ev.TurnID
	st.ActiveTurnFirstSeq = ev.Seq
	st.ActiveTurnClosed = 0
	st.clearDraft()
	st.clearResult()
	return true, true, nil
}

func (st *resultProjection) applyTurn(ev domain.StreamEvent, isEarlierTurn func(turnID string) (bool, error)) (bool, error) {
	var payload domain.TurnEventPayload
	if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
		return false, nil
	}

	// Delivery receipts and delivery evidence carry deliveryAttemptId / deliveryEvidence
	// and never confirm turn completion or failure. Only a confirmed delivered receipt
	// (without deliveryEvidence) opens a new active turn. A late receipt for the
	// already-active turn must not clear draft text that arrived before FinishDelivery.
	if payload.DeliveryAttemptID != "" || payload.DeliveryEvidence != "" {
		if payload.DeliveryEvidence != "" || payload.DeliveryState != domain.DeliveryStateDelivered {
			return false, nil
		}
		ok, switched, err := st.ensureTurn(ev, isEarlierTurn)
		if err != nil || !ok {
			return false, err
		}
		return switched, nil
	}

	ok, switched, err := st.ensureTurn(ev, isEarlierTurn)
	if err != nil || !ok {
		return false, err
	}

	switch payload.Status {
	case domain.TurnStatusStarted:
		return switched, nil
	case domain.TurnStatusCompleted:
		st.ActiveTurnClosed = 1
		st.ResultTurnID = ev.TurnID
		st.ResultStatus = string(domain.SessionResultStatusCompleted)
		st.ResultText = finalizePreviewText(st.DraftText, st.DraftTruncated != 0)
		st.clearDraft()
		return true, nil
	case domain.TurnStatusFailed:
		st.ActiveTurnClosed = 1
		st.ResultTurnID = ev.TurnID
		st.ResultStatus = string(domain.SessionResultStatusFailed)
		errText := strings.TrimSpace(payload.ErrorMessage)
		if errText == "" {
			errText = strings.TrimSpace(payload.ErrorCode)
		}
		st.ResultText = finalizePreviewText(errText, false)
		st.clearDraft()
		return true, nil
	case domain.TurnStatusInterrupted, domain.TurnStatusUncertain:
		st.ActiveTurnClosed = 1
		st.clearResult()
		st.clearDraft()
		return true, nil
	default:
		return switched, nil
	}
}

func (st *resultProjection) applyMessage(ev domain.StreamEvent, isEarlierTurn func(turnID string) (bool, error)) (bool, error) {
	var payload domain.MessageEventPayload
	if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
		return false, nil
	}

	// User intake messages carry deliveryAttemptId while dispatching; wait for delivered
	// or native turn events so pre-write not_sent rejections do not erase a prior result.
	if payload.DeliveryAttemptID != "" {
		return false, nil
	}

	ok, switched, err := st.ensureTurn(ev, isEarlierTurn)
	if err != nil || !ok {
		return false, err
	}

	if payload.Role == "user" {
		cleared := st.clearDraft()
		return switched || cleared, nil
	}
	if payload.Role != "assistant" {
		return switched, nil
	}

	if payload.Delta {
		if st.DraftStreaming == 0 {
			trimmed := strings.TrimLeftFunc(payload.Text, unicode.IsSpace)
			prefix, truncated := takePrefixRunes(trimmed, maxResultDraftRunes)
			st.DraftText = prefix
			st.DraftStreaming = 1
			st.DraftTruncated = boolToInt64(truncated)
			return true, nil
		}
		if st.DraftTruncated != 0 {
			return switched, nil
		}
		chunk := payload.Text
		if st.DraftText == "" {
			chunk = strings.TrimLeftFunc(chunk, unicode.IsSpace)
		}
		if chunk == "" {
			return switched, nil
		}
		remaining := maxResultDraftRunes - utf8.RuneCountInString(st.DraftText)
		if remaining <= 0 {
			st.DraftTruncated = 1
			return true, nil
		}
		prefix, truncated := takePrefixRunes(chunk, remaining)
		st.DraftText += prefix
		st.DraftTruncated = boolToInt64(truncated)
		return true, nil
	}

	// Non-delta assistant message either finalizes an open streaming segment without
	// duplicating text, or replaces any previous assistant segment in the turn.
	if st.DraftStreaming != 0 {
		if payload.Text != "" {
			trimmed := strings.TrimLeftFunc(payload.Text, unicode.IsSpace)
			prefix, truncated := takePrefixRunes(trimmed, maxResultDraftRunes)
			st.DraftText = prefix
			st.DraftTruncated = boolToInt64(truncated)
		}
		st.DraftStreaming = 0
		return true, nil
	}

	trimmed := strings.TrimLeftFunc(payload.Text, unicode.IsSpace)
	prefix, truncated := takePrefixRunes(trimmed, maxResultDraftRunes)
	truncatedInt := boolToInt64(truncated)
	if !switched && st.DraftText == prefix && st.DraftTruncated == truncatedInt {
		return false, nil
	}
	st.DraftText = prefix
	st.DraftTruncated = truncatedInt
	return true, nil
}

func (st *resultProjection) applyTurnBreaker(ev domain.StreamEvent, isEarlierTurn func(turnID string) (bool, error)) (bool, error) {
	ok, switched, err := st.ensureTurn(ev, isEarlierTurn)
	if err != nil || !ok {
		return false, err
	}
	cleared := st.clearDraft()
	return switched || cleared, nil
}

func (st *resultProjection) clearDraft() bool {
	if st.DraftText == "" && st.DraftStreaming == 0 && st.DraftTruncated == 0 {
		return false
	}
	st.DraftText = ""
	st.DraftStreaming = 0
	st.DraftTruncated = 0
	return true
}

func (st *resultProjection) clearResult() {
	st.ResultTurnID = ""
	st.ResultStatus = ""
	st.ResultText = ""
}

func takePrefixRunes(s string, maxRunes int) (string, bool) {
	if maxRunes <= 0 {
		return "", s != ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i], true
		}
		count++
	}
	return s, false
}

func finalizePreviewText(raw string, wasTruncated bool) string {
	trimmed := strings.TrimLeftFunc(raw, unicode.IsSpace)
	bounded, cut := takePrefixRunes(trimmed, maxResultDraftRunes)
	truncated := wasTruncated || cut

	normalized := strings.ReplaceAll(bounded, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	normalized = strings.TrimSpace(normalized)
	if normalized == "" {
		return ""
	}

	if utf8.RuneCountInString(normalized) <= maxResultPreviewRunes && !truncated {
		return normalized
	}
	prefix, _ := takePrefixRunes(normalized, maxResultPreviewRunes-1)
	prefix = strings.TrimRightFunc(prefix, unicode.IsSpace)
	if prefix == "" {
		return ""
	}
	return prefix + "…"
}
