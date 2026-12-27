package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

var _ domain.DriverSession = (*Session)(nil)

type pendingDialog struct {
	rawID       json.RawMessage
	idKey       string
	method      string
	params      json.RawMessage
	asyncTurnID string
	awaitingAck bool
}

type toolCallKey struct {
	threadID string
	itemID   string
}

type turnUsageKey struct {
	threadID string
	turnID   string
}

type turnUsageRecord struct {
	usage       *domain.TokenUsage
	latestTotal *tokenUsageBreakdown
}

type toolCallSnapshot struct {
	name          string
	category      domain.ToolCallCategory
	cwd           string
	output        string
	startedAt     *time.Time
	lastDeltaEmit time.Time
}

type childTurnError struct {
	turnID string
	err    turnErrorWire
}

type turnBinding struct {
	localTurnID   string
	nativeID      string
	sent          *domain.ExecutionSettings
	done          chan struct{}
	questionItems map[string]bool
}

// Session implements domain.DriverSession backed by a Codex app-server stdio process.
type Session struct {
	cfg  Config
	spec domain.LaunchSpec
	sink domain.DriverEventSink

	tr          atomic.Pointer[transport.JsonRpcStdioTransport]
	server      *appServer
	openPending bool // protected by server.driver.launchMu
	calls       context.Context
	cancelCalls context.CancelFunc

	metaMu          sync.RWMutex
	nativeSessionID string
	modelID         string
	closeReasonErr  error

	// turnMu protects turn/stop coordination and turn ID mapping; NEVER held across stdio I/O.
	turnMu                sync.Mutex
	activeTurn            *turnBinding
	activeTurnError       *turnErrorWire
	nativeTurnToCanonical map[string]string
	turnStateCh           chan struct{}
	interruptSent         bool
	interruptDone         chan struct{}
	interruptErr          error
	outcomeWG             sync.WaitGroup

	// eventMu protects stream routing, dialogs, tool calls, usage, observed thread settings, and child turn errors.
	eventMu           sync.Mutex
	streamByThread    map[string]string
	subagentStreams   map[string]domain.Stream
	threadObserved    map[string]*domain.ExecutionSettings
	childTurnErrors   map[string]childTurnError
	pendingDialogs    map[string]pendingDialog
	pendingByRPCID    map[string]string
	dialogsClosed     bool
	toolCalls         map[toolCallKey]*toolCallSnapshot
	turnUsage         map[turnUsageKey]turnUsageRecord
	turnUsageBaseline map[turnUsageKey]tokenUsageBreakdown
	threadTotalUsage  map[string]tokenUsageBreakdown
	threadContext     map[string]threadContext
	reasoningOpen     map[string]bool

	closeOnce sync.Once
	closeCh   chan struct{}
}

func newSession(cfg Config, spec domain.LaunchSpec, sink domain.DriverEventSink) *Session {
	return &Session{
		cfg:                   cfg,
		spec:                  spec,
		sink:                  sink,
		nativeTurnToCanonical: make(map[string]string),
		turnStateCh:           make(chan struct{}),
		streamByThread:        make(map[string]string),
		subagentStreams:       make(map[string]domain.Stream),
		threadObserved:        make(map[string]*domain.ExecutionSettings),
		childTurnErrors:       make(map[string]childTurnError),
		pendingDialogs:        make(map[string]pendingDialog),
		pendingByRPCID:        make(map[string]string),
		toolCalls:             make(map[toolCallKey]*toolCallSnapshot),
		turnUsage:             make(map[turnUsageKey]turnUsageRecord),
		turnUsageBaseline:     make(map[turnUsageKey]tokenUsageBreakdown),
		threadTotalUsage:      make(map[string]tokenUsageBreakdown),
		threadContext:         make(map[string]threadContext),
		reasoningOpen:         make(map[string]bool),
		closeCh:               make(chan struct{}),
	}
}

func (s *Session) setNativeThread(threadID, modelID string) {
	s.metaMu.Lock()
	s.nativeSessionID = threadID
	s.modelID = modelID
	s.metaMu.Unlock()

	s.eventMu.Lock()
	s.streamByThread[threadID] = "root"
	s.eventMu.Unlock()
}

func (s *Session) emitRootStream(ctx context.Context, modelID string) {
	if s.sink == nil {
		return
	}
	_ = s.sink.OnStreamUpsert(ctx, domain.Stream{
		ID:        "root",
		SessionID: s.spec.SessionID,
		Role:      domain.StreamRoleRoot,
		Title:     "Main",
		Harness:   HarnessName,
		ModelID:   modelID,
		Status:    domain.StreamStatusRunning,
		StartedAt: time.Now().UTC(),
	})
}

