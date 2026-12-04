package pi

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

var _ domain.DriverSession = (*Session)(nil)

var errTurnSettled = errors.New("pi turn already settled")

type turnWrite struct {
	cancel context.CancelFunc
}

type activeTurn struct {
	id       string
	started  bool
	stopping bool
	writes   map[*turnWrite]struct{}

	// Only the stdout reader updates observations. onExit runs after it drains.
	usage   *domain.TokenUsage
	result  turnResult
	attempt turnResult
	message messageState
	tools   map[string]domain.ToolCallEventPayload
}

// Session represents one Pi process and at most one active turn.
type Session struct {
	cfg  Config
	spec domain.LaunchSpec
	sink domain.DriverEventSink

	// ready publishes rpc to the stdout and exit callbacks after process start.
	ready    chan struct{}
	rpc      *rpcClient
	nativeID string

	// mu never guards a blocking write or a callback to the engine.
	mu         sync.Mutex
	turn       *activeTurn
	dialogs    map[string]*pendingDialog
	closed     bool
	closeReady chan struct{}
}

func newSession(cfg Config, spec domain.LaunchSpec, sink domain.DriverEventSink) *Session {
	return &Session{
		cfg: cfg, spec: spec, sink: sink,
		ready: make(chan struct{}), closeReady: make(chan struct{}),
		dialogs: make(map[string]*pendingDialog),
	}
}

func (s *Session) PID() int { return s.rpc.stdio.PID() }

func (s *Session) PGID() int { return s.rpc.stdio.PGID() }

func (s *Session) NativeSessionID() string { return s.nativeID }

func (s *Session) SendInput(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	params, err := buildInput(s.cfg.MaxFrameBytes, "prompt", s.spec.WorkspaceDir, input)
	if err != nil {
		return deliveryOutcome(false, err)
	}

	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		return deliveryOutcome(false, transport.ErrTransportClosed)
	case s.turn != nil:
		s.mu.Unlock()
		return conflict("turn_in_flight")
	}
	turn := &activeTurn{
		id: input.TurnID, writes: make(map[*turnWrite]struct{}),
		tools: make(map[string]domain.ToolCallEventPayload),
	}
	s.turn = turn
	s.mu.Unlock()
	return s.send(ctx, turn, "prompt", params, guard)
}

func (s *Session) Steer(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	s.mu.Lock()
	turn := s.turn
	rejection := s.steerRejection(turn, input.TurnID)
	s.mu.Unlock()
	if rejection.Err != nil {
		return rejection
	}

	params, err := buildInput(s.cfg.MaxFrameBytes, "steer", s.spec.WorkspaceDir, input)
	if err != nil {
		return deliveryOutcome(false, err)
	}
	return s.send(ctx, turn, "steer", params, guard)
}

func (s *Session) steerRejection(turn *activeTurn, id string) domain.DeliveryOutcome {
	switch {
	case s.closed:
		return deliveryOutcome(false, transport.ErrTransportClosed)
	case s.turn == nil:
		return conflict("no_active_turn")
	case turn != s.turn || !turn.started || (id != "" && turn.id != id):
		return conflict("turn_not_steerable")
	case turn.stopping:
		return conflict("turn_stopping")
	case len(s.dialogs) != 0:
		return conflict("dialog_pending")
	default:
		return domain.DeliveryOutcome{}
	}
}

func (s *Session) send(ctx context.Context, turn *activeTurn, command string, params map[string]any, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	primary := command == "prompt"
	writeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	writer := &turnWrite{cancel: cancel}

	s.mu.Lock()
	if !primary {
		if rejection := s.steerRejection(turn, turn.id); rejection.Err != nil {
			s.mu.Unlock()
			return rejection
		}
	} else if s.closed || s.turn != turn || turn.stopping {
		if s.turn == turn {
			s.turn = nil
		}
		s.mu.Unlock()
		return deliveryOutcome(false, domain.ErrLaunchSuperseded)
	}
	turn.writes[writer] = struct{}{}
	s.mu.Unlock()

	var rejection domain.DeliveryOutcome
	started := false
	withAttempt, onWriteStart := guard.WithWriteAttempt, guard.OnWriteStart
	guard.OnWriteStart = func() {
		started = true
		if onWriteStart != nil {
			onWriteStart()
		}
	}
	guard.WithWriteAttempt = func(write func()) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !primary && !started {
			rejection = s.steerRejection(turn, turn.id)
			if rejection.Err != nil {
				return rejection.Err
			}
		} else if s.closed || s.turn != turn || turn.stopping {
			return domain.ErrLaunchSuperseded
		}
		return withWriteAttempt(withAttempt, write)
	}

	var onPromptReply func(rpcReply, bool)
	if primary {
		onPromptReply = func(reply rpcReply, detached bool) {
			s.handlePromptReply(turn, reply, detached)
		}
	}
	_, written, err := s.rpc.call(ctx, writeCtx, command, params, guard, onPromptReply)
	outcome := deliveryOutcome(written, err)
	if !written && rejection.Err != nil {
		outcome = rejection
	}
	s.mu.Lock()
	delete(turn.writes, writer)
	if primary && outcome.State == domain.DeliveryStateNotSent && s.turn == turn {
		if !turn.started {
			s.turn = nil
		} else {
			// A started Pi turn contradicts a rejection. Its events still
			// belong to this input until Pi settles.
			outcome = domain.DeliveryOutcome{
				State: domain.DeliveryStateUncertain, ErrorCode: "invalid_response", Err: err,
			}
		}
	}
	s.mu.Unlock()
	return outcome
}

