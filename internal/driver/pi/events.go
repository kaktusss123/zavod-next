package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type piEvent struct {
	AssistantEvent assistantEvent  `json:"assistantMessageEvent"`
	Message        messageWire     `json:"message"`
	Messages       []messageWire   `json:"messages"`
	WillRetry      *bool           `json:"willRetry"`
	Aborted        bool            `json:"aborted"`
	StopReason     string          `json:"stopReason"`
	ErrorMessage   string          `json:"errorMessage"`
	ToolCallID     string          `json:"toolCallId"`
	ToolName       string          `json:"toolName"`
	Args           json.RawMessage `json:"args"`
	PartialResult  json.RawMessage `json:"partialResult"`
	Result         json.RawMessage `json:"result"`
	IsError        bool            `json:"isError"`
}

type assistantEvent struct {
	Type         string `json:"type"`
	ContentIndex int    `json:"contentIndex"`
	Delta        string `json:"delta"`
	Content      string `json:"content"`
}

type messageWire struct {
	Role         string     `json:"role"`
	StopReason   string     `json:"stopReason"`
	ErrorMessage string     `json:"errorMessage"`
	Usage        *usageWire `json:"usage"`
}

type messageBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	Thinking string `json:"thinking"`
}

type assistantMessage struct {
	messageWire
	Provider      optionalString `json:"provider"`
	Model         optionalString `json:"model"`
	ThinkingLevel optionalString `json:"thinkingLevel"`
	ResponseID    optionalString `json:"responseId"`
	Content       []messageBlock `json:"content"`
}

type usageCostWire struct {
	Total             *float64 `json:"total"`
	TotalFromProvider *bool    `json:"totalFromProvider"`
}

