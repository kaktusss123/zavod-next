package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

var _ domain.SessionAutoRenameStore = (*Store)(nil)

// ReadSessionDialogue returns the root-stream user and assistant messages for a non-deleted
// session in seq ASC order, excluding synthetic update-resume prompts and secret-marked payloads.
// Streaming delta-only assistant turns (turns without finalized non-delta assistant text) are
// concatenated in seq ASC order.
func (s *Store) ReadSessionDialogue(ctx context.Context, sessionID string) ([]domain.DialogueMessage, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}

	type rawMessageEvent struct {
		turnID  string
		role    string
		payload domain.MessageEventPayload
	}

	var result []domain.DialogueMessage
	err := s.withReaderTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		if _, err := q.GetSessionByID(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "read session dialogue lookup")
		}

		rows, err := tx.QueryContext(ctx, `
SELECT turn_id, payload_json
FROM stream_events
WHERE session_id = ?
  AND stream_id = ?
  AND kind = ?
ORDER BY seq ASC`,
			sessionID, rootStreamID(sessionID), string(domain.StreamEventKindMessage),
		)
		if err != nil {
			return fmt.Errorf("query root dialogue events: %w", err)
		}
		defer func() { _ = rows.Close() }()

		parsed := make([]rawMessageEvent, 0, 16)
		turnHasNonDeltaAssistant := make(map[string]bool)

		for rows.Next() {
			var turnID, rawJSON string
			if err := rows.Scan(&turnID, &rawJSON); err != nil {
				return fmt.Errorf("scan dialogue event: %w", err)
			}
			if domain.HasSecretMarkerJSON([]byte(rawJSON)) {
				continue
			}
			var payload domain.MessageEventPayload
			if err := json.Unmarshal([]byte(rawJSON), &payload); err != nil {
				continue
			}
			if payload.Origin == domain.MessageOriginUpdateResume || payload.Origin == domain.MessageOriginSubagentWake {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(payload.Role))
			if role != "user" && role != "assistant" {
				continue
			}
			if role == "assistant" && !payload.Delta && strings.TrimSpace(payload.Text) != "" && turnID != "" {
				turnHasNonDeltaAssistant[turnID] = true
			}
			parsed = append(parsed, rawMessageEvent{
				turnID:  turnID,
				role:    role,
				payload: payload,
			})
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate dialogue events: %w", err)
		}

		result = make([]domain.DialogueMessage, 0, len(parsed))
		var openDelta strings.Builder
		openDeltaTurn := ""
		flushDelta := func() {
			if text := strings.TrimSpace(openDelta.String()); text != "" {
				result = append(result, domain.DialogueMessage{
					Role: "assistant",
					Text: text,
				})
			}
			openDelta.Reset()
			openDeltaTurn = ""
		}

		for _, ev := range parsed {
			switch ev.role {
			case "user":
				if ev.payload.Delta {
					continue
				}
				flushDelta()
				text := strings.TrimSpace(ev.payload.Text)
				var attachNames []string
				if len(ev.payload.Attachments) > 0 {
					attachNames = make([]string, 0, len(ev.payload.Attachments))
					for _, att := range ev.payload.Attachments {
						if name := strings.TrimSpace(att.Name); name != "" {
							attachNames = append(attachNames, name)
						}
					}
				}
				if text == "" && len(attachNames) == 0 {
					continue
				}
				result = append(result, domain.DialogueMessage{
					Role:            "user",
					Text:            text,
					AttachmentNames: attachNames,
				})

			case "assistant":
				if !ev.payload.Delta {
					text := strings.TrimSpace(ev.payload.Text)
					if text == "" {
						continue
					}
					if openDelta.Len() > 0 && openDeltaTurn != ev.turnID {
						flushDelta()
					} else {
						openDelta.Reset()
						openDeltaTurn = ""
					}
					result = append(result, domain.DialogueMessage{
						Role: "assistant",
						Text: text,
					})
					continue
				}
				if ev.turnID != "" && turnHasNonDeltaAssistant[ev.turnID] {
					continue
				}
				if openDelta.Len() > 0 && openDeltaTurn != ev.turnID {
					flushDelta()
				}
				openDeltaTurn = ev.turnID
				openDelta.WriteString(ev.payload.Text)
			}
		}
		flushDelta()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// UpdateSessionTitleIfMatch atomically updates a session's title and emits a standard
// session updated event only when the session still exists, its current title matches
// expectedTitle, and (when allowManual is false) title_manual is 0. If the precondition
// no longer holds, it returns (current, nil, false, nil).
func (s *Store) UpdateSessionTitleIfMatch(
	ctx context.Context,
	sessionID, expectedTitle, newTitle string,
	allowManual bool,
) (domain.Session, *domain.StreamEvent, bool, error) {
	if strings.TrimSpace(sessionID) == "" {
		return domain.Session{}, nil, false, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if strings.TrimSpace(newTitle) == "" {
		return domain.Session{}, nil, false, fmt.Errorf("%w: title must be non-empty", domain.ErrBadRequest)
	}

	var (
		sess    domain.Session
		event   *domain.StreamEvent
		updated bool
	)
	err := s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		now := s.now()
		current, err := getSessionAtTx(ctx, tx, q, sessionID, now)
		if err != nil {
			return err
		}
		if current.Title != expectedTitle || (!allowManual && current.TitleManual) {
			sess = current
			updated = false
			return nil
		}

		query := `
UPDATE sessions
SET title = ?, updated_at = ?
WHERE id = ? AND deleted_at IS NULL AND title = ?`
		if !allowManual {
			query += ` AND title_manual = 0`
		}
		res, err := tx.ExecContext(ctx, query,
			newTitle, formatTime(now), sessionID, expectedTitle,
		)
		if err != nil {
			return mapSQLiteErr(err, "update session title if match")
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("update session title rows affected: %w", err)
		}
		if affected == 0 {
			sess = current
			updated = false
			return nil
		}

		sess, err = getSessionAtTx(ctx, tx, q, sessionID, now)
		if err != nil {
			return err
		}
		ev, err := s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindSession, domain.SessionEventPayload{
			Kind:    domain.StreamEventKindSession,
			Action:  domain.SessionMutationUpdated,
			Session: &sess,
		}, now)
		if err != nil {
			return err
		}
		event = &ev
		updated = true
		return nil
	})
	return sess, event, updated, err
}
