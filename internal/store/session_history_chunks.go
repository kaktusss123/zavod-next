package store

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const (
	// historyChunkFormatVersionFlate is the legacy migration-31 raw-flate chunk format.
	historyChunkFormatVersionFlate = 1
	// historyChunkFormatVersion is the current authoritative zstd chunk format.
	historyChunkFormatVersion = 2

	// historyChunkMinRawRows and historyChunkMinRawBytes avoid write amplification
	// for tiny active sessions whose raw tail scans in sub-millisecond time.
	historyChunkMinRawRows  = 256
	historyChunkMinRawBytes = 64 << 10

	// Trailing chunks below these thresholds are coalesced with newly arriving
	// events by decoding the existing chunk so live multi-turn sessions stay dense
	// even after raw stream_events have been pruned.
	historyChunkCoalesceEvents  = historyPageRows / 2
	historyChunkCoalesceRawRows = historyPageMaxRawRows / 2
	historyChunkCoalesceBytes   = 128 << 10

	historyChunkFlagNormalized byte = 1 << 0
)

type persistedHistoryChunk struct {
	chunkSeq         int64
	fromSeq          int64
	formatVersion    int
	secretVersion    int64
	eventCount       int
	rawRowCount      int
	openThinkingJSON string
	payload          []byte
}

func (st secretProjectionState) fingerprint() int64 {
	if len(st.keys) == 0 && len(st.secretChildStreams) == 0 && st.invalidateThroughSeq == 0 {
		return 0
	}
	h := fnv.New64a()
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], uint64(st.invalidateThroughSeq))
	_, _ = h.Write(buf[:])

	keys := make([]secretToolCallKey, 0, len(st.keys))
	for k := range st.keys {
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
	for _, k := range keys {
		_, _ = h.Write([]byte(k.streamID))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(k.turnID))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(k.toolCallID))
		_, _ = h.Write([]byte{1})
	}

	children := make([]string, 0, len(st.secretChildStreams))
	for id := range st.secretChildStreams {
		children = append(children, id)
	}
	slices.Sort(children)
	for _, id := range children {
		_, _ = h.Write([]byte(id))
		_, _ = h.Write([]byte{2})
	}

	sum := int64(h.Sum64())
	if sum == 0 {
		return 1
	}
	return sum
}

func encodeOpenThinkingJSON(open map[string]bool) string {
	if len(open) == 0 {
		return "{}"
	}
	active := make([]string, 0, len(open))
	for id, isOpen := range open {
		if isOpen {
			active = append(active, id)
		}
	}
	if len(active) == 0 {
		return "{}"
	}
	slices.Sort(active)
	raw, err := json.Marshal(active)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func decodeOpenThinkingJSON(raw string, dst map[string]bool) error {
	clear(dst)
	if raw == "" || raw == "{}" || raw == "[]" {
		return nil
	}
	var active []string
	if err := json.Unmarshal([]byte(raw), &active); err != nil {
		return err
	}
	for _, id := range active {
		if id != "" {
			dst[id] = true
		}
	}
	return nil
}

func encodeHistoryChunkEvents(events []domain.StreamEvent) ([]byte, error) {
	if len(events) == 0 {
		// Return non-nil empty slice so SQLite binds a 0-byte BLOB instead of NULL.
		return []byte{}, nil
	}
	estSize := 16
	for _, ev := range events {
		estSize += 48 + len(ev.StreamID) + len(ev.TurnID) + len(ev.Kind) + len(ev.PayloadJSON)
	}
	raw := make([]byte, 0, estSize)
	raw = binary.AppendUvarint(raw, uint64(len(events)))
	for _, ev := range events {
		raw = binary.AppendVarint(raw, ev.Seq)
		raw = binary.AppendVarint(raw, ev.CreatedAt.UTC().UnixNano())
		raw = appendLengthPrefixedString(raw, ev.StreamID)
		raw = appendLengthPrefixedString(raw, ev.TurnID)
		raw = appendLengthPrefixedString(raw, string(ev.Kind))
		var flags byte
		if ev.NormalizedPayload {
			flags |= historyChunkFlagNormalized
		}
		raw = append(raw, flags)
		raw = binary.AppendUvarint(raw, uint64(len(ev.PayloadJSON)))
		raw = append(raw, ev.PayloadJSON...)
	}
	return zstdCompress(raw)
}

func decodeHistoryChunkEvents(sessionID string, formatVersion int, compressed []byte) ([]domain.StreamEvent, error) {
	if len(compressed) == 0 {
		if formatVersion != historyChunkFormatVersionFlate && formatVersion != historyChunkFormatVersion {
			return nil, fmt.Errorf("unsupported history chunk format version: %d", formatVersion)
		}
		return nil, nil
	}
	var (
		raw []byte
		err error
	)
	switch formatVersion {
	case historyChunkFormatVersionFlate:
		raw, err = flateDecompress(compressed)
	case historyChunkFormatVersion:
		raw, err = zstdDecompress(compressed)
	default:
		return nil, fmt.Errorf("unsupported history chunk format version: %d", formatVersion)
	}
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}

	pos := 0
	count, n := binary.Uvarint(raw[pos:])
	if n <= 0 {
		return nil, errors.New("invalid history chunk event count")
	}
	pos += n
	if count > uint64(historyPageRows*4) {
		return nil, fmt.Errorf("history chunk event count out of range: %d", count)
	}

	events := make([]domain.StreamEvent, int(count))
	for i := range events {
		seq, n := binary.Varint(raw[pos:])
		if n <= 0 {
			return nil, errors.New("invalid history chunk seq")
		}
		pos += n

		nanos, n := binary.Varint(raw[pos:])
		if n <= 0 {
			return nil, errors.New("invalid history chunk timestamp")
		}
		pos += n

		streamID, nextPos, err := readLengthPrefixedString(raw, pos)
		if err != nil {
			return nil, err
		}
		pos = nextPos

		turnID, nextPos, err := readLengthPrefixedString(raw, pos)
		if err != nil {
			return nil, err
		}
		pos = nextPos

		kind, nextPos, err := readLengthPrefixedString(raw, pos)
		if err != nil {
			return nil, err
		}
		pos = nextPos

		if pos >= len(raw) {
			return nil, errors.New("truncated history chunk flags")
		}
		flags := raw[pos]
		pos++

		payloadLen, n := binary.Uvarint(raw[pos:])
		if n <= 0 || payloadLen > uint64(len(raw)-pos-n) {
			return nil, errors.New("invalid history chunk payload length")
		}
		pos += n
		payload := raw[pos : pos+int(payloadLen)]
		pos += int(payloadLen)

		events[i] = domain.StreamEvent{
			Seq:               seq,
			SessionID:         sessionID,
			StreamID:          streamID,
			TurnID:            turnID,
			Kind:              domain.StreamEventKind(kind),
			PayloadJSON:       json.RawMessage(payload),
			CreatedAt:         time.Unix(0, nanos).UTC(),
			NormalizedPayload: flags&historyChunkFlagNormalized != 0,
		}
	}
	if pos != len(raw) {
		return nil, errors.New("trailing bytes in history chunk payload")
	}
	return events, nil
}

