package pi

import (
	"bytes"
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
	"github.com/kaktusss123/zavod-next/internal/process"
)

var _ domain.DriverSession = (*Session)(nil)

var errTurnSettled = errors.New("pi turn already settled")

type turnWrite struct {
	cancel context.CancelFunc
}

type activeTurn struct {
	id              string
	ref             *rpcTurn
	stopping        bool
	settling        bool
	settleDone      chan struct{}
	writes          map[*turnWrite]struct{}
	steers          []*steerAttempt
	sent            *domain.ExecutionSettings // guarded by Session.mu
	sessionObserved *domain.ExecutionSettings // guarded by Session.mu

	// Only the stdout reader updates observations until settling starts.
	// onExit runs after the stdout reader drains.
	usage                *domain.TokenUsage
	seenUsageResponseIDs map[string]struct{}
	messageUsageRecorded bool
	hasEmittedCtx        bool
	lastContextUsed      int64
	lastContextLimit     int64
	observed             *domain.ExecutionSettings
	observedAmbiguous    bool
	result               turnResult
	attempt              turnResult
	message              messageState
	messageSeq           int
	tools                map[string]domain.ToolCallEventPayload
	primaryUserSeen      bool
}

// Session represents one Pi process and at most one active turn.
type Session struct {
	analysisDriver *Driver
	analysisReady  atomic.Bool
	cfg            Config
	spec           domain.LaunchSpec
	sink           domain.DriverEventSink

	// ready publishes rpc to the stdout and exit callbacks after process start.
	ready         chan struct{}
	rpc           *rpcClient
	cleanupLaunch func()
	nativeID      string
	needsRestart  atomic.Bool

	// settleCtx unblocks post-turn RPC/steer waits on Close or process exit.
	// closeCtx additionally unblocks evidence publication once Close begins.
	settleCtx    context.Context
	settleCancel context.CancelFunc
	closeCtx     context.Context
	closeCancel  context.CancelFunc

	// mu never guards a blocking write or a callback to the engine.
	mu                  sync.Mutex
	contextLimit        int64
	activeModelID       string
	activeThinkingLevel string
	turn                *activeTurn
	compactionTurnID    *string
	dialogs             map[string]*pendingDialog
	askV2Wait           *askV2Waiter
	askV2SeenInvocation string
	askV2AnsweredAny    bool
	closed              bool
	closeReady          chan struct{}
}

func newSession(cfg Config, spec domain.LaunchSpec, sink domain.DriverEventSink) *Session {
	closeCtx, closeCancel := context.WithCancel(context.Background())
	settleCtx, settleCancel := context.WithCancel(closeCtx)
	return &Session{
		cfg: cfg, spec: spec, sink: sink,
		ready: make(chan struct{}), closeReady: make(chan struct{}),
		closeCtx: closeCtx, closeCancel: closeCancel,
		settleCtx: settleCtx, settleCancel: settleCancel,
		dialogs: make(map[string]*pendingDialog),
	}
}

func (s *Session) PID() int { return s.rpc.stdio.PID() }

func (s *Session) PGID() int { return s.rpc.stdio.PGID() }

// Pi extensions can start workers without exposing subagent streams over RPC.
func (s *Session) HasBackgroundWork() bool { return process.HasDescendants(s.PGID()) }

func (s *Session) NativeSessionID() string { return s.nativeID }

// NeedsRestart reports whether this Pi process may retain unconsumed input and
// must not be reused for subsequent turns.
func (s *Session) NeedsRestart() bool { return s.needsRestart.Load() }

