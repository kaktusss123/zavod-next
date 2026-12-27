package codex

import (
	"bytes"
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
	case "thread/status/changed":
		s.onThreadStatusChanged(ctx, params)
	case "thread/closed":
		s.onThreadClosed(ctx, params)
	case "thread/settings/updated":
		s.onThreadSettingsUpdated(ctx, params)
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
		s.onTokenUsageUpdated(ctx, params)
	case "turn/plan/updated":
		s.onPlanUpdated(ctx, params)
	case "thread/compacted":
		s.onThreadCompacted(ctx, params)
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
	streamID, ok := s.streamIDForThread(hint.ThreadID)
	if !ok {
		streamID = "root"
	}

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
	dlg := pendingDialog{
		rawID:  append(json.RawMessage(nil), req.RawID...),
		idKey:  req.IDKey,
		method: req.Method,
		params: append(json.RawMessage(nil), payload...),
	}
	if err := s.openDialog(ctx, streamID, kind, schema, dlg); err != nil {
		if refusalErr := s.sendNativeDialogRefusal(req, err); refusalErr != nil {
			s.triggerBackgroundClose(fmt.Errorf("dialog %s open failed (%w) and native refusal failed (%w)", req.Method, err, refusalErr))
		}
	}
}

func (s *Session) openDialog(ctx context.Context, streamID, kind string, schema json.RawMessage, dlg pendingDialog) error {
	dialogID := uuid.NewString()
	s.eventMu.Lock()
	if s.dialogsClosed {
		s.eventMu.Unlock()
		return nil
	}
	s.pendingDialogs[dialogID] = dlg
	if dlg.idKey != "" {
		s.pendingByRPCID[dlg.idKey] = dialogID
	}
	s.eventMu.Unlock()

	if s.sink != nil {
		if err := s.sink.OnDialogOpen(ctx, domain.Dialog{
			RequestID:   dialogID,
			SessionID:   s.spec.SessionID,
			StreamID:    streamID,
			Kind:        kind,
			SchemaJSON:  schema,
			PayloadJSON: dlg.params,
			State:       domain.DialogStatePending,
			CreatedAt:   time.Now().UTC(),
		}); err != nil {
			s.eventMu.Lock()
			s.removePendingDialogLocked(dialogID, dlg.idKey)
			s.eventMu.Unlock()
			return err
		}
	}
	return nil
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
	if rootID := s.NativeSessionID(); rootID != "" && n.Thread.ID == rootID {
		return
	}

	childModel := derefStr(n.Thread.Model)
	childEffort := strings.TrimSpace(derefStr(n.Thread.ReasoningEffort))
	if childEffort == "" {
		childEffort = strings.TrimSpace(derefStr(n.Thread.Effort))
	}
	parentStreamID, ok := s.streamIDForThread(*n.Thread.ParentThreadID)
	if !ok {
		return
	}
	s.registerSubagentStream(ctx, n.Thread.ID, parentStreamID, "", pickThreadTitle(n.Thread), childModel, childEffort, "")
	s.seedObservedThreadModel(n.Thread.ID, childModel)
}

func (s *Session) onThreadStatusChanged(ctx context.Context, params json.RawMessage) {
	var n threadStatusChangedNotification
	if err := json.Unmarshal(params, &n); err != nil || n.ThreadID == "" {
		return
	}
	streamID, ok := s.streamIDForThread(n.ThreadID)
	if !ok || streamID == "root" {
		return
	}
	var nextStatus domain.StreamStatus
	switch n.Status.Type {
	case "active":
		nextStatus = domain.StreamStatusRunning
	case "idle", "notLoaded":
		nextStatus = domain.StreamStatusCompleted
	case "systemError":
		nextStatus = domain.StreamStatusFailed
	default:
		return
	}
	s.eventMu.Lock()
	stream, exists := s.subagentStreams[streamID]
	if !exists || stream.Status == nextStatus || (nextStatus == domain.StreamStatusCompleted && stream.Status != domain.StreamStatusRunning) {
		s.eventMu.Unlock()
		return
	}
	setSubagentStatus(&stream, nextStatus, time.Now().UTC())
	s.subagentStreams[streamID] = stream
	s.eventMu.Unlock()

	if s.sink != nil {
		_ = s.sink.OnStreamUpsert(ctx, stream)
	}
}

