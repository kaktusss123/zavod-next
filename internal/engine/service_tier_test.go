package engine_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func TestEngineServiceTierCreatePatchAndLaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	st := newMockStore("node-tier", "epoch-1")
	var (
		mu         sync.Mutex
		launchSpec domain.LaunchSpec
	)
	drv := &mockDriver{
		name: "codex",
		onStart: func(_ context.Context, spec domain.LaunchSpec, _ func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			mu.Lock()
			launchSpec = spec
			mu.Unlock()
			return newMockDriverSession(101, "thr-tier-1", sink), nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:    st,
		NodeName: "tier-node",
		NodeRole: domain.NodeRoleLocal,
		Drivers:  map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	// 1. CreateSession persists serviceTier and includes it in idempotency bodyHash.
	cmdID := uuid.NewString()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:      cmdID,
		Title:          "Tier Test",
		Harness:        "codex",
		ModelID:        "gpt-6.2-sol",
		ThinkingLevel:  "high",
		ServiceTier:    "ultrafast",
		PermissionMode: "on-request",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if created.Session.ServiceTier != "ultrafast" {
		t.Fatalf("created session ServiceTier = %q, want %q", created.Session.ServiceTier, "ultrafast")
	}
	if _, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:      cmdID,
		Title:          "Tier Test",
		Harness:        "codex",
		ModelID:        "gpt-6.2-sol",
		ThinkingLevel:  "high",
		ServiceTier:    "priority",
		PermissionMode: "on-request",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("replaying CreateSession with different ServiceTier err = %v, want ErrConflict", err)
	}

	// 2. PatchSession with guardedArchive + serviceTier is rejected as mutually exclusive.
	tierVal := "priority"
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID:   created.Session.ID,
		ServiceTier: &tierVal,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action:           domain.GuardedArchiveActionHide,
			ExpectedRevision: 1,
		},
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("PatchSession(guardedArchive+serviceTier) err = %v, want ErrBadRequest", err)
	}

	// 3. PatchSession updates serviceTier.
	patched, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID:   created.Session.ID,
		ServiceTier: &tierVal,
	})
	if err != nil {
		t.Fatalf("PatchSession(serviceTier): %v", err)
	}
	if patched.ServiceTier != "priority" {
		t.Fatalf("patched session ServiceTier = %q, want %q", patched.ServiceTier, "priority")
	}

	// 4. Submitting input launches driver with LaunchSpec.ServiceTier == "priority".
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(),
		SessionID: created.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "run fast",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	mu.Lock()
	gotSpec := launchSpec
	mu.Unlock()
	if gotSpec.ServiceTier != "priority" {
		t.Fatalf("LaunchSpec.ServiceTier = %q, want %q", gotSpec.ServiceTier, "priority")
	}
}

func TestEngineCapabilitiesPushDetectsServiceTierChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	drv := &liveMockDriver{
		name: "codex",
		caps: domain.Capabilities{
			Harness:            "codex",
			Availability:       domain.HarnessReady,
			DefaultServiceTier: "default",
			Models: []domain.ModelInfo{
				{
					ID:                 "gpt-6.2-sol",
					DisplayName:        "GPT-6.2-Sol",
					DefaultServiceTier: "default",
					ServiceTiers: []domain.ServiceTierOption{
						{ID: "priority", Name: "Fast", Description: "2x speed"},
					},
				},
			},
		},
	}

	eng, err := engine.New(engine.Config{
		Store:    newMockStore("node-tier-cap", "epoch-1"),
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
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	sub, err := eng.SubscribeCapabilities(ctx)
	if err != nil {
		t.Fatalf("SubscribeCapabilities: %v", err)
	}
	defer sub.Close()

	// Prime initial snapshot.
	drv.setCapsAndNotify(drv.caps)
	select {
	case <-sub.Events():
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial capabilities push")
	}

	// Mutating only ServiceTiers and DefaultServiceTier must emit a new broadcast.
	next := domain.Capabilities{
		Harness:            "codex",
		Availability:       domain.HarnessReady,
		DefaultServiceTier: "priority",
		Models: []domain.ModelInfo{
			{
				ID:                 "gpt-6.2-sol",
				DisplayName:        "GPT-6.2-Sol",
				DefaultServiceTier: "priority",
				ServiceTiers: []domain.ServiceTierOption{
					{ID: "priority", Name: "Fast", Description: "2x speed"},
					{ID: "ultrafast", Name: "Ultrafast", Description: "Fastest"},
				},
			},
		},
	}
	drv.setCapsAndNotify(next)

	select {
	case caps := <-sub.Events():
		if len(caps) != 1 || caps[0].DefaultServiceTier != "priority" || len(caps[0].Models[0].ServiceTiers) != 2 {
			t.Fatalf("unexpected pushed capabilities after serviceTier update: %+v", caps)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for serviceTier capabilities push")
	}
}