func (s *Session) SendInput(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if s.spec.Analysis != nil {
		if len(input.Attachments) != 0 || (input.Settings != nil && (input.Settings.ModelID != s.spec.ModelID || input.Settings.ThinkingLevel != s.spec.ThinkingLevel || input.Settings.ServiceTier != "")) {
			return deliveryOutcome(false, domain.ErrForbidden)
		}
		check, cancel := context.WithTimeout(ctx, s.cfg.InitTimeout)
		err := s.checkAnalysis(check)
		cancel()
		if err != nil {
			s.needsRestart.Store(true)
			return deliveryOutcome(false, err)
		}
		input.Settings = nil
	}
	params, err := buildInput(s.cfg.MaxWriteFrameBytes, "prompt", s.spec.WorkspaceDir, input)
	if err != nil {
		return deliveryOutcome(false, err)
	}
	if input.Settings != nil {
		if wantModel := strings.TrimSpace(input.Settings.ModelID); wantModel != "" {
			provider, modelID, ok := strings.Cut(wantModel, "/")
			if !ok || provider == "" || modelID == "" {
				return deliveryOutcome(false, fmt.Errorf("%w: Pi model must be provider/model", domain.ErrBadRequest))
			}
		}
	}

	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		return deliveryOutcome(false, transport.ErrTransportClosed)
	case s.needsRestart.Load():
		s.mu.Unlock()
		return conflict("process_restart_required")
	case s.turn != nil:
		s.mu.Unlock()
		return conflict("turn_in_flight")
	}
	turn := &activeTurn{
		id: input.TurnID, ref: newRPCTurn(), writes: make(map[*turnWrite]struct{}),
		tools: make(map[string]domain.ToolCallEventPayload),
	}
	s.turn = turn
	curModel := s.activeModelID
	curThinking := s.activeThinkingLevel
	s.mu.Unlock()

	if input.Settings != nil {
		if outcome, failed := s.applyTurnSettings(ctx, turn, input.Settings, curModel, curThinking, guard); failed {
			return outcome
		}
	}
	s.mu.Lock()
	if s.turn == turn && !turn.settling {
		turn.sessionObserved = sessionObservedSettings(s.activeModelID, s.activeThinkingLevel)
	}
	s.mu.Unlock()
	return s.send(ctx, turn, "prompt", params, guard)
}

func (s *Session) applyTurnSettings(
	ctx context.Context,
	turn *activeTurn,
	settings *domain.TurnSettings,
	curModel, curThinking string,
	guard domain.DeliveryGuard,
) (domain.DeliveryOutcome, bool) {
	wantModel := strings.TrimSpace(settings.ModelID)
	wantThinking := strings.TrimSpace(settings.ThinkingLevel)
	needModel := wantModel != "" && wantModel != curModel
	needThinking := wantThinking != "" && (wantThinking != curThinking || needModel)
	if !needModel && !needThinking {
		return domain.DeliveryOutcome{}, false
	}

	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	writer := &turnWrite{cancel: cancel}
	s.mu.Lock()
	if s.closed || s.turn != turn || turn.stopping || s.needsRestart.Load() {
		needsRestart := s.needsRestart.Load()
		if s.turn == turn {
			s.turn = nil
		}
		s.mu.Unlock()
		if needsRestart {
			return conflict("process_restart_required"), true
		}
		return deliveryOutcome(false, domain.ErrLaunchSuperseded), true
	}
	turn.writes[writer] = struct{}{}
	s.mu.Unlock()

	detachOnFail := func(err error) (domain.DeliveryOutcome, bool) {
		s.mu.Lock()
		delete(turn.writes, writer)
		stoppingOrClosed := s.closed || turn.stopping
		needsRestart := s.needsRestart.Load()
		if s.turn == turn && !turn.ref.started && !turn.settling {
			s.turn = nil
		}
		s.mu.Unlock()
		if needsRestart {
			return conflict("process_restart_required"), true
		}
		if stoppingOrClosed && errors.Is(err, context.Canceled) {
			return deliveryOutcome(false, domain.ErrLaunchSuperseded), true
		}
		return deliveryOutcome(false, err), true
	}

	checkTurnWritableLocked := func() error {
		switch {
		case s.needsRestart.Load():
			return fmt.Errorf("%w: process_restart_required", domain.ErrConflict)
		case s.closed || s.turn != turn || turn.stopping || turn.settling:
			return domain.ErrLaunchSuperseded
		default:
			return nil
		}
	}
	withAttempt := guard.WithWriteAttempt
	setterGuard := domain.DeliveryGuard{
		BeforeWrite: func() error {
			s.mu.Lock()
			err := checkTurnWritableLocked()
			s.mu.Unlock()
			if err != nil {
				return err
			}
			if guard.BeforeWrite != nil {
				return guard.BeforeWrite()
			}
			return nil
		},
		WithWriteAttempt: func(write func()) error {
			s.mu.Lock()
			defer s.mu.Unlock()
			if err := checkTurnWritableLocked(); err != nil {
				return err
			}
			return withWriteAttempt(withAttempt, write)
		},
	}

	var sent domain.ExecutionSettings
	if needModel {
		provider, modelID, _ := strings.Cut(wantModel, "/")
		res := s.rpc.call(callCtx, callCtx, "set_model", map[string]any{"provider": provider, "modelId": modelID}, setterGuard, nil)
		if res.err != nil {
			var rejected *commandError
			if res.written && !errors.As(res.err, &rejected) {
				s.mu.Lock()
				s.activeModelID = ""
				s.activeThinkingLevel = ""
				s.mu.Unlock()
			}
			return detachOnFail(res.err)
		}
		var selected modelWire
		var contextLimit int64
		if trimmed := bytes.TrimSpace(res.data); len(trimmed) > 0 && json.Unmarshal(trimmed, &selected) == nil &&
			selected.ContextWindow != nil && *selected.ContextWindow > 0 {
			contextLimit = *selected.ContextWindow
		}
		s.mu.Lock()
		s.activeModelID = wantModel
		s.contextLimit = contextLimit
		s.activeThinkingLevel = ""
		s.mu.Unlock()
		sent.ModelID = wantModel
		if s.sink != nil {
			upsertCtx, cancelUpsert := context.WithTimeout(context.Background(), eventTimeout)
			_ = s.sink.OnStreamUpsert(upsertCtx, domain.Stream{
				ID: "root", SessionID: s.spec.SessionID, Role: domain.StreamRoleRoot,
				Title: "Main", Harness: HarnessName, ModelID: wantModel,
				Status: domain.StreamStatusRunning, StartedAt: time.Now().UTC(),
			})
			cancelUpsert()
		}
	}

	if needThinking {
		res := s.rpc.call(callCtx, callCtx, "set_thinking_level", map[string]any{"level": wantThinking}, setterGuard, nil)
		if res.err != nil {
			var rejected *commandError
			if res.written && !errors.As(res.err, &rejected) {
				s.mu.Lock()
				s.activeThinkingLevel = ""
				s.mu.Unlock()
			}
			return detachOnFail(res.err)
		}
		s.mu.Lock()
		s.activeThinkingLevel = wantThinking
		s.mu.Unlock()
		sent.ThinkingLevel = wantThinking
	}

	s.mu.Lock()
	delete(turn.writes, writer)
	if s.closed || s.turn != turn || turn.stopping || turn.settling || s.needsRestart.Load() {
		needsRestart := s.needsRestart.Load()
		if s.turn == turn && !turn.ref.started && !turn.settling {
			s.turn = nil
		}
		s.mu.Unlock()
		if needsRestart {
			return conflict("process_restart_required"), true
		}
		return deliveryOutcome(false, domain.ErrLaunchSuperseded), true
	}
	if sent != (domain.ExecutionSettings{}) {
		sent.Harness = HarnessName
		turn.sent = &sent
	}
	s.mu.Unlock()
	return domain.DeliveryOutcome{}, false
}

