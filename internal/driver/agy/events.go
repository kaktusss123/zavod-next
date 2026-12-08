package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const maxToolOutputBytes = 128 << 10

type usageWire struct {
	InputTokens       *int64 `json:"inputTokens"`
	OutputTokens      *int64 `json:"outputTokens"`
	CachedReadTokens  *int64 `json:"cachedReadTokens"`
	CachedWriteTokens *int64 `json:"cachedWriteTokens"`
	CacheReadTokens   *int64 `json:"cacheReadTokens"`
	CacheWriteTokens  *int64 `json:"cacheWriteTokens"`
}

// Prompt responses report turn usage. Some agents also send snapshots with
// the same fields. Context occupancy (used/size) is not per-turn usage.
func (u usageWire) apply(dst **domain.TokenUsage) {
	usage := domain.TokenUsage{}
	if *dst != nil {
		usage = **dst
	}
	observed := false
	update := func(out *int64, values ...*int64) {
		for _, v := range values {
			if v != nil && *v >= 0 {
				*out = *v
				observed = true
				return
			}
		}
	}
	update(&usage.InputTokens, u.InputTokens)
	update(&usage.OutputTokens, u.OutputTokens)
	update(&usage.CacheReadTokens, u.CachedReadTokens, u.CacheReadTokens)
	update(&usage.CacheWriteTokens, u.CachedWriteTokens, u.CacheWriteTokens)
	if observed {
		*dst = &usage
	}
}

type sessionUpdate struct {
	Type          string            `json:"sessionUpdate"`
	Content       json.RawMessage   `json:"content"`
	ConfigOptions []json.RawMessage `json:"configOptions"`
	CurrentModeID string            `json:"currentModeId"`
	Usage         usageWire         `json:"usage"`
	usageWire
	toolUpdate
}

type toolUpdate struct {
	ID        string          `json:"toolCallId"`
	Title     string          `json:"title"`
	Name      string          `json:"name"`
	Kind      string          `json:"kind"`
	Status    string          `json:"status"`
	RawInput  json.RawMessage `json:"rawInput"`
	Args      json.RawMessage `json:"args"`
	RawOutput json.RawMessage `json:"rawOutput"`
	Meta      struct {
		ToolName string `json:"toolName"`
	} `json:"_meta"`
	Locations []struct {
		Path string `json:"path"`
	} `json:"locations"`
}

type toolSnapshot struct {
	payload           domain.ToolCallEventPayload
	kind              string
	secret            bool
	hasStartRawInput  bool
	startRawInputHash [32]byte
	startTitle        string
	startRawInputObj  map[string]any
	startRawInputRaw  json.RawMessage
}