type usageWire struct {
	Input       *int64         `json:"input"`
	Output      *int64         `json:"output"`
	CacheRead   *int64         `json:"cacheRead"`
	CacheWrite  *int64         `json:"cacheWrite"`
	TotalTokens *int64         `json:"totalTokens"`
	Cost        *usageCostWire `json:"cost"`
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

func (u *usageWire) accumulate(usage **domain.TokenUsage) {
	if u == nil {
		return
	}
	hasCost := u.Cost != nil && u.Cost.Total != nil && *u.Cost.Total >= 0
	if u.Input == nil && u.Output == nil && u.CacheRead == nil && u.CacheWrite == nil && u.TotalTokens == nil && !hasCost {
		return
	}
	if *usage == nil {
		*usage = &domain.TokenUsage{}
	}
	if u.Input != nil && *u.Input >= 0 {
		(*usage).InputTokens += *u.Input
	}
	if u.Output != nil && *u.Output >= 0 {
		(*usage).OutputTokens += *u.Output
	}
	addOptInt64(&(*usage).CacheReadTokens, u.CacheRead)
	addOptInt64(&(*usage).CacheWriteTokens, u.CacheWrite)
	addOptInt64(&(*usage).TotalTokens, u.TotalTokens)
	if hasCost {
		if (*usage).CostUSD == nil {
			c := *u.Cost.Total
			(*usage).CostUSD = &c
		} else {
			c := *(*usage).CostUSD + *u.Cost.Total
			(*usage).CostUSD = &c
		}
		if u.Cost.TotalFromProvider != nil {
			est := !*u.Cost.TotalFromProvider
			if (*usage).CostEstimated == nil || est {
				(*usage).CostEstimated = &est
			}
		}
	}
	(*usage).UsageScope = domain.TokenUsageScopeTurn
}

func (u *usageWire) contextTokens() (int64, bool) {
	if u == nil {
		return 0, false
	}
	if u.TotalTokens != nil && *u.TotalTokens > 0 {
		return *u.TotalTokens, true
	}
	var sum int64
	hasAny := false
	for _, v := range []*int64{u.Input, u.Output, u.CacheRead, u.CacheWrite} {
		if v != nil && *v >= 0 {
			sum += *v
			hasAny = true
		}
	}
	if hasAny && sum > 0 {
		return sum, true
	}
	return 0, false
}

func (t *activeTurn) recordUsage(message assistantMessage, contextLimit int64) *domain.ContextEventPayload {
	if message.Usage == nil {
		return nil
	}
	respID := strings.TrimSpace(string(message.ResponseID))
	if respID != "" {
		if t.seenUsageResponseIDs == nil {
			t.seenUsageResponseIDs = make(map[string]struct{})
		}
		if _, dup := t.seenUsageResponseIDs[respID]; dup {
			return nil
		}
		t.seenUsageResponseIDs[respID] = struct{}{}
	} else if t.messageUsageRecorded {
		return nil
	}
	t.messageUsageRecorded = true
	message.Usage.accumulate(&t.usage)
	if contextLimit <= 0 || message.StopReason == "aborted" || message.StopReason == "error" {
		return nil
	}
	ctxUsed, ok := message.Usage.contextTokens()
	if !ok {
		return nil
	}
	if t.usage == nil {
		t.usage = &domain.TokenUsage{}
	}
	used := ctxUsed
	limit := contextLimit
	t.usage.ContextUsed = &used
	t.usage.ContextLimit = &limit
	if t.hasEmittedCtx && t.lastContextUsed == used && t.lastContextLimit == limit {
		return nil
	}
	t.hasEmittedCtx = true
	t.lastContextUsed = used
	t.lastContextLimit = limit
	return &domain.ContextEventPayload{
		Kind:         domain.StreamEventKindContext,
		ContextUsed:  used,
		ContextLimit: limit,
	}
}

type turnResult struct {
	aborted    bool
	stopReason string
	message    string
}

func (r turnResult) update(stopReason, message string) turnResult {
	if stopReason != "" {
		r.stopReason = stopReason
	}
	if message != "" {
		r.message = message
	}
	return r
}

func (r turnResult) payload() domain.TurnEventPayload {
	payload := domain.TurnEventPayload{
		Kind:              domain.StreamEventKindTurn,
		OutcomeConfidence: domain.TurnOutcomeConfidenceConfirmed,
	}
	switch {
	case r.aborted || r.stopReason == "aborted" || r.stopReason == "cancelled" || r.stopReason == "canceled":
		payload.Status = domain.TurnStatusInterrupted
	case r.stopReason == "error" || r.message != "":
		payload.Status = domain.TurnStatusFailed
		payload.ErrorCode = "pi_turn_failed"
		payload.ErrorMessage, _ = clip(r.message, 8*1024)
		if payload.ErrorMessage == "" {
			payload.ErrorMessage = "Pi reported a failed turn"
		}
	case r.stopReason == "length":
		payload.Status = domain.TurnStatusFailed
		payload.ErrorCode = "pi_turn_stopped"
		payload.ErrorMessage = "Pi reached the model output limit"
	default:
		payload.Status = domain.TurnStatusCompleted
	}
	return payload
}

type messageState struct {
	textIndex   int
	textOpen    bool
	thoughtSent bool
	finished    map[int]bool
}

func analysisMessageID(turn *activeTurn) string {
	return fmt.Sprintf("analysis-%d", turn.messageSeq)
}

func (s *Session) handleEvent(kind string, raw json.RawMessage) error {
	switch kind {
	case "extension_ui_request", "extension_ui_dismiss":
		return s.handleDialogEvent(kind, raw)
	case "compaction_start", "auto_compaction_start", "compaction_end", "auto_compaction_end":
		var ce struct {
			Aborted      bool   `json:"aborted"`
			ErrorMessage string `json:"errorMessage"`
			Result       *struct {
				TokensBefore         *int64 `json:"tokensBefore"`
				TokensAfter          *int64 `json:"tokensAfter"`
				EstimatedTokensAfter *int64 `json:"estimatedTokensAfter"`
				Summary              string `json:"summary"`
			} `json:"result"`
		}
		if err := json.Unmarshal(raw, &ce); err != nil {
			return nil
		}
		payload := domain.CompactionEventPayload{Kind: domain.StreamEventKindCompaction}
		var emitCtx *domain.ContextEventPayload
		s.mu.Lock()
		turn := s.turn
		turnID := ""
		if turn != nil {
			turnID = turn.id
		}
		if strings.HasSuffix(kind, "_start") {
			payload.Phase = domain.CompactionStarted
			s.compactionTurnID = &turnID
		} else {
			if ce.Aborted || ce.ErrorMessage != "" || ce.Result == nil {
				if s.compactionTurnID == nil {
					s.mu.Unlock()
					return nil
				}
				payload.Phase = domain.CompactionCancelled
			} else {
				payload.Phase = domain.CompactionCompleted
			}
			if s.compactionTurnID != nil {
				turnID = *s.compactionTurnID
				s.compactionTurnID = nil
			}
		}
		if payload.Phase == domain.CompactionCompleted {
			payload.TokensBefore = ce.Result.TokensBefore
			payload.TokensAfter = ce.Result.TokensAfter
			payload.EstimatedTokensAfter = ce.Result.EstimatedTokensAfter
			if !domain.HasSecretMarkerJSON(raw) {
				payload.Summary = strings.TrimSpace(ce.Result.Summary)
			}
			if payload.TokensAfter != nil && *payload.TokensAfter >= 0 && s.contextLimit > 0 {
				after := *payload.TokensAfter
				limit := s.contextLimit
				if turn != nil && !turn.settling {
					if turn.usage != nil {
						turn.usage.ContextUsed = &after
						turn.usage.ContextLimit = &limit
					}
					turn.hasEmittedCtx = true
					turn.lastContextUsed = after
					turn.lastContextLimit = limit
				}
				emitCtx = &domain.ContextEventPayload{
					Kind:         domain.StreamEventKindContext,
					ContextUsed:  after,
					ContextLimit: limit,
				}
			} else if turn != nil && !turn.settling {
				if turn.usage != nil {
					turn.usage.ContextUsed = nil
					turn.usage.ContextLimit = nil
				}
				turn.hasEmittedCtx = false
			}
		}
		s.mu.Unlock()
		s.emit(turnID, domain.StreamEventKindCompaction, payload)
		if emitCtx != nil {
			s.emit(turnID, domain.StreamEventKindContext, *emitCtx)
		}
		return nil
	case "agent_start", "message_start", "message_update", "message_end",
		"tool_execution_start", "tool_execution_update", "tool_execution_end", "agent_end", "agent_settled":
	default:
		return nil
	}

	s.mu.Lock()
	turn := s.turn
	if turn == nil || turn.settling || (!turn.ref.started && kind != "agent_start") {
		s.mu.Unlock()
		return nil
	}
	first := kind == "agent_start" && !turn.ref.started
	var sent *domain.ExecutionSettings
	var sessionObs *domain.ExecutionSettings
	if first {
		turn.ref.started = true
		sent = cloneExecutionSettings(turn.sent)
		if turn.sessionObserved == nil {
			turn.sessionObserved = sessionObservedSettings(s.activeModelID, s.activeThinkingLevel)
		}
		sessionObs = cloneExecutionSettings(turn.sessionObserved)
	}
	s.mu.Unlock()

	if kind == "agent_start" {
		turn.messageUsageRecorded = false
		if first {
			rs := domain.NewLaunchRuntimeSettings(s.spec)
			if sent != nil {
				rs.Sent = sent
			}
			if sessionObs != nil {
				rs.Observed = sessionObs
				rs.Scope = domain.RuntimeSettingsScopeSession
			}
			s.emit(turn.id, domain.StreamEventKindTurn, domain.TurnEventPayload{
				Kind:            domain.StreamEventKindTurn,
				Status:          domain.TurnStatusStarted,
				RuntimeSettings: rs,
			})
		}
		return nil
	}
	var ev piEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return err
	}
	switch kind {
	case "message_start":
		switch ev.Message.Role {
		case "assistant":
			turn.primaryUserSeen = true
			turn.messageSeq++
			turn.message = messageState{finished: make(map[int]bool)}
			turn.messageUsageRecorded = false
		case "user":
			s.onUserMessageStart(turn, raw)
		}
	case "message_update":
		s.updateMessage(turn, ev.AssistantEvent)
	case "message_end":
		if ev.Message.Role == "assistant" {
			var frame struct {
				Message assistantMessage `json:"message"`
			}
			if err := json.Unmarshal(raw, &frame); err != nil {
				return err
			}
			s.endMessage(turn, frame.Message)
		}
	case "tool_execution_start", "tool_execution_update", "tool_execution_end":
		turn.primaryUserSeen = true
		s.onTool(turn, kind, ev)
	case "agent_end":
		result := turn.attempt
		for i := len(ev.Messages) - 1; i >= 0; i-- {
			if message := ev.Messages[i]; message.Role == "assistant" {
				result = result.update(message.StopReason, message.ErrorMessage)
				break
			}
		}
		result.aborted = ev.Aborted
		result = result.update(ev.StopReason, ev.ErrorMessage)
		if ev.WillRetry != nil && *ev.WillRetry {
			turn.attempt = turnResult{}
			return nil
		}
		turn.result = result
		if ev.WillRetry == nil {
			// Older RPC producers without a settlement marker end here.
			s.beginTurnFinish(turn, result)
		}
	case "agent_settled":
		result := turn.result
		if result == (turnResult{}) {
			result = turn.attempt
		}
		result.aborted = result.aborted || ev.Aborted
		s.beginTurnFinish(turn, result.update(ev.StopReason, ev.ErrorMessage))
	}
	return nil
}

