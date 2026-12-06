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
	idKey  string
	method string
	params json.RawMessage
}

type toolCallSnapshot struct {
	name     string
	category domain.ToolCallCategory
	cwd      string
	summary  string
	rawArgs  string
	output   string
}

type childTurnError struct {
	turnID string
	err    turnErrorWire
}

// Session implements domain.DriverSession backed by a Codex app-server stdio process.
type Session struct {
	cfg  Config
	spec domain.LaunchSpec
	sink domain.DriverEventSink

	tr atomic.Pointer[transport.JsonRpcStdioTransport]

	metaMu          sync.RWMutex
	nativeSessionID string
	modelID         string
	closeReasonErr  error

	// turnMu protects turn/stop coordination and turn ID mapping; NEVER held across stdio I/O.
	turnMu                sync.Mutex
	turnSeq               uint64
	turnInFlight          bool
	activeTurnID          string
	activeTurnError       *turnErrorWire
	pendingLocalTurnID    string
	nativeTurnToCanonical map[string]string
	turnStateCh           chan struct{}
	interruptSent         bool
	interruptDone         chan struct{}
	interruptErr          error

	// eventMu protects stream routing, dialogs, tool calls, usage, and child turn errors.
	eventMu         sync.Mutex
	streamByThread  map[string]string
	subagentStreams map[string]domain.Stream
	childTurnErrors map[string]childTurnError
	pendingDialogs  map[string]pendingDialog
	pendingByRPCID  map[string]string
	toolCalls       map[string]*toolCallSnapshot
	turnUsage       map[string]*domain.TokenUsage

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
		childTurnErrors:       make(map[string]childTurnError),
		pendingDialogs:        make(map[string]pendingDialog),
		pendingByRPCID:        make(map[string]string),
		toolCalls:             make(map[string]*toolCallSnapshot),
		turnUsage:             make(map[string]*domain.TokenUsage),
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

	params := newTurnStartParams(s.spec, []userInput{}, threadID, guard.DeliveryAttemptID, modelID)
	budget, err := newInputFrameBudget("turn/start", params, s.cfg.MaxFrameBytes)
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

	seq, err := s.beginTurnLaunch(input.TurnID)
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
	res := tr.CallGuarded(ctx, "turn/start", params, guard)
	if res.Err != nil {
		outcome := classifyCallFailure(res)
		if outcome.State == domain.DeliveryStateNotSent {
			s.abortTurnLaunch(seq)
		}
		return outcome
	}

	var resp turnStartResponse
	if err := json.Unmarshal(res.Result, &resp); err != nil || resp.Turn.ID == "" {
		// The request was written, so a missing turn ID cannot prove it was rejected.
		err := errors.New("invalid turn/start response: expected a nonempty string turn.id")
		s.triggerBackgroundClose(err)
		return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain, ErrorCode: "invalid_response", Err: err}
	}
	s.observeTurnID(resp.Turn.ID, seq)
	if guard.DeliveryAttemptID != "" {
		s.emitDeliveryEvidence(ctx, s.canonicalTurnID(resp.Turn.ID), guard.DeliveryAttemptID, domain.DeliveryEvidenceAcknowledged, "")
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
	canonicalTurnID := expectedTurnID
	if localID := s.nativeTurnToCanonical[expectedTurnID]; localID != "" {
		canonicalTurnID = localID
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
	budget, err := newInputFrameBudget("turn/steer", params, s.cfg.MaxFrameBytes)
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

	res := tr.CallGuarded(ctx, "turn/steer", params, guard)
	if res.Err != nil {
		return classifyCallFailure(res)
	}
	var resp struct {
		TurnID string `json:"turnId"`
	}
	if err := json.Unmarshal(res.Result, &resp); err != nil || resp.TurnID != expectedTurnID {
		err := errors.New("invalid turn/steer response: expected matching turnId")
		return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain, ErrorCode: "invalid_response", Err: err}
	}
	if guard.DeliveryAttemptID != "" {
		s.emitDeliveryEvidence(ctx, canonicalTurnID, guard.DeliveryAttemptID, domain.DeliveryEvidenceAcknowledged, "")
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
		// Native resolution can race with a response waiting for writable stdin.
		s.eventMu.Lock()
		defer s.eventMu.Unlock()
		if _, ok := s.pendingDialogs[requestID]; !ok {
			return domain.ErrNotFound
		}
		if withWriteAttempt != nil {
			return withWriteAttempt(write)
		}
		write()
		return nil
	}
	written, err := tr.RespondGuarded(ctx, dlg.rawID, resultPayload, guard)
	if err != nil {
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
		return domain.DeliveryOutcome{
			State:     domain.DeliveryStateUncertain,
			ErrorCode: "write_interrupted",
			Err:       err,
		}
	}

	s.eventMu.Lock()
	delete(s.pendingDialogs, requestID)
	if s.pendingByRPCID[dlg.idKey] == requestID {
		delete(s.pendingByRPCID, dlg.idKey)
	}
	s.eventMu.Unlock()

	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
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
		turnID := s.activeTurnID
		inFlight := s.turnInFlight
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

// Close idempotently terminates the Codex process.
func (s *Session) Close(ctx context.Context) error {
	s.signalClosing()

	if tr := s.tr.Load(); tr != nil {
		return tr.Close(ctx)
	}
	return nil
}

func (s *Session) signalClosing() {
	s.closeOnce.Do(func() { close(s.closeCh) })
}

func (s *Session) beginTurnLaunch(localTurnID string) (uint64, error) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	select {
	case <-s.closeCh:
		return 0, transport.ErrTransportClosed
	default:
	}
	if s.turnInFlight {
		return 0, domain.ErrConflict
	}
	s.turnSeq++
	s.turnInFlight = true
	s.activeTurnID = ""
	s.pendingLocalTurnID = localTurnID
	s.interruptSent = false
	s.interruptDone = nil
	s.interruptErr = nil
	s.notifyTurnStateLocked()
	return s.turnSeq, nil
}

func (s *Session) abortTurnLaunch(seq uint64) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.turnSeq != seq || s.activeTurnID != "" {
		return
	}
	s.clearTurnLocked()
}

// A nonzero generation binds a response to the turn/start call that produced it.
// A notification can establish the ID for the one pending start, but cannot reuse
// an ID that was already bound to another turn.
func (s *Session) observeTurnID(turnID string, generation uint64) bool {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	return s.observeTurnIDLocked(turnID, generation)
}

func (s *Session) observeTurnIDLocked(turnID string, generation uint64) bool {
	if turnID == "" || !s.turnInFlight || (generation != 0 && generation != s.turnSeq) {
		return false
	}
	if s.activeTurnID != "" {
		return s.activeTurnID == turnID
	}
	if _, seen := s.nativeTurnToCanonical[turnID]; seen {
		return false
	}
	s.activeTurnID = turnID
	s.nativeTurnToCanonical[turnID] = s.pendingLocalTurnID
	s.pendingLocalTurnID = ""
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

func (s *Session) onRootTurnCompleted(turnID string) (*turnErrorWire, bool) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if !s.observeTurnIDLocked(turnID, 0) {
		return nil, false
	}
	turnErr := s.activeTurnError
	s.clearTurnLocked()
	return turnErr, true
}

func (s *Session) clearTurnLocked() {
	s.turnInFlight = false
	s.activeTurnID = ""
	s.activeTurnError = nil
	s.pendingLocalTurnID = ""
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
