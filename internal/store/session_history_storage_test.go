package store

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func TestCompactSessionHistorySealsPrunesAndPreservesAllReads(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		Harness: "codex",
		Title:   "Sealed history session",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	root := rootStreamID(id)
	mustJSON := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	// Open a native session so we can assert CanReplaceMissingNativeSession stays false after pruning.
	if _, _, err := s.RecordOpenedNativeSession(ctx, id, domain.SessionStatusIdle, "native-sealed-1"); err != nil {
		t.Fatal(err)
	}

	batch := []domain.NewStreamEvent{
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "user", Text: "Please inspect store.go and run tests",
			}),
		},
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindThinking,
			PayloadJSON: mustJSON(domain.ThinkingEventPayload{
				Kind: domain.StreamEventKindThinking, Delta: true, Text: "Checking store layout", Finished: false,
			}),
		},
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindPlan,
			PayloadJSON: mustJSON(domain.PlanEventPayload{
				Kind: domain.StreamEventKindPlan,
				Entries: []domain.PlanEntry{
					{StepID: "1", Text: "Inspect storage", Status: domain.PlanEntryStatusCompleted},
					{StepID: "2", Text: "Run verification", Status: domain.PlanEntryStatusInProgress},
				},
			}),
		},
	}

	largeReadOut := strings.Repeat("package store // line of source code\n", 400)
	failedBashOut := "FAIL: TestStorageCheck\nexpected 0 got 1"
	for i := range 140 {
		tcID := fmt.Sprintf("tc-%03d", i)
		batch = append(batch,
			domain.NewStreamEvent{
				StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
				PayloadJSON: mustJSON(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: tcID, Name: "read_file", Category: domain.ToolCallCategoryRead,
					Status: domain.ToolCallStatusRunning, Summary: fmt.Sprintf("read file %d", i),
					RawArguments: fmt.Sprintf(`{"path":"internal/store/file_%d.go"}`, i),
				}),
			},
			domain.NewStreamEvent{
				StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
				PayloadJSON: mustJSON(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: tcID, Name: "read_file", Category: domain.ToolCallCategoryRead,
					Status: domain.ToolCallStatusCompleted, Summary: fmt.Sprintf("read file %d", i),
					Output: largeReadOut,
				}),
			},
		)
	}
	batch = append(batch,
		domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-fail", Name: "bash", Category: domain.ToolCallCategoryBash,
				Status: domain.ToolCallStatusFailed, Summary: "go test ./...",
				RawArguments: `{"command":"go test ./..."}`,
				Output:       failedBashOut,
			}),
		},
		domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m-1", Delta: true, Text: "All checks ",
			}),
		},
		domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m-1", Delta: true, Text: "completed.",
			}),
		},
		domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m-1", Delta: false, Text: "All checks completed.",
			}),
		},
		domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindTurn,
			PayloadJSON: mustJSON(domain.TurnEventPayload{
				Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
			}),
		},
	)

	appended, err := s.AppendEvents(ctx, id, batch)
	if err != nil {
		t.Fatal(err)
	}
	pauseEv, err := s.SetQueuePaused(ctx, id, true)
	if err != nil {
		t.Fatal(err)
	}
	preSealSeq := pauseEv.Seq

	// Capture baseline read results BEFORE compaction.
	msgsBeforeNoTools, err := s.ReadSessionMessages(ctx, id, domain.ReadSessionMessagesOpts{Tail: 50})
	if err != nil {
		t.Fatal(err)
	}
	msgsBeforeTools, err := s.ReadSessionMessages(ctx, id, domain.ReadSessionMessagesOpts{Tail: 200, IncludeTools: true})
	if err != nil {
		t.Fatal(err)
	}
	dialogueBefore, err := s.ReadSessionDialogue(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	latestPlanBefore, err := s.ReadLatestSessionPlan(ctx, id)
	if err != nil || latestPlanBefore == nil || len(latestPlanBefore.Entries) != 2 {
		t.Fatalf("ReadLatestSessionPlan before = (%+v, %v)", latestPlanBefore, err)
	}
	shellBefore, err := s.GetShellSession(ctx, "local", id)
	if err != nil {
		t.Fatal(err)
	}

	var deferredBefore []domain.StreamEvent
	if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		deferredBefore = append(deferredBefore, page.Events...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Seal & prune.
	written, err := s.CompactSessionHistory(ctx, id)
	if err != nil || written == 0 {
		t.Fatalf("CompactSessionHistory = (%d, %v), want > 0", written, err)
	}

	var rawCount int
	var compactedThrough int64
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM stream_events WHERE session_id = ?`, id).Scan(&rawCount); err != nil {
		t.Fatal(err)
	}
	if err := s.readers.QueryRowContext(ctx, `SELECT compacted_through_seq FROM sessions WHERE id = ?`, id).Scan(&compactedThrough); err != nil {
		t.Fatal(err)
	}
	if rawCount != 0 {
		t.Fatalf("stream_events count after sealing = %d, want 0", rawCount)
	}
	if compactedThrough != preSealSeq {
		t.Fatalf("compacted_through_seq = %d, want %d", compactedThrough, preSealSeq)
	}

	var bodyChunkCount int
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_tool_body_chunks WHERE session_id = ? AND tier = 0`, id).Scan(&bodyChunkCount); err != nil {
		t.Fatal(err)
	}
	if bodyChunkCount == 0 {
		t.Fatal("expected at least 1 lossless tool body chunk")
	}

	// 1. ReadSessionHistory(DeferToolBodies: true) matches pre-compaction & includes PreviewEvents.
	var (
		deferredAfter []domain.StreamEvent
		previewAfter  []domain.StreamEvent
		headerAfter   domain.SessionHistoryPage
	)
	if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		if page.Session != nil {
			headerAfter = page
			previewAfter = page.PreviewEvents
		}
		deferredAfter = append(deferredAfter, page.Events...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(previewAfter) == 0 {
		t.Fatal("expected non-empty PreviewEvents from sealed chunks")
	}
	if len(deferredAfter) != len(deferredBefore) {
		t.Fatalf("deferred events len = %d, want %d", len(deferredAfter), len(deferredBefore))
	}
	for i := range deferredBefore {
		if deferredAfter[i].Seq != deferredBefore[i].Seq || string(deferredAfter[i].PayloadJSON) != string(deferredBefore[i].PayloadJSON) {
			t.Fatalf("deferred event[%d] mismatch:\ngot  %s\nwant %s", i, deferredAfter[i].PayloadJSON, deferredBefore[i].PayloadJSON)
		}
	}

	// 2. Reconnect cursors: afterSeq < compactedThrough resets to BaseSeq=0; afterSeq == compactedThrough resumes incrementally.
	var staleCursorBase int64 = -1
	if err := s.ReadSessionHistory(ctx, id, headerAfter.NodeEpoch, appended[0].Seq, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		if page.Session != nil {
			staleCursorBase = page.BaseSeq
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if staleCursorBase != 0 {
		t.Fatalf("stale cursor before compacted_through_seq got BaseSeq=%d, want 0", staleCursorBase)
	}

	var exactCursorBase int64 = -1
	var exactCursorEvents int
	if err := s.ReadSessionHistory(ctx, id, headerAfter.NodeEpoch, compactedThrough, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		if page.Session != nil {
			exactCursorBase = page.BaseSeq
		}
		exactCursorEvents += len(page.Events)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if exactCursorBase != compactedThrough || exactCursorEvents != 0 {
		t.Fatalf("exact compacted cursor got (BaseSeq=%d, events=%d), want (%d, 0)", exactCursorBase, exactCursorEvents, compactedThrough)
	}

	// 3. GetToolCallDetails returns full verbatim output from session_tool_body_chunks.
	details, err := s.GetToolCallDetails(ctx, id, root, "t1", "tc-042")
	if err != nil {
		t.Fatalf("GetToolCallDetails: %v", err)
	}
	if details.Output != largeReadOut || details.RawArguments != `{"path":"internal/store/file_42.go"}` || details.OutputPruned {
		t.Fatalf("GetToolCallDetails mismatch: len(out)=%d rawArgs=%q pruned=%v", len(details.Output), details.RawArguments, details.OutputPruned)
	}

	// 4. ReadSessionSnapshot returns hydrated tool outputs after pruning.
	snap, err := s.ReadSessionSnapshot(ctx, id)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	foundHydrated := false
	for _, ev := range snap.Events {
		if ev.Kind != domain.StreamEventKindToolCall {
			continue
		}
		var tc domain.ToolCallEventPayload
		if json.Unmarshal(ev.PayloadJSON, &tc) == nil && tc.ToolCallID == "tc-042" && tc.Output == largeReadOut && !tc.DetailsDeferred {
			foundHydrated = true
			break
		}
	}
	if !foundHydrated {
		t.Fatal("ReadSessionSnapshot did not hydrate tc-042 output from tool body chunks")
	}

	// 5. ReadEventsAfter enforces stale-cursor resync for 0 < afterSeq < compactedThrough,
	// returns all events for unbounded afterSeq=0, and resumes incrementally at compactedThrough.
	staleEvents, staleMore, err := s.ReadEventsAfter(ctx, id, appended[0].Seq, 25)
	if err != nil {
		t.Fatalf("ReadEventsAfter(stale mid-compacted cursor): %v", err)
	}
	if len(staleEvents) != 0 || !staleMore {
		t.Fatalf("ReadEventsAfter(stale mid-compacted cursor) = (%d events, hasMore=%v), want (0, true)", len(staleEvents), staleMore)
	}
	allEvents, allMore, err := s.ReadEventsAfter(ctx, id, 0, 0)
	if err != nil {
		t.Fatalf("ReadEventsAfter(0, 0): %v", err)
	}
	if allMore || len(allEvents) != len(snap.Events) {
		t.Fatalf("ReadEventsAfter(0, 0) = (%d events, hasMore=%v), want (%d, false)", len(allEvents), allMore, len(snap.Events))
	}
	atTipEvents, atTipMore, err := s.ReadEventsAfter(ctx, id, compactedThrough, 25)
	if err != nil {
		t.Fatalf("ReadEventsAfter(compactedThrough, 25): %v", err)
	}
	if len(atTipEvents) != 0 || atTipMore {
		t.Fatalf("ReadEventsAfter(compactedThrough, 25) = (%d events, hasMore=%v), want (0, false)", len(atTipEvents), atTipMore)
	}

	// 6. ReadToolCallEventsAfter resets mid-compacted cursors so folded tool-call
	// completions are never missed after sealing.
	tcEvents, err := s.ReadToolCallEventsAfter(ctx, id, 0)
	if err != nil {
		t.Fatalf("ReadToolCallEventsAfter: %v", err)
	}
	if len(tcEvents) != 141 {
		t.Fatalf("ReadToolCallEventsAfter len=%d, want 141", len(tcEvents))
	}
	tcMidEvents, err := s.ReadToolCallEventsAfter(ctx, id, appended[10].Seq)
	if err != nil {
		t.Fatalf("ReadToolCallEventsAfter(mid): %v", err)
	}
	if len(tcMidEvents) != 141 {
		t.Fatalf("ReadToolCallEventsAfter(mid) len=%d, want 141", len(tcMidEvents))
	}

	// 7. ReadSessionMessages (with and without tools) matches pre-compaction.
	msgsAfterNoTools, err := s.ReadSessionMessages(ctx, id, domain.ReadSessionMessagesOpts{Tail: 50})
	if err != nil {
		t.Fatal(err)
	}
	if msgsAfterNoTools.LastSeq != msgsBeforeNoTools.LastSeq || len(msgsAfterNoTools.Messages) != len(msgsBeforeNoTools.Messages) {
		t.Fatalf("ReadSessionMessages(no tools) mismatch: after=(%d, %d) before=(%d, %d)",
			msgsAfterNoTools.LastSeq, len(msgsAfterNoTools.Messages), msgsBeforeNoTools.LastSeq, len(msgsBeforeNoTools.Messages))
	}
	msgsAfterTools, err := s.ReadSessionMessages(ctx, id, domain.ReadSessionMessagesOpts{Tail: 200, IncludeTools: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(msgsAfterTools.Messages) != len(msgsBeforeTools.Messages) {
		t.Fatalf("ReadSessionMessages(tools) len=%d, want %d", len(msgsAfterTools.Messages), len(msgsBeforeTools.Messages))
	}

	// 8. ReadSessionDialogue matches pre-compaction.
	dialogueAfter, err := s.ReadSessionDialogue(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(dialogueAfter) != len(dialogueBefore) || dialogueAfter[0].Text != dialogueBefore[0].Text || dialogueAfter[1].Text != dialogueBefore[1].Text {
		t.Fatalf("ReadSessionDialogue mismatch:\nafter=%+v\nbefore=%+v", dialogueAfter, dialogueBefore)
	}

	// 9. ReadHandoffSourceEvents preserves failed bash output and ReadLatestSessionPlan preserves plan.
	handoffEvents, err := s.ReadHandoffSourceEvents(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	foundFailedOutput := false
	for _, ev := range handoffEvents {
		if ev.Kind != domain.StreamEventKindToolCall {
			continue
		}
		var tc domain.ToolCallEventPayload
		if json.Unmarshal(ev.PayloadJSON, &tc) == nil && tc.ToolCallID == "tc-fail" && tc.Output == failedBashOut {
			foundFailedOutput = true
		}
	}
	if !foundFailedOutput {
		t.Fatal("ReadHandoffSourceEvents did not preserve failed bash output after sealing")
	}
	latestPlanAfter, err := s.ReadLatestSessionPlan(ctx, id)
	if err != nil || latestPlanAfter == nil || len(latestPlanAfter.Entries) != 2 || latestPlanAfter.Entries[0].Text != "Inspect storage" {
		t.Fatalf("ReadLatestSessionPlan after = (%+v, %v)", latestPlanAfter, err)
	}

	// 10. Shell archive_revision, CanReplaceMissingNativeSession, and ResumeQueueGuarded.
	shellAfter, err := s.GetShellSession(ctx, "local", id)
	if err != nil {
		t.Fatal(err)
	}
	if shellAfter.Archive == nil || shellBefore.Archive == nil || shellAfter.Archive.Revision != shellBefore.Archive.Revision {
		t.Fatalf("archive_revision changed across compaction: after=%+v before=%+v", shellAfter.Archive, shellBefore.Archive)
	}

	canReplace, err := db.New(s.readers).CanReplaceMissingNativeSession(ctx, db.CanReplaceMissingNativeSessionParams{
		SessionID: id,
	})
	if err != nil {
		t.Fatal(err)
	}
	if canReplace.Bool {
		t.Fatalf("CanReplaceMissingNativeSession = %+v, want false for compacted session", canReplace)
	}

	meta, err := s.NodeMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Attempting guarded resume with seq BEFORE pauseEv.Seq must fail with ErrConflict
	// even though pauseEv was pruned out of stream_events into sealed chunks.
	if _, err := s.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: id,
		NodeEpoch: meta.NodeEpoch,
		Seq:       appended[0].Seq,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("ResumeQueueGuarded with stale pre-pause seq returned %v, want ErrConflict", err)
	}
	if _, err := s.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: id,
		NodeEpoch: meta.NodeEpoch,
		Seq:       preSealSeq,
	}); err != nil {
		t.Fatalf("ResumeQueueGuarded with current seq failed: %v", err)
	}
}

func TestCompactSessionHistoryQuiescenceGuard(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	root := rootStreamID(id)
	mustJSON := func(v any) json.RawMessage {
		raw, _ := json.Marshal(v)
		return raw
	}

	var batch []domain.NewStreamEvent
	for i := range 270 {
		batch = append(batch, domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: fmt.Sprintf("q-%d", i), Name: "bash",
				Status: domain.ToolCallStatusCompleted, Summary: "echo ok", Output: "ok",
			}),
		})
	}
	if _, err := s.AppendEvents(ctx, id, batch); err != nil {
		t.Fatal(err)
	}

	assertRefused := func(label string) {
		t.Helper()
		written, err := s.CompactSessionHistory(ctx, id)
		if err != nil {
			t.Fatalf("%s: CompactSessionHistory err: %v", label, err)
		}
		if written != 0 {
			t.Fatalf("%s: CompactSessionHistory wrote %d chunks while non-quiescent", label, written)
		}
		var compacted int64
		if err := s.readers.QueryRowContext(ctx, `SELECT compacted_through_seq FROM sessions WHERE id = ?`, id).Scan(&compacted); err != nil {
			t.Fatal(err)
		}
		if compacted != 0 {
			t.Fatalf("%s: compacted_through_seq = %d, want 0", label, compacted)
		}
	}

	// 1. Running session status.
	if _, _, err := s.UpdateSessionRuntime(ctx, id, domain.SessionStatusRunning, nil); err != nil {
		t.Fatal(err)
	}
	assertRefused("running status")
	if _, _, err := s.UpdateSessionRuntime(ctx, id, domain.SessionStatusIdle, nil); err != nil {
		t.Fatal(err)
	}

	// 2. Running subagent stream.
	if _, err := s.UpsertStream(ctx, domain.Stream{
		ID: id + ":child-1", SessionID: id, ParentStreamID: root,
		Role: domain.StreamRoleSubagent, Title: "worker", Status: domain.StreamStatusRunning,
	}); err != nil {
		t.Fatal(err)
	}
	assertRefused("running subagent")
	now := time.Now().UTC()
	if _, err := s.UpsertStream(ctx, domain.Stream{
		ID: id + ":child-1", SessionID: id, ParentStreamID: root,
		Role: domain.StreamRoleSubagent, Title: "worker", Status: domain.StreamStatusCompleted, FinishedAt: &now,
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Pending dialog.
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID: "dlg-q", SessionID: id, StreamID: root, Kind: "question",
		SchemaJSON: json.RawMessage(`{}`), PayloadJSON: json.RawMessage(`{"q":"ok?"}`),
		State: domain.DialogStatePending,
	}); err != nil {
		t.Fatal(err)
	}
	assertRefused("pending dialog")
	if _, err := s.CancelDialog(ctx, "dlg-q"); err != nil {
		t.Fatal(err)
	}

	// 4. Dispatching delivery attempt.
	if _, err := s.writer.ExecContext(ctx, `
INSERT INTO delivery_attempts (attempt_id, session_id, source_kind, source_id, source_version, state, error_code, created_at)
VALUES ('att-q', ?, 'input', 'cmd-q', 1, 'dispatching', '', ?)`, id, formatTime(now)); err != nil {
		t.Fatal(err)
	}
	assertRefused("dispatching delivery")
	if _, err := s.writer.ExecContext(ctx, `UPDATE delivery_attempts SET state = 'delivered' WHERE attempt_id = 'att-q'`); err != nil {
		t.Fatal(err)
	}

	// 5. Once quiescent, sealing & pruning succeeds.
	written, err := s.CompactSessionHistory(ctx, id)
	if err != nil || written == 0 {
		t.Fatalf("quiescent CompactSessionHistory = (%d, %v), want > 0", written, err)
	}
	var rawCount int
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM stream_events WHERE session_id = ?`, id).Scan(&rawCount); err != nil {
		t.Fatal(err)
	}
	if rawCount != 0 {
		t.Fatalf("raw stream_events after quiescent seal = %d, want 0", rawCount)
	}
}

func TestCompactSessionHistoryPreservesFTS5AndCascadeDelete(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		Harness: "codex",
		Title:   "FTS Sealed Session",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	root := rootStreamID(id)
	mustJSON := func(v any) json.RawMessage {
		raw, _ := json.Marshal(v)
		return raw
	}

	batch := []domain.NewStreamEvent{
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "user", Text: "Explain hyperdrivecalibration sequence",
			}),
		},
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Hyperdrivecalibration completed with zero drift.",
			}),
		},
	}
	for i := range 260 {
		batch = append(batch, domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: fmt.Sprintf("f-%d", i), Name: "bash",
				Status: domain.ToolCallStatusCompleted, Summary: "echo ok", Output: "ok",
			}),
		})
	}
	if _, err := s.AppendEvents(ctx, id, batch); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompactSessionHistory(ctx, id); err != nil {
		t.Fatal(err)
	}

	var rawCount int
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM stream_events WHERE session_id = ?`, id).Scan(&rawCount); err != nil {
		t.Fatal(err)
	}
	if rawCount != 0 {
		t.Fatalf("expected 0 raw stream_events after compaction, got %d", rawCount)
	}

	// FTS5 search must still match the pruned message text.
	res, err := s.SearchSessions(ctx, "local", "hyperdrivecalibration", 10, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].SessionID != id {
		t.Fatalf("SearchSessions after compaction = %+v, want hit for %s", res.Hits, id)
	}

	// Deleting the session must clean FTS5 and all sealed chunk tables.
	if _, err := s.DeleteSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	resAfterDelete, err := s.SearchSessions(ctx, "local", "hyperdrivecalibration", 10, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(resAfterDelete.Hits) != 0 {
		t.Fatalf("SearchSessions after DeleteSession = %+v, want 0 hits", resAfterDelete.Hits)
	}
	for _, table := range []string{"session_history_chunks", "session_tool_body_chunks", "session_secret_marks", "session_secret_child_streams"} {
		var cnt int
		if err := s.readers.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table+" WHERE session_id = ?", id).Scan(&cnt); err != nil {
			t.Fatal(err)
		}
		if cnt != 0 {
			t.Fatalf("%s retained %d rows after DeleteSession", table, cnt)
		}
	}
}

func TestCompactSessionHistoryPreservesSecretsAndLateRedaction(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Secret Sealed"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	root := rootStreamID(id)
	child1 := id + ":secret-child-1"
	child2 := id + ":late-secret-child-2"
	mustJSON := func(v any) json.RawMessage {
		raw, _ := json.Marshal(v)
		return raw
	}

	if _, err := s.UpsertStream(ctx, domain.Stream{
		ID: child1, SessionID: id, ParentStreamID: root,
		Role: domain.StreamRoleSubagent, Title: "Early Secret Title", Status: domain.StreamStatusCompleted,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertStream(ctx, domain.Stream{
		ID: child2, SessionID: id, ParentStreamID: root,
		Role: domain.StreamRoleSubagent, Title: "Late Secret Child Title", Status: domain.StreamStatusCompleted,
	}); err != nil {
		t.Fatal(err)
	}

	batch := []domain.NewStreamEvent{
		// Pre-sealed secret tool call with child stream.
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, SecretToolCallID: "tc-secret-1",
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-secret-1", Name: "subagent",
				Category: domain.ToolCallCategorySubagent, Status: domain.ToolCallStatusCompleted,
				Summary: "TOPSECRET_EARLY", Output: "EARLY_SECRET_OUT", ChildStreamID: child1,
			}),
		},
		{
			StreamID: child1, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "classifiedchildtokenalpha",
			}),
		},
		// Initially public tool call with child stream that will receive a LATE secret mark AFTER pruning.
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-late", Name: "subagent",
				Category: domain.ToolCallCategorySubagent, Status: domain.ToolCallStatusCompleted,
				Summary: "LATE_SENTINEL_SUMMARY", RawArguments: `{"token":"LATE_SENTINEL_ARG"}`,
				Output: "LATE_SENTINEL_OUTPUT", ChildStreamID: child2,
			}),
		},
		{
			StreamID: child2, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "classifiedchildtokenbeta",
			}),
		},
	}
	for i := range 260 {
		batch = append(batch, domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: fmt.Sprintf("pub-%d", i), Name: "bash",
				Status: domain.ToolCallStatusCompleted, Summary: "echo public", Output: "public-ok",
			}),
		})
	}
	if _, err := s.AppendEvents(ctx, id, batch); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompactSessionHistory(ctx, id); err != nil {
		t.Fatal(err)
	}

	// Early secret child stream must remain hidden in SearchSessions after pruning.
	searchEarly, err := s.SearchSessions(ctx, "local", "classifiedchildtokenalpha", 10, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(searchEarly.Hits) != 0 {
		t.Fatalf("secret child1 leaked in SearchSessions after pruning: %+v", searchEarly.Hits)
	}

	// Apply a late secret mark on tc-late AFTER stream_events have been pruned.
	if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, SecretToolCallID: "tc-late",
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-late", Name: "subagent",
				Category: domain.ToolCallCategorySubagent, Status: domain.ToolCallStatusFailed,
				Summary: "LATE_SENTINEL_SUMMARY", Output: "LATE_SENTINEL_OUTPUT",
			}),
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Sealed chunks must remain intact (redacted in place, not deleted).
	var sealedChunks int
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_history_chunks WHERE session_id = ?`, id).Scan(&sealedChunks); err != nil {
		t.Fatal(err)
	}
	if sealedChunks == 0 {
		t.Fatal("late secret mark deleted authoritative sealed history chunks")
	}

	// Late secret child2 must now be excluded from FTS5 search and sanitized in streams.
	searchLate, err := s.SearchSessions(ctx, "local", "classifiedchildtokenbeta", 10, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(searchLate.Hits) != 0 {
		t.Fatalf("late secret child2 leaked in SearchSessions: %+v", searchLate.Hits)
	}

	// Zero occurrences of LATE_SENTINEL across ReadSessionHistory, ReadSessionSnapshot,
	// GetToolCallDetails, ReadSessionMessages, and raw decompressed chunk blobs.
	if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		for _, ev := range page.Events {
			if strings.Contains(string(ev.PayloadJSON), "LATE_SENTINEL") {
				t.Fatalf("ReadSessionHistory leaked late secret: %s", string(ev.PayloadJSON))
			}
		}
		for _, st := range page.Streams {
			if (st.ID == child1 || st.ID == child2) && st.Title != secretSubagentTitle {
				t.Fatalf("stream %s title = %q, want %q", st.ID, st.Title, secretSubagentTitle)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	details, err := s.GetToolCallDetails(ctx, id, root, "t1", "tc-late")
	if err != nil {
		t.Fatal(err)
	}
	if details.Summary != "" || details.RawArguments != "" || details.Output != "" || details.Error != "" {
		t.Fatalf("GetToolCallDetails leaked late secret: %+v", details)
	}

	msgs, err := s.ReadSessionMessages(ctx, id, domain.ReadSessionMessagesOpts{Tail: 300, IncludeTools: true})
	if err != nil {
		t.Fatal(err)
	}
	foundRedacted := false
	for _, m := range msgs.Messages {
		if m.ToolCall != nil && m.ToolCall.ToolCallID == "tc-late" {
			if !m.ToolCall.Redacted || m.ToolCall.Summary != "" || m.ToolCall.Output != "" {
				t.Fatalf("ReadSessionMessages leaked tc-late: %+v", m.ToolCall)
			}
			foundRedacted = true
		}
	}
	if !foundRedacted {
		t.Fatal("expected tc-late redacted entry in ReadSessionMessages")
	}

	// Verify raw persisted tool-body blobs themselves were scrubbed on disk.
	rows, err := s.readers.QueryContext(ctx, `SELECT format_version, payload_zstd FROM session_tool_body_chunks WHERE session_id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var fmtVer int
		var blob []byte
		if err := rows.Scan(&fmtVer, &blob); err != nil {
			t.Fatal(err)
		}
		recs, err := decodeToolBodyBlock(fmtVer, blob)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range recs {
			if strings.Contains(r.Summary+r.RawArguments+r.Output+r.Error, "LATE_SENTINEL") {
				t.Fatalf("persisted tool body block still contains scrubbed sentinel: %+v", r)
			}
		}
	}
}