func (s *Session) handleNotification(method string, raw json.RawMessage) {
	if method != "session/update" {
		return
	}
	var params struct {
		SessionID string        `json:"sessionId"`
		Update    sessionUpdate `json:"update"`
	}
	if json.Unmarshal(raw, &params) != nil {
		return
	}
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	update := params.Update
	switch update.Type {
	case "config_option_update", "current_mode_update":
		s.applyObservedUpdate(params.SessionID, update)
		return
	}
	s.mu.Lock()
	turn := s.turn
	nativeID := s.nativeID
	s.mu.Unlock()
	if params.SessionID != nativeID {
		return
	}
	if turn == nil {
		// ACP replays earlier messages during session/load. This node already
		// owns its durable event history and never appends the replay.
		// Between turns in the same native session, a late secret tool frame
		// uses the same attribution decision as active turns.
		if (update.Type == "tool_call" || update.Type == "tool_call_update") && update.ID != "" {
			kind := acpToolSignalUpdate
			if update.Type == "tool_call" {
				kind = acpToolSignalStart
			}
			s.mu.Lock()
			decision := s.classifyToolSignalLocked(kind, update.ID, domain.HasSecretMarkerJSON(raw), nil, false, [32]byte{})
			s.mu.Unlock()
			switch decision.action {
			case acpActionExactExisting:
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				s.emitExistingSecretMark(ctx, "root", decision.existingTurnID, update.ID)
			case acpActionUncertain:
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				s.emitUncertainSecretMark(ctx, decision.targets)
			}
		}
		return
	}
	turnID := turn.id

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	switch update.Type {
	case "agent_message_chunk", "agent_thought_chunk":
		if domain.HasSecretMarkerJSON(raw) {
			return
		}
		text := blockText(update.Content)
		if text == "" {
			return
		}
		if update.Type == "agent_thought_chunk" {
			s.mu.Lock()
			turn.thinking = true
			s.mu.Unlock()
			_ = s.emit(ctx, "root", turnID, domain.StreamEventKindThinking, domain.ThinkingEventPayload{
				Kind: domain.StreamEventKindThinking, Text: text, Delta: true,
			})
		} else {
			s.endThinking(ctx, turn)
			_ = s.emit(ctx, "root", turnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", Text: text, Delta: true,
			})
		}
	case "tool_call", "tool_call_update":
		if update.ID == "" {
			return
		}
		kind := acpToolSignalUpdate
		if update.Type == "tool_call" {
			kind = acpToolSignalStart
		}
		tool := turn.tools[update.ID]
		s.mu.Lock()
		decision := s.classifyToolSignalLocked(kind, update.ID, domain.HasSecretMarkerJSON(raw), turn, false, [32]byte{})
		s.mu.Unlock()
		switch decision.action {
		case acpActionDrop:
			return
		case acpActionUncertain:
			s.emitUncertainSecretMark(ctx, decision.targets)
			for _, dlg := range decision.cancelDialogs {
				go s.cancelNativeDialog(dlg)
			}
			return
		case acpActionExactActive:
			s.endThinking(ctx, turn)
			s.emitSecretToolCall(ctx, "root", turnID, update.ID, tool.payload.ChildStreamID, mapToolCallStatus(update.Status, tool.payload.Status))
			for _, dlg := range decision.cancelDialogs {
				go s.cancelNativeDialog(dlg)
			}
			return
		}
		s.endThinking(ctx, turn)
		if kind == acpToolSignalStart {
			if hash, obj, ok := fingerprintNonEmptyJSONObject(update.RawInput); ok {
				tool.hasStartRawInput = true
				tool.startRawInputHash = hash
				tool.startTitle = update.Title
				tool.startRawInputObj = obj
				tool.startRawInputRaw = append(json.RawMessage(nil), update.RawInput...)
			} else {
				tool.hasStartRawInput = false
				tool.startRawInputHash = [32]byte{}
				tool.startTitle = ""
				tool.startRawInputObj = nil
				tool.startRawInputRaw = nil
			}
		}
		tool.apply(update.toolUpdate, update.Content)
		var startChild func(linked bool)
		if tool.payload.Category == domain.ToolCallCategorySubagent && tool.payload.ChildStreamID == "" {
			id := conversationID(update.RawOutput)
			if id == "" {
				id = conversationID(update.Content)
			}
			if id != "" {
				tool.payload.ChildStreamID, startChild = s.prepareChild(id, update.ID, tool.payload.Summary)
			}
		}
		turn.tools[update.ID] = tool
		emitErr := s.emit(ctx, "root", turnID, domain.StreamEventKindToolCall, tool.payload)
		if startChild != nil {
			startChild(emitErr == nil)
		}
	case "plan", "usage_update":
		// ACP plan entries have no canonical event shape. Preserve any
		// per-turn usage fields supplied alongside plan or usage metadata.
		s.mu.Lock()
		update.apply(&turn.usage)
		update.Usage.apply(&turn.usage)
		s.mu.Unlock()
	}
}

func (s *Session) endThinking(ctx context.Context, turn *activeTurn) {
	s.mu.Lock()
	thinking := turn.thinking
	turn.thinking = false
	s.mu.Unlock()
	if thinking {
		_ = s.emit(ctx, "root", turn.id, domain.StreamEventKindThinking, domain.ThinkingEventPayload{
			Kind: domain.StreamEventKindThinking, Delta: true, Finished: true,
		})
	}
}

func (t *toolSnapshot) apply(update toolUpdate, content json.RawMessage) {
	p := &t.payload
	p.Kind = domain.StreamEventKindToolCall
	p.ToolCallID = update.ID
	if update.Kind != "" {
		t.kind = update.Kind
	}
	p.Name = firstText(update.Meta.ToolName, update.Name, p.Name, update.Title, update.Kind, "tool")
	p.Category = toolCategory(p.Name, t.kind)
	if update.Title != "" {
		p.Summary = boundedText(update.Title, 4096)
	} else if p.Summary == "" && len(update.Locations) > 0 {
		p.Summary = boundedText(update.Locations[0].Path, 4096)
	}
	p.Status = mapToolCallStatus(update.Status, p.Status)
	if input := firstText(rawValue(update.RawInput), rawValue(update.Args)); input != "" {
		p.RawArguments = boundedText(input, maxToolOutputBytes)
	}
	var rawOutput struct {
		Stdout           string `json:"stdout"`
		Stderr           string `json:"stderr"`
		Output           string `json:"output"`
		Text             string `json:"text"`
		AggregatedOutput string `json:"aggregatedOutput"`
		ExitCode         *int   `json:"exitCode"`
		UnixExitCode     *int   `json:"exit_code"`
	}
	_ = json.Unmarshal(update.RawOutput, &rawOutput)
	if rawOutput.ExitCode != nil {
		p.ExitCode = rawOutput.ExitCode
	} else if rawOutput.UnixExitCode != nil {
		p.ExitCode = rawOutput.UnixExitCode
	}
	if p.ExitCode != nil && *p.ExitCode != 0 && p.Status == domain.ToolCallStatusCompleted {
		p.Status = domain.ToolCallStatusFailed
	}
	output := firstText(rawOutput.AggregatedOutput, rawOutput.Output, rawOutput.Text, rawOutput.Stdout)
	if rawOutput.Stderr != "" {
		output = strings.Join(nonempty(output, rawOutput.Stderr), "\n")
	}
	if output == "" {
		output = firstText(blockText(content), rawValue(update.RawOutput))
		if output == "" && !bytes.Equal(bytes.TrimSpace(content), []byte("[]")) {
			output = rawValue(content)
		}
	}
	if output != "" {
		p.Output = boundedText(output, maxToolOutputBytes)
		p.OutputTruncated = len(output) > maxToolOutputBytes
	}
}