func appendLengthPrefixedString(dst []byte, s string) []byte {
	dst = binary.AppendUvarint(dst, uint64(len(s)))
	return append(dst, s...)
}

func readLengthPrefixedString(raw []byte, pos int) (string, int, error) {
	length, n := binary.Uvarint(raw[pos:])
	if n <= 0 || length > uint64(len(raw)-pos-n) {
		return "", pos, errors.New("invalid history chunk string length")
	}
	pos += n
	end := pos + int(length)
	return string(raw[pos:end]), end, nil
}

const (
	historyNextChunkSQL = `SELECT chunk_seq, from_seq, format_version, secret_version, open_thinking_json, payload_flate
		FROM session_history_chunks
		WHERE session_id = ? AND chunk_seq > ? AND chunk_seq <= ?
		ORDER BY chunk_seq ASC LIMIT 1`

	historyChunkHeadersSQL = `SELECT chunk_seq, from_seq, format_version, secret_version, event_count, raw_row_count, length(payload_flate), open_thinking_json
		FROM session_history_chunks
		WHERE session_id = ?
		ORDER BY chunk_seq ASC`

	historyRawTailStatsSQL = `SELECT COUNT(*), COALESCE(SUM(length(CAST(payload_json AS BLOB))), 0)
		FROM stream_events WHERE session_id = ? AND seq > ? AND seq <= ?`

	historyUncompactedSessionsSQL = `SELECT s.id
		FROM sessions s
		WHERE s.deleted_at IS NULL
		  AND s.status IN ('idle', 'interrupted', 'error')
		  AND COALESCE((SELECT MAX(se.seq) FROM stream_events se WHERE se.session_id = s.id), 0) > s.compacted_through_seq
		  AND (
		      (s.archived_at IS NOT NULL AND s.archived_at <> '')
		      OR (s.compacted_through_seq = 0 AND EXISTS (SELECT 1 FROM session_history_chunks c WHERE c.session_id = s.id))
		      OR EXISTS (SELECT 1 FROM stream_events se WHERE se.session_id = s.id AND se.seq > s.compacted_through_seq LIMIT 1 OFFSET ?1)
		      OR COALESCE((SELECT SUM(length(CAST(se.payload_json AS BLOB))) FROM stream_events se WHERE se.session_id = s.id AND se.seq > s.compacted_through_seq), 0) >= ?2
		  )
		ORDER BY s.updated_at DESC`

	deleteSessionHistoryChunksSQL = `DELETE FROM session_history_chunks WHERE session_id = ?`
	insertSessionHistoryChunkSQL  = `INSERT OR REPLACE INTO session_history_chunks (
		session_id, chunk_seq, from_seq, format_version, secret_version,
		event_count, raw_row_count, open_thinking_json, payload_flate
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`

	insertToolBodyChunkSQL = `INSERT OR REPLACE INTO session_tool_body_chunks (
		session_id, block_seq, from_seq, format_version, tier, key_hashes, payload_zstd
	) VALUES (?, ?, ?, ?, ?, ?, ?)`
)

func isSupportedHistoryChunkFormat(v int) bool {
	return v == historyChunkFormatVersionFlate || v == historyChunkFormatVersion
}

func isSessionQuiescentTx(ctx context.Context, tx *sql.Tx, sessionID string) (bool, error) {
	var quiescent int
	err := tx.QueryRowContext(ctx, `
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM sessions s
    WHERE s.id = ?1
      AND s.deleted_at IS NULL
      AND s.status IN ('idle', 'interrupted', 'error')
      AND NOT EXISTS (
          SELECT 1 FROM streams st
          WHERE st.session_id = s.id AND st.role = 'subagent' AND st.status = 'running'
      )
      AND NOT EXISTS (
          SELECT 1 FROM dialogs d
          WHERE d.session_id = s.id AND d.state IN ('pending', 'answering')
      )
      AND NOT EXISTS (
          SELECT 1 FROM delivery_attempts da
          WHERE da.session_id = s.id AND da.state = 'dispatching'
      )
      AND (
          EXISTS (SELECT 1 FROM session_result_projections rp WHERE rp.session_id = s.id)
          OR NOT EXISTS (
              SELECT 1 FROM stream_events se
              WHERE se.session_id = s.id
                AND se.stream_id = s.id || ':root'
                AND se.kind IN ('message', 'thinking', 'tool_call', 'turn')
          )
      )
) THEN 1 ELSE 0 END`, sessionID).Scan(&quiescent)
	if err != nil {
		return false, err
	}
	return quiescent != 0, nil
}

func (s *Store) beginHistoryRead(sessionID string) {
	s.sealCommitMu.Lock()
	if s.activeHistoryReads == nil {
		s.activeHistoryReads = make(map[string]int)
	}
	s.activeHistoryReads[sessionID]++
	s.sealCommitMu.Unlock()
}

func (s *Store) endHistoryRead(sessionID string) {
	s.sealCommitMu.Lock()
	if n := s.activeHistoryReads[sessionID]; n <= 1 {
		delete(s.activeHistoryReads, sessionID)
	} else {
		s.activeHistoryReads[sessionID] = n - 1
		s.sealCommitMu.Unlock()
		return
	}
	shouldReschedule := false
	if _, ok := s.deferredCompact[sessionID]; ok {
		delete(s.deferredCompact, sessionID)
		shouldReschedule = true
	}
	s.sealCommitMu.Unlock()
	if shouldReschedule {
		s.scheduleHistoryCompaction(sessionID)
	}
}

func (s *Store) isHistoryReadActiveOrDefer(sessionID string) bool {
	s.sealCommitMu.Lock()
	active := s.isHistoryReadActiveOrDeferLocked(sessionID)
	s.sealCommitMu.Unlock()
	return active
}

func (s *Store) isHistoryReadActiveOrDeferLocked(sessionID string) bool {
	if s.activeHistoryReads[sessionID] > 0 {
		if s.deferredCompact == nil {
			s.deferredCompact = make(map[string]struct{})
		}
		s.deferredCompact[sessionID] = struct{}{}
		return true
	}
	return false
}

// withSealCommitTxSQL commits a maintenance write transaction atomically with
// respect to ReadSessionHistory reader registration, aborting and deferring
// compaction if a paginated history reader became active for sessionID.
func (s *Store) withSealCommitTxSQL(
	ctx context.Context,
	sessionID string,
	fn func(tx *sql.Tx, q *db.Queries) (bool, error),
) (bool, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin write tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	changed, err := fn(tx, db.New(tx))
	if err != nil || !changed {
		return false, err
	}

	s.sealCommitMu.Lock()
	if s.isHistoryReadActiveOrDeferLocked(sessionID) {
		s.sealCommitMu.Unlock()
		return false, nil
	}
	err = tx.Commit()
	s.sealCommitMu.Unlock()
	if err != nil {
		return false, fmt.Errorf("commit write tx: %w", err)
	}
	return true, nil
}

