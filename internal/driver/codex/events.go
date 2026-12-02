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
		s.onErrorNotification(ctx, params)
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

	dialogID := uuid.NewString()
	kind, schema, payload := buildDialogSpec(req.Method, req.Params)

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

func (s *Session) sendNativeDialogRefusal(req transport.IncomingRequest, openErr error) error {
	tr := s.tr.Load()
	if tr == nil {
		return transport.ErrTransportClosed
	}
	respCtx, cancel := context.WithTimeout(context.Background(), s.dialogResponseTimeout())
	defer cancel()

	var err error
	switch req.Method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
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
		TurnID:      s.canonicalTurnID(turnID),
		Kind:        kind,
		PayloadJSON: raw,
		CreatedAt:   time.Now().UTC(),
	})
}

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

	default:
		var payloadObj map[string]any
		if err := json.Unmarshal(payload, &payloadObj); err != nil || payloadObj == nil {
			payloadObj = map[string]any{}
		}
		avail := extractAvailableDecisions(payloadObj)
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
		schemaBytes, err := json.Marshal(schemaObj)
		if err != nil {
			schemaBytes = json.RawMessage(`{"type":"object","required":["decision"],"properties":{"decision":{"type":"string","enum":["accept","decline"]}}}`)
		}
		return "confirm", schemaBytes, payload
	}
}

func extractAvailableDecisions(payloadObj map[string]any) []any {
	if raw, ok := payloadObj["availableDecisions"]; ok {
		if list, ok := raw.([]any); ok && len(list) > 0 {
			out := make([]any, len(list))
			copy(out, list)
			return out
		}
	}
	return []any{"accept", "decline"}
}

func extractAvailableDecisionsFromRaw(rawParams json.RawMessage) []any {
	var payloadObj map[string]any
	if err := json.Unmarshal(rawParams, &payloadObj); err != nil || payloadObj == nil {
		return []any{"accept", "decline"}
	}
	return extractAvailableDecisions(payloadObj)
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
		avail := extractAvailableDecisionsFromRaw(dlg.params)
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

	default:
		return obj, nil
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
	if err := json.Unmarshal(reqParams, &parsedReq); err != nil || parsedReq.Permissions == nil {
		return fmt.Errorf("%w: requested permissions missing; only empty deny is allowed", domain.ErrBadRequest)
	}
	for k, gv := range granted {
		if k != "network" && k != "fileSystem" {
			return fmt.Errorf("%w: unsupported permission category %q", domain.ErrBadRequest, k)
		}
		rv, exists := parsedReq.Permissions[k]
		if !exists {
			return fmt.Errorf("%w: permission category %q was not requested", domain.ErrBadRequest, k)
		}
		if !isPermissionValueSubset(gv, rv) {
			return fmt.Errorf("%w: granted %q permissions exceed requested scope", domain.ErrBadRequest, k)
		}
	}
	return nil
}

func isPermissionValueSubset(granted, requested any) bool {
	switch g := granted.(type) {
	case map[string]any:
		reqMap, ok := requested.(map[string]any)
		if !ok || reqMap == nil {
			return false
		}
		for k, gv := range g {
			rv, exists := reqMap[k]
			if !exists {
				return false
			}
			if !isPermissionValueSubset(gv, rv) {
				return false
			}
		}
		return true
	case []any:
		reqSlice, ok := requested.([]any)
		if !ok {
			return false
		}
		for _, ge := range g {
			found := false
			for _, re := range reqSlice {
				if reflect.DeepEqual(ge, re) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	case bool:
		reqBool, ok := requested.(bool)
		if !ok {
			return false
		}
		return !g || reqBool
	default:
		return reflect.DeepEqual(granted, requested)
	}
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
	rawAnswers, ok := obj["answers"].(map[string]any)
	if !ok || rawAnswers == nil {
		return nil, fmt.Errorf("%w: user_input answer requires answers object", domain.ErrBadRequest)
	}

	var parsedReq struct {
		Questions []struct {
			ID string `json:"id"`
		} `json:"questions"`
	}
	_ = json.Unmarshal(reqParams, &parsedReq)

	expectedIDs := make(map[string]struct{}, len(parsedReq.Questions))
	for _, q := range parsedReq.Questions {
		if q.ID != "" {
			expectedIDs[q.ID] = struct{}{}
		}
	}

	normalized := make(map[string]map[string][]string, len(rawAnswers))
	for qID, rawEntry := range rawAnswers {
		if len(expectedIDs) > 0 {
			if _, known := expectedIDs[qID]; !known {
				return nil, fmt.Errorf("%w: unknown question id %q", domain.ErrBadRequest, qID)
			}
		}
		entryObj, ok := rawEntry.(map[string]any)
		if !ok || entryObj == nil {
			return nil, fmt.Errorf("%w: answer for question %q must be an object with answers array", domain.ErrBadRequest, qID)
		}
		rawList, hasList := entryObj["answers"]
		if !hasList {
			return nil, fmt.Errorf("%w: answer for question %q missing answers array", domain.ErrBadRequest, qID)
		}
		listSlice, ok := rawList.([]any)
		if !ok {
			return nil, fmt.Errorf("%w: answers for question %q must be an array of strings", domain.ErrBadRequest, qID)
		}
		vals := make([]string, 0, len(listSlice))
		for _, elem := range listSlice {
			s, isStr := elem.(string)
			if !isStr {
				return nil, fmt.Errorf("%w: answers for question %q must contain only strings", domain.ErrBadRequest, qID)
			}
			vals = append(vals, s)
		}
		normalized[qID] = map[string][]string{"answers": vals}
	}

	for qID := range expectedIDs {
		if _, present := normalized[qID]; !present {
			return nil, fmt.Errorf("%w: missing answer for question %q", domain.ErrBadRequest, qID)
		}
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
