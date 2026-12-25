package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type block struct {
	Type, Name, ID, Text, Thinking string
	Input, Content                 json.RawMessage
	ToolID                         string `json:"tool_use_id"`
	Failed                         bool   `json:"is_error"`
}

type frame struct {
	Type, Subtype, State string
	Session              string `json:"session_id"`
	Parent               string `json:"parent_tool_use_id"`
	Command              string `json:"command_uuid"`
	RequestID            string `json:"request_id"`
	Request              request
	Response             response
	Event                struct {
		Type  string
		Delta block
	}
	Message json.RawMessage
	Failed  bool `json:"is_error"`
	Usage   *struct {
		Input  int64 `json:"input_tokens"`
		Output int64 `json:"output_tokens"`
		Read   int64 `json:"cache_read_input_tokens"`
		Write  int64 `json:"cache_creation_input_tokens"`
	}
}

func (s *session) frame(raw []byte) error {
	var f frame
	if json.Unmarshal(raw, &f) != nil {
		return errors.New("invalid Claude Code frame")
	}
	s.mu.Lock()
	if f.Type == "control_response" {
		if s.reply != nil && f.Response.RequestID == s.requestID {
			select {
			case s.reply <- f.Response:
			default:
			}
		}
		s.mu.Unlock()
		return nil
	}
	t := s.turn
	active := t != nil && t.written && !s.closed
	s.mu.Unlock()
	if !active {
		return nil
	}
	if f.Session != "" && f.Session != s.spec.NativeSessionID {
		return errors.New("unexpected Claude Code session")
	}
	// Only lifecycle records carry the command UUID. Do not attribute an
	// uncorrelated result (or a stale permission prompt) to the next turn.
	select {
	case <-t.ack:
	default:
		switch f.Type {
		case "command_lifecycle": // Check the UUID below.
		case "result", "control_request":
			return errors.New("missing Claude Code command acknowledgement")
		default:
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	switch f.Type {
	case "control_request":
		return s.openDialog(ctx, t, f.RequestID, f.Request, sensitive(raw))
	case "control_cancel_request":
		return s.cancelDialog(ctx, s.dialogID(f.RequestID))
	}
	if f.Parent != "" {
		return nil
	}
	switch f.Type {
	case "command_lifecycle":
		if f.Command != t.command || (f.State != "queued" && f.State != "started") {
			return nil
		}
		select {
		case <-t.ack:
			return nil
		default:
			close(t.ack)
		}
		started := domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted, NativeTurnID: t.command, RuntimeSettings: t.settings}
		if t.attempt != "" {
			started.DeliveryAttemptID = t.attempt
			started.DeliveryEvidence = domain.DeliveryEvidenceAcknowledged
		}
		return s.emit(ctx, t, started.Kind, started, "")
	case "stream_event":
		if f.Event.Type == "content_block_delta" {
			d := f.Event.Delta
			switch d.Type {
			case "text_delta":
				return s.text(ctx, t, d.Text, true, false)
			case "thinking_delta":
				return s.text(ctx, t, d.Thinking, true, true)
			}
		}
	case "assistant", "user":
		var msg struct {
			Model   string
			Content json.RawMessage
		}
		if json.Unmarshal(f.Message, &msg) != nil {
			return errors.New("invalid Claude Code message")
		}
		if len(msg.Content) == 0 || msg.Content[0] != '[' {
			return nil
		}
		var blocks []block
		if json.Unmarshal(msg.Content, &blocks) != nil {
			return errors.New("invalid Claude Code message")
		}
		if f.Type == "assistant" && msg.Model != "" && !strings.HasPrefix(msg.Model, "<") {
			t.settings.Observed = &domain.ExecutionSettings{Harness: HarnessName, ModelID: msg.Model}
			t.settings.Scope = domain.RuntimeSettingsScopeResponse
		}
		secret := sensitive(raw)
		for _, b := range blocks {
			var err error
			switch {
			case f.Type == "assistant" && b.Type == "text":
				err = s.text(ctx, t, b.Text, false, false)
			case f.Type == "assistant" && b.Type == "thinking":
				err = s.text(ctx, t, b.Thinking, false, true)
			case b.Type == "tool_use" || b.Type == "tool_result":
				err = s.tool(ctx, t, b, secret)
			}
			if err != nil {
				return err
			}
		}
	case "result":
		return s.finish(ctx, t, f)
	}
	return nil
}

func (s *session) emit(ctx context.Context, t *turn, kind domain.StreamEventKind, p any, secret string) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return s.sink.OnEvent(ctx, domain.NewStreamEvent{StreamID: "root", TurnID: t.id, Kind: kind, PayloadJSON: raw, CreatedAt: time.Now().UTC(), SecretToolCallID: secret})
}

