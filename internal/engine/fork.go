package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.SessionForkService = (*Engine)(nil)

func (e *Engine) supportsSessionFork() bool {
	return e.forkStore != nil && e.handoffStore != nil && e.handoffStorage != nil
}

// ForkSession creates a new top-level user session branching from a chosen user
// message or assistant reply in an existing session. When the target harness matches
// the source harness, the source session is idle, and the driver supports native
// branching at the chosen cut point, ForkSession clones native harness state;
// otherwise it transparently compiles a budgeted handoff brief up to the cut point.
func (e *Engine) ForkSession(ctx context.Context, cmd domain.ForkSessionCmd) (domain.ForkSessionResult, error) {
	if err := cmd.Validate(); err != nil {
		return domain.ForkSessionResult{}, err
	}
	if !e.supportsSessionFork() {
		return domain.ForkSessionResult{}, domain.ErrUnsupportedCapability
	}

	srcSess, err := e.store.GetSession(ctx, cmd.SessionID)
	if err != nil {
		return domain.ForkSessionResult{}, err
	}
	if srcSess.Kind == domain.SessionKindSubagent {
		return domain.ForkSessionResult{}, fmt.Errorf("%w: subagent sessions cannot be forked", domain.ErrBadRequest)
	}

	targetHarness := strings.TrimSpace(cmd.Harness)
	if targetHarness == "" {
		targetHarness = srcSess.Harness
	}
	targetDriver, ok := e.drivers[targetHarness]
	if !ok {
		return domain.ForkSessionResult{}, fmt.Errorf("%w: unknown harness %q", domain.ErrUnsupportedCapability, targetHarness)
	}

	targetCaps, err := targetDriver.Capabilities(ctx)
	if err != nil {
		return domain.ForkSessionResult{}, fmt.Errorf("probe target harness %q capabilities: %w", targetHarness, err)
	}
	var sourceCaps domain.Capabilities
	if srcDrv, ok := e.drivers[srcSess.Harness]; ok {
		if caps, cErr := srcDrv.Capabilities(ctx); cErr == nil {
			sourceCaps = caps
		}
	}

	sameHarness := targetHarness == srcSess.Harness
	modelCmd := domain.HandoffSessionCmd{
		SessionID:      srcSess.ID,
		Harness:        targetHarness,
		ModelID:        strings.TrimSpace(cmd.ModelID),
		ThinkingLevel:  strings.TrimSpace(cmd.ThinkingLevel),
		ServiceTier:    strings.TrimSpace(cmd.ServiceTier),
		PermissionMode: strings.TrimSpace(cmd.PermissionMode),
	}
	if sameHarness {
		if modelCmd.ModelID == "" {
			modelCmd.ModelID = srcSess.ModelID
		}
		if modelCmd.ThinkingLevel == "" {
			modelCmd.ThinkingLevel = srcSess.ThinkingLevel
		}
		if modelCmd.ServiceTier == "" {
			modelCmd.ServiceTier = srcSess.ServiceTier
		}
	}
	resolvedModel, resolvedThinking, resolvedTier, err := resolveHandoffModelParams(modelCmd, targetCaps)
	if err != nil {
		return domain.ForkSessionResult{}, err
	}
	resolvedPerm := domain.ResolveHandoffPermissionMode(modelCmd.PermissionMode, srcSess.PermissionMode, sourceCaps, targetCaps)

	events, err := e.handoffStore.ReadHandoffSourceEvents(ctx, srcSess.ID, 0)
	if err != nil {
		return domain.ForkSessionResult{}, err
	}
	var sourceMaxSeq int64
	if len(events) > 0 {
		sourceMaxSeq = events[len(events)-1].Seq
	}
	plan, err := planForkCutoff(events, cmd.AnchorSeq, cmd.Mode)
	if err != nil {
		return domain.ForkSessionResult{}, err
	}

	projects, err := e.store.ListProjects(ctx, srcSess.ID)
	if err != nil {
		return domain.ForkSessionResult{}, err
	}

	newSessionID := newID()
	var newWorkspaceDir string
	if e.workspace != nil {
		dir, dirErr := e.workspace.EnsureSessionDir(newSessionID)
		if dirErr != nil {
			return domain.ForkSessionResult{}, dirErr
		}
		newWorkspaceDir = dir
	}

	copiedEvents := e.buildCopiedForkEvents(ctx, events, plan, srcSess.WorkspaceDir, newWorkspaceDir)

	if e.workspace != nil && newWorkspaceDir != "" {
		if err := e.workspace.SyncAgentManifest(newWorkspaceDir, projects, srcSess.Task); err != nil {
			e.cfg.Logger.Warn("sync forked session agent manifest failed", "sessionId", newSessionID, "err", err)
		}
	}

	title := strings.TrimSpace(cmd.Title)
	if title == "" {
		baseTitle := strings.TrimSpace(srcSess.Title)
		if baseTitle == "" {
			baseTitle = "Новая сессия"
		}
		title = baseTitle + " (ветка)"
	}

	strategy := domain.ForkStrategyEmpty
	nativeSessionID := ""
	pendingHandoffPath := ""
	transcriptPath := ""
	includedMessages := plan.includedDialogueCount
	omittedMessages := 0

	if plan.cutoffSeq > 0 && plan.includedDialogueCount > 0 {
		if sameHarness && srcSess.NativeSessionID != "" && e.canAttemptNativeFork(ctx, srcSess) {
			if forker, ok := targetDriver.(domain.NativeForker); ok {
				nativeReq := domain.NativeForkRequest{
					SourceNativeSessionID: srcSess.NativeSessionID,
					SourceWorkspaceDir:    srcSess.WorkspaceDir,
					TargetWorkspaceDir:    newWorkspaceDir,
					Projects:              projects,
					IsTip:                 plan.isTip,
					CanNativeTurnFork:     plan.canNativeTurnFork,
					DropTurnsFromEnd:      plan.dropTurnsFromEnd,
					PiCutBeforeUserIndex:  plan.piCutBeforeUserIndex,
					PiCutBeforeUserText:   plan.piCutBeforeUserText,
					PiCutAfterAsstIndex:   plan.piCutAfterAsstIndex,
					PiCutAfterAsstText:    plan.piCutAfterAsstText,
				}
				nativeRes, fErr := forker.ForkNativeSession(ctx, nativeReq)
				if fErr == nil && nativeRes.NativeSessionID != "" {
					if e.verifyNativeForkSnapshotConsistent(ctx, srcSess, sourceMaxSeq) {
						strategy = domain.ForkStrategyNative
						nativeSessionID = nativeRes.NativeSessionID
					} else {
						e.cfg.Logger.Info("source session changed during native fork; falling back to handoff brief",
							"sourceSessionId", srcSess.ID,
							"harness", targetHarness,
							"anchorSeq", cmd.AnchorSeq)
					}
				} else if fErr != nil {
					e.cfg.Logger.Info("native fork unavailable or failed; falling back to handoff brief",
						"sourceSessionId", srcSess.ID,
						"harness", targetHarness,
						"anchorSeq", cmd.AnchorSeq,
						"err", fErr)
				}
			}
		}

		if strategy != domain.ForkStrategyNative {
			compiled, briefRelPath, writtenTranscriptPath, compErr := e.compileAndWriteHandoff(ctx, compileHandoffRequest{
				sess:               srcSess,
				fromHarness:        srcSess.Harness,
				fromModelID:        srcSess.ModelID,
				toHarness:          targetHarness,
				toModelID:          resolvedModel,
				strategy:           domain.HandoffStrategyFull,
				afterSeq:           0,
				upToSeq:            plan.cutoffSeq,
				targetWorkspaceDir: newWorkspaceDir,
				budgetBytes:        defaultHandoffBriefBudgetBytes,
			})
			if compErr != nil {
				return domain.ForkSessionResult{}, compErr
			}
			if compiled.hasContent {
				strategy = domain.ForkStrategyHandoff
				pendingHandoffPath = briefRelPath
				transcriptPath = writtenTranscriptPath
				includedMessages = compiled.includedMessages
				omittedMessages = compiled.omittedMessages
			} else {
				strategy = domain.ForkStrategyEmpty
				includedMessages = 0
				omittedMessages = 0
			}
		}
	}

	e.commitPublishMu.Lock()
	created, sessEv, err := e.forkStore.CommitForkedSession(ctx, domain.CommitForkedSessionCmd{
		SessionID:          newSessionID,
		Title:              title,
		TitleManual:        true,
		Harness:            targetHarness,
		NativeSessionID:    nativeSessionID,
		PendingHandoffPath: pendingHandoffPath,
		WorkspaceDir:       newWorkspaceDir,
		ModelID:            resolvedModel,
		ThinkingLevel:      resolvedThinking,
		ServiceTier:        resolvedTier,
		PermissionMode:     resolvedPerm,
		Projects:           projects,
		Task:               srcSess.Task,
		CopiedEvents:       copiedEvents,
	})
	if err == nil {
		e.publishSessionAndShell(sessEv)
	}
	e.commitPublishMu.Unlock()
	if err != nil {
		return domain.ForkSessionResult{}, err
	}

	return domain.ForkSessionResult{
		Session:          created,
		Strategy:         strategy,
		PrefillText:      plan.prefillText,
		TranscriptPath:   transcriptPath,
		IncludedMessages: includedMessages,
		OmittedMessages:  omittedMessages,
	}, nil
}

