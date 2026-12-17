package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
	"github.com/kaktusss123/zavod-next/migrations"
)

func TestUpgradeRecoversOnlyProvenLegacyNativeOrigins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "upgrade.sqlite")
	writerDSN, _, err := buildDSNs(path)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", writerDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	writer.SetMaxOpenConns(1)
	provider, err := goose.NewProvider(goose.DialectSQLite3, writer, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	// The legacy release has neither the origins table nor its backfill.
	if _, err := provider.UpTo(ctx, 2); err != nil {
		t.Fatal(err)
	}
	legacy := &Store{writer: writer, clock: time.Now}
	if err := legacy.initNodeMeta(ctx, "legacy-node", "legacy-epoch"); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		id      string
		attempt domain.DeliveryState
		alter   string
		want    bool
	}{
		{id: "crash-before-intake", want: true},
		{id: "pre-write-rejection", attempt: domain.DeliveryStateNotSent, want: true},
		{id: "delivered", attempt: domain.DeliveryStateDelivered},
		{id: "uncertain", attempt: domain.DeliveryStateUncertain},
		{id: "dispatching", attempt: domain.DeliveryStateDispatching},
		{id: "imported", alter: "initial"},
		{id: "unknown-with-rejection", attempt: domain.DeliveryStateNotSent, alter: "missing-open"},
		{id: "contradictory-id", alter: "different-id"},
		{id: "contradictory-receipt", alter: "receipt"},
		{id: "historical-message", alter: "history"},
	}
	for _, tc := range cases {
		created := seedLegacyCreate(t, ctx, legacy, tc.id)
		if _, err := legacy.ReserveLaunch(ctx, tc.id); err != nil {
			t.Fatal(err)
		}
		nativeID := "native-" + tc.id
		// In the legacy launch flow this was committed before BeginDirectInput.
		opened := seedLegacyRuntimeOpen(t, ctx, legacy, tc.id, nativeID)
		if tc.attempt != "" {
			seedLegacyDirectInput(t, ctx, legacy, tc.id, tc.attempt)
		}

		// The persisted legacy envelope uses lower-case "session" and Go field
		// names inside it. Exercise contradictory records using those exact paths.
		switch tc.alter {
		case "initial":
			_, err = writer.ExecContext(ctx, `UPDATE stream_events
				SET payload_json = json_set(payload_json, '$.session.NativeSessionID', ?) WHERE seq = ?`, nativeID, created.Seq)
		case "missing-open":
			_, err = writer.ExecContext(ctx, "DELETE FROM stream_events WHERE seq = ?", opened.Seq)
		case "different-id":
			_, err = writer.ExecContext(ctx, `UPDATE stream_events
				SET payload_json = json_set(payload_json, '$.session.NativeSessionID', 'other') WHERE seq = ?`, opened.Seq)
		case "receipt":
			_, err = writer.ExecContext(ctx, `UPDATE command_receipts
				SET result_json = json_set(result_json, '$.ID', 'another-session') WHERE session_id = ?`, tc.id)
		case "history":
			seedLegacyEvent(t, ctx, legacy, tc.id, "root", "older-turn", domain.StreamEventKindMessage,
				json.RawMessage(`{"kind":"message","role":"assistant","text":"old history"}`))
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	upgraded, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			allowed, err := upgraded.CanReplaceMissingNativeSession(ctx, tc.id, "")
			if err != nil || allowed != tc.want {
				t.Fatalf("replace missing native = %t, %v; want %t", allowed, err, tc.want)
			}
		})
	}

	// Existing creation receipts remain valid through the upgrade. Deleting a
	// legacy session via the upgraded Store reserves its original command key.
	const legacyID = "crash-before-intake"
	const legacyCommand = "create-" + legacyID
	replay, err := upgraded.LookupCreateReplay(ctx, legacyCommand, "")
	if err != nil || replay == nil || replay.Created || replay.Session.ID != legacyID {
		t.Fatalf("replayed legacy creation = %+v, %v", replay, err)
	}
	if _, err := upgraded.DeleteSession(ctx, legacyID); err != nil {
		t.Fatal(err)
	}
	if _, err := upgraded.LookupCreateReplay(ctx, legacyCommand, ""); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("replay deleted legacy creation = %v, want not found", err)
	}
	if _, err := upgraded.CreateSession(ctx, domain.CreateSessionCmd{CommandID: legacyCommand, Harness: "codex"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("recreate deleted legacy session = %v, want not found", err)
	}

}