func TestColdArchiveReportsRootTimestampError(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Archive candidate"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	if _, err := s.writer.ExecContext(ctx, "UPDATE sessions SET archived_at = 'invalid' WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.compactColdArchiveSession(ctx, id, time.Now()); changed || err == nil {
		t.Fatalf("corrupt archive timestamp: changed = %v, error = %v", changed, err)
	}
}

func TestColdArchiveCandidatesFollowOnlyArchivedRoots(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	cutoff := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	_, err := s.writer.ExecContext(ctx, `
		WITH roots(id, parent, archived, deleted) AS (VALUES
		    ('old', '', '2026-04-01T00:00:00Z', NULL),
		    ('child', 'old', NULL, NULL),
		    ('grandchild', 'child', '2026-07-01T00:00:00Z', NULL),
		    ('deleted', 'old', NULL, '2026-05-01T00:00:00Z'),
		    ('hidden', 'deleted', NULL, NULL),
		    ('at-cutoff', '', '2026-06-01T00:00:00Z', NULL),
		    ('recent', '', '2026-06-01T00:00:00.001Z', NULL),
		    ('invalid', '', 'invalid', NULL),
		    ('empty', '', '', NULL),
		    ('active', '', NULL, NULL),
		    ('archived-child', 'active', '2026-03-01T00:00:00Z', NULL)
		)
		INSERT INTO sessions(id, parent_session_id, kind, archived_at, deleted_at, title, harness, created_at, updated_at)
		SELECT id, parent, CASE WHEN parent = '' THEN 'user' ELSE 'subagent' END, archived, deleted,
		       id, 'codex', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'
		FROM roots;
		INSERT INTO session_tool_body_chunks(session_id, block_seq, from_seq, format_version, tier, key_hashes, payload_zstd)
		SELECT id, 1, 1, 1, CASE WHEN id = 'old' THEN 1 ELSE 0 END, X'00', X'00' FROM sessions;`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.listColdArchiveCandidates(ctx, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"child", "grandchild", "at-cutoff"}; !slices.Equal(got, want) {
		t.Fatalf("cold archive candidates = %v, want %v", got, want)
	}
}

func TestColdArchiveCompactionPolicyAndSubagentInheritance(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	s, err := Open(ctx, ":memory:", WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	mustJSON := func(v any) json.RawMessage {
		raw, _ := json.Marshal(v)
		return raw
	}
	longRead := strings.Repeat("file content line\n", 1500)
	longBash := "HEAD_MARKER_" + strings.Repeat("middle line\n", 1500) + "_TAIL_MARKER"
	longArgs := `{"command":"` + strings.Repeat("echo arg && ", 600) + `true"}`
	editDiff := "--- a/foo.go\n+++ b/foo.go\n" + strings.Repeat("+added line\n", 500)
	writeOut := strings.Repeat("written line\n", 500)
	failedBash := "FAIL_START\n" + strings.Repeat("stack frame\n", 500) + "FAIL_END"

	seedTools := func(sessionID, turnID string) {
		t.Helper()
		root := rootStreamID(sessionID)
		events := []domain.NewStreamEvent{
			{
				StreamID: root, TurnID: turnID, Kind: domain.StreamEventKindToolCall,
				PayloadJSON: mustJSON(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-read", Name: "read_file", Category: domain.ToolCallCategoryRead,
					Status: domain.ToolCallStatusCompleted, Summary: "read store.go", RawArguments: `{"path":"store.go"}`, Output: longRead,
				}),
			},
			{
				StreamID: root, TurnID: turnID, Kind: domain.StreamEventKindToolCall,
				PayloadJSON: mustJSON(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-bash", Name: "bash", Category: domain.ToolCallCategoryBash,
					Status: domain.ToolCallStatusCompleted, Summary: "go test ./...", RawArguments: longArgs, Output: longBash,
				}),
			},
			{
				StreamID: root, TurnID: turnID, Kind: domain.StreamEventKindToolCall,
				PayloadJSON: mustJSON(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-fail", Name: "bash", Category: domain.ToolCallCategoryBash,
					Status: domain.ToolCallStatusFailed, Summary: "go test ./...", Output: failedBash,
				}),
			},
			{
				StreamID: root, TurnID: turnID, Kind: domain.StreamEventKindToolCall,
				PayloadJSON: mustJSON(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-edit", Name: "edit_file", Category: domain.ToolCallCategoryEdit,
					Status: domain.ToolCallStatusCompleted, Summary: "edit foo.go", Output: editDiff,
				}),
			},
			{
				StreamID: root, TurnID: turnID, Kind: domain.StreamEventKindToolCall,
				PayloadJSON: mustJSON(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-write", Name: "write_file", Category: domain.ToolCallCategoryWrite,
					Status: domain.ToolCallStatusCompleted, Summary: "write bar.go", Output: writeOut,
				}),
			},
		}
		if _, err := s.AppendEvents(ctx, sessionID, events); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CompactSessionHistory(ctx, sessionID); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Old archived session + subagent child (archived 31 days ago).
	oldParent, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Old Parent"})
	if err != nil {
		t.Fatal(err)
	}
	oldChild, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		Harness: "codex", Title: "Old Subagent", Kind: domain.SessionKindSubagent, ParentSessionID: oldParent.Session.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	seedTools(oldParent.Session.ID, "t1")
	seedTools(oldChild.Session.ID, "t1")
	archiveTrue := true
	if _, _, err := s.PatchSession(ctx, domain.PatchSessionCmd{SessionID: oldParent.Session.ID, Archived: &archiveTrue}); err != nil {
		t.Fatal(err)
	}

	// Advance 26 days -> archive recentParent (will be only 5 days old when sweep runs at day 31).
	now = now.Add(26 * 24 * time.Hour)
	recentParent, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Recent Archived"})
	if err != nil {
		t.Fatal(err)
	}
	seedTools(recentParent.Session.ID, "t1")
	if _, _, err := s.PatchSession(ctx, domain.PatchSessionCmd{SessionID: recentParent.Session.ID, Archived: &archiveTrue}); err != nil {
		t.Fatal(err)
	}
	activeSess, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Unarchived"})
	if err != nil {
		t.Fatal(err)
	}
	seedTools(activeSess.Session.ID, "t1")

	// Advance 5 more days -> oldParent is 31 days archived, recentParent is 5 days archived.
	now = now.Add(5 * 24 * time.Hour)
	compacted, err := s.CompactColdArchiveSessionsOlderThan(ctx, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("CompactColdArchiveSessionsOlderThan: %v", err)
	}
	if compacted != 2 {
		t.Fatalf("cold compacted sessions = %d, want 2 (oldParent + oldChild)", compacted)
	}

	// Verify policy on both oldParent and its inherited subagent oldChild.
	for _, sid := range []string{oldParent.Session.ID, oldChild.Session.ID} {
		root := rootStreamID(sid)

		readDet, err := s.GetToolCallDetails(ctx, sid, root, "t1", "tc-read")
		if err != nil {
			t.Fatal(err)
		}
		if readDet.Output != "" || !readDet.OutputPruned || readDet.OutputTruncated || readDet.RawArguments != `{"path":"store.go"}` {
			t.Fatalf("session %s tc-read cold details = %+v", sid, readDet)
		}

		bashDet, err := s.GetToolCallDetails(ctx, sid, root, "t1", "tc-bash")
		if err != nil {
			t.Fatal(err)
		}
		if !bashDet.OutputTruncated || bashDet.OutputPruned ||
			!strings.HasPrefix(bashDet.Output, "HEAD_MARKER_") ||
			!strings.HasSuffix(bashDet.Output, "_TAIL_MARKER") ||
			!strings.Contains(bashDet.Output, coldArchiveTrimMarker) ||
			len(bashDet.Output) >= len(longBash) {
			t.Fatalf("session %s tc-bash cold details unexpected: len=%d truncated=%v pruned=%v", sid, len(bashDet.Output), bashDet.OutputTruncated, bashDet.OutputPruned)
		}
		if !strings.Contains(bashDet.RawArguments, coldArchiveArgsTrimMarker) {
			t.Fatalf("session %s tc-bash rawArgs were not trimmed: len=%d", sid, len(bashDet.RawArguments))
		}

		failDet, err := s.GetToolCallDetails(ctx, sid, root, "t1", "tc-fail")
		if err != nil || failDet.Output != failedBash || failDet.OutputPruned {
			t.Fatalf("session %s tc-fail was altered by cold compaction: len=%d err=%v", sid, len(failDet.Output), err)
		}
		editDet, err := s.GetToolCallDetails(ctx, sid, root, "t1", "tc-edit")
		if err != nil || editDet.Output != editDiff || editDet.OutputPruned {
			t.Fatalf("session %s tc-edit was altered by cold compaction: len=%d err=%v", sid, len(editDet.Output), err)
		}
		writeDet, err := s.GetToolCallDetails(ctx, sid, root, "t1", "tc-write")
		if err != nil || writeDet.Output != writeOut || writeDet.OutputPruned {
			t.Fatalf("session %s tc-write was altered by cold compaction: len=%d err=%v", sid, len(writeDet.Output), err)
		}
	}

	// Verify recentArchived and unarchived remained lossless (tier=0).
	for _, sid := range []string{recentParent.Session.ID, activeSess.Session.ID} {
		det, err := s.GetToolCallDetails(ctx, sid, rootStreamID(sid), "t1", "tc-read")
		if err != nil {
			t.Fatal(err)
		}
		if det.Output != longRead || det.OutputPruned {
			t.Fatalf("session %s should remain lossless, got len=%d pruned=%v", sid, len(det.Output), det.OutputPruned)
		}
	}

	// Unarchive oldParent and append a new turn: new tool body chunk must be lossless tier=0.
	archiveFalse := false
	if _, _, err := s.PatchSession(ctx, domain.PatchSessionCmd{SessionID: oldParent.Session.ID, Archived: &archiveFalse}); err != nil {
		t.Fatal(err)
	}
	var newTurn []domain.NewStreamEvent
	newTurn = append(newTurn, domain.NewStreamEvent{
		StreamID: rootStreamID(oldParent.Session.ID), TurnID: "t2", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-fresh", Name: "read_file", Category: domain.ToolCallCategoryRead,
			Status: domain.ToolCallStatusCompleted, Summary: "read fresh.go", Output: longRead,
		}),
	})
	if _, err := s.AppendEvents(ctx, oldParent.Session.ID, newTurn); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompactSessionHistory(ctx, oldParent.Session.ID); err != nil {
		t.Fatal(err)
	}
	freshDet, err := s.GetToolCallDetails(ctx, oldParent.Session.ID, rootStreamID(oldParent.Session.ID), "t2", "tc-fresh")
	if err != nil {
		t.Fatal(err)
	}
	if freshDet.Output != longRead || freshDet.OutputPruned {
		t.Fatalf("fresh post-unarchive tool call should be lossless, got len=%d pruned=%v", len(freshDet.Output), freshDet.OutputPruned)
	}
}

