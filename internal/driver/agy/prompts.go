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
	attemptID        string
	writtenEmitted   bool
	ackedEmitted     bool
	registered       bool
	rpcCompleted     bool
	completedEmitted bool
	failedOrRejected bool
	settled          bool
}

type activeTurn struct {
	id                  string
	promptsInFlight     int
	writes              map[*promptWrite]struct{}
	steers              []*steerEntry
	waitCtx             context.Context
	cancelWait          context.CancelFunc
	primaryWritten      bool
	primaryObserved     bool
	primarySettled      bool
	primaryStopReason   string
	primaryFailed       bool
	primaryJournalSeen  bool
	acpCompaction       bool // protected by Session.eventMu
	steerWatcherStarted bool
	result              domain.TurnEventPayload
	stopping            bool
	thinking            bool
	usage               *domain.TokenUsage
	snapshotUsage       *domain.TokenUsage
	contextUsed         *int64
	contextLimit        *int64
	tools               map[string]toolSnapshot // protected by Session.eventMu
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
	params, err := buildPrompt(s.cfg.MaxWriteFrameBytes, s.NativeSessionID(), s.spec.WorkspaceDir, input)
	if err != nil {
		return writeOutcome(false, err)
	}

	s.eventMu.Lock()
	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		s.eventMu.Unlock()
		return writeOutcome(false, transport.ErrTransportClosed)
	case s.turn != nil:
		s.mu.Unlock()
		s.eventMu.Unlock()
		return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "turn_in_flight", Err: domain.ErrConflict}
	}
	waitCtx, cancelWait := context.WithCancel(context.Background())
	turn := &activeTurn{
		id: input.TurnID, waitCtx: waitCtx, cancelWait: cancelWait,
		writes: make(map[*promptWrite]struct{}), tools: make(map[string]toolSnapshot),
	}
	s.turn = turn
	nativeID := s.nativeID
	modelConfigID := s.modelConfigID
	thoughtConfigID := s.thoughtConfigID
	curModel := s.activeModelID
	curThinking := s.activeThinkingLevel
	writer := s.registerPromptLocked(ctx, turn)
	s.mu.Unlock()

	if s.parentJournalEnabled() && nativeID != "" {
		s.parentJournal.baseline(s.journalDir, nativeID)
	}
	s.eventMu.Unlock()

	if input.Settings != nil {
		if outcome, failed := s.applyTurnSettings(tr, turn, writer, nativeID, input.Settings, modelConfigID, thoughtConfigID, curModel, curThinking, guard); failed {
			return outcome
		}
	}

	return s.sendPrompt(tr, turn, writer, params, guard, true)
}

