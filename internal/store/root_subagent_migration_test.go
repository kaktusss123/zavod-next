package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/kaktusss123/zavod-next/migrations"
)

func TestCleanupRootSubagentStreamsMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "root-subagent-cleanup.sqlite")
	writerDSN, _, err := buildDSNs(path)
	if err != nil {
		t.Fatal(err)
	}

	rawDB, err := sql.Open("sqlite", writerDSN)
	if err != nil {
		t.Fatal(err)
	}
	rawDB.SetMaxOpenConns(1)

	provider, err := goose.NewProvider(goose.DialectSQLite3, rawDB, migrations.FS)
	if err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 18); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}

	const (
		now       = "2026-12-12T22:00:00Z"
		sessionID = "sess-codex-1"
		nativeID  = "thread-root-1"
		realSubID = "thread-child-1"
	)
	execSQL := func(query string, args ...any) {
		t.Helper()
		if _, err := rawDB.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("exec %q: %v", query, err)
		}
	}

	execSQL(`INSERT INTO node_meta (id, node_id, node_epoch, last_seq, created_at) VALUES (1, 'node-1', 'epoch-1', 10, ?)`, now)
	execSQL(`INSERT INTO sessions (id, title, harness, native_session_id, status, created_at, updated_at) VALUES (?, 'Visualize', 'codex', ?, 'idle', ?, ?)`,
		sessionID, nativeID, now, now)
	execSQL(`INSERT INTO streams (id, session_id, role, title, harness, status, started_at) VALUES (?, ?, 'root', 'Main', 'codex', 'running', ?)`,
		sessionID+":root", sessionID, now)
	// Bogus /root subagent row whose ID matches sessions.native_session_id.
	execSQL(`INSERT INTO streams (id, session_id, parent_stream_id, parent_tool_call_id, role, title, harness, status, started_at) VALUES (?, ?, ?, 'call-root', 'subagent', '/root', 'codex', 'running', ?)`,
		nativeID, sessionID, realSubID, now)
	execSQL(`INSERT INTO stream_events (seq, session_id, stream_id, turn_id, kind, payload_json, created_at) VALUES (1, ?, ?, '', 'stream', '{}', ?)`,
		sessionID, nativeID, now)
	// Real completed subagent whose parent_stream_id was erroneously set to nativeID.
	execSQL(`INSERT INTO streams (id, session_id, parent_stream_id, parent_tool_call_id, role, title, harness, status, started_at, finished_at) VALUES (?, ?, ?, 'call-child', 'subagent', '/root/worker', 'codex', 'completed', ?, ?)`,
		realSubID, sessionID, nativeID, now, now)
	execSQL(`INSERT INTO stream_events (seq, session_id, stream_id, turn_id, kind, payload_json, created_at) VALUES (2, ?, ?, 't-1', 'message', '{"kind":"message","role":"assistant","text":"worker done"}', ?)`,
		sessionID, realSubID, now)

	var runningBefore int
	if err := rawDB.QueryRowContext(ctx, `SELECT running_subagents FROM shell_session_summaries WHERE id = ?`, sessionID).Scan(&runningBefore); err != nil {
		t.Fatal(err)
	}
	if runningBefore != 1 {
		t.Fatalf("running_subagents before migration = %d, want 1", runningBefore)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open after migration 19: %v", err)
	}
	defer func() { _ = st.Close() }()

	summary, err := st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession: %v", err)
	}
	if summary.RunningSubagentCount == nil || *summary.RunningSubagentCount != 0 {
		t.Fatalf("RunningSubagentCount after migration = %v, want 0", summary.RunningSubagentCount)
	}

	snap, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	if len(snap.Streams) != 2 {
		t.Fatalf("Streams count = %d, want 2 (root + real subagent): %+v", len(snap.Streams), snap.Streams)
	}
	for _, stream := range snap.Streams {
		if stream.ID == nativeID {
			t.Fatalf("bogus root subagent stream survived migration: %+v", stream)
		}
		if stream.ID == realSubID && stream.ParentStreamID != sessionID+":root" {
			t.Fatalf("real subagent parent_stream_id = %q, want %q", stream.ParentStreamID, sessionID+":root")
		}
	}
}
