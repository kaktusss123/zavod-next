package engine_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type backgroundSession struct {
	*mockDriverSession
	busy    atomic.Bool
	checked atomic.Bool
}

func (s *backgroundSession) HasBackgroundWork() bool {
	s.checked.Store(true)
	return s.busy.Load()
}

func TestIdleReleaseWaitsForWorkersAndResumesNativeSession(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node", "epoch")
	first := &backgroundSession{}
	first.busy.Store(true)
	var launches atomic.Int32
	closing, release := make(chan struct{}), make(chan struct{})
	drv := &mockDriver{name: "pi", onStart: func(_ context.Context, spec domain.LaunchSpec, spawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
		pid := 3200 + int(launches.Add(1))
		if err := spawned(domain.RuntimeLease{PID: pid, PGID: pid}); err != nil {
			return nil, err
		}
		ds := newMockDriverSession(pid, "native", sink)
		if pid == 3201 {
			first.mockDriverSession = ds
			ds.closeHook = func(ctx context.Context) error {
				close(closing)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return first, nil
		}
		if spec.NativeSessionID != "native" {
			t.Errorf("lost native session: %+v", spec)
		}
		return ds, nil
	}}
	eng, err := engine.New(engine.Config{
		Store: st, Workspace: &mockWorkspace{}, ProcessKiller: &mockKiller{},
		Drivers: map[string]domain.HarnessDriver{"pi": drv}, HarnessIdleTimeout: 40 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()
	sess := createTestSession(t, eng, "pi")
	send := func(id string) error {
		_, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: sess.ID, CommandID: id, Mode: domain.InputModeSend, Text: id})
		return err
	}
	if err := send("first"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(90 * time.Millisecond)
	if first.checked.Load() || first.closeCalls.Load() != 0 {
		t.Fatal("active turn reached idle cleanup")
	}
	emitTurnCompleted(t, first.sink, sess.ID)
	waitCondition(t, time.Second, "worker inspection", first.checked.Load)
	if first.closeCalls.Load() != 0 {
		t.Fatal("closed with live child")
	}
	first.busy.Store(false)
	select {
	case <-closing:
	case <-time.After(2 * time.Second):
		t.Fatal("idle process retained")
	}
	res := make(chan error, 1)
	go func() { res <- send("second") }()
	select {
	case err := <-res:
		t.Fatalf("send bypassed exit barrier: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	if launches.Load() != 1 {
		t.Fatal("overlapping processes")
	}
	close(release)
	if err := waitForErrResult(t, res, 2*time.Second, "resume"); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetSession(ctx, sess.ID)
	if err != nil || got.QueuePaused || first.stopCalls.Load() != 0 || launches.Load() != 2 {
		t.Fatalf("unexpected resume: session=%+v launches=%d err=%v", got, launches.Load(), err)
	}
}

func TestEngineIsIdleForStorageMaintenance(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node", "epoch")
	var ds *mockDriverSession
	drv := &mockDriver{name: "pi", onStart: func(_ context.Context, _ domain.LaunchSpec, spawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
		if err := spawned(domain.RuntimeLease{PID: 4201, PGID: 4201}); err != nil {
			return nil, err
		}
		ds = newMockDriverSession(4201, "native-idle", sink)
		return ds, nil
	}}
	eng, err := engine.New(engine.Config{
		Store: st, Workspace: &mockWorkspace{}, ProcessKiller: &mockKiller{},
		Drivers: map[string]domain.HarnessDriver{"pi": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	if !eng.IsIdleForStorageMaintenance(ctx) {
		t.Fatal("expected idle engine before any session activity")
	}
	sess := createTestSession(t, eng, "pi")
	if !eng.IsIdleForStorageMaintenance(ctx) {
		t.Fatal("expected idle engine with idle session")
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: sess.ID, CommandID: "cmd-1", Mode: domain.InputModeSend, Text: "work",
	}); err != nil {
		t.Fatal(err)
	}
	if eng.IsIdleForStorageMaintenance(ctx) {
		t.Fatal("expected busy engine while root turn is active")
	}
	emitTurnCompleted(t, ds.sink, sess.ID)
	waitCondition(t, 2*time.Second, "engine returns to idle after turn completion", func() bool {
		return eng.IsIdleForStorageMaintenance(ctx)
	})
}