func (s *Session) applyTurnSettings(
	tr *transport.JsonRpcStdioTransport,
	turn *activeTurn,
	writer *promptWrite,
	nativeID string,
	settings *domain.TurnSettings,
	modelConfigID, thoughtConfigID, curModel, curThinking string,
	guard domain.DeliveryGuard,
) (domain.DeliveryOutcome, bool) {
	wantModel := strings.TrimSpace(settings.ModelID)
	wantThinking := strings.TrimSpace(settings.ThinkingLevel)
	needModel := wantModel != "" && wantModel != curModel
	needThinking := wantThinking != "" && (wantThinking != curThinking || needModel)
	if !needModel && !needThinking {
		return domain.DeliveryOutcome{}, false
	}

	abortBeforePrompt := func(err error) (domain.DeliveryOutcome, bool) {
		writer.cancel()
		s.mu.Lock()
		stoppingOrClosed := s.closed || turn.stopping
		s.mu.Unlock()
		s.finishPrompt(turn, writer, true, "", nil, transport.CallResult{})
		if stoppingOrClosed && errors.Is(err, context.Canceled) {
			err = domain.ErrLaunchSuperseded
		}
		return writeOutcome(false, err), true
	}

	withAttempt := guard.WithWriteAttempt
	setterGuard := domain.DeliveryGuard{
		BeforeWrite: func() error {
			s.mu.Lock()
			if s.closed || turn.stopping || s.turn != turn {
				s.mu.Unlock()
				return domain.ErrLaunchSuperseded
			}
			s.mu.Unlock()
			if guard.BeforeWrite != nil {
				return guard.BeforeWrite()
			}
			return nil
		},
		WithWriteAttempt: func(write func()) error {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.closed || turn.stopping || s.turn != turn {
				return domain.ErrLaunchSuperseded
			}
			if withAttempt != nil {
				return withAttempt(write)
			}
			write()
			return nil
		},
	}

	if needModel {
		updatedOpts, written, err := s.setConfigOption(writer.ctx, tr, nativeID, modelConfigID, "model", wantModel, setterTargetModel, "model", setterGuard)
		if err != nil {
			var rpcErr *transport.RPCError
			if written && !errors.As(err, &rpcErr) {
				s.mu.Lock()
				s.activeModelID = ""
				s.activeThinkingLevel = ""
				s.mu.Unlock()
			}
			return abortBeforePrompt(err)
		}
		curThinking = strings.TrimSpace(updatedOpts.thought.CurrentValue)
		s.mu.Lock()
		s.activeModelID = wantModel
		s.activeThinkingLevel = curThinking
		if updatedOpts.thought.ID != "" {
			thoughtConfigID = updatedOpts.thought.ID
			s.thoughtConfigID = updatedOpts.thought.ID
		}
		s.mu.Unlock()
		upsertCtx, cancelUpsert := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.emitRootStream(upsertCtx, wantModel)
		cancelUpsert()
		needThinking = wantThinking != "" && wantThinking != curThinking
	}

	if needThinking {
		if _, written, err := s.setConfigOption(writer.ctx, tr, nativeID, thoughtConfigID, "thought_level", wantThinking, setterTargetThought, "thought level", setterGuard); err != nil {
			var rpcErr *transport.RPCError
			if written && !errors.As(err, &rpcErr) {
				s.mu.Lock()
				s.activeThinkingLevel = ""
				s.mu.Unlock()
			}
			return abortBeforePrompt(err)
		}
		s.mu.Lock()
		s.activeThinkingLevel = wantThinking
		s.mu.Unlock()
	}

	return domain.DeliveryOutcome{}, false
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

	params, err := buildPrompt(s.cfg.MaxWriteFrameBytes, nativeID, s.spec.WorkspaceDir, input)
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
		if !primary && steer != nil && s.parentJournalEnabled() {
			s.startSteerJournalWatcher(turn)
		}
		go func() {
			s.emitPromptWritten(turn.id, attemptID, primary, steer)
			// The caller's context ends at delivery. ACP responses belong to
			// the turn until it settles or the transport is retired.
			s.finishPrompt(turn, nil, primary, attemptID, steer, pending.Wait(turn.waitCtx))
		}()
	}
	return writeOutcome(written, err)
}

func (s *Session) parentJournalEnabled() bool {
	return s.sink != nil && s.journalDir != "" &&
		(s.cfg.EnableJournalObserver == nil || *s.cfg.EnableJournalObserver)
}

func (turn *activeTurn) hasPendingSteerLocked() bool {
	for _, entry := range turn.steers {
		if !entry.registered && !entry.failedOrRejected {
			return true
		}
	}
	return false
}

func (s *Session) startSteerJournalWatcher(turn *activeTurn) {
	s.mu.Lock()
	if s.closed || s.turn != turn || turn.steerWatcherStarted {
		s.mu.Unlock()
		return
	}
	nativeID := s.nativeID
	if !validChildID(nativeID) {
		s.mu.Unlock()
		return
	}
	turn.steerWatcherStarted = true
	s.journalWG.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.journalWG.Done()
		cleared := false
		defer func() {
			if !cleared {
				s.mu.Lock()
				turn.steerWatcherStarted = false
				s.mu.Unlock()
			}
		}()
		ticker := time.NewTicker(journalPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-s.journalCtx.Done():
				return
			case <-turn.waitCtx.Done():
				return
			case <-ticker.C:
				s.eventMu.Lock()
				s.syncParentJournalLocked(turn, nativeID)
				s.eventMu.Unlock()
				s.mu.Lock()
				hasPending := s.turn == turn && !s.closed && turn.hasPendingSteerLocked()
				if !hasPending {
					turn.steerWatcherStarted = false
					cleared = true
				}
				s.mu.Unlock()
				if !hasPending {
					return
				}
			}
		}
	}()
}

