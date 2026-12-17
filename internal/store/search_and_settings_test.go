package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
	"modernc.org/sqlite"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/migrations"
)

func mustMarshalPayload(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return b
}

func TestSearchSessionsFTS5AndNodeSettingsCAS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := Open(ctx, filepath.Join(t.TempDir(), "fts5.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// 1. Create two sessions and append finalized + delta messages.
	res1, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Отладка будильника snooze",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession 1: %v", err)
	}
	res2, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Сборка релиза",
		Harness: "agy",
	})
	if err != nil {
		t.Fatalf("CreateSession 2: %v", err)
	}

	// Delta chunks must NOT pollute FTS5; finalized messages MUST be indexed.
	if _, err := st.AppendEvents(ctx, res1.Session.ID, []domain.NewStreamEvent{
		{
			StreamID: rootStreamID(res1.Session.ID),
			TurnID:   "turn-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind:  domain.StreamEventKindMessage,
				Role:  "assistant",
				Text:  "deltaOnlyKeywordXYZ",
				Delta: true,
			}),
		},
		{
			StreamID: rootStreamID(res1.Session.ID),
			TurnID:   "turn-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "Проверили синхронизацию WebSocket и исправили гонку при старте каталога.",
			}),
		},
	}); err != nil {
		t.Fatalf("AppendEvents 1: %v", err)
	}

	if _, err := st.AppendEvents(ctx, res2.Session.ID, []domain.NewStreamEvent{
		{
			StreamID: rootStreamID(res2.Session.ID),
			TurnID:   "turn-2",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "user",
				Text: "Обновили тарифы моделей gpt-5.4-mini и добавили клонирование.",
			}),
		},
	}); err != nil {
		t.Fatalf("AppendEvents 2: %v", err)
	}

	// Delta text is ignored.
	deltaRes, err := st.SearchSessions(ctx, "local", "deltaOnlyKeywordXYZ", 10, true)
	if err != nil {
		t.Fatalf("SearchSessions delta: %v", err)
	}
	if len(deltaRes.Hits) != 0 {
		t.Fatalf("expected 0 hits for delta-only text, got %+v", deltaRes.Hits)
	}

	// Cyrillic prefix search matches finalized message body & builds snippet.
	msgRes, err := st.SearchSessions(ctx, "local", "синхронизац WebSocket", 10, true)
	if err != nil {
		t.Fatalf("SearchSessions message: %v", err)
	}
	if len(msgRes.Hits) != 1 || msgRes.Hits[0].SessionID != res1.Session.ID || msgRes.Hits[0].Role != "assistant" {
		t.Fatalf("unexpected message search hits: %+v", msgRes.Hits)
	}
	if !strings.Contains(msgRes.Hits[0].Snippet, "WebSocket") {
		t.Fatalf("expected snippet to include match, got %q", msgRes.Hits[0].Snippet)
	}

	// Hyphenated / punctuated query must never trigger FTS5 syntax error.
	punctRes, err := st.SearchSessions(ctx, "local", `gpt-5.4-mini "OR" :*`, 10, true)
	if err != nil {
		t.Fatalf("SearchSessions punctuated: %v", err)
	}
	if punctRes.Hits == nil {
		t.Fatalf("expected non-nil hits slice")
	}

	hypRes, err := st.SearchSessions(ctx, "local", "gpt-5.4-mini", 10, true)
	if err != nil {
		t.Fatalf("SearchSessions hyphenated: %v", err)
	}
	if len(hypRes.Hits) != 1 || hypRes.Hits[0].SessionID != res2.Session.ID {
		t.Fatalf("unexpected hyphenated hits: %+v", hypRes.Hits)
	}

	// Archiving session 2 hides it when includeArchived=false, keeps it when true.
	arch := true
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: res2.Session.ID,
		Archived:  &arch,
	}); err != nil {
		t.Fatalf("PatchSession archive: %v", err)
	}
	noArch, err := st.SearchSessions(ctx, "local", "gpt-5.4-mini", 10, false)
	if err != nil || len(noArch.Hits) != 0 {
		t.Fatalf("expected archived session excluded when includeArchived=false, got %+v (%v)", noArch.Hits, err)
	}
	withArch, err := st.SearchSessions(ctx, "local", "gpt-5.4-mini", 10, true)
	if err != nil || len(withArch.Hits) != 1 || !withArch.Hits[0].Archived {
		t.Fatalf("expected archived hit when includeArchived=true, got %+v (%v)", withArch.Hits, err)
	}

	// Deleting session 1 removes all its FTS5 entries immediately via trigger.
	if _, err := st.DeleteSession(ctx, res1.Session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	afterDel, err := st.SearchSessions(ctx, "local", "WebSocket", 10, true)
	if err != nil || len(afterDel.Hits) != 0 {
		t.Fatalf("expected deleted session removed from FTS5, got %+v (%v)", afterDel.Hits, err)
	}

	// Delta-only assistant chunks (agy style) are indexed on terminal turn event.
	resAgy, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Agy streaming session",
		Harness: "agy",
	})
	if err != nil {
		t.Fatalf("CreateSession agy: %v", err)
	}
	agyEvents := make([]domain.NewStreamEvent, 0, 5)
	for _, chunk := range []string{"Streaming ", "café ", "Quant", "umAgyNeedle done."} {
		agyEvents = append(agyEvents, domain.NewStreamEvent{
			StreamID: rootStreamID(resAgy.Session.ID),
			TurnID:   "turn-agy-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind:  domain.StreamEventKindMessage,
				Role:  "assistant",
				Text:  chunk,
				Delta: true,
			}),
		})
	}
	agyEvents = append(agyEvents, domain.NewStreamEvent{
		StreamID: rootStreamID(resAgy.Session.ID),
		TurnID:   "turn-agy-1",
		Kind:     domain.StreamEventKindTurn,
		PayloadJSON: mustMarshalPayload(t, domain.TurnEventPayload{
			Kind:   domain.StreamEventKindTurn,
			Status: domain.TurnStatusCompleted,
		}),
	})
	if _, err := st.AppendEvents(ctx, resAgy.Session.ID, agyEvents); err != nil {
		t.Fatalf("AppendEvents agy: %v", err)
	}
	agyRes, err := st.SearchSessions(ctx, "local", `"cafe", QuantumAgyNeedle`, 10, true)
	if err != nil || len(agyRes.Hits) != 1 || agyRes.Hits[0].SessionID != resAgy.Session.ID || agyRes.Hits[0].TurnID != "turn-agy-1" {
		t.Fatalf("expected agy delta-only + diacritic/punct hit, got %+v (%v)", agyRes.Hits, err)
	}

	// Many matching messages in one session must not crowd out another matching session.
	resNoisy, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Noisy session",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession noisy: %v", err)
	}
	noisyEvents := make([]domain.NewStreamEvent, 0, 60)
	for i := range 60 {
		noisyEvents = append(noisyEvents, domain.NewStreamEvent{
			StreamID: rootStreamID(resNoisy.Session.ID),
			TurnID:   "turn-noisy",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "CrowdTestToken occurrence " + string(rune('a'+(i%26))),
			}),
		})
	}
	if _, err := st.AppendEvents(ctx, resNoisy.Session.ID, noisyEvents); err != nil {
		t.Fatalf("AppendEvents noisy: %v", err)
	}
	resQuiet, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "CrowdTestToken title session",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession quiet: %v", err)
	}
	crowdRes, err := st.SearchSessions(ctx, "local", "CrowdTestToken", 10, true)
	if err != nil || len(crowdRes.Hits) != 2 {
		t.Fatalf("expected both noisy and quiet sessions in deduplicated SQL search, got %+v (%v)", crowdRes.Hits, err)
	}
	foundQuiet := false
	for _, h := range crowdRes.Hits {
		if h.SessionID == resQuiet.Session.ID {
			foundQuiet = true
		}
	}
	if !foundQuiet {
		t.Fatalf("quiet session %s was crowded out by noisy session hits: %+v", resQuiet.Session.ID, crowdRes.Hits)
	}

	// Secret child stream hit ranked #1 must not shadow a public root hit in the same session.
	resMixed, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Mixed public and secret child session",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession mixed: %v", err)
	}
	secretChildID := resMixed.Session.ID + ":secret-child"
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:             secretChildID,
		SessionID:      resMixed.Session.ID,
		ParentStreamID: rootStreamID(resMixed.Session.ID),
		Role:           domain.StreamRoleSubagent,
		Title:          "secret worker",
		Harness:        "codex",
		Status:         domain.StreamStatusCompleted,
	}); err != nil {
		t.Fatalf("UpsertStream secret child: %v", err)
	}
	if _, err := st.AppendEvents(ctx, resMixed.Session.ID, []domain.NewStreamEvent{
		{
			StreamID: rootStreamID(resMixed.Session.ID),
			TurnID:   "turn-mixed-root",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "PublicRootHitShadowCheck mentioned once in root stream.",
			}),
		},
		{
			StreamID:         rootStreamID(resMixed.Session.ID),
			TurnID:           "turn-mixed-root",
			Kind:             domain.StreamEventKindToolCall,
			SecretToolCallID: "tc-secret-child",
			PayloadJSON: mustMarshalPayload(t, domain.ToolCallEventPayload{
				Kind:          domain.StreamEventKindToolCall,
				ToolCallID:    "tc-secret-child",
				Name:          "subagent",
				Status:        domain.ToolCallStatusCompleted,
				ChildStreamID: secretChildID,
			}),
		},
		{
			StreamID: secretChildID,
			TurnID:   "turn-mixed-secret",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "PublicRootHitShadowCheck PublicRootHitShadowCheck PublicRootHitShadowCheck secret child text 1",
			}),
		},
		{
			StreamID: secretChildID,
			TurnID:   "turn-mixed-secret",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "PublicRootHitShadowCheck PublicRootHitShadowCheck secret child text 2",
			}),
		},
		{
			StreamID: secretChildID,
			TurnID:   "turn-mixed-secret",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "PublicRootHitShadowCheck PublicRootHitShadowCheck secret child text 3",
			}),
		},
		{
			StreamID: secretChildID,
			TurnID:   "turn-mixed-secret",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "PublicRootHitShadowCheck PublicRootHitShadowCheck secret child text 4",
			}),
		},
	}); err != nil {
		t.Fatalf("AppendEvents mixed: %v", err)
	}
	mixedRes, err := st.SearchSessions(ctx, "local", "PublicRootHitShadowCheck", 10, true)
	if err != nil || len(mixedRes.Hits) != 1 {
		t.Fatalf("expected public root hit when secret child ranks first, got %+v (%v)", mixedRes.Hits, err)
	}
	if mixedRes.Hits[0].SessionID != resMixed.Session.ID || mixedRes.Hits[0].TurnID != "turn-mixed-root" {
		t.Fatalf("unexpected mixed hit: %+v", mixedRes.Hits[0])
	}
	if strings.Contains(mixedRes.Hits[0].Snippet, "secret child text") {
		t.Fatalf("secret child snippet leaked: %+v", mixedRes.Hits[0])
	}

	// 2. Versioned NodeSettings CAS lifecycle.
	initial, err := st.GetNodeSettings(ctx)
	if err != nil {
		t.Fatalf("GetNodeSettings initial: %v", err)
	}
	if initial.Version != 0 || initial.Settings.FeedColumnWidth != "normal" {
		t.Fatalf("unexpected initial settings: %+v", initial)
	}

	updated, err := st.UpdateNodeSettings(ctx, 0, domain.NodeSettings{
		FeedColumnWidth:      "wide",
		ReadingFont:          "mono",
		BusySubmitMode:       "queue",
		ActionGroupDefault:   "expanded",
		NotificationsEnabled: true,
		NotificationsSound:   true,
		PermissionRules: map[string]domain.HarnessPermissionRules{
			"codex": {Allow: []string{"git status*", "git status*"}, Deny: []string{"rm -rf*"}},
		},
	})
	if err != nil {
		t.Fatalf("UpdateNodeSettings v0->v1: %v", err)
	}
	if updated.Version != 1 || updated.Settings.FeedColumnWidth != "wide" || len(updated.Settings.PermissionRules["codex"].Allow) != 1 {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}

	// Stale expectedVersion=0 must fail with ErrConflict.
	if _, err := st.UpdateNodeSettings(ctx, 0, updated.Settings); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on stale version, got %v", err)
	}

	// Re-reading returns persisted v1 settings cleanly.
	reread, err := st.GetNodeSettings(ctx)
	if err != nil || reread.Version != 1 || reread.Settings.ReadingFont != "mono" || !reread.Settings.NotificationsEnabled {
		t.Fatalf("unexpected reread settings: %+v (%v)", reread, err)
	}
}

