package store

import (
	"context"
	"database/sql"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const (
	historyPageTarget          = 2 << 20
	historyPageRows            = 4096
	historyScanBatchRows       = 1024
	historyPageMaxRawRows      = 32768
	historyInlineBaselineLimit = 256 << 10
)

var _ domain.SessionHistoryReader = (*Store)(nil)

func (s *Store) ReadSessionHistory(ctx context.Context, sessionID, afterEpoch string, afterSeq int64, opts domain.SessionHistoryOpts, send func(domain.SessionHistoryPage) error) (err error) {
	s.beginHistoryRead(sessionID)
	defer s.endHistoryRead(sessionID)

	spool := historyBaselineSpool{budget: &s.historySpoolBytes}
	defer func() { err = errors.Join(err, spool.Close()) }()
	header, tip, compactedThrough, secretVer, inlineBaseline, err := s.captureHistoryBaseline(ctx, sessionID, afterEpoch, afterSeq, &spool)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := send(header); err != nil {
		return err
	}
	if !inlineBaseline {
		if err := sendHistoryBaseline(ctx, &spool, send); err != nil {
			return err
		}
	}
	if err := spool.Close(); err != nil {
		return err
	}

	// Committed events are append-only until the session is deleted. A range
	// ending at its captured tip can be read one page at a time, independently
	// of concurrent commits or acknowledgement delays.
	openThinking := make(map[string]bool)
	dropEmptyThinking := header.BaseSeq == 0
	useChunks := header.BaseSeq == 0 && (opts.DeferToolBodies || compactedThrough > 0)
	hydrateBodies := !opts.DeferToolBodies
	next := header.BaseSeq
	rawTailScanned := 0

	if useChunks {
		for next < tip {
			if err := ctx.Err(); err != nil {
				return err
			}
			chunkTip := tip
			if hydrateBodies && compactedThrough < chunkTip {
				chunkTip = compactedThrough
			}
			if next >= chunkTip {
				break
			}
			events, nextSeq, ok, err := s.readPersistedHistoryChunk(ctx, sessionID, next, chunkTip, compactedThrough, secretVer, hydrateBodies, openThinking)
			if err != nil {
				return err
			}
			if !ok {
				if next < compactedThrough {
					return fmt.Errorf("session %q deleted during history read: %w", sessionID, domain.ErrNotFound)
				}
				break
			}
			next = nextSeq
			if len(events) == 0 {
				continue
			}
			if err := send(domain.SessionHistoryPage{Events: events}); err != nil {
				return err
			}
		}
	}

	for next < tip {
		events, nextSeq, rawScanned, err := s.readHistoryEventPage(ctx, sessionID, next, tip, opts, dropEmptyThinking, openThinking)
		if err != nil {
			return err
		}
		if rawScanned == 0 {
			// A cascading delete removed the remaining history. Do not mark
			// the incomplete snapshot as done.
			return fmt.Errorf("session %q deleted during history read: %w", sessionID, domain.ErrNotFound)
		}
		rawTailScanned += rawScanned
		next = nextSeq
		if len(events) == 0 {
			continue
		}
		if err := send(domain.SessionHistoryPage{Events: events}); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if opts.DeferToolBodies && header.BaseSeq == 0 && rawTailScanned >= historyChunkMinRawRows {
		s.scheduleHistoryCompaction(sessionID)
	}
	return nil
}

func (s *Store) captureHistoryBaseline(ctx context.Context, sessionID, afterEpoch string, afterSeq int64, spool io.Writer) (domain.SessionHistoryPage, int64, int64, int64, bool, error) {
	var header domain.SessionHistoryPage
	tx, err := s.historyReaders.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return header, 0, 0, 0, false, err
	}
	defer func() { _ = tx.Rollback() }()

	q := db.New(tx)
	meta, err := q.GetNodeMeta(ctx)
	if err != nil {
		return header, 0, 0, 0, false, err
	}
	session, err := getSessionAtTx(ctx, tx, q, sessionID, s.now())
	if err != nil {
		return header, 0, 0, 0, false, err
	}
	compactedThrough, err := getCompactedThroughSeqTx(ctx, tx, sessionID)
	if err != nil {
		return header, 0, 0, 0, false, err
	}
	secrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, true)
	if err != nil {
		return header, 0, 0, 0, false, err
	}
	secretVer := secrets.fingerprint()
	if afterEpoch == "" || afterEpoch != meta.NodeEpoch || afterSeq < 0 || afterSeq > meta.LastSeq || secrets.requiresBaseline(afterSeq) || (afterSeq > 0 && afterSeq < compactedThrough) {
		afterSeq = 0
	}
	header = domain.SessionHistoryPage{
		NodeEpoch: meta.NodeEpoch, BaseSeq: afterSeq, Seq: meta.LastSeq, Session: &session,
	}
	var tip int64
	if err := tx.QueryRowContext(ctx, historyEventTipSQL, sessionID, meta.LastSeq).Scan(&tip); err != nil {
		return header, 0, 0, 0, false, err
	}
	if tip > afterSeq {
		header.PreviewEvents, err = readHistoryPreview(ctx, tx, secrets, sessionID, afterSeq, tip, compactedThrough)
		if err != nil {
			return header, 0, 0, 0, false, err
		}
	}

	encoder := gob.NewEncoder(spool)
	inlineBytes := 0
	inlineOK := true
	var (
		inlineStreams  []domain.Stream
		inlineQueue    []domain.QueuedMessage
		inlineDialogs  []domain.Dialog
		inlineProjects []domain.ProjectRef
	)
	flushInlineToSpool := func() error {
		if !inlineOK {
			return nil
		}
		inlineOK = false
		if len(inlineStreams) > 0 {
			if err := encoder.Encode(domain.SessionHistoryPage{Streams: inlineStreams}); err != nil {
				return err
			}
			inlineStreams = nil
		}
		if len(inlineQueue) > 0 {
			if err := encoder.Encode(domain.SessionHistoryPage{Queue: inlineQueue}); err != nil {
				return err
			}
			inlineQueue = nil
		}
		if len(inlineDialogs) > 0 {
			if err := encoder.Encode(domain.SessionHistoryPage{Dialogs: inlineDialogs}); err != nil {
				return err
			}
			inlineDialogs = nil
		}
		if len(inlineProjects) > 0 {
			if err := encoder.Encode(domain.SessionHistoryPage{Projects: inlineProjects}); err != nil {
				return err
			}
			inlineProjects = nil
		}
		return nil
	}

	if err := streamBaselineCollection(ctx, tx, historyStreamsSQL, []any{sessionID}, func(rows *sql.Rows) (domain.Stream, error) {
		return scanHistoryStream(rows, secrets)
	}, estimateStreamBytes, &inlineOK, &inlineBytes, &inlineStreams, flushInlineToSpool, func(items []domain.Stream) error {
		return encoder.Encode(domain.SessionHistoryPage{Streams: items})
	}); err != nil {
		return header, 0, 0, 0, false, err
	}
	if err := streamBaselineCollection(ctx, tx, historyQueueSQL, []any{sessionID}, scanHistoryQueue, estimateQueuedMessageBytes, &inlineOK, &inlineBytes, &inlineQueue, flushInlineToSpool, func(items []domain.QueuedMessage) error {
		return encoder.Encode(domain.SessionHistoryPage{Queue: items})
	}); err != nil {
		return header, 0, 0, 0, false, err
	}
	if err := streamBaselineCollection(ctx, tx, historyDialogsSQL, []any{sessionID}, func(rows *sql.Rows) (domain.Dialog, error) {
		return scanHistoryDialog(rows, secrets)
	}, estimateDialogBytes, &inlineOK, &inlineBytes, &inlineDialogs, flushInlineToSpool, func(items []domain.Dialog) error {
		return encoder.Encode(domain.SessionHistoryPage{Dialogs: items})
	}); err != nil {
		return header, 0, 0, 0, false, err
	}
	if err := streamBaselineCollection(ctx, tx, historyProjectsSQL, []any{sessionID}, scanHistoryProject, estimateProjectBytes, &inlineOK, &inlineBytes, &inlineProjects, flushInlineToSpool, func(items []domain.ProjectRef) error {
		return encoder.Encode(domain.SessionHistoryPage{Projects: items})
	}); err != nil {
		return header, 0, 0, 0, false, err
	}
	if inlineOK {
		header.Streams = inlineStreams
		header.Queue = inlineQueue
		header.Dialogs = inlineDialogs
		header.Projects = inlineProjects
	}
	return header, tip, compactedThrough, secretVer, inlineOK, tx.Commit()
}