// A complete assistant block replaces the streamed preview. The top-level
// result repeats the final text and must never be appended as a second message.
func (s *session) text(ctx context.Context, t *turn, text string, delta, thinking bool) error {
	if thinking {
		t.thinkingOpen = delta
		return s.emit(ctx, t, domain.StreamEventKindThinking, domain.ThinkingEventPayload{Kind: domain.StreamEventKindThinking, Text: text, Delta: delta, Finished: !delta}, "")
	}
	t.textOpen = delta
	return s.emit(ctx, t, domain.StreamEventKindMessage, domain.MessageEventPayload{Kind: domain.StreamEventKindMessage, Role: "assistant", Text: text, Delta: delta}, "")
}

// The storage directory can be configured independently of the session.
var protectedFilename = regexp.MustCompile(`[0-9a-fA-F]{32}\.secret`)

// Inspect the original frame, including string-encoded tool results, before
// clipping. A read of a protected upload may return entirely unmarked bytes.
func sensitive(raw []byte) bool {
	if !bytes.Contains(raw, []byte("secret-files")) && !bytes.Contains(raw, []byte(".secret")) && !domain.MayContainSecretMarkerBytes(raw) && !bytes.Contains(raw, []byte(`\u`)) {
		return false
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return true
	}
	return domain.HasSecretMarkerValue(value) || sensitiveString(value)
}

func sensitiveString(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.Contains(x, "secret-files/") || protectedFilename.MatchString(x) || domain.HasSecretMarkerJSON([]byte(x))
	case []any:
		for _, i := range x {
			if sensitiveString(i) {
				return true
			}
		}
	case map[string]any:
		for _, i := range x {
			if sensitiveString(i) {
				return true
			}
		}
	}
	return false
}

func category(name string) domain.ToolCallCategory {
	switch name {
	case "Read":
		return domain.ToolCallCategoryRead
	case "Write":
		return domain.ToolCallCategoryWrite
	case "Edit", "NotebookEdit":
		return domain.ToolCallCategoryEdit
	case "Bash":
		return domain.ToolCallCategoryBash
	case "Glob", "Grep":
		return domain.ToolCallCategorySearch
	case "WebSearch", "WebFetch":
		return domain.ToolCallCategoryWeb
	case "Agent", "Task":
		return domain.ToolCallCategorySubagent
	default:
		return domain.ToolCallCategoryOther
	}
}

func (s *session) tool(ctx context.Context, t *turn, b block, secret bool) error {
	id := b.ID
	if b.Type == "tool_result" {
		id = b.ToolID
	}
	if id == "" {
		return nil
	}
	call := t.tools[id]
	p := call.payload
	if b.Type == "tool_use" {
		now := time.Now().UTC()
		p = domain.ToolCallEventPayload{Kind: domain.StreamEventKindToolCall, ToolCallID: id, Name: b.Name, Category: category(b.Name), Status: domain.ToolCallStatusRunning, StartedAt: &now}
		p.RawArguments = string(b.Input[:min(len(b.Input), 16384)])
	} else {
		if p.ToolCallID == "" {
			return nil
		}
		p.Status = domain.ToolCallStatusCompleted
		if b.Failed {
			p.Status = domain.ToolCallStatusFailed
		}
		var output string
		if json.Unmarshal(b.Content, &output) != nil {
			output = string(b.Content)
		}
		p.OutputTruncated = len(output) > 65536
		p.Output = output[:min(65536, len(output))]
	}
	var mark string
	if secret || call.secret {
		mark = id
		p = domain.ToolCallEventPayload{Kind: domain.StreamEventKindToolCall, ToolCallID: id, Name: "tool", Category: domain.ToolCallCategoryOther, Status: p.Status}
	}
	if b.Type == "tool_use" {
		t.tools[id] = toolCall{payload: p, secret: mark != ""}
	} else {
		delete(t.tools, id)
	}
	return s.emit(ctx, t, p.Kind, p, mark)
}

func (s *session) finish(ctx context.Context, t *turn, f frame) error {
	s.mu.Lock()
	stopping := t.stopping
	s.turn = nil
	ids := make([]string, 0, len(s.dialogs))
	for id := range s.dialogs {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	defer close(t.done)
	for _, id := range ids {
		if err := s.cancelDialog(ctx, id); err != nil {
			return err
		}
	}
	if t.thinkingOpen {
		if err := s.text(ctx, t, "", false, true); err != nil {
			return err
		}
	}
	if t.textOpen {
		if err := s.text(ctx, t, "", false, false); err != nil {
			return err
		}
	}
	p := domain.TurnEventPayload{
		Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted, NativeTurnID: t.command,
		RuntimeSettings: t.settings, OutcomeConfidence: domain.TurnOutcomeConfidenceConfirmed,
	}
	if stopping {
		p.Status = domain.TurnStatusInterrupted
	} else if f.Failed || f.Subtype != "success" {
		p.Status = domain.TurnStatusFailed
		p.ErrorCode = "claude_turn_failed"
		p.ErrorMessage = "Claude Code could not complete the turn"
	}
	if u := f.Usage; u != nil {
		p.Usage = &domain.TokenUsage{InputTokens: u.Input, OutputTokens: u.Output, CacheReadTokens: &u.Read, CacheWriteTokens: &u.Write, UsageScope: domain.TokenUsageScopeTurn}
	}
	return s.emit(ctx, t, p.Kind, p, "")
}