func (e *Engine) canAttemptNativeFork(ctx context.Context, src domain.Session) bool {
	if strings.TrimSpace(src.PendingHandoffPath) != "" {
		return false
	}
	if src.Status == domain.SessionStatusRunning ||
		src.Status == domain.SessionStatusStopping ||
		src.Status == domain.SessionStatusWaitingInput {
		return false
	}
	hasPending, err := e.sessionHasPendingOrUncertainDelivery(ctx, src.ID)
	if err != nil || hasPending {
		return false
	}
	e.sessionsMu.Lock()
	rt := e.sessions[src.ID]
	e.sessionsMu.Unlock()
	if rt == nil {
		return true
	}
	rt.mu.Lock()
	busy := rt.launching || rt.restarting || rt.stopping || rt.turnActive || rt.dispatching || len(rt.openDialogs) > 0
	rt.mu.Unlock()
	return !busy
}

func (e *Engine) verifyNativeForkSnapshotConsistent(
	ctx context.Context,
	srcSnapshot domain.Session,
	snapshotMaxSeq int64,
) bool {
	fresh, err := e.store.GetSession(ctx, srcSnapshot.ID)
	if err != nil || fresh.DeletedAt != nil {
		return false
	}
	if fresh.Harness != srcSnapshot.Harness ||
		fresh.NativeSessionID != srcSnapshot.NativeSessionID ||
		strings.TrimSpace(fresh.PendingHandoffPath) != "" {
		return false
	}
	if !e.canAttemptNativeFork(ctx, fresh) {
		return false
	}
	later, err := e.handoffStore.ReadHandoffSourceEvents(ctx, srcSnapshot.ID, snapshotMaxSeq)
	if err != nil || len(later) > 0 {
		return false
	}
	return true
}