func (s *Session) PID() int {
	if tr := s.tr.Load(); tr != nil {
		return tr.PID()
	}
	return 0
}

func (s *Session) PGID() int {
	if tr := s.tr.Load(); tr != nil {
		return tr.PGID()
	}
	return 0
}

func (s *Session) NativeSessionID() string {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.nativeSessionID
}

// Recheck under the stdin lock. Close may have unsubscribed this thread
// while the write was queued, leaving the transport alive for another session.
func (s *Session) liveGuard(guard domain.DeliveryGuard) domain.DeliveryGuard {
	if s.server == nil {
		return guard
	}
	check := guard.BeforeWrite
	guard.BeforeWrite = func() error {
		if s.isClosing() {
			return transport.ErrTransportClosed
		}
		if check != nil {
			return check()
		}
		return nil
	}
	return guard
}

// SendInput starts a new Codex turn via turn/start with exact DeliveryOutcome classification.
func (s *Session) SendInput(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	tr := s.tr.Load()
	if tr == nil {
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: "transport_closed",
			Err:       transport.ErrTransportClosed,
		}
	}

	s.metaMu.RLock()
	threadID := s.nativeSessionID
	modelID := s.modelID
	s.metaMu.RUnlock()

	turnSpec := s.spec
	effectiveModel := modelID
	if input.Settings != nil {
		if m := strings.TrimSpace(input.Settings.ModelID); m != "" {
			effectiveModel = m
		}
		turnSpec.ThinkingLevel = strings.TrimSpace(input.Settings.ThinkingLevel)
		turnSpec.ServiceTier = strings.TrimSpace(input.Settings.ServiceTier)
	}

	params := newTurnStartParams(turnSpec, []userInput{}, threadID, guard.DeliveryAttemptID, effectiveModel)
	budget, err := newInputFrameBudget("turn/start", params, s.cfg.MaxWriteFrameBytes)
	if err == nil {
		params.Input, err = buildUserInputs(input, s.spec.WorkspaceDir, budget)
	}
	if err != nil {
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: classifyWriteErrCode(err),
			Err:       err,
		}
	}

	binding, tracker, err := s.beginTurnLaunch(input.TurnID, executionSettingsFromTurnStart(params))
	if err != nil {
		code := "turn_in_flight"
		if errors.Is(err, transport.ErrTransportClosed) {
			code = "transport_closed"
		}
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: code,
			Err:       err,
		}
	}
	defer tracker.finish()

	pending, written, err := tr.CallAsyncGuarded(ctx, "turn/start", params, s.liveGuard(guard))
	if err != nil {
		outcome := classifyCallFailure(transport.CallResult{Written: written, Err: err})
		if outcome.State == domain.DeliveryStateNotSent {
			s.abortTurnLaunch(binding)
		}
		return outcome
	}

	target := startCallTarget{
		binding:   binding,
		attemptID: guard.DeliveryAttemptID,
	}
	outcome := tracker.waitAndResolve(ctx, binding.done, pending, func(res transport.CallResult, late bool) domain.DeliveryOutcome {
		return s.resolveStartCall(target, res, late)
	})
	if outcome.State == domain.DeliveryStateDelivered && effectiveModel != "" && effectiveModel != modelID {
		s.metaMu.Lock()
		s.modelID = effectiveModel
		s.metaMu.Unlock()
		upsertCtx, cancelUpsert := context.WithTimeout(context.Background(), 5*time.Second)
		s.emitRootStream(upsertCtx, effectiveModel)
		cancelUpsert()
	}
	return outcome
}