func TestSearchFTS5EmptyFinalMessageDoesNotBlockStreamingDeltas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-fts-empty-final",
		Title:     "Interrupted Pi stream",
		Harness:   "pi",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := created.Session.ID

	_, err = st.AppendEvents(ctx, sid, []domain.NewStreamEvent{
		{
			StreamID: "root",
			TurnID:   "turn-int-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind:  domain.StreamEventKindMessage,
				Role:  "assistant",
				Text:  "UniqueInterruptedTokenXYZ partial reply",
				Delta: true,
			}),
		},
		{
			StreamID: "root",
			TurnID:   "turn-int-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind:  domain.StreamEventKindMessage,
				Role:  "assistant",
				Text:  "   ",
				Delta: false,
			}),
		},
		{
			StreamID: "root",
			TurnID:   "turn-int-1",
			Kind:     domain.StreamEventKindTurn,
			PayloadJSON: mustMarshalPayload(t, domain.TurnEventPayload{
				Kind:   domain.StreamEventKindTurn,
				Status: domain.TurnStatusInterrupted,
			}),
		},
	})
	if err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}

	hits, err := st.SearchSessions(ctx, "local", "UniqueInterruptedTokenXYZ", 20, false)
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(hits.Hits) != 1 || hits.Hits[0].SessionID != sid {
		t.Fatalf("expected interrupted delta reply to be indexed despite empty final message, got %+v", hits.Hits)
	}
}