func getCompactedThroughSeqTx(ctx context.Context, tx *sql.Tx, sessionID string) (int64, error) {
	var seq int64
	if err := tx.QueryRowContext(ctx, `SELECT compacted_through_seq FROM sessions WHERE id = ?`, sessionID).Scan(&seq); err != nil {
		return 0, mapSQLiteErr(err, "get compacted_through_seq")
	}
	return seq, nil
}

// readPersistedHistoryChunk loads one contiguous persisted chunk starting at
// fromSeq. For authoritative sealed chunks (chunk_seq <= compactedThroughSeq),
// format/decode corruption returns an error instead of silently skipping pruned
// history. For unsealed legacy cache chunks, mismatches return ok=false so the
// caller falls back seamlessly to raw stream_events scanning.
func (s *Store) readPersistedHistoryChunk(
	ctx context.Context,
	sessionID string,
	fromSeq, tip, compactedThroughSeq, secretVersion int64,
	hydrateBodies bool,
	openThinking map[string]bool,
) (events []domain.StreamEvent, nextSeq int64, ok bool, err error) {
	tx, err := s.historyReaders.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fromSeq, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var (
		chunkSeq         int64
		storedFromSeq    int64
		formatVersion    int
		storedSecretVer  int64
		openThinkingJSON string
		payloadBlob      []byte
	)
	err = tx.QueryRowContext(ctx, historyNextChunkSQL, sessionID, fromSeq, tip).Scan(
		&chunkSeq, &storedFromSeq, &formatVersion, &storedSecretVer, &openThinkingJSON, &payloadBlob,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fromSeq, false, nil
	}
	if err != nil {
		return nil, fromSeq, false, err
	}

	sealed := chunkSeq <= compactedThroughSeq
	if !isSupportedHistoryChunkFormat(formatVersion) {
		if sealed {
			return nil, fromSeq, false, fmt.Errorf("sealed history chunk seq=%d has unsupported format_version %d", chunkSeq, formatVersion)
		}
		return nil, fromSeq, false, nil
	}
	if storedFromSeq != fromSeq {
		if sealed {
			return nil, fromSeq, false, fmt.Errorf("sealed history chunk gap at seq=%d (from_seq=%d, want %d)", chunkSeq, storedFromSeq, fromSeq)
		}
		return nil, fromSeq, false, nil
	}
	if !sealed && storedSecretVer != secretVersion {
		return nil, fromSeq, false, nil
	}

	nextOpen := make(map[string]bool, len(openThinking))
	if err := decodeOpenThinkingJSON(openThinkingJSON, nextOpen); err != nil {
		if sealed {
			return nil, fromSeq, false, fmt.Errorf("decode sealed chunk open_thinking_json: %w", err)
		}
		return nil, fromSeq, false, nil
	}
	decoded, err := decodeHistoryChunkEvents(sessionID, formatVersion, payloadBlob)
	if err != nil {
		if sealed {
			return nil, fromSeq, false, fmt.Errorf("decode sealed history chunk seq=%d: %w", chunkSeq, err)
		}
		return nil, fromSeq, false, nil
	}
	var secrets secretProjectionState
	needSecrets := sealed && (storedSecretVer != secretVersion || hydrateBodies)
	if needSecrets {
		secrets, err = s.loadSecretProjectionTx(ctx, db.New(tx), sessionID, true)
		if err != nil {
			return nil, fromSeq, false, err
		}
	}
	if sealed && storedSecretVer != secretVersion {
		if err := redactEventSliceInPlace(decoded, secrets); err != nil {
			return nil, fromSeq, false, err
		}
	}
	if hydrateBodies && len(decoded) > 0 {
		var keys []historyToolKey
		for i := range decoded {
			if decoded[i].Kind != domain.StreamEventKindToolCall {
				continue
			}
			var tc domain.ToolCallEventPayload
			if json.Unmarshal(decoded[i].PayloadJSON, &tc) == nil && tc.DetailsDeferred && tc.ToolCallID != "" {
				keys = append(keys, historyToolKey{
					streamID:   decoded[i].StreamID,
					turnID:     decoded[i].TurnID,
					toolCallID: tc.ToolCallID,
				})
			}
		}
		if len(keys) > 0 {
			bodies, err := loadToolBodiesForKeysTx(ctx, tx, sessionID, keys)
			if err != nil {
				return nil, fromSeq, false, err
			}
			if len(bodies) > 0 {
				for i := range decoded {
					if decoded[i].Kind != domain.StreamEventKindToolCall {
						continue
					}
					hydrated, hErr := hydrateToolCallEvent(decoded[i], bodies, secrets)
					if hErr != nil {
						return nil, fromSeq, false, hErr
					}
					decoded[i] = hydrated
				}
			}
		}
	}
	clear(openThinking)
	maps.Copy(openThinking, nextOpen)
	return decoded, chunkSeq, true, nil
}

func redactEventSliceInPlace(events []domain.StreamEvent, secrets secretProjectionState) error {
	for i := range events {
		ev := &events[i]
		redacted, err := redactStreamEventPayloadIfSecret(ev.StreamID, ev.TurnID, ev.Kind, ev.PayloadJSON, secrets)
		if err != nil {
			return err
		}
		if !bytes.Equal(redacted, ev.PayloadJSON) {
			ev.PayloadJSON = redacted
			ev.NormalizedPayload = false
		}
	}
	return nil
}

// iterateSessionEventsTx streams committed events for sessionID with seq > afterSeq
// (and <= tip when tip > 0) in monotonic seq ASC order across authoritative sealed
// chunks (<= compacted_through_seq) followed by uncompacted raw stream_events.
func (s *Store) iterateSessionEventsTx(
	ctx context.Context,
	tx *sql.Tx,
	secrets secretProjectionState,
	sessionID string,
	afterSeq, tip int64,
	hydrateToolBodies bool,
	fn func(domain.StreamEvent) (bool, error),
) error {
	compactedThrough, err := getCompactedThroughSeqTx(ctx, tx, sessionID)
	if err != nil {
		return err
	}
	rawAfter := afterSeq
	if compactedThrough > afterSeq {
		var bodies map[historyToolKey]toolBodyRecord
		if hydrateToolBodies {
			bodies, err = loadToolBodiesMapTx(ctx, tx, sessionID, afterSeq)
			if err != nil {
				return err
			}
		}

		chunkRows, err := tx.QueryContext(ctx, `
SELECT chunk_seq, format_version, secret_version, payload_flate
FROM session_history_chunks
WHERE session_id = ? AND chunk_seq > ? AND chunk_seq <= ?
ORDER BY chunk_seq ASC`, sessionID, afterSeq, compactedThrough)
		if err != nil {
			return err
		}
		type rawChunk struct {
			chunkSeq   int64
			formatVer  int
			secretVer  int64
			payloadRaw []byte
		}
		var chunks []rawChunk
		for chunkRows.Next() {
			var c rawChunk
			if scanErr := chunkRows.Scan(&c.chunkSeq, &c.formatVer, &c.secretVer, &c.payloadRaw); scanErr != nil {
				_ = chunkRows.Close()
				return scanErr
			}
			chunks = append(chunks, c)
		}
		if err := chunkRows.Err(); err != nil {
			_ = chunkRows.Close()
			return err
		}
		if err := chunkRows.Close(); err != nil {
			return err
		}

		secretFP := secrets.fingerprint()
		for _, ch := range chunks {
			events, err := decodeHistoryChunkEvents(sessionID, ch.formatVer, ch.payloadRaw)
			if err != nil {
				return err
			}
			if ch.secretVer != secretFP {
				if err := redactEventSliceInPlace(events, secrets); err != nil {
					return err
				}
			}
			for _, ev := range events {
				if ev.Seq <= afterSeq {
					continue
				}
				if tip > 0 && ev.Seq > tip {
					return nil
				}
				if hydrateToolBodies && len(bodies) > 0 {
					ev, err = hydrateToolCallEvent(ev, bodies, secrets)
					if err != nil {
						return err
					}
				}
				keepGoing, err := fn(ev)
				if err != nil || !keepGoing {
					return err
				}
			}
		}
		rawAfter = compactedThrough
	}

	if tip > 0 && rawAfter >= tip {
		return nil
	}

	var rows *sql.Rows
	if tip > 0 {
		rows, err = tx.QueryContext(ctx, `
SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at
FROM stream_events
WHERE session_id = ? AND seq > ? AND seq <= ?
ORDER BY seq ASC`, sessionID, rawAfter, tip)
	} else {
		rows, err = tx.QueryContext(ctx, `
SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at
FROM stream_events
WHERE session_id = ? AND seq > ?
ORDER BY seq ASC`, sessionID, rawAfter)
	}
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		ev, err := scanHistoryEvent(rows, secrets)
		if err != nil {
			return err
		}
		keepGoing, err := fn(ev)
		if err != nil || !keepGoing {
			return err
		}
	}
	return rows.Err()
}