// Steer injects additional user input into the currently active Codex turn via turn/steer.
func (s *Session) Steer(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	tr := s.tr.Load()
	if tr == nil {
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: "transport_closed",
			Err:       transport.ErrTransportClosed,
		}
	}

	s.turnMu.Lock()
	var expectedTurnID, canonicalTurnID string
	var turnDone <-chan struct{}
	if s.activeTurn != nil {
		expectedTurnID = s.activeTurn.nativeID
		canonicalTurnID = s.activeTurn.localTurnID
		if canonicalTurnID == "" {
			canonicalTurnID = expectedTurnID
		}
		turnDone = s.activeTurn.done
	}
	s.turnMu.Unlock()
	if expectedTurnID == "" {
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: "no_active_turn",
			Err:       domain.ErrConflict,
		}
	}

	if len(expectedTurnID) > maxNativeInputIDBytes {
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: "invalid_turn_id",
			Err:       fmt.Errorf("codex turn ID exceeds %d bytes", maxNativeInputIDBytes),
		}
	}

	threadID := s.NativeSessionID()
	params := turnSteerParams{
		ThreadID:            threadID,
		ClientUserMessageID: guard.DeliveryAttemptID,
		Input:               []userInput{},
		ExpectedTurnID:      expectedTurnID,
	}
	budget, err := newInputFrameBudget("turn/steer", params, s.cfg.MaxWriteFrameBytes)
	if err == nil {
		params.Input, err = buildUserInputs(input, s.spec.WorkspaceDir, budget)
	}
	if err != nil {
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: classifyWriteErrCode(err),
			Err:       err,
		}
	}

	var tracker deliveryTracker
	if guard.DeliveryAttemptID != "" || s.server != nil {
		var ok bool
		tracker, ok = s.beginDeliveryOutcome()
		if !ok {
			return domain.DeliveryOutcome{
				State:     domain.DeliveryStateNotSent,
				ErrorCode: "transport_closed",
				Err:       transport.ErrTransportClosed,
			}
		}
		defer tracker.finish()
	}

	pending, written, err := tr.CallAsyncGuarded(ctx, "turn/steer", params, s.liveGuard(guard))
	if err != nil {
		return classifyCallFailure(transport.CallResult{Written: written, Err: err})
	}

	target := steerCallTarget{
		expectedTurnID:  expectedTurnID,
		canonicalTurnID: canonicalTurnID,
		attemptID:       guard.DeliveryAttemptID,
	}
	return tracker.waitAndResolve(ctx, turnDone, pending, func(res transport.CallResult, _ bool) domain.DeliveryOutcome {
		return s.resolveSteerCall(target, res)
	})
}

// RespondDialog replies to a server request or steers a turn that asked asynchronously.
func (s *Session) RespondDialog(ctx context.Context, requestID string, answer []byte, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	tr := s.tr.Load()
	if tr == nil {
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: "transport_closed",
			Err:       transport.ErrTransportClosed,
		}
	}

	s.eventMu.Lock()
	dlg, ok := s.pendingDialogs[requestID]
	s.eventMu.Unlock()
	if !ok {
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: "dialog_not_found",
			Err:       domain.ErrNotFound,
		}
	}

	resultPayload, err := buildDialogResponse(dlg, answer)
	if err != nil {
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: "invalid_dialog_answer",
			Err:       err,
		}
	}

	withWriteAttempt := guard.WithWriteAttempt
	guard.WithWriteAttempt = func(write func()) error {
		// Native resolution or duplicate-ID abort can race with a response waiting for writable stdin.
		s.eventMu.Lock()
		defer s.eventMu.Unlock()
		if current, ok := s.pendingDialogs[requestID]; !ok || current.awaitingAck {
			return domain.ErrNotFound
		}
		if withWriteAttempt != nil {
			return withWriteAttempt(write)
		}
		write()
		return nil
	}
	onWriteComplete := guard.OnWriteComplete
	guard.OnWriteComplete = func() {
		if dlg.asyncTurnID != "" {
			dlg.awaitingAck = true
			s.pendingDialogs[requestID] = dlg
		} else {
			s.removePendingDialogLocked(requestID, dlg.idKey)
		}
		if onWriteComplete != nil {
			onWriteComplete()
		}
	}
	if params, ok := resultPayload.(turnSteerParams); ok {
		return s.sendAsyncAnswer(ctx, requestID, params, guard)
	}
	written, err := tr.RespondGuarded(ctx, dlg.rawID, resultPayload, s.liveGuard(guard))
	if err != nil {
		if errors.Is(err, transport.ErrFrameDiscarded) {
			// Failed answers are terminal in the engine. Retire just this
			// thread so the native dialog cannot wait forever for an answer.
			s.triggerBackgroundClose(err)
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: classifyWriteErrCode(err), Err: err}
		}
		if !written {
			code := classifyWriteErrCode(err)
			if errors.Is(err, domain.ErrNotFound) {
				code = "dialog_not_found"
			}
			return domain.DeliveryOutcome{
				State:     domain.DeliveryStateNotSent,
				ErrorCode: code,
				Err:       err,
			}
		}
		s.eventMu.Lock()
		s.removePendingDialogLocked(requestID, dlg.idKey)
		s.eventMu.Unlock()
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateUncertain,
			ErrorCode: "write_interrupted",
			Err:       err,
		}
	}

	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *Session) removePendingDialogLocked(requestID, idKey string) {
	delete(s.pendingDialogs, requestID)
	if s.pendingByRPCID[idKey] == requestID {
		delete(s.pendingByRPCID, idKey)
	}
}