func streamBaselineCollection[T any](
	ctx context.Context,
	tx *sql.Tx,
	query string,
	args []any,
	scan func(*sql.Rows) (T, error),
	sizeOf func(T) int,
	inlineOK *bool,
	inlineBytes *int,
	inlineDst *[]T,
	flushInline func() error,
	writeSpool func([]T) error,
) error {
	return streamHistoryRows(ctx, tx, query, args, scan, sizeOf, func(items []T) error {
		if *inlineOK {
			pageBytes := 0
			for _, item := range items {
				pageBytes += sizeOf(item)
			}
			if *inlineBytes+pageBytes <= historyInlineBaselineLimit {
				*inlineDst = append(*inlineDst, items...)
				*inlineBytes += pageBytes
				return nil
			}
			if err := flushInline(); err != nil {
				return err
			}
		}
		return writeSpool(items)
	})
}

// A continuous suffix keeps boundaries between adjacent streaming messages.
// Skip small replays. The regular page loop still delivers every event.
func readHistoryPreview(ctx context.Context, tx *sql.Tx, secrets secretProjectionState, sessionID string, afterSeq, tip, compactedThrough int64) ([]domain.StreamEvent, error) {
	const previewRows = 64
	const previewBytes = 256 << 10
	if compactedThrough <= afterSeq {
		const query = `SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at
			FROM stream_events WHERE session_id = ?1 AND stream_id = ?2 AND seq > ?3 AND seq <= ?4
			AND EXISTS (SELECT 1 FROM stream_events WHERE session_id = ?1 AND seq > ?3 LIMIT 1 OFFSET ?5)
			ORDER BY seq DESC LIMIT ?5`
		rows, err := tx.QueryContext(ctx, query, sessionID, rootStreamID(sessionID), afterSeq, tip, previewRows)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var recent []domain.StreamEvent
		size := 0
		for rows.Next() {
			event, err := scanHistoryEvent(rows, secrets)
			if err != nil {
				return nil, err
			}
			eventSize := estimateStreamEventBytes(event)
			if size+eventSize > previewBytes {
				break
			}
			size += eventSize
			recent = append(recent, event)
		}
		slices.Reverse(recent)
		return recent, rows.Err()
	}

	var sealedCount, rawTailCount int
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(event_count), 0)
		FROM session_history_chunks
		WHERE session_id = ? AND chunk_seq > ? AND chunk_seq <= ?`,
		sessionID, afterSeq, compactedThrough,
	).Scan(&sealedCount); err != nil {
		return nil, err
	}
	if tip > compactedThrough {
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM stream_events
			WHERE session_id = ? AND seq > ? AND seq <= ?`,
			sessionID, compactedThrough, tip,
		).Scan(&rawTailCount); err != nil {
			return nil, err
		}
	}
	if sealedCount+rawTailCount <= previewRows {
		return nil, nil
	}

	var recent []domain.StreamEvent
	size := 0
	rawBudgetExceeded := false
	if tip > compactedThrough {
		rows, err := tx.QueryContext(ctx, `
			SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at
			FROM stream_events
			WHERE session_id = ?1 AND stream_id = ?2 AND seq > ?3 AND seq <= ?4
			ORDER BY seq DESC LIMIT ?5`,
			sessionID, rootStreamID(sessionID), compactedThrough, tip, previewRows,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			event, scanErr := scanHistoryEvent(rows, secrets)
			if scanErr != nil {
				_ = rows.Close()
				return nil, scanErr
			}
			eventSize := estimateStreamEventBytes(event)
			if size+eventSize > previewBytes {
				rawBudgetExceeded = true
				break
			}
			size += eventSize
			recent = append(recent, event)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	if !rawBudgetExceeded && len(recent) < previewRows && size < previewBytes {
		sealedEvents, err := readSealedPreviewEventsTx(
			ctx, tx, secrets, sessionID, afterSeq, tip, compactedThrough,
			previewRows-len(recent), previewBytes-size,
		)
		if err != nil {
			return nil, err
		}
		slices.Reverse(recent)
		return append(sealedEvents, recent...), nil
	}
	slices.Reverse(recent)
	return recent, nil
}

func sendHistoryBaseline(ctx context.Context, spool *historyBaselineSpool, send func(domain.SessionHistoryPage) error) error {
	reader, err := spool.Reader()
	if err != nil {
		return err
	}
	decoder := gob.NewDecoder(reader)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var page domain.SessionHistoryPage
		err := decoder.Decode(&page)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		// Gob omits empty slices. The queue baseline uses an empty
		// attachment list for rows without attachments.
		for i := range page.Queue {
			if page.Queue[i].Attachments == nil {
				page.Queue[i].Attachments = []domain.AttachmentRef{}
			}
		}
		if err := send(page); err != nil {
			return err
		}
	}
}