// readSealedPreviewEventsTx returns up to previewRows trailing root-stream events
// from sealed chunks when the session has enough total events to benefit from a
// fast initial preview and raw stream_events has been pruned.
func readSealedPreviewEventsTx(
	ctx context.Context,
	tx *sql.Tx,
	secrets secretProjectionState,
	sessionID string,
	afterSeq, tip, compactedThrough int64,
	previewRows, previewBytes int,
) ([]domain.StreamEvent, error) {
	if compactedThrough <= afterSeq || previewRows <= 0 || previewBytes <= 0 {
		return nil, nil
	}

	rootID := rootStreamID(sessionID)
	rows, err := tx.QueryContext(ctx, `
SELECT format_version, secret_version, payload_flate
FROM session_history_chunks
WHERE session_id = ? AND chunk_seq > ? AND chunk_seq <= ?
ORDER BY chunk_seq DESC`, sessionID, afterSeq, compactedThrough)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	secretFP := secrets.fingerprint()
	var recent []domain.StreamEvent
	size := 0
	for rows.Next() {
		var (
			fmtVer  int
			secVer  int64
			payload []byte
		)
		if scanErr := rows.Scan(&fmtVer, &secVer, &payload); scanErr != nil {
			return nil, scanErr
		}
		events, err := decodeHistoryChunkEvents(sessionID, fmtVer, payload)
		if err != nil {
			return nil, err
		}
		if secVer != secretFP {
			if err := redactEventSliceInPlace(events, secrets); err != nil {
				return nil, err
			}
		}
		for i := len(events) - 1; i >= 0; i-- {
			ev := events[i]
			if ev.Seq <= afterSeq || ev.Seq > tip || ev.StreamID != rootID {
				continue
			}
			evSize := estimateStreamEventBytes(ev)
			if len(recent) >= previewRows || (len(recent) > 0 && size+evSize > previewBytes) {
				slices.Reverse(recent)
				return recent, nil
			}
			size += evSize
			recent = append(recent, ev)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(recent)
	return recent, nil
}

func readLatestSealedRootPlanTx(ctx context.Context, tx *sql.Tx, sessionID string) (*domain.PlanEventPayload, error) {
	compactedThrough, err := getCompactedThroughSeqTx(ctx, tx, sessionID)
	if err != nil || compactedThrough == 0 {
		return nil, err
	}
	rootID := rootStreamID(sessionID)
	rows, err := tx.QueryContext(ctx, `
SELECT format_version, payload_flate
FROM session_history_chunks
WHERE session_id = ? AND chunk_seq <= ?
ORDER BY chunk_seq DESC`, sessionID, compactedThrough)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			fmtVer  int
			payload []byte
		)
		if scanErr := rows.Scan(&fmtVer, &payload); scanErr != nil {
			return nil, scanErr
		}
		events, err := decodeHistoryChunkEvents(sessionID, fmtVer, payload)
		if err != nil {
			return nil, err
		}
		for i := len(events) - 1; i >= 0; i-- {
			ev := events[i]
			if ev.StreamID != rootID || ev.Kind != domain.StreamEventKindPlan {
				continue
			}
			if domain.HasSecretMarkerJSON(ev.PayloadJSON) {
				continue
			}
			var p domain.PlanEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				continue
			}
			if len(p.Entries) > 0 {
				return &p, nil
			}
		}
	}
	return nil, rows.Err()
}

func hasSealedSessionOrQueueEventsAfterTx(ctx context.Context, tx *sql.Tx, sessionID string, afterSeq int64) (bool, error) {
	compactedThrough, err := getCompactedThroughSeqTx(ctx, tx, sessionID)
	if err != nil || compactedThrough <= afterSeq {
		return false, err
	}
	rows, err := tx.QueryContext(ctx, `
SELECT format_version, payload_flate
FROM session_history_chunks
WHERE session_id = ? AND chunk_seq > ? AND chunk_seq <= ?
ORDER BY chunk_seq ASC`, sessionID, afterSeq, compactedThrough)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			fmtVer  int
			payload []byte
		)
		if scanErr := rows.Scan(&fmtVer, &payload); scanErr != nil {
			return false, scanErr
		}
		events, err := decodeHistoryChunkEvents(sessionID, fmtVer, payload)
		if err != nil {
			return false, err
		}
		for _, ev := range events {
			if ev.Seq > afterSeq && (ev.Kind == domain.StreamEventKindSession || ev.Kind == domain.StreamEventKindQueue) {
				return true, nil
			}
		}
	}
	return false, rows.Err()
}