func (s *Session) abortPendingDialogsLocked() []string {
	s.dialogsClosed = true
	if len(s.pendingDialogs) == 0 {
		clear(s.pendingByRPCID)
		return nil
	}
	canceled := make([]string, 0, len(s.pendingDialogs))
	for id := range s.pendingDialogs {
		canceled = append(canceled, id)
	}
	clear(s.pendingDialogs)
	clear(s.pendingByRPCID)
	return canceled
}

// StopTurn waits for a pending turn ID and then sends turn/interrupt.
// It stops waiting when the turn ends, the session closes, or the interrupt
// context expires. The engine can close the process if the interrupt fails.
func (s *Session) StopTurn(ctx context.Context) error {
	tr := s.tr.Load()
	if tr == nil {
		return nil
	}

	waitCtx := ctx
	var cancelWait context.CancelFunc
	if s.cfg.InterruptTimeout > 0 {
		waitCtx, cancelWait = context.WithTimeout(ctx, s.cfg.InterruptTimeout)
		defer cancelWait()
	}

	for {
		s.turnMu.Lock()
		var turnID string
		inFlight := s.activeTurn != nil
		if inFlight {
			turnID = s.activeTurn.nativeID
		}
		alreadySent := s.interruptSent
		doneCh := s.interruptDone

		if turnID != "" {
			if alreadySent {
				s.turnMu.Unlock()
				if doneCh == nil {
					return nil
				}
				select {
				case <-doneCh:
					s.turnMu.Lock()
					err := s.interruptErr
					s.turnMu.Unlock()
					return err
				case <-waitCtx.Done():
					return waitCtx.Err()
				case <-s.closeCh:
					return transport.ErrTransportClosed
				case <-tr.Done():
					return transport.ErrTransportClosed
				}
			}

			done := make(chan struct{})
			s.interruptSent = true
			s.interruptDone = done
			s.interruptErr = nil
			s.turnMu.Unlock()

			err := s.sendTurnInterrupt(waitCtx, tr, turnID)

			s.turnMu.Lock()
			s.interruptErr = err
			close(done)
			s.turnMu.Unlock()
			return err
		}

		if !inFlight {
			s.turnMu.Unlock()
			return nil
		}

		stateCh := s.turnStateCh
		s.turnMu.Unlock()

		select {
		case <-stateCh:
		case <-waitCtx.Done():
			return waitCtx.Err()
		case <-s.closeCh:
			return transport.ErrTransportClosed
		case <-tr.Done():
			return transport.ErrTransportClosed
		}
	}
}

// Close retires the session, terminating the process only for the last user.
func (s *Session) Close(ctx context.Context) error {
	s.signalClosing()
	if s.server != nil {
		return s.server.release(ctx, s)
	}

	if tr := s.tr.Load(); tr != nil {
		return tr.Close(ctx)
	}
	return nil
}

func (s *Session) signalClosing() {
	s.closeOnce.Do(func() {
		close(s.closeCh)
		if s.cancelCalls != nil {
			s.cancelCalls()
		}
	})
}

func (s *Session) beginTurnLaunch(localTurnID string, sent *domain.ExecutionSettings) (*turnBinding, deliveryTracker, error) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	select {
	case <-s.closeCh:
		return nil, deliveryTracker{}, transport.ErrTransportClosed
	default:
	}
	if s.activeTurn != nil {
		return nil, deliveryTracker{}, domain.ErrConflict
	}
	binding := &turnBinding{
		localTurnID: localTurnID,
		sent:        sent,
		done:        make(chan struct{}),
	}
	s.activeTurn = binding
	s.activeTurnError = nil
	s.interruptSent = false
	s.interruptDone = nil
	s.interruptErr = nil
	s.notifyTurnStateLocked()
	return binding, s.trackDeliveryOutcomeLocked(), nil
}

func (s *Session) abortTurnLaunch(binding *turnBinding) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.activeTurn != binding || binding.nativeID != "" {
		return
	}
	s.clearTurnLocked()
}