// syncParentJournalLocked advances the parent transcript.jsonl reader,
// emits DeliveryEvidenceRegistered once agy appends steered USER_INPUT records,
// and emits completed compaction markers from confirmed system CHECKPOINT records
// when agy omits explicit ACP compaction updates.
// Caller must hold Session.eventMu.
func (s *Session) syncParentJournalLocked(turn *activeTurn, nativeID string) bool {
	if !s.parentJournalEnabled() || turn == nil || !validChildID(nativeID) {
		return false
	}
	s.mu.Lock()
	if s.turn != turn {
		s.mu.Unlock()
		return false
	}
	s.mu.Unlock()

	userInputs, checkpoints, active := s.parentJournal.advance(s.journalDir, nativeID)
	if userInputs == 0 && checkpoints == 0 {
		return active
	}
	emitCompaction := checkpoints > 0 && !turn.acpCompaction
	type steerEmit struct {
		attemptID    string
		needsWritten bool
	}
	var toEmit []steerEmit
	s.mu.Lock()
	sameTurn := s.turn == turn
	if sameTurn {
		if emitCompaction {
			// Drop stale pre-compaction context so terminal turn usage cannot
			// regress to pre-compaction numbers and identical post-compaction
			// usage_update samples are not deduplicated away.
			turn.contextUsed = nil
		}
		for userInputs > 0 {
			if !turn.primaryJournalSeen {
				turn.primaryJournalSeen = true
				userInputs--
				continue
			}
			var next *steerEntry
			for _, entry := range turn.steers {
				if !entry.registered && !entry.failedOrRejected {
					next = entry
					break
				}
			}
			if next == nil {
				break
			}
			next.registered = true
			needsWritten := false
			if !next.writtenEmitted {
				next.writtenEmitted = true
				needsWritten = true
			}
			toEmit = append(toEmit, steerEmit{
				attemptID:    next.attemptID,
				needsWritten: needsWritten,
			})
			userInputs--
		}
	}
	s.mu.Unlock()

	for _, item := range toEmit {
		if item.needsWritten {
			s.emitDeliveryEvidence(turn.id, item.attemptID, domain.DeliveryEvidenceWritten, "", nil)
		}
		s.emitDeliveryEvidence(turn.id, item.attemptID, domain.DeliveryEvidenceRegistered, "", nil)
	}
	// Some agy versions omit explicit compaction updates and only write a
	// system CHECKPOINT. Prefer explicit ACP reports and never forward the
	// private checkpoint text.
	if sameTurn && emitCompaction {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.endThinking(ctx, turn)
		for range checkpoints {
			_ = s.emit(ctx, "root", turn.id, domain.StreamEventKindCompaction, domain.CompactionEventPayload{
				Kind:  domain.StreamEventKindCompaction,
				Phase: domain.CompactionCompleted,
			})
		}
	}
	return active
}

type pendingEvidence struct {
	attemptID string
	evidence  domain.DeliveryEvidence
	errorCode string
}