// redactSecretToolCallsInSealedChunksTx redacts sealed history and tool-body
// chunks in place when a late secret mark arrives after stream_events pruning.
func (s *Store) redactSecretToolCallsInSealedChunksTx(
	ctx context.Context,
	tx *sql.Tx,
	q *db.Queries,
	sessionID string,
) error {
	compactedThrough, err := getCompactedThroughSeqTx(ctx, tx, sessionID)
	if err != nil || compactedThrough == 0 {
		return err
	}
	secrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, true)
	if err != nil {
		return err
	}

	// 1. Decode sealed chunks and discover any secret child stream links that
	// were already pruned out of raw stream_events before redacting in place.
	type chunkRow struct {
		chunkSeq int64
		fmtVer   int
		secVer   int64
		payload  []byte
		events   []domain.StreamEvent
	}
	rows, err := tx.QueryContext(ctx, `
SELECT chunk_seq, format_version, secret_version, payload_flate
FROM session_history_chunks
WHERE session_id = ? AND chunk_seq <= ?
ORDER BY chunk_seq ASC`, sessionID, compactedThrough)
	if err != nil {
		return err
	}
	var chunks []chunkRow
	for rows.Next() {
		var r chunkRow
		if scanErr := rows.Scan(&r.chunkSeq, &r.fmtVer, &r.secVer, &r.payload); scanErr != nil {
			_ = rows.Close()
			return scanErr
		}
		chunks = append(chunks, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	for i := range chunks {
		events, err := decodeHistoryChunkEvents(sessionID, chunks[i].fmtVer, chunks[i].payload)
		if err != nil {
			return err
		}
		chunks[i].events = events
		for _, ev := range events {
			if ev.Kind != domain.StreamEventKindToolCall {
				continue
			}
			var tc domain.ToolCallEventPayload
			if json.Unmarshal(ev.PayloadJSON, &tc) != nil || tc.ChildStreamID == "" {
				continue
			}
			if !secrets.isToolCallSecret(ev.StreamID, ev.TurnID, tc) {
				continue
			}
			if err := q.InsertSessionSecretChildStream(ctx, db.InsertSessionSecretChildStreamParams{
				SessionID:     sessionID,
				ChildStreamID: tc.ChildStreamID,
			}); err != nil {
				return mapSQLiteErr(err, "record secret child stream from sealed chunk")
			}
			if secrets.secretChildStreams == nil {
				secrets.secretChildStreams = make(map[string]struct{})
			}
			secrets.secretChildStreams[tc.ChildStreamID] = struct{}{}
		}
	}
	secretFP := secrets.fingerprint()

	for _, ch := range chunks {
		if ch.secVer == secretFP {
			continue
		}
		events := ch.events
		modified := false
		for i := range events {
			ev := &events[i]
			redacted, err := redactStreamEventPayloadIfSecret(ev.StreamID, ev.TurnID, ev.Kind, ev.PayloadJSON, secrets)
			if err != nil {
				return err
			}
			if !bytes.Equal(redacted, ev.PayloadJSON) {
				ev.PayloadJSON = redacted
				ev.NormalizedPayload = false
				modified = true
			}
		}
		if modified {
			reencoded, err := encodeHistoryChunkEvents(events)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
UPDATE session_history_chunks
SET format_version = ?, secret_version = ?, payload_flate = ?
WHERE session_id = ? AND chunk_seq = ?`,
				historyChunkFormatVersion, secretFP, reencoded, sessionID, ch.chunkSeq,
			); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `
UPDATE session_history_chunks
SET secret_version = ?
WHERE session_id = ? AND chunk_seq = ?`,
				secretFP, sessionID, ch.chunkSeq,
			); err != nil {
				return err
			}
		}
	}

	// 2. Scrub any newly marked secret tool calls from session_tool_body_chunks.
	if len(secrets.keys) == 0 {
		return nil
	}
	targetHashes := make([]uint64, 0, len(secrets.keys))
	for k := range secrets.keys {
		targetHashes = append(targetHashes, toolBodyKeyHash(k.streamID, k.turnID, k.toolCallID))
	}
	type bodyRow struct {
		blockSeq int64
		fmtVer   int
		hashes   []byte
	}
	bRows, err := tx.QueryContext(ctx, `
SELECT block_seq, format_version, key_hashes
FROM session_tool_body_chunks
WHERE session_id = ?
ORDER BY block_seq ASC`, sessionID)
	if err != nil {
		return err
	}
	var matchingBlocks []bodyRow
	for bRows.Next() {
		var r bodyRow
		if scanErr := bRows.Scan(&r.blockSeq, &r.fmtVer, &r.hashes); scanErr != nil {
			_ = bRows.Close()
			return scanErr
		}
		for _, h := range targetHashes {
			if keyHashesContain(r.hashes, h) {
				matchingBlocks = append(matchingBlocks, r)
				break
			}
		}
	}
	if err := bRows.Err(); err != nil {
		_ = bRows.Close()
		return err
	}
	if err := bRows.Close(); err != nil {
		return err
	}

	for _, blk := range matchingBlocks {
		var payload []byte
		if err := tx.QueryRowContext(ctx, `
SELECT payload_zstd FROM session_tool_body_chunks WHERE session_id = ? AND block_seq = ?`,
			sessionID, blk.blockSeq,
		).Scan(&payload); err != nil {
			return err
		}
		records, err := decodeToolBodyBlock(blk.fmtVer, payload)
		if err != nil {
			return err
		}
		modified := false
		for i := range records {
			r := &records[i]
			if secrets.keys.contains(r.StreamID, r.TurnID, r.ToolCallID) {
				if r.Summary != "" || r.RawArguments != "" || r.Output != "" || r.Error != "" || r.OutputTruncated {
					*r = redactToolBodyRecord(*r)
					modified = true
				}
			}
		}
		if !modified {
			continue
		}
		hashes, reencoded, err := encodeToolBodyBlock(records)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE session_tool_body_chunks
SET format_version = ?, key_hashes = ?, payload_zstd = ?
WHERE session_id = ? AND block_seq = ?`,
			toolBodyChunkFormatVersion, hashes, reencoded, sessionID, blk.blockSeq,
		); err != nil {
			return err
		}
	}
	return nil
}

type compactionPlan struct {
	tip                 int64
	compactedThroughSeq int64
	secretVer           int64
	isArchived          bool
	hasLegacyUnsealed   bool
	rawTailRows         int
	rawTailBytes        int64

	// History chunk coalescing state.
	replaceAllChunks     bool
	afterHistoryChunkSeq int64
	coalesceChunkFromSeq int64
	coalesceChunkRawRows int
	coalesceChunkEvents  []domain.StreamEvent
	openThinking         map[string]bool

	// Tool body block coalescing state.
	replaceAllBodies    bool
	afterBodyBlockSeq   int64
	coalesceBodyFromSeq int64
	coalesceBodyRecords []toolBodyRecord
}

// CompactSessionHistory seals settled raw stream_events for a quiescent session
// into authoritative zstd-compressed session_history_chunks and
// session_tool_body_chunks and prunes the sealed rows from stream_events.
// Returns the number of history chunks written.
func (s *Store) CompactSessionHistory(ctx context.Context, sessionID string) (int, error) {
	if s.isHistoryReadActiveOrDefer(sessionID) {
		return 0, nil
	}
	plan, eligible, err := s.inspectHistoryCompactionState(ctx, sessionID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return 0, nil
		}
		return 0, err
	}
	if !eligible {
		return 0, nil
	}

	opts := domain.SessionHistoryOpts{DeferToolBodies: true}
	openThinking := make(map[string]bool, len(plan.openThinking))
	maps.Copy(openThinking, plan.openThinking)

	bodiesByKey := make(map[historyToolKey]*toolBodyRecord, len(plan.coalesceBodyRecords))
	for i := range plan.coalesceBodyRecords {
		r := plan.coalesceBodyRecords[i]
		cp := r
		bodiesByKey[r.key()] = &cp
	}

	var (
		builtHistory []persistedHistoryChunk
		newBodies    bool
		next         = plan.compactedThroughSeq
		prepend      = plan.coalesceChunkEvents
		prependFrom  = plan.coalesceChunkFromSeq
		prependRaw   = plan.coalesceChunkRawRows
	)

	for next < plan.tip || len(prepend) > 0 {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		chunkFrom := next
		if len(prepend) > 0 {
			chunkFrom = prependFrom
		}
		events, nextSeq, rawScanned, consumedPrepend, collectedBodies, err := s.readHistoryEventPageForSeal(
			ctx, sessionID, next, plan.tip, opts, openThinking, prepend,
		)
		if err != nil {
			return 0, err
		}
		if rawScanned == 0 && consumedPrepend == 0 {
			return 0, nil
		}
		for k, rec := range collectedBodies {
			newBodies = true
			if existing, ok := bodiesByKey[k]; ok {
				mergeToolBodyRecord(existing, rec)
			} else {
				cp := *rec
				bodiesByKey[k] = &cp
			}
		}
		totalRaw := rawScanned
		if consumedPrepend > 0 {
			totalRaw += prependRaw
			prepend = prepend[consumedPrepend:]
			prependRaw = 0
		}
		chunkSeq := nextSeq
		if len(prepend) > 0 && len(events) > 0 {
			chunkSeq = events[len(events)-1].Seq
			prependFrom = chunkSeq
		}
		compressed, err := encodeHistoryChunkEvents(events)
		if err != nil {
			return 0, err
		}
		builtHistory = append(builtHistory, persistedHistoryChunk{
			chunkSeq:         chunkSeq,
			fromSeq:          chunkFrom,
			formatVersion:    historyChunkFormatVersion,
			secretVersion:    plan.secretVer,
			eventCount:       len(events),
			rawRowCount:      totalRaw,
			openThinkingJSON: encodeOpenThinkingJSON(openThinking),
			payload:          compressed,
		})
		next = nextSeq
	}
	if len(builtHistory) == 0 {
		return 0, nil
	}

	var builtBodies []persistedToolBodyChunk
	if newBodies || (plan.replaceAllBodies && len(bodiesByKey) > 0) {
		records := make([]toolBodyRecord, 0, len(bodiesByKey))
		for _, rec := range bodiesByKey {
			records = append(records, *rec)
		}
		var err error
		builtBodies, err = packToolBodyChunks(records, plan.coalesceBodyFromSeq, toolBodyTierLossless)
		if err != nil {
			return 0, err
		}
	}

	committed, pruned, err := s.commitSealedHistoryChunks(ctx, sessionID, plan, builtHistory, builtBodies)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return 0, nil
		}
		return 0, err
	}
	if !committed {
		return 0, nil
	}
	if pruned {
		s.noteRowsPruned()
	}
	return len(builtHistory), nil
}

