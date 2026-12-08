package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func (s *Store) UpsertStream(ctx context.Context, st domain.Stream) (*domain.StreamEvent, error) {
	var event *domain.StreamEvent
	err := s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		if _, err := q.GetSessionActiveLaunch(ctx, st.SessionID); err != nil {
			return mapSQLiteErr(err, "upsert stream session lookup")
		}

		streamID := resolveStreamID(st.SessionID, st.ID)
		role := st.Role
		if role == "" {
			if streamID == rootStreamID(st.SessionID) {
				role = domain.StreamRoleRoot
			} else {
				role = domain.StreamRoleSubagent
			}
		}
		status := st.Status
		if status == "" {
			status = domain.StreamStatusRunning
		}
		startedAt := st.StartedAt
		if startedAt.IsZero() {
			startedAt = s.now()
		}

		parentID := st.ParentStreamID
		if parentID != "" {
			parentID = resolveStreamID(st.SessionID, parentID)
		}
		title := st.Title
		if role == domain.StreamRoleSubagent && streamID != rootStreamID(st.SessionID) {
			sanitized, err := s.sanitizeStreamForWriteTx(ctx, q, domain.Stream{
				ID:        streamID,
				SessionID: st.SessionID,
				Role:      role,
				Title:     title,
			})
			if err != nil {
				return err
			}
			title = sanitized.Title
		}
		row, err := q.UpsertStream(ctx, db.UpsertStreamParams{
			ID:               streamID,
			SessionID:        st.SessionID,
			ParentStreamID:   parentID,
			ParentToolCallID: st.ParentToolCallID,
			Role:             string(role),
			Title:            title,
			Harness:          st.Harness,
			ModelID:          st.ModelID,
			Status:           string(status),
			StartedAt:        formatTime(startedAt),
			FinishedAt:       ptrTimeToNull(st.FinishedAt),
		})
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return mapSQLiteErr(err, "upsert stream")
		}
		if role != domain.StreamRoleSubagent {
			return nil
		}
		storedEvent, err := s.appendStreamLifecycleTx(ctx, q, row, s.now())
		if err != nil {
			return err
		}
		event = &storedEvent
		return nil
	})
	if err != nil {
		return nil, err
	}
	return event, nil
}

func (s *Store) appendStreamLifecycleTx(ctx context.Context, q *db.Queries, row db.Stream, now time.Time) (domain.StreamEvent, error) {
	stream, err := streamFromRow(row)
	if err != nil {
		return domain.StreamEvent{}, err
	}
	stream, err = s.sanitizeStreamTx(ctx, q, stream)
	if err != nil {
		return domain.StreamEvent{}, err
	}
	payload := domain.StreamLifecycleEventPayload{Kind: domain.StreamEventKindStream, Stream: stream}
	return s.appendEventTx(ctx, q, row.SessionID, row.ID, "", domain.StreamEventKindStream, payload, now)
}