func (s *Session) finishPrompt(turn *activeTurn, unwritten *promptWrite, primary bool, attemptID string, steer *steerEntry, result transport.CallResult) {
	defer s.turnWG.Done()
	s.eventMu.Lock()
	defer s.eventMu.Unlock()

	s.mu.Lock()
	if primary && !result.Written {
		if unwritten != nil {
			delete(turn.writes, unwritten)
		}
		if s.turn == turn {
			turn.promptsInFlight--
			// No command reached ACP and no steer can have been registered.
			turn.cancelWait()
			s.turn = nil
		}
		s.mu.Unlock()
		return
	}
	nativeID := s.nativeID
	s.mu.Unlock()
	journalActive := s.syncParentJournalLocked(turn, nativeID)

	s.mu.Lock()
	if unwritten != nil {
		delete(turn.writes, unwritten)
	}
	if s.turn != turn {
		s.mu.Unlock()
		return
	}
	turn.promptsInFlight--
	var outcome promptOutcome
	if result.Written {
		outcome = classifyPromptResult(primary, s.nativeID, result)
		turn.recordOutcome(primary, outcome)
	}
	terminal := turn.promptsInFlight == 0

	var toEmit []pendingEvidence
	if steer != nil {
		steer.settled = true
		if outcome.evidence != domain.DeliveryEvidenceCompleted {
			steer.failedOrRejected = true
			steer.completedEmitted = true
			if attemptID != "" && outcome.evidence != "" {
				toEmit = append(toEmit, pendingEvidence{
					attemptID: attemptID,
					evidence:  outcome.evidence,
					errorCode: outcome.evidenceErrorCode,
				})
			}
		} else {
			steer.rpcCompleted = true
			if journalActive && (!steer.registered || !turn.primarySettled || turn.stopping || s.explicitClose || turn.result.Status != domain.TurnStatusCompleted) {
				// agy settled the steer RPC before the journal recorded USER_INPUT,
				// while the primary prompt is still in flight, or after the turn
				// already failed/was cancelled. Defer Completed until the terminal
				// block below resolves the actual turn outcome; if not yet registered
				// and still in flight, emit Acknowledged and wait for the journal.
				if !terminal && !steer.registered && !steer.ackedEmitted && attemptID != "" {
					steer.ackedEmitted = true
					toEmit = append(toEmit, pendingEvidence{
						attemptID: attemptID,
						evidence:  domain.DeliveryEvidenceAcknowledged,
					})
				}
			} else {
				// Without an active journal, completion proves the RPC settled but
				// does not prove where the steer landed in transcript order.
				if !steer.completedEmitted && attemptID != "" {
					steer.completedEmitted = true
					toEmit = append(toEmit, pendingEvidence{
						attemptID: attemptID,
						evidence:  domain.DeliveryEvidenceCompleted,
					})
				}
			}
		}
	} else if attemptID != "" && outcome.evidence != "" {
		ev := outcome.evidence
		errCode := outcome.evidenceErrorCode
		if primary && ev == domain.DeliveryEvidenceUncertain && (turn.primaryObserved || turn.primaryJournalSeen) {
			ev = domain.DeliveryEvidenceRegistered
			errCode = ""
		}
		toEmit = append(toEmit, pendingEvidence{
			attemptID: attemptID,
			evidence:  ev,
			errorCode: errCode,
		})
	}

	var payload domain.TurnEventPayload
	var dialogs []*pendingDialog
	if terminal {
		turnCompleted := !turn.stopping && !s.explicitClose && turn.result.Status == domain.TurnStatusCompleted
		for _, entry := range turn.steers {
			if !entry.rpcCompleted || entry.completedEmitted || entry.attemptID == "" {
				continue
			}
			entry.completedEmitted = true
			if turnCompleted {
				if !entry.writtenEmitted {
					entry.writtenEmitted = true
					toEmit = append(toEmit, pendingEvidence{
						attemptID: entry.attemptID,
						evidence:  domain.DeliveryEvidenceWritten,
					})
				}
				toEmit = append(toEmit, pendingEvidence{
					attemptID: entry.attemptID,
					evidence:  domain.DeliveryEvidenceCompleted,
				})
			} else {
				errCode := outcome.evidenceErrorCode
				if errCode == "" {
					if turn.stopping || s.explicitClose || turn.result.Status == domain.TurnStatusInterrupted {
						errCode = deliveryErrPromptCancelled
					} else {
						errCode = deliveryErrPromptRPC
					}
				}
				toEmit = append(toEmit, pendingEvidence{
					attemptID: entry.attemptID,
					evidence:  domain.DeliveryEvidenceUncertain,
					errorCode: errCode,
				})
			}
		}
		payload, dialogs = s.detachTurnLocked(turn)
	}
	s.mu.Unlock()

	for _, item := range toEmit {
		s.emitDeliveryEvidence(turn.id, item.attemptID, item.evidence, item.errorCode, nil)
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
	if (turn.stopping || s.explicitClose) && turn.primaryWritten {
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