func (s *Session) onThreadClosed(ctx context.Context, params json.RawMessage) {
	var n threadClosedNotification
	if err := json.Unmarshal(params, &n); err != nil || n.ThreadID == "" {
		return
	}
	streamID, ok := s.streamIDForThread(n.ThreadID)
	if !ok || streamID == "root" {
		return
	}
	s.interruptRunningSubagent(ctx, streamID)
}

func (s *Session) interruptRunningSubagent(ctx context.Context, streamID string) {
	s.eventMu.Lock()
	stream, exists := s.subagentStreams[streamID]
	if !exists || stream.Status != domain.StreamStatusRunning {
		s.eventMu.Unlock()
		return
	}
	setSubagentStatus(&stream, domain.StreamStatusInterrupted, time.Now().UTC())
	s.subagentStreams[streamID] = stream
	s.eventMu.Unlock()

	if s.sink != nil {
		_ = s.sink.OnStreamUpsert(ctx, stream)
	}
}

func (s *Session) onTurnStarted(ctx context.Context, params json.RawMessage) {
	var n turnNotification
	if err := json.Unmarshal(params, &n); err != nil || n.Turn.ID == "" {
		return
	}
	streamID, ok := s.streamIDForThread(n.ThreadID)
	if !ok {
		return
	}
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
		NativeTurnID:    n.Turn.ID,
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
	streamID, ok := s.streamIDForThread(n.ThreadID)
	if !ok {
		return
	}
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
		s.cancelAsyncQuestions(ctx, n.Turn.ID)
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
		Kind:              domain.StreamEventKindTurn,
		Status:            status,
		NativeTurnID:      n.Turn.ID,
		OutcomeConfidence: domain.TurnOutcomeConfidenceConfirmed,
		Usage:             s.takeTurnUsage(n.ThreadID, n.Turn.ID),
		RuntimeSettings:   runtimeSettings,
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
	streamID, ok := s.streamIDForThread(n.ThreadID)
	if !ok {
		return
	}
	s.emitEvent(ctx, streamID, n.TurnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind:      domain.StreamEventKindMessage,
		Role:      "assistant",
		Text:      n.Delta,
		MessageID: n.ItemID,
		Delta:     true,
	})
}

func (s *Session) onReasoningDelta(ctx context.Context, params json.RawMessage) {
	var n deltaNotification
	if err := json.Unmarshal(params, &n); err != nil || n.Delta == "" {
		return
	}
	streamID, ok := s.streamIDForThread(n.ThreadID)
	if !ok {
		return
	}
	s.eventMu.Lock()
	if s.reasoningOpen != nil {
		s.reasoningOpen[streamID] = true
	}
	s.eventMu.Unlock()
	s.emitEvent(ctx, streamID, n.TurnID, domain.StreamEventKindThinking, domain.ThinkingEventPayload{
		Kind:  domain.StreamEventKindThinking,
		Text:  n.Delta,
		Delta: true,
	})
}

const toolOutputDeltaMinInterval = 250 * time.Millisecond