func TestIdleWindowVacuumReclaimsDiskSpaceAndRespectsActivity(t *testing.T) {
	ctx := context.Background()
	var clockUnix atomic.Int64
	baseTime := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	clockUnix.Store(baseTime.UnixNano())
	clock := func() time.Time { return time.Unix(0, clockUnix.Load()).UTC() }

	dbPath := filepath.Join(t.TempDir(), "zavod.sqlite")
	s, err := Open(ctx, dbPath, WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	var engineIdle atomic.Bool
	engineIdle.Store(true)
	s.compactMu.Lock()
	s.maintCfg = StorageMaintenanceConfig{
		ColdArchiveAge:  DefaultColdArchiveAge,
		IdleVacuumDelay: 5 * time.Minute,
		NodeIdleCheck:   func(context.Context) bool { return engineIdle.Load() },
	}
	s.maintStartedAt = baseTime
	s.compactMu.Unlock()

	mustJSON := func(v any) json.RawMessage {
		raw, _ := json.Marshal(v)
		return raw
	}

	// Seed 2 bloated sessions simulating repetitive running->completed bash streaming
	// so the SQLite file grows to several MiB before sealing.
	var sessionIDs []string
	chunkOutput := strings.Repeat("build step output line: compiling internal/store/session_history.go\n", 120)
	for sIdx := range 2 {
		created, err := s.CreateSession(ctx, domain.CreateSessionCmd{
			Harness: "codex",
			Title:   fmt.Sprintf("Bloated session %d", sIdx),
		})
		if err != nil {
			t.Fatal(err)
		}
		sid := created.Session.ID
		sessionIDs = append(sessionIDs, sid)
		root := rootStreamID(sid)

		var batch []domain.NewStreamEvent
		for tc := range 35 {
			tcID := fmt.Sprintf("bash-%d", tc)
			// 8 intermediate running snapshots + 1 completed snapshot per tool call.
			for step := 1; step <= 8; step++ {
				batch = append(batch, domain.NewStreamEvent{
					StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
					PayloadJSON: mustJSON(domain.ToolCallEventPayload{
						Kind: domain.StreamEventKindToolCall, ToolCallID: tcID, Name: "bash", Category: domain.ToolCallCategoryBash,
						Status: domain.ToolCallStatusRunning, Summary: "go test ./...",
						Output: strings.Repeat(chunkOutput, step/2+1),
					}),
				})
			}
			batch = append(batch, domain.NewStreamEvent{
				StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
				PayloadJSON: mustJSON(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: tcID, Name: "bash", Category: domain.ToolCallCategoryBash,
					Status: domain.ToolCallStatusCompleted, Summary: "go test ./...",
					Output: strings.Repeat(chunkOutput, 5),
				}),
			})
		}
		if _, err := s.AppendEvents(ctx, sid, batch); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.writer.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	infoBefore, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if infoBefore.Size() < 2<<20 {
		t.Fatalf("expected seeded DB >= 2 MiB, got %d bytes", infoBefore.Size())
	}

	// Seal both sessions; freelist pages accumulate until idle VACUUM runs.
	for _, sid := range sessionIDs {
		if _, err := s.CompactSessionHistory(ctx, sid); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Refuses VACUUM before IdleVacuumDelay elapses.
	if ran, err := s.MaybeVacuumIfIdle(ctx); err != nil || ran {
		t.Fatalf("MaybeVacuumIfIdle before idle delay = (%v, %v), want (false, nil)", ran, err)
	}

	// Advance clock past 5-minute idle delay.
	clockUnix.Store(baseTime.Add(6 * time.Minute).UnixNano())

	// 2. Refuses VACUUM when NodeIdleCheck reports engine busy.
	engineIdle.Store(false)
	if ran, err := s.MaybeVacuumIfIdle(ctx); err != nil || ran {
		t.Fatalf("MaybeVacuumIfIdle while engine busy = (%v, %v), want (false, nil)", ran, err)
	}
	engineIdle.Store(true)

	// 3. Refuses VACUUM when any session is running.
	if _, _, err := s.UpdateSessionRuntime(ctx, sessionIDs[0], domain.SessionStatusRunning, nil); err != nil {
		t.Fatal(err)
	}
	clockUnix.Store(baseTime.Add(12 * time.Minute).UnixNano())
	if ran, err := s.MaybeVacuumIfIdle(ctx); err != nil || ran {
		t.Fatalf("MaybeVacuumIfIdle while session running = (%v, %v), want (false, nil)", ran, err)
	}
	if _, _, err := s.UpdateSessionRuntime(ctx, sessionIDs[0], domain.SessionStatusIdle, nil); err != nil {
		t.Fatal(err)
	}

	// 4. Refuses VACUUM when a snooze wake is imminent (within 30 seconds).
	imminent := baseTime.Add(18*time.Minute + 30*time.Second)
	if _, _, err := s.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sessionIDs[0],
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &imminent},
	}); err != nil {
		t.Fatal(err)
	}
	clockUnix.Store(baseTime.Add(18 * time.Minute).UnixNano())
	if ran, err := s.MaybeVacuumIfIdle(ctx); err != nil || ran {
		t.Fatalf("MaybeVacuumIfIdle with imminent snooze = (%v, %v), want (false, nil)", ran, err)
	}
	if _, _, err := s.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sessionIDs[0],
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeNone},
	}); err != nil {
		t.Fatal(err)
	}

	// 5. Once genuinely idle for > IdleVacuumDelay, runs one-time VACUUM and switches to auto_vacuum=INCREMENTAL.
	clockUnix.Store(baseTime.Add(25 * time.Minute).UnixNano())
	ran, err := s.MaybeVacuumIfIdle(ctx)
	if err != nil || !ran {
		t.Fatalf("MaybeVacuumIfIdle when idle = (%v, %v), want (true, nil)", ran, err)
	}
	statsAfter, err := s.StorageStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if statsAfter.AutoVacuum != 2 || statsAfter.FreelistCount != 0 {
		t.Fatalf("StorageStats after idle VACUUM = %+v, want AutoVacuum=2 FreelistCount=0", statsAfter)
	}
	infoAfter, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ratio := float64(infoBefore.Size()) / float64(infoAfter.Size())
	if ratio < 10.0 {
		t.Fatalf("physical DB shrinkage too small: before=%d after=%d (%.2fx, want >= 10x)", infoBefore.Size(), infoAfter.Size(), ratio)
	}

	// 6. Subsequent deletions create freelist pages reclaimed non-blockingly via IncrementalVacuumStep.
	if _, err := s.DeleteSession(ctx, sessionIDs[1]); err != nil {
		t.Fatal(err)
	}
	statsBeforeInc, err := s.StorageStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if statsBeforeInc.FreelistCount > 0 {
		for range 8 {
			more, err := s.IncrementalVacuumStep(ctx, 64)
			if err != nil {
				t.Fatalf("IncrementalVacuumStep: %v", err)
			}
			if !more {
				break
			}
		}
		statsAfterInc, err := s.StorageStats(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if statsAfterInc.FreelistCount >= statsBeforeInc.FreelistCount {
			t.Fatalf("IncrementalVacuumStep did not reclaim pages: before=%d after=%d", statsBeforeInc.FreelistCount, statsAfterInc.FreelistCount)
		}
	}
}

