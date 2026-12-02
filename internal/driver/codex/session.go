package codex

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

type pendingDialog struct {
	rawID  json.RawMessage
	method string
}

type toolCallSnapshot struct {
	name     string
	category domain.ToolCallCategory
	cwd      string
	summary  string
	rawArgs  string
	output   string
}

// Session implements domain.DriverSession backed by a Codex app-server stdio process.
type Session struct {
	cfg  Config
	spec domain.LaunchSpec
	sink domain.DriverEventSink

	tr      atomic.Pointer[transport.JsonRpcStdioTransport]
	started atomic.Bool

	metaMu          sync.RWMutex
	nativeSessionID string
	modelID         string

	// turnMu protects turn/stop coordination and is NEVER held across stdio I/O.
	turnMu             sync.Mutex
	turnSeq            uint64
	turnInFlight       bool
	activeTurnID       string
	interruptRequested bool
	interruptSent      bool
	escalationCancel   context.CancelFunc

	// eventMu protects stream routing, dialogs, tool call accumulators, and token usage.
	eventMu        sync.Mutex
	streamByThread map[string]string
	pendingDialogs map[string]pendingDialog
	toolCalls      map[string]*toolCallSnapshot
	turnUsage      map[string]*domain.TokenUsage

	bgWG      sync.WaitGroup
	closeOnce sync.Once
	closeCh   chan struct{}
}

func newSession(cfg Config, spec domain.LaunchSpec, sink domain.DriverEventSink) *Session {
	return &Session{
		cfg:            cfg,
		spec:           spec,
		sink:           sink,
		streamByThread: make(map[string]string),
		pendingDialogs: make(map[string]pendingDialog),
		toolCalls:      make(map[string]*toolCallSnapshot),
		turnUsage:      make(map[string]*domain.TokenUsage),
		closeCh:        make(chan struct{}),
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

	approvalPolicy, _, policy := resolveApprovalAndSandbox(s.spec.PermissionMode, s.spec.WorkspaceDir, s.spec.Projects)
	params := turnStartParams{
		ThreadID:            threadID,
		ClientUserMessageID: input.TurnID,
		Input:               buildUserInputs(input, s.spec.WorkspaceDir),
		Cwd:                 s.spec.WorkspaceDir,
		ApprovalPolicy:      approvalPolicy,
		SandboxPolicy:       policy,
		Model:               modelID,
		Effort:              s.spec.ThinkingLevel,
	}

	seq := s.beginTurnLaunch()
	res := tr.Call(ctx, "turn/start", params, guard.BeforeWrite)
	if res.Err != nil {
		s.abortTurnLaunch(seq)
		return classifyCallFailure(res)
	}

	var resp turnStartResponse
	if len(res.Result) > 0 && json.Unmarshal(res.Result, &resp) == nil && resp.Turn.ID != "" {
		s.onTurnIDObserved(resp.Turn.ID)
	}

	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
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
	expectedTurnID := s.activeTurnID
	s.turnMu.Unlock()
	if expectedTurnID == "" {
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: "no_active_turn",
			Err:       domain.ErrConflict,
		}
	}

	params := turnSteerParams{
		ThreadID:            s.NativeSessionID(),
		ClientUserMessageID: input.TurnID,
		Input:               buildUserInputs(input, s.spec.WorkspaceDir),
		ExpectedTurnID:      expectedTurnID,
	}

	res := tr.Call(ctx, "turn/steer", params, guard.BeforeWrite)
	if res.Err != nil {
		return classifyCallFailure(res)
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

// RespondDialog writes the JSON-RPC response for a server-initiated approval/input request.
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

	resultPayload, err := buildDialogResponse(dlg.method, answer)
	if err != nil {
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateNotSent,
			ErrorCode: "invalid_dialog_answer",
			Err:       err,
		}
	}

	written, err := tr.Respond(ctx, dlg.rawID, resultPayload, guard.BeforeWrite)
	if err != nil {
		if !written {
			return domain.DeliveryOutcome{
				State:     domain.DeliveryStateNotSent,
				ErrorCode: classifyWriteErrCode(err),
				Err:       err,
			}
		}
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateUncertain,
			ErrorCode: "write_interrupted",
			Err:       err,
		}
	}

	s.eventMu.Lock()
	delete(s.pendingDialogs, requestID)
	s.eventMu.Unlock()

	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