func (s *Session) onToolOutputDelta(ctx context.Context, params json.RawMessage) {
	var n deltaNotification
	if err := json.Unmarshal(params, &n); err != nil || n.ItemID == "" {
		return
	}
	streamID, ok := s.streamIDForThread(n.ThreadID)
	if !ok {
		return
	}

	key := toolCallKey{threadID: n.ThreadID, itemID: n.ItemID}
	s.eventMu.Lock()
	snap, exists := s.toolCalls[key]
	if !exists {
		snap = &toolCallSnapshot{name: "bash", category: domain.ToolCallCategoryBash}
		s.toolCalls[key] = snap
	}
	snap.output += n.Delta
	now := time.Now()
	if !snap.lastDeltaEmit.IsZero() && now.Sub(snap.lastDeltaEmit) < toolOutputDeltaMinInterval {
		s.eventMu.Unlock()
		return
	}
	snap.lastDeltaEmit = now
	out, truncated := truncateOutput(snap.output)
	lines := countLines(out)
	// item/started already persisted summary and rawArguments; omit them here
	// to avoid repeating large command arguments on every streaming chunk.
	payload := domain.ToolCallEventPayload{
		Kind:            domain.StreamEventKindToolCall,
		ToolCallID:      n.ItemID,
		Name:            snap.name,
		Category:        snap.category,
		Status:          domain.ToolCallStatusRunning,
		StartedAt:       cloneTimePtr(snap.startedAt),
		Cwd:             snap.cwd,
		LineCount:       &lines,
		Output:          out,
		OutputTruncated: truncated,
	}
	s.eventMu.Unlock()

	s.emitEvent(ctx, streamID, n.TurnID, domain.StreamEventKindToolCall, payload)
}

func (s *Session) onPlanUpdated(ctx context.Context, params json.RawMessage) {
	var n turnPlanUpdatedNotification
	if err := json.Unmarshal(params, &n); err != nil {
		return
	}
	streamID, ok := s.streamIDForThread(n.ThreadID)
	if !ok {
		return
	}
	rawPlan := bytes.TrimSpace(n.Plan)
	if len(rawPlan) == 0 || rawPlan[0] != '[' {
		return
	}
	var steps []planStepWire
	if err := json.Unmarshal(rawPlan, &steps); err != nil {
		return
	}
	entries := make([]domain.PlanEntry, 0, len(steps))
	for _, step := range steps {
		text := strings.TrimSpace(step.Step)
		if text == "" {
			text = strings.TrimSpace(step.Text)
		}
		if text == "" {
			continue
		}
		entries = append(entries, domain.PlanEntry{
			Text:   text,
			Status: mapCodexPlanStatus(step.Status),
			StepID: strings.TrimSpace(step.ID),
		})
	}
	s.emitEvent(ctx, streamID, n.TurnID, domain.StreamEventKindPlan, domain.PlanEventPayload{
		Kind:        domain.StreamEventKindPlan,
		Entries:     entries,
		Explanation: strings.TrimSpace(derefStr(n.Explanation)),
	})
}

// Codex reports context occupancy in tokenUsage.last. The cumulative total
// includes earlier requests and cannot measure the effect of compaction.
type threadContext struct {
	used           *int64
	limit          *int64
	turnID, itemID string
	phase          domain.CompactionPhase
}

func (s *Session) emitCompaction(ctx context.Context, streamID, threadID, turnID string, p domain.CompactionEventPayload) {
	s.eventMu.Lock()
	state := s.threadContext[threadID]
	emit := state.applyCompaction(turnID, &p)
	s.threadContext[threadID] = state
	if p.Phase != domain.CompactionStarted && p.Phase != domain.CompactionCancelled && turnID != "" {
		key := turnUsageKey{threadID: threadID, turnID: turnID}
		if rec, ok := s.turnUsage[key]; ok && rec.usage != nil {
			if p.TokensAfter != nil && *p.TokensAfter >= 0 && state.limit != nil && *state.limit > 0 {
				after := *p.TokensAfter
				limit := *state.limit
				rec.usage.ContextUsed = &after
				rec.usage.ContextLimit = &limit
				s.turnUsage[key] = rec
			} else if state.phase == domain.CompactionCompleted && state.used == nil {
				rec.usage.ContextUsed = nil
				rec.usage.ContextLimit = nil
				s.turnUsage[key] = rec
			}
		}
	}
	s.eventMu.Unlock()
	if emit {
		p.Kind = domain.StreamEventKindCompaction
		s.emitEvent(ctx, streamID, turnID, domain.StreamEventKindCompaction, p)
	}
}