func (s *Session) updateMessage(turn *activeTurn, update assistantEvent) {
	msg := &turn.message
	analysis := s.spec.Analysis != nil
	switch update.Type {
	case "thinking_start", "thinking_delta":
		if !analysis {
			s.endText(turn, "")
		}
		if update.Delta != "" {
			msg.thoughtSent = true
			s.emit(turn.id, domain.StreamEventKindThinking, domain.ThinkingEventPayload{
				Kind: domain.StreamEventKindThinking, Text: update.Delta, Delta: true,
			})
		}
	case "thinking_end":
		s.endThinking(turn, update.Content)
	case "text_start", "text_delta":
		s.endThinking(turn, "")
		if !analysis && msg.textOpen && msg.textIndex != update.ContentIndex {
			s.endText(turn, "")
		}
		msg.textIndex = update.ContentIndex
		if update.Delta != "" {
			msg.textOpen = true
			payload := domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", Text: update.Delta, Delta: true,
			}
			if analysis {
				payload.MessageID = analysisMessageID(turn)
			}
			s.emit(turn.id, domain.StreamEventKindMessage, payload)
		}
	case "text_end":
		if !analysis {
			msg.textIndex = update.ContentIndex
			s.endText(turn, update.Content)
		}
	}
}

func (s *Session) endThinking(turn *activeTurn, final string) {
	msg := &turn.message
	if msg.thoughtSent || final != "" {
		s.emit(turn.id, domain.StreamEventKindThinking, domain.ThinkingEventPayload{
			Kind: domain.StreamEventKindThinking, Text: final, Finished: true,
		})
	}
	msg.thoughtSent = false
}

