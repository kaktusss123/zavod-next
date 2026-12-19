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

func TestReadSessionHistoryCompactionPreservesCrossPageFinalizerChildOutcomesAndRedaction(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	session, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "pi"})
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

	// 1. Incremental resume (afterSeq > 0) across a split streaming assistant message
	// finalized with an empty non-delta event must NOT turn the suffix into a
	// non-delta replacement that overwrites the prefix from before the resume cursor.
	prefixEvents, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{
		{StreamID: root, TurnID: "t-split", Kind: domain.StreamEventKindMessage, PayloadJSON: mustJSON(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m-split", Delta: true, Text: "Prefix ",
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	resumeSeq := prefixEvents[0].Seq
	meta, err := s.NodeMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// 2. Suffix deltas + empty finalizer and ChildOutcomes interleaving (without a
	// newly registered secret that would force a baseline reset to afterSeq=0).
	if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{
		{StreamID: root, TurnID: "t-split", Kind: domain.StreamEventKindMessage, PayloadJSON: mustJSON(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m-split", Delta: true, Text: "suffix ",
		})},
		{StreamID: root, TurnID: "t-split", Kind: domain.StreamEventKindMessage, PayloadJSON: mustJSON(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m-split", Delta: true, Text: "text.",
		})},
		{StreamID: root, TurnID: "t-split", Kind: domain.StreamEventKindMessage, PayloadJSON: mustJSON(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m-split", Delta: false, Text: "",
		})},
		// Tool call enters toolByKey, then receives ChildOutcomes, then receives a later failed update.
		// The failed update MUST stay after ChildOutcomes so replay preserves status=failed.
		{StreamID: root, TurnID: "t-split", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-child", Name: "wait", Status: domain.ToolCallStatusRunning,
		})},
		{StreamID: root, TurnID: "t-split", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-child", Name: "wait", Status: domain.ToolCallStatusCompleted,
			ChildOutcomes: []domain.ChildOutcome{{ChildStreamID: "c1", Status: domain.StreamStatusCompleted}},
		})},
		{StreamID: root, TurnID: "t-split", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-child", Name: "wait", Status: domain.ToolCallStatusFailed, Error: "late failure",
		})},
	}); err != nil {
		t.Fatal(err)
	}

	var resumed []domain.StreamEvent
	var gotBaseSeq int64 = -1
	if err := s.ReadSessionHistory(ctx, id, meta.NodeEpoch, resumeSeq, func(page domain.SessionHistoryPage) error {
		if page.Session != nil {
			gotBaseSeq = page.BaseSeq
		}
		resumed = append(resumed, page.Events...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if gotBaseSeq != resumeSeq {
		t.Fatalf("header BaseSeq = %d, want incremental resume %d", gotBaseSeq, resumeSeq)
	}

	var msgs []domain.MessageEventPayload
	var childTools []domain.ToolCallEventPayload
	for _, ev := range resumed {
		switch ev.Kind {
		case domain.StreamEventKindMessage:
			var m domain.MessageEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &m); err != nil {
				t.Fatal(err)
			}
			msgs = append(msgs, m)
		case domain.StreamEventKindToolCall:
			var tc domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
				t.Fatal(err)
			}
			if tc.ToolCallID == "tc-child" {
				childTools = append(childTools, tc)
			}
		}
	}

	// Expect merged delta ("suffix text.", delta=true) followed by empty finalizer ("", delta=false).
	if len(msgs) != 2 || !msgs[0].Delta || msgs[0].Text != "suffix text." || msgs[1].Delta || msgs[1].Text != "" {
		t.Fatalf("resumed messages = %+v, want [delta:'suffix text.', finalizer:'']", msgs)
	}
	// Expect tc-child updates in order: running -> completed(with ChildOutcomes) -> failed.
	if len(childTools) != 3 || childTools[1].Status != domain.ToolCallStatusCompleted || len(childTools[1].ChildOutcomes) != 1 || childTools[2].Status != domain.ToolCallStatusFailed || childTools[2].Error != "late failure" {
		t.Fatalf("tc-child events = %+v, want [running, completed+childOutcomes, failed]", childTools)
	}

	// 3. Secret-marked tool call with multiple updates must stay fully redacted after compaction.
	secSession, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	secID := secSession.Session.ID
	secRoot := rootStreamID(secID)
	if _, err := s.AppendEvents(ctx, secID, []domain.NewStreamEvent{
		{StreamID: secRoot, TurnID: "t-sec", Kind: domain.StreamEventKindToolCall, SecretToolCallID: "tc-sec", PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-sec", Name: "bash", Status: domain.ToolCallStatusRunning,
			Summary: "SECRET-VAL-1", RawArguments: `{"cmd":"SECRET-VAL-1"}`, Output: "SECRET-OUT-1",
		})},
		{StreamID: secRoot, TurnID: "t-sec", Kind: domain.StreamEventKindToolCall, SecretToolCallID: "tc-sec", PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-sec", Name: "bash", Status: domain.ToolCallStatusCompleted,
			Summary: "SECRET-VAL-2", RawArguments: `{"cmd":"SECRET-VAL-2"}`, Output: "SECRET-OUT-2",
		})},
	}); err != nil {
		t.Fatal(err)
	}
	var secTools []domain.ToolCallEventPayload
	if err := s.ReadSessionHistory(ctx, secID, "", 0, func(page domain.SessionHistoryPage) error {
		for _, ev := range page.Events {
			if strings.Contains(string(ev.PayloadJSON), "SECRET-") {
				t.Fatalf("secret leaked in compacted history event seq=%d: %s", ev.Seq, string(ev.PayloadJSON))
			}
			if ev.Kind == domain.StreamEventKindToolCall {
				var tc domain.ToolCallEventPayload
				if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
					t.Fatal(err)
				}
				if tc.ToolCallID == "tc-sec" {
					secTools = append(secTools, tc)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(secTools) != 1 || secTools[0].Name != "tool" || secTools[0].Status != domain.ToolCallStatusCompleted || secTools[0].Output != "" {
		t.Fatalf("tc-sec events = %+v, want 1 redacted completed tool", secTools)
	}
}

func TestHistoryCompactorSurvivesEntriesGrowth(t *testing.T) {
	add := func(c *historyEventCompactor, seq *int64, kind domain.StreamEventKind, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		*seq++
		if !c.tryAdd(domain.StreamEvent{Seq: *seq, SessionID: "s1", StreamID: "root", TurnID: "t1", Kind: kind, PayloadJSON: raw}) {
			t.Fatalf("tryAdd rejected %s at seq %d", kind, *seq)
		}
	}
	decode := func(raw json.RawMessage, dst any) {
		t.Helper()
		if err := json.Unmarshal(raw, dst); err != nil {
			t.Fatal(err)
		}
	}

	// Thinking: deltas survive slice reallocation on an intervening context event.
	tc, seq := newHistoryEventCompactor(), int64(0)
	add(tc, &seq, domain.StreamEventKindThinking, domain.ThinkingEventPayload{Kind: domain.StreamEventKindThinking, Delta: true, Text: "a "})
	add(tc, &seq, domain.StreamEventKindThinking, domain.ThinkingEventPayload{Kind: domain.StreamEventKindThinking, Delta: true, Text: "b "})
	tc.entries = tc.entries[:len(tc.entries):len(tc.entries)]
	add(tc, &seq, domain.StreamEventKindContext, domain.ContextEventPayload{Kind: domain.StreamEventKindContext, ContextUsed: 42, ContextLimit: 1000})
	add(tc, &seq, domain.StreamEventKindThinking, domain.ThinkingEventPayload{Kind: domain.StreamEventKindThinking, Delta: true, Text: "c"})
	add(tc, &seq, domain.StreamEventKindThinking, domain.ThinkingEventPayload{Kind: domain.StreamEventKindThinking, Delta: false, Finished: true})
	thOut, err := tc.build()
	if err != nil || len(thOut) != 2 || thOut[0].Seq != 1 || thOut[1].Seq != 3 {
		t.Fatalf("thinking build = %d events (err=%v), want 2 ordered events", len(thOut), err)
	}
	var th domain.ThinkingEventPayload
	var ctxEv domain.ContextEventPayload
	decode(thOut[0].PayloadJSON, &th)
	decode(thOut[1].PayloadJSON, &ctxEv)
	if th.Text != "a b c" || !th.Finished || ctxEv.ContextUsed != 42 {
		t.Fatalf("thinking=%+v context=%+v, want text='a b c' finished=true context=42", th, ctxEv)
	}

	// Message by ID: deltas survive slice reallocation on an intervening context event.
	mc, seq := newHistoryEventCompactor(), int64(0)
	add(mc, &seq, domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m1", Delta: true, Text: "x "})
	add(mc, &seq, domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m1", Delta: true, Text: "y "})
	mc.entries = mc.entries[:len(mc.entries):len(mc.entries)]
	add(mc, &seq, domain.StreamEventKindContext, domain.ContextEventPayload{Kind: domain.StreamEventKindContext, ContextUsed: 99, ContextLimit: 1000})
	add(mc, &seq, domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m1", Delta: true, Text: "z"})
	msgOut, err := mc.build()
	if err != nil || len(msgOut) != 2 || msgOut[0].Seq != 1 || msgOut[1].Seq != 3 {
		t.Fatalf("message build = %d events (err=%v), want 2 ordered events", len(msgOut), err)
	}
	var msg domain.MessageEventPayload
	decode(msgOut[0].PayloadJSON, &msg)
	decode(msgOut[1].PayloadJSON, &ctxEv)
	if msg.MessageID != "m1" || msg.Text != "x y z" || !msg.Delta || ctxEv.ContextUsed != 99 {
		t.Fatalf("message=%+v context=%+v, want m1 'x y z' delta=true context=99", msg, ctxEv)
	}
}
