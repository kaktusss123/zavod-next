package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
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
		s.onErrorNotification(params)
	}
}

func (s *Session) handleServerRequest(req transport.IncomingRequest) {
	ctx := context.Background()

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

	kind, schema, payload := buildDialogSpec(req.Method, req.Params)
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
			delete(s.pendingDialogs, dialogID)
			if s.pendingByRPCID[req.IDKey] == dialogID {
				delete(s.pendingByRPCID, req.IDKey)
			}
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
	case "item/commandExecution/requestApproval":
		var params map[string]any
		_ = json.Unmarshal(req.Params, &params)
		allowed := approvalDecisions(req.Method, params)
		for _, decision := range []string{"decline", "cancel"} {
			if _, matchErr := matchApprovalDecision(decision, allowed); matchErr == nil {
				_, err := tr.Respond(respCtx, req.RawID, map[string]any{"decision": decision}, nil)
				return err
			}
		}
		_, err = tr.RespondError(respCtx, req.RawID, -32000, "Unable to open command approval dialog", nil)
	case "item/fileChange/requestApproval":
		_, err = tr.Respond(respCtx, req.RawID, map[string]any{"decision": "decline"}, nil)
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

func hasSecretUserInputQuestion(rawParams json.RawMessage) bool {
	var req struct {
		Questions []struct {
			IsSecret bool `json:"isSecret"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(rawParams, &req); err != nil {
		return false
	}
	for _, q := range req.Questions {
		if q.IsSecret {
			return true
		}
	}
	return false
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

	parentStreamID := s.streamIDForThread(*n.Thread.ParentThreadID)
	s.registerSubagentStream(ctx, n.Thread.ID, parentStreamID, "", pickThreadTitle(n.Thread), derefStr(n.Thread.Model), domain.StreamStatusRunning)
}

func (s *Session) onTurnStarted(ctx context.Context, params json.RawMessage) {
	var n turnNotification
	if err := json.Unmarshal(params, &n); err != nil || n.Turn.ID == "" {
		return
	}
	streamID := s.streamIDForThread(n.ThreadID)
	if streamID == "root" && (n.ThreadID != s.NativeSessionID() || !s.observeTurnID(n.Turn.ID, nil)) {
		return
	}
	s.emitTurn(ctx, streamID, n.Turn.ID, domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusStarted,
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
	if streamID == "root" {
		if n.ThreadID == "" || n.ThreadID != s.NativeSessionID() {
			return
		}
		var matched bool
		turnErr, matched = s.onRootTurnCompleted(n.Turn.ID)
		if !matched {
			return
		}
	} else {
		s.eventMu.Lock()
		if pending, ok := s.childTurnErrors[streamID]; ok && pending.turnID == n.Turn.ID {
			turnErr = &pending.err
			delete(s.childTurnErrors, streamID)
		}
		s.eventMu.Unlock()
	}

	payload := domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: status,
		Usage:  s.takeTurnUsage(n.Turn.ID),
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
		delete(s.pendingByRPCID, reqIDKey)
		if _, exists := s.pendingDialogs[dialogID]; exists {
			stillPending = true
			delete(s.pendingDialogs, dialogID)
		}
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

const mcpElicitationMethod = "mcpServer/elicitation/request"

func buildDialogSpec(method string, rawParams json.RawMessage) (string, json.RawMessage, json.RawMessage) {
	payload := rawParams
	if len(payload) == 0 {
		payload = json.RawMessage(`{}`)
	}

	switch method {
	case "item/tool/requestUserInput":
		return "user_input",
			json.RawMessage(`{"type":"object","required":["answers"],"properties":{"answers":{"type":"object","additionalProperties":{"type":"object","required":["answers"],"properties":{"answers":{"type":"array","items":{"type":"string"}}}}}}}`),
			payload

	case mcpElicitationMethod:
		return domain.DialogKindMCPElicitation,
			json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"enum":["accept","decline","cancel"]},"content":{"type":"object"}}}`),
			payload

	case "item/permissions/requestApproval":
		return "permissions",
			json.RawMessage(`{"type":"object","required":["permissions","scope"],"properties":{"permissions":{"type":"object"},"scope":{"type":"string","enum":["turn","session"]}}}`),
			payload

	case "execCommandApproval", "applyPatchApproval":
		var payloadObj map[string]any
		if err := json.Unmarshal(payload, &payloadObj); err != nil || payloadObj == nil {
			payloadObj = map[string]any{}
		}
		payloadObj["availableDecisions"] = []any{
			"approved",
			"approved_for_session",
			map[string]any{"denied": map[string]any{"rejection": ""}},
			"abort",
		}
		if normalizedPayload, err := json.Marshal(payloadObj); err == nil {
			payload = normalizedPayload
		}
		schemaBytes := json.RawMessage(`{"type":"object","required":["decision"],"properties":{"decision":{"oneOf":[{"type":"string","enum":["approved","approved_for_session","abort"]},{"type":"object","required":["denied"],"additionalProperties":false,"properties":{"denied":{"type":"object","required":["rejection"],"additionalProperties":false,"properties":{"rejection":{"type":"string"}}}}}]}}}`)
		return "confirm", schemaBytes, payload

	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		var payloadObj map[string]any
		if err := json.Unmarshal(payload, &payloadObj); err != nil || payloadObj == nil {
			payloadObj = map[string]any{}
		}
		avail := approvalDecisions(method, payloadObj)
		payloadObj["availableDecisions"] = avail
		if normalizedPayload, err := json.Marshal(payloadObj); err == nil {
			payload = normalizedPayload
		}

		decisionProp := map[string]any{
			"enum": avail,
		}
		allStrings := true
		for _, item := range avail {
			if _, ok := item.(string); !ok {
				allStrings = false
				break
			}
		}
		if allStrings {
			decisionProp["type"] = "string"
		}
		schemaObj := map[string]any{
			"type":     "object",
			"required": []string{"decision"},
			"properties": map[string]any{
				"decision": decisionProp,
			},
		}
		schemaBytes, _ := json.Marshal(schemaObj)
		return "confirm", schemaBytes, payload
	default:
		return "", nil, nil
	}
}

func approvalDecisions(method string, payload map[string]any) []any {
	if method == "item/commandExecution/requestApproval" {
		if choices, ok := payload["availableDecisions"].([]any); ok {
			return choices
		}
	}
	return []any{"accept", "acceptForSession", "decline", "cancel"}
}

func buildDialogResponse(dlg pendingDialog, answer []byte) (any, error) {
	if len(answer) == 0 {
		return nil, fmt.Errorf("%w: empty dialog answer", domain.ErrBadRequest)
	}
	var obj map[string]any
	if err := json.Unmarshal(answer, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("%w: dialog answer must be a JSON object", domain.ErrBadRequest)
	}

	switch dlg.method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		decision, ok := obj["decision"]
		if !ok {
			return nil, fmt.Errorf("%w: approval answer requires decision field", domain.ErrBadRequest)
		}
		var params map[string]any
		_ = json.Unmarshal(dlg.params, &params)
		avail := approvalDecisions(dlg.method, params)
		matched, err := matchApprovalDecision(decision, avail)
		if err != nil {
			return nil, err
		}
		return map[string]any{"decision": matched}, nil

	case "execCommandApproval", "applyPatchApproval":
		decision, ok := obj["decision"]
		if !ok {
			return nil, fmt.Errorf("%w: legacy approval answer requires decision field", domain.ErrBadRequest)
		}
		matched, err := matchLegacyReviewDecision(decision)
		if err != nil {
			return nil, err
		}
		return map[string]any{"decision": matched}, nil

	case "item/permissions/requestApproval":
		perms, ok := obj["permissions"].(map[string]any)
		if !ok || perms == nil {
			return nil, fmt.Errorf("%w: permissions answer requires permissions object", domain.ErrBadRequest)
		}
		scope, ok := obj["scope"].(string)
		if !ok || (scope != "turn" && scope != "session") {
			return nil, fmt.Errorf("%w: permissions answer requires scope \"turn\" or \"session\"", domain.ErrBadRequest)
		}
		if err := validatePermissionsSubset(dlg.params, perms); err != nil {
			return nil, err
		}
		return map[string]any{
			"permissions": perms,
			"scope":       scope,
		}, nil

	case "item/tool/requestUserInput":
		return buildUserInputResponse(dlg.params, obj)

	case mcpElicitationMethod:
		var params map[string]any
		_ = json.Unmarshal(dlg.params, &params)
		if err := domain.ValidateMCPElicitationAnswer(params, obj); err != nil {
			return nil, err
		}
		return obj, nil

	default:
		return nil, fmt.Errorf("%w: unsupported dialog method %q", domain.ErrBadRequest, dlg.method)
	}
}

