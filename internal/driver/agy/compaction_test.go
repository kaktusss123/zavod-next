package agy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type agyCompactionSink struct {
	mu      sync.Mutex
	events  []domain.NewStreamEvent
	streams []domain.Stream
}

func (s *agyCompactionSink) OnEvent(ctx context.Context, ev domain.NewStreamEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
	return nil
}

func (s *agyCompactionSink) snapshot() []domain.NewStreamEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.NewStreamEvent, len(s.events))
	copy(out, s.events)
	return out
}

func (s *agyCompactionSink) streamIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.streams))
	for _, st := range s.streams {
		out = append(out, st.ID)
	}
	return out
}

func (s *agyCompactionSink) OnStreamUpsert(ctx context.Context, st domain.Stream) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	s.streams = append(s.streams, st)
	s.mu.Unlock()
	return nil
}
func (s *agyCompactionSink) OnDialogOpen(context.Context, domain.Dialog) error { return nil }
func (s *agyCompactionSink) OnDialogCancel(context.Context, string) error      { return nil }
func (s *agyCompactionSink) OnProcessExit(context.Context, int64, error)       {}

func TestAgyManageSubagentsKillSettlesChildStream(t *testing.T) {
	journalDir := t.TempDir()
	childID := "9debbc92-acca-449f-9f13-80e69d4828e3"
	logDir := filepath.Join(journalDir, "brain", childID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir logDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(""), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	sink := &agyCompactionSink{}
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-agy-kill", Harness: HarnessName}, sink, journalDir)
	defer sess.journalCancel()
	sess.nativeID = "native-parent"
	sess.turn = &activeTurn{
		id:    "turn-parent-1",
		tools: make(map[string]toolSnapshot),
	}

	streamID, startChild := sess.prepareChild(childID, "tc-invoke-1", "Stage 6 R3 Visual Approver")
	if streamID == "" || startChild == nil {
		t.Fatalf("prepareChild failed: streamID=%q", streamID)
	}
	startChild(true)

	// Wait until child turn started event is observed.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		foundStarted := false
		for _, ev := range sink.snapshot() {
			if ev.StreamID == streamID && ev.Kind == domain.StreamEventKindTurn {
				foundStarted = true
				break
			}
		}
		if foundStarted {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Parent invokes manage_subagents(kill) for the child -> must settle child stream as interrupted.
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-parent",
		"update": {
			"sessionUpdate": "tool_call_update",
			"toolCallId": "tc-kill-1",
			"name": "manage_subagents",
			"status": "completed",
			"rawInput": {"Action": "kill", "ConversationIds": ["9debbc92-acca-449f-9f13-80e69d4828e3"]}
		}
	}`))

	sess.journalWG.Wait()

	foundInterrupted := false
	for _, ev := range sink.snapshot() {
		if ev.StreamID != streamID || ev.Kind != domain.StreamEventKindTurn {
			continue
		}
		var p domain.TurnEventPayload
		if json.Unmarshal(ev.PayloadJSON, &p) == nil && p.Status == domain.TurnStatusInterrupted && p.ErrorCode == "subagent_killed" {
			foundInterrupted = true
			break
		}
	}
	if !foundInterrupted {
		t.Fatalf("expected child stream %q to settle as interrupted(subagent_killed), got events: %+v", streamID, sink.snapshot())
	}
}

func TestAgyKillEdgeCasesEarlyKillDelayedKillAllAndTrailingDrain(t *testing.T) {
	t.Run("early kill before OnStreamUpsert still persists and settles stream", func(t *testing.T) {
		journalDir := t.TempDir()
		childID := "11111111-2222-3333-4444-555555555555"
		sink := &agyCompactionSink{}
		sess := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-early-kill", Harness: HarnessName}, sink, journalDir)
		defer sess.journalCancel()
		sess.nativeID = "native-parent"

		// Kill arrives before prepareChild starts the watcher.
		sess.killObservedChildren([]string{childID})
		streamID, startChild := sess.prepareChild(childID, "tc-early-1", "Early Killed")
		if streamID == "" || startChild == nil {
			t.Fatalf("prepareChild failed: streamID=%q", streamID)
		}
		startChild(true)
		sess.journalWG.Wait()

		foundStream := false
		for _, sid := range sink.streamIDs() {
			if sid == streamID {
				foundStream = true
				break
			}
		}
		if !foundStream {
			t.Fatalf("expected OnStreamUpsert for early-killed stream %q, got %v", streamID, sink.streamIDs())
		}
		foundInterrupted := false
		for _, ev := range sink.snapshot() {
			if ev.StreamID != streamID || ev.Kind != domain.StreamEventKindTurn {
				continue
			}
			var p domain.TurnEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil && p.Status == domain.TurnStatusInterrupted && p.ErrorCode == "subagent_killed" {
				foundInterrupted = true
				break
			}
		}
		if !foundInterrupted {
			t.Fatalf("expected early-killed stream %q to settle as subagent_killed, got %+v", streamID, sink.snapshot())
		}
	})

	t.Run("kill_all settles delayed pre-kill child without killing post-kill child", func(t *testing.T) {
		journalDir := t.TempDir()
		beforeID := "22222222-2222-3333-4444-555555555555"
		afterID := "33333333-2222-3333-4444-555555555555"
		for _, cid := range []string{beforeID, afterID} {
			dir := filepath.Join(journalDir, "brain", cid, ".system_generated", "logs")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(""), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		sink := &agyCompactionSink{}
		sess := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-kill-all-gen", Harness: HarnessName}, sink, journalDir)
		defer sess.journalCancel()
		sess.nativeID = "native-parent"
		sess.turn = &activeTurn{
			id:    "turn-1",
			tools: make(map[string]toolSnapshot),
		}

		// Record tool call tc-before BEFORE kill_all (without inline conversationId yet).
		sess.handleNotification("session/update", json.RawMessage(`{
			"sessionId": "native-parent",
			"update": {
				"sessionUpdate": "tool_call",
				"toolCallId": "tc-before",
				"name": "invoke_subagent",
				"status": "in_progress",
				"rawInput": {"Role": "Delayed Pre-Kill", "Prompt": "check"}
			}
		}`))

		// Parent runs manage_subagents(kill_all) before tc-before's child ID is discovered.
		sess.handleNotification("session/update", json.RawMessage(`{
			"sessionId": "native-parent",
			"update": {
				"sessionUpdate": "tool_call_update",
				"toolCallId": "tc-kill-all",
				"name": "manage_subagents",
				"status": "completed",
				"rawInput": {"Action": "kill_all"}
			}
		}`))

		// Record tool call tc-after AFTER kill_all.
		sess.handleNotification("session/update", json.RawMessage(`{
			"sessionId": "native-parent",
			"update": {
				"sessionUpdate": "tool_call",
				"toolCallId": "tc-after",
				"name": "invoke_subagent",
				"status": "in_progress",
				"rawInput": {"Role": "Post-Kill Child", "Prompt": "next"}
			}
		}`))

		// Now delayed parent discovery links both children.
		sess.linkAndStartDiscoveredChildWithGen(sess.turn, "tc-before", discoveredChild{id: beforeID, role: "Delayed Pre-Kill", callID: "tc-before"}, 0)
		sess.linkAndStartDiscoveredChildWithGen(sess.turn, "tc-after", discoveredChild{id: afterID, role: "Post-Kill Child", callID: "tc-after"}, 0)

		// Wait briefly for tc-before to settle as subagent_killed, while tc-after stays live.
		beforeStream := "agy-" + beforeID
		afterStream := "agy-" + afterID
		deadline := time.Now().Add(2 * time.Second)
		settledBefore := false
		for time.Now().Before(deadline) {
			for _, ev := range sink.snapshot() {
				if ev.StreamID == beforeStream && ev.Kind == domain.StreamEventKindTurn {
					var p domain.TurnEventPayload
					if json.Unmarshal(ev.PayloadJSON, &p) == nil && p.Status == domain.TurnStatusInterrupted && p.ErrorCode == "subagent_killed" {
						settledBefore = true
						break
					}
				}
			}
			if settledBefore {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !settledBefore {
			t.Fatalf("expected delayed pre-kill child %q to settle as subagent_killed", beforeStream)
		}
		// Post-kill child must NOT have been marked subagent_killed.
		for _, ev := range sink.snapshot() {
			if ev.StreamID == afterStream && ev.Kind == domain.StreamEventKindTurn {
				var p domain.TurnEventPayload
				if json.Unmarshal(ev.PayloadJSON, &p) == nil && p.ErrorCode == "subagent_killed" {
					t.Fatalf("post-kill child %q must not be killed by earlier kill_all", afterStream)
				}
			}
		}
		sess.journalCancel()
		sess.journalWG.Wait()
	})

	t.Run("kill drains already-written final response instead of overwriting completed turn", func(t *testing.T) {
		journalDir := t.TempDir()
		childID := "44444444-2222-3333-4444-555555555555"
		logDir := filepath.Join(journalDir, "brain", childID, ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatal(err)
		}
		journalPath := filepath.Join(logDir, "transcript.jsonl")
		if err := os.WriteFile(journalPath, []byte(`{"type":"PLANNER_RESPONSE","response":"All done"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		sink := &agyCompactionSink{}
		sess := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-drain-kill", Harness: HarnessName}, sink, journalDir)
		defer sess.journalCancel()
		sess.nativeID = "native-parent"

		// Mark killed immediately before start so followChildJournal must still drain the complete record.
		sess.killObservedChildren([]string{childID})
		streamID, startChild := sess.prepareChild(childID, "tc-drain-1", "Finished Before Kill")
		if streamID == "" || startChild == nil {
			t.Fatalf("prepareChild failed")
		}
		startChild(true)
		sess.journalWG.Wait()

		completed := false
		killed := false
		for _, ev := range sink.snapshot() {
			if ev.StreamID != streamID || ev.Kind != domain.StreamEventKindTurn {
				continue
			}
			var p domain.TurnEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil {
				if p.Status == domain.TurnStatusCompleted {
					completed = true
				}
				if p.ErrorCode == "subagent_killed" {
					killed = true
				}
			}
		}
		if !completed || killed {
			t.Fatalf("expected drained completed turn without subagent_killed, got completed=%v killed=%v events=%+v", completed, killed, sink.snapshot())
		}
	})

	t.Run("inline conversationId arriving after kill_all inherits pre-kill spawnGen and unlinked post-kill discovery is not killed", func(t *testing.T) {
		journalDir := t.TempDir()
		inlineBeforeID := "55555555-2222-3333-4444-555555555555"
		unlinkedAfterID := "66666666-2222-3333-4444-555555555555"
		for _, cid := range []string{inlineBeforeID, unlinkedAfterID} {
			dir := filepath.Join(journalDir, "brain", cid, ".system_generated", "logs")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(""), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		sink := &agyCompactionSink{}
		sess := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-kill-all-inline", Harness: HarnessName}, sink, journalDir)
		defer sess.journalCancel()
		sess.nativeID = "native-parent"
		sess.turn = &activeTurn{
			id:    "turn-1",
			tools: make(map[string]toolSnapshot),
		}

		// Tool call starts BEFORE kill_all without conversationId.
		sess.handleNotification("session/update", json.RawMessage(`{
			"sessionId": "native-parent",
			"update": {
				"sessionUpdate": "tool_call",
				"toolCallId": "tc-inline-before",
				"name": "invoke_subagent",
				"status": "in_progress",
				"rawInput": {"Role": "Inline Pre-Kill", "Prompt": "work"}
			}
		}`))

		// kill_all runs while tc-inline-before is in flight.
		sess.handleNotification("session/update", json.RawMessage(`{
			"sessionId": "native-parent",
			"update": {
				"sessionUpdate": "tool_call_update",
				"toolCallId": "tc-kill-all-2",
				"name": "manage_subagents",
				"status": "completed",
				"rawInput": {"Action": "kill_all"}
			}
		}`))

		// Late tool_call_update delivers inline conversationId for tc-inline-before -> must settle as subagent_killed.
		sess.handleNotification("session/update", json.RawMessage(`{
			"sessionId": "native-parent",
			"update": {
				"sessionUpdate": "tool_call_update",
				"toolCallId": "tc-inline-before",
				"name": "invoke_subagent",
				"status": "completed",
				"rawOutput": {"conversationId": "55555555-2222-3333-4444-555555555555"}
			}
		}`))

		// Stale discovery loop (spawnGen=0) for tc-other-prekill must NOT claim another call's child,
		// even when an unlinked pre-kill tool call in turn.tools shares the same role.
		sess.handleNotification("session/update", json.RawMessage(`{
			"sessionId": "native-parent",
			"update": {
				"sessionUpdate": "tool_call",
				"toolCallId": "tc-other-prekill",
				"name": "invoke_subagent",
				"status": "in_progress",
				"rawInput": {"Role": "Unlinked Post-Kill", "Prompt": "old"}
			}
		}`))
		sess.turn.tools["tc-other-prekill"] = func(t toolSnapshot) toolSnapshot {
			t.spawnGen = 0
			return t
		}(sess.turn.tools["tc-other-prekill"])
		if claimed := sess.linkAndStartDiscoveredChildWithGen(sess.turn, "tc-other-prekill", discoveredChild{id: unlinkedAfterID, role: "Unlinked Post-Kill", callID: "tc-brand-new"}, 0); claimed {
			t.Fatalf("stale discovery loop must not claim another tool call's child %q", unlinkedAfterID)
		}
		// When tc-brand-new's own discovery runs at the post-kill generation (1), it starts cleanly and stays live.
		if claimed := sess.linkAndStartDiscoveredChildWithGen(sess.turn, "tc-brand-new", discoveredChild{id: unlinkedAfterID, role: "Unlinked Post-Kill", callID: "tc-brand-new"}, 1); !claimed {
			t.Fatalf("expected tc-brand-new discovery to claim %q", unlinkedAfterID)
		}
		if sess.isChildKilled(unlinkedAfterID) {
			t.Fatalf("post-kill child %q must not be marked killed", unlinkedAfterID)
		}

		// Two pre-kill children discovered AFTER parent turn ends must BOTH settle as subagent_killed.
		preA := "77777777-2222-3333-4444-555555555555"
		preB := "88888888-2222-3333-4444-555555555555"
		for _, cid := range []string{preA, preB} {
			dir := filepath.Join(journalDir, "brain", cid, ".system_generated", "logs")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(""), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		sess.turn = nil
		if claimed := sess.linkAndStartDiscoveredChildWithGen(nil, "tc-pre-a", discoveredChild{id: preB, role: "Pre B", callID: "tc-pre-b"}, 0); claimed {
			t.Fatalf("tc-pre-a discovery must not claim tc-pre-b after turn end")
		}
		if claimed := sess.linkAndStartDiscoveredChildWithGen(nil, "tc-pre-a", discoveredChild{id: preA, role: "Pre A", callID: "tc-pre-a"}, 0); !claimed {
			t.Fatalf("expected tc-pre-a discovery to claim %q", preA)
		}
		if claimed := sess.linkAndStartDiscoveredChildWithGen(nil, "tc-pre-b", discoveredChild{id: preB, role: "Pre B", callID: "tc-pre-b"}, 0); !claimed {
			t.Fatalf("expected tc-pre-b discovery to claim %q", preB)
		}
		if !sess.isChildKilled(preA) || !sess.isChildKilled(preB) {
			t.Fatalf("expected both pre-kill children to be marked killed after turn end, got preA=%v preB=%v", sess.isChildKilled(preA), sess.isChildKilled(preB))
		}

		inlineStream := "agy-" + inlineBeforeID
		unlinkedStream := "agy-" + unlinkedAfterID
		deadline := time.Now().Add(2 * time.Second)
		settledInline := false
		for time.Now().Before(deadline) {
			for _, ev := range sink.snapshot() {
				if ev.StreamID == inlineStream && ev.Kind == domain.StreamEventKindTurn {
					var p domain.TurnEventPayload
					if json.Unmarshal(ev.PayloadJSON, &p) == nil && p.Status == domain.TurnStatusInterrupted && p.ErrorCode == "subagent_killed" {
						settledInline = true
						break
					}
				}
			}
			if settledInline {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !settledInline {
			t.Fatalf("expected inline pre-kill child %q to settle as subagent_killed", inlineStream)
		}
		for _, ev := range sink.snapshot() {
			if ev.StreamID == unlinkedStream && ev.Kind == domain.StreamEventKindTurn {
				var p domain.TurnEventPayload
				if json.Unmarshal(ev.PayloadJSON, &p) == nil && p.ErrorCode == "subagent_killed" {
					t.Fatalf("unlinked post-kill child %q must not be killed by stale discovery loop", unlinkedStream)
				}
			}
		}
		sess.journalCancel()
		sess.journalWG.Wait()
	})
}

func TestAgyCompactionFromParentCheckpoint(t *testing.T) {
	cfg, _ := fakeConfig(t, "normal")
	dir := filepath.Join(cfg.AppDataDir, "brain", "native-1", ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "transcript.jsonl")
	history := `{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","step_index":3}` + "\n"
	if err := os.WriteFile(path, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{NativeSessionID: "native-1"}, sink).(*Session)
	run := func(id, rows, update string) []domain.CompactionEventPayload {
		t.Helper()
		send(t, session, t.Context(), id, "/compact ")
		history += `{"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE"}` + "\n" + rows + "\n"
		if err := os.WriteFile(path, []byte(history), 0o600); err != nil {
			t.Fatal(err)
		}
		session.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":`+update+`}`))
		if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
			t.Fatal(err)
		}
		end, events := terminal(t, sink, id)
		if end.Status != domain.TurnStatusCompleted {
			t.Fatalf("unexpected terminal status: %+v", end)
		}
		var markers []domain.CompactionEventPayload
		for _, ev := range events {
			if ev.Kind != domain.StreamEventKindCompaction {
				continue
			}
			var p domain.CompactionEventPayload
			if ev.StreamID != "root" || ev.TurnID != id || json.Unmarshal(ev.PayloadJSON, &p) != nil {
				t.Fatalf("invalid compaction: %+v", ev)
			}
			markers = append(markers, p)
		}
		return markers
	}

	const usage = `{"sessionUpdate":"usage_update","used":18509,"size":1048576}`
	const checkpoint = `{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","content":"private summary","input_tokens":3196,"output_tokens":1017}`
	want := domain.CompactionEventPayload{Kind: domain.StreamEventKindCompaction, Phase: domain.CompactionCompleted}
	if got := run("compact", checkpoint, usage); len(got) != 1 || got[0] != want {
		t.Fatalf("expected only the completed marker, got %+v", got)
	}
	const skipped = `{"type":"CHECKPOINT","source":"SYSTEM","status":"FAILED"}
{"type":"CHECKPOINT","source":"USER_EXPLICIT","status":"DONE"}`
	if got := run("unconfirmed", skipped, usage); len(got) != 0 {
		t.Fatalf("unexpected checkpoint from history or invalid rows: %+v", got)
	}
	const explicit = `{"sessionUpdate":"context_compacted","tokensAfter":1000}`
	if got := run("both", checkpoint, explicit); len(got) != 1 || got[0].TokensAfter == nil || *got[0].TokensAfter != 1000 {
		t.Fatalf("expected just the detailed ACP event, got %+v", got)
	}

	// The journal is unavailable at turn start, then returns with a previously
	// unseen checkpoint from the prior turn. Its offset cannot be trusted.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	history += checkpoint + "\n"
	if got := run("restored", "", usage); len(got) != 0 {
		t.Fatalf("replayed a checkpoint after losing the baseline: %+v", got)
	}
	if got := run("recovered", checkpoint, usage); len(got) != 1 || got[0] != want {
		t.Fatalf("missing checkpoint after journal recovery: %+v", got)
	}
}

func TestAgyCompactionFromParentCheckpointMidTurn(t *testing.T) {
	cfg, _ := fakeConfig(t, "normal")
	dir := filepath.Join(cfg.AppDataDir, "brain", "native-1", ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "transcript.jsonl")
	history := `{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","step_index":3}` + "\n"
	if err := os.WriteFile(path, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{NativeSessionID: "native-1"}, sink).(*Session)

	drain := func() []domain.NewStreamEvent {
		var out []domain.NewStreamEvent
		for {
			select {
			case ev := <-sink.events:
				out = append(out, ev)
			default:
				return out
			}
		}
	}

	const turnID = "mid-turn-compact"
	send(t, session, t.Context(), turnID, "/compact ")
	_ = drain()

	// Active thinking and pre-compaction context before the checkpoint arrives.
	session.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"Checking state"}}}`))
	session.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"usage_update","used":308262,"size":1048576}}`))
	for _, ev := range drain() {
		if ev.Kind == domain.StreamEventKindCompaction {
			t.Fatalf("unexpected pre-checkpoint compaction event: %+v", ev)
		}
	}

	// First checkpoint completes while the turn stays open and continues working.
	const checkpoint = `{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","content":"private summary","input_tokens":309287,"output_tokens":4538}`
	history += `{"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE"}` + "\n" + checkpoint + "\n"
	if err := os.WriteFile(path, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	session.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"usage_update","used":313825,"size":1048576}}`))
	midEvents := drain()
	var sawFinishedThinking, sawCompaction, sawContextAfterCompaction bool
	for _, ev := range midEvents {
		switch ev.Kind {
		case domain.StreamEventKindThinking:
			var p domain.ThinkingEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatalf("unmarshal thinking: %v", err)
			}
			if p.Finished && !sawCompaction {
				sawFinishedThinking = true
			}
		case domain.StreamEventKindCompaction:
			var p domain.CompactionEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatalf("unmarshal compaction: %v", err)
			}
			want := domain.CompactionEventPayload{Kind: domain.StreamEventKindCompaction, Phase: domain.CompactionCompleted}
			if ev.StreamID != "root" || ev.TurnID != turnID || p != want {
				t.Fatalf("unexpected mid-turn compaction event: %+v (%+v)", ev, p)
			}
			sawCompaction = true
		case domain.StreamEventKindContext:
			if sawCompaction {
				sawContextAfterCompaction = true
			}
		}
	}
	if !sawFinishedThinking {
		t.Fatalf("expected active thinking to close before mid-turn compaction, got %+v", midEvents)
	}
	if !sawCompaction {
		t.Fatalf("expected mid-turn compaction divider before turn settlement, got %+v", midEvents)
	}
	if !sawContextAfterCompaction {
		t.Fatalf("expected context update after compaction divider so UI does not mark fresh context stale, got %+v", midEvents)
	}

	// Follow-up usage update and tool work must not duplicate the first compaction.
	session.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"usage_update","used":10670,"size":1048576}}`))
	session.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"tool_call","toolCallId":"call-1","name":"read_file","kind":"read","status":"completed"}}`))
	for _, ev := range drain() {
		if ev.Kind == domain.StreamEventKindCompaction {
			t.Fatalf("duplicate compaction emitted on follow-up work: %+v", ev)
		}
	}

	// A second compaction in the same open turn emits a second mid-turn divider.
	history += checkpoint + "\n"
	if err := os.WriteFile(path, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	session.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"usage_update","used":24000,"size":1048576}}`))
	secondEvents := drain()
	secondCompactions := 0
	for _, ev := range secondEvents {
		if ev.Kind == domain.StreamEventKindCompaction {
			secondCompactions++
		}
	}
	if secondCompactions != 1 {
		t.Fatalf("expected 1 compaction event for second mid-turn checkpoint, got %d (%+v)", secondCompactions, secondEvents)
	}

	// Settling the turn must not emit a duplicate compaction at terminal time.
	if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
		t.Fatal(err)
	}
	end, tailEvents := terminal(t, sink, turnID)
	if end.Status != domain.TurnStatusCompleted {
		t.Fatalf("unexpected terminal status: %+v", end)
	}
	for _, ev := range tailEvents {
		if ev.Kind == domain.StreamEventKindCompaction {
			t.Fatalf("duplicate compaction emitted at turn settlement: %+v", ev)
		}
	}

	// Terminal fallback without a post-compaction usage_update must emit the
	// compaction divider and clear stale pre-compaction context from turn usage.
	const fallbackTurnID = "terminal-fallback-compact"
	send(t, session, t.Context(), fallbackTurnID, "/compact ")
	_ = drain()
	session.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"usage_update","used":308262,"size":1048576}}`))
	_ = drain()
	history += `{"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE"}` + "\n" + checkpoint + "\n"
	if err := os.WriteFile(path, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
		t.Fatal(err)
	}
	fallbackEnd, fallbackEvents := terminal(t, sink, fallbackTurnID)
	if fallbackEnd.Status != domain.TurnStatusCompleted {
		t.Fatalf("unexpected fallback terminal status: %+v", fallbackEnd)
	}
	fallbackCompactions := 0
	for _, ev := range fallbackEvents {
		if ev.Kind == domain.StreamEventKindCompaction {
			fallbackCompactions++
		}
	}
	if fallbackCompactions != 1 {
		t.Fatalf("expected 1 terminal-fallback compaction event, got %d (%+v)", fallbackCompactions, fallbackEvents)
	}
	if fallbackEnd.Usage != nil && (fallbackEnd.Usage.ContextUsed != nil || fallbackEnd.Usage.ContextLimit != nil) {
		t.Fatalf("expected stale pre-compaction context cleared on terminal fallback, got %+v", fallbackEnd.Usage)
	}

	// Identical pre- and post-compaction usage_update values must still emit a
	// fresh context event after the checkpoint divider, and a stale turn sync
	// must not consume the active turn's checkpoint.
	const sameCountTurnID = "same-count-after-compact"
	send(t, session, t.Context(), sameCountTurnID, "/compact ")
	_ = drain()
	session.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"usage_update","used":250000,"size":1048576}}`))
	_ = drain()
	history += `{"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE"}` + "\n" + checkpoint + "\n"
	if err := os.WriteFile(path, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	staleTurn := &activeTurn{id: "stale-prior-turn"}
	session.eventMu.Lock()
	staleActive := session.syncParentJournalLocked(staleTurn, "native-1")
	session.eventMu.Unlock()
	if staleActive {
		t.Fatalf("expected stale turn journal sync to return false")
	}
	if got := drain(); len(got) != 0 {
		t.Fatalf("stale turn sync emitted unexpected events: %+v", got)
	}
	session.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"usage_update","used":250000,"size":1048576}}`))
	sameEvents := drain()
	sawSameCompaction, sawFreshContext := false, false
	for _, ev := range sameEvents {
		switch ev.Kind {
		case domain.StreamEventKindCompaction:
			sawSameCompaction = true
		case domain.StreamEventKindContext:
			if sawSameCompaction {
				sawFreshContext = true
			}
		}
	}
	if !sawSameCompaction || !sawFreshContext {
		t.Fatalf("expected compaction followed by re-emitted context on identical usage_update, got %+v", sameEvents)
	}
	if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
		t.Fatal(err)
	}
	if sameEnd, _ := terminal(t, sink, sameCountTurnID); sameEnd.Status != domain.TurnStatusCompleted {
		t.Fatalf("unexpected same-count terminal status: %+v", sameEnd)
	}

	// An unwritten primary prompt must not emit an orphaned compaction event
	// even if a late checkpoint lands in the journal after baseline().
	unwrittenOutcome := session.SendInput(t.Context(), domain.TurnInput{TurnID: "unwritten-turn", Text: "/compact "}, domain.DeliveryGuard{
		WithWriteAttempt: func(func()) error {
			history += checkpoint + "\n"
			if err := os.WriteFile(path, []byte(history), 0o600); err != nil {
				t.Fatal(err)
			}
			return domain.ErrLaunchSuperseded
		},
	})
	if unwrittenOutcome.State != domain.DeliveryStateNotSent {
		t.Fatalf("expected unwritten primary prompt to be not_sent, got %+v", unwrittenOutcome)
	}
	for _, ev := range drain() {
		if ev.Kind == domain.StreamEventKindCompaction {
			t.Fatalf("unwritten primary prompt emitted orphaned compaction event: %+v", ev)
		}
	}
}

func TestAgyCompactionSessionUpdate(t *testing.T) {
	sink := &agyCompactionSink{}
	sess := &Session{
		spec:     domain.LaunchSpec{SessionID: "sess-agy", Harness: HarnessName},
		sink:     sink,
		nativeID: "native-1",
		turn: &activeTurn{
			id:    "turn-agy-1",
			tools: make(map[string]toolSnapshot),
		},
	}

	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-1",
		"update": {
			"sessionUpdate": "context_compacted",
			"tokensBefore": 180000,
			"tokensAfter": 42000
		}
	}`))

	if len(sink.events) != 1 || sink.events[0].Kind != domain.StreamEventKindCompaction {
		t.Fatalf("expected 1 compaction event, got %+v", sink.events)
	}
	if sink.events[0].TurnID != "turn-agy-1" {
		t.Fatalf("turnID = %q, want turn-agy-1", sink.events[0].TurnID)
	}
	var p domain.CompactionEventPayload
	if err := json.Unmarshal(sink.events[0].PayloadJSON, &p); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if p.TokensBefore == nil || *p.TokensBefore != 180000 || p.TokensAfter == nil || *p.TokensAfter != 42000 {
		t.Fatalf("unexpected payload: %+v", p)
	}
}