func seedLegacyCreate(t *testing.T, ctx context.Context, st *Store, id string) domain.StreamEvent {
	t.Helper()
	var created domain.StreamEvent
	err := st.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		now := st.now()
		stamp := formatTime(now)
		// The v2 database only had the session, root stream, event and receipt.
		// Build those records using the v2 sessions schema without later columns or tables.
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO sessions (
				id, title, harness, native_session_id, workspace_dir,
				model_id, thinking_level, permission_mode, status,
				queue_paused, active_launch_id, sandbox_restart_required,
				archived_at, deleted_at, created_at, updated_at
			) VALUES (?, '', 'codex', '', '', '', '', '', ?, 0, 0, 0, NULL, NULL, ?, ?)`,
			id, string(domain.SessionStatusIdle), stamp, stamp,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO streams (
				id, session_id, parent_stream_id, parent_tool_call_id, role,
				title, harness, model_id, status, started_at, finished_at
			) VALUES (?, ?, '', '', ?, '', 'codex', '', ?, ?, NULL)`,
			rootStreamID(id), id, string(domain.StreamRoleRoot), string(domain.StreamStatusRunning), stamp,
		); err != nil {
			return err
		}
		sess, err := getLegacySessionV2Tx(ctx, tx, id)
		if err != nil {
			return err
		}
		ev, err := insertLegacyEventWithReturnTx(ctx, q, id, rootStreamID(id), "", domain.StreamEventKindSession, domain.SessionEventPayload{
			Kind:    domain.StreamEventKindSession,
			Action:  domain.SessionMutationUpdated,
			Session: &sess,
		}, now)
		if err != nil {
			return err
		}
		created = ev
		raw, err := json.Marshal(sess)
		if err != nil {
			return err
		}
		return q.InsertCommandReceipt(ctx, db.InsertCommandReceiptParams{
			CommandID: "create-" + id, SessionID: id, Operation: "create_session", ResultJson: string(raw), CreatedAt: stamp,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func seedLegacyRuntimeOpen(t *testing.T, ctx context.Context, st *Store, id, nativeID string) domain.StreamEvent {
	t.Helper()
	var opened domain.StreamEvent
	err := st.withWriterTxSQL(ctx, func(tx *sql.Tx, q *db.Queries) error {
		now := st.now()
		stamp := formatTime(now)
		if _, err := tx.ExecContext(ctx, `
			UPDATE sessions
			SET status = ?, native_session_id = ?, updated_at = ?
			WHERE id = ? AND deleted_at IS NULL`,
			string(domain.SessionStatusIdle), nativeID, stamp, id,
		); err != nil {
			return err
		}
		sess, err := getLegacySessionV2Tx(ctx, tx, id)
		if err != nil {
			return err
		}
		opened, err = insertLegacyEventWithReturnTx(ctx, q, id, rootStreamID(id), "", domain.StreamEventKindSession, domain.SessionEventPayload{
			Kind:    domain.StreamEventKindSession,
			Action:  domain.SessionMutationUpdated,
			Session: &sess,
		}, now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return opened
}

func getLegacySessionV2Tx(ctx context.Context, tx *sql.Tx, id string) (domain.Session, error) {
	var (
		sess                    domain.Session
		status                  string
		queuePaused             int64
		sandboxRestartRequired  int64
		createdAtStr, updatedAt string
	)
	if err := tx.QueryRowContext(ctx, `
		SELECT id, title, harness, native_session_id, workspace_dir,
			model_id, thinking_level, permission_mode, status,
			queue_paused, active_launch_id, sandbox_restart_required,
			created_at, updated_at
		FROM sessions
		WHERE id = ? AND deleted_at IS NULL`, id,
	).Scan(
		&sess.ID, &sess.Title, &sess.Harness, &sess.NativeSessionID, &sess.WorkspaceDir,
		&sess.ModelID, &sess.ThinkingLevel, &sess.PermissionMode, &status,
		&queuePaused, &sess.ActiveLaunchID, &sandboxRestartRequired,
		&createdAtStr, &updatedAt,
	); err != nil {
		return domain.Session{}, err
	}
	var err error
	if sess.CreatedAt, err = parseTime(createdAtStr); err != nil {
		return domain.Session{}, err
	}
	if sess.UpdatedAt, err = parseTime(updatedAt); err != nil {
		return domain.Session{}, err
	}
	sess.Status = domain.SessionStatus(status)
	sess.QueuePaused = queuePaused != 0
	sess.SandboxRestartRequired = sandboxRestartRequired != 0
	return sess, nil
}

func insertLegacyEventWithReturnTx(ctx context.Context, q *db.Queries, sessionID, streamID, turnID string, kind domain.StreamEventKind, payload any, now time.Time) (domain.StreamEvent, error) {
	seq, err := q.IncrementLastSeq(ctx)
	if err != nil {
		return domain.StreamEvent{}, err
	}
	raw, err := marshalPayload(payload)
	if err != nil {
		return domain.StreamEvent{}, err
	}
	if err := q.InsertStreamEvent(ctx, db.InsertStreamEventParams{
		Seq:         seq,
		SessionID:   sessionID,
		StreamID:    streamID,
		TurnID:      turnID,
		Kind:        string(kind),
		PayloadJson: string(raw),
		CreatedAt:   formatTime(now),
	}); err != nil {
		return domain.StreamEvent{}, err
	}
	return domain.StreamEvent{
		Seq:         seq,
		SessionID:   sessionID,
		StreamID:    streamID,
		TurnID:      turnID,
		Kind:        kind,
		PayloadJSON: raw,
		CreatedAt:   now,
	}, nil
}

func seedLegacyDirectInput(t *testing.T, ctx context.Context, st *Store, sessionID string, state domain.DeliveryState) {
	t.Helper()
	err := st.withWriterTx(ctx, func(q *db.Queries) error {
		now := st.now()
		stamp := formatTime(now)
		attemptID := "attempt-" + sessionID
		commandID := "send-" + sessionID
		var finishedAt sql.NullString
		if state != domain.DeliveryStateDispatching {
			finishedAt = sql.NullString{String: stamp, Valid: true}
		}
		// Insert v2 delivery and root event rows directly without touching newer projection tables.
		if err := q.InsertDeliveryAttempt(ctx, db.InsertDeliveryAttemptParams{
			AttemptID:     attemptID,
			SessionID:     sessionID,
			SourceKind:    string(domain.DeliverySourceInput),
			SourceID:      commandID,
			SourceVersion: 1,
			State:         string(state),
			ErrorCode:     "",
			CreatedAt:     stamp,
			FinishedAt:    finishedAt,
		}); err != nil {
			return err
		}
		if err := insertLegacyEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind:              domain.StreamEventKindMessage,
			Role:              "user",
			Text:              "input",
			DeliveryAttemptID: attemptID,
			DeliveryState:     domain.DeliveryStateDispatching,
		}, stamp); err != nil {
			return err
		}
		if state != domain.DeliveryStateDispatching {
			if err := insertLegacyEventTx(ctx, q, sessionID, rootStreamID(sessionID), "", domain.StreamEventKindTurn, domain.TurnEventPayload{
				Kind:              domain.StreamEventKindTurn,
				Status:            turnStatusForDelivery(state),
				DeliveryAttemptID: attemptID,
				DeliveryState:     state,
			}, stamp); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func seedLegacyEvent(t *testing.T, ctx context.Context, st *Store, sessionID, streamID, turnID string, kind domain.StreamEventKind, payload any) {
	t.Helper()
	err := st.withWriterTx(ctx, func(q *db.Queries) error {
		return insertLegacyEventTx(ctx, q, sessionID, resolveStreamID(sessionID, streamID), turnID, kind, payload, formatTime(st.now()))
	})
	if err != nil {
		t.Fatal(err)
	}
}

func insertLegacyEventTx(ctx context.Context, q *db.Queries, sessionID, streamID, turnID string, kind domain.StreamEventKind, payload any, stamp string) error {
	seq, err := q.IncrementLastSeq(ctx)
	if err != nil {
		return err
	}
	raw, err := marshalPayload(payload)
	if err != nil {
		return err
	}
	return q.InsertStreamEvent(ctx, db.InsertStreamEventParams{
		Seq:         seq,
		SessionID:   sessionID,
		StreamID:    streamID,
		TurnID:      turnID,
		Kind:        string(kind),
		PayloadJson: string(raw),
		CreatedAt:   stamp,
	})
}