func (s *Store) appendSubagentInterruptionTx(ctx context.Context, q *db.Queries, row db.Stream, errorCode string, now time.Time) ([]domain.StreamEvent, error) {
	turnID, err := q.GetLatestSubagentTurnToInterrupt(ctx, db.GetLatestSubagentTurnToInterruptParams{
		SessionID: row.SessionID, StreamID: row.ID,
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("load latest turn for interrupted subagent stream %q: %w", row.ID, err)
	}
	return s.appendInterruptedSubagentTx(ctx, q, row, turnID, errorCode, now)
}

func (s *Store) appendInterruptedSubagentTx(ctx context.Context, q *db.Queries, row db.Stream, turnID, errorCode string, now time.Time) ([]domain.StreamEvent, error) {
	var events []domain.StreamEvent
	if turnID != "" {
		event, err := s.appendEventTx(ctx, q, row.SessionID, row.ID, turnID, domain.StreamEventKindTurn, domain.TurnEventPayload{
			Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusInterrupted, ErrorCode: errorCode,
		}, now)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	event, err := s.appendStreamLifecycleTx(ctx, q, row, now)
	if err != nil {
		return nil, err
	}
	return append(events, event), nil
}

// Older drivers wrote a turn before updating its stream in a second commit.
// Only repair a mismatch when no newer stream lifecycle supersedes that turn.
func (s *Store) repairSubagentTurnsTx(ctx context.Context, q *db.Queries, now time.Time) (int, error) {
	turns, err := q.ListSubagentTurnsAheadOfLifecycle(ctx)
	if err != nil {
		return 0, fmt.Errorf("list subagent turns ahead of lifecycle: %w", err)
	}
	for _, turn := range turns {
		status := domain.TurnStatus(turn.Status).SubagentStreamStatus()
		if status == domain.StreamStatusRunning {
			row, err := updateSubagentStatusTx(ctx, q, turn.SessionID, turn.StreamID, domain.StreamStatusInterrupted, now)
			if err != nil {
				return 0, err
			}
			if _, err := s.appendInterruptedSubagentTx(ctx, q, row, turn.TurnID, "process_restarted", now); err != nil {
				return 0, err
			}
			continue
		}
		finishedAt, err := parseTime(turn.CreatedAt)
		if err != nil {
			return 0, fmt.Errorf("parse subagent turn %d time: %w", turn.Seq, err)
		}
		row, err := updateSubagentStatusTx(ctx, q, turn.SessionID, turn.StreamID, status, finishedAt)
		if err != nil {
			return 0, err
		}
		if _, err := s.appendStreamLifecycleTx(ctx, q, row, now); err != nil {
			return 0, err
		}
	}
	return len(turns), nil
}

func updateSubagentStatusTx(ctx context.Context, q *db.Queries, sessionID, streamID string, status domain.StreamStatus, at time.Time) (db.Stream, error) {
	var finishedAt *time.Time
	if status != domain.StreamStatusRunning {
		finishedAt = &at
	}
	row, err := q.UpdateSubagentStreamStatus(ctx, db.UpdateSubagentStreamStatusParams{
		SessionID: sessionID, ID: streamID, Status: string(status), FinishedAt: ptrTimeToNull(finishedAt),
	})
	return row, mapSQLiteErr(err, "update subagent status")
}

func (s *Store) applySubagentTurnTx(ctx context.Context, q *db.Queries, event domain.StreamEvent) (*domain.StreamEvent, error) {
	if event.Kind != domain.StreamEventKindTurn || event.StreamID == rootStreamID(event.SessionID) || event.TurnID == "" {
		return nil, nil
	}
	var payload domain.TurnEventPayload
	if err := json.Unmarshal(event.PayloadJSON, &payload); err != nil || payload.DeliveryAttemptID != "" || payload.DeliveryEvidence != "" {
		return nil, nil
	}
	status := payload.Status.SubagentStreamStatus()
	if status == "" {
		return nil, nil
	}
	current, err := q.GetSubagentStreamStatus(ctx, db.GetSubagentStreamStatusParams{SessionID: event.SessionID, ID: event.StreamID})
	if err != nil {
		return nil, mapSQLiteErr(err, "get subagent status")
	}
	if domain.StreamStatus(current) == status {
		return nil, nil
	}
	row, err := updateSubagentStatusTx(ctx, q, event.SessionID, event.StreamID, status, event.CreatedAt)
	if err != nil {
		return nil, err
	}
	lifecycle, err := s.appendStreamLifecycleTx(ctx, q, row, event.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &lifecycle, nil
}

func (s *Store) AppendEvents(
	ctx context.Context,
	sessionID string,
	events []domain.NewStreamEvent,
) ([]domain.StreamEvent, error) {
	if len(events) == 0 {
		return []domain.StreamEvent{}, nil
	}

	out := make([]domain.StreamEvent, 0, len(events))
	var (
		sessionFound bool
		absentInTx   secretToolCallKey
		flushedKeys  []secretToolCallKey
	)
	err := s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		out = out[:0]
		sessionFound = false
		absentInTx = secretToolCallKey{}
		flushedKeys = flushedKeys[:0]
		if _, err := q.GetSessionActiveLaunch(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "append events session lookup")
		}
		sessionFound = true

		if slices.ContainsFunc(events, func(event domain.NewStreamEvent) bool {
			return (event.Kind == domain.StreamEventKindToolCall || event.Kind == domain.StreamEventKindDialog) && !event.SecretMarkExistingOnly
		}) {
			if err := s.proveVolatileSecretAddressesTx(ctx, q, sessionID); err != nil {
				return err
			}
		}

		batchSecrets := collectBatchSecretKeys(sessionID, events)
		now := s.now()
		for _, ne := range events {
			resolvedStream := resolveStreamID(sessionID, ne.StreamID)
			createdAt := ne.CreatedAt
			if createdAt.IsZero() {
				createdAt = now
			}
			if len(ne.SecretUncertainTargets) > 0 {
				ev, err := s.applyUncertainSecretMarkTx(ctx, tx, q, sessionID, ne, createdAt)
				if err != nil {
					return err
				}
				if ev != nil {
					out = append(out, *ev)
				}
				continue
			}
			if ne.SecretMarkExistingOnly {
				key := secretToolCallKey{
					streamID:   resolvedStream,
					turnID:     ne.TurnID,
					toolCallID: ne.SecretToolCallID,
				}
				ev, err := s.applyExistingSecretMarkTx(ctx, q, sessionID, resolvedStream, ne, createdAt)
				if errors.Is(err, domain.ErrNotFound) {
					absentInTx = key
				}
				if err != nil {
					return err
				}
				if ev != nil {
					out = append(out, *ev)
				}
				continue
			}
			skip, err := prepareTurnEventForAppendTx(ctx, q, sessionID, resolvedStream, ne)
			if err != nil {
				return err
			}
			if skip {
				continue
			}
			evTurnID, evPayload, secretID, newlyMarked, err := s.prepareEventForWriteTx(ctx, q, sessionID, resolvedStream, ne, batchSecrets)
			if err != nil {
				return err
			}
			ev, err := s.appendEventWithSecretMetaTx(ctx, q, sessionID, resolvedStream, evTurnID, ne.Kind, evPayload, createdAt, secretID, -1)
			if err != nil {
				return err
			}
			ev.SecretMarkRecorded = newlyMarked
			out = append(out, ev)
			lifecycle, err := s.applySubagentTurnTx(ctx, q, ev)
			if err != nil {
				return err
			}
			if lifecycle != nil {
				out = append(out, *lifecycle)
			}
			if isTerminalRootTurnEvent(sessionID, ev) {
				flushed, flushedSeq, err := s.flushVolatileSecretsTx(ctx, q, sessionID, createdAt)
				if err != nil {
					return err
				}
				flushedKeys = append(flushedKeys, flushed...)
				hasRunningSubagents, err := q.HasRunningSubagentStreams(ctx, sessionID)
				if err != nil {
					return fmt.Errorf("check running subagents at turn boundary: %w", err)
				}
				if hasRunningSubagents == 0 {
					safeSeq := max(ev.Seq, flushedSeq)
					if err := q.AdvanceRuntimeLeaseSafeThroughSeq(ctx, db.AdvanceRuntimeLeaseSafeThroughSeqParams{
						SafeThroughSeq: safeSeq,
						SessionID:      sessionID,
					}); err != nil {
						return mapSQLiteErr(err, "advance runtime lease safe_through_seq")
					}
				}
			}
		}
		if len(out) == 0 {
			return nil
		}

		return mapSQLiteErr(q.TouchSessionUpdatedAt(ctx, db.TouchSessionUpdatedAtParams{
			UpdatedAt: formatTime(now),
			ID:        sessionID,
		}), "touch session updated_at")
	})
	if err != nil {
		if !errors.Is(err, domain.ErrNotFound) || sessionFound {
			s.recordFailedSecretMarks(sessionID, events, absentInTx)
		}
		return nil, err
	}
	s.clearVolatileSecretToolCalls(sessionID, events)
	s.clearVolatileSecretKeys(sessionID, flushedKeys)
	return out, nil
}

