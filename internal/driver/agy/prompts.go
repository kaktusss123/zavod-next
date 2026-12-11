package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

const (
	rpcInternalErrorCode = -32603
	waitingDialogPrefix  = "Can't add this prompt to session "
	waitingDialogSuffix  = ": the running prompt is waiting for a permission or question answer; answer it or send session/cancel, then send this prompt again"

	deliveryErrWaitingDialog   = "agy_prompt_waiting_dialog"
	deliveryErrPromptRPC       = "agy_prompt_rpc_error"
	deliveryErrPromptCancelled = "agy_prompt_cancelled"
	deliveryErrTransport       = "transport_error"
)

var errPromptSettled = errors.New("agy prompt already settled")

type promptWrite struct {
	ctx     context.Context
	cancel  context.CancelFunc
	started bool
}

type steerEntry struct {
	attemptID      string
	writtenEmitted bool
	registered     bool
	settled        bool
}

type activeTurn struct {
	id                string
	promptsInFlight   int
	writes            map[*promptWrite]struct{}
	steers            []*steerEntry
	waitCtx           context.Context
	cancelWait        context.CancelFunc
	primaryWritten    bool
	primarySettled    bool
	primaryStopReason string
	primaryFailed     bool
	result            domain.TurnEventPayload
	stopping          bool
	thinking          bool
	usage             *domain.TokenUsage
	snapshotUsage     *domain.TokenUsage
	contextUsed       *int64
	contextLimit      *int64
	tools             map[string]toolSnapshot // protected by Session.eventMu
}

type promptOutcome struct {
	turnPayload       domain.TurnEventPayload
	stopReason        string
	usage             usageWire
	provenRejection   bool
	evidence          domain.DeliveryEvidence
	evidenceErrorCode string
}

func (s *Session) SendInput(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	tr := s.tr.Load()
	if tr == nil {
		return writeOutcome(false, transport.ErrTransportClosed)
	}
	params, err := buildPrompt(s.cfg.MaxFrameBytes, s.NativeSessionID(), s.spec.WorkspaceDir, input)
	if err != nil {
		return writeOutcome(false, err)
	}

	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		return writeOutcome(false, transport.ErrTransportClosed)
	case s.turn != nil:
		s.mu.Unlock()
		return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "turn_in_flight", Err: domain.ErrConflict}
	}
	waitCtx, cancelWait := context.WithCancel(context.Background())
	turn := &activeTurn{
		id: input.TurnID, waitCtx: waitCtx, cancelWait: cancelWait,
		writes: make(map[*promptWrite]struct{}), tools: make(map[string]toolSnapshot),
	}
	s.turn = turn
	writer := s.registerPromptLocked(ctx, turn)
	s.mu.Unlock()

	return s.sendPrompt(tr, turn, writer, params, guard, true)
}

func (s *Session) Steer(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	tr := s.tr.Load()
	if tr == nil {
		return writeOutcome(false, transport.ErrTransportClosed)
	}
	s.mu.Lock()
	turn, nativeID := s.turn, s.nativeID
	rejection := s.steerRejectionLocked(turn, input.TurnID)
	s.mu.Unlock()
	if rejection.Err != nil {
		return rejection
	}

	params, err := buildPrompt(s.cfg.MaxFrameBytes, nativeID, s.spec.WorkspaceDir, input)
	if err != nil {
		return writeOutcome(false, err)
	}

	s.mu.Lock()
	rejection = s.steerRejectionLocked(turn, input.TurnID)
	if rejection.Err != nil {
		s.mu.Unlock()
		return rejection
	}
	writer := s.registerPromptLocked(ctx, turn)
	s.mu.Unlock()
	return s.sendPrompt(tr, turn, writer, params, guard, false)
}

func (s *Session) steerRejectionLocked(turn *activeTurn, turnID string) domain.DeliveryOutcome {
	if s.closed {
		return writeOutcome(false, transport.ErrTransportClosed)
	}
	code := ""
	switch {
	case s.turn == nil:
		code = "no_active_turn"
	case s.turn != turn || (turnID != "" && turnID != turn.id):
		code = "turn_not_steerable"
	case turn.stopping:
		code = "turn_stopping"
	case len(s.dialogs) != 0:
		code = "dialog_pending"
	case !turn.primaryWritten || turn.primaryFailed ||
		turn.result.Status == domain.TurnStatusFailed || turn.result.Status == domain.TurnStatusInterrupted:
		code = "turn_not_steerable"
	case turn.primarySettled && (turn.primaryStopReason != "end_turn" || turn.dispatchedPrompts() == 0):
		code = "turn_not_steerable"
	default:
		return domain.DeliveryOutcome{}
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: code, Err: domain.ErrConflict}
}

