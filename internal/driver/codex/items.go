package codex

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (s *Session) onItemNotification(ctx context.Context, params json.RawMessage, completed bool) {
	var n itemNotification
	if err := json.Unmarshal(params, &n); err != nil {
		return
	}
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(n.Item, &head); err != nil {
		return
	}
	if head.Type == "userMessage" {
		// Decode userMessage narrowly: Codex sends structured content objects that
		// conflict with threadItemWire.Content ([]string used by reasoning items).
		var userItem struct {
			ClientID string `json:"clientId,omitempty"`
		}
		if err := json.Unmarshal(n.Item, &userItem); err != nil {
			return
		}
		s.onUserMessageItem(ctx, n.ThreadID, n.TurnID, userItem.ClientID)
		return
	}

	var item threadItemWire
	if err := json.Unmarshal(n.Item, &item); err != nil {
		return
	}
	streamID := s.streamIDForThread(n.ThreadID)

	switch item.Type {
	case "agentMessage":
		if completed && item.Text != "" {
			s.emitEvent(ctx, streamID, n.TurnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
				Kind:  domain.StreamEventKindMessage,
				Role:  "assistant",
				Text:  item.Text,
				Delta: false,
			})
		}
	case "reasoning":
		if completed {
			text := strings.Join(item.Content, "\n")
			if text == "" {
				text = strings.Join(item.Summary, "\n")
			}
			s.emitEvent(ctx, streamID, n.TurnID, domain.StreamEventKindThinking, domain.ThinkingEventPayload{
				Kind:     domain.StreamEventKindThinking,
				Text:     text,
				Delta:    false,
				Finished: true,
			})
		}
	case "commandExecution":
		s.emitCommandExecution(ctx, streamID, n.TurnID, item, completed)
	case "fileChange":
		s.emitFileChange(ctx, streamID, n.TurnID, item, completed)
	case "mcpToolCall":
		s.emitMCPToolCall(ctx, streamID, n.TurnID, item, completed)
	case "dynamicToolCall":
		s.emitDynamicToolCall(ctx, streamID, n.TurnID, item, completed)
	case "webSearch":
		s.emitWebSearch(ctx, streamID, n.TurnID, item, completed)
	case "imageView":
		s.emitImageView(ctx, streamID, n.TurnID, item, completed)
	case "collabAgentToolCall":
		s.emitCollabAgentToolCall(ctx, streamID, n.TurnID, item, completed)
	case "subAgentActivity":
		s.emitSubAgentActivity(ctx, streamID, item)
	}
}

func (s *Session) emitCommandExecution(ctx context.Context, streamID, turnID string, item threadItemWire, completed bool) {
	category := classifyCommandCategory(item.CommandActions)
	rawArgs := marshalCompact(map[string]any{
		"command": item.Command,
		"cwd":     item.Cwd,
		"actions": item.CommandActions,
	})

	output := ""
	if item.AggregatedOutput != nil {
		output = *item.AggregatedOutput
	}

	s.eventMu.Lock()
	if snap, ok := s.toolCalls[item.ID]; ok && output == "" {
		output = snap.output
	}
	if !completed {
		s.toolCalls[item.ID] = &toolCallSnapshot{
			name:     "bash",
			category: category,
			cwd:      item.Cwd,
			summary:  item.Command,
			rawArgs:  rawArgs,
			output:   output,
		}
	} else {
		delete(s.toolCalls, item.ID)
	}
	s.eventMu.Unlock()

	out, truncated := truncateOutput(output)
	var lineCount *int
	if out != "" {
		lc := countLines(out)
		lineCount = &lc
	}

	status := mapToolStatus(item.Status, completed)
	if completed && item.ExitCode != nil && *item.ExitCode != 0 && status == domain.ToolCallStatusCompleted {
		status = domain.ToolCallStatusFailed
	}

	s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind:            domain.StreamEventKindToolCall,
		ToolCallID:      item.ID,
		Name:            "bash",
		Category:        category,
		Status:          status,
		Cwd:             item.Cwd,
		ExitCode:        item.ExitCode,
		LineCount:       lineCount,
		Summary:         item.Command,
		RawArguments:    rawArgs,
		Output:          out,
		OutputTruncated: truncated,
	})
}