func (s *Session) StopTurn(ctx context.Context) error {
	s.mu.Lock()
	turn := s.turn
	if s.closed || turn == nil || turn.stopping {
		s.mu.Unlock()
		return nil
	}
	turn.stopping = true
	cancelWriters(turn)
	dialogs := s.takeDialogsLocked()
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, s.cfg.InterruptTimeout)
	defer cancel()
	s.cancelDialogs(ctx, dialogs)
	guard := domain.DeliveryGuard{BeforeWrite: func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.turn != turn || s.closed {
			return errTurnSettled
		}
		return nil
	}}
	_, _, err := s.rpc.call(ctx, ctx, "abort", nil, guard, nil)
	if errors.Is(err, errTurnSettled) {
		return nil
	}
	if err != nil {
		s.mu.Lock()
		if s.turn == turn {
			turn.stopping = false
		}
		s.mu.Unlock()
	}
	return err
}

func cancelWriters(turn *activeTurn) {
	for writer := range turn.writes {
		writer.cancel()
	}
}

func (s *Session) Close(ctx context.Context) error {
	s.mu.Lock()
	first := !s.closed
	var dialogs []*pendingDialog
	if first {
		s.closed = true
		if s.turn != nil {
			cancelWriters(s.turn)
		}
		dialogs = s.takeDialogsLocked()
	}
	s.mu.Unlock()

	if first {
		cancelCtx, cancel := context.WithTimeout(ctx, s.cfg.InterruptTimeout)
		s.cancelDialogs(cancelCtx, dialogs)
		cancel()
		close(s.closeReady)
	} else {
		select {
		case <-s.closeReady:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.rpc.stdio.Close(ctx)
}

func (s *Session) onExit(err error) {
	<-s.ready
	s.mu.Lock()
	explicitClose := s.closed
	if !explicitClose {
		s.closed = true
		close(s.closeReady)
	}
	turn := s.turn
	interrupted := turn != nil && (turn.stopping || explicitClose)
	if turn != nil {
		cancelWriters(turn)
	}
	s.mu.Unlock()
	if turn != nil {
		result := turnResult{aborted: interrupted}
		if !interrupted {
			result.stopReason = "error"
			result.message = "Pi exited before the turn settled"
			if err != nil {
				result.message = err.Error()
			}
		}
		s.finishTurn(turn, result)
	} else {
		s.mu.Lock()
		dialogs := s.takeDialogsLocked()
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
		s.cancelDialogs(ctx, dialogs)
		cancel()
	}
	if s.sink != nil {
		s.sink.OnProcessExit(context.Background(), s.spec.LaunchAttemptID, err)
	}
}

func withWriteAttempt(guard func(func()) error, write func()) error {
	if guard != nil {
		return guard(write)
	}
	write()
	return nil
}

func conflict(code string) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: code, Err: domain.ErrConflict}
}

func deliveryOutcome(written bool, err error) domain.DeliveryOutcome {
	if err == nil {
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}
	var rejected *commandError
	if errors.As(err, &rejected) {
		return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "pi_command_rejected", Err: err}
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
	case errors.Is(err, domain.ErrQueuePaused):
		code = "queue_paused"
	case errors.Is(err, transport.ErrTransportClosed):
		code = "transport_closed"
	case errors.Is(err, context.Canceled):
		code = "context_canceled"
	case errors.Is(err, context.DeadlineExceeded):
		code = "rpc_timeout"
	}
	state := domain.DeliveryStateNotSent
	if written {
		state = domain.DeliveryStateUncertain
		if code == "write_failed" {
			code = "write_interrupted"
		}
	}
	return domain.DeliveryOutcome{State: state, ErrorCode: code, Err: err}
}

func invalidInput(detail string) error {
	return fmt.Errorf("%w: %s", domain.ErrBadRequest, detail)
}

const eventTimeout = 5 * time.Second
