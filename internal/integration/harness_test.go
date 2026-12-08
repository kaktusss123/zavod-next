package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type recordingKiller struct {
	mu     sync.Mutex
	killed []domain.RuntimeLease
}

func (k *recordingKiller) KillProcessGroup(_ context.Context, lease domain.RuntimeLease) error {
	k.mu.Lock()
	k.killed = append(k.killed, lease)
	k.mu.Unlock()
	return nil
}

func (k *recordingKiller) count() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.killed)
}

var _ engine.ProcessKiller = (*recordingKiller)(nil)

type scriptedDriver struct {
	name string
	caps domain.Capabilities

	mu           sync.Mutex
	sessions     map[string][]*scriptedSession
	onStart      func()
	onSend       func(sess *scriptedSession, ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome
	onRespond    func(sess *scriptedSession, ctx context.Context, requestID string, answer []byte, guard domain.DeliveryGuard) domain.DeliveryOutcome
	onStopTurn   func(sess *scriptedSession, ctx context.Context) error
	onClose      func(sess *scriptedSession, ctx context.Context) error
	startCount   atomic.Int32
	sendCount    atomic.Int32
	respondCount atomic.Int32
	stdinBytes   atomic.Int64
	autoComplete bool
	nextFakePID  atomic.Int32
}

func newScriptedDriver(name string) *scriptedDriver {
	d := &scriptedDriver{
		name:     name,
		sessions: make(map[string][]*scriptedSession),
		caps: domain.Capabilities{
			Harness:              name,
			SupportsSteer:        true,
			SupportsThinking:     true,
			SupportsNativeResume: true,
			SupportsSubagents:    true,
			DialogAnswerMode:     domain.DialogAckModeWrittenToStdin,
			Models: []domain.ModelInfo{
				{ID: "gpt-5.4", DisplayName: "GPT-5.4", ThinkingLevels: []string{"low", "medium", "high"}},
			},
			PermissionModes: []string{"on-request", "never"},
		},
	}
	d.nextFakePID.Store(41000)
	return d
}

func (d *scriptedDriver) Name() string { return d.name }

func (d *scriptedDriver) Capabilities(_ context.Context) (domain.Capabilities, error) {
	return d.caps, nil
}

func (d *scriptedDriver) Start(
	_ context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	d.startCount.Add(1)
	pid := int(d.nextFakePID.Add(1))
	nativeID := spec.NativeSessionID
	if nativeID == "" {
		nativeID = "native-" + spec.SessionID
	}

	if onSpawned != nil {
		if err := onSpawned(domain.RuntimeLease{
			SessionID:       spec.SessionID,
			LaunchAttemptID: spec.LaunchAttemptID,
			PID:             pid,
			PGID:            pid,
			StartedAt:       time.Now().UTC(),
		}); err != nil {
			return nil, err
		}
	}

	sess := &scriptedSession{
		driver:    d,
		sessionID: spec.SessionID,
		launchID:  spec.LaunchAttemptID,
		nativeID:  nativeID,
		pid:       pid,
		sink:      sink,
		projects:  spec.Projects,
	}

	d.mu.Lock()
	d.sessions[spec.SessionID] = append(d.sessions[spec.SessionID], sess)
	d.mu.Unlock()
	if d.onStart != nil {
		d.onStart()
	}
	return sess, nil
}

func (d *scriptedDriver) latestSession(sessionID string) *scriptedSession {
	d.mu.Lock()
	defer d.mu.Unlock()
	list := d.sessions[sessionID]
	if len(list) == 0 {
		return nil
	}
	return list[len(list)-1]
}

type scriptedSession struct {
	driver       *scriptedDriver
	sessionID    string
	launchID     int64
	nativeID     string
	pid          int
	sink         domain.DriverEventSink
	projects     []domain.ProjectRef
	needsRestart atomic.Bool

	mu            sync.Mutex
	sentInputs    []domain.TurnInput
	dialogAnswers map[string]string
	closed        bool
}

func (s *scriptedSession) PID() int                { return s.pid }
func (s *scriptedSession) PGID() int               { return s.pid }
func (s *scriptedSession) NativeSessionID() string { return s.nativeID }
func (s *scriptedSession) NeedsRestart() bool      { return s.needsRestart.Load() }

func (s *scriptedSession) SendInput(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	s.driver.sendCount.Add(1)

	s.driver.mu.Lock()
	hook := s.driver.onSend
	autoComplete := s.driver.autoComplete
	s.driver.mu.Unlock()

	if hook != nil {
		return hook(s, ctx, input, guard)
	}

	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "before_write_blocked", Err: err}
		}
	}

	s.driver.stdinBytes.Add(int64(len(input.Text)))
	s.mu.Lock()
	s.sentInputs = append(s.sentInputs, input)
	s.mu.Unlock()

	if autoComplete {
		go func(turnID, text string) {
			_ = s.emitAssistantMessageAndComplete(context.Background(), turnID, "ack: "+text)
		}(input.TurnID, input.Text)
	}

	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *scriptedSession) Steer(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	return s.SendInput(ctx, input, guard)
}

func (s *scriptedSession) RespondDialog(ctx context.Context, requestID string, answer []byte, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	s.driver.respondCount.Add(1)

	s.driver.mu.Lock()
	hook := s.driver.onRespond
	s.driver.mu.Unlock()

	if hook != nil {
		return hook(s, ctx, requestID, answer, guard)
	}

	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "before_write_blocked", Err: err}
		}
	}

	s.driver.stdinBytes.Add(int64(len(answer)))
	s.mu.Lock()
	if s.dialogAnswers == nil {
		s.dialogAnswers = make(map[string]string)
	}
	s.dialogAnswers[requestID] = string(answer)
	s.mu.Unlock()

	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *scriptedSession) StopTurn(ctx context.Context) error {
	s.driver.mu.Lock()
	hook := s.driver.onStopTurn
	s.driver.mu.Unlock()
	if hook != nil {
		return hook(s, ctx)
	}
	return nil
}

func (s *scriptedSession) Close(ctx context.Context) error {
	s.driver.mu.Lock()
	hook := s.driver.onClose
	s.driver.mu.Unlock()
	if hook != nil {
		if err := hook(s, ctx); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func (s *scriptedSession) inputs() []domain.TurnInput {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.TurnInput, len(s.sentInputs))
	copy(out, s.sentInputs)
	return out
}

func (s *scriptedSession) completeLatestTurn(ctx context.Context, text string) error {
	inputs := s.inputs()
	if len(inputs) == 0 {
		return fmt.Errorf("cannot complete a turn before receiving input")
	}
	return s.emitAssistantMessageAndComplete(ctx, inputs[len(inputs)-1].TurnID, text)
}

func (s *scriptedSession) emitAssistantMessageAndComplete(ctx context.Context, turnID, text string) error {
	msgPayload, err := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "assistant",
		Text: text,
	})
	if err != nil {
		return err
	}
	if err := s.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID:    "root",
		TurnID:      turnID,
		Kind:        domain.StreamEventKindMessage,
		PayloadJSON: msgPayload,
		CreatedAt:   time.Now().UTC(),
	}); err != nil {
		return err
	}

	turnPayload, err := json.Marshal(domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusCompleted,
	})
	if err != nil {
		return err
	}
	return s.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID:    "root",
		TurnID:      turnID,
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: turnPayload,
		CreatedAt:   time.Now().UTC(),
	})
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for: %s", timeout, desc)
}
