package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

const (
	// DefaultColdArchiveAge is the default duration after archival before cold
	// tool-body compaction prunes read outputs and trims verbose stdout.
	DefaultColdArchiveAge = 30 * 24 * time.Hour

	// DefaultIdleVacuumDelay is the minimum quiet time after server startup and
	// after the last non-maintenance database write before running a full VACUUM.
	DefaultIdleVacuumDelay = 5 * time.Minute

	maintenanceTickInterval        = time.Minute
	coldArchiveSweepInterval       = time.Hour
	incrementalVacuumPagesPerBatch = 256 // ~1 MiB per non-blocking step
	fullVacuumMinFreelistBytes     = 64 << 20
	fullVacuumMinFreelistPercent   = 30
	imminentSnoozeGuardWindow      = time.Minute
)

// StorageMaintenanceConfig tunes background history sealing, cold-archive
// tool-body compaction, and idle-window SQLite space reclamation.
type StorageMaintenanceConfig struct {
	// ColdArchiveAge controls when archived sessions' lossless tool bodies are
	// repacked into the cold tier. Zero disables cold compaction.
	// Negative values fall back to DefaultColdArchiveAge.
	ColdArchiveAge time.Duration
	// IdleVacuumDelay is the minimum node idle period before full VACUUM.
	// Zero uses DefaultIdleVacuumDelay.
	IdleVacuumDelay time.Duration
	// NodeIdleCheck optionally queries the runtime engine to verify no active
	// launches, turns, restarts, or update-resume work are in flight in memory.
	NodeIdleCheck func(ctx context.Context) bool
}

// SQLiteStorageStats reports low-level SQLite page and vacuum metrics.
type SQLiteStorageStats struct {
	PageSize      int64
	PageCount     int64
	FreelistCount int64
	AutoVacuum    int64
}

var _ domain.StorageStatsReader = (*Store)(nil)

func (st SQLiteStorageStats) FreelistBytes() int64 {
	return st.FreelistCount * st.PageSize
}

// NodeStorageStats implements domain.StorageStatsReader.
func (s *Store) NodeStorageStats(ctx context.Context) (domain.NodeStorageStats, error) {
	st, err := s.StorageStats(ctx)
	if err != nil {
		return domain.NodeStorageStats{}, err
	}
	return domain.NodeStorageStats{
		DBBytes:       st.PageCount * st.PageSize,
		FreelistBytes: st.FreelistBytes(),
		AutoVacuum:    int(st.AutoVacuum),
	}, nil
}

// SetColdArchiveAge updates the cold-archive compaction threshold at runtime.
// Zero disables cold compaction; negative values fall back to DefaultColdArchiveAge.
func (s *Store) SetColdArchiveAge(age time.Duration) {
	if age < 0 {
		age = DefaultColdArchiveAge
	}
	s.compactMu.Lock()
	ageCopy := age
	s.coldArchiveAgeOverride = &ageCopy
	s.maintCfg.ColdArchiveAge = age
	s.compactMu.Unlock()
}

