package codex

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	maxToolSummaryBytes    = 4 * 1024
	maxCommandRawArgsBytes = 16 * 1024
)

func clipUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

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
	streamID, ok := s.streamIDForThread(n.ThreadID)
	if !ok {
		return
	}

	switch item.Type {
	case "agentMessage":
		if completed && item.Delivery == "async" && len(item.Questions) > 0 {
			if domain.HasSecretMarkerJSON(n.Item) {
				s.emitEvent(ctx, streamID, n.TurnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
					Kind: domain.StreamEventKindMessage, Role: "system", Text: secretQuestionRejectionMsg,
				})
				return
			}
			if streamID == "root" && s.openAsyncQuestions(ctx, n, item) {
				return
			}
		}
		if completed && item.Text != "" {
			s.emitEvent(ctx, streamID, n.TurnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
				Kind:      domain.StreamEventKindMessage,
				Role:      "assistant",
				Text:      item.Text,
				MessageID: item.ID,
				Phase:     normalizeCodexMessagePhase(item.Phase),
				Delta:     false,
			})
		}
	case "reasoning":
		if completed {
			text := strings.Join(item.Content, "\n")
			if text == "" {
				text = strings.Join(item.Summary, "\n")
			}
			s.eventMu.Lock()
			hadOpen := s.reasoningOpen[streamID]
			delete(s.reasoningOpen, streamID)
			s.eventMu.Unlock()
			if text == "" && !hadOpen {
				return
			}
			s.emitEvent(ctx, streamID, n.TurnID, domain.StreamEventKindThinking, domain.ThinkingEventPayload{
				Kind:     domain.StreamEventKindThinking,
				Text:     text,
				Delta:    false,
				Finished: true,
			})
		}
	case "commandExecution":
		s.emitCommandExecution(ctx, n.ThreadID, streamID, n.TurnID, item, completed)
	case "fileChange":
		s.emitFileChange(ctx, n.ThreadID, streamID, n.TurnID, item, completed)
	case "mcpToolCall":
		s.emitMCPToolCall(ctx, n.ThreadID, streamID, n.TurnID, item, completed)
	case "dynamicToolCall":
		s.emitDynamicToolCall(ctx, n.ThreadID, streamID, n.TurnID, item, completed)
	case "webSearch":
		s.emitWebSearch(ctx, n.ThreadID, streamID, n.TurnID, item, completed)
	case "imageView":
		s.emitImageView(ctx, n.ThreadID, streamID, n.TurnID, item, completed)
	case "collabAgentToolCall":
		s.emitCollabAgentToolCall(ctx, n.ThreadID, streamID, n.TurnID, item, completed)
	case "subAgentActivity":
		s.emitSubAgentActivity(ctx, streamID, item)
	case "contextCompaction":
		phase := domain.CompactionStarted
		if completed {
			phase = domain.CompactionCompleted
		}
		s.emitCompaction(ctx, streamID, n.ThreadID, n.TurnID, domain.CompactionEventPayload{
			Phase: phase, CompactionID: item.ID,
		})
	}
}

func itemStartedAtTime(startedAtMs *int64) *time.Time {
	if startedAtMs == nil || *startedAtMs <= 0 {
		return nil
	}
	t := time.UnixMilli(*startedAtMs).UTC()
	return &t
}

func (s *Session) resolveToolStartedAt(threadID, itemID string, startedAtMs *int64, completed bool) *time.Time {
	key := toolCallKey{threadID: threadID, itemID: itemID}
	explicit := itemStartedAtTime(startedAtMs)

	s.eventMu.Lock()
	defer s.eventMu.Unlock()

	if !completed {
		startedAt := explicit
		if startedAt == nil {
			now := time.Now().UTC()
			startedAt = &now
		}
		if snap, ok := s.toolCalls[key]; ok {
			if snap.startedAt == nil {
				snap.startedAt = cloneTimePtr(startedAt)
			}
			return cloneTimePtr(snap.startedAt)
		}
		s.toolCalls[key] = &toolCallSnapshot{startedAt: cloneTimePtr(startedAt)}
		return cloneTimePtr(startedAt)
	}

	var stored *time.Time
	if snap, ok := s.toolCalls[key]; ok {
		stored = cloneTimePtr(snap.startedAt)
		delete(s.toolCalls, key)
	}
	if explicit != nil {
		return explicit
	}
	return stored
}