func matchLegacyReviewDecision(decision any) (any, error) {
	switch d := decision.(type) {
	case string:
		switch d {
		case "approved", "approved_for_session", "abort":
			return d, nil
		default:
			return nil, fmt.Errorf("%w: unsupported legacy review decision %q", domain.ErrBadRequest, d)
		}
	case map[string]any:
		if len(d) != 1 {
			return nil, fmt.Errorf("%w: unsupported legacy review decision object", domain.ErrBadRequest)
		}
		rawDenied, ok := d["denied"]
		if !ok {
			return nil, fmt.Errorf("%w: unsupported legacy review decision object", domain.ErrBadRequest)
		}
		deniedObj, ok := rawDenied.(map[string]any)
		if !ok || deniedObj == nil || len(deniedObj) != 1 {
			return nil, fmt.Errorf("%w: legacy denied decision requires object with rejection string", domain.ErrBadRequest)
		}
		rejection, ok := deniedObj["rejection"].(string)
		if !ok {
			return nil, fmt.Errorf("%w: legacy denied decision rejection must be a string", domain.ErrBadRequest)
		}
		return map[string]any{
			"denied": map[string]any{
				"rejection": rejection,
			},
		}, nil
	default:
		return nil, fmt.Errorf("%w: legacy review decision must be a string or denied object", domain.ErrBadRequest)
	}
}