func (turn *activeTurn) dispatchedPrompts() int {
	count := turn.promptsInFlight
	for writer := range turn.writes {
		if !writer.started {
			count--
		}
	}
	return count
}

func (s *Session) registerPromptLocked(ctx context.Context, turn *activeTurn) *promptWrite {
	writeCtx, cancel := context.WithCancel(ctx)
	writer := &promptWrite{ctx: writeCtx, cancel: cancel}
	turn.writes[writer] = struct{}{}
	turn.promptsInFlight++
	s.turnWG.Add(1)
	return writer
}

func (s *Session) sendPrompt(tr *transport.JsonRpcStdioTransport, turn *activeTurn, writer *promptWrite, params promptParams, guard domain.DeliveryGuard, primary bool) domain.DeliveryOutcome {
	defer writer.cancel()
	attemptID := strings.TrimSpace(guard.DeliveryAttemptID)
	var rejection domain.DeliveryOutcome
	withAttempt, onWriteStart, onWriteComplete := guard.WithWriteAttempt, guard.OnWriteStart, guard.OnWriteComplete
	guard.OnWriteStart = func() {
		writer.started = true
		if onWriteStart != nil {
			onWriteStart()
		}
	}
	var steer *steerEntry
	guard.OnWriteComplete = func() {
		if !primary && attemptID != "" {
			steer = &steerEntry{attemptID: attemptID}
			turn.steers = append(turn.steers, steer)
		}
		if onWriteComplete != nil {
			onWriteComplete()
		}
	}
	guard.WithWriteAttempt = func(write func()) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !primary && !writer.started {
			rejection = s.steerRejectionLocked(turn, turn.id)
			if rejection.Err != nil {
				return rejection.Err
			}
		} else if s.closed || turn.stopping || s.turn != turn {
			// A frame already in the pipe must finish unless its delivery
			// authorization was revoked. Settlement of another prompt or
			// opening a dialog is only relevant at initial admission.
			return domain.ErrLaunchSuperseded
		}
		if withAttempt != nil {
			return withAttempt(write)
		}
		write()
		return nil
	}

	pending, written, err := tr.CallAsyncGuarded(writer.ctx, promptMethod, params, guard)
	s.mu.Lock()
	if written {
		delete(turn.writes, writer)
		if primary {
			turn.primaryWritten = err == nil
		}
	} else if !primary && rejection.Err == nil && errors.Is(err, context.Canceled) {
		// StopTurn can cancel a writer before the transport calls its guard.
		rejection = s.steerRejectionLocked(turn, turn.id)
	}
	s.mu.Unlock()

	switch {
	case !written:
		s.finishPrompt(turn, writer, primary, "", nil, transport.CallResult{})
		if rejection.Err != nil {
			return rejection
		}
	case err != nil:
		// A partial frame closes the transport. Leave a terminal event for
		// the uncertain delivery while the engine still owns the turn.
		go s.finishPrompt(turn, nil, primary, "", nil, transport.CallResult{Written: true, Err: err})
	default:
		go func() {
			s.emitPromptWritten(turn.id, attemptID, primary, steer)
			// The caller's context ends at delivery. ACP responses belong to
			// the turn until it settles or the transport is retired.
			s.finishPrompt(turn, nil, primary, attemptID, steer, pending.Wait(turn.waitCtx))
		}()
	}
	return writeOutcome(written, err)
}

func (s *Session) finishPrompt(turn *activeTurn, unwritten *promptWrite, primary bool, attemptID string, steer *steerEntry, result transport.CallResult) {
	defer s.turnWG.Done()
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	s.mu.Lock()
	if unwritten != nil {
		delete(turn.writes, unwritten)
	}
	if s.turn != turn {
		s.mu.Unlock()
		return
	}
	turn.promptsInFlight--
	if primary && !result.Written {
		// No command reached ACP and no steer can have been registered.
		turn.cancelWait()
		s.turn = nil
		s.mu.Unlock()
		return
	}
	var outcome promptOutcome
	if result.Written {
		outcome = classifyPromptResult(primary, s.nativeID, result)
		turn.recordOutcome(primary, outcome)
	}
	terminal := turn.promptsInFlight == 0
	var registerSelf string
	if steer != nil {
		steer.settled = true
		if outcome.evidence == domain.DeliveryEvidenceCompleted && !steer.registered {
			steer.registered = true
			registerSelf = attemptID
		}
	}
	var registerNext string
	var registerNextNeedsWritten bool
	if outcome.evidence == domain.DeliveryEvidenceCompleted && !terminal && turn.primarySettled {
		for _, entry := range turn.steers {
			if !entry.settled && !entry.registered {
				entry.registered = true
				registerNext = entry.attemptID
				if !entry.writtenEmitted {
					entry.writtenEmitted = true
					registerNextNeedsWritten = true
				}
				break
			}
		}
	}
	var payload domain.TurnEventPayload
	var dialogs []*pendingDialog
	if terminal {
		payload, dialogs = s.detachTurnLocked(turn)
	}
	s.mu.Unlock()

	if registerSelf != "" {
		s.emitDeliveryEvidence(turn.id, registerSelf, domain.DeliveryEvidenceRegistered, "", nil)
	}
	if attemptID != "" && outcome.evidence != "" {
		s.emitDeliveryEvidence(turn.id, attemptID, outcome.evidence, outcome.evidenceErrorCode, nil)
	}
	if registerNext != "" {
		if registerNextNeedsWritten {
			s.emitDeliveryEvidence(turn.id, registerNext, domain.DeliveryEvidenceWritten, "", nil)
		}
		s.emitDeliveryEvidence(turn.id, registerNext, domain.DeliveryEvidenceRegistered, "", nil)
	}
	if terminal {
		s.emitTerminal(turn, payload, dialogs)
	}
}