func (s *Session) Steer(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	s.mu.Lock()
	turn := s.turn
	if s.spec.Analysis != nil {
		s.mu.Unlock()
		return deliveryOutcome(false, domain.ErrForbidden)
	}
	rejection := s.steerRejection(turn, input.TurnID)
	s.mu.Unlock()
	if rejection.Err != nil {
		return rejection
	}

	params, err := buildInput(s.cfg.MaxWriteFrameBytes, "steer", s.spec.WorkspaceDir, input)
	if err != nil {
		return deliveryOutcome(false, err)
	}
	return s.send(ctx, turn, "steer", params, guard)
}

func (s *Session) steerRejection(turn *activeTurn, id string) domain.DeliveryOutcome {
	switch {
	case s.closed:
		return deliveryOutcome(false, transport.ErrTransportClosed)
	case s.needsRestart.Load():
		return conflict("process_restart_required")
	case s.turn == nil:
		return conflict("no_active_turn")
	case turn != s.turn || !turn.ref.started || (id != "" && turn.id != id):
		return conflict("turn_not_steerable")
	case turn.stopping:
		return conflict("turn_stopping")
	case turn.settling:
		return conflict("turn_settling")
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
	var steer *steerAttempt

	s.mu.Lock()
	if !primary {
		if rejection := s.steerRejection(turn, turn.id); rejection.Err != nil {
			s.mu.Unlock()
			return rejection
		}
		steerText, _ := params["message"].(string)
		steerImages := 0
		if imgs, ok := params["images"].([]imageInput); ok {
			steerImages = len(imgs)
		}
		steer = newSteerAttempt(turn.id, guard.DeliveryAttemptID, steerText, steerImages, cancel)
		turn.steers = append(turn.steers, steer)
	} else if s.closed || s.turn != turn || turn.stopping || s.needsRestart.Load() {
		needsRestart := s.needsRestart.Load()
		if s.turn == turn {
			s.turn = nil
		}
		s.mu.Unlock()
		if needsRestart {
			return conflict("process_restart_required")
		}
		return deliveryOutcome(false, domain.ErrLaunchSuperseded)
	}
	turn.writes[writer] = struct{}{}
	s.mu.Unlock()

	var rejection domain.DeliveryOutcome
	started := false
	withAttempt, onWriteStart := guard.WithWriteAttempt, guard.OnWriteStart
	guard.OnWriteStart = func() {
		started = true
		if steer != nil {
			// WithWriteAttempt holds s.mu synchronously around write().
			steer.writeStarted = true
		}
		if onWriteStart != nil {
			onWriteStart()
		}
	}
	guard.WithWriteAttempt = func(write func()) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case !primary && !started:
			rejection = s.steerRejection(turn, turn.id)
			if rejection.Err != nil {
				return rejection.Err
			}
		case primary && !started && s.needsRestart.Load():
			rejection = conflict("process_restart_required")
			return rejection.Err
		case s.closed || s.turn != turn || turn.stopping:
			return domain.ErrLaunchSuperseded
		}
		if d := s.analysisDriver; d != nil {
			d.launchMu.RLock()
			defer d.launchMu.RUnlock()
			if len(d.launchSpec.Command) != 0 || len(d.launchSpec.Env) != 0 || !s.analysisReady.Load() {
				return domain.ErrForbidden
			}
		}
		return withWriteAttempt(withAttempt, write)
	}

	var obs *replyObserver
	if primary {
		turnID, attemptID, turnRef := turn.id, guard.DeliveryAttemptID, turn.ref
		obs = &replyObserver{
			turn: turnRef,
			fn: func(reply rpcReply, detached bool) {
				s.handlePromptReply(turnRef, turnID, attemptID, reply, detached)
			},
		}
	} else {
		obs = &replyObserver{
			turn:             turn.ref,
			releaseOnTurnEnd: true,
			fn: func(reply rpcReply, _ bool) {
				s.handleSteerReply(steer, reply)
			},
		}
	}
	res := s.rpc.call(ctx, writeCtx, command, params, guard, obs)
	outcome := deliveryOutcome(res.written, res.err)
	if !res.written && rejection.Err != nil {
		outcome = rejection
	}
	s.mu.Lock()
	delete(turn.writes, writer)
	if steer != nil {
		s.recordSteerCallLocked(steer, res)
	}
	if primary && outcome.State == domain.DeliveryStateNotSent && s.turn == turn {
		if !turn.ref.started {
			s.turn = nil
		} else {
			// A started Pi turn contradicts a rejection. Its events still
			// belong to this input until Pi settles.
			outcome = domain.DeliveryOutcome{
				State: domain.DeliveryStateUncertain, ErrorCode: "invalid_response", Err: res.err,
			}
		}
	}
	s.mu.Unlock()
	return outcome
}

