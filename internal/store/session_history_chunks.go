package store

import (
	"bytes"
	"cmp"
	"compress/flate"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const (
	// historyChunkFormatVersion guards persisted compacted chunks against future
	// compaction or wire-format changes.
	historyChunkFormatVersion = 1

	// historyChunkMinRawRows avoids chunk write amplification for tiny sessions
	// whose raw scan already completes in under a millisecond.
	historyChunkMinRawRows = 256

	// Trailing chunks below all three thresholds are coalesced when new events
	// arrive so live multi-turn sessions stay as dense as one-shot backfills.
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
	payloadFlate     []byte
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

	var out bytes.Buffer
	w, err := flate.NewWriter(&out, flate.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(raw); err != nil {
		_ = w.Close()
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func decodeHistoryChunkEvents(sessionID string, compressed []byte) ([]domain.StreamEvent, error) {
	if len(compressed) == 0 {
		return nil, nil
	}
	r := flate.NewReader(bytes.NewReader(compressed))
	raw, err := io.ReadAll(r)
	closeErr := r.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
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

	historyCountRawEventsSQL = `SELECT COUNT(*) FROM stream_events WHERE session_id = ? AND seq > ? AND seq <= ?`

	historyUncompactedSessionsSQL = `SELECT s.id
		FROM sessions s
		WHERE s.deleted_at IS NULL
		  AND COALESCE((SELECT MAX(se.seq) FROM stream_events se WHERE se.session_id = s.id), 0)
		    > COALESCE((SELECT MAX(c.chunk_seq) FROM session_history_chunks c WHERE c.session_id = s.id AND c.format_version = ?), 0)
		ORDER BY s.updated_at DESC`

	deleteSessionHistoryChunksSQL = `DELETE FROM session_history_chunks WHERE session_id = ?`
	insertSessionHistoryChunkSQL  = `INSERT OR REPLACE INTO session_history_chunks (
		session_id, chunk_seq, from_seq, format_version, secret_version,
		event_count, raw_row_count, open_thinking_json, payload_flate
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
)

// readPersistedHistoryChunk loads one contiguous persisted chunk starting at
// fromSeq. It returns ok=false when no valid matching chunk exists, allowing
// the caller to fall back seamlessly to raw stream_events scanning.
func (s *Store) readPersistedHistoryChunk(
	ctx context.Context,
	sessionID string,
	fromSeq, tip, secretVersion int64,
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
		payloadFlate     []byte
	)
	err = tx.QueryRowContext(ctx, historyNextChunkSQL, sessionID, fromSeq, tip).Scan(
		&chunkSeq, &storedFromSeq, &formatVersion, &storedSecretVer, &openThinkingJSON, &payloadFlate,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fromSeq, false, nil
	}
	if err != nil {
		return nil, fromSeq, false, err
	}
	if formatVersion != historyChunkFormatVersion || storedSecretVer != secretVersion || storedFromSeq != fromSeq {
		return nil, fromSeq, false, nil
	}

	nextOpen := make(map[string]bool, len(openThinking))
	if err := decodeOpenThinkingJSON(openThinkingJSON, nextOpen); err != nil {
		return nil, fromSeq, false, nil
	}
	decoded, err := decodeHistoryChunkEvents(sessionID, payloadFlate)
	if err != nil {
		return nil, fromSeq, false, nil
	}
	clear(openThinking)
	maps.Copy(openThinking, nextOpen)
	return decoded, chunkSeq, true, nil
}

// CompactSessionHistory materializes deferred compacted history chunks for
// sessionID whenever the uncompacted raw tail reaches historyChunkMinRawRows
// (or when existing chunks are stale due to format/secret version changes).
// Returns the number of chunks written.
func (s *Store) CompactSessionHistory(ctx context.Context, sessionID string) (int, error) {
	tip, secretVer, lastChunkSeq, stale, openThinking, rawTailCount, err := s.inspectHistoryCompactionState(ctx, sessionID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return 0, nil
		}
		return 0, err
	}
	if tip == 0 || (!stale && rawTailCount < historyChunkMinRawRows) {
		return 0, nil
	}
	if stale {
		lastChunkSeq = 0
		clear(openThinking)
	}

	opts := domain.SessionHistoryOpts{DeferToolBodies: true}
	var built []persistedHistoryChunk
	for next := lastChunkSeq; next < tip; {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		events, nextSeq, rawScanned, err := s.readHistoryEventPage(ctx, sessionID, next, tip, opts, true, openThinking)
		if err != nil {
			return 0, err
		}
		if rawScanned == 0 {
			return 0, nil
		}
		compressed, err := encodeHistoryChunkEvents(events)
		if err != nil {
			return 0, err
		}
		built = append(built, persistedHistoryChunk{
			chunkSeq:         nextSeq,
			fromSeq:          next,
			formatVersion:    historyChunkFormatVersion,
			secretVersion:    secretVer,
			eventCount:       len(events),
			rawRowCount:      rawScanned,
			openThinkingJSON: encodeOpenThinkingJSON(openThinking),
			payloadFlate:     compressed,
		})
		next = nextSeq
	}
	if len(built) == 0 {
		return 0, nil
	}

	if err := s.saveHistoryChunks(ctx, sessionID, secretVer, stale, lastChunkSeq, built); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return 0, nil
		}
		return 0, err
	}
	return len(built), nil
}

func (s *Store) inspectHistoryCompactionState(
	ctx context.Context,
	sessionID string,
) (tip, secretVer, lastChunkSeq int64, stale bool, openThinking map[string]bool, rawTailCount int, err error) {
	tx, err := s.historyReaders.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, 0, 0, false, nil, 0, err
	}
	defer func() { _ = tx.Rollback() }()

	q := db.New(tx)
	meta, err := q.GetNodeMeta(ctx)
	if err != nil {
		return 0, 0, 0, false, nil, 0, err
	}
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ? AND deleted_at IS NULL`, sessionID).Scan(&exists); err != nil {
		return 0, 0, 0, false, nil, 0, mapSQLiteErr(err, "compact session lookup")
	}
	secrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, true)
	if err != nil {
		return 0, 0, 0, false, nil, 0, err
	}
	secretVer = secrets.fingerprint()

	if err := tx.QueryRowContext(ctx, historyEventTipSQL, sessionID, meta.LastSeq).Scan(&tip); err != nil {
		return 0, 0, 0, false, nil, 0, err
	}
	if tip == 0 {
		return 0, secretVer, 0, false, make(map[string]bool), 0, nil
	}

	openThinking = make(map[string]bool)
	rows, err := tx.QueryContext(ctx, historyChunkHeadersSQL, sessionID)
	if err != nil {
		return 0, 0, 0, false, nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	expectedFrom := int64(0)
	var (
		prevChunkSeq   int64
		prevOpenJSON   string
		lastOpenJSON   string
		lastEventCount int
		lastRawCount   int
		lastBlobBytes  int
		hasChunk       bool
	)
	for rows.Next() {
		var (
			chunkSeq   int64
			fromSeq    int64
			fmtVer     int
			secVer     int64
			eventCount int
			rawCount   int
			blobBytes  int
			openJSON   string
		)
		if scanErr := rows.Scan(&chunkSeq, &fromSeq, &fmtVer, &secVer, &eventCount, &rawCount, &blobBytes, &openJSON); scanErr != nil {
			return 0, 0, 0, false, nil, 0, scanErr
		}
		if fmtVer != historyChunkFormatVersion || secVer != secretVer || fromSeq != expectedFrom || chunkSeq > tip {
			stale = true
			break
		}
		prevChunkSeq = lastChunkSeq
		prevOpenJSON = lastOpenJSON
		expectedFrom = chunkSeq
		lastChunkSeq = chunkSeq
		lastOpenJSON = openJSON
		lastEventCount = eventCount
		lastRawCount = rawCount
		lastBlobBytes = blobBytes
		hasChunk = true
	}
	if err := rows.Err(); err != nil {
		return 0, 0, 0, false, nil, 0, err
	}
	if !stale && lastChunkSeq < tip {
		if err := tx.QueryRowContext(ctx, historyCountRawEventsSQL, sessionID, lastChunkSeq, tip).Scan(&rawTailCount); err != nil {
			return 0, 0, 0, false, nil, 0, err
		}
		// Coalesce an underfull trailing chunk when enough new rows have arrived
		// so live multi-turn growth never fragments into many tiny chunks.
		if hasChunk && rawTailCount >= historyChunkMinRawRows &&
			lastEventCount < historyChunkCoalesceEvents &&
			lastRawCount < historyChunkCoalesceRawRows &&
			lastBlobBytes < historyChunkCoalesceBytes {
			lastChunkSeq = prevChunkSeq
			lastOpenJSON = prevOpenJSON
		}
	}
	if !stale && lastOpenJSON != "" {
		if err := decodeOpenThinkingJSON(lastOpenJSON, openThinking); err != nil {
			stale = true
			lastChunkSeq = 0
			clear(openThinking)
		}
	}
	if stale {
		lastChunkSeq = 0
		clear(openThinking)
		if err := tx.QueryRowContext(ctx, historyCountRawEventsSQL, sessionID, 0, tip).Scan(&rawTailCount); err != nil {
			return 0, 0, 0, false, nil, 0, err
		}
	}
	return tip, secretVer, lastChunkSeq, stale, openThinking, rawTailCount, nil
}

func (s *Store) saveHistoryChunks(
	ctx context.Context,
	sessionID string,
	expectedSecretVer int64,
	replaceAll bool,
	afterChunkSeq int64,
	chunks []persistedHistoryChunk,
) error {
	return s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ? AND deleted_at IS NULL`, sessionID).Scan(&exists); err != nil {
			return mapSQLiteErr(err, "save history chunks session lookup")
		}
		// Re-check secret projection inside the writer transaction so a
		// concurrent secret mark can never be overwritten by stale chunks.
		secrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, true)
		if err != nil {
			return err
		}
		if secrets.fingerprint() != expectedSecretVer {
			return nil
		}
		if replaceAll {
			if _, err := tx.ExecContext(ctx, deleteSessionHistoryChunksSQL, sessionID); err != nil {
				return fmt.Errorf("clear stale history chunks: %w", err)
			}
		} else {
			if _, err := tx.ExecContext(ctx, `DELETE FROM session_history_chunks WHERE session_id = ? AND chunk_seq > ?`, sessionID, afterChunkSeq); err != nil {
				return fmt.Errorf("clear overlapping history chunks: %w", err)
			}
		}
		stmt, err := tx.PrepareContext(ctx, insertSessionHistoryChunkSQL)
		if err != nil {
			return fmt.Errorf("prepare insert history chunk: %w", err)
		}
		defer func() { _ = stmt.Close() }()
		for _, ch := range chunks {
			if _, err := stmt.ExecContext(ctx,
				sessionID,
				ch.chunkSeq,
				ch.fromSeq,
				ch.formatVersion,
				ch.secretVersion,
				ch.eventCount,
				ch.rawRowCount,
				ch.openThinkingJSON,
				ch.payloadFlate,
			); err != nil {
				return fmt.Errorf("insert history chunk seq=%d: %w", ch.chunkSeq, err)
			}
		}
		return nil
	})
}

// StartBackgroundHistoryCompaction starts a single low-priority background
// worker that backfills existing sessions in most-recently-updated order and
// compacts newly grown sessions as turns complete or large tails are read.
// Calling it more than once is a no-op; Store.Close stops the worker cleanly.
func (s *Store) StartBackgroundHistoryCompaction(ctx context.Context) {
	s.compactMu.Lock()
	if s.compactCancel != nil || s.compactClosed {
		s.compactMu.Unlock()
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.compactCancel = cancel
	s.compactDone = done
	if s.compactWake == nil {
		s.compactWake = make(chan struct{}, 1)
	}
	if s.compactPending == nil {
		s.compactPending = make(map[string]struct{})
	}
	s.compactMu.Unlock()

	go s.runBackgroundHistoryCompaction(runCtx, done)
}

func (s *Store) stopBackgroundHistoryCompaction() {
	s.compactMu.Lock()
	s.compactClosed = true
	cancel := s.compactCancel
	done := s.compactDone
	s.compactCancel = nil
	s.compactDone = nil
	s.compactMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *Store) scheduleHistoryCompaction(sessionID string) {
	if sessionID == "" {
		return
	}
	s.compactMu.Lock()
	if s.compactCancel == nil || s.compactClosed {
		s.compactMu.Unlock()
		return
	}
	if _, exists := s.compactPending[sessionID]; !exists {
		s.compactPending[sessionID] = struct{}{}
		s.compactQueue = append(s.compactQueue, sessionID)
	}
	wake := s.compactWake
	s.compactMu.Unlock()

	select {
	case wake <- struct{}{}:
	default:
	}
}

func (s *Store) popScheduledHistoryCompaction() (string, bool) {
	s.compactMu.Lock()
	defer s.compactMu.Unlock()
	if len(s.compactQueue) == 0 {
		return "", false
	}
	id := s.compactQueue[0]
	s.compactQueue[0] = ""
	s.compactQueue = s.compactQueue[1:]
	if len(s.compactQueue) == 0 {
		s.compactQueue = nil
	}
	delete(s.compactPending, id)
	return id, true
}

func (s *Store) runBackgroundHistoryCompaction(ctx context.Context, done chan struct{}) {
	defer close(done)

	// Initial sweep prioritizes recently updated sessions so huge active or
	// recent histories are materialized shortly after server startup.
	if ids, err := s.listUncompactedSessions(ctx); err == nil {
		for _, id := range ids {
			if ctx.Err() != nil {
				return
			}
			_, _ = s.CompactSessionHistory(ctx, id)
		}
	}

	for {
		for {
			if ctx.Err() != nil {
				return
			}
			id, ok := s.popScheduledHistoryCompaction()
			if !ok {
				break
			}
			_, _ = s.CompactSessionHistory(ctx, id)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.compactWake:
		}
	}
}

func (s *Store) listUncompactedSessions(ctx context.Context) ([]string, error) {
	tx, err := s.historyReaders.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, historyUncompactedSessionsSQL, historyChunkFormatVersion)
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