func (s *Store) inspectHistoryCompactionState(
	ctx context.Context,
	sessionID string,
) (compactionPlan, bool, error) {
	tx, err := s.historyReaders.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return compactionPlan{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	q := db.New(tx)
	meta, err := q.GetNodeMeta(ctx)
	if err != nil {
		return compactionPlan{}, false, err
	}
	var (
		compactedThrough int64
		archivedAt       sql.NullString
	)
	if err := tx.QueryRowContext(ctx, `
SELECT compacted_through_seq, archived_at
FROM sessions
WHERE id = ? AND deleted_at IS NULL`, sessionID).Scan(&compactedThrough, &archivedAt); err != nil {
		return compactionPlan{}, false, mapSQLiteErr(err, "compact session lookup")
	}

	quiescent, err := isSessionQuiescentTx(ctx, tx, sessionID)
	if err != nil {
		return compactionPlan{}, false, err
	}
	if !quiescent {
		return compactionPlan{}, false, nil
	}

	secrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, true)
	if err != nil {
		return compactionPlan{}, false, err
	}

	var sealTip int64
	if err := tx.QueryRowContext(ctx, `
SELECT COALESCE((SELECT seq FROM stream_events WHERE session_id = ? AND seq <= ? ORDER BY seq DESC LIMIT 1), 0)`,
		sessionID, meta.LastSeq,
	).Scan(&sealTip); err != nil {
		return compactionPlan{}, false, err
	}
	if sealTip <= compactedThrough {
		return compactionPlan{}, false, nil
	}

	var (
		rawTailRows  int
		rawTailBytes int64
	)
	if err := tx.QueryRowContext(ctx, historyRawTailStatsSQL, sessionID, compactedThrough, sealTip).Scan(&rawTailRows, &rawTailBytes); err != nil {
		return compactionPlan{}, false, err
	}
	if rawTailRows == 0 {
		return compactionPlan{}, false, nil
	}

	plan := compactionPlan{
		tip:                 sealTip,
		compactedThroughSeq: compactedThrough,
		secretVer:           secrets.fingerprint(),
		isArchived:          archivedAt.Valid && archivedAt.String != "",
		rawTailRows:         rawTailRows,
		rawTailBytes:        rawTailBytes,
		openThinking:        make(map[string]bool),
	}

	// Inspect existing history chunks.
	rows, err := tx.QueryContext(ctx, historyChunkHeadersSQL, sessionID)
	if err != nil {
		return compactionPlan{}, false, err
	}
	type hdr struct {
		chunkSeq   int64
		fromSeq    int64
		fmtVer     int
		secVer     int64
		eventCount int
		rawCount   int
		blobBytes  int
		openJSON   string
	}
	var headers []hdr
	for rows.Next() {
		var h hdr
		if scanErr := rows.Scan(&h.chunkSeq, &h.fromSeq, &h.fmtVer, &h.secVer, &h.eventCount, &h.rawCount, &h.blobBytes, &h.openJSON); scanErr != nil {
			_ = rows.Close()
			return compactionPlan{}, false, scanErr
		}
		headers = append(headers, h)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return compactionPlan{}, false, err
	}
	if err := rows.Close(); err != nil {
		return compactionPlan{}, false, err
	}

	if compactedThrough == 0 {
		// Unsealed session (including legacy migration-31 v1 cache chunks):
		// rebuild cleanly from raw stream_events into sealed v2 + tool bodies.
		plan.hasLegacyUnsealed = len(headers) > 0
		plan.replaceAllChunks = true
		plan.replaceAllBodies = true
		plan.afterHistoryChunkSeq = 0
		plan.afterBodyBlockSeq = 0
		plan.coalesceBodyFromSeq = 0
	} else {
		// Authoritative sealed prefix exists up to compactedThrough.
		// Locate the sealed chunk ending at compactedThrough.
		var sealedHeaders []hdr
		for _, h := range headers {
			if h.chunkSeq <= compactedThrough {
				sealedHeaders = append(sealedHeaders, h)
			}
		}
		if len(sealedHeaders) == 0 || sealedHeaders[len(sealedHeaders)-1].chunkSeq != compactedThrough {
			return compactionPlan{}, false, fmt.Errorf("inconsistent sealed history chunks for session %q at compacted_through_seq=%d", sessionID, compactedThrough)
		}
		last := sealedHeaders[len(sealedHeaders)-1]
		plan.afterHistoryChunkSeq = compactedThrough

		canCoalesceHistory := last.eventCount < historyChunkCoalesceEvents &&
			last.rawCount < historyChunkCoalesceRawRows &&
			last.blobBytes < historyChunkCoalesceBytes &&
			isSupportedHistoryChunkFormat(last.fmtVer)

		if canCoalesceHistory {
			var payload []byte
			if err := tx.QueryRowContext(ctx, `
SELECT payload_flate FROM session_history_chunks WHERE session_id = ? AND chunk_seq = ?`,
				sessionID, last.chunkSeq,
			).Scan(&payload); err != nil {
				return compactionPlan{}, false, err
			}
			prevEvents, err := decodeHistoryChunkEvents(sessionID, last.fmtVer, payload)
			if err != nil {
				return compactionPlan{}, false, err
			}
			if last.secVer != plan.secretVer {
				if err := redactEventSliceInPlace(prevEvents, secrets); err != nil {
					return compactionPlan{}, false, err
				}
			}
			prevEstBytes := 0
			for _, ev := range prevEvents {
				prevEstBytes += estimateStreamEventBytes(ev)
			}
			if prevEstBytes < historyPageTarget/2 {
				plan.coalesceChunkEvents = prevEvents
				plan.coalesceChunkFromSeq = last.fromSeq
				plan.coalesceChunkRawRows = last.rawCount
				if len(sealedHeaders) >= 2 {
					prev := sealedHeaders[len(sealedHeaders)-2]
					plan.afterHistoryChunkSeq = prev.chunkSeq
					if err := decodeOpenThinkingJSON(prev.openJSON, plan.openThinking); err != nil {
						return compactionPlan{}, false, err
					}
				} else {
					plan.afterHistoryChunkSeq = 0
				}
			} else if err := decodeOpenThinkingJSON(last.openJSON, plan.openThinking); err != nil {
				return compactionPlan{}, false, err
			}
		} else if err := decodeOpenThinkingJSON(last.openJSON, plan.openThinking); err != nil {
			return compactionPlan{}, false, err
		}

		// Inspect trailing tool-body block for coalescing.
		var (
			lastBodySeq   int64
			lastBodyFrom  int64
			lastBodyFmt   int
			lastBodyTier  int
			lastBodyBytes int
		)
		err = tx.QueryRowContext(ctx, `
SELECT block_seq, from_seq, format_version, tier, length(payload_zstd)
FROM session_tool_body_chunks
WHERE session_id = ?
ORDER BY block_seq DESC LIMIT 1`, sessionID).Scan(
			&lastBodySeq, &lastBodyFrom, &lastBodyFmt, &lastBodyTier, &lastBodyBytes,
		)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			plan.afterBodyBlockSeq = 0
			plan.coalesceBodyFromSeq = compactedThrough
		case err != nil:
			return compactionPlan{}, false, err
		default:
			plan.afterBodyBlockSeq = lastBodySeq
			plan.coalesceBodyFromSeq = lastBodySeq
			if lastBodyTier == toolBodyTierLossless && lastBodyBytes < historyChunkCoalesceBytes {
				var payload []byte
				if err := tx.QueryRowContext(ctx, `
SELECT payload_zstd FROM session_tool_body_chunks WHERE session_id = ? AND block_seq = ?`,
					sessionID, lastBodySeq,
				).Scan(&payload); err != nil {
					return compactionPlan{}, false, err
				}
				recs, err := decodeToolBodyBlock(lastBodyFmt, payload)
				if err != nil {
					return compactionPlan{}, false, err
				}
				estBytes := 0
				for _, r := range recs {
					estBytes += r.estimatedBytes()
				}
				if estBytes < toolBodyChunkCoalesceBytes {
					plan.coalesceBodyRecords = recs
					plan.coalesceBodyFromSeq = lastBodyFrom
					plan.afterBodyBlockSeq = lastBodyFrom
				}
			}
		}
	}

	eligible := plan.rawTailRows >= historyChunkMinRawRows ||
		plan.rawTailBytes >= historyChunkMinRawBytes ||
		plan.isArchived ||
		plan.hasLegacyUnsealed
	return plan, eligible, nil
}