func TestLegacyFlateChunkReadAndUpgradeToSealedZstd(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	root := rootStreamID(id)
	mustJSON := func(v any) json.RawMessage {
		raw, _ := json.Marshal(v)
		return raw
	}

	ev, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "legacy-tc", Name: "bash", Category: domain.ToolCallCategoryBash,
				Status: domain.ToolCallStatusCompleted, Summary: "echo legacy", Output: "legacy-full-output",
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Build a legacy format_version=1 (raw flate) unsealed chunk covering seq 0..ev[0].Seq.
	legacyEvents := []domain.StreamEvent{
		{
			Seq:       ev[0].Seq,
			SessionID: id,
			StreamID:  root,
			TurnID:    "t1",
			Kind:      domain.StreamEventKindToolCall,
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "legacy-tc", Name: "bash", Category: domain.ToolCallCategoryBash,
				Status: domain.ToolCallStatusCompleted, Summary: "echo legacy", DetailsDeferred: true,
			}),
			CreatedAt: ev[0].CreatedAt,
		},
	}
	flatePayload := encodeLegacyFlateEventsForTest(t, legacyEvents)
	if _, err := s.writer.ExecContext(ctx, insertSessionHistoryChunkSQL,
		id, ev[0].Seq, 0, historyChunkFormatVersionFlate, 0, 1, 2, "{}", flatePayload,
	); err != nil {
		t.Fatal(err)
	}

	// Reading must decode legacy v1 flate seamlessly.
	var v1Read []domain.StreamEvent
	if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		v1Read = append(v1Read, page.Events...)
		return nil
	}); err != nil {
		t.Fatalf("ReadSessionHistory over legacy v1 flate chunk: %v", err)
	}
	if len(v1Read) != 1 || v1Read[0].Seq != ev[0].Seq {
		t.Fatalf("unexpected v1 flate read: %+v", v1Read)
	}

	// CompactSessionHistory upgrades legacy v1 unsealed chunk to sealed v2 zstd + tool body chunk and prunes stream_events.
	written, err := s.CompactSessionHistory(ctx, id)
	if err != nil || written == 0 {
		t.Fatalf("CompactSessionHistory upgrade = (%d, %v), want > 0", written, err)
	}
	var fmtVer int
	var rawCount int
	if err := s.readers.QueryRowContext(ctx, `SELECT format_version FROM session_history_chunks WHERE session_id = ?`, id).Scan(&fmtVer); err != nil {
		t.Fatal(err)
	}
	if err := s.readers.QueryRowContext(ctx, `SELECT COUNT(*) FROM stream_events WHERE session_id = ?`, id).Scan(&rawCount); err != nil {
		t.Fatal(err)
	}
	if fmtVer != historyChunkFormatVersion || rawCount != 0 {
		t.Fatalf("after v1 upgrade: format_version=%d rawCount=%d, want (%d, 0)", fmtVer, rawCount, historyChunkFormatVersion)
	}
	det, err := s.GetToolCallDetails(ctx, id, root, "t1", "legacy-tc")
	if err != nil || det.Output != "legacy-full-output" {
		t.Fatalf("GetToolCallDetails after v1 upgrade = (%+v, %v)", det, err)
	}
}

