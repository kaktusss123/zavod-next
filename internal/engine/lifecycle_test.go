package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func TestShutdownCancelsAndWaitsForDirectLaunch(t *testing.T) {
	st := newMockStore("node", "epoch")
	enteredHandshake := make(chan struct{})
	observedCancel := make(chan struct{})
	releaseHandshake := make(chan struct{})
	ds := newMockDriverSession(1234, "must-not-attach", nil)
	driver := &mockDriver{
		name: "codex",
		onStart: func(ctx context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, _ domain.DriverEventSink) (domain.DriverSession, error) {
			if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
				return nil, err
			}
			close(enteredHandshake)
			<-ctx.Done()
			close(observedCancel)
			<-releaseHandshake
			return ds, nil
		},
	}
	eng, err := engine.New(engine.Config{Store: st, Drivers: map[string]domain.HarnessDriver{"codex": driver}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	sess := createTestSession(t, eng, "codex")
	submitted := make(chan error, 1)
	go func() {
		_, err := eng.SubmitInput(context.Background(), domain.SubmitInputCmd{
			SessionID: sess.ID, CommandID: "start", Mode: domain.InputModeSend, Text: "never sent",
		})
		submitted <- err
	}()
	defer func() {
		select {
		case <-releaseHandshake:
		default:
			close(releaseHandshake)
		}
	}()
	select {
	case <-enteredHandshake:
	case <-ctx.Done():
		t.Fatal("launch did not record its lease")
	}

	shutdown := make(chan error, 1)
	go func() { shutdown <- eng.Shutdown(ctx) }()
	select {
	case <-observedCancel:
	case <-ctx.Done():
		t.Fatal("shutdown did not cancel the launch context")
	}
	select {
	case err := <-shutdown:
		t.Fatalf("shutdown returned before the blocked launch was settled: %v", err)
	default:
	}
	close(releaseHandshake)
	if err := <-submitted; !errors.Is(err, domain.ErrLaunchSuperseded) {
		t.Fatalf("late launch: %v", err)
	}
	if err := <-shutdown; err != nil {
		t.Fatal(err)
	}
	saved, err := st.GetSession(ctx, sess.ID)
	if err != nil || saved.NativeSessionID != "" || ds.closeCalls.Load() != 1 {
		t.Fatalf("late launch attached or leaked: native=%q close=%d err=%v", saved.NativeSessionID, ds.closeCalls.Load(), err)
	}
	if leases, err := st.ListStaleLeases(ctx); err != nil || len(leases) != 0 {
		t.Fatalf("late launch lease: %+v, %v", leases, err)
	}
}

func TestProcessExitSettlesFailedHandshakeBeforeOrAfterStartReturns(t *testing.T) {
	for _, timing := range []string{"before_return", "after_return"} {
		t.Run(timing, func(t *testing.T) {
			ctx := context.Background()
			st := newMockStore("node", "epoch")
			var calls atomic.Int32
			var firstSink domain.DriverEventSink
			var firstLaunch int64
			driver := &mockDriver{
				name: "codex",
				onStart: func(ctx context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
					n := calls.Add(1)
					ds := newMockDriverSession(2000+int(n), "native", sink)
					if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
						return nil, err
					}
					if n != 1 {
						return ds, nil
					}
					firstSink, firstLaunch = sink, spec.LaunchAttemptID
					if timing == "before_return" {
						sink.OnProcessExit(ctx, firstLaunch, nil)
					}
					return ds, domain.ErrCloseFailed
				},
			}
			eng, err := engine.New(engine.Config{Store: st, Drivers: map[string]domain.HarnessDriver{"codex": driver}})
			if err != nil {
				t.Fatal(err)
			}
			if err := eng.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = eng.Shutdown(ctx) }()
			sess := createTestSession(t, eng, "codex")
			submit := func(commandID string) error {
				_, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
					SessionID: sess.ID, CommandID: commandID, Mode: domain.InputModeSend, Text: "input",
				})
				return err
			}
			if err := submit("first"); !errors.Is(err, domain.ErrCloseFailed) {
				t.Fatalf("failed handshake: %v", err)
			}
			if timing == "after_return" {
				if err := submit("held"); !errors.Is(err, domain.ErrConflict) {
					t.Fatalf("replacement admitted before exit: %v", err)
				}
				firstSink.OnProcessExit(ctx, firstLaunch, nil)
			}
			if leases, err := st.ListStaleLeases(ctx); err != nil || len(leases) != 0 {
				t.Fatalf("confirmed process kept a lease: %+v, %v", leases, err)
			}
			if err := submit("second"); err != nil {
				t.Fatalf("confirmed exit did not admit another launch: %v", err)
			}
			firstSink.OnProcessExit(ctx, firstLaunch, nil)
			if leases, err := st.ListStaleLeases(ctx); err != nil || len(leases) != 1 || leases[0].LaunchAttemptID == firstLaunch {
				t.Fatalf("old callback changed the replacement lease: %+v, %v", leases, err)
			}
		})
	}
}

