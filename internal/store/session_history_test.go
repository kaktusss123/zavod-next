package store

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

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
	err = s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{}, func(page domain.SessionHistoryPage) error {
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
	err = s.ReadSessionHistory(ctx, id, epoch, committed[len(committed)-2].Seq, domain.SessionHistoryOpts{}, func(page domain.SessionHistoryPage) error {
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
	err = s.ReadSessionHistory(ctx, id, epoch, committed[len(committed)-1].Seq, domain.SessionHistoryOpts{}, func(page domain.SessionHistoryPage) error {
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
	err = s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{}, func(page domain.SessionHistoryPage) error {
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
	err = s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{}, func(page domain.SessionHistoryPage) error {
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
	if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{}, func(page domain.SessionHistoryPage) error {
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
	if err := s.ReadSessionHistory(ctx, id, meta.NodeEpoch, resumeSeq, domain.SessionHistoryOpts{}, func(page domain.SessionHistoryPage) error {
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
	if err := s.ReadSessionHistory(ctx, secID, "", 0, domain.SessionHistoryOpts{}, func(page domain.SessionHistoryPage) error {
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
	tc, seq := newHistoryEventCompactor(domain.SessionHistoryOpts{}, false, nil), int64(0)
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
	mc, seq := newHistoryEventCompactor(domain.SessionHistoryOpts{}, false, nil), int64(0)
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

func TestReadSessionHistoryDefersToolBodiesAndDropsEmptyThinking(t *testing.T) {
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

	// Huge >2MiB command (multibyte UTF-8 near the 512B boundary) emitted as running+completed.
	bigCmd := strings.Repeat("echo привет-мир && ", 40000) // ~1 MiB
	bigArgs := `{"command":"` + strings.Repeat("x", historyPageTarget) + `"}`
	piBigArgs := `{"command":"` + strings.Repeat("grep -rn pattern ", 100) + `"}`

	events := []domain.NewStreamEvent{
		// Standalone empty completed thinking rows (noise) must be dropped.
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindThinking, PayloadJSON: mustJSON(domain.ThinkingEventPayload{
			Kind: domain.StreamEventKindThinking, Delta: false, Text: "", Finished: true,
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindThinking, PayloadJSON: mustJSON(domain.ThinkingEventPayload{
			Kind: domain.StreamEventKindThinking, Delta: false, Text: "", Finished: true,
		})},
		// Non-empty thinking stays.
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindThinking, PayloadJSON: mustJSON(domain.ThinkingEventPayload{
			Kind: domain.StreamEventKindThinking, Delta: false, Text: "real thought", Finished: true,
		})},
		// Huge bash running + completed (>2MiB each): with DeferToolBodies, both shrink and
		// compact into a single row on one page.
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-big", Name: "bash", Category: domain.ToolCallCategoryBash,
			Status: domain.ToolCallStatusRunning, Summary: bigCmd, RawArguments: bigArgs,
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-big", Name: "bash", Category: domain.ToolCallCategoryBash,
			Status: domain.ToolCallStatusCompleted, Summary: bigCmd, RawArguments: bigArgs, Output: "full stdout output",
		})},
		// Pi-style bash with empty Summary and large RawArguments: extracts readable Summary prefix.
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-pi-bash", Name: "bash", Category: domain.ToolCallCategoryBash,
			Status: domain.ToolCallStatusCompleted, RawArguments: piBigArgs, Output: "match1\n",
		})},
		// Small non-bash tool (plan/read) with no output keeps RawArguments inline and DetailsDeferred=false.
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-small", Name: "update_steps", Category: domain.ToolCallCategoryPlan,
			Status: domain.ToolCallStatusCompleted, Summary: "Plan", RawArguments: `{"steps":[{"title":"Do X","status":"done"}]}`,
		})},
	}
	if _, err := s.AppendEvents(ctx, id, events); err != nil {
		t.Fatal(err)
	}

	var (
		deferredPages  int
		deferredEvents []domain.StreamEvent
	)
	if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		if len(page.Events) > 0 {
			deferredPages++
		}
		deferredEvents = append(deferredEvents, page.Events...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if deferredPages != 1 {
		t.Fatalf("deferred event pages = %d, want 1", deferredPages)
	}

	var (
		thinkTexts []string
		tools      = map[string]domain.ToolCallEventPayload{}
		toolCounts = map[string]int{}
	)
	for _, ev := range deferredEvents {
		switch ev.Kind {
		case domain.StreamEventKindThinking:
			var th domain.ThinkingEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &th); err != nil {
				t.Fatal(err)
			}
			thinkTexts = append(thinkTexts, th.Text)
		case domain.StreamEventKindToolCall:
			var tc domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
				t.Fatal(err)
			}
			tools[tc.ToolCallID] = tc
			toolCounts[tc.ToolCallID]++
		}
	}

	if len(thinkTexts) != 1 || thinkTexts[0] != "real thought" {
		t.Fatalf("thinking texts = %v, want [real thought]", thinkTexts)
	}
	if toolCounts["tc-big"] != 1 {
		t.Fatalf("tc-big compacted count = %d, want 1", toolCounts["tc-big"])
	}
	tcBig := tools["tc-big"]
	if !tcBig.DetailsDeferred || tcBig.Status != domain.ToolCallStatusCompleted || tcBig.Output != "" || tcBig.RawArguments != "" {
		t.Fatalf("tc-big deferred payload = %+v", tcBig)
	}
	if len(tcBig.Summary) > deferredToolSummaryMaxBytes || !utf8.ValidString(tcBig.Summary) {
		t.Fatalf("tc-big summary len=%d validUTF8=%v, want <= %d valid UTF-8", len(tcBig.Summary), utf8.ValidString(tcBig.Summary), deferredToolSummaryMaxBytes)
	}

	tcPi := tools["tc-pi-bash"]
	if !tcPi.DetailsDeferred || tcPi.RawArguments != "" || tcPi.Output != "" || !strings.HasPrefix(tcPi.Summary, "grep -rn pattern") {
		t.Fatalf("tc-pi-bash deferred payload = %+v", tcPi)
	}

	tcSmall := tools["tc-small"]
	if tcSmall.DetailsDeferred || tcSmall.RawArguments == "" {
		t.Fatalf("tc-small should keep small non-bash rawArguments inline: %+v", tcSmall)
	}

	// Without DeferToolBodies, full bodies remain intact and DetailsDeferred is false.
	var fullTools = map[string]domain.ToolCallEventPayload{}
	if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: false}, func(page domain.SessionHistoryPage) error {
		for _, ev := range page.Events {
			if ev.Kind == domain.StreamEventKindToolCall {
				var tc domain.ToolCallEventPayload
				if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
					t.Fatal(err)
				}
				fullTools[tc.ToolCallID] = tc
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if fullTools["tc-big"].DetailsDeferred || fullTools["tc-big"].Output != "full stdout output" || fullTools["tc-big"].RawArguments != bigArgs {
		t.Fatalf("non-deferred tc-big lost body: deferred=%v out=%q argsLen=%d", fullTools["tc-big"].DetailsDeferred, fullTools["tc-big"].Output, len(fullTools["tc-big"].RawArguments))
	}
}

func TestGetToolCallDetailsMergesRedactsAndValidates(t *testing.T) {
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

	if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-merge", Name: "bash", Category: domain.ToolCallCategoryBash,
			Status: domain.ToolCallStatusRunning, Summary: "echo hello", RawArguments: `{"command":"echo hello"}`,
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-merge", Name: "bash", Category: domain.ToolCallCategoryBash,
			Status: domain.ToolCallStatusCompleted, Output: "hello\n", OutputTruncated: true,
		})},
		{StreamID: root, TurnID: "", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-noturn", Name: "bash",
			Status: domain.ToolCallStatusCompleted, Summary: "legacy", Output: "legacy-out",
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, SecretToolCallID: "tc-secret", PayloadJSON: mustJSON(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-secret", Name: "bash",
			Status: domain.ToolCallStatusCompleted, Summary: "SECRET-CMD", RawArguments: `{"cmd":"SECRET-ARG"}`, Output: "SECRET-OUT",
		})},
	}); err != nil {
		t.Fatal(err)
	}

	got, err := s.GetToolCallDetails(ctx, id, root, "t1", "tc-merge")
	if err != nil {
		t.Fatalf("GetToolCallDetails(tc-merge): %v", err)
	}
	if got.Summary != "echo hello" || got.RawArguments != `{"command":"echo hello"}` || got.Output != "hello\n" || !got.OutputTruncated {
		t.Fatalf("GetToolCallDetails(tc-merge) = %+v", got)
	}

	gotNoTurn, err := s.GetToolCallDetails(ctx, id, root, "", "tc-noturn")
	if err != nil || gotNoTurn.Output != "legacy-out" {
		t.Fatalf("GetToolCallDetails(tc-noturn) = (%+v, %v)", gotNoTurn, err)
	}

	gotSec, err := s.GetToolCallDetails(ctx, id, root, "t1", "tc-secret")
	if err != nil {
		t.Fatalf("GetToolCallDetails(tc-secret): %v", err)
	}
	rawSec, _ := json.Marshal(gotSec)
	if strings.Contains(string(rawSec), "SECRET-") {
		t.Fatalf("GetToolCallDetails leaked secret: %s", string(rawSec))
	}

	if _, err := s.GetToolCallDetails(ctx, id, "", "t1", "tc-merge"); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("empty streamId err = %v, want ErrBadRequest", err)
	}
	if _, err := s.GetToolCallDetails(ctx, id, root, "t1", ""); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("empty toolCallId err = %v, want ErrBadRequest", err)
	}
	if _, err := s.GetToolCallDetails(ctx, "missing-session", root, "t1", "tc-merge"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing session err = %v, want ErrNotFound", err)
	}
	if _, err := s.GetToolCallDetails(ctx, id, root, "t1", "missing-tc"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing toolCallId err = %v, want ErrNotFound", err)
	}
}

