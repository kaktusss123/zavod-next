package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

const maxToolOutputBytes = 128 * 1024

func (s *Session) handleNotification(method string, params json.RawMessage) {
	ctx := context.Background()

	switch method {
	case "thread/started":
		s.onThreadStarted(ctx, params)
	case "turn/started":
		s.onTurnStarted(ctx, params)
	case "turn/completed":
		s.onTurnCompleted(ctx, params)
	case "item/started":
		s.onItemNotification(ctx, params, false)
	case "item/completed":
		s.onItemNotification(ctx, params, true)
	case "item/agentMessage/delta":
		s.onAgentMessageDelta(ctx, params)
	case "item/reasoning/textDelta", "item/reasoning/summaryTextDelta":
		s.onReasoningDelta(ctx, params)
	case "item/commandExecution/outputDelta", "item/fileChange/outputDelta":
		s.onToolOutputDelta(ctx, params)
	case "thread/tokenUsage/updated":
		s.onTokenUsageUpdated(params)
	case "serverRequest/resolved":
		s.onServerRequestResolved(ctx, params)
	case "error":
		s.onErrorNotification(ctx, params)
	}
}

func (s *Session) handleServerRequest(req transport.IncomingRequest) {
	ctx := context.Background()

	var hint serverRequestThreadHint
	_ = json.Unmarshal(req.Params, &hint)
	streamID := s.streamIDForThread(hint.ThreadID)

	kind, schema := dialogKindAndSchema(req.Method)
	payload := req.Params
	if len(payload) == 0 {
		payload = json.RawMessage(`{}`)
	}

	s.eventMu.Lock()
	s.pendingDialogs[req.IDKey] = pendingDialog{
		rawID:  req.RawID,
		method: req.Method,
	}
	s.eventMu.Unlock()

	if s.sink != nil {
		_ = s.sink.OnDialogOpen(ctx, domain.Dialog{
			RequestID:   req.IDKey,
			SessionID:   s.spec.SessionID,
			StreamID:    streamID,
			Kind:        kind,
			SchemaJSON:  schema,
			PayloadJSON: payload,
			State:       domain.DialogStatePending,
			CreatedAt:   time.Now().UTC(),
		})
	}
}

func (s *Session) handleFrameError(err error) {
	if s.sink == nil || err == nil {
		return
	}
	s.emitEvent(context.Background(), "root", "", domain.StreamEventKindTurn, domain.TurnEventPayload{
		Kind:         domain.StreamEventKindTurn,
		Status:       domain.TurnStatusFailed,
		ErrorCode:    classifyWriteErrCode(err),
		ErrorMessage: err.Error(),
	})
}

func (s *Session) handleProcessExit(err error) {
	if !s.started.Load() {
		return
	}
	if s.sink != nil {
		s.sink.OnProcessExit(context.Background(), s.spec.LaunchAttemptID, err)
	}
}

func (s *Session) onThreadStarted(ctx context.Context, params json.RawMessage) {
	var n threadStartedNotification
	if err := json.Unmarshal(params, &n); err != nil || n.Thread.ID == "" {
		return
	}
	if n.Thread.ParentThreadID == nil || *n.Thread.ParentThreadID == "" {
		return
	}

	parentStreamID := s.streamIDForThread(*n.Thread.ParentThreadID)
	s.registerSubagentStream(ctx, n.Thread.ID, parentStreamID, "", pickThreadTitle(n.Thread), derefStr(n.Thread.Model), domain.StreamStatusRunning)
}

func (s *Session) onTurnStarted(ctx context.Context, params json.RawMessage) {
	var n turnNotification
	if err := json.Unmarshal(params, &n); err != nil {
		return
	}
	streamID := s.streamIDForThread(n.ThreadID)
	if streamID == "root" && n.Turn.ID != "" {
		s.onTurnIDObserved(n.Turn.ID)
	}
	s.emitEvent(ctx, streamID, n.Turn.ID, domain.StreamEventKindTurn, domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusStarted,
	})
}

