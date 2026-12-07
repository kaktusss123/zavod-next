package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

const (
	maxToolOutputBytes         = 128 * 1024
	secretQuestionRejectionMsg = "secret Codex questions require a protected input surface"
)

var errAmbiguousServerRequestID = errors.New("ambiguous active JSON-RPC server request id")

func (s *Session) handleNotification(method string, params json.RawMessage) {
	ctx := context.Background()

	switch method {
	case "thread/started":
		s.onThreadStarted(ctx, params)
	case "thread/settings/updated":
		s.onThreadSettingsUpdated(params)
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
		s.onErrorNotification(params)
	}
}

func (s *Session) handleServerRequest(req transport.IncomingRequest) {
	ctx := context.Background()

	s.eventMu.Lock()
	if s.dialogsClosed {
		s.eventMu.Unlock()
		return
	}
	if _, occupied := s.pendingByRPCID[req.IDKey]; occupied {
		canceled := s.abortPendingDialogsLocked()
		s.eventMu.Unlock()
		s.triggerBackgroundClose(errAmbiguousServerRequestID)
		if s.sink != nil {
			for _, id := range canceled {
				_ = s.sink.OnDialogCancel(ctx, id)
			}
		}
		return
	}
	s.eventMu.Unlock()

	var hint serverRequestThreadHint
	_ = json.Unmarshal(req.Params, &hint)
	streamID := s.streamIDForThread(hint.ThreadID)

	if req.Method == "item/tool/requestUserInput" && hasSecretUserInputQuestion(req.Params) {
		if err := s.sendSecretInputRejection(req.RawID); err != nil {
			s.triggerBackgroundClose(fmt.Errorf("reject secret user input request: %w", err))
			return
		}
		s.emitEvent(ctx, streamID, hint.TurnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage,
			Role: "system",
			Text: secretQuestionRejectionMsg,
		})
		return
	}

	kind, schema, payload := s.buildDialogSpec(req.Method, req.Params, streamID)
	if kind == "" {
		if err := s.sendMethodNotFound(req); err != nil {
			s.triggerBackgroundClose(fmt.Errorf("reject unsupported server request %s: %w", req.Method, err))
		}
		return
	}
	if req.Method == mcpElicitationMethod {
		var params map[string]any
		_ = json.Unmarshal(payload, &params)
		if err := domain.ValidateMCPElicitationRequest(params); err != nil {
			if refusalErr := s.sendNativeDialogRefusal(req, err); refusalErr != nil {
				s.triggerBackgroundClose(fmt.Errorf("reject unsupported MCP elicitation: %w", refusalErr))
			}
			return
		}
	}
	dialogID := uuid.NewString()

	s.eventMu.Lock()
	if s.dialogsClosed {
		s.eventMu.Unlock()
		return
	}
	s.pendingDialogs[dialogID] = pendingDialog{
		rawID:  append(json.RawMessage(nil), req.RawID...),
		idKey:  req.IDKey,
		method: req.Method,
		params: append(json.RawMessage(nil), payload...),
	}
	s.pendingByRPCID[req.IDKey] = dialogID
	s.eventMu.Unlock()

	if s.sink != nil {
		if err := s.sink.OnDialogOpen(ctx, domain.Dialog{
			RequestID:   dialogID,
			SessionID:   s.spec.SessionID,
			StreamID:    streamID,
			Kind:        kind,
			SchemaJSON:  schema,
			PayloadJSON: payload,
			State:       domain.DialogStatePending,
			CreatedAt:   time.Now().UTC(),
		}); err != nil {
			s.eventMu.Lock()
			s.removePendingDialogLocked(dialogID, req.IDKey)
			s.eventMu.Unlock()

			if refusalErr := s.sendNativeDialogRefusal(req, err); refusalErr != nil {
				s.triggerBackgroundClose(fmt.Errorf("dialog %s open failed (%w) and native refusal failed (%w)", req.Method, err, refusalErr))
			}
		}
	}
}