func encodeLegacyFlateEventsForTest(t *testing.T, events []domain.StreamEvent) []byte {
	t.Helper()
	var raw []byte
	raw = binary.AppendUvarint(raw, uint64(len(events)))
	for _, ev := range events {
		raw = binary.AppendVarint(raw, ev.Seq)
		raw = binary.AppendVarint(raw, ev.CreatedAt.UTC().UnixNano())
		raw = appendLengthPrefixedString(raw, ev.StreamID)
		raw = appendLengthPrefixedString(raw, ev.TurnID)
		raw = appendLengthPrefixedString(raw, string(ev.Kind))
		raw = append(raw, 0)
		raw = binary.AppendUvarint(raw, uint64(len(ev.PayloadJSON)))
		raw = append(raw, ev.PayloadJSON...)
	}
	var buf bytes.Buffer
	zw, err := flate.NewWriter(&buf, flate.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCompactSessionHistoryCoalesceOverflowPreservesContiguity(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	root := rootStreamID(id)
	mustJSON := func(v any) json.RawMessage {
		raw, _ := json.Marshal(v)
		return raw
	}

	// Turn 1: ~900 KiB (< historyPageTarget/2, so eligible for coalescing) ending
	// in a merged tool_call pair so the last compacted event seq < compacted_through_seq.
	var turn1 []domain.NewStreamEvent
	turn1 = append(turn1, domain.NewStreamEvent{
		StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage,
		PayloadJSON: mustJSON(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m1",
			Text: strings.Repeat("a", 850<<10),
		}),
	})
	for i := range 130 {
		tcID := fmt.Sprintf("t1-tc-%d", i)
		turn1 = append(turn1,
			domain.NewStreamEvent{
				StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
				PayloadJSON: mustJSON(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: tcID, Name: "bash",
					Status: domain.ToolCallStatusRunning, Summary: "echo ok",
				}),
			},
			domain.NewStreamEvent{
				StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
				PayloadJSON: mustJSON(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: tcID, Name: "bash",
					Status: domain.ToolCallStatusCompleted, Summary: "echo ok", Output: "ok",
				}),
			},
		)
	}
	if _, err := s.AppendEvents(ctx, id, turn1); err != nil {
		t.Fatal(err)
	}
	if written, err := s.CompactSessionHistory(ctx, id); err != nil || written != 1 {
		t.Fatalf("turn1 CompactSessionHistory = (%d, %v), want (1, nil)", written, err)
	}

	// Turn 2: first raw event is ~1.5 MiB so 900 KiB + 1.5 MiB > historyPageTarget (2 MiB),
	// forcing the coalescing pass to flush turn 1 before accepting turn 2's first event.
	turn2 := []domain.NewStreamEvent{
		{
			StreamID: root, TurnID: "t2", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m2",
				Text: strings.Repeat("b", 1500<<10),
			}),
		},
	}
	if _, err := s.AppendEvents(ctx, id, turn2); err != nil {
		t.Fatal(err)
	}
	if written, err := s.CompactSessionHistory(ctx, id); err != nil || written < 2 {
		t.Fatalf("turn2 CompactSessionHistory = (%d, %v), want >= 2", written, err)
	}

	var gotDeferred, gotFull int
	if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		gotDeferred += len(page.Events)
		return nil
	}); err != nil {
		t.Fatalf("ReadSessionHistory(defer=true) after coalesce overflow: %v", err)
	}
	if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: false}, func(page domain.SessionHistoryPage) error {
		gotFull += len(page.Events)
		return nil
	}); err != nil {
		t.Fatalf("ReadSessionHistory(defer=false) after coalesce overflow: %v", err)
	}
	// 1 session event + m1 + 130 merged tool calls + m2 = 133 events.
	if gotDeferred != 133 || gotFull != 133 {
		t.Fatalf("events after coalesce overflow = (deferred=%d, full=%d), want (133, 133)", gotDeferred, gotFull)
	}
}