type logicalForkMessage struct {
	firstSeq  int64
	lastSeq   int64
	turnID    string
	role      string // "user" | "assistant"
	messageID string
	text      string
	isSteer   bool
	origin    domain.MessageOrigin
}

type forkCutoffPlan struct {
	cutoffSeq             int64
	prefillText           string
	includedDialogueCount int
	isTip                 bool
	canNativeTurnFork     bool
	dropTurnsFromEnd      int
	piCutBeforeUserIndex  int
	piCutBeforeUserText   string
	piCutAfterAsstIndex   int
	piCutAfterAsstText    string
	openTurnIDAtCutoff    string
	lastEventTimeAtCutoff time.Time
}

func planForkCutoff(
	events []domain.StreamEvent,
	anchorSeq int64,
	requestedMode domain.ForkAnchorMode,
) (forkCutoffPlan, error) {
	msgs := reconstructLogicalForkMessages(events)

	anchorIdx := -1
	for i := range msgs {
		if msgs[i].firstSeq == anchorSeq {
			anchorIdx = i
			break
		}
	}
	if anchorIdx < 0 {
		for i := range msgs {
			if anchorSeq >= msgs[i].firstSeq && anchorSeq <= msgs[i].lastSeq {
				anchorIdx = i
				break
			}
		}
	}
	if anchorIdx < 0 {
		return forkCutoffPlan{}, fmt.Errorf("%w: anchor message seq %d not found", domain.ErrNotFound, anchorSeq)
	}
	anchor := msgs[anchorIdx]
	if anchor.origin != "" {
		return forkCutoffPlan{}, fmt.Errorf("%w: cannot fork from synthetic system message", domain.ErrBadRequest)
	}

	mode := requestedMode
	if mode == "" {
		if anchor.role == "user" {
			mode = domain.ForkAnchorModeBefore
		} else {
			mode = domain.ForkAnchorModeAfter
		}
	}

	turnFirstSeq := make(map[string]int64)
	turnTerminalSeq := make(map[string]int64)
	var completedTurnOrder []string
	completedTurnSeen := make(map[string]bool)
	hasNonTipNativeDrift := false
	for _, ev := range events {
		if ev.TurnID != "" {
			if _, ok := turnFirstSeq[ev.TurnID]; !ok {
				turnFirstSeq[ev.TurnID] = ev.Seq
			}
		}
		switch ev.Kind {
		case domain.StreamEventKindHandoff:
			hasNonTipNativeDrift = true
		case domain.StreamEventKindMessage:
			var mp domain.MessageEventPayload
			if json.Unmarshal(ev.PayloadJSON, &mp) == nil && strings.EqualFold(mp.Role, "user") {
				if mp.Origin != "" ||
					mp.DeliveryState == domain.DeliveryStateNotSent ||
					mp.DeliveryState == domain.DeliveryStateUncertain {
					hasNonTipNativeDrift = true
				}
			}
		case domain.StreamEventKindTurn:
			var tp domain.TurnEventPayload
			if json.Unmarshal(ev.PayloadJSON, &tp) == nil {
				if tp.DeliveryState == domain.DeliveryStateNotSent ||
					tp.DeliveryState == domain.DeliveryStateUncertain ||
					tp.Status == domain.TurnStatusUncertain {
					hasNonTipNativeDrift = true
				}
				if ev.TurnID != "" && isTerminalForkTurnStatus(tp.Status) {
					turnTerminalSeq[ev.TurnID] = ev.Seq
					if !completedTurnSeen[ev.TurnID] {
						completedTurnSeen[ev.TurnID] = true
						completedTurnOrder = append(completedTurnOrder, ev.TurnID)
					}
				}
			}
		}
	}

	plan := forkCutoffPlan{
		piCutBeforeUserIndex: -1,
		piCutAfterAsstIndex:  -1,
	}

	switch mode {
	case domain.ForkAnchorModeBefore:
		boundarySeq := anchor.firstSeq
		if anchor.role == "user" && !anchor.isSteer && anchor.turnID != "" {
			if first, ok := turnFirstSeq[anchor.turnID]; ok && first < boundarySeq {
				boundarySeq = first
			}
		}
		for _, ev := range events {
			if ev.Seq >= boundarySeq {
				break
			}
			plan.cutoffSeq = ev.Seq
			plan.lastEventTimeAtCutoff = ev.CreatedAt
		}
		if anchor.role == "user" {
			plan.prefillText = anchor.text
		}

	case domain.ForkAnchorModeAfter:
		plan.cutoffSeq = anchor.lastSeq
		// If this assistant message is the final dialogue message of its completed turn
		// with no trailing tool calls after it in the same turn, extend cutoff through
		// the turn's terminal event so the copied turn closes cleanly.
		if anchor.role == "assistant" && anchor.turnID != "" {
			if termSeq, ok := turnTerminalSeq[anchor.turnID]; ok && termSeq >= anchor.lastSeq {
				hasLaterActivityInTurn := false
				for _, ev := range events {
					if ev.Seq <= anchor.lastSeq || ev.Seq >= termSeq {
						continue
					}
					if ev.TurnID != anchor.turnID {
						continue
					}
					if ev.Kind == domain.StreamEventKindMessage || ev.Kind == domain.StreamEventKindToolCall {
						hasLaterActivityInTurn = true
						break
					}
				}
				if !hasLaterActivityInTurn {
					plan.cutoffSeq = termSeq
				}
			}
		}
		for _, ev := range events {
			if ev.Seq > plan.cutoffSeq {
				break
			}
			plan.lastEventTimeAtCutoff = ev.CreatedAt
		}
	}

	// Count included dialogue messages, check whether any dialogue/tool activity follows
	// cutoffSeq, and determine if a turn remains open at cutoffSeq.
	hasLaterContent := false
	for _, ev := range events {
		if ev.Seq <= plan.cutoffSeq {
			continue
		}
		if ev.Kind == domain.StreamEventKindMessage || ev.Kind == domain.StreamEventKindToolCall {
			hasLaterContent = true
			break
		}
	}
	plan.isTip = plan.cutoffSeq > 0 && !hasLaterContent

	openTurn := ""
	for _, ev := range events {
		if ev.Seq > plan.cutoffSeq {
			break
		}
		if ev.TurnID == "" {
			continue
		}
		switch ev.Kind {
		case domain.StreamEventKindMessage, domain.StreamEventKindToolCall, domain.StreamEventKindThinking:
			if termSeq, ok := turnTerminalSeq[ev.TurnID]; !ok || termSeq > plan.cutoffSeq {
				openTurn = ev.TurnID
			}
		case domain.StreamEventKindTurn:
			var tp domain.TurnEventPayload
			if json.Unmarshal(ev.PayloadJSON, &tp) == nil {
				if isTerminalForkTurnStatus(tp.Status) {
					if openTurn == ev.TurnID {
						openTurn = ""
					}
				} else if tp.Status == domain.TurnStatusStarted {
					openTurn = ev.TurnID
				}
			}
		}
	}
	plan.openTurnIDAtCutoff = openTurn

	includedDialogue := 0
	for _, m := range msgs {
		if m.origin != "" {
			continue
		}
		if m.lastSeq <= plan.cutoffSeq {
			includedDialogue++
		}
	}
	plan.includedDialogueCount = includedDialogue

	// Detect any unclosed turn starting or active after cutoffSeq so Codex
	// non-tip rollback never skips rolling back an unclosed tail turn.
	hasUnclosedTurnAfterCutoff := false
	for _, ev := range events {
		if ev.Seq <= plan.cutoffSeq || ev.TurnID == "" {
			continue
		}
		switch ev.Kind {
		case domain.StreamEventKindMessage, domain.StreamEventKindToolCall, domain.StreamEventKindThinking, domain.StreamEventKindTurn:
			if _, closed := turnTerminalSeq[ev.TurnID]; !closed {
				hasUnclosedTurnAfterCutoff = true
			}
		}
		if hasUnclosedTurnAfterCutoff {
			break
		}
	}

	// Compute turn-boundary alignment for Codex native fork/rollback.
	// Only permit non-tip rollback when the root stream maps 1:1 to a single
	// harness without handoff/delivery/origin drift or unclosed tail turns.
	includedCompleted := 0
	for _, tid := range completedTurnOrder {
		if turnTerminalSeq[tid] <= plan.cutoffSeq {
			includedCompleted++
		}
	}
	if plan.isTip {
		plan.canNativeTurnFork = true
		plan.dropTurnsFromEnd = 0
	} else if !hasNonTipNativeDrift && !hasUnclosedTurnAfterCutoff && openTurn == "" && includedCompleted > 0 && len(completedTurnOrder) > includedCompleted {
		plan.canNativeTurnFork = true
		plan.dropTurnsFromEnd = len(completedTurnOrder) - includedCompleted
	}

	// Compute Pi message indices for non-tip JSONL slicing only when root
	// messages map 1:1 to Pi JSONL entries without handoff, delivery, or
	// synthetic-origin drift.
	if !plan.isTip && !hasNonTipNativeDrift {
		if mode == domain.ForkAnchorModeBefore && anchor.role == "user" {
			userIdx := 0
			for i := 0; i < anchorIdx; i++ {
				if msgs[i].origin == "" && msgs[i].role == "user" {
					userIdx++
				}
			}
			plan.piCutBeforeUserIndex = userIdx
			plan.piCutBeforeUserText = anchor.text
		} else if mode == domain.ForkAnchorModeAfter && anchor.role == "assistant" {
			asstIdx := 0
			for i := 0; i < anchorIdx; i++ {
				if msgs[i].origin == "" && msgs[i].role == "assistant" && strings.TrimSpace(msgs[i].text) != "" {
					asstIdx++
				}
			}
			plan.piCutAfterAsstIndex = asstIdx
			plan.piCutAfterAsstText = anchor.text
		}
	}

	return plan, nil
}