func (s *Store) readHistoryEventPage(
	ctx context.Context,
	sessionID string,
	afterSeq, tip int64,
	opts domain.SessionHistoryOpts,
	dropEmptyThinking bool,
	openThinking map[string]bool,
) (events []domain.StreamEvent, nextSeq int64, rawScanned int, err error) {
	tx, err := s.historyReaders.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, afterSeq, 0, err
	}
	defer func() { _ = tx.Rollback() }()

	secrets, err := s.loadSecretProjectionTx(ctx, db.New(tx), sessionID, true)
	if err != nil {
		return nil, afterSeq, 0, err
	}

	comp := newHistoryEventCompactor(opts, dropEmptyThinking, openThinking)
	rawCursor := afterSeq

	for rawCursor < tip && rawScanned < historyPageMaxRawRows && !comp.full() {
		limit := min(historyScanBatchRows, historyPageMaxRawRows-rawScanned)
		batchRows, hitLimit, scanErr := scanHistoryEventBatch(ctx, tx, secrets, sessionID, rawCursor, tip, limit, comp, &rawCursor, &rawScanned)
		if scanErr != nil {
			return nil, afterSeq, rawScanned, scanErr
		}
		if batchRows == 0 || hitLimit {
			break
		}
	}
	if rawScanned == 0 {
		return nil, afterSeq, 0, nil
	}
	out, err := comp.build()
	if err != nil {
		return nil, afterSeq, rawScanned, err
	}
	return out, rawCursor, rawScanned, nil
}