func (s *Session) emitCommandExecution(ctx context.Context, threadID, streamID, turnID string, item threadItemWire, completed bool) {
	category := classifyCommandCategory(item.CommandActions)
	cwdForArgs := clipUTF8Bytes(item.Cwd, maxToolSummaryBytes)
	rawArgs := marshalCompact(map[string]any{
		"command": clipUTF8Bytes(item.Command, maxCommandRawArgsBytes),
		"cwd":     cwdForArgs,
		"actions": item.CommandActions,
	})
	if len(rawArgs) > maxCommandRawArgsBytes {
		// Drop repeated command actions and shrink command until valid JSON fits
		// strictly within maxCommandRawArgsBytes even for JSON-escape-dense input.
		for budget := min(len(item.Command), maxCommandRawArgsBytes/2); ; budget /= 2 {
			rawArgs = marshalCompact(map[string]any{
				"command": clipUTF8Bytes(item.Command, budget),
				"cwd":     cwdForArgs,
			})
			if len(rawArgs) <= maxCommandRawArgsBytes || budget == 0 {
				break
			}
		}
	}
	summary := clipUTF8Bytes(item.Command, maxToolSummaryBytes)

	output := ""
	if item.AggregatedOutput != nil {
		output = *item.AggregatedOutput
	}

	key := toolCallKey{threadID: threadID, itemID: item.ID}
	explicitStart := itemStartedAtTime(item.StartedAtMs)
	var startedAt *time.Time

	s.eventMu.Lock()
	if snap, ok := s.toolCalls[key]; ok {
		if output == "" {
			output = snap.output
		}
		startedAt = cloneTimePtr(snap.startedAt)
	}
	if !completed {
		if explicitStart != nil {
			startedAt = explicitStart
		} else if startedAt == nil {
			now := time.Now().UTC()
			startedAt = &now
		}
		s.toolCalls[key] = &toolCallSnapshot{
			name:      "bash",
			category:  category,
			cwd:       item.Cwd,
			output:    output,
			startedAt: cloneTimePtr(startedAt),
		}
	} else {
		if explicitStart != nil {
			startedAt = explicitStart
		}
		delete(s.toolCalls, key)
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
		StatusReason:    mapToolStatusReason(item.Status),
		StartedAt:       startedAt,
		Cwd:             item.Cwd,
		ExitCode:        item.ExitCode,
		LineCount:       lineCount,
		Summary:         summary,
		RawArguments:    rawArgs,
		Output:          out,
		OutputTruncated: truncated,
	})
}

func (s *Session) emitFileChange(ctx context.Context, threadID, streamID, turnID string, item threadItemWire, completed bool) {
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

	rawArgs := clipUTF8Bytes(marshalCompact(map[string]any{"changes": item.Changes}), maxToolOutputBytes)
	out, truncated := truncateOutput(strings.Join(diffs, "\n"))
	var lineCount *int
	if out != "" {
		lc := countLines(out)
		lineCount = &lc
	}

	startedAt := s.resolveToolStartedAt(threadID, item.ID, item.StartedAtMs, completed)
	s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind:            domain.StreamEventKindToolCall,
		ToolCallID:      item.ID,
		Name:            "apply_patch",
		Category:        category,
		Status:          mapToolStatus(item.Status, completed),
		StatusReason:    mapToolStatusReason(item.Status),
		StartedAt:       startedAt,
		LineCount:       lineCount,
		Summary:         clipUTF8Bytes(strings.Join(paths, ", "), maxToolSummaryBytes),
		RawArguments:    rawArgs,
		Output:          out,
		OutputTruncated: truncated,
	})
}