func TestCompactSessionHistoryDefersWhileReadSessionHistoryActive(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	mustJSON := func(v any) json.RawMessage {
		raw, _ := json.Marshal(v)
		return raw
	}

	// Subcase A: unsealed multi-page session; CompactSessionHistory called mid-read must defer.
	sA, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	idA := sA.Session.ID
	rootA := rootStreamID(idA)
	var batchA []domain.NewStreamEvent
	for i := range 260 {
		batchA = append(batchA, domain.NewStreamEvent{
			StreamID: rootA, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant",
				MessageID: fmt.Sprintf("m-%d", i), Text: strings.Repeat("x", 12000),
			}),
		})
	}
	if _, err := s.AppendEvents(ctx, idA, batchA); err != nil {
		t.Fatal(err)
	}

	var pagesA, eventsA int
	if err := s.ReadSessionHistory(ctx, idA, "", 0, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		if len(page.Events) == 0 {
			return nil
		}
		pagesA++
		eventsA += len(page.Events)
		if pagesA == 1 {
			written, cErr := s.CompactSessionHistory(ctx, idA)
			if cErr != nil || written != 0 {
				t.Fatalf("CompactSessionHistory during active read = (%d, %v), want (0, nil)", written, cErr)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadSessionHistory subcase A failed: %v", err)
	}
	if pagesA < 2 || eventsA != 261 {
		t.Fatalf("subcase A read = (pages=%d, events=%d), want (>=2, 261)", pagesA, eventsA)
	}
	if written, err := s.CompactSessionHistory(ctx, idA); err != nil || written < 2 {
		t.Fatalf("post-read CompactSessionHistory subcase A = (%d, %v), want >= 2", written, err)
	}

	// Subcase B: sealed multi-chunk session where trailing chunk is underfull and a new raw
	// tail arrives; compaction coalescing past reader's tip must defer while read is active.
	var batchB []domain.NewStreamEvent
	for i := range 260 {
		batchB = append(batchB, domain.NewStreamEvent{
			StreamID: rootA, TurnID: "t2", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: fmt.Sprintf("t2-%d", i), Name: "bash",
				Status: domain.ToolCallStatusCompleted, Summary: "echo ok", Output: "ok",
			}),
		})
	}
	if _, err := s.AppendEvents(ctx, idA, batchB); err != nil {
		t.Fatal(err)
	}
	var pagesB, eventsB int
	if err := s.ReadSessionHistory(ctx, idA, "", 0, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		if len(page.Events) == 0 {
			return nil
		}
		pagesB++
		eventsB += len(page.Events)
		if pagesB == 1 {
			written, cErr := s.CompactSessionHistory(ctx, idA)
			if cErr != nil || written != 0 {
				t.Fatalf("CompactSessionHistory during chunked read = (%d, %v), want (0, nil)", written, cErr)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadSessionHistory subcase B failed: %v", err)
	}
	if eventsB != 261+260 {
		t.Fatalf("subcase B events = %d, want %d", eventsB, 261+260)
	}
	if written, err := s.CompactSessionHistory(ctx, idA); err != nil || written == 0 {
		t.Fatalf("post-read CompactSessionHistory subcase B = (%d, %v), want > 0", written, err)
	}
}

func TestColdArchiveMergesSplitBlocksAndGuardsSecrets(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	s, err := Open(ctx, ":memory:", WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	root := rootStreamID(id)
	archiveTrue := true
	if _, _, err := s.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, Archived: &archiveTrue}); err != nil {
		t.Fatal(err)
	}

	// Manually seed two tier=0 tool-body blocks where tc-split starts as running
	// in block 1 and ends as failed with a long error trace in block 2.
	longFailure := "TRACE_START\n" + strings.Repeat("frame()\n", 900) + "TRACE_END"
	blk1, err := packToolBodyChunks([]toolBodyRecord{
		{
			Seq: 10, StreamID: root, TurnID: "t1", ToolCallID: "tc-split",
			Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusRunning,
			Summary: "go test ./...", Output: "running...",
		},
		{
			Seq: 11, StreamID: root, TurnID: "t1", ToolCallID: "tc-secret-cold",
			Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusCompleted,
			Summary: "SECRET_COLD_VALUE", Output: "SECRET_COLD_OUTPUT",
		},
	}, 0, toolBodyTierLossless)
	if err != nil {
		t.Fatal(err)
	}
	blk2, err := packToolBodyChunks([]toolBodyRecord{
		{
			Seq: 20, StreamID: root, TurnID: "t1", ToolCallID: "tc-split",
			Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusFailed,
			Summary: "go test ./...", Output: longFailure,
		},
	}, 11, toolBodyTierLossless)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range append(blk1, blk2...) {
		if _, err := s.writer.ExecContext(ctx, insertToolBodyChunkSQL,
			id, b.blockSeq, b.fromSeq, b.formatVersion, b.tier, b.keyHashes, b.payloadZstd,
		); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.writer.ExecContext(ctx, `
INSERT INTO session_secret_marks (session_id, stream_id, turn_id, tool_call_id, invalidate_through_seq)
VALUES (?, ?, 't1', 'tc-secret-cold', 10)`, id, root); err != nil {
		t.Fatal(err)
	}

	now = now.Add(35 * 24 * time.Hour)
	compacted, err := s.CompactColdArchiveSessionsOlderThan(ctx, 30*24*time.Hour)
	if err != nil || compacted != 1 {
		t.Fatalf("CompactColdArchiveSessionsOlderThan = (%d, %v), want (1, nil)", compacted, err)
	}

	// Split failed tool call must keep its full verbatim output.
	splitDet, err := s.GetToolCallDetails(ctx, id, root, "t1", "tc-split")
	if err != nil {
		t.Fatal(err)
	}
	if splitDet.Output != longFailure || splitDet.OutputTruncated || splitDet.OutputPruned {
		t.Fatalf("split failed tool call altered: len=%d trunc=%v pruned=%v", len(splitDet.Output), splitDet.OutputTruncated, splitDet.OutputPruned)
	}

	// Secret tool call must be scrubbed inside persisted tier=1 blob on disk.
	var payload []byte
	if err := s.readers.QueryRowContext(ctx, `SELECT payload_zstd FROM session_tool_body_chunks WHERE session_id = ? AND tier = 1`, id).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	recs, err := decodeToolBodyBlock(toolBodyChunkFormatVersion, payload)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if strings.Contains(r.Summary+r.RawArguments+r.Output+r.Error, "SECRET_COLD") {
			t.Fatalf("cold archive tier=1 block retained secret bytes: %+v", r)
		}
	}
}