func (s *Store) StorageStats(ctx context.Context) (SQLiteStorageStats, error) {
	var st SQLiteStorageStats
	tx, err := s.readers.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return st, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := tx.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&st.PageSize); err != nil {
		return st, fmt.Errorf("read page_size: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&st.PageCount); err != nil {
		return st, fmt.Errorf("read page_count: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&st.FreelistCount); err != nil {
		return st, fmt.Errorf("read freelist_count: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `PRAGMA auto_vacuum`).Scan(&st.AutoVacuum); err != nil {
		return st, fmt.Errorf("read auto_vacuum: %w", err)
	}
	return st, nil
}

// StartBackgroundHistoryCompaction starts the background storage maintenance
// worker with default settings (30-day cold archive, 5-minute idle VACUUM).
func (s *Store) StartBackgroundHistoryCompaction(ctx context.Context) {
	s.StartBackgroundStorageMaintenance(ctx, StorageMaintenanceConfig{
		ColdArchiveAge:  DefaultColdArchiveAge,
		IdleVacuumDelay: DefaultIdleVacuumDelay,
	})
}

// StartBackgroundStorageMaintenance starts a single low-priority background
// worker that seals quiescent session histories into zstd chunks, prunes sealed
// stream_events, applies cold archival, and reclaims freed SQLite pages
// incrementally or via an idle-window VACUUM.
// Calling it more than once is a no-op; Store.Close stops the worker cleanly.
func (s *Store) StartBackgroundStorageMaintenance(ctx context.Context, cfg StorageMaintenanceConfig) {
	s.compactMu.Lock()
	if s.compactCancel != nil || s.compactClosed {
		s.compactMu.Unlock()
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if s.coldArchiveAgeOverride != nil {
		cfg.ColdArchiveAge = *s.coldArchiveAgeOverride
	} else if cfg.ColdArchiveAge < 0 {
		cfg.ColdArchiveAge = DefaultColdArchiveAge
	}
	if cfg.IdleVacuumDelay <= 0 {
		cfg.IdleVacuumDelay = DefaultIdleVacuumDelay
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.compactCancel = cancel
	s.compactDone = done
	s.maintCfg = cfg
	s.maintStartedAt = s.now()
	if s.compactWake == nil {
		s.compactWake = make(chan struct{}, 1)
	}
	if s.compactPending == nil {
		s.compactPending = make(map[string]struct{})
	}
	s.compactMu.Unlock()

	go s.runBackgroundStorageMaintenance(runCtx, done)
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

func (s *Store) noteUserWrite() {
	s.lastUserWriteUnixNano.Store(s.now().UnixNano())
}

func (s *Store) noteRowsPruned() {
	s.reclaimPending.Store(true)
}

func (s *Store) runBackgroundStorageMaintenance(ctx context.Context, done chan struct{}) {
	defer close(done)

	// Initial startup sweep seals quiescent sessions in most-recently-updated
	// order without running full VACUUM during startup.
	if ids, err := s.listUncompactedSessions(ctx); err == nil {
		for _, id := range ids {
			if ctx.Err() != nil {
				return
			}
			_, _ = s.CompactSessionHistory(ctx, id)
		}
	}
	_, _ = s.CompactColdArchiveSessions(ctx)
	s.drainIncrementalVacuum(ctx)
	lastColdSweep := s.now()

	ticker := time.NewTicker(maintenanceTickInterval)
	defer ticker.Stop()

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
		if s.reclaimPending.Swap(false) {
			s.drainIncrementalVacuum(ctx)
		}

		select {
		case <-ctx.Done():
			return
		case <-s.compactWake:
		case <-ticker.C:
			if ids, err := s.listUncompactedSessions(ctx); err == nil {
				for _, id := range ids {
					if ctx.Err() != nil {
						return
					}
					_, _ = s.CompactSessionHistory(ctx, id)
				}
			}
			now := s.now()
			if now.Sub(lastColdSweep) >= coldArchiveSweepInterval {
				_, _ = s.CompactColdArchiveSessions(ctx)
				lastColdSweep = now
			}
			s.drainIncrementalVacuum(ctx)
			_, _ = s.MaybeVacuumIfIdle(ctx)
		}
	}
}

func (s *Store) drainIncrementalVacuum(ctx context.Context) {
	for range 16 {
		if ctx.Err() != nil {
			return
		}
		freed, err := s.IncrementalVacuumStep(ctx, incrementalVacuumPagesPerBatch)
		if err != nil || !freed {
			return
		}
	}
}

// IncrementalVacuumStep reclaims up to pages free pages when auto_vacuum is
// INCREMENTAL (2). Returns true when pages were reclaimed and more may remain.
func (s *Store) IncrementalVacuumStep(ctx context.Context, pages int) (bool, error) {
	if pages <= 0 {
		pages = incrementalVacuumPagesPerBatch
	}
	stats, err := s.StorageStats(ctx)
	if err != nil {
		return false, err
	}
	if stats.AutoVacuum != 2 || stats.FreelistCount == 0 {
		return false, nil
	}
	if _, err := s.writer.ExecContext(ctx, fmt.Sprintf("PRAGMA incremental_vacuum(%d)", pages)); err != nil {
		return false, fmt.Errorf("incremental_vacuum(%d): %w", pages, err)
	}
	after, err := s.StorageStats(ctx)
	if err != nil {
		return false, err
	}
	return after.FreelistCount < stats.FreelistCount && after.FreelistCount > 0, nil
}

// CompactColdArchiveSessions applies cold tool-body compaction to quiescent
// archived sessions (and their subagent descendants) whose effective archival
// timestamp is older than the configured ColdArchiveAge.
func (s *Store) CompactColdArchiveSessions(ctx context.Context) (int, error) {
	s.compactMu.Lock()
	age := s.maintCfg.ColdArchiveAge
	if s.coldArchiveAgeOverride != nil {
		age = *s.coldArchiveAgeOverride
	}
	s.compactMu.Unlock()

	if age <= 0 {
		return 0, nil
	}
	return s.CompactColdArchiveSessionsOlderThan(ctx, age)
}

// CompactColdArchiveSessionsOlderThan repacks lossless (tier=0) tool-body
// blocks into the cold tier (tier=1) for quiescent archived user sessions and
// their subagent sessions whose root archived_at is at or before now - minAge.
func (s *Store) CompactColdArchiveSessionsOlderThan(ctx context.Context, minAge time.Duration) (int, error) {
	if minAge <= 0 {
		return 0, nil
	}
	cutoff := s.now().Add(-minAge)
	candidates, err := s.listColdArchiveCandidates(ctx, cutoff)
	if err != nil {
		return 0, err
	}
	compacted := 0
	for _, sessionID := range candidates {
		if ctx.Err() != nil {
			return compacted, ctx.Err()
		}
		ok, err := s.compactColdArchiveSession(ctx, sessionID, cutoff)
		if err != nil {
			return compacted, err
		}
		if ok {
			compacted++
		}
	}
	return compacted, nil
}

func (s *Store) listColdArchiveCandidates(ctx context.Context, cutoff time.Time) ([]string, error) {
	tx, err := s.historyReaders.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	const query = `
WITH RECURSIVE root_ancestors(id, root_id, depth) AS (
    SELECT id, id, 0
    FROM sessions
    WHERE deleted_at IS NULL AND parent_session_id = ''
    UNION ALL
    SELECT s.id, ra.root_id, ra.depth + 1
    FROM sessions s
    JOIN root_ancestors ra ON s.parent_session_id = ra.id
    WHERE s.deleted_at IS NULL AND ra.depth < 16
)
SELECT s.id, root.archived_at
FROM sessions s
JOIN root_ancestors ra ON ra.id = s.id
JOIN sessions root ON root.id = ra.root_id
WHERE s.deleted_at IS NULL
  AND root.deleted_at IS NULL
  AND root.archived_at IS NOT NULL
  AND root.archived_at <> ''
  AND EXISTS (
      SELECT 1 FROM session_tool_body_chunks b
      WHERE b.session_id = s.id AND b.tier = 0
  )
ORDER BY root.archived_at ASC, s.id ASC`

	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id, archivedRaw string
		if scanErr := rows.Scan(&id, &archivedRaw); scanErr != nil {
			return nil, scanErr
		}
		archivedAt, parseErr := parseTime(archivedRaw)
		if parseErr != nil || archivedAt.After(cutoff) {
			continue
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) effectiveRootArchivedAtTx(ctx context.Context, tx *sql.Tx, sessionID string) (*time.Time, error) {
	var raw sql.NullString
	err := tx.QueryRowContext(ctx, `
WITH RECURSIVE ancestors(id, parent_id, depth) AS (
    SELECT id, parent_session_id, 0
    FROM sessions
    WHERE id = ? AND deleted_at IS NULL
    UNION ALL
    SELECT p.id, p.parent_session_id, a.depth + 1
    FROM sessions p
    JOIN ancestors a ON p.id = a.parent_id
    WHERE a.parent_id <> '' AND p.deleted_at IS NULL AND a.depth < 16
)
SELECT s.archived_at
FROM ancestors a
JOIN sessions s ON s.id = a.id
WHERE a.parent_id = ''
LIMIT 1`, sessionID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, mapSQLiteErr(err, "lookup root archived_at")
	}
	return nullTimeToPtr(raw)
}

func (s *Store) compactColdArchiveSession(ctx context.Context, sessionID string, cutoff time.Time) (bool, error) {
	if s.isHistoryReadActiveOrDefer(sessionID) {
		return false, nil
	}

	// Read & repack tier=0 blocks outside the writer transaction while
	// capturing compacted_through_seq and secret projection fingerprint to
	// guard against concurrent sealing or late secret marks.
	tx, err := s.historyReaders.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, err
	}
	quiescent, err := isSessionQuiescentTx(ctx, tx, sessionID)
	if err != nil {
		_ = tx.Rollback()
		return false, err
	}
	if !quiescent {
		_ = tx.Rollback()
		return false, nil
	}
	compactedThrough, err := getCompactedThroughSeqTx(ctx, tx, sessionID)
	if err != nil {
		_ = tx.Rollback()
		return false, err
	}
	rootArchivedAt, err := s.effectiveRootArchivedAtTx(ctx, tx, sessionID)
	if err != nil || rootArchivedAt == nil || rootArchivedAt.After(cutoff) {
		_ = tx.Rollback()
		return false, err
	}
	secrets, err := s.loadSecretProjectionTx(ctx, db.New(tx), sessionID, true)
	if err != nil {
		_ = tx.Rollback()
		return false, err
	}
	secretVer := secrets.fingerprint()

	type rawBlock struct {
		blockSeq int64
		fromSeq  int64
		fmtVer   int
		payload  []byte
	}
	rows, err := tx.QueryContext(ctx, `
SELECT block_seq, from_seq, format_version, payload_zstd
FROM session_tool_body_chunks
WHERE session_id = ? AND tier = 0
ORDER BY block_seq ASC`, sessionID)
	if err != nil {
		_ = tx.Rollback()
		return false, err
	}
	var blocks []rawBlock
	for rows.Next() {
		var b rawBlock
		if scanErr := rows.Scan(&b.blockSeq, &b.fromSeq, &b.fmtVer, &b.payload); scanErr != nil {
			_ = rows.Close()
			_ = tx.Rollback()
			return false, scanErr
		}
		blocks = append(blocks, b)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		_ = tx.Rollback()
		return false, err
	}
	_ = rows.Close()
	_ = tx.Rollback()

	if len(blocks) == 0 {
		return false, nil
	}

	// Merge decoded records by key across all tier=0 blocks BEFORE applying cold
	// compaction so a tool call that transitioned from running to failed across a
	// block boundary keeps its failed status and verbatim output.
	mergedByKey := make(map[historyToolKey]toolBodyRecord)
	oldSeqs := make([]int64, 0, len(blocks))
	firstFromSeq := blocks[0].fromSeq
	for _, b := range blocks {
		oldSeqs = append(oldSeqs, b.blockSeq)
		recs, err := decodeToolBodyBlock(b.fmtVer, b.payload)
		if err != nil {
			return false, err
		}
		for _, r := range recs {
			k := r.key()
			if existing, ok := mergedByKey[k]; ok {
				mergeToolBodyRecord(&existing, &r)
				mergedByKey[k] = existing
			} else {
				mergedByKey[k] = r
			}
		}
	}

	repackedRecords := make([]toolBodyRecord, 0, len(mergedByKey))
	for _, r := range mergedByKey {
		if secrets.keys.contains(r.StreamID, r.TurnID, r.ToolCallID) {
			r = redactToolBodyRecord(r)
		} else {
			r = coldCompactToolBodyRecord(r)
		}
		repackedRecords = append(repackedRecords, r)
	}
	newBlocks, err := packToolBodyChunks(repackedRecords, firstFromSeq, toolBodyTierColdArchive)
	if err != nil {
		return false, err
	}

	changed, err := s.withSealCommitTxSQL(ctx, sessionID, func(wtx *sql.Tx, q *db.Queries) (bool, error) {
		stillQuiescent, err := isSessionQuiescentTx(ctx, wtx, sessionID)
		if err != nil || !stillQuiescent {
			return false, err
		}
		currentCompacted, err := getCompactedThroughSeqTx(ctx, wtx, sessionID)
		if err != nil || currentCompacted != compactedThrough {
			return false, err
		}
		stillArchived, err := s.effectiveRootArchivedAtTx(ctx, wtx, sessionID)
		if err != nil || stillArchived == nil || stillArchived.After(cutoff) {
			return false, err
		}
		// Abort if any secret mark changed concurrently so a late secret redaction
		// in tier=0 can never be overwritten with stale unredacted data.
		currentSecrets, err := s.loadSecretProjectionTx(ctx, q, sessionID, true)
		if err != nil {
			return false, err
		}
		if currentSecrets.fingerprint() != secretVer {
			return false, nil
		}
		// Ensure none of the target tier=0 blocks changed concurrently.
		var currentTier0Count int
		if err := wtx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM session_tool_body_chunks WHERE session_id = ? AND tier = 0 AND block_seq <= ?`,
			sessionID, oldSeqs[len(oldSeqs)-1],
		).Scan(&currentTier0Count); err != nil {
			return false, err
		}
		if currentTier0Count != len(oldSeqs) {
			return false, nil
		}

		if _, err := wtx.ExecContext(ctx, `
DELETE FROM session_tool_body_chunks
WHERE session_id = ? AND tier = 0 AND block_seq <= ?`,
			sessionID, oldSeqs[len(oldSeqs)-1],
		); err != nil {
			return false, err
		}
		stmt, err := wtx.PrepareContext(ctx, insertToolBodyChunkSQL)
		if err != nil {
			return false, err
		}
		defer func() { _ = stmt.Close() }()
		for _, nb := range newBlocks {
			if _, err := stmt.ExecContext(ctx,
				sessionID, nb.blockSeq, nb.fromSeq, nb.formatVersion, nb.tier, nb.keyHashes, nb.payloadZstd,
			); err != nil {
				return false, err
			}
		}
		return true, nil
	})
	if err != nil {
		return false, err
	}
	if changed {
		s.noteRowsPruned()
	}
	return changed, nil
}

// MaybeVacuumIfIdle enables PRAGMA auto_vacuum = INCREMENTAL and runs a full
// SQLite VACUUM + WAL truncate ONLY when needed and the node has been idle for
// at least IdleVacuumDelay with zero active sessions, subagents, dialogs,
// dispatching deliveries, or imminent snooze wakes.
func (s *Store) MaybeVacuumIfIdle(ctx context.Context) (bool, error) {
	if s.isMemoryDB {
		return false, nil
	}
	stats, err := s.StorageStats(ctx)
	if err != nil {
		return false, err
	}
	needConvert := stats.AutoVacuum != 2 && (stats.FreelistCount > 0 || s.hasAnyCompactedSession(ctx))
	needDefrag := stats.AutoVacuum == 2 &&
		stats.PageCount > 0 &&
		stats.FreelistBytes() >= fullVacuumMinFreelistBytes &&
		stats.FreelistCount*100/stats.PageCount >= fullVacuumMinFreelistPercent
	if !needConvert && !needDefrag {
		return false, nil
	}

	idle, err := s.isNodeIdleForVacuum(ctx)
	if err != nil || !idle {
		return false, err
	}

	// Set PRAGMA auto_vacuum = INCREMENTAL and run VACUUM on the single writer
	// connection outside any transaction.
	if stats.AutoVacuum != 2 {
		if _, err := s.writer.ExecContext(ctx, `PRAGMA auto_vacuum = INCREMENTAL`); err != nil {
			return false, fmt.Errorf("set auto_vacuum incremental: %w", err)
		}
	}
	if _, err := s.writer.ExecContext(ctx, `VACUUM`); err != nil {
		return false, fmt.Errorf("vacuum sqlite: %w", err)
	}
	_, _ = s.writer.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return true, nil
}

func (s *Store) hasAnyCompactedSession(ctx context.Context) bool {
	var exists int
	if err := s.readers.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions WHERE compacted_through_seq > 0)`).Scan(&exists); err != nil {
		return false
	}
	return exists != 0
}

func (s *Store) isNodeIdleForVacuum(ctx context.Context) (bool, error) {
	s.compactMu.Lock()
	cfg := s.maintCfg
	startedAt := s.maintStartedAt
	s.compactMu.Unlock()

	delay := cfg.IdleVacuumDelay
	if delay <= 0 {
		delay = DefaultIdleVacuumDelay
	}
	now := s.now()
	if !startedAt.IsZero() && now.Sub(startedAt) < delay {
		return false, nil
	}
	if lastWrite := s.lastUserWriteUnixNano.Load(); lastWrite > 0 {
		if now.Sub(time.Unix(0, lastWrite).UTC()) < delay {
			return false, nil
		}
	}
	if cfg.NodeIdleCheck != nil && !cfg.NodeIdleCheck(ctx) {
		return false, nil
	}

	tx, err := s.readers.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	var busy int
	if err := tx.QueryRowContext(ctx, `
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM sessions
    WHERE deleted_at IS NULL AND status IN (?, ?, ?)
) OR EXISTS (
    SELECT 1 FROM streams
    WHERE role = 'subagent' AND status = 'running'
) OR EXISTS (
    SELECT 1 FROM dialogs
    WHERE state IN (?, ?)
) OR EXISTS (
    SELECT 1 FROM delivery_attempts
    WHERE state = ?
) THEN 1 ELSE 0 END`,
		domain.SessionStatusRunning, domain.SessionStatusStopping, domain.SessionStatusWaitingInput,
		domain.DialogStatePending, domain.DialogStateAnswering,
		domain.DeliveryStateDispatching,
	).Scan(&busy); err != nil {
		return false, err
	}
	if busy != 0 {
		return false, nil
	}

	// Do not vacuum right before a snooze wake is about to fire.
	imminent := formatTime(now.Add(imminentSnoozeGuardWindow))
	var hasImminentSnooze int
	if err := tx.QueryRowContext(ctx, `
SELECT CASE WHEN EXISTS (
    SELECT 1
    FROM session_snoozes sn
    JOIN sessions s ON s.id = sn.session_id
    WHERE s.deleted_at IS NULL
      AND sn.snoozed_until IS NOT NULL
      AND sn.snooze_indefinite = 0
      AND sn.woken = 0
      AND sn.snoozed_until <= ?
) THEN 1 ELSE 0 END`, imminent).Scan(&hasImminentSnooze); err != nil {
		return false, err
	}
	return hasImminentSnooze == 0, nil
}