func (s *Session) endText(turn *activeTurn, final string) {
	msg := &turn.message
	if !msg.textOpen && final == "" {
		return
	}
	payload := domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Text: final,
	}
	if s.spec.Analysis != nil {
		payload.MessageID = analysisMessageID(turn)
	}
	s.emit(turn.id, domain.StreamEventKindMessage, payload)
	if msg.finished == nil {
		msg.finished = make(map[int]bool)
	}
	msg.finished[msg.textIndex] = true
	msg.textOpen = false
}

func (s *Session) endMessage(turn *activeTurn, message assistantMessage) {
	msg := &turn.message
	if s.spec.Analysis != nil {
		var parts []string
		for _, block := range message.Content {
			if block.Type == "text" && strings.TrimSpace(block.Text) != "" {
				parts = append(parts, block.Text)
			}
		}
		if len(parts) > 0 {
			s.endText(turn, strings.Join(parts, "\n\n"))
		} else if msg.textOpen {
			s.endText(turn, "")
		}
		s.endThinking(turn, "")
	} else {
		if msg.textOpen {
			var final string
			if i := msg.textIndex; i >= 0 && i < len(message.Content) && message.Content[i].Type == "text" {
				final = message.Content[i].Text
			}
			s.endText(turn, final)
		}
		s.endThinking(turn, "")
		for i, block := range message.Content {
			if block.Type == "text" && !msg.finished[i] {
				msg.textIndex = i
				s.endText(turn, block.Text)
			}
		}
	}
	turn.message = messageState{}
	s.mu.Lock()
	contextLimit := s.contextLimit
	s.mu.Unlock()
	if ctxEv := turn.recordUsage(message, contextLimit); ctxEv != nil {
		s.emit(turn.id, domain.StreamEventKindContext, *ctxEv)
	}
	turn.recordObserved(message)
	turn.attempt = turnResult{stopReason: message.StopReason, message: message.ErrorMessage}
}