func (s *Session) onTurnCompleted(ctx context.Context, params json.RawMessage) {
	var n turnNotification
	if err := json.Unmarshal(params, &n); err != nil {
		return
	}
	streamID := s.streamIDForThread(n.ThreadID)
	if streamID == "root" {
		s.onRootTurnCompleted(n.Turn.ID)
	}

	status := mapTurnStatus(n.Turn.Status)
	payload := domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: status,
		Usage:  s.takeTurnUsage(n.Turn.ID),
	}
	if n.Turn.Error != nil {
		payload.ErrorMessage = n.Turn.Error.Message
		payload.ErrorCode = extractCodexErrorCode(n.Turn.Error.CodexErrorInfo)
	}

	s.emitEvent(ctx, streamID, n.Turn.ID, domain.StreamEventKindTurn, payload)
}

func (s *Session) onAgentMessageDelta(ctx context.Context, params json.RawMessage) {
	var n deltaNotification
	if err := json.Unmarshal(params, &n); err != nil || n.Delta == "" {
		return
	}
	s.emitEvent(ctx, s.streamIDForThread(n.ThreadID), n.TurnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind:  domain.StreamEventKindMessage,
		Role:  "assistant",
		Text:  n.Delta,
		Delta: true,
	})
}

func (s *Session) onReasoningDelta(ctx context.Context, params json.RawMessage) {
	var n deltaNotification
	if err := json.Unmarshal(params, &n); err != nil || n.Delta == "" {
		return
	}
	s.emitEvent(ctx, s.streamIDForThread(n.ThreadID), n.TurnID, domain.StreamEventKindThinking, domain.ThinkingEventPayload{
		Kind:  domain.StreamEventKindThinking,
		Text:  n.Delta,
		Delta: true,
	})
}

func (s *Session) onToolOutputDelta(ctx context.Context, params json.RawMessage) {
	var n deltaNotification
	if err := json.Unmarshal(params, &n); err != nil || n.ItemID == "" {
		return
	}

	s.eventMu.Lock()
	snap, ok := s.toolCalls[n.ItemID]
	if !ok {
		snap = &toolCallSnapshot{name: "bash", category: domain.ToolCallCategoryBash}
		s.toolCalls[n.ItemID] = snap
	}
	snap.output += n.Delta
	out, truncated := truncateOutput(snap.output)
	lines := countLines(out)
	payload := domain.ToolCallEventPayload{
		Kind:            domain.StreamEventKindToolCall,
		ToolCallID:      n.ItemID,
		Name:            snap.name,
		Category:        snap.category,
		Status:          domain.ToolCallStatusRunning,
		Cwd:             snap.cwd,
		LineCount:       &lines,
		Summary:         snap.summary,
		RawArguments:    snap.rawArgs,
		Output:          out,
		OutputTruncated: truncated,
	}
	s.eventMu.Unlock()

	s.emitEvent(ctx, s.streamIDForThread(n.ThreadID), n.TurnID, domain.StreamEventKindToolCall, payload)
}

func (s *Session) onTokenUsageUpdated(params json.RawMessage) {
	var n threadTokenUsageNotification
	if err := json.Unmarshal(params, &n); err != nil || n.TurnID == "" {
		return
	}
	b := n.TokenUsage.Last
	if b.InputTokens == 0 && b.OutputTokens == 0 {
		b = n.TokenUsage.Total
	}
	s.eventMu.Lock()
	s.turnUsage[n.TurnID] = &domain.TokenUsage{
		InputTokens:      b.InputTokens,
		OutputTokens:     b.OutputTokens,
		CacheReadTokens:  b.CachedInputTokens,
		CacheWriteTokens: b.CacheWriteInputTokens,
	}
	s.eventMu.Unlock()
}

func (s *Session) onServerRequestResolved(ctx context.Context, params json.RawMessage) {
	var n serverRequestResolvedNotification
	if err := json.Unmarshal(params, &n); err != nil {
		return
	}
	reqID, ok := transport.NormalizeIDKey(n.RequestID)
	if !ok {
		return
	}

	s.eventMu.Lock()
	_, stillPending := s.pendingDialogs[reqID]
	delete(s.pendingDialogs, reqID)
	s.eventMu.Unlock()

	if stillPending && s.sink != nil {
		_ = s.sink.OnDialogCancel(ctx, reqID)
	}
}

func (s *Session) onErrorNotification(ctx context.Context, params json.RawMessage) {
	var n errorNotification
	if err := json.Unmarshal(params, &n); err != nil || n.WillRetry {
		return
	}
	s.emitEvent(ctx, s.streamIDForThread(n.ThreadID), n.TurnID, domain.StreamEventKindTurn, domain.TurnEventPayload{
		Kind:         domain.StreamEventKindTurn,
		Status:       domain.TurnStatusFailed,
		ErrorCode:    extractCodexErrorCode(n.Error.CodexErrorInfo),
		ErrorMessage: n.Error.Message,
	})
}

