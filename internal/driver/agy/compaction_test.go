package agy

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type agyCompactionSink struct {
	events []domain.NewStreamEvent
}

func (s *agyCompactionSink) OnEvent(_ context.Context, ev domain.NewStreamEvent) error {
	s.events = append(s.events, ev)
	return nil
}

func (s *agyCompactionSink) OnStreamUpsert(context.Context, domain.Stream) error { return nil }
func (s *agyCompactionSink) OnDialogOpen(context.Context, domain.Dialog) error   { return nil }
func (s *agyCompactionSink) OnDialogCancel(context.Context, string) error        { return nil }
func (s *agyCompactionSink) OnProcessExit(context.Context, int64, error)         {}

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
