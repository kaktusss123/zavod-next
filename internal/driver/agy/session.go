package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

var _ domain.DriverSession = (*Session)(nil)

var errPromptSettled = errors.New("agy prompt already settled")

type promptWrite struct {
	ctx     context.Context
	cancel  context.CancelFunc
	started bool
}

type activeTurn struct {
	id                string
	promptsInFlight   int
	writes            map[*promptWrite]struct{}
	waitCtx           context.Context
	cancelWait        context.CancelFunc
	primaryWritten    bool
	primarySettled    bool
	primaryStopReason string
	primaryFailed     bool
	steerSettleTimer  *time.Timer
	result            domain.TurnEventPayload
	stopping          bool
	thinking          bool
	usage             *domain.TokenUsage
	tools             map[string]toolSnapshot
}

// Session owns one live ACP session. All outstanding prompts belong to the same turn.
type Session struct {
	cfg   Config
	spec  domain.LaunchSpec
	sink  domain.DriverEventSink
	tr    atomic.Pointer[transport.JsonRpcStdioTransport]
	ready chan struct{}

	// mu never guards a blocking stdin write or a callback to the engine.
	mu          sync.Mutex
	eventMu     sync.Mutex // orders ACP updates with terminal events, including watchdog expiry
	nativeID    string
	closed      bool
	turn        *activeTurn
	turnWG      sync.WaitGroup
	dialogs     map[string]*pendingDialog
	dialogByRPC map[string]string
	dialogSeq   uint64

	journalDir    string
	journalCtx    context.Context
	journalCancel context.CancelFunc
	journals      map[string]string
	journalWG     sync.WaitGroup
	drained       chan struct{}
}

func newSession(cfg Config, spec domain.LaunchSpec, sink domain.DriverEventSink, journalDir string) *Session {
	journalCtx, journalCancel := context.WithCancel(context.Background())
	return &Session{
		cfg: cfg, spec: spec, sink: sink, ready: make(chan struct{}),
		dialogs: make(map[string]*pendingDialog), dialogByRPC: make(map[string]string),
		journalDir: journalDir, journalCtx: journalCtx, journalCancel: journalCancel,
		journals: make(map[string]string), drained: make(chan struct{}),
	}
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
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nativeID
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
	case !turn.primaryWritten || turn.primaryFailed:
		code = "turn_not_steerable"
	case turn.primarySettled && (turn.primaryStopReason != "end_turn" || turn.dispatchedPrompts() != 1):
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
	var rejection domain.DeliveryOutcome
	withAttempt, onWriteStart := guard.WithWriteAttempt, guard.OnWriteStart
	guard.OnWriteStart = func() {
		writer.started = true
		if onWriteStart != nil {
			onWriteStart()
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
		s.finishPrompt(turn, writer, primary, transport.CallResult{})
		if rejection.Err != nil {
			return rejection
		}
	case err != nil:
		// A partial frame closes the transport. Leave a terminal event for
		// the uncertain delivery while the engine still owns the turn.
		go s.finishPrompt(turn, nil, primary, transport.CallResult{Written: true, Err: err})
	default:
		go func() {
			// The caller's context ends at delivery. ACP responses belong to
			// the turn until it settles or the transport is retired.
			s.finishPrompt(turn, nil, primary, pending.Wait(turn.waitCtx))
		}()
	}
	return writeOutcome(written, err)
}

func (s *Session) finishPrompt(turn *activeTurn, unwritten *promptWrite, primary bool, result transport.CallResult) {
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
	if result.Written {
		turn.recordResult(primary, result)
	}
	if turn.promptsInFlight != 0 {
		if turn.primarySettled && turn.steerSettleTimer == nil {
			turn.steerSettleTimer = time.AfterFunc(s.cfg.SteerSettleTimeout, func() {
				s.expireSteer(turn)
			})
		}
		s.mu.Unlock()
		return
	}
	payload, dialogs := s.detachTurnLocked(turn)
	s.mu.Unlock()
	s.emitTerminal(turn, payload, dialogs)
}

func (turn *activeTurn) recordResult(primary bool, result transport.CallResult) {
	var response struct {
		StopReason string    `json:"stopReason"`
		Error      string    `json:"error"`
		Usage      usageWire `json:"usage"`
	}
	var payload domain.TurnEventPayload
	switch {
	case result.Err != nil:
		payload.Status = domain.TurnStatusFailed
		payload.ErrorCode = "agy_prompt_failed"
		payload.ErrorMessage = result.Err.Error()
	case json.Unmarshal(result.Result, &response) != nil:
		payload.Status = domain.TurnStatusFailed
		payload.ErrorCode = "invalid_response"
		payload.ErrorMessage = "Invalid ACP prompt response"
	case response.StopReason == "cancelled" || response.StopReason == "canceled":
		payload.Status = domain.TurnStatusInterrupted
	case response.Error != "":
		payload.Status = domain.TurnStatusFailed
		payload.ErrorCode = "agy_prompt_failed"
		payload.ErrorMessage = response.Error
	case response.StopReason == "end_turn":
		payload.Status = domain.TurnStatusCompleted
	default:
		payload.Status = domain.TurnStatusFailed
		payload.ErrorCode = "agy_prompt_stopped"
		payload.ErrorMessage = fmt.Sprintf("ACP stopped the prompt with reason %q", response.StopReason)
	}
	if primary {
		turn.primarySettled = true
		turn.primaryStopReason = response.StopReason
		turn.primaryFailed = payload.Status == domain.TurnStatusFailed
	}
	response.Usage.apply(&turn.usage)
	if turn.result.Status == "" || payload.Status == domain.TurnStatusInterrupted ||
		(payload.Status == domain.TurnStatusFailed && turn.result.Status == domain.TurnStatusCompleted) {
		turn.result = payload
	}
}

func (s *Session) detachTurnLocked(turn *activeTurn) (domain.TurnEventPayload, []*pendingDialog) {
	s.turn = nil
	if turn.steerSettleTimer != nil {
		turn.steerSettleTimer.Stop()
	}
	turn.cancelWait()
	payload := turn.result
	if turn.stopping && turn.primaryWritten {
		payload = domain.TurnEventPayload{Status: domain.TurnStatusInterrupted}
	}
	payload.Kind = domain.StreamEventKindTurn
	payload.Usage = turn.usage
	return payload, s.removeTurnDialogsLocked(turn)
}

func (s *Session) emitTerminal(turn *activeTurn, payload domain.TurnEventPayload, dialogs []*pendingDialog) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.endThinking(ctx, turn)
	for _, dlg := range dialogs {
		s.cancelOpenedDialog(ctx, dlg)
	}
	s.emit(ctx, "root", turn.id, domain.StreamEventKindTurn, payload)
}

