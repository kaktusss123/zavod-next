package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/kaktusss123/zavod-next/internal/domain"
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
		created, err := legacy.CreateSession(ctx, domain.CreateSessionCmd{
			CommandID: "create-" + tc.id, SessionID: tc.id, Harness: "codex",
		})
		if err != nil {
			t.Fatal(err)
		}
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
			lease, err := legacy.BeginDirectInput(ctx, domain.BeginDirectInputReq{
				CommandID: "send-" + tc.id, SessionID: tc.id, StreamID: rootStreamID(tc.id),
				Mode: domain.InputModeSend, Text: "input",
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.attempt != domain.DeliveryStateDispatching {
				if _, err := legacy.FinishDelivery(ctx, lease.Attempt.AttemptID, tc.attempt, ""); err != nil {
					t.Fatal(err)
				}
			}
		}

		// The persisted legacy envelope uses lower-case "session" and Go field
		// names inside it. Exercise contradictory records using those exact paths.
		switch tc.alter {
		case "initial":
			_, err = writer.ExecContext(ctx, `UPDATE stream_events
				SET payload_json = json_set(payload_json, '$.session.NativeSessionID', ?) WHERE seq = ?`, nativeID, created.Event.Seq)
		case "missing-open":
			_, err = writer.ExecContext(ctx, "DELETE FROM stream_events WHERE seq = ?", opened.Seq)
		case "different-id":
			_, err = writer.ExecContext(ctx, `UPDATE stream_events
				SET payload_json = json_set(payload_json, '$.session.NativeSessionID', 'other') WHERE seq = ?`, opened.Seq)
		case "receipt":
			_, err = writer.ExecContext(ctx, `UPDATE command_receipts
				SET result_json = json_set(result_json, '$.ID', 'another-session') WHERE session_id = ?`, tc.id)
		case "history":
			_, err = legacy.AppendEvents(ctx, tc.id, []domain.NewStreamEvent{{
				StreamID: "root", TurnID: "older-turn", Kind: domain.StreamEventKindMessage,
				PayloadJSON: json.RawMessage(`{"kind":"message","role":"assistant","text":"old history"}`),
			}})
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
}