func (s *Session) registerSubagentStream(
	ctx context.Context,
	childThreadID string,
	parentStreamID string,
	parentToolCallID string,
	title string,
	modelID string,
	status domain.StreamStatus,
) {
	s.eventMu.Lock()
	s.streamByThread[childThreadID] = childThreadID
	s.eventMu.Unlock()

	if s.sink == nil {
		return
	}
	now := time.Now().UTC()
	var finishedAt *time.Time
	if status != domain.StreamStatusRunning {
		finishedAt = &now
	}
	if title == "" {
		title = "Subagent"
	}
	_ = s.sink.OnStreamUpsert(ctx, domain.Stream{
		ID:               childThreadID,
		SessionID:        s.spec.SessionID,
		ParentStreamID:   parentStreamID,
		ParentToolCallID: parentToolCallID,
		Role:             domain.StreamRoleSubagent,
		Title:            title,
		Harness:          HarnessName,
		ModelID:          modelID,
		Status:           status,
		StartedAt:        now,
		FinishedAt:       finishedAt,
	})
}

func (s *Session) streamIDForThread(threadID string) string {
	if threadID == "" {
		return "root"
	}
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	if id, ok := s.streamByThread[threadID]; ok {
		return id
	}
	return "root"
}

func (s *Session) takeTurnUsage(turnID string) *domain.TokenUsage {
	if turnID == "" {
		return nil
	}
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	u := s.turnUsage[turnID]
	delete(s.turnUsage, turnID)
	return u
}

func (s *Session) emitEvent(ctx context.Context, streamID, turnID string, kind domain.StreamEventKind, payload any) {
	if s.sink == nil {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_ = s.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID:    streamID,
		TurnID:      turnID,
		Kind:        kind,
		PayloadJSON: raw,
		CreatedAt:   time.Now().UTC(),
	})
}

func dialogKindAndSchema(method string) (string, json.RawMessage) {
	switch method {
	case "item/tool/requestUserInput":
		return "user_input", json.RawMessage(`{"type":"object","required":["answers"],"properties":{"answers":{"type":"object"}}}`)
	case "item/permissions/requestApproval":
		return "permissions", json.RawMessage(`{"type":"object","properties":{"permissions":{"type":"object"},"scope":{"type":"string","enum":["turn","session"]}}}`)
	default:
		return "confirm", json.RawMessage(`{"type":"object","properties":{"decision":{"type":"string","enum":["accept","acceptForSession","decline","cancel"]},"approved":{"type":"boolean"}}}`)
	}
}

func buildDialogResponse(method string, answer []byte) (any, error) {
	if len(answer) == 0 {
		return nil, fmt.Errorf("empty dialog answer")
	}
	var obj map[string]any
	if err := json.Unmarshal(answer, &obj); err != nil {
		return nil, fmt.Errorf("decode dialog answer json: %w", err)
	}

	switch method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval", "execCommandApproval", "applyPatchApproval":
		if _, ok := obj["decision"]; ok {
			return obj, nil
		}
		if approved, ok := obj["approved"].(bool); ok {
			if approved {
				return map[string]string{"decision": "accept"}, nil
			}
			return map[string]string{"decision": "decline"}, nil
		}
		return nil, fmt.Errorf("approval answer requires decision or approved field")
	default:
		return obj, nil
	}
}

func mapTurnStatus(status string) domain.TurnStatus {
	switch status {
	case "completed":
		return domain.TurnStatusCompleted
	case "interrupted":
		return domain.TurnStatusInterrupted
	case "failed":
		return domain.TurnStatusFailed
	default:
		return domain.TurnStatusCompleted
	}
}

func pickThreadTitle(th threadWire) string {
	if th.Name != nil && *th.Name != "" {
		return *th.Name
	}
	if th.AgentNickname != nil && *th.AgentNickname != "" {
		return *th.AgentNickname
	}
	if th.AgentRole != nil && *th.AgentRole != "" {
		return *th.AgentRole
	}
	if th.Preview != "" {
		return th.Preview
	}
	return "Subagent"
}

func extractCodexErrorCode(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

func truncateOutput(s string) (string, bool) {
	if len(s) <= maxToolOutputBytes {
		return s, false
	}
	return s[:maxToolOutputBytes], true
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