func (s *Session) dialogResponseTimeout() time.Duration {
	if s.cfg.InterruptTimeout > 0 {
		return s.cfg.InterruptTimeout
	}
	return 2 * time.Second
}

func (s *Session) sendSecretInputRejection(rawID json.RawMessage) error {
	tr := s.tr.Load()
	if tr == nil {
		return transport.ErrTransportClosed
	}
	respCtx, cancel := context.WithTimeout(context.Background(), s.dialogResponseTimeout())
	defer cancel()
	_, err := tr.RespondError(respCtx, rawID, -32000, secretQuestionRejectionMsg, nil)
	return err
}

func (s *Session) sendMethodNotFound(req transport.IncomingRequest) error {
	tr := s.tr.Load()
	if tr == nil {
		return transport.ErrTransportClosed
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.dialogResponseTimeout())
	defer cancel()
	_, err := tr.RespondError(ctx, req.RawID, -32601, "Method not found", nil)
	return err
}

func (s *Session) sendNativeDialogRefusal(req transport.IncomingRequest, openErr error) error {
	tr := s.tr.Load()
	if tr == nil {
		return transport.ErrTransportClosed
	}
	respCtx, cancel := context.WithTimeout(context.Background(), s.dialogResponseTimeout())
	defer cancel()

	var err error
	switch req.Method {
	case mcpElicitationMethod:
		_, err = tr.Respond(respCtx, req.RawID, map[string]any{"action": "decline"}, nil)
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		raw := req.Params
		if len(raw) == 0 {
			raw = json.RawMessage(`{}`)
		}
		_, allowed, _ := parseApprovalPayload(raw)
		for _, decision := range []string{"decline", "cancel"} {
			if _, matchErr := matchApprovalDecision(decision, allowed); matchErr == nil {
				_, err := tr.Respond(respCtx, req.RawID, map[string]any{"decision": decision}, nil)
				return err
			}
		}
		_, err = tr.RespondError(respCtx, req.RawID, -32000, "Unable to open command approval dialog", nil)
	case "execCommandApproval", "applyPatchApproval":
		_, err = tr.Respond(respCtx, req.RawID, map[string]any{"decision": "abort"}, nil)
	case "item/permissions/requestApproval":
		_, err = tr.Respond(respCtx, req.RawID, map[string]any{
			"permissions": map[string]any{},
			"scope":       "turn",
		}, nil)
	default:
		_, err = tr.RespondError(respCtx, req.RawID, -32000, fmt.Sprintf("unable to open dialog %s: %v", req.Method, openErr), nil)
	}
	return err
}

func (s *Session) triggerBackgroundClose(reason error) {
	if reason != nil {
		s.metaMu.Lock()
		if s.closeReasonErr == nil {
			s.closeReasonErr = reason
		}
		s.metaMu.Unlock()
	}
	s.signalClosing()
	go func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), s.cfg.CloseGrace+time.Second)
		defer cancel()
		_ = s.Close(closeCtx)
	}()
}