func isWaitingDialogRejection(rpcErr *transport.RPCError, nativeID string) bool {
	if rpcErr == nil || rpcErr.Code != rpcInternalErrorCode || nativeID == "" {
		return false
	}
	return rpcErr.Message == waitingDialogPrefix+nativeID+waitingDialogSuffix
}

func transportEvidenceErrorCode(err error) string {
	switch {
	case errors.Is(err, transport.ErrTransportClosed):
		return "transport_closed"
	case errors.Is(err, context.Canceled):
		return "context_canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "rpc_timeout"
	default:
		return deliveryErrTransport
	}
}

func classifyPromptResult(primary bool, nativeID string, result transport.CallResult) promptOutcome {
	if result.RPCError != nil {
		if !primary && isWaitingDialogRejection(result.RPCError, nativeID) {
			return promptOutcome{
				provenRejection:   true,
				evidence:          domain.DeliveryEvidenceRejected,
				evidenceErrorCode: deliveryErrWaitingDialog,
			}
		}
		return promptOutcome{
			turnPayload: domain.TurnEventPayload{
				Status:       domain.TurnStatusFailed,
				ErrorCode:    "agy_prompt_failed",
				ErrorMessage: result.RPCError.Error(),
			},
			evidence:          domain.DeliveryEvidenceFailed,
			evidenceErrorCode: deliveryErrPromptRPC,
		}
	}
	if result.Err != nil {
		return promptOutcome{
			turnPayload: domain.TurnEventPayload{
				Status:       domain.TurnStatusFailed,
				ErrorCode:    "agy_prompt_failed",
				ErrorMessage: result.Err.Error(),
			},
			evidence:          domain.DeliveryEvidenceUncertain,
			evidenceErrorCode: transportEvidenceErrorCode(result.Err),
		}
	}

	var response struct {
		StopReason string    `json:"stopReason"`
		Error      string    `json:"error"`
		Usage      usageWire `json:"usage"`
	}
	if json.Unmarshal(result.Result, &response) != nil {
		return promptOutcome{
			turnPayload: domain.TurnEventPayload{
				Status:       domain.TurnStatusFailed,
				ErrorCode:    "invalid_response",
				ErrorMessage: "Invalid ACP prompt response",
			},
			evidence:          domain.DeliveryEvidenceFailed,
			evidenceErrorCode: "invalid_response",
		}
	}

	out := promptOutcome{
		stopReason: response.StopReason,
		usage:      response.Usage,
	}
	switch {
	case response.StopReason == "cancelled" || response.StopReason == "canceled":
		out.turnPayload.Status = domain.TurnStatusInterrupted
		out.evidence = domain.DeliveryEvidenceUncertain
		out.evidenceErrorCode = deliveryErrPromptCancelled
	case response.Error != "":
		out.turnPayload.Status = domain.TurnStatusFailed
		out.turnPayload.ErrorCode = "agy_prompt_failed"
		out.turnPayload.ErrorMessage = response.Error
		out.evidence = domain.DeliveryEvidenceFailed
		out.evidenceErrorCode = "agy_prompt_failed"
	case response.StopReason == "end_turn":
		out.turnPayload.Status = domain.TurnStatusCompleted
		out.evidence = domain.DeliveryEvidenceCompleted
	default:
		out.turnPayload.Status = domain.TurnStatusFailed
		out.turnPayload.ErrorCode = "agy_prompt_stopped"
		out.turnPayload.ErrorMessage = fmt.Sprintf("ACP stopped the prompt with reason %q", response.StopReason)
		out.evidence = domain.DeliveryEvidenceFailed
		out.evidenceErrorCode = "agy_prompt_stopped"
	}
	return out
}