func (s *Session) onRootTurnStarted(turnID string) (*domain.ExecutionSettings, bool) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if !s.observeTurnIDLocked(turnID, nil) {
		return nil, false
	}
	return s.activeTurn.sent, true
}

// A non-nil expected binding restricts establishment to the turn/start call that created it.
// A notification (expected == nil) can establish the ID for the one pending start, but cannot
// reuse an ID that was already bound to another turn.
func (s *Session) observeTurnIDLocked(turnID string, expected *turnBinding) bool {
	if turnID == "" || s.activeTurn == nil || (expected != nil && s.activeTurn != expected) {
		return false
	}
	if s.activeTurn.nativeID != "" {
		return s.activeTurn.nativeID == turnID
	}
	if _, seen := s.nativeTurnToCanonical[turnID]; seen {
		return false
	}
	s.activeTurn.nativeID = turnID
	s.nativeTurnToCanonical[turnID] = s.activeTurn.localTurnID
	s.notifyTurnStateLocked()
	return true
}

func (s *Session) knownCanonicalTurnID(nativeTurnID string) (string, bool) {
	if nativeTurnID == "" {
		return "", false
	}
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	localID, ok := s.nativeTurnToCanonical[nativeTurnID]
	if !ok {
		return "", false
	}
	if localID != "" {
		return localID, true
	}
	return nativeTurnID, true
}

func (s *Session) canonicalTurnID(nativeTurnID string) string {
	if nativeTurnID == "" {
		return ""
	}
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if localID, ok := s.nativeTurnToCanonical[nativeTurnID]; ok && localID != "" {
		return localID
	}
	return nativeTurnID
}

func (s *Session) onRootTurnCompleted(turnID string) (*turnErrorWire, *domain.ExecutionSettings, bool) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if !s.observeTurnIDLocked(turnID, nil) {
		return nil, nil, false
	}
	turnErr := s.activeTurnError
	sent := s.activeTurn.sent
	s.clearTurnLocked()
	return turnErr, sent, true
}

func (s *Session) clearTurnLocked() {
	if s.activeTurn != nil && s.activeTurn.done != nil {
		close(s.activeTurn.done)
	}
	s.activeTurn = nil
	s.activeTurnError = nil
	s.interruptSent = false
	s.interruptDone = nil
	s.interruptErr = nil
	s.notifyTurnStateLocked()
}

func (s *Session) notifyTurnStateLocked() {
	close(s.turnStateCh)
	s.turnStateCh = make(chan struct{})
}

func (s *Session) sendTurnInterrupt(ctx context.Context, tr *transport.JsonRpcStdioTransport, turnID string) error {
	res := tr.Call(ctx, "turn/interrupt", turnInterruptParams{
		ThreadID: s.NativeSessionID(),
		TurnID:   turnID,
	}, nil)
	return res.Err
}

func classifyCallFailure(res transport.CallResult) domain.DeliveryOutcome {
	if !res.Written || errors.Is(res.Err, transport.ErrFrameDiscarded) {
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: classifyWriteErrCode(res.Err),
			Err:       res.Err,
		}
	}
	if res.RPCError != nil {
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: fmt.Sprintf("rpc_error_%d", res.RPCError.Code),
			Err:       res.Err,
		}
	}
	code := "transport_interrupted"
	if errors.Is(res.Err, context.DeadlineExceeded) {
		code = "rpc_timeout"
	} else if errors.Is(res.Err, context.Canceled) {
		code = "context_canceled"
	}
	return domain.DeliveryOutcome{
		State:     domain.DeliveryStateUncertain,
		ErrorCode: code,
		Err:       res.Err,
	}
}

func classifyWriteErrCode(err error) string {
	switch {
	case errors.Is(err, domain.ErrForbidden):
		return "forbidden"
	case errors.Is(err, domain.ErrBadRequest):
		return "bad_request"
	case errors.Is(err, domain.ErrPayloadTooLarge):
		return domain.DeliveryErrorPayloadTooLarge
	case errors.Is(err, domain.ErrLaunchSuperseded):
		return "launch_superseded"
	case errors.Is(err, domain.ErrQueuePaused):
		return "queue_paused"
	case errors.Is(err, transport.ErrTransportClosed):
		return "transport_closed"
	case errors.Is(err, context.Canceled):
		return "context_canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "context_deadline_exceeded"
	default:
		return "before_write_rejected"
	}
}