func (s *Store) readHistoryEventPageForSeal(
	ctx context.Context,
	sessionID string,
	afterSeq, tip int64,
	opts domain.SessionHistoryOpts,
	openThinking map[string]bool,
	prepend []domain.StreamEvent,
) (
	events []domain.StreamEvent,
	nextSeq int64,
	rawScanned int,
	consumedPrepend int,
	collectedBodies map[historyToolKey]*toolBodyRecord,
	err error,
) {
	tx, err := s.historyReaders.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, afterSeq, 0, 0, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	secrets, err := s.loadSecretProjectionTx(ctx, db.New(tx), sessionID, true)
	if err != nil {
		return nil, afterSeq, 0, 0, nil, err
	}

	comp := newHistoryEventCompactor(opts, true, openThinking)
	for _, ev := range prepend {
		if !comp.tryAdd(ev) {
			break
		}
		consumedPrepend++
		if comp.full() {
			out, bErr := comp.build()
			return out, afterSeq, 0, consumedPrepend, nil, bErr
		}
	}
	if consumedPrepend < len(prepend) {
		out, bErr := comp.build()
		return out, afterSeq, 0, consumedPrepend, nil, bErr
	}

	rawCursor := afterSeq
	collectedBodies = make(map[historyToolKey]*toolBodyRecord)
	for rawCursor < tip && rawScanned < historyPageMaxRawRows && !comp.full() {
		limit := min(historyScanBatchRows, historyPageMaxRawRows-rawScanned)
		batchRows, hitLimit, scanErr := scanHistoryEventBatchWithBodies(
			ctx, tx, secrets, sessionID, rawCursor, tip, limit, comp, collectedBodies, &rawCursor, &rawScanned,
		)
		if scanErr != nil {
			return nil, afterSeq, rawScanned, consumedPrepend, nil, scanErr
		}
		if batchRows == 0 || hitLimit {
			break
		}
	}
	if rawScanned == 0 && consumedPrepend == 0 {
		return nil, afterSeq, 0, 0, nil, nil
	}
	out, err := comp.build()
	if err != nil {
		return nil, afterSeq, rawScanned, consumedPrepend, nil, err
	}
	return out, rawCursor, rawScanned, consumedPrepend, collectedBodies, nil
}

