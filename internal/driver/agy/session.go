package agy

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

var _ domain.DriverSession = (*Session)(nil)

// Session owns one live ACP session. All outstanding prompts belong to the same turn.
type Session struct {
	cfg   Config
	spec  domain.LaunchSpec
	sink  domain.DriverEventSink
	tr    atomic.Pointer[transport.JsonRpcStdioTransport]
	ready chan struct{}

	// mu never guards a blocking stdin write or a callback to the engine.
	mu                 sync.Mutex
	eventMu            sync.Mutex // orders ACP updates with delivery evidence and terminal events
	nativeID           string
	observed           *domain.ExecutionSettings // immutable once stored; replaced wholesale
	observedSeq        uint64
	closed             bool
	closeErr           error
	turn               *activeTurn
	turnWG             sync.WaitGroup
	completedToolTurns map[string][]string          // protected by eventMu; ordered distinct prior turns per toolCallId
	uncertainToolCalls map[string]toolSecretHistory // protected by eventMu; prior secret/uncertain state per toolCallId
	dialogs            map[string]*pendingDialog
	dialogByRPC        map[string]string
	dialogSeq          uint64

	journalDir    string
	journalCtx    context.Context
	journalCancel context.CancelFunc
	journals      map[string]string
	journalWG     sync.WaitGroup
	drained       chan struct{}
}

func newSession(cfg Config, spec domain.LaunchSpec, sink domain.DriverEventSink, journalDir string) *Session {
	journalCtx, journalCancel := context.WithCancel(context.Background())
	completedToolTurns := make(map[string][]string)
	uncertainToolCalls := make(map[string]toolSecretHistory)
	if spec.NativeSessionID != "" {
		for toolCallID, turns := range spec.PriorToolCallTurns {
			for _, turnID := range turns {
				completedToolTurns[toolCallID] = appendUniqueString(completedToolTurns[toolCallID], turnID)
			}
		}
		for _, toolCallID := range spec.PriorSecretToolCallIDs {
			if toolCallID != "" {
				// Preloaded IDs enforce protection only; never grant reuse exception without local launch proof.
				uncertainToolCalls[toolCallID] = toolSecretHistory{ambiguous: true}
			}
		}
	}
	return &Session{
		cfg: cfg, spec: spec, sink: sink, ready: make(chan struct{}),
		completedToolTurns: completedToolTurns,
		uncertainToolCalls: uncertainToolCalls,
		dialogs:            make(map[string]*pendingDialog), dialogByRPC: make(map[string]string),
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
	s.mu.Lock()
	s.beginCloseLocked()
	closeErr := s.closeErr
	s.mu.Unlock()
	// The transport wakes pending prompt waiters before reporting exit.
	// Deliver their terminal events before releasing the runtime lease.
	s.turnWG.Wait()
	if closeErr != nil {
		if err == nil {
			err = closeErr
		} else {
			err = fmt.Errorf("%w: %w", closeErr, err)
		}
	}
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