func TestReadSessionHistoryPreservesEmptyThinkingCloserAcrossPagesAndResume(t *testing.T) {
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

	// Fill page 1 with a large message, then leave an unfinished thinking delta at the end of page 1,
	// followed by an empty completed closer that must spill onto page 2 and NOT be dropped.
	bigMsg := strings.Repeat("m", historyPageTarget-2048)
	firstBatch, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: mustJSON(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m-big", Delta: false, Text: bigMsg,
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindThinking, PayloadJSON: mustJSON(domain.ThinkingEventPayload{
			Kind: domain.StreamEventKindThinking, Delta: true, Text: "open thought", Finished: false,
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	resumeSeq := firstBatch[len(firstBatch)-1].Seq

	if _, err := s.UpsertStream(ctx, domain.Stream{
		ID: "other-stream", SessionID: id, ParentStreamID: root, Role: domain.StreamRoleSubagent,
		Title: "other", Harness: "codex", Status: domain.StreamStatusRunning,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{
		// Large padding message on another stream so the closer on root lands on the next page.
		{StreamID: "other-stream", TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: mustJSON(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m-pad", Delta: false, Text: strings.Repeat("p", 8192),
		})},
		{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindThinking, PayloadJSON: mustJSON(domain.ThinkingEventPayload{
			Kind: domain.StreamEventKindThinking, Delta: false, Text: "", Finished: true,
		})},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Full baseline replay across pages must preserve the empty closer on root.
	var fullClosers int
	if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		for _, ev := range page.Events {
			if ev.StreamID == root && ev.Kind == domain.StreamEventKindThinking {
				var th domain.ThinkingEventPayload
				if err := json.Unmarshal(ev.PayloadJSON, &th); err != nil {
					t.Fatal(err)
				}
				if th.Finished && !th.Delta && th.Text == "" {
					fullClosers++
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if fullClosers != 1 {
		t.Fatalf("cross-page full baseline empty thinking closers = %d, want 1", fullClosers)
	}

	// 2. Incremental resume (BaseSeq > 0) must also preserve the empty closer on root.
	meta, err := s.NodeMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var resumeClosers int
	if err := s.ReadSessionHistory(ctx, id, meta.NodeEpoch, resumeSeq, domain.SessionHistoryOpts{DeferToolBodies: true}, func(page domain.SessionHistoryPage) error {
		for _, ev := range page.Events {
			if ev.StreamID == root && ev.Kind == domain.StreamEventKindThinking {
				var th domain.ThinkingEventPayload
				if err := json.Unmarshal(ev.PayloadJSON, &th); err != nil {
					t.Fatal(err)
				}
				if th.Finished && !th.Delta && th.Text == "" {
					resumeClosers++
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if resumeClosers != 1 {
		t.Fatalf("incremental resume empty thinking closers = %d, want 1", resumeClosers)
	}
}

func TestReadSessionHistoryDeferToolBodiesAchievesSizeReduction(t *testing.T) {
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

	// Build a realistic heavy session shape: 120 distinct bash tool calls with large
	// command/arguments/output plus 120 standalone empty reasoning markers.
	events := make([]domain.NewStreamEvent, 0, 360)
	for i := 0; i < 120; i++ {
		tcID := fmt.Sprintf("tc-%03d", i)
		cmd := fmt.Sprintf("bash -lc 'step=%d %s'", i, strings.Repeat("payload-segment-alpha-beta-gamma ", 250))
		args := fmt.Sprintf(`{"command":%q,"cwd":"/repo","actions":[{"type":"run","command":%q}]}`, cmd, cmd)
		out := fmt.Sprintf("output-%d:\n%s", i, strings.Repeat("result-line-0123456789-abcdef\n", 400))
		events = append(events,
			domain.NewStreamEvent{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindThinking, PayloadJSON: mustJSON(domain.ThinkingEventPayload{
				Kind: domain.StreamEventKindThinking, Delta: false, Text: "", Finished: true,
			})},
			domain.NewStreamEvent{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: tcID, Name: "bash", Category: domain.ToolCallCategoryBash,
				Status: domain.ToolCallStatusRunning, Summary: cmd, RawArguments: args,
			})},
			domain.NewStreamEvent{StreamID: root, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustJSON(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: tcID, Name: "bash", Category: domain.ToolCallCategoryBash,
				Status: domain.ToolCallStatusCompleted, Summary: cmd, RawArguments: args, Output: out,
			})},
		)
	}
	if _, err := s.AppendEvents(ctx, id, events); err != nil {
		t.Fatal(err)
	}

	measure := func(deferBodies bool) (rawBytes, flateBytes, pages int) {
		var buf bytes.Buffer
		w, err := flate.NewWriter(&buf, flate.DefaultCompression)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: deferBodies}, func(page domain.SessionHistoryPage) error {
			if len(page.Events) == 0 {
				return nil
			}
			pages++
			b, mErr := json.Marshal(page.Events)
			if mErr != nil {
				return mErr
			}
			rawBytes += len(b)
			_, wErr := w.Write(b)
			return wErr
		}); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return rawBytes, buf.Len(), pages
	}

	fullJSON, fullFlate, fullPages := measure(false)
	defJSON, defFlate, defPages := measure(true)
	if fullJSON < defJSON*10 {
		t.Fatalf("expected >10x JSON reduction: full=%dB (%d pages) vs deferred=%dB (%d pages)", fullJSON, fullPages, defJSON, defPages)
	}
	if fullFlate < defFlate*20 {
		t.Fatalf("expected >20x deflated reduction: full=%dB vs deferred=%dB", fullFlate, defFlate)
	}
}