func scanHistoryEventBatch(
	ctx context.Context,
	tx *sql.Tx,
	secrets secretProjectionState,
	sessionID string,
	afterSeq, tip int64,
	limit int,
	comp *historyEventCompactor,
	rawCursor *int64,
	rawScanned *int,
) (batchRows int, hitLimit bool, err error) {
	rows, err := tx.QueryContext(ctx, historyEventsSQL, sessionID, afterSeq, tip, limit)
	if err != nil {
		return 0, false, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()

	for rows.Next() {
		event, scanErr := scanHistoryEvent(rows, secrets)
		if scanErr != nil {
			return batchRows, false, scanErr
		}
		if !comp.tryAdd(event) {
			return batchRows, true, rows.Err()
		}
		batchRows++
		*rawCursor = event.Seq
		*rawScanned++
		if comp.full() {
			return batchRows, true, rows.Err()
		}
	}
	return batchRows, false, rows.Err()
}

func estimateStreamEventBytes(ev domain.StreamEvent) int {
	return len(ev.PayloadJSON) + len(ev.SessionID) + len(ev.StreamID) + len(ev.TurnID) + 128
}

// ReadToolCallEventsAfter returns sanitized tool_call stream events for sessionID with seq > afterSeq.
func (s *Store) ReadToolCallEventsAfter(ctx context.Context, sessionID string, afterSeq int64) ([]domain.StreamEvent, error) {
	tx, err := s.readers.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	secrets, err := s.loadSecretProjectionTx(ctx, db.New(tx), sessionID, true)
	if err != nil {
		return nil, err
	}
	compactedThrough, err := getCompactedThroughSeqTx(ctx, tx, sessionID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	// Sealed history chunks fold tool-call updates backwards onto their first-seen
	// seq; a mid-history cursor preceding compacted_through_seq must scan from 0
	// so callers do not miss completions folded onto earlier slots.
	if afterSeq > 0 && afterSeq < compactedThrough {
		afterSeq = 0
	}
	var events []domain.StreamEvent
	if err := s.iterateSessionEventsTx(ctx, tx, secrets, sessionID, afterSeq, 0, true, func(ev domain.StreamEvent) (bool, error) {
		if ev.Kind == domain.StreamEventKindToolCall {
			events = append(events, ev)
		}
		return true, nil
	}); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return events, nil
}

// GetToolCallDetails reads and merges all secret-redacted tool_call events for a
// single (sessionID, streamID, turnID, toolCallID) tuple across sealed tool-body
// chunks and any uncompacted stream_events tail so deferred history rows can be
// hydrated on demand.
func (s *Store) GetToolCallDetails(ctx context.Context, sessionID, streamID, turnID, toolCallID string) (domain.ToolCallDetails, error) {
	sessionID = strings.TrimSpace(sessionID)
	streamID = strings.TrimSpace(streamID)
	toolCallID = strings.TrimSpace(toolCallID)
	if sessionID == "" {
		return domain.ToolCallDetails{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if streamID == "" {
		return domain.ToolCallDetails{}, fmt.Errorf("%w: streamId is required", domain.ErrBadRequest)
	}
	if toolCallID == "" {
		return domain.ToolCallDetails{}, fmt.Errorf("%w: toolCallId is required", domain.ErrBadRequest)
	}

	tx, err := s.readers.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return domain.ToolCallDetails{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ?`, sessionID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ToolCallDetails{}, fmt.Errorf("session %q: %w", sessionID, domain.ErrNotFound)
		}
		return domain.ToolCallDetails{}, err
	}

	secrets, err := s.loadSecretProjectionTx(ctx, db.New(tx), sessionID, false)
	if err != nil {
		return domain.ToolCallDetails{}, err
	}

	var (
		merged       domain.ToolCallEventPayload
		outputPruned bool
		found        bool
	)
	if body, ok, err := lookupToolBodyInChunksTx(ctx, tx, sessionID, streamID, turnID, toolCallID); err != nil {
		return domain.ToolCallDetails{}, err
	} else if ok {
		merged = domain.ToolCallEventPayload{
			ToolCallID:      body.ToolCallID,
			Category:        body.Category,
			Status:          body.Status,
			Summary:         body.Summary,
			RawArguments:    body.RawArguments,
			Output:          body.Output,
			OutputTruncated: body.OutputTruncated,
			Error:           body.Error,
			SecretFile:      body.SecretFile,
		}
		outputPruned = body.OutputPruned
		found = true
	}

	rows, err := tx.QueryContext(ctx, toolCallDetailsSQL, sessionID, streamID, turnID, toolCallID)
	if err != nil {
		return domain.ToolCallDetails{}, err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		event, scanErr := scanHistoryEvent(rows, secrets)
		if scanErr != nil {
			return domain.ToolCallDetails{}, scanErr
		}
		var p domain.ToolCallEventPayload
		if err := json.Unmarshal(event.PayloadJSON, &p); err != nil {
			continue
		}
		if p.ToolCallID != toolCallID {
			continue
		}
		if !found {
			merged = p
			found = true
		} else {
			if p.Output != "" {
				outputPruned = false
			}
			mergeToolCallPayload(&merged, &p)
		}
	}
	if err := rows.Err(); err != nil {
		return domain.ToolCallDetails{}, err
	}
	if !found {
		return domain.ToolCallDetails{}, fmt.Errorf("tool call %q: %w", toolCallID, domain.ErrNotFound)
	}
	if secrets.isToolCallSecret(streamID, turnID, merged) {
		return domain.ToolCallDetails{
			ToolCallID: toolCallID,
			SecretFile: merged.SecretFile,
		}, nil
	}
	return domain.ToolCallDetails{
		ToolCallID:      toolCallID,
		Summary:         merged.Summary,
		RawArguments:    merged.RawArguments,
		Output:          merged.Output,
		OutputTruncated: merged.OutputTruncated,
		OutputPruned:    outputPruned,
		Error:           merged.Error,
		SecretFile:      merged.SecretFile,
	}, nil
}

func estimateStreamBytes(st domain.Stream) int {
	return len(st.ID) + len(st.SessionID) + len(st.Title) + len(st.Harness) + len(st.ModelID) + len(st.TargetNodeID) + len(st.TargetSessionID) + 192
}

func estimateQueuedMessageBytes(qm domain.QueuedMessage) int {
	return len(qm.Text) + len(qm.ID) + len(qm.Attachments)*160 + len(qm.SecretFiles)*128 + 192
}

func estimateDialogBytes(d domain.Dialog) int {
	return len(d.SchemaJSON) + len(d.PayloadJSON) + len(d.AnswerJSON) + len(d.RequestID) + 256
}

func estimateProjectBytes(p domain.ProjectRef) int {
	return len(p.Name) + len(p.CanonicalPath) + len(p.AgentKitTaskRef) + 160
}

// Scan SQLite rows incrementally, allowing one large record to occupy a page
// by itself. Store each page before scanning the next.
func streamHistoryRows[T any](ctx context.Context, tx *sql.Tx, query string, args []any, scan func(*sql.Rows) (T, error), sizeOf func(T) int, write func([]T) error) (err error) {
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
		itemSize := sizeOf(item)
		if len(page) > 0 && (size+itemSize > historyPageTarget || len(page) == historyPageRows) {
			if err := write(page); err != nil {
				return err
			}
			page = nil
			size = 0
		}
		page = append(page, item)
		size += itemSize
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(page) > 0 {
		return write(page)
	}
	return nil
}

// These queries stream the snapshot collections using the normal snapshot sort
// order. The stream event seq is global, so a session's entries may have gaps.
const (
	historyStreamsSQL = `SELECT id, session_id, parent_stream_id, parent_tool_call_id, role,
		title, harness, model_id, status, started_at, finished_at,
		target_node_id, target_session_id, has_pending_dialog, wake_delivered_turn_id,
		thinking_level, active_activity_json FROM streams
		WHERE session_id = ? ORDER BY started_at, id`
	historyQueueSQL = `SELECT id, session_id, position, intake_command_id, version,
		text, attachments_json, secret_files_json, origin, state, created_at, updated_at FROM queued_messages
		WHERE session_id = ? ORDER BY position, created_at, id`
	historyDialogsSQL = `SELECT request_id, session_id, stream_id, kind, schema_json, payload_json,
		state, answer_json, created_at, resolved_at FROM dialogs
		WHERE session_id = ? ORDER BY created_at, request_id`
	historyProjectsSQL = `SELECT name, canonical_path, kind, agent_kit_task_ref, added_at
		FROM session_projects WHERE session_id = ? ORDER BY added_at, name`
	historyEventTipSQL = `SELECT MAX(
		COALESCE((SELECT MIN(compacted_through_seq, ?2) FROM sessions WHERE id = ?1), 0),
		COALESCE((SELECT MAX(seq) FROM stream_events WHERE session_id = ?1 AND seq <= ?2), 0)
	)`
	historyEventsSQL = `SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at
		FROM stream_events WHERE session_id = ? AND seq > ? AND seq <= ? ORDER BY seq LIMIT ?`
	toolCallDetailsSQL = `SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at
		FROM stream_events WHERE session_id = ? AND stream_id = ? AND turn_id = ? AND kind = 'tool_call'
		AND json_extract(payload_json, '$.toolCallId') = ? ORDER BY seq`
)

func scanHistoryStream(rows *sql.Rows, secrets secretProjectionState) (domain.Stream, error) {
	var r db.Stream
	if err := rows.Scan(&r.ID, &r.SessionID, &r.ParentStreamID, &r.ParentToolCallID, &r.Role,
		&r.Title, &r.Harness, &r.ModelID, &r.Status, &r.StartedAt, &r.FinishedAt,
		&r.TargetNodeID, &r.TargetSessionID, &r.HasPendingDialog, &r.WakeDeliveredTurnID,
		&r.ThinkingLevel, &r.ActiveActivityJson); err != nil {
		return domain.Stream{}, err
	}
	st, err := streamFromRow(r)
	if err != nil {
		return domain.Stream{}, err
	}
	return secrets.sanitizeStream(st), nil
}

func scanHistoryQueue(rows *sql.Rows) (domain.QueuedMessage, error) {
	var r db.QueuedMessage
	if err := rows.Scan(&r.ID, &r.SessionID, &r.Position, &r.IntakeCommandID, &r.Version,
		&r.Text, &r.AttachmentsJson, &r.SecretFilesJson, &r.Origin, &r.State, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return domain.QueuedMessage{}, err
	}
	return queuedMessageFromRow(r)
}

func scanHistoryDialog(rows *sql.Rows, secrets secretProjectionState) (domain.Dialog, error) {
	var r db.Dialog
	if err := rows.Scan(&r.RequestID, &r.SessionID, &r.StreamID, &r.Kind, &r.SchemaJson, &r.PayloadJson,
		&r.State, &r.AnswerJson, &r.CreatedAt, &r.ResolvedAt); err != nil {
		return domain.Dialog{}, err
	}
	return dialogFromRow(r, secrets)
}

func scanHistoryProject(rows *sql.Rows) (domain.ProjectRef, error) {
	var r db.ListSessionProjectsRow
	if err := rows.Scan(&r.Name, &r.CanonicalPath, &r.Kind, &r.AgentKitTaskRef, &r.AddedAt); err != nil {
		return domain.ProjectRef{}, err
	}
	return projectFromRow(r)
}

func scanHistoryEvent(rows *sql.Rows, secrets secretProjectionState) (domain.StreamEvent, error) {
	var r db.StreamEvent
	if err := rows.Scan(&r.Seq, &r.SessionID, &r.StreamID, &r.TurnID, &r.Kind, &r.PayloadJson, &r.CreatedAt); err != nil {
		return domain.StreamEvent{}, err
	}
	return streamEventFromRow(r, secrets)
}