func reconstructLogicalForkMessages(events []domain.StreamEvent) []logicalForkMessage {
	var out []logicalForkMessage
	openAsstByKey := make(map[string]int) // turnID+"\x00"+messageID -> index in out
	openAnonAsstIdx := -1
	openAnonAsstTurn := ""

	closeOpenAsst := func() {
		openAnonAsstIdx = -1
		openAnonAsstTurn = ""
	}

	for _, ev := range events {
		switch ev.Kind {
		case domain.StreamEventKindToolCall, domain.StreamEventKindTurn:
			closeOpenAsst()
		case domain.StreamEventKindMessage:
			var p domain.MessageEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) != nil {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(p.Role))
			if role != "user" && role != "assistant" {
				continue
			}
			if role == "user" {
				closeOpenAsst()
				if p.Delta && len(out) > 0 && out[len(out)-1].role == "user" && out[len(out)-1].turnID == ev.TurnID {
					out[len(out)-1].text += p.Text
					out[len(out)-1].lastSeq = ev.Seq
					continue
				}
				out = append(out, logicalForkMessage{
					firstSeq: ev.Seq,
					lastSeq:  ev.Seq,
					turnID:   ev.TurnID,
					role:     "user",
					text:     p.Text,
					isSteer:  p.InputMode == domain.InputModeSteer,
					origin:   p.Origin,
				})
				continue
			}

			msgID := strings.TrimSpace(p.MessageID)
			if msgID != "" {
				key := ev.TurnID + "\x00" + msgID
				if idx, ok := openAsstByKey[key]; ok {
					if p.Delta {
						out[idx].text += p.Text
					} else if p.Text != "" || out[idx].text == "" {
						out[idx].text = p.Text
					}
					out[idx].lastSeq = ev.Seq
					if !p.Delta {
						closeOpenAsst()
					}
					continue
				}
				idx := len(out)
				out = append(out, logicalForkMessage{
					firstSeq:  ev.Seq,
					lastSeq:   ev.Seq,
					turnID:    ev.TurnID,
					role:      "assistant",
					messageID: msgID,
					text:      p.Text,
					origin:    p.Origin,
				})
				openAsstByKey[key] = idx
				if p.Delta {
					openAnonAsstIdx = idx
					openAnonAsstTurn = ev.TurnID
				} else {
					closeOpenAsst()
				}
				continue
			}

			if openAnonAsstIdx >= 0 && openAnonAsstTurn == ev.TurnID {
				if p.Delta {
					out[openAnonAsstIdx].text += p.Text
				} else if p.Text != "" || out[openAnonAsstIdx].text == "" {
					out[openAnonAsstIdx].text = p.Text
				}
				out[openAnonAsstIdx].lastSeq = ev.Seq
				if !p.Delta {
					closeOpenAsst()
				}
				continue
			}
			idx := len(out)
			out = append(out, logicalForkMessage{
				firstSeq: ev.Seq,
				lastSeq:  ev.Seq,
				turnID:   ev.TurnID,
				role:     "assistant",
				text:     p.Text,
				origin:   p.Origin,
			})
			if p.Delta {
				openAnonAsstIdx = idx
				openAnonAsstTurn = ev.TurnID
			}
		}
	}
	return out
}

