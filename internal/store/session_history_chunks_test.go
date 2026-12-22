package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSessionHistoryChunksMatchUnchunkedReplayAndPreserveCrossChunkThinking(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	session, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := session.Session.ID
	root := rootStreamID(id)
	mustJSON := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	// Build >= historyChunkMinRawRows events spanning multiple chunks (via large messages)
	// including tool_call running+completed pairs, assistant deltas, thinking deltas,
	// and an open thinking block whose empty closer lands in the second chunk.
	var batch []domain.NewStreamEvent
	for i := range 140 {
		tcID := fmt.Sprintf("tc-%03d", i)
		batch = append(batch,
			domain.NewStreamEvent{
				StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
				PayloadJSON: mustJSON(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: tcID, Name: "bash", Category: domain.ToolCallCategoryBash,
					Status: domain.ToolCallStatusRunning, Summary: fmt.Sprintf("echo %d && true", i),
					RawArguments: `{"command":"echo ok && true"}`,
				}),
			},
			domain.NewStreamEvent{
				StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
				PayloadJSON: mustJSON(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: tcID, Name: "bash", Category: domain.ToolCallCategoryBash,
					Status: domain.ToolCallStatusCompleted, Summary: fmt.Sprintf("echo %d && true", i),
					Output: strings.Repeat("out\n", 100),
				}),
			},
		)
	}
	// Force a page boundary after an open thinking block.
	batch = append(batch,
		domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m-big",
				Delta: false, Text: strings.Repeat("a", historyPageTarget-4096),
			}),
		},
		domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindThinking,
			PayloadJSON: mustJSON(domain.ThinkingEventPayload{
				Kind: domain.StreamEventKindThinking, Delta: true, Text: "open thought", Finished: false,
			}),
		},
		domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m-pad",
				Delta: false, Text: strings.Repeat("b", 16384),
			}),
		},
		domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindThinking,
			PayloadJSON: mustJSON(domain.ThinkingEventPayload{
				Kind: domain.StreamEventKindThinking, Delta: false, Text: "", Finished: true,
			}),
		},
	)
	if _, err := s.AppendEvents(ctx, id, batch); err != nil {
		t.Fatal(err)
	}

	collect := func(deferBodies bool) ([]domain.StreamEvent, int) {
		var out []domain.StreamEvent
		pages := 0
		err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: deferBodies}, func(page domain.SessionHistoryPage) error {
			if got := s.historyReaders.Stats().InUse; got != 0 {
				t.Errorf("%d SQLite history connections in use during send", got)
			}
			if len(page.Events) > 0 {
				pages++
				out = append(out, page.Events...)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("ReadSessionHistory(defer=%v): %v", deferBodies, err)
		}
		return out, pages
	}

	rawDeferred, rawPages := collect(true)
	if rawPages < 2 {
		t.Fatalf("expected >=2 pages before chunking, got %d", rawPages)
	}

	written, err := s.CompactSessionHistory(ctx, id)
	if err != nil {
		t.Fatalf("CompactSessionHistory: %v", err)
	}
	if written < 2 {
		t.Fatalf("CompactSessionHistory wrote %d chunks, want >= 2", written)
	}

	chunkedDeferred, chunkedPages := collect(true)
	if chunkedPages != rawPages || len(chunkedDeferred) != len(rawDeferred) {
		t.Fatalf("chunked replay (%d pages, %d events) != raw replay (%d pages, %d events)",
			chunkedPages, len(chunkedDeferred), rawPages, len(rawDeferred))
	}
	for i := range rawDeferred {
		a, b := rawDeferred[i], chunkedDeferred[i]
		if a.Seq != b.Seq || a.SessionID != b.SessionID || a.StreamID != b.StreamID ||
			a.TurnID != b.TurnID || a.Kind != b.Kind || !a.CreatedAt.Equal(b.CreatedAt) ||
			string(a.PayloadJSON) != string(b.PayloadJSON) || a.NormalizedPayload != b.NormalizedPayload {
			t.Fatalf("event %d mismatch:\n raw=%+v (%s)\n chunk=%+v (%s)",
				i, a, string(a.PayloadJSON), b, string(b.PayloadJSON))
		}
	}

	// Non-deferred reads must still return full tool outputs from stream_events.
	fullEvents, _ := collect(false)
	foundFullOutput := false
	for _, ev := range fullEvents {
		if ev.Kind != domain.StreamEventKindToolCall {
			continue
		}
		var tc domain.ToolCallEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &tc); err == nil && tc.ToolCallID == "tc-000" && strings.Contains(tc.Output, "out\n") {
			foundFullOutput = true
			break
		}
	}
	if !foundFullOutput {
		t.Fatal("DeferToolBodies=false lost full tool output after chunking")
	}

	// Appending a small tail after chunking must replay chunks + raw tail seamlessly.
	tail, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{
		{
			StreamID: root, TurnID: "t2", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "tail message",
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	withTail, _ := collect(true)
	if len(withTail) != len(chunkedDeferred)+1 || withTail[len(withTail)-1].Seq != tail[0].Seq {
		t.Fatalf("tail replay count=%d want %d, lastSeq=%d want %d",
			len(withTail), len(chunkedDeferred)+1, withTail[len(withTail)-1].Seq, tail[0].Seq)
	}
}

func TestSessionHistoryChunksInvalidatedOnSecretMarkAndVersionMismatch(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	session, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := session.Session.ID
	root := rootStreamID(id)
	mustJSON := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	var batch []domain.NewStreamEvent
	for i := range 260 {
		batch = append(batch, domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: fmt.Sprintf("tc-%03d", i), Name: "bash", Category: domain.ToolCallCategoryBash,
				Status: domain.ToolCallStatusCompleted, Summary: fmt.Sprintf("SENSITIVE-CMD-%03d", i), Output: "out",
			}),
		})
	}
	if _, err := s.AppendEvents(ctx, id, batch); err != nil {
		t.Fatal(err)
	}
	written, err := s.CompactSessionHistory(ctx, id)
	if err != nil || written == 0 {
		t.Fatalf("CompactSessionHistory = (%d, %v), want >0", written, err)
	}

	// Late secret mark on tc-005 must invalidate chunks in the same write transaction.
	if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, SecretToolCallID: "tc-005",
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-005", Name: "bash", Category: domain.ToolCallCategoryBash,
				Status: domain.ToolCallStatusFailed, Summary: "SENSITIVE-CMD-005",
			}),
		},
	}); err != nil {
		t.Fatal(err)
	}

	var remainingChunks int
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_history_chunks WHERE session_id = ?`, id).Scan(&remainingChunks); err != nil {
		t.Fatal(err)
	}
	if remainingChunks != 0 {
		t.Fatalf("remaining chunks after secret mark = %d, want 0", remainingChunks)
	}

	// Rebuild chunks with secret redaction active, then tamper with format_version
	// to verify fallback and self-healing rebuild.
	written, err = s.CompactSessionHistory(ctx, id)
	if err != nil || written == 0 {
		t.Fatalf("CompactSessionHistory after secret = (%d, %v)", written, err)
	}
	if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		for _, ev := range page.Events {
			if strings.Contains(string(ev.PayloadJSON), "SENSITIVE-CMD-005") {
				t.Fatalf("redacted secret leaked from persisted chunk: %s", string(ev.PayloadJSON))
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Force stale format_version and verify ReadSessionHistory falls back safely
	// and CompactSessionHistory replaces the stale chunks.
	if _, err := s.writer.ExecContext(ctx, `UPDATE session_history_chunks SET format_version = 999 WHERE session_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	var gotEvents int
	if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		gotEvents += len(page.Events)
		for _, ev := range page.Events {
			if strings.Contains(string(ev.PayloadJSON), "SENSITIVE-CMD-005") {
				t.Fatalf("redacted secret leaked on stale chunk fallback: %s", string(ev.PayloadJSON))
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// 1 initial session event + 260 distinct tool calls (tc-005 compacted with its late mark).
	if gotEvents != 261 {
		t.Fatalf("fallback read got %d events, want 261", gotEvents)
	}
	if _, err := s.CompactSessionHistory(ctx, id); err != nil {
		t.Fatalf("CompactSessionHistory stale rebuild: %v", err)
	}
	var validFmt int
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_history_chunks WHERE session_id = ? AND format_version = ?`, id, historyChunkFormatVersion).Scan(&validFmt); err != nil {
		t.Fatal(err)
	}
	if validFmt == 0 {
		t.Fatal("stale chunks were not rebuilt with current format_version")
	}
}

func TestSessionHistoryChunksAbortOnCascadeDeleteBetweenChunks(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	session, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := session.Session.ID
	root := rootStreamID(id)
	mustJSON := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	// Create 2 chunks (>2MiB total, >= historyChunkMinRawRows).
	var batch []domain.NewStreamEvent
	for i := range 260 {
		batch = append(batch, domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant",
				MessageID: fmt.Sprintf("m-%d", i), Text: strings.Repeat("x", 12000),
			}),
		})
	}
	if _, err := s.AppendEvents(ctx, id, batch); err != nil {
		t.Fatal(err)
	}
	written, err := s.CompactSessionHistory(ctx, id)
	if err != nil || written < 2 {
		t.Fatalf("CompactSessionHistory = (%d, %v), want >= 2", written, err)
	}

	var eventPages int
	err = s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		if len(page.Events) == 0 {
			return nil
		}
		eventPages++
		if eventPages > 1 {
			t.Fatal("sent another chunk page after cascade delete")
		}
		_, err := s.DeleteSession(ctx, id)
		return err
	})
	if !errors.Is(err, domain.ErrNotFound) || eventPages != 1 {
		t.Fatalf("read returned (%v, pages=%d), want ErrNotFound after 1 page", err, eventPages)
	}
}

func TestBackgroundHistoryCompactionBackfillsAndStopsCleanly(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	session, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := session.Session.ID
	root := rootStreamID(id)
	mustJSON := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	var batch []domain.NewStreamEvent
	for i := range 260 {
		batch = append(batch, domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: fmt.Sprintf("bg-%d", i), Name: "bash",
				Status: domain.ToolCallStatusCompleted, Summary: "echo ok", Output: "ok",
			}),
		})
	}
	if _, err := s.AppendEvents(ctx, id, batch); err != nil {
		t.Fatal(err)
	}

	s.StartBackgroundHistoryCompaction(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var count int
		if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_history_chunks WHERE session_id = ?`, id).Scan(&count); err == nil && count > 0 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("background history compaction did not materialize chunks before deadline")
}
