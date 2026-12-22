package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

var _ domain.SessionForkStore = (*Store)(nil)

// CommitForkedSession atomically persists a newly forked top-level user session,
// its root stream, projects, task, copied non-secret root history, optional native
// thread lineage / pending handoff path, and initial session event in one transaction.
func (s *Store) CommitForkedSession(
	ctx context.Context,
	cmd domain.CommitForkedSessionCmd,
) (domain.Session, domain.StreamEvent, error) {
	if strings.TrimSpace(cmd.Harness) == "" {
		return domain.Session{}, domain.StreamEvent{}, fmt.Errorf("%w: harness is required", domain.ErrBadRequest)
	}

	var (
		created domain.Session
		sessEv  domain.StreamEvent
	)
	err := s.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		now := s.now()
		nowStr := formatTime(now)
		sessionID := strings.TrimSpace(cmd.SessionID)
		if sessionID == "" {
			sessionID = uuid.NewString()
		}

		if err := q.InsertSession(ctx, db.InsertSessionParams{
			ID:                     sessionID,
			Title:                  cmd.Title,
			TitleManual:            boolToInt64(cmd.TitleManual),
			Harness:                cmd.Harness,
			NativeSessionID:        cmd.NativeSessionID,
			WorkspaceDir:           cmd.WorkspaceDir,
			ModelID:                cmd.ModelID,
			ThinkingLevel:          cmd.ThinkingLevel,
			ServiceTier:            cmd.ServiceTier,
			PermissionMode:         cmd.PermissionMode,
			Status:                 string(domain.SessionStatusIdle),
			Kind:                   string(domain.SessionKindUser),
			ParentNodeID:           "",
			ParentSessionID:        "",
			SubagentDepth:          0,
			QueuePaused:            0,
			ActiveLaunchID:         0,
			SandboxRestartRequired: 0,
			CreatedAt:              nowStr,
			UpdatedAt:              nowStr,
			StatusChangedAt:        nowStr,
		}); err != nil {
			return mapSQLiteErr(err, "insert forked session")
		}

		if cmd.PendingHandoffPath != "" {
			if _, err := tx.ExecContext(ctx,
				`UPDATE sessions SET pending_handoff_path = ? WHERE id = ?`,
				cmd.PendingHandoffPath, sessionID,
			); err != nil {
				return mapSQLiteErr(err, "set forked session pending handoff path")
			}
		}

		rootID := rootStreamID(sessionID)
		if _, err := q.UpsertStream(ctx, db.UpsertStreamParams{
			ID:               rootID,
			SessionID:        sessionID,
			ParentStreamID:   "",
			ParentToolCallID: "",
			Role:             string(domain.StreamRoleRoot),
			Title:            cmd.Title,
			Harness:          cmd.Harness,
			ModelID:          cmd.ModelID,
			ThinkingLevel:    cmd.ThinkingLevel,
			Status:           string(domain.StreamStatusRunning),
			StartedAt:        nowStr,
		}); err != nil {
			return mapSQLiteErr(err, "insert forked root stream")
		}
		if err := q.InitSessionResultProjection(ctx, sessionID); err != nil {
			return mapSQLiteErr(err, "init forked session result projection")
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
				return mapSQLiteErr(err, "insert forked session project")
			}
		}

		if cmd.Task != nil {
			if err := syncSessionTaskTx(ctx, tx, sessionID, cmd.Task, nowStr); err != nil {
				return err
			}
		}

		var maxCopiedSeq int64
		for _, ev := range cmd.CopiedEvents {
			ts := ev.CreatedAt
			if ts.IsZero() {
				ts = now
			}
			appended, err := s.appendEventTx(ctx, q, sessionID, rootID, ev.TurnID, ev.Kind, ev.PayloadJSON, ts)
			if err != nil {
				return err
			}
			if appended.Seq > maxCopiedSeq {
				maxCopiedSeq = appended.Seq
			}
		}

		if cmd.NativeSessionID != "" {
			if err := q.RecordOpenedNativeSession(ctx, db.RecordOpenedNativeSessionParams{
				SessionID:       sessionID,
				NativeSessionID: cmd.NativeSessionID,
			}); err != nil {
				return mapSQLiteErr(err, "record forked native session origin")
			}
			if err := q.AdvanceSessionHarnessThreadSeq(ctx, db.AdvanceSessionHarnessThreadSeqParams{
				SessionID:       sessionID,
				Harness:         cmd.Harness,
				NativeSessionID: cmd.NativeSessionID,
				LastSeenSeq:     maxCopiedSeq,
				UpdatedAt:       nowStr,
			}); err != nil {
				return mapSQLiteErr(err, "record forked session harness thread")
			}
		}

		sess, ev, err := s.appendSessionUpdateWithSessionTx(ctx, tx, q, sessionID, now)
		if err != nil {
			return err
		}
		created = sess
		sessEv = ev
		return nil
	})
	if err != nil {
		return domain.Session{}, domain.StreamEvent{}, err
	}
	return created, sessEv, nil
}
