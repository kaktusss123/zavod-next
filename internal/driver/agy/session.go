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

type activeTurn struct {
	id          string
	cancelWrite context.CancelFunc
	stopping    bool
	thinking    bool
	usage       *domain.TokenUsage
	tools       map[string]toolSnapshot
}

// Session owns one live ACP session and at most one outstanding prompt.
type Session struct {
	cfg   Config
	spec  domain.LaunchSpec
	sink  domain.DriverEventSink
	tr    atomic.Pointer[transport.JsonRpcStdioTransport]
	ready chan struct{}

	// mu never guards a blocking stdin write or a callback to the engine.
	mu          sync.Mutex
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

	writeCtx, cancelWrite := context.WithCancel(ctx)
	defer cancelWrite()
	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		return writeOutcome(false, transport.ErrTransportClosed)
	case s.turn != nil:
		s.mu.Unlock()
		return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "turn_in_flight", Err: domain.ErrConflict}
	}
	turn := &activeTurn{
		id: input.TurnID, cancelWrite: cancelWrite,
		tools: make(map[string]toolSnapshot),
	}
	s.turn = turn
	s.turnWG.Add(1)
	s.mu.Unlock()

	withAttempt := guard.WithWriteAttempt
	guard.WithWriteAttempt = func(write func()) error {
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
	}

	pending, written, err := tr.CallAsyncGuarded(writeCtx, promptMethod, params, guard)
	if err != nil {
		if written {
			// A partial frame closes the transport. Leave a terminal event for
			// the uncertain delivery while the engine still owns the turn.
			go s.finishPrompt(turn, transport.CallResult{Written: true, Err: err})
		} else {
			s.mu.Lock()
			s.turn = nil
			s.turnWG.Done()
			s.mu.Unlock()
		}
		return writeOutcome(written, err)
	}
	go func() {
		// The HTTP/request context owns delivery only. The prompt lives until
		// the ACP reply or transport exit, even if the caller disconnects.
		s.finishPrompt(turn, pending.Wait(context.Background()))
	}()
	return writeOutcome(true, nil)
}

func (*Session) Steer(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{
		State: domain.DeliveryStateNotSent, ErrorCode: "unsupported_capability", Err: domain.ErrUnsupportedCapability,
	}
}

func (s *Session) finishPrompt(turn *activeTurn, result transport.CallResult) {
	defer s.turnWG.Done()
	payload := domain.TurnEventPayload{Kind: domain.StreamEventKindTurn}
	var response struct {
		StopReason string    `json:"stopReason"`
		Error      string    `json:"error"`
		Usage      usageWire `json:"usage"`
	}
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

	s.mu.Lock()
	s.turn = nil
	response.Usage.apply(&turn.usage)
	payload.Usage = turn.usage
	dialogs := s.removeTurnDialogsLocked(turn)
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.endThinking(ctx, turn)
	for _, dlg := range dialogs {
		s.cancelOpenedDialog(ctx, dlg)
	}
	s.emit(ctx, "root", turn.id, domain.StreamEventKindTurn, payload)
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
	s.mu.Unlock()

	// Release a writer parked on a full pipe before sending cancel. A fully
	// sent prompt waits for its result independently of this write context.
	turn.cancelWrite()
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
	if s.closed {
		return
	}
	s.closed = true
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