func (s *Session) emitMCPToolCall(ctx context.Context, threadID, streamID, turnID string, item threadItemWire, completed bool) {
	name := item.Tool
	if item.Server != "" {
		name = item.Server + "/" + item.Tool
	}
	if item.Result != nil && codexMCPResultHasSecretMarker(item.Result) {
		var secretRef *domain.SecretFileRef
		if data, ok := extractCodexMCPSecretOutput(item.Result); ok {
			secretRef = s.captureMarkedToolSecret(ctx, streamID, turnID, item.ID, name, data)
		}
		s.emitSecretToolCall(ctx, streamID, turnID, item.ID, mapToolStatus(item.Status, completed), secretRef)
		return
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

	startedAt := s.resolveToolStartedAt(threadID, item.ID, item.StartedAtMs, completed)
	s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind:            domain.StreamEventKindToolCall,
		ToolCallID:      item.ID,
		Name:            name,
		Category:        domain.ToolCallCategoryOther,
		Status:          mapToolStatus(item.Status, completed),
		StatusReason:    mapToolStatusReason(item.Status),
		StartedAt:       startedAt,
		Summary:         clipUTF8Bytes(name, maxToolSummaryBytes),
		RawArguments:    clipUTF8Bytes(string(item.Arguments), maxToolOutputBytes),
		Output:          out,
		OutputTruncated: truncated,
		Error:           errMsg,
	})
}

func (s *Session) emitDynamicToolCall(ctx context.Context, threadID, streamID, turnID string, item threadItemWire, completed bool) {
	status := mapToolStatus(item.Status, completed)
	if completed && item.Success != nil && !*item.Success {
		status = domain.ToolCallStatusFailed
	}
	if codexRawItemsHaveSecretMarker(item.ContentItems) {
		var secretRef *domain.SecretFileRef
		if data, ok := extractCodexContentItemsSecretOutput(item.ContentItems); ok {
			secretRef = s.captureMarkedToolSecret(ctx, streamID, turnID, item.ID, item.Tool, data)
		}
		s.emitSecretToolCall(ctx, streamID, turnID, item.ID, status, secretRef)
		return
	}
	out, truncated := truncateOutput(marshalCompact(item.ContentItems))

	startedAt := s.resolveToolStartedAt(threadID, item.ID, item.StartedAtMs, completed)
	s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind:            domain.StreamEventKindToolCall,
		ToolCallID:      item.ID,
		Name:            item.Tool,
		Category:        domain.ToolCallCategoryOther,
		Status:          status,
		StatusReason:    mapToolStatusReason(item.Status),
		StartedAt:       startedAt,
		Summary:         clipUTF8Bytes(item.Tool, maxToolSummaryBytes),
		RawArguments:    clipUTF8Bytes(string(item.Arguments), maxToolOutputBytes),
		Output:          out,
		OutputTruncated: truncated,
	})
}

func (s *Session) emitSecretToolCall(ctx context.Context, streamID, turnID, toolCallID string, status domain.ToolCallStatus, secretFile *domain.SecretFileRef) {
	if s.sink == nil {
		return
	}
	raw, err := json.Marshal(domain.ToolCallEventPayload{
		Kind:       domain.StreamEventKindToolCall,
		ToolCallID: toolCallID,
		Name:       "tool",
		Category:   domain.ToolCallCategoryOther,
		Status:     status,
		SecretFile: secretFile,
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

func (s *Session) captureMarkedToolSecret(ctx context.Context, streamID, turnID, toolCallID, toolName string, data []byte) *domain.SecretFileRef {
	if len(data) == 0 || streamID == "" || turnID == "" || toolCallID == "" {
		return nil
	}
	capture, ok := s.sink.(domain.SecretFileCaptureSink)
	if !ok {
		return nil
	}
	label := "Tool output"
	if safeName := safeCodexSecretToolName(toolName); safeName != "" {
		label = "Tool output: " + safeName
	}
	ref, err := capture.CaptureSecretToolOutput(ctx, label, streamID+"/"+turnID+"/"+toolCallID, data)
	if err != nil {
		return nil
	}
	return &ref
}

func isSafeCodexToolRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' || r == '/'
}

func safeCodexSecretToolName(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" || len(name) > 48 {
		return ""
	}
	for _, r := range name {
		if !isSafeCodexToolRune(r) {
			return ""
		}
	}
	return name
}

func codexMCPResultHasSecretMarker(res *mcpToolCallResultWire) bool {
	if res == nil {
		return false
	}
	if len(res.StructuredContent) > 0 && domain.HasSecretMarkerJSON(res.StructuredContent) {
		return true
	}
	return codexRawItemsHaveSecretMarker(res.Content)
}

func codexRawItemsHaveSecretMarker(items []json.RawMessage) bool {
	for _, raw := range items {
		if domain.HasSecretMarkerJSON(raw) {
			return true
		}
	}
	return false
}

func extractCodexMCPSecretOutput(res *mcpToolCallResultWire) ([]byte, bool) {
	if res == nil {
		return nil, false
	}
	if len(res.StructuredContent) > 0 {
		var fields struct {
			Text   string `json:"text"`
			Output string `json:"output"`
			Value  string `json:"value"`
			Secret string `json:"secret"`
			Result string `json:"result"`
		}
		if json.Unmarshal(res.StructuredContent, &fields) == nil {
			for _, candidate := range []string{fields.Output, fields.Text, fields.Value, fields.Secret, fields.Result} {
				if candidate != "" {
					return []byte(candidate), true
				}
			}
		}
	}
	return extractCodexContentItemsSecretOutput(res.Content)
}

func extractCodexContentItemsSecretOutput(items []json.RawMessage) ([]byte, bool) {
	parts := make([]string, 0, len(items))
	for _, raw := range items {
		var item struct {
			Type   string `json:"type"`
			Text   string `json:"text"`
			Value  string `json:"value"`
			Output string `json:"output"`
		}
		if json.Unmarshal(raw, &item) != nil {
			continue
		}
		switch {
		case item.Text != "":
			parts = append(parts, item.Text)
		case item.Output != "":
			parts = append(parts, item.Output)
		case item.Value != "":
			parts = append(parts, item.Value)
		}
	}
	if len(parts) == 0 {
		return nil, false
	}
	return []byte(strings.Join(parts, "\n")), true
}

func (s *Session) emitWebSearch(ctx context.Context, threadID, streamID, turnID string, item threadItemWire, completed bool) {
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
	startedAt := s.resolveToolStartedAt(threadID, item.ID, item.StartedAtMs, completed)
	s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind:            domain.StreamEventKindToolCall,
		ToolCallID:      item.ID,
		Name:            "web_search",
		Category:        domain.ToolCallCategoryWeb,
		Status:          status,
		StartedAt:       startedAt,
		Summary:         item.Query,
		RawArguments:    rawArgs,
		Output:          out,
		OutputTruncated: truncated,
	})
}

