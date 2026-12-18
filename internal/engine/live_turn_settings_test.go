package engine_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func TestEngineLiveTurnSettingsAndCapabilityPropagation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	st := newMockStore("node-live", "epoch-1")
	var (
		mu         sync.Mutex
		startCount int
		received   []domain.TurnInput
		ds         *mockDriverSession
	)
	drv := &mockDriver{
		name: "pi",
		onStart: func(_ context.Context, _ domain.LaunchSpec, _ func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			mu.Lock()
			startCount++
			sess := newMockDriverSession(201, "pi-native-1", sink)
			sess.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				mu.Lock()
				received = append(received, input)
				mu.Unlock()
				go func() {
					raw, _ := json.Marshal(domain.TurnEventPayload{
						Kind:   domain.StreamEventKindTurn,
						Status: domain.TurnStatusCompleted,
					})
					_ = sink.OnEvent(context.Background(), domain.NewStreamEvent{
						StreamID:    "root",
						TurnID:      input.TurnID,
						Kind:        domain.StreamEventKindTurn,
						PayloadJSON: raw,
						CreatedAt:   time.Now().UTC(),
					})
				}()
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			ds = sess
			mu.Unlock()
			return sess, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:    st,
		NodeName: "live-node",
		NodeRole: domain.NodeRoleLocal,
		Drivers:  map[string]domain.HarnessDriver{"pi": drv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	// 1. NodeIdentity advertises SupportsLiveTurnSettings.
	idInfo, err := eng.NodeIdentity(ctx)
	if err != nil || !idInfo.SupportsLiveTurnSettings {
		t.Fatalf("NodeIdentity SupportsLiveTurnSettings = (%v, %v), want true", idInfo.SupportsLiveTurnSettings, err)
	}

	// 2. Create session and run first direct turn with initial settings.
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:     uuid.NewString(),
		Title:         "Live Switch",
		Harness:       "pi",
		ModelID:       "openai-codex/gpt-5",
		ThinkingLevel: "low",
		ServiceTier:   "default",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(),
		SessionID: created.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "turn 1",
	}); err != nil {
		t.Fatalf("SubmitInput turn 1: %v", err)
	}

	waitForIdle := func() {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			cur, gErr := st.GetSession(ctx, created.Session.ID)
			if gErr == nil && cur.Status == domain.SessionStatusIdle {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for session to become idle")
	}
	waitForIdle()

	// 3. Patch saved settings and send Turn 2 directly: reuses live process and forwards new settings.
	nextModel := "openai/gpt-5"
	nextThinking := "high"
	nextTier := "priority"
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID:     created.Session.ID,
		ModelID:       &nextModel,
		ThinkingLevel: &nextThinking,
		ServiceTier:   &nextTier,
	}); err != nil {
		t.Fatalf("PatchSession: %v", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(),
		SessionID: created.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "turn 2",
	}); err != nil {
		t.Fatalf("SubmitInput turn 2: %v", err)
	}
	waitForIdle()

	// 4. Patch again and enqueue Turn 3: queue dispatch also forwards the latest saved settings without restart.
	queuedModel := "zai/glm-5.3-flash"
	queuedThinking := ""
	queuedTier := ""
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID:     created.Session.ID,
		ModelID:       &queuedModel,
		ThinkingLevel: &queuedThinking,
		ServiceTier:   &queuedTier,
	}); err != nil {
		t.Fatalf("PatchSession before queue: %v", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: uuid.NewString(),
		SessionID: created.Session.ID,
		Mode:      domain.InputModeQueue,
		Text:      "turn 3 queued",
	}); err != nil {
		t.Fatalf("SubmitInput turn 3 queued: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(received)
		mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitForIdle()

	mu.Lock()
	gotStarts := startCount
	gotInputs := append([]domain.TurnInput(nil), received...)
	gotDS := ds
	mu.Unlock()
	if gotDS == nil || gotStarts != 1 {
		t.Fatalf("driver starts = %d, want 1 (live reuse without restart)", gotStarts)
	}
	if len(gotInputs) != 3 {
		t.Fatalf("received %d turns, want 3", len(gotInputs))
	}
	wantSettings := []domain.TurnSettings{
		{ModelID: "openai-codex/gpt-5", ThinkingLevel: "low", ServiceTier: "default"},
		{ModelID: "openai/gpt-5", ThinkingLevel: "high", ServiceTier: "priority"},
		{ModelID: "zai/glm-5.3-flash", ThinkingLevel: "", ServiceTier: ""},
	}
	for i, want := range wantSettings {
		if gotInputs[i].Settings == nil || *gotInputs[i].Settings != want {
			t.Fatalf("turn %d settings = %+v, want %+v", i+1, gotInputs[i].Settings, want)
		}
	}
}

func TestEngineCapabilitiesPushDetectsProviderChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	drv := &liveMockDriver{
		name: "pi",
		caps: domain.Capabilities{
			Harness:      "pi",
			Availability: domain.HarnessReady,
			Models: []domain.ModelInfo{
				{ID: "openai/gpt-5", DisplayName: "GPT-5", Provider: "openai"},
			},
		},
	}

	eng, err := engine.New(engine.Config{
		Store:    newMockStore("node-prov-cap", "epoch-1"),
		NodeName: "prov-node",
		NodeRole: domain.NodeRoleLocal,
		Drivers:  map[string]domain.HarnessDriver{"pi": drv},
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

	// Seed baseline snapshot.
	if _, err := eng.RefreshNodeInfo(ctx); err != nil {
		t.Fatalf("initial RefreshNodeInfo: %v", err)
	}
	select {
	case snap := <-sub.Events():
		if len(snap) != 1 || len(snap[0].Models) != 1 || snap[0].Models[0].Provider != "openai" {
			t.Fatalf("initial snapshot = %+v, want provider openai", snap)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial capabilities snapshot")
	}

	// Change only Provider -> must broadcast update.
	drv.setCapsAndNotify(domain.Capabilities{
		Harness:      "pi",
		Availability: domain.HarnessReady,
		Models: []domain.ModelInfo{
			{ID: "openai/gpt-5", DisplayName: "GPT-5", Provider: "openai-codex"},
		},
	})

	select {
	case snap := <-sub.Events():
		if len(snap) != 1 || len(snap[0].Models) != 1 || snap[0].Models[0].Provider != "openai-codex" {
			t.Fatalf("updated snapshot = %+v, want provider openai-codex", snap)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for provider-change capabilities broadcast")
	}
}
