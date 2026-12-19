package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestHistoryPreviewIsBoundedAndSeparateFromReplay(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	session, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := session.Session.ID
	rows := make([]domain.NewStreamEvent, 160)
	for i := range rows {
		rows[i] = domain.NewStreamEvent{
			Kind:        domain.StreamEventKindMessage,
			PayloadJSON: json.RawMessage(`{"kind":"message","role":"assistant","text":"reply"}`),
		}
	}
	// Dropping this action would merge otherwise separate streaming replies.
	rows[len(rows)-18] = domain.NewStreamEvent{
		Kind:        domain.StreamEventKindToolCall,
		PayloadJSON: json.RawMessage(`{"kind":"tool_call","toolCallId":"boundary","name":"read","status":"completed"}`),
	}
	committed, err := s.AppendEvents(ctx, id, rows)
	if err != nil {
		t.Fatal(err)
	}
	var epoch string
	var replayed int
	err = s.ReadSessionHistory(ctx, id, "", 0, func(page domain.SessionHistoryPage) error {
		if page.Session != nil {
			epoch = page.NodeEpoch
			if len(page.PreviewEvents) != 64 || len(page.Events) != 0 {
				t.Fatalf("header has %d preview and %d replay events", len(page.PreviewEvents), len(page.Events))
			}
			for i, event := range page.PreviewEvents {
				if event.Seq != committed[len(committed)-64+i].Seq {
					t.Fatalf("unexpected preview sequence at %d: %d", i, event.Seq)
				}
			}
		}
		for _, event := range page.Events {
			if event.Kind == domain.StreamEventKindMessage {
				replayed++
			}
		}
		return nil
	})
	if err != nil || replayed != len(rows)-1 {
		t.Fatalf("replayed %d messages: %v", replayed, err)
	}
	err = s.ReadSessionHistory(ctx, id, epoch, committed[len(committed)-2].Seq, func(page domain.SessionHistoryPage) error {
		if len(page.PreviewEvents) > 0 {
			t.Fatal("short incremental resume included a preview")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// A long resume also gets a preview, but never skip across an oversized event.
	rows[len(rows)-2].PayloadJSON = json.RawMessage(`{"kind":"message","role":"assistant","text":"` + strings.Repeat("x", 256<<10) + `"}`)
	more, err := s.AppendEvents(ctx, id, rows)
	if err != nil {
		t.Fatal(err)
	}
	err = s.ReadSessionHistory(ctx, id, epoch, committed[len(committed)-1].Seq, func(page domain.SessionHistoryPage) error {
		if page.Session != nil && (len(page.PreviewEvents) != 1 || page.PreviewEvents[0].Seq != more[len(more)-1].Seq) {
			t.Fatalf("expected only the event after the oversized message, got %d events", len(page.PreviewEvents))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSessionHistoryAbortsAfterCascadeDeleteBetweenEventPages(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	session, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := session.Session.ID
	if _, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		SessionID: id, Text: strings.Repeat("x", historyPageTarget+1),
	}); err != nil {
		t.Fatal(err)
	}

	var eventPages int
	err = s.ReadSessionHistory(ctx, id, "", 0, func(page domain.SessionHistoryPage) error {
		if got := s.historyReaders.Stats().InUse; got != 0 {
			t.Errorf("%d SQLite history connections in use during send", got)
		}
		if len(page.Events) == 0 {
			return nil
		}
		eventPages++
		if eventPages > 1 {
			t.Fatal("sent another event page after the cascading delete")
		}
		_, err := s.DeleteSession(ctx, id)
		return err
	})
	if !errors.Is(err, domain.ErrNotFound) || eventPages != 1 {
		t.Fatalf("read returned %v after %d event pages, want not found after one page", err, eventPages)
	}
}

func TestSessionHistoryReleasesAnonymousSpoolOnCancellation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := openTestStore(t)
	session, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := session.Session.ID
	if _, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		SessionID: id, Text: strings.Repeat("x", historyPageTarget+1),
	}); err != nil {
		t.Fatal(err)
	}

	var pages int
	err = s.ReadSessionHistory(ctx, id, "", 0, func(page domain.SessionHistoryPage) error {
		pages++
		if page.Session == nil || pages != 1 {
			t.Fatal("sent a page after cancellation")
		}
		if used := s.historySpoolBytes.Load(); used <= historyPageTarget {
			t.Fatalf("large baseline reserved only %d spool bytes", used)
		}
		entries, err := os.ReadDir(tmp)
		if err != nil || len(entries) != 0 {
			t.Fatalf("active spool has directory entries %v: %v", entries, err)
		}
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || pages != 1 {
		t.Fatalf("read returned %v after %d pages, want cancellation after header", err, pages)
	}
	if used := s.historySpoolBytes.Load(); used != 0 {
		t.Errorf("canceled baseline still reserves %d spool bytes", used)
	}
}

func TestReadSessionHistoryCompactsSupersededEventsPreservingOrderAndBoundaries(t *testing.T) {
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

	events := []domain.NewStreamEvent{
		// Streaming assistant deltas by messageId followed by final non-delta message.
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: mustJSON(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m1", Delta: true, Text: "Hel",
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: mustJSON(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m1", Delta: true, Text: "lo",
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: mustJSON(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m1", Delta: false, Text: "Hello world", Phase: domain.MessagePhaseCommentary,
		})},
		// Consecutive thinking deltas.
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindThinking, PayloadJSON: mustJSON(domain.ThinkingEventPayload{
			Kind: domain.StreamEventKindThinking, Delta: true, Text: "step 1 ",
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindThinking, PayloadJSON: mustJSON(domain.ThinkingEventPayload{
			Kind: domain.StreamEventKindThinking, Delta: true, Text: "step 2", Finished: true,
		})},
		// Interleaved parallel tool calls: tc-a starts first, tc-b runs and finishes, tc-a finishes last.
		// Compaction must keep tc-a at its first-seen position before tc-b, with tc-a's final payload
		// preserving rawArguments from its start event when later updates omit rawArguments.
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-a", Name: "bash", Status: domain.ToolCallStatusRunning,
			Summary: "echo a", RawArguments: `{"cmd":"echo a"}`, Output: "a1\n",
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-b", Name: "read", Status: domain.ToolCallStatusRunning, Summary: "README.md",
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-a", Name: "bash", Status: domain.ToolCallStatusRunning, Output: "a1\na2\n",
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-b", Name: "read", Status: domain.ToolCallStatusCompleted, Output: "ok",
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-a", Name: "bash", Status: domain.ToolCallStatusCompleted, Output: "a1\na2\na3\n",
		})},
		// Context events before and after compaction: only the latest before compaction and latest after compaction remain.
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindContext, PayloadJSON: mustJSON(domain.ContextEventPayload{
			Kind: domain.StreamEventKindContext, ContextUsed: 1000, ContextLimit: 10000,
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindContext, PayloadJSON: mustJSON(domain.ContextEventPayload{
			Kind: domain.StreamEventKindContext, ContextUsed: 2000, ContextLimit: 10000,
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindCompaction, PayloadJSON: mustJSON(domain.CompactionEventPayload{
			Kind: domain.StreamEventKindCompaction, Phase: domain.CompactionCompleted,
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindContext, PayloadJSON: mustJSON(domain.ContextEventPayload{
			Kind: domain.StreamEventKindContext, ContextUsed: 500, ContextLimit: 10000,
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindContext, PayloadJSON: mustJSON(domain.ContextEventPayload{
			Kind: domain.StreamEventKindContext, ContextUsed: 750, ContextLimit: 10000,
		})},
		// Adjacent assistant deltas without messageId.
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: mustJSON(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "Done ",
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: mustJSON(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "now.",
		})},
	}

	if _, err := s.AppendEvents(ctx, id, events); err != nil {
		t.Fatal(err)
	}

	var replayed []domain.StreamEvent
	if err := s.ReadSessionHistory(ctx, id, "", 0, func(page domain.SessionHistoryPage) error {
		replayed = append(replayed, page.Events...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Verify strictly ascending seq across compacted output.
	for i := 1; i < len(replayed); i++ {
		if replayed[i].Seq <= replayed[i-1].Seq {
			t.Fatalf("non-monotonic seq at %d: %d <= %d", i, replayed[i].Seq, replayed[i-1].Seq)
		}
	}

	// Filter to our t1 events (skipping session creation event).
	var t1 []domain.StreamEvent
	for _, ev := range replayed {
		if ev.TurnID == "t1" {
			t1 = append(t1, ev)
		}
	}
	// Expected 8 compacted events:
	// 0: message m1 ("Hello world", delta=false, phase=commentary)
	// 1: thinking ("step 1 step 2", finished=true)
	// 2: tool_call tc-a (completed, rawArguments preserved, output="a1\na2\na3\n")
	// 3: tool_call tc-b (completed, summary="README.md", output="ok")
	// 4: context (2000)
	// 5: compaction
	// 6: context (750)
	// 7: message ("Done now.", delta=true)
	if len(t1) != 8 {
		t.Fatalf("compacted t1 count = %d, want 8", len(t1))
	}

	var m1 domain.MessageEventPayload
	if err := json.Unmarshal(t1[0].PayloadJSON, &m1); err != nil {
		t.Fatal(err)
	}
	if m1.Text != "Hello world" || m1.Delta || m1.Phase != domain.MessagePhaseCommentary {
		t.Fatalf("m1 = %+v, want Hello world delta=false commentary", m1)
	}

	var th domain.ThinkingEventPayload
	if err := json.Unmarshal(t1[1].PayloadJSON, &th); err != nil {
		t.Fatal(err)
	}
	if th.Text != "step 1 step 2" || !th.Finished {
		t.Fatalf("thinking = %+v, want merged finished thinking", th)
	}

	var tcA, tcB domain.ToolCallEventPayload
	if err := json.Unmarshal(t1[2].PayloadJSON, &tcA); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(t1[3].PayloadJSON, &tcB); err != nil {
		t.Fatal(err)
	}
	if tcA.ToolCallID != "tc-a" || tcA.Status != domain.ToolCallStatusCompleted || tcA.RawArguments != `{"cmd":"echo a"}` || tcA.Output != "a1\na2\na3\n" {
		t.Fatalf("tc-a = %+v, want completed tc-a before tc-b with preserved rawArguments and final output", tcA)
	}
	if tcB.ToolCallID != "tc-b" || tcB.Status != domain.ToolCallStatusCompleted || tcB.Summary != "README.md" || tcB.Output != "ok" {
		t.Fatalf("tc-b = %+v, want completed tc-b with preserved summary and final output", tcB)
	}

	var ctx1, ctx2 domain.ContextEventPayload
	if err := json.Unmarshal(t1[4].PayloadJSON, &ctx1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(t1[6].PayloadJSON, &ctx2); err != nil {
		t.Fatal(err)
	}
	if ctx1.ContextUsed != 2000 || ctx2.ContextUsed != 750 {
		t.Fatalf("context samples = (%d, %d), want (2000, 750)", ctx1.ContextUsed, ctx2.ContextUsed)
	}

	var m2 domain.MessageEventPayload
	if err := json.Unmarshal(t1[7].PayloadJSON, &m2); err != nil {
		t.Fatal(err)
	}
	if m2.Text != "Done now." || !m2.Delta {
		t.Fatalf("m2 = %+v, want merged delta 'Done now.'", m2)
	}
}
