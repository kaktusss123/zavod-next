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

		var lastSeq int64
		if err := tx.QueryRowContext(ctx, `
SELECT MAX(
	COALESCE((SELECT compacted_through_seq FROM sessions WHERE id = ?1), 0),
	COALESCE((SELECT MAX(seq) FROM stream_events WHERE session_id = ?1), 0)
)`,
			sessionID,
		).Scan(&lastSeq); err != nil {
			return fmt.Errorf("read session last seq: %w", err)
		}

		// A poll at or beyond this snapshot's tip cannot return any entries.
		// Earlier cursors need the full prefix because deltas can span the cursor.
		var entries []domain.SessionDialogueEntry
		if normOpts.AfterSeq == nil || *normOpts.AfterSeq < lastSeq {
			secrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, true)
			if err != nil {
				return err
			}
			rootID := rootStreamID(sessionID)
			proj := newRootDialogueProjector(secrets, normOpts.IncludeTools)
			if err := s.iterateSessionEventsTx(ctx, tx, secrets, sessionID, 0, 0, normOpts.IncludeTools, func(ev domain.StreamEvent) (bool, error) {
				if ev.StreamID != rootID {
					return true, nil
				}
				if ev.Kind == domain.StreamEventKindMessage || ev.Kind == domain.StreamEventKindToolCall {
					proj.add(ev)
				}
				return true, nil
			}); err != nil {
				return fmt.Errorf("iterate root dialogue events: %w", err)
			}
			entries = proj.finish()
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

type rootDialogueProjector struct {
	secrets      secretProjectionState
	includeTools bool
	entries      []domain.SessionDialogueEntry
	toolIndices  map[dialogueToolKey]int
	open         openAssistantDelta
}

func newRootDialogueProjector(secrets secretProjectionState, includeTools bool) *rootDialogueProjector {
	return &rootDialogueProjector{
		secrets:      secrets,
		includeTools: includeTools,
		entries:      make([]domain.SessionDialogueEntry, 0, 32),
		toolIndices:  make(map[dialogueToolKey]int),
	}
}

func (p *rootDialogueProjector) flushDelta() {
	if !p.open.active {
		return
	}
	if text := strings.TrimSpace(p.open.buf.String()); text != "" {
		p.entries = append(p.entries, domain.SessionDialogueEntry{
			Seq:           p.open.seq,
			TurnID:        p.open.turnID,
			Kind:          domain.DialogueEntryKindMessage,
			Role:          "assistant",
			Phase:         p.open.phase,
			Text:          text,
			TextTruncated: p.open.truncated,
			CreatedAt:     p.open.createdAt,
		})
	}
	p.open.reset()
}

func (p *rootDialogueProjector) add(ev domain.StreamEvent) {
	switch ev.Kind {
	case domain.StreamEventKindToolCall:
		// A tool call always terminates an open assistant streaming segment so
		// text before and after tool invocations stays distinct.
		p.flushDelta()
		if !p.includeTools {
			return
		}
		tcEntry, ok := projectDialogueToolCall(ev.Seq, ev.StreamID, ev.TurnID, ev.PayloadJSON, ev.CreatedAt, p.secrets)
		if !ok {
			return
		}
		// Coalesce repeated status updates for the same tool call while keeping
		// entries strictly ascending by seq so afterSeq polling never misses updates.
		if tcEntry.ToolCall != nil && tcEntry.ToolCall.ToolCallID != "" {
			key := dialogueToolKey{turnID: ev.TurnID, toolCallID: tcEntry.ToolCall.ToolCallID}
			if prevIdx, exists := p.toolIndices[key]; exists {
				p.entries[prevIdx].Seq = -1
			}
			p.toolIndices[key] = len(p.entries)
		}
		p.entries = append(p.entries, tcEntry)

	case domain.StreamEventKindMessage:
		rawBytes := ev.PayloadJSON
		if domain.HasSecretMarkerJSON(rawBytes) {
			return
		}
		var payload domain.MessageEventPayload
		if err := json.Unmarshal(rawBytes, &payload); err != nil {
			return
		}
		if domain.HasSecretMarkerJSON([]byte(payload.Text)) {
			return
		}
		if payload.Origin == domain.MessageOriginUpdateResume {
			return
		}

		role := strings.ToLower(strings.TrimSpace(payload.Role))
		switch role {
		case "user":
			if payload.Delta {
				return
			}
			p.flushDelta()
			text := strings.TrimSpace(payload.Text)
			var attachNames []string
			for _, att := range payload.Attachments {
				if name := strings.TrimSpace(att.Name); name != "" {
					attachNames = append(attachNames, name)
				}
			}
			if text == "" && len(attachNames) == 0 {
				return
			}
			boundedText, cut := truncateDialogueText(text, domain.MaxDialogueTextRunes)
			p.entries = append(p.entries, domain.SessionDialogueEntry{
				Seq:           ev.Seq,
				TurnID:        ev.TurnID,
				Kind:          domain.DialogueEntryKindMessage,
				Role:          "user",
				Text:          boundedText,
				TextTruncated: cut,
				Attachments:   attachNames,
				CreatedAt:     ev.CreatedAt,
			})

		case "assistant":
			if payload.Delta {
				if p.open.active && !p.open.matches(ev.TurnID, payload.MessageID) {
					p.flushDelta()
				}
				if !p.open.active {
					p.open.active = true
					p.open.turnID = ev.TurnID
					p.open.messageID = payload.MessageID
					p.open.phase = payload.Phase
					p.open.createdAt = ev.CreatedAt
				}
				p.open.seq = ev.Seq
				p.open.createdAt = ev.CreatedAt
				if payload.Phase != "" {
					p.open.phase = payload.Phase
				}
				p.open.appendText(payload.Text)
				return
			}

			text := strings.TrimSpace(payload.Text)
			if p.open.matches(ev.TurnID, payload.MessageID) {
				if text == "" {
					p.open.seq = ev.Seq
					p.open.createdAt = ev.CreatedAt
					if payload.Phase != "" {
						p.open.phase = payload.Phase
					}
					p.flushDelta()
					return
				}
				p.open.reset()
			} else {
				p.flushDelta()
			}
			if text == "" {
				return
			}
			boundedText, cut := truncateDialogueText(text, domain.MaxDialogueTextRunes)
			p.entries = append(p.entries, domain.SessionDialogueEntry{
				Seq:           ev.Seq,
				TurnID:        ev.TurnID,
				Kind:          domain.DialogueEntryKindMessage,
				Role:          "assistant",
				Phase:         payload.Phase,
				Text:          boundedText,
				TextTruncated: cut,
				CreatedAt:     ev.CreatedAt,
			})
		}
	}
}

func (p *rootDialogueProjector) finish() []domain.SessionDialogueEntry {
	p.flushDelta()
	compacted := p.entries[:0]
	for _, e := range p.entries {
		if e.Seq > 0 {
			compacted = append(compacted, e)
		}
	}
	return compacted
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