func isTerminalForkTurnStatus(status domain.TurnStatus) bool {
	return status == domain.TurnStatusCompleted ||
		status == domain.TurnStatusInterrupted ||
		status == domain.TurnStatusFailed ||
		status == domain.TurnStatusUncertain
}

func (e *Engine) buildCopiedForkEvents(
	ctx context.Context,
	sourceEvents []domain.StreamEvent,
	plan forkCutoffPlan,
	srcWorkspaceDir string,
	dstWorkspaceDir string,
) []domain.NewStreamEvent {
	if plan.cutoffSeq <= 0 {
		return nil
	}

	copiedUploads := make(map[string]*domain.AttachmentRef)
	copyAttachments := func(atts []domain.AttachmentRef) []domain.AttachmentRef {
		if len(atts) == 0 || e.workspace == nil || srcWorkspaceDir == "" || dstWorkspaceDir == "" {
			return nil
		}
		var out []domain.AttachmentRef
		for _, att := range atts {
			if cached, ok := copiedUploads[att.ID]; ok {
				if cached != nil {
					out = append(out, *cached)
				}
				continue
			}
			copied, ok := e.copySingleForkUpload(ctx, srcWorkspaceDir, dstWorkspaceDir, att)
			if ok {
				cp := copied
				copiedUploads[att.ID] = &cp
				out = append(out, cp)
			} else {
				copiedUploads[att.ID] = nil
			}
		}
		return out
	}

	copied := make([]domain.NewStreamEvent, 0, len(sourceEvents))
	for _, ev := range sourceEvents {
		if ev.Seq > plan.cutoffSeq {
			break
		}
		if domain.HasSecretMarkerJSON(ev.PayloadJSON) {
			continue
		}
		switch ev.Kind {
		case domain.StreamEventKindMessage:
			var p domain.MessageEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) != nil {
				continue
			}
			p.Kind = domain.StreamEventKindMessage
			p.DeliveryAttemptID = ""
			p.CommandID = ""
			p.QueueMessageID = ""
			p.SecretFiles = nil
			if strings.EqualFold(p.Role, "user") {
				p.DeliveryState = domain.DeliveryStateDelivered
				p.Attachments = copyAttachments(p.Attachments)
			}
			raw, err := json.Marshal(p)
			if err != nil {
				continue
			}
			copied = append(copied, domain.NewStreamEvent{
				TurnID:      ev.TurnID,
				Kind:        domain.StreamEventKindMessage,
				PayloadJSON: raw,
				CreatedAt:   ev.CreatedAt,
			})

		case domain.StreamEventKindThinking:
			copied = append(copied, domain.NewStreamEvent{
				TurnID:      ev.TurnID,
				Kind:        domain.StreamEventKindThinking,
				PayloadJSON: append(json.RawMessage(nil), ev.PayloadJSON...),
				CreatedAt:   ev.CreatedAt,
			})

		case domain.StreamEventKindToolCall:
			var tc domain.ToolCallEventPayload
			if json.Unmarshal(ev.PayloadJSON, &tc) != nil || tc.SecretFile != nil {
				continue
			}
			tc.Kind = domain.StreamEventKindToolCall
			tc.ChildStreamID = ""
			raw, err := json.Marshal(tc)
			if err != nil {
				continue
			}
			copied = append(copied, domain.NewStreamEvent{
				TurnID:      ev.TurnID,
				Kind:        domain.StreamEventKindToolCall,
				PayloadJSON: raw,
				CreatedAt:   ev.CreatedAt,
			})

		case domain.StreamEventKindTurn:
			var tp domain.TurnEventPayload
			if json.Unmarshal(ev.PayloadJSON, &tp) != nil {
				continue
			}
			// Drop transient delivery-evidence turn events referencing source delivery attempts.
			if tp.DeliveryAttemptID != "" && tp.Status == "" {
				continue
			}
			tp.Kind = domain.StreamEventKindTurn
			tp.DeliveryAttemptID = ""
			tp.DeliveryState = ""
			tp.DeliveryEvidence = ""
			raw, err := json.Marshal(tp)
			if err != nil {
				continue
			}
			copied = append(copied, domain.NewStreamEvent{
				TurnID:      ev.TurnID,
				Kind:        domain.StreamEventKindTurn,
				PayloadJSON: raw,
				CreatedAt:   ev.CreatedAt,
			})

		case domain.StreamEventKindPlan, domain.StreamEventKindCompaction, domain.StreamEventKindHandoff:
			copied = append(copied, domain.NewStreamEvent{
				TurnID:      ev.TurnID,
				Kind:        ev.Kind,
				PayloadJSON: append(json.RawMessage(nil), ev.PayloadJSON...),
				CreatedAt:   ev.CreatedAt,
			})
		}
	}

	if plan.openTurnIDAtCutoff != "" {
		raw, err := json.Marshal(domain.TurnEventPayload{
			Kind:   domain.StreamEventKindTurn,
			Status: domain.TurnStatusCompleted,
		})
		if err == nil {
			ts := plan.lastEventTimeAtCutoff
			if ts.IsZero() {
				ts = time.Now().UTC()
			}
			copied = append(copied, domain.NewStreamEvent{
				TurnID:      plan.openTurnIDAtCutoff,
				Kind:        domain.StreamEventKindTurn,
				PayloadJSON: raw,
				CreatedAt:   ts,
			})
		}
	}

	return copied
}

func (e *Engine) copySingleForkUpload(
	ctx context.Context,
	srcSessionDir string,
	dstSessionDir string,
	att domain.AttachmentRef,
) (domain.AttachmentRef, bool) {
	if strings.TrimSpace(att.ID) == "" || e.workspace == nil {
		return domain.AttachmentRef{}, false
	}
	opener, ok := e.workspace.(interface {
		OpenUploadContent(ctx context.Context, sessionDir, attachmentID string) (domain.AttachmentRef, io.ReadCloser, error)
	})
	if !ok {
		return domain.AttachmentRef{}, false
	}
	meta, rc, err := opener.OpenUploadContent(ctx, srcSessionDir, att.ID)
	if err != nil {
		return domain.AttachmentRef{}, false
	}
	defer func() { _ = rc.Close() }()
	copied, err := e.workspace.PutUpload(ctx, dstSessionDir, meta.ID, meta.Name, meta.MimeType, rc)
	if err != nil {
		return domain.AttachmentRef{}, false
	}
	return copied, true
}