func (s *Session) handlePromptReply(turnRef *rpcTurn, turnID, attemptID string, reply rpcReply, detached bool) {
	if reply.Command != "prompt" || reply.Success == nil {
		return
	}
	var result turnResult
	if *reply.Success {
		s.emitDeliveryEvidence(turnID, attemptID, domain.DeliveryEvidenceAcknowledged, "")
		var data struct {
			Disposition string `json:"disposition"`
		}
		if json.Unmarshal(reply.Data, &data) != nil || data.Disposition != "handled" {
			return
		}
	} else {
		s.mu.Lock()
		started := turnRef.started
		s.mu.Unlock()
		if !started {
			s.emitDeliveryEvidence(turnID, attemptID, domain.DeliveryEvidenceRejected, "pi_command_rejected")
		}
		if !detached {
			// The caller receives the rejection and reports the input as not sent.
			return
		}
		result.stopReason = "error"
		result.message = "Pi rejected prompt"
	}

	s.mu.Lock()
	turn := s.turn
	if turn == nil || turn.ref != turnRef || turn.ref.started || turn.settling {
		s.mu.Unlock()
		return
	}
	if turn.stopping || s.closed {
		result.aborted = true
	}
	dialogs, sent, sessionObs := s.detachTurnLocked(turn)
	s.mu.Unlock()
	s.emitTurnFinish(turn, result, dialogs, sent, sessionObs)
}

func (s *Session) detachTurnLocked(turn *activeTurn) ([]*pendingDialog, *domain.ExecutionSettings, *domain.ExecutionSettings) {
	turn.settling = true
	s.turn = nil
	cancelWriters(turn)
	return s.takeDialogsLocked(), cloneExecutionSettings(turn.sent), cloneExecutionSettings(turn.sessionObserved)
}

func cloneExecutionSettings(src *domain.ExecutionSettings) *domain.ExecutionSettings {
	if src == nil {
		return nil
	}
	cp := *src
	return &cp
}

func (s *Session) finishTurn(turn *activeTurn, result turnResult) {
	s.mu.Lock()
	if s.turn != turn {
		s.mu.Unlock()
		return
	}
	dialogs, sent, sessionObs := s.detachTurnLocked(turn)
	s.mu.Unlock()

	s.emitTurnFinish(turn, result, dialogs, sent, sessionObs)
}

