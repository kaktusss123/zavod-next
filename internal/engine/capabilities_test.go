package engine_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type liveMockDriver struct {
	name string

	mu           sync.Mutex
	caps         domain.Capabilities
	refreshed    domain.Capabilities
	observer     func()
	refreshCalls atomic.Int32
	closed       atomic.Bool
}

var (
	_ domain.HarnessDriver          = (*liveMockDriver)(nil)
	_ domain.LiveCapabilitiesDriver = (*liveMockDriver)(nil)
)

func (d *liveMockDriver) Name() string { return d.name }

func (d *liveMockDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.caps, nil
}

func (d *liveMockDriver) RefreshCapabilities(context.Context) (domain.Capabilities, error) {
	d.refreshCalls.Add(1)
	d.mu.Lock()
	if d.refreshed.Harness != "" {
		d.caps = d.refreshed
	}
	out := d.caps
	d.mu.Unlock()
	return out, nil
}

func (d *liveMockDriver) SetCapabilitiesObserver(fn func()) {
	d.mu.Lock()
	d.observer = fn
	d.mu.Unlock()
}

func (d *liveMockDriver) Close() {
	d.closed.Store(true)
}

func (d *liveMockDriver) setCapsAndNotify(next domain.Capabilities) {
	d.mu.Lock()
	d.caps = next
	obs := d.observer
	d.mu.Unlock()
	if obs != nil {
		obs()
	}
}

func (d *liveMockDriver) Start(
	context.Context,
	domain.LaunchSpec,
	func(domain.RuntimeLease) error,
	domain.DriverEventSink,
) (domain.DriverSession, error) {
	return nil, errors.New("not used")
}