func scanHistoryEventBatchWithBodies(
	ctx context.Context,
	tx *sql.Tx,
	secrets secretProjectionState,
	sessionID string,
	afterSeq, tip int64,
	limit int,
	comp *historyEventCompactor,
	bodies map[historyToolKey]*toolBodyRecord,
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
		if event.Kind == domain.StreamEventKindToolCall {
			var p domain.ToolCallEventPayload
			if json.Unmarshal(event.PayloadJSON, &p) == nil && p.ToolCallID != "" {
				key := historyToolKey{
					streamID:   event.StreamID,
					turnID:     event.TurnID,
					toolCallID: p.ToolCallID,
				}
				rec, ok := bodies[key]
				if !ok {
					rec = &toolBodyRecord{
						StreamID:   event.StreamID,
						TurnID:     event.TurnID,
						ToolCallID: p.ToolCallID,
					}
					bodies[key] = rec
				}
				mergeToolPayloadIntoBody(rec, event, &p)
			}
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

func (s *Store) commitSealedHistoryChunks(
	ctx context.Context,
	sessionID string,
	plan compactionPlan,
	historyChunks []persistedHistoryChunk,
	bodyChunks []persistedToolBodyChunk,
) (bool, bool, error) {
	expectedFrom := plan.afterHistoryChunkSeq
	if plan.replaceAllChunks {
		expectedFrom = 0
	}
	for _, ch := range historyChunks {
		if ch.fromSeq != expectedFrom || ch.chunkSeq <= expectedFrom {
			return false, false, fmt.Errorf("non-contiguous history chunk sequence for session %q: got (%d, %d], want from_seq=%d", sessionID, ch.fromSeq, ch.chunkSeq, expectedFrom)
		}
		expectedFrom = ch.chunkSeq
	}
	if expectedFrom != plan.tip {
		return false, false, fmt.Errorf("history chunk sequence for session %q ended at %d, want tip %d", sessionID, expectedFrom, plan.tip)
	}

	pruned := false
	committed, err := s.withSealCommitTxSQL(ctx, sessionID, func(tx *sql.Tx, q *db.Queries) (bool, error) {
		var currentCompacted int64
		if err := tx.QueryRowContext(ctx, `SELECT compacted_through_seq FROM sessions WHERE id = ? AND deleted_at IS NULL`, sessionID).Scan(&currentCompacted); err != nil {
			return false, mapSQLiteErr(err, "seal history session lookup")
		}
		if currentCompacted != plan.compactedThroughSeq {
			return false, nil
		}
		quiescent, err := isSessionQuiescentTx(ctx, tx, sessionID)
		if err != nil {
			return false, err
		}
		if !quiescent {
			return false, nil
		}
		secrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, true)
		if err != nil {
			return false, err
		}
		if secrets.fingerprint() != plan.secretVer {
			return false, nil
		}

		// Preserve any secret marks and secret child stream links from raw
		// stream_events before pruning them.
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO session_secret_marks (session_id, stream_id, turn_id, tool_call_id, invalidate_through_seq)
SELECT
    se.session_id,
    se.stream_id,
    se.turn_id,
    se.secret_tool_call_id,
    CAST(CASE WHEN MIN(se.seq) > 0 THEN MIN(se.seq) - 1 ELSE 0 END AS INTEGER)
FROM stream_events se
WHERE se.session_id = ? AND se.seq <= ? AND se.secret_tool_call_id <> ''
GROUP BY se.session_id, se.stream_id, se.turn_id, se.secret_tool_call_id`,
			sessionID, plan.tip,
		); err != nil {
			return false, fmt.Errorf("sync secret marks before prune: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO session_secret_child_streams (session_id, child_stream_id)
SELECT DISTINCT
    sm.session_id,
    CAST(json_extract(te.payload_json, '$.childStreamId') AS TEXT)
FROM session_secret_marks sm
JOIN stream_events te
  ON te.session_id = sm.session_id
 AND te.stream_id = sm.stream_id
 AND te.turn_id = sm.turn_id
 AND te.kind = 'tool_call'
WHERE sm.session_id = ?
  AND te.seq <= ?
  AND json_valid(te.payload_json)
  AND json_extract(te.payload_json, '$.toolCallId') = sm.tool_call_id
  AND COALESCE(json_extract(te.payload_json, '$.childStreamId'), '') <> ''`,
			sessionID, plan.tip,
		); err != nil {
			return false, fmt.Errorf("sync secret child streams before prune: %w", err)
		}

		if plan.replaceAllChunks {
			if _, err := tx.ExecContext(ctx, deleteSessionHistoryChunksSQL, sessionID); err != nil {
				return false, fmt.Errorf("clear unsealed history chunks: %w", err)
			}
		} else {
			if _, err := tx.ExecContext(ctx, `DELETE FROM session_history_chunks WHERE session_id = ? AND chunk_seq > ?`, sessionID, plan.afterHistoryChunkSeq); err != nil {
				return false, fmt.Errorf("clear overlapping history chunks: %w", err)
			}
		}
		hStmt, err := tx.PrepareContext(ctx, insertSessionHistoryChunkSQL)
		if err != nil {
			return false, fmt.Errorf("prepare insert history chunk: %w", err)
		}
		defer func() { _ = hStmt.Close() }()
		for _, ch := range historyChunks {
			if _, err := hStmt.ExecContext(ctx,
				sessionID,
				ch.chunkSeq,
				ch.fromSeq,
				ch.formatVersion,
				ch.secretVersion,
				ch.eventCount,
				ch.rawRowCount,
				ch.openThinkingJSON,
				ch.payload,
			); err != nil {
				return false, fmt.Errorf("insert history chunk seq=%d: %w", ch.chunkSeq, err)
			}
		}

		if plan.replaceAllBodies {
			if _, err := tx.ExecContext(ctx, `DELETE FROM session_tool_body_chunks WHERE session_id = ?`, sessionID); err != nil {
				return false, fmt.Errorf("clear tool body chunks: %w", err)
			}
		} else if len(bodyChunks) > 0 {
			if _, err := tx.ExecContext(ctx, `DELETE FROM session_tool_body_chunks WHERE session_id = ? AND block_seq > ?`, sessionID, plan.afterBodyBlockSeq); err != nil {
				return false, fmt.Errorf("clear overlapping tool body chunks: %w", err)
			}
		}
		if len(bodyChunks) > 0 {
			bStmt, err := tx.PrepareContext(ctx, insertToolBodyChunkSQL)
			if err != nil {
				return false, fmt.Errorf("prepare insert tool body chunk: %w", err)
			}
			defer func() { _ = bStmt.Close() }()
			for _, b := range bodyChunks {
				if _, err := bStmt.ExecContext(ctx,
					sessionID,
					b.blockSeq,
					b.fromSeq,
					b.formatVersion,
					b.tier,
					b.keyHashes,
					b.payloadZstd,
				); err != nil {
					return false, fmt.Errorf("insert tool body chunk seq=%d: %w", b.blockSeq, err)
				}
			}
		}

		// Advance compacted_through_seq BEFORE deleting stream_events so
		// trg_stream_events_fts_delete sees OLD.seq <= compacted_through_seq
		// and preserves session_search_fts entries intact.
		if _, err := tx.ExecContext(ctx, `UPDATE sessions SET compacted_through_seq = ? WHERE id = ?`, plan.tip, sessionID); err != nil {
			return false, fmt.Errorf("update compacted_through_seq: %w", err)
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM stream_events WHERE session_id = ? AND seq <= ?`, sessionID, plan.tip)
		if err != nil {
			return false, fmt.Errorf("prune compacted stream_events: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			pruned = true
		}
		return true, nil
	})
	return committed, pruned, err
}

func (s *Store) listUncompactedSessions(ctx context.Context) ([]string, error) {
	tx, err := s.historyReaders.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, historyUncompactedSessionsSQL, historyChunkMinRawRows-1, historyChunkMinRawBytes)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