func seedCascadeSessionData(t *testing.T, ctx context.Context, db *sql.DB, targetID, otherID string, targetMessages, targetNonMessageEvents, otherMessages int) (otherFirstSeq int64) {
	t.Helper()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx seed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	const ts = "2026-12-01T00:00:00Z"
	for _, s := range [][2]string{
		{targetID, "CascadeDeleteTargetTitle"},
		{otherID, "SurvivorSessionTitle"},
	} {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO sessions (
				id, title, harness, native_session_id, workspace_dir,
				model_id, thinking_level, permission_mode, status,
				queue_paused, active_launch_id, sandbox_restart_required,
				archived_at, deleted_at, created_at, updated_at
			) VALUES (?, ?, 'codex', '', '/tmp', '', '', '', 'idle', 0, 0, 0, NULL, NULL, ?, ?)`,
			s[0], s[1], ts, ts,
		); err != nil {
			t.Fatalf("insert session %s: %v", s[0], err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO streams (
				id, session_id, parent_stream_id, parent_tool_call_id,
				role, title, harness, model_id, status, started_at
			) VALUES (?, ?, '', '', 'root', ?, 'codex', '', 'running', ?)`,
			rootStreamID(s[0]), s[0], s[1], ts,
		); err != nil {
			t.Fatalf("insert stream %s: %v", s[0], err)
		}
	}

	padding := strings.Repeat("context ", 16)
	for i := range otherMessages {
		payload := fmt.Sprintf(`{"kind":"message","role":"assistant","text":"SurvivorMessageToken uniqueRow%04d %s"}`, i, padding)
		res, err := tx.ExecContext(ctx, `
			INSERT INTO stream_events (session_id, stream_id, turn_id, kind, payload_json, created_at)
			VALUES (?, ?, ?, 'message', ?, ?)`,
			otherID, rootStreamID(otherID), fmt.Sprintf("other-turn-%d", i), payload, ts,
		)
		if err != nil {
			t.Fatalf("insert other event %d: %v", i, err)
		}
		if i == 42 {
			otherFirstSeq, err = res.LastInsertId()
			if err != nil {
				t.Fatalf("LastInsertId: %v", err)
			}
		}
	}
	for i := range targetMessages {
		payload := fmt.Sprintf(`{"kind":"message","role":"assistant","text":"TargetCascadeNeedle item %04d"}`, i)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO stream_events (session_id, stream_id, turn_id, kind, payload_json, created_at)
			VALUES (?, ?, ?, 'message', ?, ?)`,
			targetID, rootStreamID(targetID), fmt.Sprintf("target-msg-%d", i), payload, ts,
		); err != nil {
			t.Fatalf("insert target message %d: %v", i, err)
		}
	}
	for i := range targetNonMessageEvents {
		payload := fmt.Sprintf(`{"kind":"thinking","text":"step %04d"}`, i)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO stream_events (session_id, stream_id, turn_id, kind, payload_json, created_at)
			VALUES (?, ?, ?, 'thinking', ?, ?)`,
			targetID, rootStreamID(targetID), fmt.Sprintf("target-think-%d", i), payload, ts,
		); err != nil {
			t.Fatalf("insert target thinking %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit seed: %v", err)
	}
	return otherFirstSeq
}