func (s *Session) emitImageView(ctx context.Context, threadID, streamID, turnID string, item threadItemWire, completed bool) {
	status := domain.ToolCallStatusRunning
	if completed {
		status = domain.ToolCallStatusCompleted
	}
	startedAt := s.resolveToolStartedAt(threadID, item.ID, item.StartedAtMs, completed)
	s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   item.ID,
		Name:         "image_view",
		Category:     domain.ToolCallCategoryRead,
		Status:       status,
		StartedAt:    startedAt,
		Summary:      item.Path,
		RawArguments: marshalCompact(map[string]string{"path": item.Path}),
	})
}

func (s *Session) emitCollabAgentToolCall(ctx context.Context, threadID, streamID, turnID string, item threadItemWire, completed bool) {
	rootID := s.NativeSessionID()
	isRootTarget := func(id string) bool {
		return id == "root" || (rootID != "" && id == rootID)
	}

	childStreamID := ""
	for _, receiverID := range item.ReceiverThreadIDs {
		if receiverID != "" && !isRootTarget(receiverID) {
			childStreamID = receiverID
			break
		}
	}

	title := item.Tool
	if item.Prompt != nil && *item.Prompt != "" {
		title = *item.Prompt
		if len(title) > 80 {
			title = title[:80]
		}
	}

	orderedIDs := collectCollabRecipientIDs(item.ReceiverThreadIDs, item.AgentsStates)
	var childOutcomes []domain.ChildOutcome
	if len(orderedIDs) > 0 {
		childOutcomes = make([]domain.ChildOutcome, 0, len(orderedIDs))
	}
	toolStatus := mapToolStatus(item.Status, completed)
	for _, receiverID := range orderedIDs {
		if isRootTarget(receiverID) {
			continue
		}
		state, hasState := item.AgentsStates[receiverID]
		status := mapSubagentStatus(state.Status)
		switch {
		case item.Tool == "spawnAgent" && slices.Contains(item.ReceiverThreadIDs, receiverID):
			// Failed spawn calls may name a target they did not create.
			if status == "" && toolStatus == domain.ToolCallStatusFailed {
				continue
			}
			// A spawn receipt can arrive after the child has finished.
			// New streams already default to running.
			regStatus := status
			if regStatus == domain.StreamStatusRunning {
				regStatus = ""
			}
			itemEffort := strings.TrimSpace(derefStr(item.ReasoningEffort))
			if itemEffort == "" {
				itemEffort = strings.TrimSpace(derefStr(item.Effort))
			}
			s.registerSubagentStream(ctx, receiverID, streamID, item.ID, title, derefStr(item.Model), itemEffort, regStatus)
		case status != "":
			s.registerSubagentStream(ctx, receiverID, streamID, "", "", "", "", status)
		case (item.Tool == "closeAgent" || item.Tool == "close_agent") && completed && toolStatus == domain.ToolCallStatusCompleted:
			s.interruptRunningSubagent(ctx, receiverID)
		}

		msg := ""
		if hasState && state.Message != nil && *state.Message != "" {
			msg, _ = truncateOutput(*state.Message)
		}
		childOutcomes = append(childOutcomes, domain.ChildOutcome{
			ChildStreamID: receiverID,
			Status:        status,
			Reason:        mapSubagentReason(state.Status),
			Message:       msg,
		})
	}

	rawArgs := marshalCompact(map[string]any{
		"tool":              item.Tool,
		"prompt":            item.Prompt,
		"model":             item.Model,
		"receiverThreadIds": item.ReceiverThreadIDs,
	})

	startedAt := s.resolveToolStartedAt(threadID, item.ID, item.StartedAtMs, completed)
	s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind:          domain.StreamEventKindToolCall,
		ToolCallID:    item.ID,
		Name:          item.Tool,
		Category:      domain.ToolCallCategorySubagent,
		Status:        toolStatus,
		StatusReason:  mapToolStatusReason(item.Status),
		StartedAt:     startedAt,
		Summary:       title,
		RawArguments:  rawArgs,
		ChildStreamID: childStreamID,
		ChildOutcomes: childOutcomes,
	})
}

