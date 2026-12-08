package codex

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type codexCaptureSink struct {
	mu       sync.Mutex
	events   []domain.NewStreamEvent
	captured []string
}

func (s *codexCaptureSink) OnEvent(_ context.Context, ev domain.NewStreamEvent) error {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
	return nil
}

func (s *codexCaptureSink) OnStreamUpsert(context.Context, domain.Stream) error { return nil }
func (s *codexCaptureSink) OnDialogOpen(context.Context, domain.Dialog) error   { return nil }
func (s *codexCaptureSink) OnDialogCancel(context.Context, string) error        { return nil }
func (s *codexCaptureSink) OnProcessExit(context.Context, int64, error)         {}

func (s *codexCaptureSink) CaptureSecretToolOutput(_ context.Context, name, sourceRef string, data []byte) (domain.SecretFileRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captured = append(s.captured, string(data))
	return domain.SecretFileRef{
		ID:         "sec-codex-1",
		Name:       name,
		SourceKind: domain.SecretFileSourceToolOutput,
		SourceRef:  sourceRef,
	}, nil
}

func TestCodexMCPMarkedSecretCapture(t *testing.T) {
	t.Parallel()

	sink := &codexCaptureSink{}
	sess := &Session{sink: sink}
	secretVal := "CODEX-MCP-SECRET-VALUE-777"
	sess.emitMCPToolCall(context.Background(), "thread-1", "root", "turn-1", threadItemWire{
		ID:     "mcp-1",
		Server: "vault",
		Tool:   "read_secret",
		Status: "completed",
		Result: &mcpToolCallResultWire{
			StructuredContent: json.RawMessage(`{"isSecret":true,"value":"` + secretVal + `"}`),
		},
	}, true)

	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.captured) != 1 || sink.captured[0] != secretVal {
		t.Fatalf("captured = %v, want [%q]", sink.captured, secretVal)
	}
	if len(sink.events) != 1 {
		t.Fatalf("events count = %d, want 1", len(sink.events))
	}
	if strings.Contains(string(sink.events[0].PayloadJSON), secretVal) {
		t.Fatalf("codex event leaked secret bytes: %s", string(sink.events[0].PayloadJSON))
	}
	var payload domain.ToolCallEventPayload
	if err := json.Unmarshal(sink.events[0].PayloadJSON, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.SecretFile == nil || payload.SecretFile.ID != "sec-codex-1" {
		t.Fatalf("payload.SecretFile = %+v, want sec-codex-1", payload.SecretFile)
	}
}