func TestReadHistoryPreviewPreservesContiguityOnRawByteBudget(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	root := rootStreamID(id)
	mustJSON := func(v any) json.RawMessage {
		raw, _ := json.Marshal(v)
		return raw
	}

	var turn1 []domain.NewStreamEvent
	for i := range 260 {
		turn1 = append(turn1, domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant",
				MessageID: fmt.Sprintf("sealed-%d", i), Text: fmt.Sprintf("sealed msg %d", i),
			}),
		})
	}
	if _, err := s.AppendEvents(ctx, id, turn1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompactSessionHistory(ctx, id); err != nil {
		t.Fatal(err)
	}

	// Append 2 large raw tail messages (~180 KiB each). Reading backwards fits
	// rawTail[1] (180 KiB <= 256 KiB) and breaks on rawTail[0] (360 KiB > 256 KiB).
	// Preview must NOT skip over rawTail[0] to prepend older sealed messages.
	rawTail, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{
		{
			StreamID: root, TurnID: "t2", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "raw-0",
				Text: strings.Repeat("x", 180<<10),
			}),
		},
		{
			StreamID: root, TurnID: "t2", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "raw-1",
				Text: strings.Repeat("y", 180<<10),
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var preview []domain.StreamEvent
	if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		if page.Session != nil {
			preview = page.PreviewEvents
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(preview) != 1 || preview[0].Seq != rawTail[1].Seq {
		t.Fatalf("PreviewEvents = %d events (firstSeq=%d), want only contiguous rawTail[1] (seq=%d)",
			len(preview), func() int64 {
				if len(preview) > 0 {
					return preview[0].Seq
				}
				return 0
			}(), rawTail[1].Seq)
	}
}

func TestLateEventOnOlderSealedTurnDoesNotClearLatestTurnResult(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	root := rootStreamID(id)
	mustJSON := func(v any) json.RawMessage {
		raw, _ := json.Marshal(v)
		return raw
	}

	batch := []domain.NewStreamEvent{
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-old", Name: "bash",
				Status: domain.ToolCallStatusCompleted, Summary: "echo old", Output: "old",
			}),
		},
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Turn 1 done",
			}),
		},
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindTurn,
			PayloadJSON: mustJSON(domain.TurnEventPayload{
				Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
			}),
		},
	}
	for i := range 260 {
		batch = append(batch, domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: fmt.Sprintf("pad-%d", i), Name: "bash",
				Status: domain.ToolCallStatusCompleted, Summary: "echo pad", Output: "pad",
			}),
		})
	}
	batch = append(batch,
		domain.NewStreamEvent{
			StreamID: root, TurnID: "t2", Kind: domain.StreamEventKindMessage,
			PayloadJSON: mustJSON(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Turn 2 final result",
			}),
		},
		domain.NewStreamEvent{
			StreamID: root, TurnID: "t2", Kind: domain.StreamEventKindTurn,
			PayloadJSON: mustJSON(domain.TurnEventPayload{
				Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
			}),
		},
	)
	if _, err := s.AppendEvents(ctx, id, batch); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompactSessionHistory(ctx, id); err != nil {
		t.Fatal(err)
	}

	// Late secret mark targeting older sealed turn t1 must NOT overwrite or clear t2's result preview.
	if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{
		{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, SecretToolCallID: "tc-old",
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-old", Name: "bash",
				Status: domain.ToolCallStatusFailed,
			}),
		},
	}); err != nil {
		t.Fatal(err)
	}

	summary, err := s.GetShellSession(ctx, "local", id)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Result == nil || summary.Result.TurnID != "t2" || summary.Result.Text != "Turn 2 final result" {
		t.Fatalf("summary.Result after late event on sealed t1 = %+v, want t2 'Turn 2 final result'", summary.Result)
	}
}