func (s *Session) emitSubAgentActivity(ctx context.Context, parentStreamID string, item threadItemWire) {
	if item.AgentThreadID == "" || item.AgentThreadID == "root" {
		return
	}
	if rootID := s.NativeSessionID(); rootID != "" && item.AgentThreadID == rootID {
		return
	}
	var status domain.StreamStatus
	switch item.Kind {
	case "completed", "idle", "waiting":
		status = domain.StreamStatusCompleted
	case "interrupted", "shutdown", "closed", "canceled", "cancelled":
		status = domain.StreamStatusInterrupted
	case "failed", "errored", "notFound":
		status = domain.StreamStatusFailed
	case "", "started", "running", "pendingInit":
		status = domain.StreamStatusRunning
	default:
		status = ""
	}
	title := item.AgentPath
	if title == "" {
		title = "Subagent"
	}
	itemEffort := strings.TrimSpace(derefStr(item.ReasoningEffort))
	if itemEffort == "" {
		itemEffort = strings.TrimSpace(derefStr(item.Effort))
	}
	s.registerSubagentStream(ctx, item.AgentThreadID, parentStreamID, item.ID, title, derefStr(item.Model), itemEffort, status)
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

func collectCollabRecipientIDs(receiverIDs []string, states map[string]collabAgentStateWire) []string {
	seen := make(map[string]struct{}, len(receiverIDs)+len(states))
	out := make([]string, 0, len(receiverIDs)+len(states))
	for _, id := range receiverIDs {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(states) > 0 {
		extras := make([]string, 0, len(states))
		for id := range states {
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			extras = append(extras, id)
		}
		slices.Sort(extras)
		out = append(out, extras...)
	}
	return out
}

func normalizeCodexMessagePhase(phase string) domain.MessagePhase {
	switch phase {
	case "commentary":
		return domain.MessagePhaseCommentary
	case "final_answer":
		return domain.MessagePhaseFinalAnswer
	default:
		return ""
	}
}

func mapToolStatusReason(status string) string {
	switch status {
	case "declined":
		return "declined"
	case "interrupted":
		return "interrupted"
	default:
		return ""
	}
}

func mapSubagentReason(status string) string {
	switch status {
	case "notFound":
		return "not_found"
	case "shutdown":
		return "shutdown"
	case "errored":
		return "errored"
	default:
		return ""
	}
}

func mapSubagentStatus(status string) domain.StreamStatus {
	switch status {
	case "pendingInit", "running":
		return domain.StreamStatusRunning
	case "completed", "idle":
		return domain.StreamStatusCompleted
	case "interrupted", "shutdown", "closed", "canceled", "cancelled":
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