func (state *threadContext) applyCompaction(turnID string, p *domain.CompactionEventPayload) bool {
	limit := state.limit
	if p.Phase == domain.CompactionStarted {
		p.TokensBefore = state.used
		// Only a fresh sample can supply the post-compaction count.
		*state = threadContext{limit: limit, turnID: turnID, itemID: p.CompactionID, phase: p.Phase}
		return true
	}

	// An item and thread/compacted may finish in either order. Keep the
	// item ID on late details so they update the same divider.
	sameItem := state.turnID == turnID && (p.CompactionID == "" || state.itemID == "" || state.itemID == p.CompactionID)
	if sameItem {
		if p.CompactionID == "" {
			p.CompactionID = state.itemID
		}
		if state.phase == domain.CompactionCompleted {
			state.itemID = p.CompactionID
			if p.TokensAfter != nil {
				state.used = p.TokensAfter
			}
			return p.TokensBefore != nil || p.TokensAfter != nil || p.Summary != ""
		}
		if state.phase == domain.CompactionStarted && p.TokensAfter == nil {
			p.TokensAfter = state.used
		}
	}
	*state = threadContext{limit: limit, turnID: turnID, itemID: p.CompactionID, phase: p.Phase, used: p.TokensAfter}
	return true
}

func (s *Session) onThreadCompacted(ctx context.Context, params json.RawMessage) {
	var n struct {
		ThreadID     string `json:"threadId"`
		TurnID       string `json:"turnId"`
		TokensBefore *int64 `json:"tokensBefore"`
		TokensAfter  *int64 `json:"tokensAfter"`
		Summary      string `json:"summary"`
	}
	if err := json.Unmarshal(params, &n); err != nil {
		return
	}
	streamID, ok := s.streamIDForThread(n.ThreadID)
	if !ok {
		return
	}
	summary := n.Summary
	if domain.HasSecretMarkerJSON(params) {
		summary = ""
	}
	s.emitCompaction(ctx, streamID, n.ThreadID, n.TurnID, domain.CompactionEventPayload{
		Phase:        domain.CompactionCompleted,
		TokensBefore: n.TokensBefore,
		TokensAfter:  n.TokensAfter,
		Summary:      strings.TrimSpace(summary),
	})
}

