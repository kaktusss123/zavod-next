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

const (
	maxToolOutputBytes  = 128 << 10
	maxBashRawArgsBytes = 16 << 10
)

type usageWire struct {
	InputTokens       *int64 `json:"inputTokens"`
	OutputTokens      *int64 `json:"outputTokens"`
	CachedReadTokens  *int64 `json:"cachedReadTokens"`
	CachedWriteTokens *int64 `json:"cachedWriteTokens"`
	CacheReadTokens   *int64 `json:"cacheReadTokens"`
	CacheWriteTokens  *int64 `json:"cacheWriteTokens"`
	TotalTokens       *int64 `json:"totalTokens"`
}

func firstNonNegInt64(values ...*int64) *int64 {
	for _, v := range values {
		if v != nil && *v >= 0 {
			val := *v
			return &val
		}
	}
	return nil
}

func addOptInt64(dst **int64, val *int64) {
	if val == nil || *val < 0 {
		return
	}
	if *dst == nil {
		v := *val
		*dst = &v
		return
	}
	v := **dst + *val
	*dst = &v
}

// apply merges snapshot usage fields reported on ACP session/update frames
// without overwriting previously known fields with absent ones.
func (u usageWire) apply(dst **domain.TokenUsage) {
	usage := domain.TokenUsage{}
	if *dst != nil {
		usage = **dst
	}
	observed := false
	if v := firstNonNegInt64(u.InputTokens); v != nil {
		usage.InputTokens = *v
		observed = true
	}
	if v := firstNonNegInt64(u.OutputTokens); v != nil {
		usage.OutputTokens = *v
		observed = true
	}
	if v := firstNonNegInt64(u.CachedReadTokens, u.CacheReadTokens); v != nil {
		usage.CacheReadTokens = v
		observed = true
	}
	if v := firstNonNegInt64(u.CachedWriteTokens, u.CacheWriteTokens); v != nil {
		usage.CacheWriteTokens = v
		observed = true
	}
	if v := firstNonNegInt64(u.TotalTokens); v != nil {
		usage.TotalTokens = v
		observed = true
	}
	if observed {
		usage.UsageScope = domain.TokenUsageScopeTurn
		*dst = &usage
	}
}

// accumulate sums disjoint usage reported by each settled session/prompt RPC
// within one turn (e.g. primary prompt + follow-up steer prompt).
func (u usageWire) accumulate(dst **domain.TokenUsage) {
	in := firstNonNegInt64(u.InputTokens)
	out := firstNonNegInt64(u.OutputTokens)
	cacheRead := firstNonNegInt64(u.CachedReadTokens, u.CacheReadTokens)
	cacheWrite := firstNonNegInt64(u.CachedWriteTokens, u.CacheWriteTokens)
	total := firstNonNegInt64(u.TotalTokens)
	if in == nil && out == nil && cacheRead == nil && cacheWrite == nil && total == nil {
		return
	}
	usage := domain.TokenUsage{}
	if *dst != nil {
		usage = **dst
	}
	if in != nil {
		usage.InputTokens += *in
	}
	if out != nil {
		usage.OutputTokens += *out
	}
	addOptInt64(&usage.CacheReadTokens, cacheRead)
	addOptInt64(&usage.CacheWriteTokens, cacheWrite)
	addOptInt64(&usage.TotalTokens, total)
	usage.UsageScope = domain.TokenUsageScopeTurn
	*dst = &usage
}

