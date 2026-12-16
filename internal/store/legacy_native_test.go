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
		_, opened, err := legacy.UpdateSessionRuntime(ctx, tc.id, domain.SessionStatusIdle, &nativeID)
		if err != nil {
			t.Fatal(err)
		}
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
		// Build those records without the current command lookup tables.
		if err := q.InsertSession(ctx, db.InsertSessionParams{
			ID: id, Harness: "codex", Status: string(domain.SessionStatusIdle), CreatedAt: stamp, UpdatedAt: stamp,
		}); err != nil {
			return err
		}
		if _, err := q.UpsertStream(ctx, db.UpsertStreamParams{
			ID: rootStreamID(id), SessionID: id, Role: string(domain.StreamRoleRoot), Harness: "codex",
			Status: string(domain.StreamStatusRunning), StartedAt: stamp,
		}); err != nil {
			return err
		}
		sess, err := getSessionAtTx(ctx, tx, q, id, now)
		if err != nil {
			return err
		}
		created, err = st.appendSessionUpdateTx(ctx, tx, q, id, now)
		if err != nil {
			return err
		}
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