func (s *Session) emitFileChange(ctx context.Context, streamID, turnID string, item threadItemWire, completed bool) {
	paths := make([]string, 0, len(item.Changes))
	diffs := make([]string, 0, len(item.Changes))
	allAdd := len(item.Changes) > 0
	for _, ch := range item.Changes {
		paths = append(paths, ch.Path)
		if ch.Diff != "" {
			diffs = append(diffs, ch.Diff)
		}
		if !strings.Contains(string(ch.Kind), `"add"`) {
			allAdd = false
		}
	}

	category := domain.ToolCallCategoryEdit
	if allAdd {
		category = domain.ToolCallCategoryWrite
	}

	rawArgs := marshalCompact(map[string]any{"changes": item.Changes})
	out, truncated := truncateOutput(strings.Join(diffs, "\n"))
	var lineCount *int
	if out != "" {
		lc := countLines(out)
		lineCount = &lc
	}

	s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind:            domain.StreamEventKindToolCall,
		ToolCallID:      item.ID,
		Name:            "apply_patch",
		Category:        category,
		Status:          mapToolStatus(item.Status, completed),
		LineCount:       lineCount,
		Summary:         strings.Join(paths, ", "),
		RawArguments:    rawArgs,
		Output:          out,
		OutputTruncated: truncated,
	})
}

func (s *Session) emitMCPToolCall(ctx context.Context, streamID, turnID string, item threadItemWire, completed bool) {
	name := item.Tool
	if item.Server != "" {
		name = item.Server + "/" + item.Tool
	}
	var out string
	if item.Result != nil {
		out = marshalCompact(item.Result)
	}
	out, truncated := truncateOutput(out)
	var errMsg string
	if item.Error != nil {
		errMsg = item.Error.Message
	}

	s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind:            domain.StreamEventKindToolCall,
		ToolCallID:      item.ID,
		Name:            name,
		Category:        domain.ToolCallCategoryOther,
		Status:          mapToolStatus(item.Status, completed),
		Summary:         name,
		RawArguments:    string(item.Arguments),
		Output:          out,
		OutputTruncated: truncated,
		Error:           errMsg,
	})
}

func (s *Session) emitDynamicToolCall(ctx context.Context, streamID, turnID string, item threadItemWire, completed bool) {
	out, truncated := truncateOutput(marshalCompact(item.ContentItems))
	status := mapToolStatus(item.Status, completed)
	if completed && item.Success != nil && !*item.Success {
		status = domain.ToolCallStatusFailed
	}

	s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind:            domain.StreamEventKindToolCall,
		ToolCallID:      item.ID,
		Name:            item.Tool,
		Category:        domain.ToolCallCategoryOther,
		Status:          status,
		Summary:         item.Tool,
		RawArguments:    string(item.Arguments),
		Output:          out,
		OutputTruncated: truncated,
	})
}

func (s *Session) emitWebSearch(ctx context.Context, streamID, turnID string, item threadItemWire, completed bool) {
	rawArgs := marshalCompact(map[string]any{"query": item.Query, "action": item.Action})
	out := ""
	if len(item.Results) > 0 {
		out = marshalCompact(item.Results)
	}
	out, truncated := truncateOutput(out)

	status := domain.ToolCallStatusRunning
	if completed {
		status = domain.ToolCallStatusCompleted
	}
	s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind:            domain.StreamEventKindToolCall,
		ToolCallID:      item.ID,
		Name:            "web_search",
		Category:        domain.ToolCallCategoryWeb,
		Status:          status,
		Summary:         item.Query,
		RawArguments:    rawArgs,
		Output:          out,
		OutputTruncated: truncated,
	})
}