func TestStoreSetColdArchiveAgeAndNodeStorageStats(t *testing.T) {
	ctx := context.Background()
	baseNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := baseNow
	dbPath := filepath.Join(t.TempDir(), "storage.sqlite")
	s, err := Open(ctx, dbPath, WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	stats, err := s.NodeStorageStats(ctx)
	if err != nil {
		t.Fatalf("NodeStorageStats: %v", err)
	}
	if stats.DBBytes <= 0 || stats.FreelistBytes < 0 {
		t.Fatalf("unexpected NodeStorageStats = %+v", stats)
	}

	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	root := rootStreamID(id)
	mustJSON := func(v any) json.RawMessage {
		raw, _ := json.Marshal(v)
		return raw
	}
	var batch []domain.NewStreamEvent
	for i := range 270 {
		batch = append(batch, domain.NewStreamEvent{
			StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall,
			PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: fmt.Sprintf("read-%d", i), Name: "read",
				Category: domain.ToolCallCategoryRead, Status: domain.ToolCallStatusCompleted,
				Summary: "read file", Output: strings.Repeat("file-content-", 30),
			}),
		})
	}
	if _, err := s.AppendEvents(ctx, id, batch); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompactSessionHistory(ctx, id); err != nil {
		t.Fatal(err)
	}
	archiveTrue := true
	if _, _, err := s.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, Archived: &archiveTrue}); err != nil {
		t.Fatal(err)
	}

	// Advance clock 5 days (younger than default 30d, older than 2d override).
	now = baseNow.Add(5 * 24 * time.Hour)

	// Runtime override applied before StartBackgroundStorageMaintenance must survive startup.
	s.SetColdArchiveAge(0)
	s.StartBackgroundStorageMaintenance(ctx, StorageMaintenanceConfig{
		ColdArchiveAge: 24 * time.Hour,
	})
	if n, err := s.CompactColdArchiveSessions(ctx); err != nil || n != 0 {
		t.Fatalf("disabled cold archive compacted %d sessions (err=%v), want 0", n, err)
	}

	// The startup sweep must not race the manual pass for the same session.
	s.stopBackgroundHistoryCompaction()

	// Re-enabling with 2d threshold compacts the 5-day-old archived session.
	s.SetColdArchiveAge(2 * 24 * time.Hour)
	if n, err := s.CompactColdArchiveSessions(ctx); err != nil || n != 1 {
		t.Fatalf("enabled cold archive compacted %d sessions (err=%v), want 1", n, err)
	}
}