func TestAgyLiveContextAndCompactionSync(t *testing.T) {
	sink := &agyCompactionSink{}
	turn := &activeTurn{
		id:    "turn-agy-live",
		tools: make(map[string]toolSnapshot),
	}
	sess := &Session{
		spec:     domain.LaunchSpec{SessionID: "sess-agy", Harness: HarnessName},
		sink:     sink,
		nativeID: "native-1",
		turn:     turn,
	}

	// 1. Live usage_update emits deduplicated context events mid-turn.
	sess.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"usage_update","used":240000,"size":1048576}}`))
	sess.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"usage_update","used":240000,"size":1048576}}`))
	sess.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"usage_update","used":250000,"size":1048576}}`))

	var ctxEvents []domain.ContextEventPayload
	for _, ev := range sink.snapshot() {
		if ev.Kind == domain.StreamEventKindContext {
			var p domain.ContextEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatalf("unmarshal context: %v", err)
			}
			ctxEvents = append(ctxEvents, p)
		}
	}
	if len(ctxEvents) != 2 ||
		ctxEvents[0].ContextUsed != 240000 || ctxEvents[0].ContextLimit != 1048576 ||
		ctxEvents[1].ContextUsed != 250000 || ctxEvents[1].ContextLimit != 1048576 {
		t.Fatalf("unexpected live context events: %+v", ctxEvents)
	}

	// 2. context_compacted with tokensAfter updates turn.contextUsed so finalUsage doesn't regress.
	sess.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"context_compacted","tokensBefore":250000,"tokensAfter":42000}}`))
	final := turn.finalUsage()
	if final == nil || final.ContextUsed == nil || *final.ContextUsed != 42000 || final.ContextLimit == nil || *final.ContextLimit != 1048576 {
		t.Fatalf("expected post-compaction context in finalUsage, got %+v", final)
	}

	// 3. context_compacted without tokensAfter clears stale pre-compaction contextUsed.
	sess.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"context_compacted"}}`))
	final = turn.finalUsage()
	if final != nil && (final.ContextUsed != nil || final.ContextLimit != nil) {
		t.Fatalf("expected stale pre-compaction context cleared, got %+v", final)
	}
}