func (s *Session) emitImageView(ctx context.Context, streamID, turnID string, item threadItemWire, completed bool) {
	status := domain.ToolCallStatusRunning
	if completed {
		status = domain.ToolCallStatusCompleted
	}
	s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   item.ID,
		Name:         "image_view",
		Category:     domain.ToolCallCategoryRead,
		Status:       status,
		Summary:      item.Path,
		RawArguments: marshalCompact(map[string]string{"path": item.Path}),
	})
}

func (s *Session) emitCollabAgentToolCall(ctx context.Context, streamID, turnID string, item threadItemWire, completed bool) {
	childStreamID := ""
	if len(item.ReceiverThreadIDs) > 0 {
		childStreamID = item.ReceiverThreadIDs[0]
	}

	title := item.Tool
	if item.Prompt != nil && *item.Prompt != "" {
		title = *item.Prompt
		if len(title) > 80 {
			title = title[:80]
		}
	}

	for _, receiverID := range item.ReceiverThreadIDs {
		if receiverID == "" {
			continue
		}
		status := mapSubagentStatus(item.AgentsStates[receiverID].Status)
		if item.Tool == "spawnAgent" {
			// Failed spawn calls may name a target they did not create.
			if status == "" && mapToolStatus(item.Status, completed) == domain.ToolCallStatusFailed {
				continue
			}
			// A spawn receipt can arrive after the child has finished.
			// New streams already default to running.
			if status == domain.StreamStatusRunning {
				status = ""
			}
			s.registerSubagentStream(ctx, receiverID, streamID, item.ID, title, derefStr(item.Model), status)
		} else if status != "" {
			s.registerSubagentStream(ctx, receiverID, streamID, "", "", "", status)
		}
	}

	rawArgs := marshalCompact(map[string]any{
		"tool":              item.Tool,
		"prompt":            item.Prompt,
		"model":             item.Model,
		"receiverThreadIds": item.ReceiverThreadIDs,
	})

	s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind:          domain.StreamEventKindToolCall,
		ToolCallID:    item.ID,
		Name:          item.Tool,
		Category:      domain.ToolCallCategorySubagent,
		Status:        mapToolStatus(item.Status, completed),
		Summary:       title,
		RawArguments:  rawArgs,
		ChildStreamID: childStreamID,
	})
}

func (s *Session) emitSubAgentActivity(ctx context.Context, parentStreamID string, item threadItemWire) {
	if item.AgentThreadID == "" {
		return
	}
	status := domain.StreamStatusRunning
	switch item.Kind {
	case "completed":
		status = domain.StreamStatusCompleted
	case "interrupted":
		status = domain.StreamStatusInterrupted
	}
	title := item.AgentPath
	if title == "" {
		title = "Subagent"
	}
	s.registerSubagentStream(ctx, item.AgentThreadID, parentStreamID, item.ID, title, derefStr(item.Model), status)
}

func classifyCommandCategory(actions []commandActionWire) domain.ToolCallCategory {
	if len(actions) == 1 {
		switch actions[0].Type {
		case "read", "listFiles":
			return domain.ToolCallCategoryRead
		case "search":
			return domain.ToolCallCategorySearch
		}
	}
	return domain.ToolCallCategoryBash
}

func mapToolStatus(status string, completed bool) domain.ToolCallStatus {
	switch status {
	case "failed", "declined", "interrupted":
		return domain.ToolCallStatusFailed
	case "completed":
		return domain.ToolCallStatusCompleted
	case "inProgress":
		return domain.ToolCallStatusRunning
	default:
		if completed {
			return domain.ToolCallStatusCompleted
		}
		return domain.ToolCallStatusRunning
	}
}

func mapSubagentStatus(status string) domain.StreamStatus {
	switch status {
	case "pendingInit", "running":
		return domain.StreamStatusRunning
	case "completed":
		return domain.StreamStatusCompleted
	case "interrupted", "shutdown":
		return domain.StreamStatusInterrupted
	case "errored", "failed", "notFound":
		return domain.StreamStatusFailed
	default:
		return ""
	}
}

func marshalCompact(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(raw)
}