func readSQLitePageFetches(t *testing.T, conn *sql.Conn, reset bool) int {
	t.Helper()
	var total int
	if err := conn.Raw(func(dc any) error {
		status, ok := dc.(sqlite.DBStatus)
		if !ok {
			return errors.New("driver conn does not implement sqlite.DBStatus")
		}
		hits, _, err := status.Status(sqlite.DBStatusCacheHit, reset)
		if err != nil {
			return err
		}
		misses, _, err := status.Status(sqlite.DBStatusCacheMiss, reset)
		if err != nil {
			return err
		}
		total = hits + misses
		return nil
	}); err != nil {
		t.Fatalf("DBStatus: %v", err)
	}
	return total
}

func measureCascadeSessionDeletePageFetches(t *testing.T, ctx context.Context, upToVersion int64, targetMessages, targetNonMessageEvents, otherMessages int) int {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), fmt.Sprintf("cascade_v%d.sqlite", upToVersion))
	writerDSN, _, err := buildDSNs(dbPath)
	if err != nil {
		t.Fatalf("buildDSNs: %v", err)
	}
	rawDB, err := sql.Open("sqlite", writerDSN)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	rawDB.SetMaxOpenConns(1)
	defer func() { _ = rawDB.Close() }()

	provider, err := goose.NewProvider(goose.DialectSQLite3, rawDB, migrations.FS)
	if err != nil {
		t.Fatalf("goose.NewProvider: %v", err)
	}
	if _, err := provider.UpTo(ctx, upToVersion); err != nil {
		t.Fatalf("UpTo(%d): %v", upToVersion, err)
	}
	seedCascadeSessionData(t, ctx, rawDB, "target-sess", "other-sess", targetMessages, targetNonMessageEvents, otherMessages)

	conn, err := rawDB.Conn(ctx)
	if err != nil {
		t.Fatalf("rawDB.Conn: %v", err)
	}
	defer func() { _ = conn.Close() }()

	// Warm SQLite page cache so cache hit+miss counts reflect query execution work.
	var warmCount int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_search_fts`).Scan(&warmCount); err != nil {
		t.Fatalf("warm FTS count: %v", err)
	}

	_ = readSQLitePageFetches(t, conn, true)
	if _, err := conn.ExecContext(ctx, `DELETE FROM sessions WHERE id = 'target-sess'`); err != nil {
		t.Fatalf("DELETE target session: %v", err)
	}
	return readSQLitePageFetches(t, conn, false)
}

func TestDeleteSessionSkipsPerEventFTS5CascadeScan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	const (
		targetMessages         = 5
		targetNonMessageEvents = 205 // 210 total stream_events on deleted session
		otherMessages          = 1000
	)

	// Quantitative proof on identical datasets: guarding trg_stream_events_fts_delete with
	// parent existence eliminates O(targetEvents * totalFTSRows) scans during cascade delete.
	beforeFetches := measureCascadeSessionDeletePageFetches(t, ctx, 24, targetMessages, targetNonMessageEvents, otherMessages)
	afterFetches := measureCascadeSessionDeletePageFetches(t, ctx, 25, targetMessages, targetNonMessageEvents, otherMessages)
	t.Logf("cascade delete SQLite page fetches (210 target events, 1000 other messages): v24=%d, v25=%d",
		beforeFetches, afterFetches)
	if beforeFetches < afterFetches*5 {
		t.Fatalf("expected >=5x reduction in SQLite page fetches during cascade delete: v24=%d, v25=%d",
			beforeFetches, afterFetches)
	}

	// End-to-end Store check: cascade DeleteSession cleans title + messages,
	// preserves other sessions, and standalone DELETE FROM stream_events still cleans its row.
	st, err := Open(ctx, filepath.Join(t.TempDir(), "cascade_store.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	const (
		targetID = "target-store-sess"
		otherID  = "other-store-sess"
	)
	singleSeq := seedCascadeSessionData(t, ctx, st.writer, targetID, otherID, targetMessages, targetNonMessageEvents, otherMessages)

	if _, err := st.DeleteSession(ctx, targetID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	// Deleted session's title and messages must be completely gone from FTS5.
	var remainingTargetFTS int
	if err := st.readers.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM session_search_fts WHERE session_id = ?`, targetID,
	).Scan(&remainingTargetFTS); err != nil {
		t.Fatalf("count target FTS rows: %v", err)
	}
	if remainingTargetFTS != 0 {
		t.Fatalf("remaining target FTS rows = %d, want 0", remainingTargetFTS)
	}
	for _, q := range []string{"CascadeDeleteTargetTitle", "TargetCascadeNeedle"} {
		res, err := st.SearchSessions(ctx, "local", q, 10, true)
		if err != nil || len(res.Hits) != 0 {
			t.Fatalf("SearchSessions(%q) after delete = (%+v, %v), want 0 hits", q, res.Hits, err)
		}
	}

	// Other session's title + all 1,000 messages remain intact in FTS5.
	var otherFTSCount int
	if err := st.readers.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM session_search_fts WHERE session_id = ?`, otherID,
	).Scan(&otherFTSCount); err != nil {
		t.Fatalf("count other FTS rows: %v", err)
	}
	if otherFTSCount != otherMessages+1 {
		t.Fatalf("other session FTS rows = %d, want %d", otherFTSCount, otherMessages+1)
	}

	// Standalone DELETE FROM stream_events on an active session must still clean its FTS row.
	if _, err := st.writer.ExecContext(ctx,
		`DELETE FROM stream_events WHERE session_id = ? AND seq = ?`,
		otherID, singleSeq,
	); err != nil {
		t.Fatalf("standalone DELETE stream_events: %v", err)
	}
	deletedRowHits, err := st.SearchSessions(ctx, "local", "uniqueRow0042", 10, true)
	if err != nil || len(deletedRowHits.Hits) != 0 {
		t.Fatalf("SearchSessions(uniqueRow0042) after standalone delete = (%+v, %v), want 0 hits",
			deletedRowHits.Hits, err)
	}
	neighborHits, err := st.SearchSessions(ctx, "local", "uniqueRow0043", 10, true)
	if err != nil || len(neighborHits.Hits) != 1 || neighborHits.Hits[0].SessionID != otherID {
		t.Fatalf("SearchSessions(uniqueRow0043) = (%+v, %v), want 1 hit", neighborHits.Hits, err)
	}
}

func TestFTS5TurnDoneExcludesDeliveryReceiptsAndCleansPollutedRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("fresh database ignores delivery receipts and indexes real terminal turns", func(t *testing.T) {
		t.Parallel()
		st := openTestStore(t)

		created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
			Title:   "Steer delivery receipt FTS check",
			Harness: "agy",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		sid := created.Session.ID
		root := rootStreamID(sid)

		// Begin a real steer delivery attempt bound to turn-steer-1, stream delta part 1,
		// fail the steer delivery via FinishDelivery (emitting a turn.failed receipt with
		// deliveryAttemptId + deliveryState), stream delta part 2, then finish the real turn.
		if _, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
			CommandID: "cmd-steer-fts-1",
			BodyHash:  "hash-steer-fts-1",
			SessionID: sid,
			StreamID:  root,
			TurnID:    "turn-steer-1",
			AttemptID: "att-steer-fail-1",
			Mode:      domain.InputModeSteer,
			Text:      "steer instruction",
		}); err != nil {
			t.Fatalf("BeginDirectInput(steer): %v", err)
		}
		if _, err := st.AppendEvents(ctx, sid, []domain.NewStreamEvent{
			{
				StreamID: root,
				TurnID:   "turn-steer-1",
				Kind:     domain.StreamEventKindMessage,
				PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
					Kind:  domain.StreamEventKindMessage,
					Role:  "assistant",
					Text:  "SteerSplitAlpha ",
					Delta: true,
				}),
			},
		}); err != nil {
			t.Fatalf("AppendEvents delta part 1: %v", err)
		}
		if _, err := st.FinishDelivery(ctx, "att-steer-fail-1", domain.DeliveryStateNotSent, "steer_rejected"); err != nil {
			t.Fatalf("FinishDelivery(steer not_sent): %v", err)
		}

		appended, err := st.AppendEvents(ctx, sid, []domain.NewStreamEvent{
			{
				StreamID: root,
				TurnID:   "turn-steer-1",
				Kind:     domain.StreamEventKindMessage,
				PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
					Kind:  domain.StreamEventKindMessage,
					Role:  "assistant",
					Text:  "SteerSplitOmega complete.",
					Delta: true,
				}),
			},
			{
				StreamID: root,
				TurnID:   "turn-steer-1",
				Kind:     domain.StreamEventKindTurn,
				PayloadJSON: mustMarshalPayload(t, domain.TurnEventPayload{
					Kind:   domain.StreamEventKindTurn,
					Status: domain.TurnStatusCompleted,
				}),
			},
			// Real failed turn without delivery metadata must still be indexed.
			{
				StreamID: root,
				TurnID:   "turn-real-fail",
				Kind:     domain.StreamEventKindMessage,
				PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
					Kind:  domain.StreamEventKindMessage,
					Role:  "assistant",
					Text:  "RealFailedTurnNeedle partial reply",
					Delta: true,
				}),
			},
			{
				StreamID: root,
				TurnID:   "turn-real-fail",
				Kind:     domain.StreamEventKindTurn,
				PayloadJSON: mustMarshalPayload(t, domain.TurnEventPayload{
					Kind:         domain.StreamEventKindTurn,
					Status:       domain.TurnStatusFailed,
					ErrorCode:    "provider_error",
					ErrorMessage: "upstream failure",
				}),
			},
			// Delta turn used to verify deliveryEvidence / deliveryState trigger predicates directly.
			{
				StreamID: root,
				TurnID:   "turn-evidence-only",
				Kind:     domain.StreamEventKindMessage,
				PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
					Kind:  domain.StreamEventKindMessage,
					Role:  "assistant",
					Text:  "EvidenceOnlyTriggerNeedle",
					Delta: true,
				}),
			},
		})
		if err != nil {
			t.Fatalf("AppendEvents: %v", err)
		}
		completedSeq := appended[1].Seq
		realFailedSeq := appended[3].Seq

		// Direct SQL inserts exercising deliveryEvidence-only and deliveryState-only predicates
		// on trg_stream_events_fts_turn_done must not index the still-open delta turn.
		for _, payload := range []domain.TurnEventPayload{
			{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusFailed, DeliveryEvidence: domain.DeliveryEvidenceFailed},
			{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusFailed, DeliveryState: domain.DeliveryStateNotSent},
		} {
			if _, err := st.writer.ExecContext(ctx, `
				INSERT INTO stream_events (session_id, stream_id, turn_id, kind, payload_json, created_at)
				VALUES (?, ?, 'turn-evidence-only', 'turn', ?, '2026-12-01T00:00:00Z')`,
				sid, root, string(mustMarshalPayload(t, payload)),
			); err != nil {
				t.Fatalf("insert delivery-tagged turn row: %v", err)
			}
		}
		evOnlyHits, err := st.SearchSessions(ctx, "local", "EvidenceOnlyTriggerNeedle", 10, true)
		if err != nil || len(evOnlyHits.Hits) != 0 {
			t.Fatalf("SearchSessions(EvidenceOnlyTriggerNeedle) = (%+v, %v), want 0 hits", evOnlyHits.Hits, err)
		}

		// Exactly one assistant FTS row exists for turn-steer-1, bound to the real terminal turn seq.
		rows, err := st.readers.QueryContext(ctx,
			`SELECT seq, content FROM session_search_fts WHERE session_id = ? AND turn_id = 'turn-steer-1' AND role = 'assistant'`,
			sid,
		)
		if err != nil {
			t.Fatalf("query FTS rows: %v", err)
		}
		defer func() { _ = rows.Close() }()
		var seqs []int64
		var contents []string
		for rows.Next() {
			var seq int64
			var content string
			if err := rows.Scan(&seq, &content); err != nil {
				t.Fatalf("scan FTS row: %v", err)
			}
			seqs = append(seqs, seq)
			contents = append(contents, content)
		}
		if len(seqs) != 1 || seqs[0] != completedSeq {
			t.Fatalf("turn-steer-1 FTS rows seqs=%v, want [%d]", seqs, completedSeq)
		}
		if contents[0] != "SteerSplitAlpha SteerSplitOmega complete." {
			t.Fatalf("turn-steer-1 FTS content = %q, want full concatenated reply", contents[0])
		}

		hits, err := st.SearchSessions(ctx, "local", "SteerSplitAlpha", 10, true)
		if err != nil || len(hits.Hits) != 1 {
			t.Fatalf("SearchSessions(SteerSplitAlpha) = (%+v, %v), want 1 hit", hits.Hits, err)
		}
		if hits.Hits[0].Seq != completedSeq || !strings.Contains(hits.Hits[0].Snippet, "SteerSplitOmega") {
			t.Fatalf("unexpected hit: %+v (want seq=%d with full answer)", hits.Hits[0], completedSeq)
		}

		failHits, err := st.SearchSessions(ctx, "local", "RealFailedTurnNeedle", 10, true)
		if err != nil || len(failHits.Hits) != 1 || failHits.Hits[0].Seq != realFailedSeq {
			t.Fatalf("SearchSessions(RealFailedTurnNeedle) = (%+v, %v), want 1 hit at seq=%d",
				failHits.Hits, err, realFailedSeq)
		}
	})

	t.Run("migration deletes pre-existing polluted delivery rows without re-exposing redacted content", func(t *testing.T) {
		t.Parallel()
		dbPath := filepath.Join(t.TempDir(), "polluted_fts_upgrade.sqlite")
		writerDSN, _, err := buildDSNs(dbPath)
		if err != nil {
			t.Fatalf("buildDSNs: %v", err)
		}
		rawDB, err := sql.Open("sqlite", writerDSN)
		if err != nil {
			t.Fatalf("sql.Open: %v", err)
		}
		rawDB.SetMaxOpenConns(1)
		provider, err := goose.NewProvider(goose.DialectSQLite3, rawDB, migrations.FS)
		if err != nil {
			t.Fatalf("goose.NewProvider: %v", err)
		}
		if _, err := provider.UpTo(ctx, 24); err != nil {
			t.Fatalf("UpTo(24): %v", err)
		}

		const ts = "2026-12-01T00:00:00Z"
		const sid = "legacy-polluted-sess"
		root := rootStreamID(sid)
		if _, err := rawDB.ExecContext(ctx, `
			INSERT INTO sessions (
				id, title, harness, native_session_id, workspace_dir,
				model_id, thinking_level, permission_mode, status,
				queue_paused, active_launch_id, sandbox_restart_required,
				archived_at, deleted_at, created_at, updated_at
			) VALUES (?, 'Legacy Polluted', 'agy', '', '/tmp', '', '', '', 'idle', 0, 0, 0, NULL, NULL, ?, ?)`,
			sid, ts, ts,
		); err != nil {
			t.Fatalf("seed session: %v", err)
		}
		if _, err := rawDB.ExecContext(ctx, `
			INSERT INTO streams (
				id, session_id, parent_stream_id, parent_tool_call_id,
				role, title, harness, model_id, status, started_at
			) VALUES (?, ?, '', '', 'root', 'Legacy Polluted', 'agy', '', 'running', ?)`,
			root, sid, ts,
		); err != nil {
			t.Fatalf("seed stream: %v", err)
		}

		insertEvent := func(turnID, kind string, payload any) int64 {
			res, err := rawDB.ExecContext(ctx, `
				INSERT INTO stream_events (session_id, stream_id, turn_id, kind, payload_json, created_at)
				VALUES (?, ?, ?, ?, ?, ?)`,
				sid, root, turnID, kind, string(mustMarshalPayload(t, payload)), ts,
			)
			if err != nil {
				t.Fatalf("insert stream_event: %v", err)
			}
			seq, err := res.LastInsertId()
			if err != nil {
				t.Fatalf("LastInsertId: %v", err)
			}
			return seq
		}

		insertEvent("turn-legacy-1", "message", domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "LegacyPollutedNeedle part1 ", Delta: true,
		})
		receiptSeq := insertEvent("turn-legacy-1", "turn", domain.TurnEventPayload{
			Kind:              domain.StreamEventKindTurn,
			Status:            domain.TurnStatusFailed,
			DeliveryAttemptID: "att-legacy-1",
			DeliveryState:     domain.DeliveryStateNotSent,
		})
		insertEvent("turn-legacy-1", "message", domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "part2 final", Delta: true,
		})
		completedSeq := insertEvent("turn-legacy-1", "turn", domain.TurnEventPayload{
			Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
		})

		// Seed a redacted turn whose FTS entry was already stripped; migration must NOT rebuild it.
		insertEvent("turn-redacted", "message", domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "RedactedSecretNeedle", Delta: true,
		})
		redactedTurnSeq := insertEvent("turn-redacted", "turn", domain.TurnEventPayload{
			Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
		})
		if _, err := rawDB.ExecContext(ctx,
			`DELETE FROM session_search_fts WHERE session_id = ? AND seq = ?`, sid, redactedTurnSeq,
		); err != nil {
			t.Fatalf("remove redacted FTS row: %v", err)
		}

		// Confirm pre-migration pollution exists on v24.
		var beforeCount int
		if err := rawDB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM session_search_fts WHERE session_id = ? AND turn_id = 'turn-legacy-1'`, sid,
		).Scan(&beforeCount); err != nil {
			t.Fatalf("count pre-migration FTS rows: %v", err)
		}
		if beforeCount != 2 {
			t.Fatalf("expected 2 polluted FTS rows on v24 (receipt + completed), got %d", beforeCount)
		}
		if err := rawDB.Close(); err != nil {
			t.Fatalf("close rawDB: %v", err)
		}

		// Opening the store runs migrations through latest (including 00025).
		st, err := Open(ctx, dbPath)
		if err != nil {
			t.Fatalf("Open upgraded store: %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })

		var receiptRowCount int
		if err := st.readers.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM session_search_fts WHERE session_id = ? AND seq = ?`, sid, receiptSeq,
		).Scan(&receiptRowCount); err != nil {
			t.Fatalf("count receipt FTS row: %v", err)
		}
		if receiptRowCount != 0 {
			t.Fatalf("polluted delivery receipt FTS row (seq=%d) was not deleted by migration", receiptSeq)
		}

		hits, err := st.SearchSessions(ctx, "local", "LegacyPollutedNeedle", 10, true)
		if err != nil || len(hits.Hits) != 1 || hits.Hits[0].Seq != completedSeq ||
			!strings.Contains(hits.Hits[0].Snippet, "part2 final") {
			t.Fatalf("expected single clean hit at seq=%d with full answer, got (%+v, %v)",
				completedSeq, hits.Hits, err)
		}

		redactedHits, err := st.SearchSessions(ctx, "local", "RedactedSecretNeedle", 10, true)
		if err != nil || len(redactedHits.Hits) != 0 {
			t.Fatalf("migration re-exposed redacted content: (%+v, %v)", redactedHits.Hits, err)
		}
	})
}