func (s *Session) emitTurnFinish(turn *activeTurn, result turnResult, dialogs []*pendingDialog, sent, sessionObs *domain.ExecutionSettings) {
	if s.rpc != nil {
		s.rpc.onTurnEnded(turn.ref)
	}
	ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
	defer cancel()
	s.cancelDialogs(ctx, dialogs)
	s.endThinking(turn, "")
	s.endText(turn, "")
	payload := result.payload()
	if s.spec.Analysis != nil && payload.ErrorCode == "pi_turn_failed" {
		if payload.ErrorMessage == "Analysis does not support tools." {
			payload.ErrorCode = "tools_rejected"
		} else {
			// Provider diagnostics may echo credentials or request contents.
			payload.ErrorMessage = "Pi reported a failed turn"
		}
	}
	payload.Usage = turn.usage
	rs := domain.NewLaunchRuntimeSettings(s.spec)
	if sent != nil {
		rs.Sent = sent
	}
	if turn.observed != nil {
		rs.Observed = turn.observed
		rs.Scope = domain.RuntimeSettingsScopeResponse
	} else if !turn.observedAmbiguous && sessionObs != nil {
		rs.Observed = sessionObs
		rs.Scope = domain.RuntimeSettingsScopeSession
	}
	payload.RuntimeSettings = rs
	s.emit(turn.id, domain.StreamEventKindTurn, payload)
}

func (s *Session) onTool(turn *activeTurn, kind string, ev piEvent) {
	if ev.ToolCallID == "" {
		return
	}
	payload, ok := turn.tools[ev.ToolCallID]
	if !ok {
		payload = domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: ev.ToolCallID,
			Status: domain.ToolCallStatusRunning,
		}
	}
	if kind == "tool_execution_start" && payload.StartedAt == nil {
		now := time.Now().UTC()
		payload.StartedAt = &now
	}
	if ev.ToolName != "" {
		payload.Name = ev.ToolName
		payload.Category = toolCategory(ev.ToolName)
	}
	if len(ev.Args) != 0 && !bytes.Equal(ev.Args, []byte("null")) {
		payload.RawArguments, _ = clip(string(ev.Args), 16*1024)
	}
	output := ev.PartialResult
	if kind == "tool_execution_end" {
		output = ev.Result
		payload.Status = domain.ToolCallStatusCompleted
		if ev.IsError {
			payload.Status = domain.ToolCallStatusFailed
		}
	}
	if len(output) != 0 && !bytes.Equal(output, []byte("null")) {
		payload.Output, payload.OutputTruncated = clip(string(output), 64*1024)
	}
	if kind == "tool_execution_end" {
		delete(turn.tools, ev.ToolCallID)
	} else {
		turn.tools[ev.ToolCallID] = payload
	}
	s.emit(turn.id, domain.StreamEventKindToolCall, payload)
}

func toolCategory(name string) domain.ToolCallCategory {
	switch strings.ToLower(name) {
	case "read":
		return domain.ToolCallCategoryRead
	case "write":
		return domain.ToolCallCategoryWrite
	case "edit":
		return domain.ToolCallCategoryEdit
	case "bash", "powershell":
		return domain.ToolCallCategoryBash
	case "grep", "find", "ls":
		return domain.ToolCallCategorySearch
	case "web_search", "web_fetch":
		return domain.ToolCallCategoryWeb
	default:
		return domain.ToolCallCategoryOther
	}
}

func clip(value string, limit int) (string, bool) {
	if len(value) <= limit {
		return value, false
	}
	for !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit], true
}

func (s *Session) emit(turnID string, kind domain.StreamEventKind, payload any) {
	if s.sink == nil {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		slog.Warn("Cannot encode Pi event", "kind", kind, "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
	defer cancel()
	if err := s.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: turnID, Kind: kind, PayloadJSON: raw, CreatedAt: time.Now().UTC(),
	}); err != nil {
		slog.Warn("Cannot publish Pi event", "kind", kind, "error", err)
	}
}