func validatePermissionsSubset(reqParams json.RawMessage, granted map[string]any) error {
	if len(granted) == 0 {
		return nil
	}
	var parsedReq struct {
		Permissions map[string]any `json:"permissions"`
	}
	if err := json.Unmarshal(reqParams, &parsedReq); err != nil {
		return fmt.Errorf("%w: invalid requested permissions: %w", domain.ErrBadRequest, err)
	}
	return domain.ValidatePermissionGrant(granted, parsedReq.Permissions)
}

func isAllowedDecisionString(s string) bool {
	switch s {
	case "accept", "acceptForSession", "decline", "cancel":
		return true
	default:
		return false
	}
}

func isAllowedPolicyDecisionObject(m map[string]any) bool {
	if len(m) != 1 {
		return false
	}
	if v, ok := m["acceptWithExecpolicyAmendment"]; ok {
		sub, isObj := v.(map[string]any)
		return isObj && sub != nil
	}
	if v, ok := m["applyNetworkPolicyAmendment"]; ok {
		sub, isObj := v.(map[string]any)
		return isObj && sub != nil
	}
	return false
}

func matchApprovalDecision(decision any, available []any) (any, error) {
	switch d := decision.(type) {
	case string:
		if !isAllowedDecisionString(d) {
			return nil, fmt.Errorf("%w: unsupported approval decision %q", domain.ErrBadRequest, d)
		}
		for _, candidate := range available {
			if cs, ok := candidate.(string); ok && cs == d {
				return cs, nil
			}
		}
		return nil, fmt.Errorf("%w: decision %q is not in availableDecisions", domain.ErrBadRequest, d)

	case map[string]any:
		if !isAllowedPolicyDecisionObject(d) {
			return nil, fmt.Errorf("%w: unsupported policy decision object", domain.ErrBadRequest)
		}
		for _, candidate := range available {
			if cm, ok := candidate.(map[string]any); ok && reflect.DeepEqual(d, cm) {
				return cm, nil
			}
		}
		return nil, fmt.Errorf("%w: policy decision is not in availableDecisions", domain.ErrBadRequest)

	default:
		return nil, fmt.Errorf("%w: approval decision must be a string or policy object", domain.ErrBadRequest)
	}
}

func buildUserInputResponse(reqParams json.RawMessage, obj map[string]any) (any, error) {
	var payload map[string]any
	if err := json.Unmarshal(reqParams, &payload); err != nil {
		return nil, fmt.Errorf("%w: invalid question payload: %w", domain.ErrBadRequest, err)
	}
	normalized, err := domain.NormalizeQuestionAnswers(payload, obj)
	if err != nil {
		return nil, err
	}
	return map[string]any{"answers": normalized}, nil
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
