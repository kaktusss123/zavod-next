package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

var _ domain.UpdateActivityStore = (*Store)(nil)

// CountActiveSessions reads only the local database and the statuses that block an update.
func (s *Store) CountActiveSessions(ctx context.Context) (int, error) {
	var count int
	err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions
		WHERE deleted_at IS NULL AND status IN (?, ?, ?)`,
		domain.SessionStatusRunning, domain.SessionStatusStopping, domain.SessionStatusWaitingInput,
	).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count active sessions: %w", err)
	}
	return count, nil
}

// CountUpdateActivity counts non-deleted local sessions grouped by update-relevant status.
func (s *Store) CountUpdateActivity(ctx context.Context) (domain.UpdateActivity, error) {
	var act domain.UpdateActivity
	err := s.readers.QueryRowContext(ctx, `
SELECT
	COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0)
FROM sessions
WHERE deleted_at IS NULL AND status IN (?, ?, ?)`,
		domain.SessionStatusRunning,
		domain.SessionStatusWaitingInput,
		domain.SessionStatusStopping,
		domain.SessionStatusRunning,
		domain.SessionStatusWaitingInput,
		domain.SessionStatusStopping,
	).Scan(&act.RunningSessions, &act.WaitingInputSessions, &act.OtherBlockingSessions)
	if err != nil {
		return domain.UpdateActivity{}, fmt.Errorf("count update activity: %w", err)
	}
	return act, nil
}

// SessionHasPendingOrUncertainDelivery reports whether the session has any in-flight
// (dispatching/answering) or uncertain delivery, queued message, or dialog state.
func (s *Store) SessionHasPendingOrUncertainDelivery(ctx context.Context, sessionID string) (bool, error) {
	var exists int
	err := s.readers.QueryRowContext(ctx, `