// StopTurn interrupts the active turn without blocking on SendInput.
// If turn/start has not yielded a turnId yet, StopTurn records the interrupt
// intent and immediately dispatches turn/interrupt once turnId arrives (or
// escalates by closing the process after InterruptTimeout).
func (s *Session) StopTurn(ctx context.Context) error {
	tr := s.tr.Load()
	if tr == nil {
		return nil
	}

	s.turnMu.Lock()
	turnID := s.activeTurnID
	inFlight := s.turnInFlight
	alreadySent := s.interruptSent
	seq := s.turnSeq

	if turnID != "" {
		s.interruptRequested = true
		if alreadySent {
			s.turnMu.Unlock()
			return nil
		}
		s.interruptSent = true
		s.cancelEscalationLocked()
		s.turnMu.Unlock()
		return s.sendTurnInterrupt(ctx, tr, turnID)
	}

	if !inFlight {
		s.turnMu.Unlock()
		return nil
	}

	// Turn is starting but turnId has not arrived yet: record intent and arm escalation.
	s.interruptRequested = true
	if s.escalationCancel == nil {
		escCtx, cancel := context.WithTimeout(context.Background(), s.cfg.InterruptTimeout)
		s.escalationCancel = cancel
		s.bgWG.Add(1)
		go s.runInterruptEscalation(escCtx, seq)
	}
	s.turnMu.Unlock()
	return nil
}

// Close idempotently terminates the Codex process and waits for background helpers.
func (s *Session) Close(ctx context.Context) error {
	s.closeOnce.Do(func() {
		close(s.closeCh)
		s.turnMu.Lock()
		s.cancelEscalationLocked()
		s.turnMu.Unlock()
	})

	var closeErr error
	if tr := s.tr.Load(); tr != nil {
		closeErr = tr.Close(ctx)
	}

	waitDone := make(chan struct{})
	go func() {
		s.bgWG.Wait()
		close(waitDone)
	}()

	select {
	case <-waitDone:
		return closeErr
	case <-ctx.Done():
		if closeErr != nil {
			return closeErr
		}
		return ctx.Err()
	}
}

func (s *Session) beginTurnLaunch() uint64 {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	s.turnSeq++
	s.turnInFlight = true
	s.activeTurnID = ""
	s.interruptRequested = false
	s.interruptSent = false
	s.cancelEscalationLocked()
	return s.turnSeq
}

func (s *Session) abortTurnLaunch(seq uint64) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.turnSeq != seq || s.activeTurnID != "" {
		return
	}
	s.turnInFlight = false
	s.interruptRequested = false
	s.interruptSent = false
	s.cancelEscalationLocked()
}

func (s *Session) onTurnIDObserved(turnID string) {
	if turnID == "" {
		return
	}

	s.turnMu.Lock()
	s.turnInFlight = true
	if s.activeTurnID == "" {
		s.activeTurnID = turnID
	}
	shouldInterrupt := s.interruptRequested && !s.interruptSent
	if shouldInterrupt {
		s.interruptSent = true
		s.cancelEscalationLocked()
	}
	targetTurnID := s.activeTurnID
	s.turnMu.Unlock()

	if shouldInterrupt {
		tr := s.tr.Load()
		if tr == nil {
			return
		}
		s.bgWG.Add(1)
		go func() {
			defer s.bgWG.Done()
			intCtx, cancel := context.WithTimeout(context.Background(), s.cfg.InterruptTimeout)
			defer cancel()
			_ = s.sendTurnInterrupt(intCtx, tr, targetTurnID)
		}()
	}
}

func (s *Session) onRootTurnCompleted(turnID string) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.activeTurnID == "" || s.activeTurnID == turnID {
		s.turnInFlight = false
		s.activeTurnID = ""
		s.interruptRequested = false
		s.interruptSent = false
		s.cancelEscalationLocked()
	}
}

func (s *Session) cancelEscalationLocked() {
	if s.escalationCancel != nil {
		s.escalationCancel()
		s.escalationCancel = nil
	}
}

func (s *Session) runInterruptEscalation(escCtx context.Context, seq uint64) {
	defer s.bgWG.Done()

	tr := s.tr.Load()
	var trDone <-chan struct{}
	if tr != nil {
		trDone = tr.Done()
	}

	select {
	case <-escCtx.Done():
		if !errors.Is(escCtx.Err(), context.DeadlineExceeded) {
			return
		}
	case <-s.closeCh:
		return
	case <-trDone:
		return
	}

	s.turnMu.Lock()
	stillWedged := s.turnSeq == seq && s.turnInFlight && s.interruptRequested && !s.interruptSent
	s.turnMu.Unlock()

	if stillWedged && tr != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), s.cfg.CloseGrace+time.Second)
		defer cancel()
		_ = tr.Close(closeCtx)
	}
}

func (s *Session) sendTurnInterrupt(ctx context.Context, tr *transport.JsonRpcStdioTransport, turnID string) error {
	res := tr.Call(ctx, "turn/interrupt", turnInterruptParams{
		ThreadID: s.NativeSessionID(),
		TurnID:   turnID,
	}, nil)
	return res.Err
}

func classifyCallFailure(res transport.CallResult) domain.DeliveryOutcome {
	if !res.Written {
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
	case errors.Is(err, domain.ErrPayloadTooLarge):
		return "payload_too_large"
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