func (s *Session) StopTurn(ctx context.Context) error {
	s.mu.Lock()
	turn := s.turn
	if s.closed || turn == nil || turn.stopping || turn.settling {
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
		if s.turn != turn || s.closed || turn.settling {
			return errTurnSettled
		}
		return nil
	}}
	res := s.rpc.call(ctx, ctx, "abort", nil, guard, nil)
	if errors.Is(res.err, errTurnSettled) {
		return nil
	}
	if res.err != nil {
		s.mu.Lock()
		if s.turn == turn {
			turn.stopping = false
		}
		s.mu.Unlock()
	}
	return res.err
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
		s.settleCancel()
		s.closeCancel()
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
	if err := s.rpc.stdio.Close(ctx); err != nil {
		return err
	}
	// Transport.Close can return before OnExit runs. Finish removing the
	// temporary profile before shutdown, without waiting on engine callbacks.
	if s.cleanupLaunch != nil {
		s.cleanupLaunch()
	}
	return nil
}

func (s *Session) onExit(err error) {
	<-s.ready
	s.mu.Lock()
	explicitClose := s.closed
	if !explicitClose {
		s.closed = true
		s.settleCancel()
		close(s.closeReady)
	}
	turn := s.turn
	var settleDone chan struct{}
	if turn != nil {
		settleDone = turn.settleDone
		cancelWriters(turn)
	}
	interrupted := turn != nil && (turn.stopping || explicitClose)
	s.mu.Unlock()
	switch {
	case settleDone != nil:
		<-settleDone
	case turn != nil:
		result := turnResult{aborted: interrupted}
		if !interrupted {
			result.stopReason = "error"
			result.message = "Pi exited before the turn settled"
			if err != nil {
				result.message = err.Error()
			}
		}
		s.finishTurn(turn, result)
	default:
		s.mu.Lock()
		dialogs := s.takeDialogsLocked()
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
		s.cancelDialogs(ctx, dialogs)
		cancel()
	}
	if s.rpc != nil {
		s.rpc.close()
	}
	s.closeCancel()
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
	case errors.Is(err, domain.ErrAnalysisTargetChanged):
		code = domain.DeliveryErrorAnalysisTargetChanged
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
