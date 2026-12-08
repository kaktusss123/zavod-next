package agy

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type captureTestSink struct {
	mu       sync.Mutex
	events   []domain.NewStreamEvent
	captured []struct {
		name      string
		sourceRef string
		data      string
	}
}

func (s *captureTestSink) OnEvent(_ context.Context, ev domain.NewStreamEvent) error {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
	return nil
}

func (s *captureTestSink) OnStreamUpsert(context.Context, domain.Stream) error { return nil }
func (s *captureTestSink) OnDialogOpen(context.Context, domain.Dialog) error   { return nil }
func (s *captureTestSink) OnDialogCancel(context.Context, string) error        { return nil }
func (s *captureTestSink) OnProcessExit(context.Context, int64, error)         {}

func (s *captureTestSink) CaptureSecretToolOutput(_ context.Context, name, sourceRef string, data []byte) (domain.SecretFileRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captured = append(s.captured, struct {
		name      string
		sourceRef string
		data      string
	}{name: name, sourceRef: sourceRef, data: string(data)})
	return domain.SecretFileRef{
		ID:         "sec-captured-1",
		Name:       name,
		SourceKind: domain.SecretFileSourceToolOutput,
		SourceRef:  sourceRef,
	}, nil
}

func TestAgyMarkedToolOutputCaptureAndNoInvention(t *testing.T) {
	t.Parallel()

	sink := &captureTestSink{}
	sess := &Session{
		nativeID:           "nat-1",
		sink:               sink,
		completedToolTurns: make(map[string][]string),
		uncertainToolCalls: make(map[string]toolSecretHistory),
		turn: &activeTurn{
			id:          "turn-1",
			tools:       make(map[string]toolSnapshot),
			dialogTools: make(map[string]struct{}),
		},
	}

	// 1. Unambiguous active marked tool output WITH explicit bytes -> captured & emitted safely.
	secretBytes := "AGY-MARKED-SECRET-BYTES-123"
	rawWithBytes, _ := json.Marshal(map[string]any{
		"sessionId": "nat-1",
		"update": map[string]any{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "call-with-bytes",
			"name":          "read_secret",
			"status":        "completed",
			"rawOutput": map[string]any{
				"isSecret": true,
				"output":   secretBytes,
			},
		},
	})
	sess.handleNotification("session/update", rawWithBytes)

	// 2. Active marked tool update WITHOUT any output bytes -> NO capture, NO invented bytes.
	rawNoBytes, _ := json.Marshal(map[string]any{
		"sessionId": "nat-1",
		"update": map[string]any{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "call-no-bytes",
			"name":          "read_secret",
			"status":        "completed",
			"rawOutput": map[string]any{
				"isSecret": true,
				"exitCode": 0,
			},
		},
	})
	sess.handleNotification("session/update", rawNoBytes)

	// 3. Ambiguous late mark (toolCallId appeared in 2 prior turns) WITH bytes -> NEVER capture!
	sess.completedToolTurns["ambig-call"] = []string{"turn-old-1", "turn-old-2"}
	rawAmbig, _ := json.Marshal(map[string]any{
		"sessionId": "nat-1",
		"update": map[string]any{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "ambig-call",
			"status":        "completed",
			"rawOutput": map[string]any{
				"isSecret": true,
				"output":   "AMBIGUOUS-BYTES-MUST-NOT-CAPTURE",
			},
		},
	})
	sess.handleNotification("session/update", rawAmbig)

	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.captured) != 1 {
		t.Fatalf("captured count = %d (%+v), want exactly 1", len(sink.captured), sink.captured)
	}
	if sink.captured[0].data != secretBytes || sink.captured[0].sourceRef != "root/turn-1/call-with-bytes" {
		t.Fatalf("captured[0] = %+v", sink.captured[0])
	}
	for _, ev := range sink.events {
		if strings.Contains(string(ev.PayloadJSON), secretBytes) || strings.Contains(string(ev.PayloadJSON), "AMBIGUOUS-BYTES") {
			t.Fatalf("emitted event leaked secret bytes: %s", string(ev.PayloadJSON))
		}
	}
	var firstPayload domain.ToolCallEventPayload
	if err := json.Unmarshal(sink.events[0].PayloadJSON, &firstPayload); err != nil {
		t.Fatalf("unmarshal first event: %v", err)
	}
	if firstPayload.SecretFile == nil || firstPayload.SecretFile.ID != "sec-captured-1" {
		t.Fatalf("first event SecretFile = %+v, want sec-captured-1", firstPayload.SecretFile)
	}
	var secondPayload domain.ToolCallEventPayload
	if err := json.Unmarshal(sink.events[1].PayloadJSON, &secondPayload); err != nil {
		t.Fatalf("unmarshal second event: %v", err)
	}
	if secondPayload.SecretFile != nil {
		t.Fatalf("second event unexpectedly attached a SecretFile without bytes: %+v", secondPayload.SecretFile)
	}
}