func (turn *activeTurn) recordOutcome(primary bool, outcome promptOutcome) {
	if outcome.provenRejection {
		return
	}
	payload := outcome.turnPayload
	if primary {
		turn.primarySettled = true
		turn.primaryStopReason = outcome.stopReason
		turn.primaryFailed = payload.Status == domain.TurnStatusFailed
	}
	outcome.usage.accumulate(&turn.usage)
	if turn.result.Status == "" || payload.Status == domain.TurnStatusInterrupted ||
		(payload.Status == domain.TurnStatusFailed && turn.result.Status == domain.TurnStatusCompleted) {
		turn.result = payload
	}
}

func (turn *activeTurn) finalUsage() *domain.TokenUsage {
	var out *domain.TokenUsage
	if turn.usage != nil {
		u := *turn.usage
		out = &u
	}
	if turn.snapshotUsage != nil {
		if out == nil {
			u := *turn.snapshotUsage
			out = &u
		} else {
			// Fill any fields reported only via session/update snapshots when
			// prompt replies omitted them (e.g. cancelled prompt replies).
			if out.InputTokens == 0 && turn.snapshotUsage.InputTokens > 0 {
				out.InputTokens = turn.snapshotUsage.InputTokens
			}
			if out.OutputTokens == 0 && turn.snapshotUsage.OutputTokens > 0 {
				out.OutputTokens = turn.snapshotUsage.OutputTokens
			}
			if out.CacheReadTokens == nil && turn.snapshotUsage.CacheReadTokens != nil {
				v := *turn.snapshotUsage.CacheReadTokens
				out.CacheReadTokens = &v
			}
			if out.CacheWriteTokens == nil && turn.snapshotUsage.CacheWriteTokens != nil {
				v := *turn.snapshotUsage.CacheWriteTokens
				out.CacheWriteTokens = &v
			}
			if out.TotalTokens == nil && turn.snapshotUsage.TotalTokens != nil {
				v := *turn.snapshotUsage.TotalTokens
				out.TotalTokens = &v
			}
		}
	}
	if turn.contextUsed != nil && turn.contextLimit != nil && *turn.contextUsed >= 0 && *turn.contextLimit > 0 {
		if out == nil {
			out = &domain.TokenUsage{}
		}
		used := *turn.contextUsed
		limit := *turn.contextLimit
		out.ContextUsed = &used
		out.ContextLimit = &limit
	}
	return out
}

func (s *Session) detachTurnLocked(turn *activeTurn) (domain.TurnEventPayload, []*pendingDialog) {
	s.turn = nil
	turn.cancelWait()
	payload := turn.result
	if turn.stopping && turn.primaryWritten {
		payload = domain.TurnEventPayload{Status: domain.TurnStatusInterrupted}
	}
	payload.Kind = domain.StreamEventKindTurn
	payload.OutcomeConfidence = domain.TurnOutcomeConfidenceConfirmed
	payload.Usage = turn.finalUsage()
	payload.RuntimeSettings = s.runtimeSettingsLocked()
	return payload, s.removeTurnDialogsLocked(turn)
}

func (s *Session) emitTerminal(turn *activeTurn, payload domain.TurnEventPayload, dialogs []*pendingDialog) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.endThinking(ctx, turn)
	for _, dlg := range dialogs {
		s.cancelOpenedDialog(ctx, dlg)
	}
	_ = s.emit(ctx, "root", turn.id, domain.StreamEventKindTurn, payload)
}

func (s *Session) emitPromptWritten(turnID, attemptID string, primary bool, steer *steerEntry) {
	if attemptID == "" {
		return
	}
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	var rs *domain.RuntimeSettings
	s.mu.Lock()
	if steer != nil {
		if steer.writtenEmitted {
			s.mu.Unlock()
			return
		}
		steer.writtenEmitted = true
	}
	if primary {
		rs = s.runtimeSettingsLocked()
	}
	s.mu.Unlock()
	s.emitDeliveryEvidence(turnID, attemptID, domain.DeliveryEvidenceWritten, "", rs)
}

func (s *Session) emitDeliveryEvidence(turnID, attemptID string, evidence domain.DeliveryEvidence, errorCode string, runtimeSettings *domain.RuntimeSettings) {
	if s.sink == nil || attemptID == "" {
		return
	}
	event, err := domain.NewDeliveryEvidenceEventWithRuntimeSettings(turnID, attemptID, evidence, errorCode, runtimeSettings)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.sink.OnEvent(ctx, event)
}
