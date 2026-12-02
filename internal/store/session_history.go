package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const (
	historyPageTarget = 1 << 20
	historyPageRows   = 128
)

var _ domain.SessionHistoryReader = (*Store)(nil)

func (s *Store) ReadSessionHistory(ctx context.Context, sessionID, afterEpoch string, afterSeq int64, send func(domain.SessionHistoryPage) error) error {
	tx, err := s.historyReaders.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	q := db.New(tx)
	meta, err := q.GetNodeMeta(ctx)
	if err != nil {
		return err
	}
	session, err := getSessionTx(ctx, q, sessionID)
	if err != nil {
		return err
	}
	if afterEpoch == "" || afterEpoch != meta.NodeEpoch || afterSeq < 0 || afterSeq > meta.LastSeq {
		afterSeq = 0
	}
	if err := send(domain.SessionHistoryPage{
		NodeEpoch: meta.NodeEpoch, BaseSeq: afterSeq, Seq: meta.LastSeq, Session: &session,
	}); err != nil {
		return err
	}

	if err := streamHistoryRows(ctx, tx, historyStreamsSQL, []any{sessionID}, scanHistoryStream, func(items []domain.Stream) error {
		return send(domain.SessionHistoryPage{Streams: items})
	}); err != nil {
		return err
	}
	if err := streamHistoryRows(ctx, tx, historyQueueSQL, []any{sessionID}, scanHistoryQueue, func(items []domain.QueuedMessage) error {
		return send(domain.SessionHistoryPage{Queue: items})
	}); err != nil {
		return err
	}
	if err := streamHistoryRows(ctx, tx, historyDialogsSQL, []any{sessionID}, scanHistoryDialog, func(items []domain.Dialog) error {
		return send(domain.SessionHistoryPage{Dialogs: items})
	}); err != nil {
		return err
	}
	if err := streamHistoryRows(ctx, tx, historyProjectsSQL, []any{sessionID}, scanHistoryProject, func(items []domain.ProjectRef) error {
		return send(domain.SessionHistoryPage{Projects: items})
	}); err != nil {
		return err
	}
	return streamHistoryRows(ctx, tx, historyEventsSQL, []any{sessionID, afterSeq, meta.LastSeq}, scanHistoryEvent, func(items []domain.StreamEvent) error {
		return send(domain.SessionHistoryPage{Events: items})
	})
}

// Scan SQLite rows incrementally, allowing one large record to occupy a page
// by itself. Copying neither complete collection keeps the reader and its
// backpressure independent of the total history size.
func streamHistoryRows[T any](ctx context.Context, tx *sql.Tx, query string, args []any, scan func(*sql.Rows) (T, error), send func([]T) error) (err error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var page []T
	size := 0
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(item)
		if err != nil {
			return err
		}
		if len(page) > 0 && (size+len(raw) > historyPageTarget || len(page) == historyPageRows) {
			if err := send(page); err != nil {
				return err
			}
			page = nil
			size = 0
		}
		page = append(page, item)
		size += len(raw)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(page) > 0 {
		return send(page)
	}
	return nil
}

// These queries stream the snapshot collections using the normal snapshot sort
// order. The stream event seq is global, so a session's entries may have gaps.
const (
	historyStreamsSQL = `SELECT id, session_id, parent_stream_id, parent_tool_call_id, role,
		title, harness, model_id, status, started_at, finished_at FROM streams
		WHERE session_id = ? ORDER BY started_at, id`
	historyQueueSQL = `SELECT id, session_id, position, intake_command_id, version,
		text, attachments_json, state, created_at, updated_at FROM queued_messages
		WHERE session_id = ? ORDER BY position, created_at, id`
	historyDialogsSQL = `SELECT request_id, session_id, stream_id, kind, schema_json, payload_json,
		state, answer_json, created_at, resolved_at FROM dialogs
		WHERE session_id = ? ORDER BY created_at, request_id`
	historyProjectsSQL = `SELECT name, canonical_path, kind, agent_kit_task_ref, added_at
		FROM session_projects WHERE session_id = ? ORDER BY added_at, name`
	historyEventsSQL = `SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at
		FROM stream_events WHERE session_id = ? AND seq > ? AND seq <= ? ORDER BY seq`
)

func scanHistoryStream(rows *sql.Rows) (domain.Stream, error) {
	var r db.Stream
	if err := rows.Scan(&r.ID, &r.SessionID, &r.ParentStreamID, &r.ParentToolCallID, &r.Role,
		&r.Title, &r.Harness, &r.ModelID, &r.Status, &r.StartedAt, &r.FinishedAt); err != nil {
		return domain.Stream{}, err
	}
	return streamFromRow(r)
}

func scanHistoryQueue(rows *sql.Rows) (domain.QueuedMessage, error) {
	var r db.QueuedMessage
	if err := rows.Scan(&r.ID, &r.SessionID, &r.Position, &r.IntakeCommandID, &r.Version,
		&r.Text, &r.AttachmentsJson, &r.State, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return domain.QueuedMessage{}, err
	}
	return queuedMessageFromRow(r)
}

func scanHistoryDialog(rows *sql.Rows) (domain.Dialog, error) {
	var r db.Dialog
	if err := rows.Scan(&r.RequestID, &r.SessionID, &r.StreamID, &r.Kind, &r.SchemaJson, &r.PayloadJson,
		&r.State, &r.AnswerJson, &r.CreatedAt, &r.ResolvedAt); err != nil {
		return domain.Dialog{}, err
	}
	return dialogFromRow(r)
}

func scanHistoryProject(rows *sql.Rows) (domain.ProjectRef, error) {
	var r db.ListSessionProjectsRow
	if err := rows.Scan(&r.Name, &r.CanonicalPath, &r.Kind, &r.AgentKitTaskRef, &r.AddedAt); err != nil {
		return domain.ProjectRef{}, err
	}
	return projectFromRow(r)
}

func scanHistoryEvent(rows *sql.Rows) (domain.StreamEvent, error) {
	var r db.StreamEvent
	if err := rows.Scan(&r.Seq, &r.SessionID, &r.StreamID, &r.TurnID, &r.Kind, &r.PayloadJson, &r.CreatedAt); err != nil {
		return domain.StreamEvent{}, err
	}
	return streamEventFromRow(r)
}