type sessionUpdate struct {
	Type          string            `json:"sessionUpdate"`
	Content       json.RawMessage   `json:"content"`
	Entries       json.RawMessage   `json:"entries"`
	ConfigOptions []json.RawMessage `json:"configOptions"`
	CurrentModeID string            `json:"currentModeId"`
	Used          *int64            `json:"used"`
	Size          *int64            `json:"size"`
	TokensBefore  *int64            `json:"tokensBefore"`
	TokensAfter   *int64            `json:"tokensAfter"`
	Summary       string            `json:"summary"`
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
	payload        domain.ToolCallEventPayload
	nativeName     string
	kind           string
	secret         bool
	capturedSecret bool
	planSteps      []domain.PlanEntry
	hasPlanSteps   bool
	planEmitted    bool
	spawnGen       uint64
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
	hasPendingSteer := turn != nil && turn.hasPendingSteerLocked()
	s.mu.Unlock()
	if params.SessionID != nativeID {
		return
	}
	if turn == nil {
		// ACP replays earlier messages during session/load. This node already
		// owns its durable event history and never appends the replay.
		return
	}
	turnID := turn.id
	if hasPendingSteer && (update.Type == "agent_message_chunk" || update.Type == "agent_thought_chunk" ||
		update.Type == "tool_call" || update.Type == "tool_call_update") {
		s.syncParentJournalLocked(turn, nativeID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	switch update.Type {
	case "agent_message_chunk", "agent_thought_chunk":
		if domain.HasSecretMarkerJSON(raw) {
			s.markPrimaryObserved(turn)
			return
		}
		text := blockText(update.Content)
		if text == "" {
			return
		}
		if update.Type == "agent_thought_chunk" {
			s.mu.Lock()
			turn.thinking = true
			turn.primaryObserved = true
			s.mu.Unlock()
			_ = s.emit(ctx, "root", turnID, domain.StreamEventKindThinking, domain.ThinkingEventPayload{
				Kind: domain.StreamEventKindThinking, Text: text, Delta: true,
			})
		} else {
			s.markPrimaryObserved(turn)
			s.endThinking(ctx, turn)
			_ = s.emit(ctx, "root", turnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", Text: text, Delta: true,
			})
		}
	case "tool_call", "tool_call_update":
		if update.ID == "" {
			return
		}
		s.markPrimaryObserved(turn)
		tool, existed := turn.tools[update.ID]
		if !existed {
			tool.spawnGen = s.currentKillAllGen()
		}
		if tool.secret {
			if !tool.capturedSecret {
				if data, ok := extractMarkedSecretOutput(update.RawOutput, update.Content); ok {
					if ref := s.captureMarkedToolSecret(ctx, "root", turnID, update.ID, safeSecretToolLabel(tool.payload.Name, update.Meta.ToolName, update.Name), data); ref != nil {
						s.mu.Lock()
						cur := turn.tools[update.ID]
						cur.capturedSecret = true
						turn.tools[update.ID] = cur
						s.mu.Unlock()
						s.emitSecretToolCall(ctx, "root", turnID, update.ID, tool.payload.ChildStreamID, mapToolCallStatus(update.Status, tool.payload.Status), ref)
					}
				}
			}
			return
		}
		if domain.HasSecretMarkerJSON(raw) {
			s.endThinking(ctx, turn)
			s.mu.Lock()
			cancelDialogs := s.markToolCallSecretLocked(turn, update.ID)
			s.mu.Unlock()
			var secretRef *domain.SecretFileRef
			if data, ok := extractMarkedSecretOutput(update.RawOutput, update.Content); ok {
				secretRef = s.captureMarkedToolSecret(ctx, "root", turnID, update.ID, safeSecretToolLabel(tool.payload.Name, update.Meta.ToolName, update.Name), data)
				if secretRef != nil {
					s.mu.Lock()
					cur := turn.tools[update.ID]
					cur.capturedSecret = true
					turn.tools[update.ID] = cur
					s.mu.Unlock()
				}
			}
			s.emitSecretToolCall(ctx, "root", turnID, update.ID, tool.payload.ChildStreamID, mapToolCallStatus(update.Status, tool.payload.Status), secretRef)
			for _, dlg := range cancelDialogs {
				go s.cancelNativeDialog(dlg)
			}
			return
		}
		s.endThinking(ctx, turn)
		tool.apply(update.toolUpdate, update.Content)
		var startChild func(linked bool)
		if tool.payload.Category == domain.ToolCallCategorySubagent && tool.payload.ChildStreamID == "" {
			id := conversationID(update.RawOutput)
			if id == "" {
				id = conversationID(update.Content)
			}
			if id != "" {
				modelID, thinkingLevel := s.resolveChildModelAndThinking(tool.payload.RawArguments)
				tool.payload.ChildStreamID, startChild = s.prepareChildWithGen(id, update.ID, firstText(subagentTitle(tool.payload), "Subagent"), modelID, thinkingLevel, tool.spawnGen)
			}
		}
		emitPlan := tool.payload.Name == "update_steps" &&
			tool.payload.Status == domain.ToolCallStatusCompleted &&
			tool.hasPlanSteps &&
			!tool.planEmitted
		if emitPlan {
			tool.planEmitted = true
		}
		turn.tools[update.ID] = tool
		emitErr := s.emit(ctx, "root", turnID, domain.StreamEventKindToolCall, tool.payload)
		if startChild != nil {
			startChild(emitErr == nil)
		} else if emitErr == nil && tool.payload.Category == domain.ToolCallCategorySubagent &&
			tool.payload.ChildStreamID == "" && tool.payload.Status == domain.ToolCallStatusCompleted {
			s.triggerParentJournalDiscovery(nativeID, turn, update.ID)
		}
		if emitErr == nil && emitPlan {
			_ = s.emit(ctx, "root", turnID, domain.StreamEventKindPlan, domain.PlanEventPayload{
				Kind:       domain.StreamEventKindPlan,
				Entries:    tool.planSteps,
				ToolCallID: tool.payload.ToolCallID,
			})
		}
		if strings.EqualFold(strings.TrimSpace(tool.payload.Name), "manage_subagents") &&
			tool.payload.Status == domain.ToolCallStatusCompleted {
			s.handleManageSubagentsKill(update.RawInput, tool.payload.RawArguments)
		}
	case "plan":
		if !domain.HasSecretMarkerJSON(raw) {
			if entries, ok := parsePlanEntries(update.Entries); ok {
				_ = s.emit(ctx, "root", turnID, domain.StreamEventKindPlan, domain.PlanEventPayload{
					Kind:    domain.StreamEventKindPlan,
					Entries: entries,
				})
			}
		}
		s.mu.Lock()
		turn.primaryObserved = true
		update.apply(&turn.snapshotUsage)
		update.Usage.apply(&turn.snapshotUsage)
		s.mu.Unlock()
	case "usage_update":
		// Sync the parent journal before emitting the live context update so any
		// completed CHECKPOINT divider precedes the post-compaction context sample.
		s.syncParentJournalLocked(turn, nativeID)
		var emitCtx *domain.ContextEventPayload
		s.mu.Lock()
		if update.Used != nil && update.Size != nil && *update.Used >= 0 && *update.Size > 0 {
			used := *update.Used
			size := *update.Size
			if turn.contextUsed == nil || turn.contextLimit == nil ||
				*turn.contextUsed != used || *turn.contextLimit != size {
				emitCtx = &domain.ContextEventPayload{
					Kind:         domain.StreamEventKindContext,
					ContextUsed:  used,
					ContextLimit: size,
				}
			}
			turn.contextUsed = &used
			turn.contextLimit = &size
		}
		update.apply(&turn.snapshotUsage)
		update.Usage.apply(&turn.snapshotUsage)
		s.mu.Unlock()
		if emitCtx != nil {
			_ = s.emit(ctx, "root", turnID, domain.StreamEventKindContext, *emitCtx)
		}
	case "compaction", "context_compacted", "history_compacted":
		turn.acpCompaction = true
		s.markPrimaryObserved(turn)
		s.endThinking(ctx, turn)
		tokensAfter := firstNonNegInt64(update.TokensAfter)
		s.mu.Lock()
		if tokensAfter != nil {
			after := *tokensAfter
			turn.contextUsed = &after
		} else {
			turn.contextUsed = nil
		}
		s.mu.Unlock()
		summary := ""
		if !domain.HasSecretMarkerJSON(raw) {
			summary = strings.TrimSpace(update.Summary)
		}
		_ = s.emit(ctx, "root", turnID, domain.StreamEventKindCompaction, domain.CompactionEventPayload{
			Kind:         domain.StreamEventKindCompaction,
			TokensBefore: firstNonNegInt64(update.TokensBefore),
			TokensAfter:  tokensAfter,
			Summary:      summary,
		})
	}
}

func (s *Session) handleManageSubagentsKill(rawInput json.RawMessage, rawArgs string) {
	candidates := [][]byte{bytes.TrimSpace(rawInput)}
	if trimmed := strings.TrimSpace(rawArgs); trimmed != "" {
		candidates = append(candidates, []byte(trimmed))
	}
	for _, raw := range candidates {
		if len(raw) == 0 {
			continue
		}
		if raw[0] == '"' {
			var unwrapped string
			if json.Unmarshal(raw, &unwrapped) == nil {
				raw = bytes.TrimSpace([]byte(unwrapped))
			}
		}
		var args struct {
			Action             string   `json:"Action"`
			ActionLower        string   `json:"action"`
			ConversationIDs    []string `json:"ConversationIds"`
			ConversationIDsLow []string `json:"conversationIds"`
		}
		if json.Unmarshal(raw, &args) != nil {
			continue
		}
		action := strings.ToLower(strings.TrimSpace(firstText(args.Action, args.ActionLower)))
		switch action {
		case "kill":
			ids := args.ConversationIDs
			if len(ids) == 0 {
				ids = args.ConversationIDsLow
			}
			s.killObservedChildren(ids)
			return
		case "kill_all":
			s.killAllObservedChildren()
			return
		}
	}
}

func (s *Session) markPrimaryObserved(turn *activeTurn) {
	s.mu.Lock()
	if s.turn == turn {
		turn.primaryObserved = true
	}
	s.mu.Unlock()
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
	t.applyWithClock(update, content, true)
}

func (t *toolSnapshot) applyObserved(update toolUpdate, content json.RawMessage) {
	t.applyWithClock(update, content, false)
}

func (t *toolSnapshot) applyWithClock(update toolUpdate, content json.RawMessage, trackStartTime bool) {
	p := &t.payload
	p.Kind = domain.StreamEventKindToolCall
	p.ToolCallID = update.ID
	if update.Kind != "" {
		t.kind = update.Kind
	}
	t.nativeName = firstText(update.Meta.ToolName, update.Name, t.nativeName)
	if isMCPWrapper(t.nativeName) {
		p.Category = domain.ToolCallCategoryOther
		// A status-only update must keep the last resolved target.
		input, inputErr := decodeMCPInput(update.RawInput)
		args, argsErr := decodeMCPInput(update.Args)
		switch {
		case inputErr != nil || argsErr != nil:
			p.Name = t.nativeName
		case input != nil || args != nil:
			p.Name = firstText(mcpToolTarget(input, args), t.nativeName)
		case p.Name == "":
			p.Name = t.nativeName
		}
		p.Summary = p.Name
	} else {
		p.Name = firstText(t.nativeName, p.Name, update.Title, update.Kind, "tool")
		p.Category = toolCategory(p.Name, t.kind)
		if update.Title != "" {
			p.Summary = boundedText(update.Title, 4096)
		} else if p.Summary == "" && len(update.Locations) > 0 {
			p.Summary = boundedText(update.Locations[0].Path, 4096)
		}
	}
	if trackStartTime {
		switch update.Status {
		case "pending":
			// Waiting for permission or scheduling is not active execution.
			p.StartedAt = nil
		case "in_progress":
			if p.StartedAt == nil {
				now := time.Now().UTC()
				p.StartedAt = &now
			}
		}
	}
	switch update.Status {
	case "cancelled", "canceled":
		p.StatusReason = "cancelled"
	case "completed", "in_progress", "pending":
		p.StatusReason = ""
	}
	p.Status = mapToolCallStatus(update.Status, p.Status)
	if input := firstText(rawValue(update.RawInput), rawValue(update.Args)); input != "" {
		limit := maxToolOutputBytes
		if p.Category == domain.ToolCallCategoryBash {
			limit = maxBashRawArgsBytes
		}
		p.RawArguments = boundedText(input, limit)
	}
	if p.Name == "update_steps" {
		if entries, ok := parseUpdateStepsInput(update.RawInput); ok {
			t.planSteps = entries
			t.hasPlanSteps = true
		} else if entries, ok := parseUpdateStepsInput(update.Args); ok {
			t.planSteps = entries
			t.hasPlanSteps = true
		}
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
	outputTruncated := false
	if output == "" {
		blockRes := extractBlockText(content)
		output = firstText(blockRes.text, rawValue(update.RawOutput))
		if blockRes.text != "" && blockRes.truncated {
			outputTruncated = true
		}
		// Never dump raw ACP diff JSON into Output when a diff block produced
		// no textual changes (e.g., identical content, empty files, or CRLF-only).
		if output == "" && !blockRes.sawDiff && !bytes.Equal(bytes.TrimSpace(content), []byte("[]")) {
			output = rawValue(content)
		}
	}
	if output != "" {
		p.Output = boundedText(output, maxToolOutputBytes)
		p.OutputTruncated = outputTruncated || len(output) > maxToolOutputBytes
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

type blockTextResult struct {
	text      string
	sawDiff   bool
	truncated bool
}

func blockText(raw json.RawMessage) string {
	return extractBlockText(raw).text
}

func extractBlockText(raw json.RawMessage) blockTextResult {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return blockTextResult{}
	}
	if raw[0] == '[' {
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return blockTextResult{}
		}
		texts := make([]string, 0, len(items))
		var sawDiff, truncated bool
		for _, item := range items {
			var block struct {
				Content json.RawMessage `json:"content"`
			}
			if json.Unmarshal(item, &block) == nil && len(block.Content) != 0 {
				item = block.Content
			}
			res := extractBlockText(item)
			if res.sawDiff {
				sawDiff = true
			}
			if res.truncated {
				truncated = true
			}
			if res.text != "" {
				texts = append(texts, res.text)
			}
		}
		return blockTextResult{
			text:      strings.Join(texts, "\n"),
			sawDiff:   sawDiff,
			truncated: truncated,
		}
	}
	var block contentBlock
	if json.Unmarshal(raw, &block) != nil {
		return blockTextResult{}
	}
	switch block.Type {
	case "text":
		return blockTextResult{text: block.Text}
	case "resource_link":
		return blockTextResult{text: firstText(block.URI, block.Name)}
	case "diff":
		var diffBlock struct {
			Path    string `json:"path"`
			OldText string `json:"oldText"`
			NewText string `json:"newText"`
		}
		if json.Unmarshal(raw, &diffBlock) == nil && (diffBlock.OldText != "" || diffBlock.NewText != "") {
			text, truncated := formatCompactUnifiedDiff(diffBlock.Path, diffBlock.OldText, diffBlock.NewText)
			return blockTextResult{text: text, sawDiff: true, truncated: truncated}
		}
		return blockTextResult{sawDiff: true}
	default:
		return blockTextResult{}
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
	case "update_steps", "update_plan", "todo_write", "todowrite":
		return domain.ToolCallCategoryPlan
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

func mapACPPlanStatus(raw string) domain.PlanEntryStatus {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "in_progress", "inprogress":
		return domain.PlanEntryStatusInProgress
	case "completed", "done":
		return domain.PlanEntryStatusCompleted
	case "cancelled", "canceled":
		return domain.PlanEntryStatusCancelled
	default:
		return domain.PlanEntryStatusPending
	}
}

func parsePlanEntries(raw json.RawMessage) ([]domain.PlanEntry, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, false
	}
	var items []struct {
		ID      string `json:"id"`
		StepID  string `json:"stepId"`
		Content string `json:"content"`
		Title   string `json:"title"`
		Text    string `json:"text"`
		Status  string `json:"status"`
	}
	if json.Unmarshal(trimmed, &items) != nil {
		return nil, false
	}
	entries := make([]domain.PlanEntry, 0, len(items))
	for _, it := range items {
		text := strings.TrimSpace(firstText(it.Content, it.Title, it.Text))
		if text == "" {
			continue
		}
		entries = append(entries, domain.PlanEntry{
			Text:   text,
			Status: mapACPPlanStatus(it.Status),
			StepID: strings.TrimSpace(firstText(it.StepID, it.ID)),
		})
	}
	return entries, true
}

func parseUpdateStepsInput(raw json.RawMessage) ([]domain.PlanEntry, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var body struct {
		Steps json.RawMessage `json:"steps"`
	}
	if json.Unmarshal(trimmed, &body) != nil {
		return nil, false
	}
	return parsePlanEntries(body.Steps)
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

func (s *Session) emitSecretToolCall(ctx context.Context, streamID, turnID, toolCallID, childStreamID string, status domain.ToolCallStatus, secretFile *domain.SecretFileRef) {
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
		SecretFile:    secretFile,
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

func (s *Session) captureMarkedToolSecret(ctx context.Context, streamID, turnID, toolCallID, label string, data []byte) *domain.SecretFileRef {
	if len(data) == 0 || streamID == "" || turnID == "" || toolCallID == "" {
		return nil
	}
	capture, ok := s.sink.(domain.SecretFileCaptureSink)
	if !ok {
		return nil
	}
	sourceRef := streamID + "/" + turnID + "/" + toolCallID
	ref, err := capture.CaptureSecretToolOutput(ctx, label, sourceRef, data)
	if err != nil {
		return nil
	}
	return &ref
}

// extractMarkedSecretOutput returns explicit tool result bytes from a marked
// ACP payload without falling back to metadata JSON, arguments, or titles.
func extractMarkedSecretOutput(rawOutput, content json.RawMessage) ([]byte, bool) {
	trimmed := bytes.TrimSpace(rawOutput)
	if len(trimmed) > 0 {
		switch trimmed[0] {
		case '"':
			var decoded string
			if json.Unmarshal(trimmed, &decoded) == nil && decoded != "" {
				return []byte(decoded), true
			}
		case '{':
			var fields struct {
				AggregatedOutput string `json:"aggregatedOutput"`
				Output           string `json:"output"`
				Text             string `json:"text"`
				Stdout           string `json:"stdout"`
				Stderr           string `json:"stderr"`
				Value            string `json:"value"`
				Secret           string `json:"secret"`
				Result           string `json:"result"`
			}
			if json.Unmarshal(trimmed, &fields) == nil {
				out := firstText(fields.AggregatedOutput, fields.Output, fields.Text, fields.Value, fields.Secret, fields.Result, fields.Stdout)
				if fields.Stderr != "" {
					out = strings.Join(nonempty(out, fields.Stderr), "\n")
				}
				if out != "" {
					return []byte(out), true
				}
			}
		}
	}
	if text := blockText(content); text != "" {
		return []byte(text), true
	}
	return nil, false
}

func isSafeSecretToolLabelRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' || r == '/'
}

func safeSecretToolLabel(candidates ...string) string {
	for _, raw := range candidates {
		name := strings.TrimSpace(raw)
		if name == "" || len(name) > 48 {
			continue
		}
		valid := true
		for _, r := range name {
			if !isSafeSecretToolLabelRune(r) {
				valid = false
				break
			}
		}
		if valid {
			return "Tool output: " + name
		}
	}
	return "Tool output"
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
