package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const maxSessionMessagesPageBytes = 2 << 20

// ReadSessionMessages projects committed root-stream messages (and optional compact
// tool-call summaries) with secret redaction via loadSecretProjectionTx, clean delta
// merging, synthetic update-resume exclusion, and bounded pagination.
func (s *Store) ReadSessionMessages(
	ctx context.Context,
	sessionID string,
	opts domain.ReadSessionMessagesOpts,
) (domain.SessionMessagesPage, error) {
	if strings.TrimSpace(sessionID) == "" {
		return domain.SessionMessagesPage{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	normOpts, err := opts.NormalizeAndValidate()
	if err != nil {
		return domain.SessionMessagesPage{}, err
	}

	var page domain.SessionMessagesPage
	err = s.withReaderTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		meta, err := q.GetNodeMeta(ctx)
		if err != nil {
			return fmt.Errorf("get node meta: %w", err)
		}
		if _, err := q.GetSessionByID(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "read session messages lookup")
		}

		if err := checkAnalysisAccess(ctx, q, sessionID); err != nil {
			return err
		}
		// Always load secret projection state before scanning events so retroactively
		// marked tool calls and child streams are never exposed.
		secrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, true)
		if err != nil {
			return err
		}

		var lastSeq int64
		if err := tx.QueryRowContext(ctx, `
SELECT COALESCE((SELECT seq FROM stream_events WHERE session_id = ? ORDER BY seq DESC LIMIT 1), 0)`,
			sessionID,
		).Scan(&lastSeq); err != nil {
			return fmt.Errorf("read session last seq: %w", err)
		}

		includeToolsInt := 0
		if normOpts.IncludeTools {
			includeToolsInt = 1
		}
		rows, err := tx.QueryContext(ctx, `
SELECT seq, stream_id, turn_id, kind,
       CASE WHEN kind = 'message' OR ? = 1 THEN payload_json ELSE '' END AS payload_json,
       created_at
FROM stream_events
WHERE session_id = ?
  AND stream_id = ?
  AND kind IN ('message', 'tool_call')
ORDER BY seq ASC`,
			includeToolsInt, sessionID, rootStreamID(sessionID),
		)
		if err != nil {
			return fmt.Errorf("query root dialogue events: %w", err)
		}
		defer func() { _ = rows.Close() }()

		entries, err := projectRootDialogueRows(rows, secrets, normOpts.IncludeTools)
		if err != nil {
			return err
		}

		selected, hasMore, nextAfterSeq := paginateDialogueEntries(entries, lastSeq, normOpts)
		page = domain.SessionMessagesPage{
			SessionID:    sessionID,
			NodeEpoch:    meta.NodeEpoch,
			LastSeq:      lastSeq,
			Messages:     selected,
			HasMore:      hasMore,
			NextAfterSeq: nextAfterSeq,
		}
		return nil
	})
	return page, err
}

type openAssistantDelta struct {
	active    bool
	turnID    string
	messageID string
	phase     domain.MessagePhase
	seq       int64
	createdAt time.Time
	buf       strings.Builder
	runeCount int
	truncated bool
}

func (d *openAssistantDelta) appendText(chunk string) {
	if chunk == "" || d.truncated {
		return
	}
	remaining := domain.MaxDialogueTextRunes - d.runeCount
	if remaining <= 0 {
		d.truncated = true
		return
	}
	prefix, cut := takePrefixRunes(chunk, remaining)
	d.buf.WriteString(prefix)
	d.runeCount += utf8.RuneCountInString(prefix)
	if cut {
		d.truncated = true
	}
}

func (d *openAssistantDelta) matches(turnID, messageID string) bool {
	if !d.active || d.turnID != turnID {
		return false
	}
	if d.messageID != "" && messageID != "" && d.messageID != messageID {
		return false
	}
	return true
}

func (d *openAssistantDelta) reset() {
	d.active = false
	d.turnID = ""
	d.messageID = ""
	d.phase = ""
	d.seq = 0
	d.createdAt = time.Time{}
	d.buf.Reset()
	d.runeCount = 0
	d.truncated = false
}

type dialogueToolKey struct {
	turnID     string
	toolCallID string
}

