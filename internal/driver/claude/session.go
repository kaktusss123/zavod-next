package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

type session struct {
	*transport.Stdio
	spec domain.LaunchSpec
	sink domain.DriverEventSink

	mu            sync.Mutex
	closed        bool
	model, effort string
	catalog       catalog
	turn          *turn
	dialogs       map[string]*dialog
	// Control calls are serialized before writing user input.
	requestID string
	reply     chan response
}

type response struct {
	RequestID string `json:"request_id"`
	Subtype   string
	Response  json.RawMessage
}

type toolCall struct {
	payload domain.ToolCallEventPayload
	secret  bool
}

type turn struct {
	id, command, attempt string
	ack, done            chan struct{}
	cancel               context.CancelFunc
	stopping, written    bool

	// Only the sequential stdout reader touches these fields.
	settings               *domain.RuntimeSettings
	tools                  map[string]toolCall
	textOpen, thinkingOpen bool
}

func (s *session) NativeSessionID() string { return s.spec.NativeSessionID }

func (s *session) Steer(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
	return notSent(domain.ErrUnsupportedCapability, "unsupported_steer")
}

func notSent(err error, code string) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: code, Err: err}
}

func uncertain(err error) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain, ErrorCode: "claude_delivery_uncertain", Err: err}
}

func delivered() domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func control(id string, req map[string]any) []byte {
	b, _ := json.Marshal(map[string]any{"type": "control_request", "request_id": id, "request": req})
	return b
}

func (s *session) call(ctx context.Context, req map[string]any, g domain.DeliveryGuard) (json.RawMessage, error) {
	id := uuid.NewString()
	ch := make(chan response, 1)
	s.mu.Lock()
	s.requestID, s.reply = id, ch
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.requestID, s.reply = "", nil; s.mu.Unlock() }()
	if _, err := s.WriteFrameGuarded(ctx, control(id, req), g); err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		if r.Subtype != "success" {
			return nil, fmt.Errorf("claude rejected %v", req["subtype"])
		}
		return r.Response, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.Done():
		return nil, transport.ErrTransportClosed
	}
}

func (s *session) setMode(ctx context.Context, mode string) error {
	raw, err := s.call(ctx, map[string]any{"subtype": "set_permission_mode", "mode": mode}, domain.DeliveryGuard{})
	if err != nil {
		return err
	}
	var applied struct{ Mode string }
	if json.Unmarshal(raw, &applied) != nil || applied.Mode != mode {
		return errors.New("claude did not apply the requested permission mode")
	}
	return nil
}

// Recheck local ownership alongside the engine's guard at each nonblocking write.
func (s *session) guard(g domain.DeliveryGuard, valid func() bool) domain.DeliveryGuard {
	outer := g.WithWriteAttempt
	g.WithWriteAttempt = func(write func()) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed || !valid() {
			return domain.ErrLaunchSuperseded
		}
		if outer != nil {
			return outer(write)
		}
		write()
		return nil
	}
	return g
}

func (s *session) SendInput(ctx context.Context, input domain.TurnInput, g domain.DeliveryGuard) domain.DeliveryOutcome {
	id := uuid.NewString()
	frame, err := s.userFrame(id, input)
	if err != nil {
		return notSent(err, "claude_invalid_input")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	t := &turn{
		id: input.TurnID, command: id, attempt: g.DeliveryAttemptID,
		ack: make(chan struct{}), done: make(chan struct{}), cancel: cancel,
		tools: make(map[string]toolCall), settings: domain.NewLaunchRuntimeSettings(s.spec),
	}
	s.mu.Lock()
	if s.closed || s.turn != nil {
		s.mu.Unlock()
		return notSent(domain.ErrConflict, "turn_in_flight")
	}
	s.turn = t
	model, effort := s.model, s.effort
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.turn == t && !t.written {
			s.turn = nil
			close(t.done)
		}
	}()
	g = s.guard(g, func() bool { return s.turn == t && !t.stopping })
	if want := input.Settings; want != nil {
		target := want.ModelID
		if target == "" {
			target = model
		}
		if !s.catalog.supportsLevel(target, want.ThinkingLevel) || want.ServiceTier != "" {
			return notSent(domain.ErrUnsupportedCapability, "claude_settings_unsupported")
		}
		// A setter write is not evidence that the prompt reached stdin.
		setter := domain.DeliveryGuard{BeforeWrite: g.BeforeWrite, WithWriteAttempt: g.WithWriteAttempt}
		if want.ModelID != "" && want.ModelID != model {
			if !validAlias(want.ModelID) && want.ModelID != "default" {
				return notSent(domain.ErrBadRequest, "claude_invalid_model")
			}
			_, err = s.call(ctx, map[string]any{"subtype": "set_model", "model": want.ModelID}, setter)
			if err != nil {
				_ = s.shutdown()
				return notSent(err, "claude_model_change_failed")
			}
			model = want.ModelID
			s.mu.Lock()
			s.model = model
			s.mu.Unlock()
		}
		if want.ThinkingLevel != effort {
			var level any
			if want.ThinkingLevel != "" {
				level = want.ThinkingLevel
			}
			_, err = s.call(ctx, map[string]any{"subtype": "apply_flag_settings", "settings": map[string]any{"effortLevel": level}}, setter)
			if err != nil {
				_ = s.shutdown()
				return notSent(err, "claude_effort_change_failed")
			}
			effort = want.ThinkingLevel
			s.mu.Lock()
			s.effort = effort
			s.mu.Unlock()
		}
	}
	t.settings.Sent = &domain.ExecutionSettings{Harness: HarnessName, ModelID: model, ThinkingLevel: effort}
	complete := g.OnWriteComplete
	g.OnWriteComplete = func() {
		t.written = true
		if complete != nil {
			complete()
		}
	}
	written, err := s.WriteFrameGuarded(ctx, frame, g)
	if err != nil {
		if written {
			return uncertain(err)
		}
		return notSent(err, "claude_write_failed")
	}
	select {
	case <-t.ack:
		return delivered()
	case <-s.Done():
		err = transport.ErrTransportClosed
	case <-ctx.Done():
		err = ctx.Err()
	case <-t.done:
		err = errors.New("missing command acknowledgement")
	}
	select {
	case <-t.ack:
		return delivered()
	default:
	}
	// No automatic retry: the process may already be executing the command.
	_ = s.shutdown()
	return uncertain(err)
}

func (s *session) StopTurn(ctx context.Context) error {
	s.mu.Lock()
	t := s.turn
	if s.closed || t == nil || t.stopping {
		s.mu.Unlock()
		return nil
	}
	t.stopping = true
	written := t.written
	if !written {
		t.cancel()
	}
	s.mu.Unlock()
	if !written {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := s.WriteFrameGuarded(ctx, control(uuid.NewString(), map[string]any{"subtype": "interrupt"}), s.guard(domain.DeliveryGuard{}, func() bool { return s.turn == t }))
	if err != nil {
		return err
	}
	select {
	case <-t.done:
		return nil
	case <-s.Done():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *session) shutdown() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.Close(ctx)
}

func (s *session) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	if s.turn != nil {
		s.turn.cancel()
	}
	for _, d := range s.dialogs {
		if d.cancel != nil {
			d.cancel()
		}
	}
	s.mu.Unlock()
	return s.Stdio.Close(ctx)
}