func (s *Store) ReadSessionSnapshot(ctx context.Context, sessionID string) (domain.SessionSnapshot, error) {
	var snap domain.SessionSnapshot

	err := s.withReaderTx(ctx, func(q *db.Queries) error {
		meta, err := q.GetNodeMeta(ctx)
		if err != nil {
			return fmt.Errorf("get node meta: %w", err)
		}

		sess, err := getSessionTx(ctx, q, sessionID)
		if err != nil {
			return err
		}

		secrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, true)
		if err != nil {
			return err
		}

		streamRows, err := q.ListStreamsBySession(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("list streams: %w", err)
		}
		streams := make([]domain.Stream, 0, len(streamRows))
		for _, r := range streamRows {
			st, err := streamFromRow(r)
			if err != nil {
				return err
			}
			streams = append(streams, secrets.sanitizeStream(st))
		}

		eventRows, err := q.ListStreamEventsBySession(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("list stream events: %w", err)
		}
		events := make([]domain.StreamEvent, 0, len(eventRows))
		for _, r := range eventRows {
			ev, err := streamEventFromRow(r, secrets)
			if err != nil {
				return err
			}
			events = append(events, ev)
		}

		queueRows, err := q.ListQueuedMessagesBySession(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("list queued messages: %w", err)
		}
		queue := make([]domain.QueuedMessage, 0, len(queueRows))
		for _, r := range queueRows {
			qm, err := queuedMessageFromRow(r)
			if err != nil {
				return err
			}
			queue = append(queue, qm)
		}

		dialogRows, err := q.ListDialogsBySession(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("list dialogs: %w", err)
		}
		dialogs := make([]domain.Dialog, 0, len(dialogRows))
		for _, r := range dialogRows {
			dlg, err := dialogFromRow(r, secrets)
			if err != nil {
				return err
			}
			dialogs = append(dialogs, dlg)
		}

		projectRows, err := q.ListSessionProjects(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("list session projects: %w", err)
		}
		projects := make([]domain.ProjectRef, 0, len(projectRows))
		for _, r := range projectRows {
			p, err := projectFromRow(r)
			if err != nil {
				return err
			}
			projects = append(projects, p)
		}

		seq := meta.LastSeq
		if len(events) > 0 && events[len(events)-1].Seq > seq {
			seq = events[len(events)-1].Seq
		}

		snap = domain.SessionSnapshot{
			NodeID:                 meta.NodeID,
			NodeEpoch:              meta.NodeEpoch,
			Seq:                    seq,
			Session:                sess,
			Streams:                streams,
			Events:                 events,
			Queue:                  queue,
			Dialogs:                dialogs,
			Projects:               projects,
			SandboxRestartRequired: sess.SandboxRestartRequired,
		}
		return nil
	})
	return snap, err
}