func TestEngineCapabilitiesSubscriptionRefreshAndShutdown(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	drv := &liveMockDriver{
		name: "codex",
		caps: domain.Capabilities{
			Harness:      "codex",
			Availability: domain.HarnessUnavailable,
		},
		refreshed: domain.Capabilities{
			Harness:         "codex",
			Availability:    domain.HarnessReady,
			Models:          []domain.ModelInfo{{ID: "gpt-6", DisplayName: "GPT-6"}},
			PermissionModes: []string{"read-only", "on-request", "auto", "never"},
			PermissionModeKinds: map[string]domain.PermissionModeKind{
				"read-only":  domain.PermissionModeKindReadOnly,
				"on-request": domain.PermissionModeKindWorkspaceOnRequest,
				"auto":       domain.PermissionModeKindAutomatic,
				"never":      domain.PermissionModeKindUnrestricted,
			},
		},
	}

	st := newMockStore("node-cap", "epoch-1")

	eng, err := engine.New(engine.Config{
		Store:    st,
		NodeName: "cap-node",
		NodeRole: domain.NodeRoleLocal,
		Drivers:  map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}

	sub, err := eng.SubscribeCapabilities(ctx)
	if err != nil {
		t.Fatalf("SubscribeCapabilities: %v", err)
	}
	defer sub.Close()

	// Driver observer change broadcasts updated capabilities snapshot.
	drv.setCapsAndNotify(domain.Capabilities{
		Harness:         "codex",
		Availability:    domain.HarnessReady,
		Models:          []domain.ModelInfo{{ID: "gpt-5", DisplayName: "GPT-5"}},
		PermissionModes: []string{"read-only", "on-request"},
	})

	select {
	case caps := <-sub.Events():
		if len(caps) != 1 || caps[0].Availability != domain.HarnessReady || len(caps[0].Models) != 1 || caps[0].Models[0].ID != "gpt-5" {
			t.Fatalf("unexpected pushed capabilities: %+v", caps)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for driver capability push")
	}

	// Duplicate notification with unchanged capabilities must not broadcast again.
	drv.setCapsAndNotify(domain.Capabilities{
		Harness:         "codex",
		Availability:    domain.HarnessReady,
		Models:          []domain.ModelInfo{{ID: "gpt-5", DisplayName: "GPT-5"}},
		PermissionModes: []string{"read-only", "on-request"},
	})
	select {
	case unexpected := <-sub.Events():
		t.Fatalf("unexpected duplicate capabilities push: %+v", unexpected)
	case <-time.After(80 * time.Millisecond):
	}

	// RefreshNodeInfo calls RefreshCapabilities and broadcasts changed capabilities.
	info, err := eng.RefreshNodeInfo(ctx)
	if err != nil {
		t.Fatalf("RefreshNodeInfo: %v", err)
	}
	if drv.refreshCalls.Load() != 1 {
		t.Fatalf("refreshCalls = %d, want 1", drv.refreshCalls.Load())
	}
	if len(info.Capabilities) != 1 || len(info.Capabilities[0].Models) != 1 || info.Capabilities[0].Models[0].ID != "gpt-6" {
		t.Fatalf("RefreshNodeInfo capabilities = %+v", info.Capabilities)
	}
	select {
	case caps := <-sub.Events():
		if len(caps) != 1 || caps[0].Models[0].ID != "gpt-6" {
			t.Fatalf("RefreshNodeInfo broadcast = %+v, want gpt-6", caps)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for RefreshNodeInfo capability broadcast")
	}

	// Shutdown closes driver and capability subscriptions cleanly.
	if err := eng.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if !drv.closed.Load() {
		t.Fatal("Shutdown did not close LiveCapabilitiesDriver")
	}
	select {
	case _, ok := <-sub.Events():
		if ok {
			t.Fatal("expected subscription channel to be closed after Shutdown")
		}
	case <-time.After(time.Second):
		t.Fatal("subscription channel remained open after Shutdown")
	}
}

func TestEngineCapabilitiesBroadcastsRecoveryAfterSubscriberGap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	readyCaps := domain.Capabilities{
		Harness:         "codex",
		Availability:    domain.HarnessReady,
		Models:          []domain.ModelInfo{{ID: "gpt-6", DisplayName: "GPT-6"}},
		PermissionModes: []string{"read-only", "on-request"},
	}
	unavailableCaps := domain.Capabilities{
		Harness:      "codex",
		Availability: domain.HarnessUnavailable,
	}

	drv := &liveMockDriver{
		name: "codex",
		caps: unavailableCaps,
	}
	st := newMockStore("node-cap-gap", "epoch-1")
	eng, err := engine.New(engine.Config{
		Store:    st,
		NodeName: "cap-gap-node",
		NodeRole: domain.NodeRoleLocal,
		Drivers:  map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	// 1. Initial subscriber observes ready capabilities.
	sub1, err := eng.SubscribeCapabilities(ctx)
	if err != nil {
		t.Fatalf("SubscribeCapabilities(1): %v", err)
	}
	drv.setCapsAndNotify(readyCaps)
	select {
	case caps := <-sub1.Events():
		if len(caps) != 1 || caps[0].Availability != domain.HarnessReady {
			t.Fatalf("sub1 initial caps = %+v, want ready", caps)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sub1 ready push")
	}

	// 2. All subscribers disconnect; driver degrades during the zero-subscriber window.
	sub1.Close()
	drv.setCapsAndNotify(unavailableCaps)

	// 3. New client fetches unavailable snapshot via NodeInfo and subscribes.
	info, err := eng.NodeInfo(ctx)
	if err != nil {
		t.Fatalf("NodeInfo: %v", err)
	}
	if len(info.Capabilities) != 1 || info.Capabilities[0].Availability != domain.HarnessUnavailable {
		t.Fatalf("NodeInfo = %+v, want unavailable", info.Capabilities)
	}
	sub2, err := eng.SubscribeCapabilities(ctx)
	if err != nil {
		t.Fatalf("SubscribeCapabilities(2): %v", err)
	}
	defer sub2.Close()

	// 4. Driver recovers to the exact same ready snapshot; sub2 MUST receive the recovery push.
	drv.setCapsAndNotify(readyCaps)
	select {
	case caps := <-sub2.Events():
		if len(caps) != 1 || caps[0].Availability != domain.HarnessReady || len(caps[0].Models) != 1 || caps[0].Models[0].ID != "gpt-6" {
			t.Fatalf("sub2 recovery caps = %+v, want ready gpt-6", caps)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sub2 recovery push after subscriber gap")
	}
}
