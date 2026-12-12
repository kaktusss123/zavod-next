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
	mu     sync.Mutex
	events []domain.NewStreamEvent
}

func (s *agyCompactionSink) OnEvent(_ context.Context, ev domain.NewStreamEvent) error {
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

func (s *agyCompactionSink) OnStreamUpsert(context.Context, domain.Stream) error { return nil }
func (s *agyCompactionSink) OnDialogOpen(context.Context, domain.Dialog) error   { return nil }
func (s *agyCompactionSink) OnDialogCancel(context.Context, string) error        { return nil }
func (s *agyCompactionSink) OnProcessExit(context.Context, int64, error)         {}

func TestAgyManageSubagentsKillSettlesChildStream(t *testing.T) {
	journalDir := t.TempDir()
	childID := "9debbc92-acca-449f-9f13-80e69d4828e3"
	logDir := filepath.Join(journalDir, childID, ".system_generated", "logs")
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