func (s *Session) onTokenUsageUpdated(ctx context.Context, params json.RawMessage) {
	var n threadTokenUsageNotification
	if err := json.Unmarshal(params, &n); err != nil || n.TurnID == "" {
		return
	}
	streamID, ok := s.streamIDForThread(n.ThreadID)
	if !ok {
		return
	}
	key := turnUsageKey{threadID: n.ThreadID, turnID: n.TurnID}

	s.eventMu.Lock()

	var (
		usage       *domain.TokenUsage
		latestTotal *tokenUsageBreakdown
		emitCtx     *domain.ContextEventPayload
	)
	if n.TokenUsage.Total.hasCounts() {
		total := cloneBreakdown(*n.TokenUsage.Total)
		latestTotal = &total
		base, hasBase := s.turnUsageBaseline[key]
		if !hasBase {
			if prev, hasPrev := s.threadTotalUsage[n.ThreadID]; hasPrev && breakdownCovers(total, prev) {
				base = prev
				hasBase = true
				s.turnUsageBaseline[key] = base
			} else if n.TokenUsage.Last.hasCounts() && breakdownCovers(total, *n.TokenUsage.Last) {
				base = subBreakdown(total, *n.TokenUsage.Last)
				hasBase = true
				s.turnUsageBaseline[key] = base
			}
		}
		if hasBase && breakdownCovers(total, base) {
			delta := subBreakdown(total, base)
			usage = tokenUsageFromBreakdown(delta, domain.TokenUsageScopeTurn)
		} else {
			usage = tokenUsageFromBreakdown(total, domain.TokenUsageScopeSession)
		}
	} else if n.TokenUsage.Last.hasCounts() {
		usage = tokenUsageFromBreakdown(*n.TokenUsage.Last, domain.TokenUsageScopeRequest)
	}
	if usage == nil {
		s.eventMu.Unlock()
		return
	}
	if n.TokenUsage.Last != nil {
		if ctxUsed, ok := contextUsedFromLast(*n.TokenUsage.Last); ok {
			state := s.threadContext[n.ThreadID]
			if state.phase != domain.CompactionStarted || state.turnID == n.TurnID {
				state.used = &ctxUsed
			}
			if limit := n.TokenUsage.ModelContextWindow; limit != nil && *limit > 0 {
				limitCopy := *limit
				state.limit = &limitCopy
				usage.ContextUsed = &ctxUsed
				usage.ContextLimit = &limitCopy
				prev := s.turnUsage[key].usage
				if prev == nil || prev.ContextUsed == nil || prev.ContextLimit == nil ||
					*prev.ContextUsed != ctxUsed || *prev.ContextLimit != limitCopy {
					emitCtx = &domain.ContextEventPayload{
						Kind:         domain.StreamEventKindContext,
						ContextUsed:  ctxUsed,
						ContextLimit: limitCopy,
					}
				}
			}
			s.threadContext[n.ThreadID] = state
		}
	}
	s.turnUsage[key] = turnUsageRecord{
		usage:       usage,
		latestTotal: latestTotal,
	}
	s.eventMu.Unlock()

	if emitCtx != nil {
		s.emitEvent(ctx, streamID, n.TurnID, domain.StreamEventKindContext, *emitCtx)
	}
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
	streamID, ok := s.streamIDForThread(n.ThreadID)
	if !ok {
		return
	}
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
	thinkingLevel string,
	status domain.StreamStatus,
) {
	// Never register the root session's own native thread as a subagent stream:
	// streamIDForThread always routes root thread events to "root", so a bogus
	// subagent row for the root thread can never complete and stays running.
	if childThreadID == "" || childThreadID == "root" {
		return
	}
	if rootID := s.NativeSessionID(); rootID != "" && childThreadID == rootID {
		return
	}
	if s.server != nil && !s.server.claim(s, childThreadID) {
		return
	}
	modelID = strings.TrimSpace(modelID)
	thinkingLevel = strings.TrimSpace(thinkingLevel)
	now := time.Now().UTC()
	s.eventMu.Lock()
	s.streamByThread[childThreadID] = childThreadID
	if obs := s.threadObserved[childThreadID]; obs != nil {
		if modelID == "" {
			modelID = strings.TrimSpace(obs.ModelID)
		}
		if thinkingLevel == "" {
			thinkingLevel = strings.TrimSpace(obs.ThinkingLevel)
		}
	}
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
			ThinkingLevel:  thinkingLevel,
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
	if stream.ModelID == "" && modelID != "" {
		stream.ModelID = modelID
	}
	if stream.ThinkingLevel == "" && thinkingLevel != "" {
		stream.ThinkingLevel = thinkingLevel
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

func (s *Session) streamIDForThread(threadID string) (string, bool) {
	if threadID == "" {
		return "", false
	}
	if rootID := s.NativeSessionID(); rootID != "" && threadID == rootID {
		return "root", true
	}
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	if id, ok := s.streamByThread[threadID]; ok {
		return id, true
	}
	return "", false
}

func (s *Session) takeTurnUsage(threadID, turnID string) *domain.TokenUsage {
	if turnID == "" {
		return nil
	}
	key := turnUsageKey{threadID: threadID, turnID: turnID}
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	rec, ok := s.turnUsage[key]
	if state := s.threadContext[threadID]; state.turnID == turnID && state.phase == domain.CompactionStarted {
		delete(s.threadContext, threadID)
	}
	delete(s.turnUsage, key)
	delete(s.turnUsageBaseline, key)
	if !ok {
		return nil
	}
	if rec.latestTotal != nil {
		s.threadTotalUsage[threadID] = *rec.latestTotal
	}
	return rec.usage
}

func cloneInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	out := *v
	return &out
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	out := *t
	return &out
}

func cloneBreakdown(b tokenUsageBreakdown) tokenUsageBreakdown {
	return tokenUsageBreakdown{
		InputTokens:           cloneInt64Ptr(b.InputTokens),
		CachedInputTokens:     cloneInt64Ptr(b.CachedInputTokens),
		CacheWriteInputTokens: cloneInt64Ptr(b.CacheWriteInputTokens),
		OutputTokens:          cloneInt64Ptr(b.OutputTokens),
		TotalTokens:           cloneInt64Ptr(b.TotalTokens),
	}
}

func breakdownCovers(cur, prev tokenUsageBreakdown) bool {
	check := func(a, b *int64) bool {
		if b == nil {
			return true
		}
		if a == nil {
			return false
		}
		return *a >= *b
	}
	return check(cur.InputTokens, prev.InputTokens) &&
		check(cur.OutputTokens, prev.OutputTokens) &&
		check(cur.CachedInputTokens, prev.CachedInputTokens) &&
		check(cur.CacheWriteInputTokens, prev.CacheWriteInputTokens) &&
		check(cur.TotalTokens, prev.TotalTokens)
}

func subOptInt64(cur, prev *int64) *int64 {
	if cur == nil {
		return nil
	}
	val := *cur
	if prev != nil {
		val -= *prev
	}
	if val < 0 {
		return nil
	}
	return &val
}

func subBreakdown(cur, prev tokenUsageBreakdown) tokenUsageBreakdown {
	return tokenUsageBreakdown{
		InputTokens:           subOptInt64(cur.InputTokens, prev.InputTokens),
		CachedInputTokens:     subOptInt64(cur.CachedInputTokens, prev.CachedInputTokens),
		CacheWriteInputTokens: subOptInt64(cur.CacheWriteInputTokens, prev.CacheWriteInputTokens),
		OutputTokens:          subOptInt64(cur.OutputTokens, prev.OutputTokens),
		TotalTokens:           subOptInt64(cur.TotalTokens, prev.TotalTokens),
	}
}

func tokenUsageFromBreakdown(b tokenUsageBreakdown, scope domain.TokenUsageScope) *domain.TokenUsage {
	if !b.hasCounts() {
		return nil
	}
	u := &domain.TokenUsage{
		CacheReadTokens:  cloneInt64Ptr(b.CachedInputTokens),
		CacheWriteTokens: cloneInt64Ptr(b.CacheWriteInputTokens),
		TotalTokens:      cloneInt64Ptr(b.TotalTokens),
		UsageScope:       scope,
	}
	if b.InputTokens != nil && *b.InputTokens >= 0 {
		u.InputTokens = *b.InputTokens
	}
	if b.OutputTokens != nil && *b.OutputTokens >= 0 {
		u.OutputTokens = *b.OutputTokens
	}
	return u
}

func contextUsedFromLast(last tokenUsageBreakdown) (int64, bool) {
	if last.TotalTokens != nil && *last.TotalTokens >= 0 {
		return *last.TotalTokens, true
	}
	if last.InputTokens != nil && *last.InputTokens >= 0 {
		used := *last.InputTokens
		if last.OutputTokens != nil && *last.OutputTokens > 0 {
			used += *last.OutputTokens
		}
		return used, true
	}
	return 0, false
}

func mapCodexPlanStatus(status string) domain.PlanEntryStatus {
	switch status {
	case "inProgress", "in_progress":
		return domain.PlanEntryStatusInProgress
	case "completed":
		return domain.PlanEntryStatusCompleted
	case "cancelled", "canceled":
		return domain.PlanEntryStatusCancelled
	default:
		return domain.PlanEntryStatusPending
	}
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