func (s *Session) expireSteer(turn *activeTurn) {
	s.eventMu.Lock()
	s.mu.Lock()
	if s.turn != turn || s.closed {
		s.mu.Unlock()
		s.eventMu.Unlock()
		return
	}
	// Late updates from the abandoned prompt have no turn address. Retire
	// this transport before another turn can be admitted to it.
	s.turnWG.Add(1)
	s.beginCloseLocked()
	if turn.result.Status == domain.TurnStatusCompleted {
		turn.result = domain.TurnEventPayload{
			Status: domain.TurnStatusFailed, ErrorCode: "agy_steer_timeout",
			ErrorMessage: "ACP steering prompt did not settle",
		}
	}
	payload, dialogs := s.detachTurnLocked(turn)
	s.mu.Unlock()
	s.emitTerminal(turn, payload, dialogs)
	s.eventMu.Unlock()
	s.turnWG.Done()

	tr := s.tr.Load()
	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.CloseGrace+3*time.Second)
	defer cancel()
	_ = tr.Close(ctx)
}

func (s *Session) StopTurn(ctx context.Context) error {
	tr := s.tr.Load()
	if tr == nil {
		return nil
	}
	s.mu.Lock()
	turn := s.turn
	if turn == nil || turn.stopping || s.closed {
		s.mu.Unlock()
		return nil
	}
	turn.stopping = true
	nativeID := s.nativeID
	// Release writers parked on a full pipe before sending cancel. Fully
	// sent prompts wait independently of their write contexts.
	for writer := range turn.writes {
		writer.cancel()
	}
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, s.cfg.InterruptTimeout)
	defer cancel()
	_, err := tr.Notify(ctx, "session/cancel", sessionRef{nativeID}, func() error {
		// The transport owns its write semaphore here. A later prompt
		// cannot reach the agent between this check and the cancellation.
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.turn != turn {
			return errPromptSettled
		}
		return nil
	})
	if errors.Is(err, errPromptSettled) {
		return nil
	}
	s.mu.Lock()
	if err != nil {
		turn.stopping = false
		s.mu.Unlock()
		return err
	}
	dialogs := s.removeTurnDialogsLocked(turn)
	s.mu.Unlock()
	for _, dlg := range dialogs {
		go s.cancelNativeDialog(dlg)
	}
	return nil
}

func (s *Session) Close(ctx context.Context) error {
	s.beginClose()
	if tr := s.tr.Load(); tr != nil {
		if err := tr.Close(ctx); err != nil {
			return err
		}
	}
	select {
	case <-s.drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Session) beginClose() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beginCloseLocked()
}

func (s *Session) beginCloseLocked() {
	if s.closed {
		return
	}
	s.closed = true
	if turn := s.turn; turn != nil {
		for writer := range turn.writes {
			writer.cancel()
		}
	}
	s.journalCancel()
	go func() {
		// Once closed, neither writer can register new work. Wait for the
		// terminal event before handing retirement back to the engine.
		s.turnWG.Wait()
		s.journalWG.Wait()
		close(s.drained)
	}()
}

func (s *Session) handleProcessExit(err error) {
	s.beginClose()
	// The transport wakes pending prompt waiters before reporting exit.
	// Deliver their terminal events before releasing the runtime lease.
	s.turnWG.Wait()
	if s.sink != nil {
		s.sink.OnProcessExit(context.Background(), s.spec.LaunchAttemptID, err)
	}
}

func writeOutcome(written bool, err error) domain.DeliveryOutcome {
	if err == nil {
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}
	if written {
		return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain, ErrorCode: "write_interrupted", Err: err}
	}
	code := "write_failed"
	switch {
	case errors.Is(err, domain.ErrPayloadTooLarge):
		code = domain.DeliveryErrorPayloadTooLarge
	case errors.Is(err, domain.ErrBadRequest):
		code = "bad_request"
	case errors.Is(err, domain.ErrForbidden):
		code = "forbidden"
	case errors.Is(err, domain.ErrLaunchSuperseded):
		code = "launch_superseded"
	case errors.Is(err, transport.ErrTransportClosed):
		code = "transport_closed"
	case errors.Is(err, context.Canceled):
		code = "context_canceled"
	case errors.Is(err, context.DeadlineExceeded):
		code = "rpc_timeout"
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: code, Err: err}
}