SELECT CASE WHEN EXISTS (
	SELECT 1 FROM delivery_attempts WHERE session_id = ? AND state IN (?, ?)
) OR EXISTS (
	SELECT 1 FROM queued_messages WHERE session_id = ? AND state IN (?, ?)
) OR EXISTS (
	SELECT 1 FROM dialogs WHERE session_id = ? AND state IN (?, ?)
) THEN 1 ELSE 0 END`,
		sessionID, domain.DeliveryStateDispatching, domain.DeliveryStateUncertain,
		sessionID, domain.QueuedMessageStateDispatching, domain.QueuedMessageStateUncertain,
		sessionID, domain.DialogStateAnswering, domain.DialogStateUncertain,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check session pending or uncertain deliveries: %w", err)
	}
	return exists != 0, nil
}

func (s *Store) CreateSession(ctx context.Context, cmd domain.CreateSessionCmd) (domain.CreateSessionResult, error) {
	var res domain.CreateSessionResult

	err := s.withIntakeTxSQL(ctx, cmd.Intake, domain.IntakeCreate, func(tx *sql.Tx, q *db.Queries) error {
		now := s.now()
		replay, err := lookupCreateReplayTx(ctx, tx, q, cmd.CommandID, cmd.BodyHash, now)
		if err != nil {
			return err
		}
		if replay != nil {
			res = *replay
			return nil
		}

		nowStr := formatTime(now)
		sessionID := cmd.SessionID
		if sessionID == "" {
			sessionID = uuid.NewString()
		}

		if err := insertSessionRoot(ctx, q, sessionID, cmd, nowStr); err != nil {
			return err
		}
		for _, p := range cmd.Projects {
			addedAt := p.AddedAt
			if addedAt.IsZero() {
				addedAt = now
			}
			kind := p.Kind
			if kind == "" {
				kind = domain.ProjectKindDir
			}
			if err := q.InsertSessionProject(ctx, db.InsertSessionProjectParams{
				SessionID:       sessionID,
				Name:            p.Name,
				CanonicalPath:   p.CanonicalPath,
				Kind:            string(kind),
				AgentKitTaskRef: p.AgentKitTaskRef,
				AddedAt:         formatTime(addedAt),
			}); err != nil {
				return mapSQLiteErr(err, "insert initial session project")
			}
		}

		if cmd.Task != nil {
			if err := syncSessionTaskTx(ctx, tx, sessionID, cmd.Task, nowStr); err != nil {
				return err
			}
		}

		sess, err := getSessionAtTx(ctx, tx, q, sessionID, now)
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

		if cmd.Intake == nil && cmd.CommandID != "" {
			rawSess, err := json.Marshal(sess)
			if err != nil {
				return fmt.Errorf("marshal create session receipt: %w", err)
			}
			if err := q.InsertCommandReceipt(ctx, db.InsertCommandReceiptParams{
				CommandID:  cmd.CommandID,
				SessionID:  sessionID,
				Operation:  opCreateSession,
				TargetID:   "",
				BodyHash:   cmd.BodyHash,
				ResultJson: string(rawSess),
				CreatedAt:  nowStr,
			}); err != nil {
				return mapSQLiteErr(err, "insert create session receipt")
			}
		}

		res = domain.CreateSessionResult{
			CommandID: cmd.CommandID,
			Created:   true,
			Session:   sess,
			Event:     &ev,
		}
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: res.Session.ID, ResultID: res.Session.ID, Seq: res.Event.Seq}
	})
	return res, err
}

func (s *Store) GetSession(ctx context.Context, sessionID string) (domain.Session, error) {
	return getSessionAtTx(ctx, s.readers, db.New(s.readers), sessionID, s.now())
}

func (s *Store) GetShellSession(ctx context.Context, nodeID, sessionID string) (domain.SessionSummary, error) {
	rows, err := s.shellCards(ctx, nodeID, sessionID, false)
	if err != nil {
		return domain.SessionSummary{}, err
	}
	return rows[0], nil
}

// ListShellUpserts reads a background session and its owner on the same snapshot.
func (s *Store) ListShellUpserts(ctx context.Context, nodeID, sessionID string) ([]domain.SessionSummary, error) {
	return s.shellCards(ctx, nodeID, sessionID, true)
}

func backgroundOwner(access db.SessionScheduleAccess) string {
	var bg domain.Background
	if access.Background == "" || json.Unmarshal([]byte(access.Background), &bg) != nil || bg.OwnerSessionID == access.SessionID {
		return ""
	}
	return bg.OwnerSessionID
}

func (s *Store) shellCards(ctx context.Context, nodeID, sessionID string, includeOwner bool) ([]domain.SessionSummary, error) {
	var cards []domain.SessionSummary
	err := s.withReaderTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		access, err := q.ScheduleAccess(ctx, sessionID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		owner := ""
		if includeOwner {
			owner = backgroundOwner(access)
		}
		rows, err := q.ListShellUpserts(ctx, db.ListShellUpsertsParams{Target: sessionID, Owner: owner})
		if err != nil {
			return mapSQLiteErr(err, "get shell session")
		}
		if len(rows) == 0 || rows[0].ID != sessionID {
			return domain.ErrNotFound
		}
		var signals map[string]db.ListScheduleSignalsRow
		if access.SessionID != "" {
			signals, err = scheduleSignals(ctx, tx, q, db.ListScheduleSignalsParams{Target: sessionID, Owner: owner})
			if err != nil {
				return err
			}
		}
		now := s.now()
		cards = make([]domain.SessionSummary, 0, len(rows))
		for _, row := range rows {
			summary, err := shellSummaryFromRow(nodeID, row, now)
			if err != nil {
				return err
			}
			if s.hasCRQs.Load() {
				crqs, err := listSessionChangeRequestsQuery(ctx, tx, row.ID)
				if err != nil {
					return err
				}
				if len(crqs) > 0 {
					summary.ChangeRequests = crqs
				}
			}
			summary.Task, err = getSessionTaskQuery(ctx, tx, row.ID)
			if err != nil {
				return err
			}
			applyScheduleSignal(&summary, signals[row.ID])
			cards = append(cards, summary)
		}
		return nil
	})
	return cards, err
}

func (s *Store) ListShellSnapshot(ctx context.Context) (domain.ShellSnapshot, error) {
	var snap domain.ShellSnapshot

	err := s.withReaderTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		meta, err := q.GetNodeMeta(ctx)
		if err != nil {
			return fmt.Errorf("get node meta: %w", err)
		}
		maxEventSeq, err := q.GetMaxStreamEventSeq(ctx)
		if err != nil {
			return fmt.Errorf("get max stream event seq: %w", err)
		}
		seq := max(meta.LastSeq, maxEventSeq)

		rows, err := q.ListShellSessions(ctx)
		if err != nil {
			return fmt.Errorf("list shell sessions: %w", err)
		}

		crqsBySession, err := listAllSessionChangeRequestsQuery(ctx, tx)
		if err != nil {
			return err
		}
		tasksBySession, err := listAllSessionTasksQuery(ctx, tx)
		if err != nil {
			return err
		}

		signals, err := scheduleSignals(ctx, tx, q, db.ListScheduleSignalsParams{})
		if err != nil {
			return err
		}
		now := s.now()
		items := make([]domain.SessionSummary, 0, len(rows))
		for _, r := range rows {
			summary, err := shellSummaryFromRow(meta.NodeID, r, now)
			if err != nil {
				return err
			}
			if crqs := crqsBySession[r.ID]; len(crqs) > 0 {
				summary.ChangeRequests = crqs
			}
			if task := tasksBySession[r.ID]; task != nil {
				summary.Task = task
			}
			applyScheduleSignal(&summary, signals[r.ID])
			items = append(items, summary)
		}

		snap = domain.ShellSnapshot{
			NodeID:    meta.NodeID,
			NodeEpoch: meta.NodeEpoch,
			Seq:       seq,
			Items:     items,
		}
		return nil
	})
	return snap, err
}

func (s *Store) PatchSession(ctx context.Context, cmd domain.PatchSessionCmd) (domain.Session, domain.StreamEvent, error) {
	if err := cmd.Validate(); err != nil {
		return domain.Session{}, domain.StreamEvent{}, err
	}

	var (
		sess domain.Session
		ev   domain.StreamEvent
	)

	err := s.withIntakeTxSQL(ctx, cmd.Intake, domain.IntakePatch, func(tx *sql.Tx, q *db.Queries) error {
		now := s.now()
		current, err := getSessionAtTx(ctx, tx, q, cmd.SessionID, now)
		if err != nil {
			return err
		}
		if cmd.Title != nil {
			current.Title = *cmd.Title
			current.TitleManual = true
		}
		if cmd.ModelID != nil {
			current.ModelID = *cmd.ModelID
		}
		if cmd.ThinkingLevel != nil {
			current.ThinkingLevel = *cmd.ThinkingLevel
		}
		if cmd.ServiceTier != nil {
			current.ServiceTier = *cmd.ServiceTier
		}
		if cmd.PermissionMode != nil {
			current.PermissionMode = *cmd.PermissionMode
		}
		if err := applyArchivePatchTx(ctx, q, cmd, &current, now); err != nil {
			return err
		}
		if err := applySnoozePatch(cmd, &current, now); err != nil {
			return err
		}

		nowStr := formatTime(now)
		affected, err := q.UpdateSessionMeta(ctx, db.UpdateSessionMetaParams{
			Title:          current.Title,
			TitleManual:    boolToInt64(current.TitleManual),
			ModelID:        current.ModelID,
			ThinkingLevel:  current.ThinkingLevel,
			ServiceTier:    current.ServiceTier,
			PermissionMode: current.PermissionMode,
			ArchivedAt:     ptrTimeToNull(current.ArchivedAt),
			UpdatedAt:      nowStr,
			ID:             cmd.SessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "update session meta")
		}
		if affected == 0 {
			return fmt.Errorf("patch session %q: %w", cmd.SessionID, domain.ErrNotFound)
		}
		if cmd.Snooze != nil || current.ArchivedAt != nil {
			if err := syncSessionSnoozeTx(ctx, q, current, nowStr); err != nil {
				return err
			}
		}
		if cmd.TaskPatch != nil {
			if err := syncSessionTaskTx(ctx, tx, cmd.SessionID, cmd.TaskPatch.Task, nowStr); err != nil {
				return err
			}
		}

		sess, err = getSessionAtTx(ctx, tx, q, cmd.SessionID, now)
		if err != nil {
			return err
		}

		ev, err = s.appendEventTx(ctx, q, cmd.SessionID, rootStreamID(cmd.SessionID), "", domain.StreamEventKindSession, domain.SessionEventPayload{
			Kind:    domain.StreamEventKindSession,
			Action:  domain.SessionMutationUpdated,
			Session: &sess,
		}, now)
		if err != nil {
			return err
		}
		if cmd.MutatesArchive() {
			rev := ev.Seq
			sess.ArchiveRevision = &rev
			if sess.Analysis != nil {
				err = q.SignalAnalysisChange(ctx, db.SignalAnalysisChangeParams{SessionID: cmd.SessionID, Seq: ev.Seq})
			} else {
				err = q.InvalidateScheduleChecks(ctx, db.InvalidateScheduleChecksParams{SessionID: cmd.SessionID, Seq: ev.Seq})
			}
			if err != nil {
				return err
			}
			if sess.ArchivedAt == nil {
				return q.WakeWatches(ctx, cmd.SessionID)
			}
		}
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: cmd.SessionID, Seq: ev.Seq}
	})
	return sess, ev, err
}

// applyArchivePatchTx validates and applies either guardedArchive or legacy
// archived transitions through a single block/confirmation policy check.
func applyArchivePatchTx(
	ctx context.Context,
	q *db.Queries,
	cmd domain.PatchSessionCmd,
	current *domain.Session,
	now time.Time,
) error {
	if !cmd.MutatesArchive() {
		return nil
	}
	if current.Kind == domain.SessionKindSubagent {
		return fmt.Errorf("%w: subagent sessions cannot be archived", domain.ErrBadRequest)
	}
	var (
		hide             bool
		confirm          bool
		checkRevision    bool
		expectedRevision int64
	)
	if cmd.GuardedArchive != nil {
		hide = cmd.GuardedArchive.Action == domain.GuardedArchiveActionHide
		confirm = cmd.GuardedArchive.Confirm
		checkRevision = true
		expectedRevision = cmd.GuardedArchive.ExpectedRevision
	} else {
		hide = *cmd.Archived
	}

	if checkRevision || hide {
		policy, err := getArchivePolicyTx(ctx, q, cmd.SessionID)
		if err != nil {
			return err
		}
		if checkRevision && policy.Revision != expectedRevision {
			return fmt.Errorf(
				"archive revision mismatch (expected %d, current %d): %w",
				expectedRevision,
				policy.Revision,
				domain.ErrConflict,
			)
		}
		if hide {
			if err := checkArchiveHidePolicy(policy, confirm); err != nil {
				return err
			}
		}
	}

	if hide {
		if current.ArchivedAt == nil {
			t := now
			current.ArchivedAt = &t
		}
	} else {
		current.ArchivedAt = nil
	}
	return nil
}

func checkArchiveHidePolicy(policy domain.ArchivePolicy, confirmed bool) error {
	if policy.BlockedBy != "" {
		return fmt.Errorf("session cannot be archived while %s: %w", policy.BlockedBy, domain.ErrConflict)
	}
	if policy.RequiresConfirmation && !confirmed {
		return fmt.Errorf("archiving session requires explicit confirmation: %w", domain.ErrConflict)
	}
	return nil
}

// restoreSessionFromArchiveTx atomically clears archived_at inside an active
// write transaction and reports whether the session actually transitioned from archived.
func restoreSessionFromArchiveTx(ctx context.Context, q *db.Queries, sessionID, updatedAt string) (bool, error) {
	affected, err := q.ClearSessionArchivedAt(ctx, db.ClearSessionArchivedAtParams{
		UpdatedAt: updatedAt,
		ID:        sessionID,
	})
	if err != nil {
		return false, mapSQLiteErr(err, "restore session from archive")
	}
	return affected > 0, nil
}

func (s *Store) UpdateSessionRuntime(
	ctx context.Context,
	sessionID string,
	status domain.SessionStatus,
	nativeSessionID *string,
) (domain.Session, domain.StreamEvent, error) {
	return s.updateSessionRuntime(ctx, sessionID, status, nativeSessionID, false)
}

// RecordOpenedNativeSession saves the new ID and local origin before a turn can
// write to the harness. A later missing session can be replaced only if no
// delivery or runtime event gives evidence of native history.
func (s *Store) RecordOpenedNativeSession(
	ctx context.Context,
	sessionID string,
	status domain.SessionStatus,
	nativeSessionID string,
) (domain.Session, domain.StreamEvent, error) {
	return s.updateSessionRuntime(ctx, sessionID, status, &nativeSessionID, true)
}

func (s *Store) updateSessionRuntime(
	ctx context.Context,
	sessionID string,
	status domain.SessionStatus,
	nativeSessionID *string,
	recordOrigin bool,
) (domain.Session, domain.StreamEvent, error) {
	var (
		sess domain.Session
		ev   domain.StreamEvent
	)

	err := s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		now := s.now()
		current, err := getSessionAtTx(ctx, tx, q, sessionID, now)
		if err != nil {
			return err
		}

		nativeID := current.NativeSessionID
		if nativeSessionID != nil {
			nativeID = *nativeSessionID
		}
		if recordOrigin && status == "" {
			status = current.Status
			if status == "" {
				status = domain.SessionStatusInterrupted
			}
		}

		affected, err := q.UpdateSessionRuntime(ctx, db.UpdateSessionRuntimeParams{
			Status:          string(status),
			NativeSessionID: nativeID,
			UpdatedAt:       formatTime(now),
			ID:              sessionID,
		})
		if err != nil {
			return mapSQLiteErr(err, "update session runtime")
		}
		if affected == 0 {
			return fmt.Errorf("update session runtime %q: %w", sessionID, domain.ErrNotFound)
		}

		// Auto-wake a snoozed (non-archived) session when it enters a new
		// attention-requiring status (waiting_input or error).
		if _, err := maybeAutoWakeOnStatusTx(ctx, q, current, status, formatTime(now)); err != nil {
			return err
		}

		if recordOrigin {
			if err := q.RecordOpenedNativeSession(ctx, db.RecordOpenedNativeSessionParams{
				SessionID: sessionID, NativeSessionID: nativeID,
			}); err != nil {
				return mapSQLiteErr(err, "record native session origin")
			}
			if nativeID != "" {
				if err := q.SyncOpenedSessionHarnessThread(ctx, db.SyncOpenedSessionHarnessThreadParams{
					SessionID:       sessionID,
					Harness:         current.Harness,
					NativeSessionID: nativeID,
					UpdatedAt:       formatTime(now),
				}); err != nil {
					return mapSQLiteErr(err, "sync opened session harness thread")
				}
			}
		}

		sess, err = getSessionAtTx(ctx, tx, q, sessionID, now)
		if err != nil {
			return err
		}

		ev, err = s.appendEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindSession, domain.SessionEventPayload{
			Kind:    domain.StreamEventKindSession,
			Action:  domain.SessionMutationUpdated,
			Session: &sess,
		}, now)
		return err
	})
	return sess, ev, err
}

func (s *Store) DeleteSession(ctx context.Context, sessionID string) (domain.DeleteResult, error) {
	return s.DeleteSessionCommand(ctx, sessionID, nil)
}

func (s *Store) DeleteSessionCommand(ctx context.Context, sessionID string, intake *domain.IntakeIdentity) (domain.DeleteResult, error) {
	var res domain.DeleteResult

	err := s.withIntakeTxSQL(ctx, intake, domain.IntakeDelete, func(tx *sql.Tx, q *db.Queries) error {
		if err := checkAnalysisAccess(ctx, q, sessionID); err != nil {
			return err
		}
		sessRow, err := q.GetSessionByID(ctx, sessionID)
		if err != nil {
			return mapSQLiteErr(err, "delete session lookup")
		}
		if err := q.PreserveDeletedCreateCommands(ctx, sessionID); err != nil {
			return fmt.Errorf("preserve deleted create commands: %w", err)
		}
		if err := q.PreserveDeletedCommandKeys(ctx, sessionID); err != nil {
			return fmt.Errorf("preserve deleted command keys: %w", err)
		}
		if err := q.MarkCommandTargetsDeleted(ctx, sessionID); err != nil {
			return fmt.Errorf("preserve command outcomes on deletion: %w", err)
		}
		seq, err := q.IncrementLastSeq(ctx)
		if err != nil {
			return fmt.Errorf("allocate deletion sequence: %w", err)
		}
		// The origin link is still available until the target is deleted.
		access, aErr := q.ScheduleAccess(ctx, sessionID)
		if aErr != nil && !errors.Is(aErr, sql.ErrNoRows) {
			return fmt.Errorf("read schedule access before delete: %w", aErr)
		}
		ownerSessionID := backgroundOwner(access)
		if ownerSessionID != "" {
			if err = q.PreserveInboxWarning(ctx, sessionID); err != nil {
				return err
			}
		}
		if err = q.SignalAnalysisChange(ctx, db.SignalAnalysisChangeParams{SessionID: sessionID, Seq: seq}); err != nil {
			return err
		}
		if err = q.DetachDeletedAnalysis(ctx, db.DetachDeletedAnalysisParams{SessionID: sessionID, Seq: seq}); err != nil {
			return err
		}
		secretStorageNames, err := q.ListSessionSecretStorageNames(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("list session secret files before delete: %w", err)
		}
		affected, err := q.DeleteSessionByID(ctx, sessionID)
		if err != nil {
			return mapSQLiteErr(err, "delete session")
		}
		if affected == 0 {
			return fmt.Errorf("delete session %q: %w", sessionID, domain.ErrNotFound)
		}

		if err = s.settleDeletedTx(ctx, q, sessionID, seq); err != nil {
			return fmt.Errorf("settle deleted analysis attempts: %w", err)
		}

		res = domain.DeleteResult{
			SessionID:          sessionID,
			Kind:               domain.SessionKind(sessRow.Kind),
			Deleted:            true,
			Seq:                seq,
			SecretStorageNames: secretStorageNames,
			OwnerSessionID:     ownerSessionID,
		}
		return nil
	}, func() domain.IntakeResult {
		return domain.IntakeResult{SessionID: sessionID, Seq: res.Seq, TargetDeleted: true}
	})
	return res, err
}

func (s *Store) LookupCreateReplay(ctx context.Context, commandID, bodyHash string) (*domain.CreateSessionResult, error) {
	var result *domain.CreateSessionResult
	err := s.withReaderTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		replay, err := lookupCreateReplayTx(ctx, tx, q, commandID, bodyHash, s.now())
		result = replay
		return err
	})
	return result, err
}

func (s *Store) LookupCreateReceipt(ctx context.Context, commandID string) (string, error) {
	if strings.TrimSpace(commandID) == "" {
		return "", fmt.Errorf("%w: commandId is required", domain.ErrBadRequest)
	}
	receipt, err := findReceiptTx(ctx, db.New(s.readers), commandID, opCreateSession, "")
	if err != nil {
		return "", err
	}
	if receipt == nil {
		return "", fmt.Errorf("create command receipt %q: %w", commandID, domain.ErrNotFound)
	}
	return receipt.SessionID, nil
}

func lookupCreateReplayTx(ctx context.Context, dbtx db.DBTX, q *db.Queries, commandID, bodyHash string, now time.Time) (*domain.CreateSessionResult, error) {
	if commandID == "" {
		return nil, nil
	}
	receipt, err := lookupReceiptTx(ctx, q, commandID, opCreateSession, "", bodyHash)
	if err != nil {
		return nil, err
	}
	if receipt != nil {
		sess, err := getSessionAtTx(ctx, dbtx, q, receipt.SessionID, now)
		if err != nil {
			return nil, err
		}
		return &domain.CreateSessionResult{CommandID: commandID, Session: sess}, nil
	}

	// Deleting a session removes its full receipt with the other session data.
	// Keep the command key reserved so delayed retries cannot recreate it.
	deletedHash, err := q.GetDeletedCreateCommandHash(ctx, commandID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get deleted create command: %w", err)
	}
	if deletedHash != bodyHash {
		return nil, receiptConflict(commandID)
	}
	return nil, fmt.Errorf("session for create command %q was deleted: %w", commandID, domain.ErrNotFound)
}

func getSessionAtTx(ctx context.Context, dbtx db.DBTX, q *db.Queries, sessionID string, now time.Time) (domain.Session, error) {
	row, err := q.GetSessionByID(ctx, sessionID)
	if err != nil {
		return domain.Session{}, mapSQLiteErr(err, "get session")
	}
	sess, err := sessionFromRow(row)
	if err != nil {
		return domain.Session{}, err
	}
	access, err := q.ScheduleAccess(ctx, sessionID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.Session{}, err
	}
	sess.Background = access.Background != ""
	if access.Analysis != "" {
		if domain.IsAgent(ctx) || domain.IsLegacyPeer(ctx) && access.Background != "" {
			return domain.Session{}, domain.ErrForbidden
		}
		if err = json.Unmarshal([]byte(access.Analysis), &sess.Analysis); err != nil || sess.Analysis == nil {
			return domain.Session{}, domain.ErrForbidden
		}
	}
	if err := attachSessionSnoozeTx(ctx, q, &sess, now); err != nil {
		return domain.Session{}, err
	}
	if err := attachSessionTaskTx(ctx, dbtx, &sess); err != nil {
		return domain.Session{}, err
	}
	return sess, nil
}

func getSessionInputSettingsTx(
	ctx context.Context,
	q *db.Queries,
	sessionID string,
) (*domain.ExecutionSettings, bool, error) {
	row, err := q.GetSessionInputSettings(ctx, sessionID)
	if err != nil {
		return nil, false, mapSQLiteErr(err, "get session input settings")
	}
	return &domain.ExecutionSettings{
		Harness:        row.Harness,
		ModelID:        row.ModelID,
		ThinkingLevel:  row.ThinkingLevel,
		ServiceTier:    row.ServiceTier,
		PermissionMode: row.PermissionMode,
	}, row.QueuePaused != 0, nil
}

func sessionFromRow(r db.GetSessionByIDRow) (domain.Session, error) {
	createdAt, err := parseTime(r.CreatedAt)
	if err != nil {
		return domain.Session{}, fmt.Errorf("parse session created_at: %w", err)
	}
	updatedAt, err := parseTime(r.UpdatedAt)
	if err != nil {
		return domain.Session{}, fmt.Errorf("parse session updated_at: %w", err)
	}
	archivedAt, err := nullTimeToPtr(r.ArchivedAt)
	if err != nil {
		return domain.Session{}, fmt.Errorf("parse session archived_at: %w", err)
	}
	deletedAt, err := nullTimeToPtr(r.DeletedAt)
	if err != nil {
		return domain.Session{}, fmt.Errorf("parse session deleted_at: %w", err)
	}

	return domain.Session{
		ID:                     r.ID,
		Title:                  r.Title,
		TitleManual:            r.TitleManual != 0,
		Kind:                   domain.SessionKind(r.Kind),
		ParentNodeID:           r.ParentNodeID,
		ParentSessionID:        r.ParentSessionID,
		SubagentDepth:          int(r.SubagentDepth),
		Harness:                r.Harness,
		NativeSessionID:        r.NativeSessionID,
		PendingHandoffPath:     r.PendingHandoffPath,
		WorkspaceDir:           r.WorkspaceDir,
		ModelID:                r.ModelID,
		ThinkingLevel:          r.ThinkingLevel,
		ServiceTier:            r.ServiceTier,
		PermissionMode:         r.PermissionMode,
		Status:                 domain.SessionStatus(r.Status),
		QueuePaused:            r.QueuePaused != 0,
		ActiveLaunchID:         r.ActiveLaunchID,
		HasUncertain:           r.HasUncertain != 0,
		SandboxRestartRequired: r.SandboxRestartRequired != 0,
		ArchivedAt:             archivedAt,
		DeletedAt:              deletedAt,
		CreatedAt:              createdAt,
		UpdatedAt:              updatedAt,
	}, nil
}

func insertSessionRoot(ctx context.Context, q *db.Queries, sessionID string, cmd domain.CreateSessionCmd, nowStr string) error {
	kind := cmd.Kind
	if kind == "" {
		kind = domain.SessionKindUser
	}
	if err := q.InsertSession(ctx, db.InsertSessionParams{
		ID:                     sessionID,
		Title:                  cmd.Title,
		TitleManual:            boolToInt64(cmd.TitleManual),
		Harness:                cmd.Harness,
		NativeSessionID:        "",
		WorkspaceDir:           cmd.WorkspaceDir,
		ModelID:                cmd.ModelID,
		ThinkingLevel:          cmd.ThinkingLevel,
		ServiceTier:            cmd.ServiceTier,
		PermissionMode:         cmd.PermissionMode,
		Status:                 string(domain.SessionStatusIdle),
		Kind:                   string(kind),
		ParentNodeID:           cmd.ParentNodeID,
		ParentSessionID:        cmd.ParentSessionID,
		SubagentDepth:          int64(cmd.SubagentDepth),
		QueuePaused:            0,
		ActiveLaunchID:         0,
		SandboxRestartRequired: 0,
		CreatedAt:              nowStr,
		UpdatedAt:              nowStr,
		StatusChangedAt:        nowStr,
	}); err != nil {
		return mapSQLiteErr(err, "insert session")
	}

	// Seam 1: create initial root stream in the same transaction.
	if _, err := q.UpsertStream(ctx, db.UpsertStreamParams{
		ID:               rootStreamID(sessionID),
		SessionID:        sessionID,
		ParentStreamID:   "",
		ParentToolCallID: "",
		Role:             string(domain.StreamRoleRoot),
		Title:            cmd.Title,
		Harness:          cmd.Harness,
		ModelID:          cmd.ModelID,
		Status:           string(domain.StreamStatusRunning),
		StartedAt:        nowStr,
	}); err != nil {
		return mapSQLiteErr(err, "insert root stream")
	}
	if err := q.InitSessionResultProjection(ctx, sessionID); err != nil {
		return mapSQLiteErr(err, "init session result projection")
	}

	return nil
}