func projectRootDialogueRows(
	rows *sql.Rows,
	secrets secretProjectionState,
	includeTools bool,
) ([]domain.SessionDialogueEntry, error) {
	entries := make([]domain.SessionDialogueEntry, 0, 32)
	toolIndices := make(map[dialogueToolKey]int)
	var open openAssistantDelta

	flushDelta := func() {
		if !open.active {
			return
		}
		if text := strings.TrimSpace(open.buf.String()); text != "" {
			entries = append(entries, domain.SessionDialogueEntry{
				Seq:           open.seq,
				TurnID:        open.turnID,
				Kind:          domain.DialogueEntryKindMessage,
				Role:          "assistant",
				Phase:         open.phase,
				Text:          text,
				TextTruncated: open.truncated,
				CreatedAt:     open.createdAt,
			})
		}
		open.reset()
	}

	for rows.Next() {
		var (
			seq       int64
			streamID  string
			turnID    string
			kindRaw   string
			rawJSON   string
			createdAt string
		)
		if err := rows.Scan(&seq, &streamID, &turnID, &kindRaw, &rawJSON, &createdAt); err != nil {
			return nil, fmt.Errorf("scan root dialogue event: %w", err)
		}
		ts, err := parseTime(createdAt)
		if err != nil {
			return nil, fmt.Errorf("parse dialogue event created_at: %w", err)
		}

		switch domain.StreamEventKind(kindRaw) {
		case domain.StreamEventKindToolCall:
			// A tool call always terminates an open assistant streaming segment so
			// text before and after tool invocations stays distinct.
			flushDelta()
			if !includeTools {
				continue
			}
			tcEntry, ok := projectDialogueToolCall(seq, streamID, turnID, []byte(rawJSON), ts, secrets)
			if !ok {
				continue
			}
			// Coalesce repeated status updates for the same tool call while keeping
			// entries strictly ascending by seq so afterSeq polling never misses updates.
			if tcEntry.ToolCall != nil && tcEntry.ToolCall.ToolCallID != "" {
				key := dialogueToolKey{turnID: turnID, toolCallID: tcEntry.ToolCall.ToolCallID}
				if prevIdx, exists := toolIndices[key]; exists {
					entries[prevIdx].Seq = -1
				}
				toolIndices[key] = len(entries)
			}
			entries = append(entries, tcEntry)

		case domain.StreamEventKindMessage:
			rawBytes := []byte(rawJSON)
			if domain.HasSecretMarkerJSON(rawBytes) {
				continue
			}
			var payload domain.MessageEventPayload
			if err := json.Unmarshal(rawBytes, &payload); err != nil {
				continue
			}
			if domain.HasSecretMarkerJSON([]byte(payload.Text)) {
				continue
			}
			if payload.Origin == domain.MessageOriginUpdateResume {
				continue
			}

			role := strings.ToLower(strings.TrimSpace(payload.Role))
			switch role {
			case "user":
				if payload.Delta {
					continue
				}
				flushDelta()
				text := strings.TrimSpace(payload.Text)
				var attachNames []string
				for _, att := range payload.Attachments {
					if name := strings.TrimSpace(att.Name); name != "" {
						attachNames = append(attachNames, name)
					}
				}
				if text == "" && len(attachNames) == 0 {
					continue
				}
				boundedText, cut := truncateDialogueText(text, domain.MaxDialogueTextRunes)
				entries = append(entries, domain.SessionDialogueEntry{
					Seq:           seq,
					TurnID:        turnID,
					Kind:          domain.DialogueEntryKindMessage,
					Role:          "user",
					Text:          boundedText,
					TextTruncated: cut,
					Attachments:   attachNames,
					CreatedAt:     ts,
				})

			case "assistant":
				if payload.Delta {
					if open.active && !open.matches(turnID, payload.MessageID) {
						flushDelta()
					}
					if !open.active {
						open.active = true
						open.turnID = turnID
						open.messageID = payload.MessageID
						open.phase = payload.Phase
						open.createdAt = ts
					}
					open.seq = seq
					open.createdAt = ts
					if payload.Phase != "" {
						open.phase = payload.Phase
					}
					open.appendText(payload.Text)
					continue
				}

				text := strings.TrimSpace(payload.Text)
				if open.matches(turnID, payload.MessageID) {
					if text == "" {
						open.seq = seq
						open.createdAt = ts
						if payload.Phase != "" {
							open.phase = payload.Phase
						}
						flushDelta()
						continue
					}
					open.reset()
				} else {
					flushDelta()
				}
				if text == "" {
					continue
				}
				boundedText, cut := truncateDialogueText(text, domain.MaxDialogueTextRunes)
				entries = append(entries, domain.SessionDialogueEntry{
					Seq:           seq,
					TurnID:        turnID,
					Kind:          domain.DialogueEntryKindMessage,
					Role:          "assistant",
					Phase:         payload.Phase,
					Text:          boundedText,
					TextTruncated: cut,
					CreatedAt:     ts,
				})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate root dialogue events: %w", err)
	}
	flushDelta()

	// Compact tombstoned superseded tool-call rows in place.
	compacted := entries[:0]
	for _, e := range entries {
		if e.Seq > 0 {
			compacted = append(compacted, e)
		}
	}
	return compacted, nil
}

func projectDialogueToolCall(
	seq int64,
	streamID, turnID string,
	rawJSON []byte,
	ts time.Time,
	secrets secretProjectionState,
) (domain.SessionDialogueEntry, bool) {
	var payload domain.ToolCallEventPayload
	if err := json.Unmarshal(rawJSON, &payload); err != nil {
		return domain.SessionDialogueEntry{}, false
	}

	if secrets.isToolCallSecret(streamID, turnID, payload) || hasDirectToolCallSecretMarker(rawJSON, payload) {
		return domain.SessionDialogueEntry{
			Seq:    seq,
			TurnID: turnID,
			Kind:   domain.DialogueEntryKindToolCall,
			ToolCall: &domain.DialogueToolCall{
				ToolCallID: payload.ToolCallID,
				Name:       "tool",
				Category:   payload.Category,
				Status:     payload.Status,
				Redacted:   true,
			},
			CreatedAt: ts,
		}, true
	}

	summarySrc := strings.TrimSpace(payload.Summary)
	if summarySrc == "" {
		summarySrc = strings.TrimSpace(payload.RawArguments)
	}
	summary, _ := truncateDialogueText(summarySrc, domain.MaxDialogueToolSummaryRunes)
	output, outCut := truncateDialogueText(strings.TrimSpace(payload.Output), domain.MaxDialogueToolOutputRunes)
	errText, _ := truncateDialogueText(strings.TrimSpace(payload.Error), domain.MaxDialogueToolErrorRunes)

	return domain.SessionDialogueEntry{
		Seq:    seq,
		TurnID: turnID,
		Kind:   domain.DialogueEntryKindToolCall,
		ToolCall: &domain.DialogueToolCall{
			ToolCallID:      payload.ToolCallID,
			Name:            payload.Name,
			Category:        payload.Category,
			Status:          payload.Status,
			Summary:         summary,
			Output:          output,
			OutputTruncated: payload.OutputTruncated || outCut,
			Error:           errText,
		},
		CreatedAt: ts,
	}, true
}

func truncateDialogueText(s string, maxRunes int) (string, bool) {
	if s == "" || maxRunes <= 0 {
		return "", s != ""
	}
	prefix, cut := takePrefixRunes(s, maxRunes)
	return prefix, cut
}

func estimateDialogueEntryBytes(e domain.SessionDialogueEntry) int {
	n := len(e.Text) + len(e.TurnID) + len(e.Role) + 128
	for _, a := range e.Attachments {
		n += len(a) + 8
	}
	if e.ToolCall != nil {
		n += len(e.ToolCall.ToolCallID) + len(e.ToolCall.Name) +
			len(e.ToolCall.Summary) + len(e.ToolCall.Output) + len(e.ToolCall.Error) + 128
	}
	return n
}

func paginateDialogueEntries(
	entries []domain.SessionDialogueEntry,
	lastSeq int64,
	opts domain.ReadSessionMessagesOpts,
) ([]domain.SessionDialogueEntry, bool, int64) {
	if opts.AfterSeq != nil {
		afterSeq := *opts.AfterSeq
		start := 0
		for start < len(entries) && entries[start].Seq <= afterSeq {
			start++
		}
		remaining := entries[start:]
		page := make([]domain.SessionDialogueEntry, 0, min(len(remaining), opts.Limit))
		usedBytes := 0
		for _, e := range remaining {
			if len(page) >= opts.Limit {
				break
			}
			sz := estimateDialogueEntryBytes(e)
			if len(page) > 0 && usedBytes+sz > maxSessionMessagesPageBytes {
				break
			}
			page = append(page, e)
			usedBytes += sz
		}
		hasMore := len(page) < len(remaining)
		nextAfterSeq := max(afterSeq, lastSeq)
		if len(page) > 0 {
			nextAfterSeq = page[len(page)-1].Seq
		}
		return page, hasMore, nextAfterSeq
	}

	page := make([]domain.SessionDialogueEntry, 0, min(len(entries), opts.Tail))
	usedBytes := 0
	for i := len(entries) - 1; i >= 0; i-- {
		if len(page) >= opts.Tail {
			break
		}
		e := entries[i]
		sz := estimateDialogueEntryBytes(e)
		if len(page) > 0 && usedBytes+sz > maxSessionMessagesPageBytes {
			break
		}
		page = append(page, e)
		usedBytes += sz
	}
	slices.Reverse(page)
	hasMore := len(page) < len(entries)
	nextAfterSeq := lastSeq
	if len(page) > 0 && page[len(page)-1].Seq > nextAfterSeq {
		nextAfterSeq = page[len(page)-1].Seq
	}
	return page, hasMore, nextAfterSeq
}