func (s *Store) ReadEventsAfter(
	ctx context.Context,
	sessionID string,
	afterSeq int64,
	limit int,
) ([]domain.StreamEvent, bool, error) {
	var (
		events  []domain.StreamEvent
		hasMore bool
	)

	err := s.withReaderTx(ctx, func(q *db.Queries) error {
		if _, err := q.GetSessionActiveLaunch(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "read events after session lookup")
		}

		secrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, true)
		if err != nil {
			return err
		}
		if limit > 0 && secrets.requiresBaseline(afterSeq) {
			// A secret mark may have retroactively redacted events at or before
			// afterSeq, so bounded cursor replay must force an authoritative snapshot.
			hasMore = true
			return nil
		}

		var (
			rows []db.StreamEvent
		)
		if limit > 0 {
			rows, err = q.ListStreamEventsAfterLimit(ctx, db.ListStreamEventsAfterLimitParams{
				SessionID: sessionID,
				Seq:       afterSeq,
				Limit:     int64(limit) + 1,
			})
		} else {
			rows, err = q.ListStreamEventsAfter(ctx, db.ListStreamEventsAfterParams{
				SessionID: sessionID,
				Seq:       afterSeq,
			})
		}
		if err != nil {
			return fmt.Errorf("list stream events after %d: %w", afterSeq, err)
		}

		if limit > 0 && len(rows) > limit {
			hasMore = true
			rows = rows[:limit]
		}

		events = make([]domain.StreamEvent, 0, len(rows))
		for _, r := range rows {
			ev, err := streamEventFromRow(r, secrets)
			if err != nil {
				return err
			}
			events = append(events, ev)
		}
		return nil
	})
	return events, hasMore, err
}

func streamFromRow(r db.Stream) (domain.Stream, error) {
	startedAt, err := parseTime(r.StartedAt)
	if err != nil {
		return domain.Stream{}, fmt.Errorf("parse stream started_at: %w", err)
	}
	finishedAt, err := nullTimeToPtr(r.FinishedAt)
	if err != nil {
		return domain.Stream{}, fmt.Errorf("parse stream finished_at: %w", err)
	}
	return domain.Stream{
		ID:               r.ID,
		SessionID:        r.SessionID,
		ParentStreamID:   r.ParentStreamID,
		ParentToolCallID: r.ParentToolCallID,
		Role:             domain.StreamRole(r.Role),
		Title:            r.Title,
		Harness:          r.Harness,
		ModelID:          r.ModelID,
		Status:           domain.StreamStatus(r.Status),
		StartedAt:        startedAt,
		FinishedAt:       finishedAt,
	}, nil
}