func (s *Session) handleProcessExit(err error) {
	// Close closeCh under turnMu so no new outcomeWG.Add can race with Wait,
	// then release turnMu before waiting for in-flight turn/start or turn/steer
	// resolution (including its sink calls) to finish before OnProcessExit.
	s.turnMu.Lock()
	s.signalClosing()
	s.turnMu.Unlock()
	s.outcomeWG.Wait()

	s.turnMu.Lock()
	turnErr := s.activeTurnError
	var turnID string
	if s.activeTurn != nil && s.activeTurn.nativeID != "" {
		turnID = s.activeTurn.localTurnID
	}
	s.clearTurnLocked()
	s.turnMu.Unlock()

	s.metaMu.RLock()
	closeReason := s.closeReasonErr
	s.metaMu.RUnlock()
	if closeReason != nil {
		if err == nil {
			err = closeReason
		} else {
			err = fmt.Errorf("%w: %w", closeReason, err)
		}
	}
	if turnErr != nil && turnID != "" {
		err = &domain.DriverTurnExitError{
			TurnID:       turnID,
			ErrorCode:    extractCodexErrorCode(turnErr.CodexErrorInfo),
			ErrorMessage: turnErr.Message,
			Cause:        err,
		}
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

	childModel := derefStr(n.Thread.Model)
	parentStreamID := s.streamIDForThread(*n.Thread.ParentThreadID)
	s.registerSubagentStream(ctx, n.Thread.ID, parentStreamID, "", pickThreadTitle(n.Thread), childModel, domain.StreamStatusRunning)
	s.seedObservedThreadModel(n.Thread.ID, childModel)
}

func (s *Session) onTurnStarted(ctx context.Context, params json.RawMessage) {
	var n turnNotification
	if err := json.Unmarshal(params, &n); err != nil || n.Turn.ID == "" {
		return
	}
	streamID := s.streamIDForThread(n.ThreadID)
	var runtimeSettings *domain.RuntimeSettings
	if streamID == "root" {
		if n.ThreadID != s.NativeSessionID() {
			return
		}
		sent, ok := s.onRootTurnStarted(n.Turn.ID)
		if !ok {
			return
		}
		runtimeSettings = s.rootRuntimeSettings(sent)
	} else {
		runtimeSettings = s.childRuntimeSettings(n.ThreadID)
	}
	s.emitTurn(ctx, streamID, n.Turn.ID, domain.TurnEventPayload{
		Kind:            domain.StreamEventKindTurn,
		Status:          domain.TurnStatusStarted,
		RuntimeSettings: runtimeSettings,
	})
}

func (s *Session) onTurnCompleted(ctx context.Context, params json.RawMessage) {
	var n turnNotification
	if err := json.Unmarshal(params, &n); err != nil || n.Turn.ID == "" {
		return
	}
	status := mapTurnStatus(n.Turn.Status)
	if status == "" {
		return
	}
	streamID := s.streamIDForThread(n.ThreadID)
	var turnErr *turnErrorWire
	var runtimeSettings *domain.RuntimeSettings
	if streamID == "root" {
		if n.ThreadID == "" || n.ThreadID != s.NativeSessionID() {
			return
		}
		var sent *domain.ExecutionSettings
		var matched bool
		turnErr, sent, matched = s.onRootTurnCompleted(n.Turn.ID)
		if !matched {
			return
		}
		runtimeSettings = s.rootRuntimeSettings(sent)
	} else {
		s.eventMu.Lock()
		if pending, ok := s.childTurnErrors[streamID]; ok && pending.turnID == n.Turn.ID {
			turnErr = &pending.err
			delete(s.childTurnErrors, streamID)
		}
		s.eventMu.Unlock()
		runtimeSettings = s.childRuntimeSettings(n.ThreadID)
	}

	payload := domain.TurnEventPayload{
		Kind:            domain.StreamEventKindTurn,
		Status:          status,
		Usage:           s.takeTurnUsage(n.Turn.ID),
		RuntimeSettings: runtimeSettings,
	}
	if n.Turn.Error != nil {
		payload.ErrorMessage = n.Turn.Error.Message
		payload.ErrorCode = extractCodexErrorCode(n.Turn.Error.CodexErrorInfo)
	}
	if status == domain.TurnStatusFailed && turnErr != nil {
		if payload.ErrorMessage == "" {
			payload.ErrorMessage = turnErr.Message
		}
		if payload.ErrorCode == "" {
			payload.ErrorCode = extractCodexErrorCode(turnErr.CodexErrorInfo)
		}
	}

	s.emitTurn(ctx, streamID, n.Turn.ID, payload)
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
	reqIDKey, ok := transport.NormalizeIDKey(n.RequestID)
	if !ok {
		return
	}

	s.eventMu.Lock()
	dialogID, hasMapping := s.pendingByRPCID[reqIDKey]
	stillPending := false
	if hasMapping {
		if _, exists := s.pendingDialogs[dialogID]; exists {
			stillPending = true
		}
		s.removePendingDialogLocked(dialogID, reqIDKey)
	}
	s.eventMu.Unlock()

	if stillPending && s.sink != nil {
		_ = s.sink.OnDialogCancel(ctx, dialogID)
	}
}

func (s *Session) onErrorNotification(params json.RawMessage) {
	var n errorNotification
	if err := json.Unmarshal(params, &n); err != nil || n.WillRetry || n.ThreadID == "" || n.TurnID == "" {
		return
	}
	// A non-retrying error provides diagnostics while the turn still owns its slot.
	streamID := s.streamIDForThread(n.ThreadID)
	if streamID == "root" {
		if n.ThreadID != s.NativeSessionID() {
			return
		}
		s.turnMu.Lock()
		if s.activeTurn != nil && s.activeTurn.nativeID == n.TurnID {
			s.activeTurnError = &n.Error
		}
		s.turnMu.Unlock()
		return
	}
	s.eventMu.Lock()
	s.childTurnErrors[streamID] = childTurnError{turnID: n.TurnID, err: n.Error}
	s.eventMu.Unlock()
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
	now := time.Now().UTC()
	s.eventMu.Lock()
	s.streamByThread[childThreadID] = childThreadID
	stream, exists := s.subagentStreams[childThreadID]
	if !exists {
		if title == "" {
			title = "Subagent"
		}
		stream = domain.Stream{
			ID:             childThreadID,
			SessionID:      s.spec.SessionID,
			ParentStreamID: parentStreamID,
			Role:           domain.StreamRoleSubagent,
			Title:          title,
			Harness:        HarnessName,
			ModelID:        modelID,
			Status:         domain.StreamStatusRunning,
			StartedAt:      now,
		}
	}
	// The first spawning item establishes the X-Ray parent link. Wait,
	// close and subsequent calls can report status without relinking it.
	if stream.ParentToolCallID == "" && parentToolCallID != "" {
		stream.ParentToolCallID = parentToolCallID
		stream.ParentStreamID = parentStreamID
		if title != "" {
			stream.Title = title
		}
	}
	if stream.ModelID == "" {
		stream.ModelID = modelID
	}
	// A spawn receipt can establish the parent link after a child has finished.
	// An absent status leaves the last observed status and finish time intact.
	setSubagentStatus(&stream, status, now)
	s.subagentStreams[childThreadID] = stream
	s.eventMu.Unlock()

	if s.sink != nil {
		_ = s.sink.OnStreamUpsert(ctx, stream)
	}
}

func setSubagentStatus(stream *domain.Stream, status domain.StreamStatus, at time.Time) {
	if status == "" || stream.Status == status {
		return
	}
	stream.Status = status
	stream.FinishedAt = &at
	if status == domain.StreamStatusRunning {
		stream.FinishedAt = nil
	}
}

func (s *Session) emitTurn(ctx context.Context, streamID, turnID string, payload domain.TurnEventPayload) {
	at := s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindTurn, payload)
	if streamID == "root" || at.IsZero() {
		return
	}
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	if stream, exists := s.subagentStreams[streamID]; exists {
		setSubagentStatus(&stream, payload.Status.SubagentStreamStatus(), at)
		s.subagentStreams[streamID] = stream
	}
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

func (s *Session) emitEvent(ctx context.Context, streamID, turnID string, kind domain.StreamEventKind, payload any) time.Time {
	if s.sink == nil {
		return time.Time{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return time.Time{}
	}
	at := time.Now().UTC()
	if err := s.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID:    streamID,
		TurnID:      s.canonicalTurnID(turnID),
		Kind:        kind,
		PayloadJSON: raw,
		CreatedAt:   at,
	}); err != nil {
		return time.Time{}
	}
	return at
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
		return ""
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