func TestLateDirectSendCannotClearReplacementTurnAfterStop(t *testing.T) {
	st := newMockStore("node", "epoch")
	beforeWrite := make(chan struct{})
	unblockWrite := make(chan struct{})
	var starts atomic.Int32
	var lateWrites atomic.Int32
	driver := &mockDriver{
		name: "codex",
		onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			n := starts.Add(1)
			ds := newMockDriverSession(3210+int(n), "native", sink)
			if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
				return nil, err
			}
			if n == 1 {
				ds.sendHook = func(_ context.Context, _ domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
					close(beforeWrite)
					<-unblockWrite
					if err := guard.BeforeWrite(); err != nil {
						return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
					}
					lateWrites.Add(1)
					return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
				}
			}
			return ds, nil
		},
	}
	eng, err := engine.New(engine.Config{Store: st, Drivers: map[string]domain.HarnessDriver{"codex": driver}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()
	defer func() {
		select {
		case <-unblockWrite:
		default:
			close(unblockWrite)
		}
	}()
	sess := createTestSession(t, eng, "codex")
	submit := func(id string) (domain.SubmitInputResult, error) {
		return eng.SubmitInput(ctx, domain.SubmitInputCmd{
			SessionID: sess.ID, CommandID: id, Mode: domain.InputModeSend, Text: id,
		})
	}
	oldState := make(chan domain.DeliveryState, 1)
	go func() {
		out, _ := submit("first")
		oldState <- out.DeliveryState
	}()
	select {
	case <-beforeWrite:
	case <-ctx.Done():
		t.Fatal("first send did not reach guard")
	}
	if err := eng.StopSession(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	if err := eng.ResumeQueue(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	if out, err := submit("replacement"); err != nil || out.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("replacement send: %+v %v", out, err)
	}

	close(unblockWrite)
	if state := <-oldState; state != domain.DeliveryStateNotSent || lateWrites.Load() != 0 {
		t.Fatalf("stopped send: %s (%d writes)", state, lateWrites.Load())
	}
	if saved, err := st.GetSession(ctx, sess.ID); err != nil || saved.Status != domain.SessionStatusRunning {
		t.Fatalf("late delivery changed replacement status: %+v %v", saved, err)
	}
	if _, err := submit("while-busy"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("late delivery released replacement turn: %v", err)
	}
}

func TestProcessExitSettlesOnlyTheCurrentUnfinishedTurn(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node", "epoch")
	type launch struct {
		id   int64
		sink domain.DriverEventSink
	}
	var launches []launch
	var turnIDs []string
	driver := &mockDriver{
		name: "codex",
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(3210+int(spec.LaunchAttemptID), "native", sink)
			if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
				return nil, err
			}
			launches = append(launches, launch{id: spec.LaunchAttemptID, sink: sink})
			ds.sendHook = func(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				if err := guard.BeforeWrite(); err != nil {
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
				}
				turnIDs = append(turnIDs, input.TurnID)
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			return ds, nil
		},
	}
	eng, err := engine.New(engine.Config{Store: st, Drivers: map[string]domain.HarnessDriver{"codex": driver}})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()
	session := createTestSession(t, eng, "codex")
	submit := func(id string) {
		t.Helper()
		out, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			SessionID: session.ID, CommandID: id, Text: id, Mode: domain.InputModeSend,
		})
		if err != nil || out.DeliveryState != domain.DeliveryStateDelivered {
			t.Fatalf("submit %s: %+v, %v", id, out, err)
		}
	}
	submit("complete-first")
	first := launches[0]
	raw, err := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: turnIDs[0], Kind: domain.StreamEventKindTurn, PayloadJSON: raw,
	}); err != nil {
		t.Fatal(err)
	}
	first.sink.OnProcessExit(ctx, first.id, errors.New("process exited after completion"))

	submit("interrupt-second")
	second := launches[1]
	first.sink.OnProcessExit(ctx, first.id, errors.New("duplicate exit from previous launch"))
	if saved, err := st.GetSession(ctx, session.ID); err != nil || saved.Status != domain.SessionStatusRunning {
		t.Fatalf("duplicate exit settled a replacement launch: %+v, %v", saved, err)
	}
	second.sink.OnProcessExit(ctx, second.id, nil)
	second.sink.OnProcessExit(ctx, second.id, nil)

	snapshot, err := st.ReadSessionSnapshot(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Session.Status != domain.SessionStatusInterrupted {
		t.Fatalf("unexpected status after clean exit with active turn: %s", snapshot.Session.Status)
	}
	var terminals int
	statuses := make(map[string]domain.TurnStatus)
	for _, event := range snapshot.Events {
		if event.Kind != domain.StreamEventKindTurn {
			continue
		}
		var payload domain.TurnEventPayload
		if err := json.Unmarshal(event.PayloadJSON, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.DeliveryAttemptID == "" {
			statuses[event.TurnID] = payload.Status
			terminals++
		}
	}
	want := map[string]domain.TurnStatus{
		turnIDs[0]: domain.TurnStatusCompleted,
		turnIDs[1]: domain.TurnStatusInterrupted,
	}
	if terminals != 2 || !maps.Equal(statuses, want) {
		t.Fatalf("terminal events after two launches: %+v (%d), want %+v", statuses, terminals, want)
	}
}