func isTerminalRootTurnEvent(sessionID string, ev domain.StreamEvent) bool {
	if ev.Kind != domain.StreamEventKindTurn || ev.StreamID != rootStreamID(sessionID) {
		return false
	}
	var payload domain.TurnEventPayload
	if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
		return false
	}
	if payload.DeliveryAttemptID != "" || payload.DeliveryEvidence != "" || payload.DeliveryState != "" {
		return false
	}
	switch payload.Status {
	case domain.TurnStatusCompleted, domain.TurnStatusInterrupted, domain.TurnStatusFailed, domain.TurnStatusUncertain:
		return true
	default:
		return false
	}
}

func streamEventFromRow(r db.StreamEvent, secrets secretProjectionState) (domain.StreamEvent, error) {
	createdAt, err := parseTime(r.CreatedAt)
	if err != nil {
		return domain.StreamEvent{}, fmt.Errorf("parse stream_event created_at: %w", err)
	}
	kind := domain.StreamEventKind(r.Kind)
	payload, err := redactStreamEventPayloadIfSecret(r.Seq, r.StreamID, r.TurnID, kind, json.RawMessage(r.PayloadJson), secrets)
	if err != nil {
		return domain.StreamEvent{}, err
	}
	return domain.StreamEvent{
		Seq:         r.Seq,
		SessionID:   r.SessionID,
		StreamID:    r.StreamID,
		TurnID:      r.TurnID,
		Kind:        kind,
		PayloadJSON: payload,
		CreatedAt:   createdAt,
	}, nil
}

func redactStreamEventPayloadIfSecret(
	seq int64,
	streamID, turnID string,
	kind domain.StreamEventKind,
	raw json.RawMessage,
	secrets secretProjectionState,
) (json.RawMessage, error) {
	switch kind {
	case domain.StreamEventKindDialog:
		seqUncertain := secrets.isSeqUncertain(seq)
		if len(secrets.keys) == 0 && len(secrets.uncertainKeys) == 0 && len(secrets.uncertainDialogIDs) == 0 && !seqUncertain && !domain.MayContainSecretMarkerBytes(raw) {
			return raw, nil
		}
		var payload domain.DialogEventPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			return raw, nil
		}
		redaction := secrets.dialogRedaction(
			seq, streamID, payload.Dialog.RequestID,
			payload.Dialog.PayloadJSON, payload.Dialog.SchemaJSON, payload.Dialog.AnswerJSON,
		)
		if !redaction.isRedacted() {
			return raw, nil
		}
		payload.Dialog = redactDialogWithReason(payload.Dialog, redaction)
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("marshal redacted dialog event: %w", err)
		}
		return encoded, nil
	case domain.StreamEventKindToolCall:
		seqUncertain := secrets.isSeqUncertain(seq)
		if len(secrets.keys) == 0 && len(secrets.uncertainKeys) == 0 && !seqUncertain && !domain.MayContainSecretMarkerBytes(raw) {
			return raw, nil
		}
		var payload domain.ToolCallEventPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			return raw, nil
		}
		redaction := secrets.toolCallRedaction(seq, streamID, turnID, payload)
		if !redaction.isRedacted() {
			return raw, nil
		}
		return marshalRedactedToolCallPayload(payload, redaction)
	case domain.StreamEventKindStream:
		if len(secrets.secretChildStreams) == 0 {
			return raw, nil
		}
		var payload domain.StreamLifecycleEventPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			return raw, nil
		}
		sanitized := secrets.sanitizeStream(payload.Stream)
		if sanitized.Title == payload.Stream.Title {
			return raw, nil
		}
		payload.Stream = sanitized
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("marshal redacted stream lifecycle event: %w", err)
		}
		return encoded, nil
	case domain.StreamEventKindSession:
		return stripInternalSessionSecretMeta(raw), nil
	default:
		return raw, nil
	}
}
