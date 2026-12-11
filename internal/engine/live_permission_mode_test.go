package engine_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type liveModeMockSession struct {
	*mockDriverSession

	modeMu sync.Mutex
	modes  []string
	err    error
}

var _ domain.LivePermissionModeSession = (*liveModeMockSession)(nil)

func (m *liveModeMockSession) SetPermissionMode(_ context.Context, mode string) error {
	m.modeMu.Lock()
	defer m.modeMu.Unlock()
	m.modes = append(m.modes, mode)
	return m.err
}

func (m *liveModeMockSession) appliedModes() []string {
	m.modeMu.Lock()
	defer m.modeMu.Unlock()
	return slices.Clone(m.modes)
}

func TestPatchSessionAppliesLivePermissionMode(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node-1", "ep-1")
	var liveSess *liveModeMockSession
	drv := &mockDriver{
		name: "agy",
		onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			if err := onSpawned(domain.RuntimeLease{PID: 4242, PGID: 4242}); err != nil {
				return nil, err
			}
			liveSess = &liveModeMockSession{
				mockDriverSession: newMockDriverSession(4242, "native-live-1", sink),
			}
			return liveSess, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:   st,
		Drivers: map[string]domain.HarnessDriver{"agy": drv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = eng.Shutdown(shutCtx)
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID:      "sess-live-mode",
		Harness:        "agy",
		PermissionMode: "default",
		WorkspaceDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Patching before process launch succeeds cleanly without starting a process.
	beforeMode := "accept-edits"
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID:      created.Session.ID,
		PermissionMode: &beforeMode,
	}); err != nil {
		t.Fatalf("PatchSession before launch: %v", err)
	}
	if liveSess != nil {
		t.Fatalf("PatchSession unexpectedly spawned driver process")
	}

	// Start the process via SubmitInput.
	res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-live-1",
		SessionID: created.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "hello",
	})
	if err != nil || res.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SubmitInput = (%+v, %v), want delivered", res, err)
	}
	if liveSess == nil {
		t.Fatalf("expected live driver session after SubmitInput")
	}
	if got := liveSess.appliedModes(); len(got) != 0 {
		t.Fatalf("expected no redundant live mode sync on launch, got %v", got)
	}

	// PatchSession with a new permission mode pushes it live to the running session.
	nextMode := "auto"
	patched, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID:      created.Session.ID,
		PermissionMode: &nextMode,
	})
	if err != nil {
		t.Fatalf("PatchSession(auto): %v", err)
	}
	if patched.PermissionMode != "auto" {
		t.Fatalf("patched PermissionMode = %q, want auto", patched.PermissionMode)
	}
	if got := liveSess.appliedModes(); !slices.Equal(got, []string{"auto"}) {
		t.Fatalf("applied live modes = %v, want [auto]", got)
	}
}

func TestLaunchCatchesUpPermissionModePatchedDuringStart(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node-1", "ep-1")
	startEntered := make(chan struct{})
	releaseStart := make(chan struct{})
	var liveSess *liveModeMockSession

	drv := &mockDriver{
		name: "agy",
		onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			if err := onSpawned(domain.RuntimeLease{PID: 4343, PGID: 4343}); err != nil {
				return nil, err
			}
			close(startEntered)
			<-releaseStart
			liveSess = &liveModeMockSession{
				mockDriverSession: newMockDriverSession(4343, "native-live-race", sink),
			}
			return liveSess, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:   st,
		Drivers: map[string]domain.HarnessDriver{"agy": drv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = eng.Shutdown(shutCtx)
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID:      "sess-live-race",
		Harness:        "agy",
		PermissionMode: "default",
		WorkspaceDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	submitDone := make(chan error, 1)
	go func() {
		res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-live-race",
			SessionID: created.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "start",
		})
		if err == nil && res.DeliveryState != domain.DeliveryStateDelivered {
			err = domain.ErrConflict
		}
		submitDone <- err
	}()

	select {
	case <-startEntered:
	case err := <-submitDone:
		t.Fatalf("SubmitInput returned before driver start: %v", err)
	}
	nextMode := "auto"
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID:      created.Session.ID,
		PermissionMode: &nextMode,
	}); err != nil {
		t.Fatalf("PatchSession during launch: %v", err)
	}
	close(releaseStart)

	if err := <-submitDone; err != nil {
		t.Fatalf("SubmitInput failed: %v", err)
	}
	if liveSess == nil {
		t.Fatalf("expected live driver session")
	}
	if got := liveSess.appliedModes(); !slices.Equal(got, []string{"auto"}) {
		t.Fatalf("post-launch catch-up modes = %v, want [auto]", got)
	}
}