func nonempty(values ...string) []string {
	var kept []string
	for _, value := range values {
		if value != "" {
			kept = append(kept, value)
		}
	}
	return kept
}

func firstText(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func rawValue(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) || bytes.Equal(raw, []byte("{}")) {
		return ""
	}
	var decoded string
	if raw[0] == '"' && json.Unmarshal(raw, &decoded) == nil {
		return decoded
	}
	return string(raw)
}

func blockText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '[' {
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return ""
		}
		texts := make([]string, 0, len(items))
		for _, item := range items {
			var block struct {
				Content json.RawMessage `json:"content"`
			}
			if json.Unmarshal(item, &block) == nil && len(block.Content) != 0 {
				item = block.Content
			}
			if text := blockText(item); text != "" {
				texts = append(texts, text)
			}
		}
		return strings.Join(texts, "\n")
	}
	var block contentBlock
	if json.Unmarshal(raw, &block) != nil {
		return ""
	}
	switch block.Type {
	case "text":
		return block.Text
	case "resource_link":
		return firstText(block.URI, block.Name)
	default:
		return ""
	}
}

func toolCategory(name, kind string) domain.ToolCallCategory {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "read_file", "view_file", "view_file_outline", "view_code_item", "read":
		return domain.ToolCallCategoryRead
	case "write_to_file", "write_file", "write":
		return domain.ToolCallCategoryWrite
	case "edit_file", "replace_file_content", "multi_replace_file_content", "delete_file", "edit":
		return domain.ToolCallCategoryEdit
	case "run_command", "bash", "shell", "terminal", "execute", "command_status", "send_command_input":
		return domain.ToolCallCategoryBash
	case "search_web", "web_search", "read_url_content", "fetch_url", "websearch":
		return domain.ToolCallCategoryWeb
	case "grep_search", "grep", "search_files", "ripgrep", "find_by_name", "list_dir", "ls", "glob", "find":
		return domain.ToolCallCategorySearch
	case "invoke_subagent", "subagent", "agent", "task", "spawn_agent":
		return domain.ToolCallCategorySubagent
	}
	switch kind {
	case "read":
		return domain.ToolCallCategoryRead
	case "write":
		return domain.ToolCallCategoryWrite
	case "edit", "delete", "move":
		return domain.ToolCallCategoryEdit
	case "execute":
		return domain.ToolCallCategoryBash
	case "fetch":
		return domain.ToolCallCategoryWeb
	case "search":
		return domain.ToolCallCategorySearch
	case "subagent":
		return domain.ToolCallCategorySubagent
	default:
		return domain.ToolCallCategoryOther
	}
}

func boundedText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

func mapToolCallStatus(rawStatus string, prev domain.ToolCallStatus) domain.ToolCallStatus {
	switch rawStatus {
	case "pending", "in_progress":
		return domain.ToolCallStatusRunning
	case "completed":
		return domain.ToolCallStatusCompleted
	case "failed", "cancelled", "canceled":
		return domain.ToolCallStatusFailed
	default:
		if prev != "" {
			return prev
		}
		return domain.ToolCallStatusRunning
	}
}

func (s *Session) emitSecretToolCall(ctx context.Context, streamID, turnID, toolCallID, childStreamID string, status domain.ToolCallStatus) {
	if s.sink == nil {
		return
	}
	category := domain.ToolCallCategoryOther
	if childStreamID != "" {
		category = domain.ToolCallCategorySubagent
	}
	raw, err := json.Marshal(domain.ToolCallEventPayload{
		Kind:          domain.StreamEventKindToolCall,
		ToolCallID:    toolCallID,
		Name:          "tool",
		Category:      category,
		Status:        status,
		ChildStreamID: childStreamID,
	})
	if err != nil {
		return
	}
	_ = s.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID:         streamID,
		TurnID:           turnID,
		Kind:             domain.StreamEventKindToolCall,
		PayloadJSON:      raw,
		SecretToolCallID: toolCallID,
	})
}

func (s *Session) emitExistingSecretMark(ctx context.Context, streamID, turnID, toolCallID string) {
	if s.sink == nil {
		return
	}
	_ = s.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID:               streamID,
		TurnID:                 turnID,
		Kind:                   domain.StreamEventKindToolCall,
		SecretToolCallID:       toolCallID,
		SecretMarkExistingOnly: true,
	})
}

func (s *Session) emit(ctx context.Context, streamID, turnID string, kind domain.StreamEventKind, payload any) error {
	if s.sink == nil {
		return nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return s.sink.OnEvent(ctx, domain.NewStreamEvent{StreamID: streamID, TurnID: turnID, Kind: kind, PayloadJSON: raw})
}
