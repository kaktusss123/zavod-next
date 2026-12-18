package codex_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestCodexLiveTurnSettingsAppliedOnNextTurn(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	dir := t.TempDir()
	logPath := filepath.Join(dir, "rpc.log")
	d := fakeDriver("runtime_settings_seam", map[string]string{
		"ZAVOD_CODEX_LOG_FILE": logPath,
	})
	sink := newRecordingSink()
	sess, err := d.Start(ctx, domain.LaunchSpec{
		SessionID:     "sess-live-codex",
		WorkspaceDir:  dir,
		ModelID:       "gpt-6.2-sol",
		ThinkingLevel: "medium",
		ServiceTier:   "default",
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close(context.Background()) })

	hasCompleted := func(turnID string) bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		for _, ev := range sink.events {
			if ev.Kind != domain.StreamEventKindTurn || ev.StreamID != "root" || ev.TurnID != turnID {
				continue
			}
			var p domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err == nil && p.DeliveryAttemptID == "" && p.Status == domain.TurnStatusCompleted {
				return true
			}
		}
		return false
	}

	// Turn 1 uses initial settings.
	res1 := sess.SendInput(ctx, domain.TurnInput{
		TurnID:   "local-1",
		Text:     "turn-1",
		Settings: &domain.TurnSettings{ModelID: "gpt-6.2-sol", ThinkingLevel: "medium", ServiceTier: "default"},
	}, domain.DeliveryGuard{})
	if res1.State != domain.DeliveryStateDelivered {
		t.Fatalf("turn-1 send = %+v, want delivered", res1)
	}
	waitUntil(t, 3*time.Second, func() bool {
		return hasCompleted("local-1")
	})

	// Turn 2 switches model, effort, and serviceTier live without restarting.
	res2 := sess.SendInput(ctx, domain.TurnInput{
		TurnID:   "local-2",
		Text:     "turn-2",
		Settings: &domain.TurnSettings{ModelID: "gpt-6.3-astra", ThinkingLevel: "high", ServiceTier: "ultrafast"},
	}, domain.DeliveryGuard{})
	if res2.State != domain.DeliveryStateDelivered {
		t.Fatalf("turn-2 send = %+v, want delivered", res2)
	}
	waitUntil(t, 3*time.Second, func() bool {
		return hasCompleted("local-2")
	})

	// Turn 3 switches to a model without serviceTier (empty tier omitted on wire).
	res3 := sess.SendInput(ctx, domain.TurnInput{
		TurnID:   "local-3",
		Text:     "turn-3",
		Settings: &domain.TurnSettings{ModelID: "gpt-5.4-mini", ThinkingLevel: "low", ServiceTier: ""},
	}, domain.DeliveryGuard{})
	if res3.State != domain.DeliveryStateDelivered {
		t.Fatalf("turn-3 send = %+v, want delivered", res3)
	}
	waitUntil(t, 3*time.Second, func() bool {
		return hasCompleted("local-3")
	})

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read rpc log: %v", err)
	}
	var turnStarts []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var msg struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		if msg.Method == "turn/start" {
			turnStarts = append(turnStarts, msg.Params)
		}
	}
	if len(turnStarts) != 3 {
		t.Fatalf("turn/start count = %d, want 3 (%v)", len(turnStarts), turnStarts)
	}
	if turnStarts[0]["model"] != "gpt-6.2-sol" || turnStarts[0]["effort"] != "medium" || turnStarts[0]["serviceTier"] != "default" {
		t.Fatalf("turn 1 params = %v", turnStarts[0])
	}
	if turnStarts[1]["model"] != "gpt-6.3-astra" || turnStarts[1]["effort"] != "high" || turnStarts[1]["serviceTier"] != "ultrafast" {
		t.Fatalf("turn 2 params = %v", turnStarts[1])
	}
	if turnStarts[2]["model"] != "gpt-5.4-mini" || turnStarts[2]["effort"] != "low" {
		t.Fatalf("turn 3 params = %v", turnStarts[2])
	}
	if _, hasTier := turnStarts[2]["serviceTier"]; hasTier {
		t.Fatalf("turn 3 unexpectedly sent serviceTier: %v", turnStarts[2])
	}

	// Verify root stream upserts track live model transitions and turn events record Sent settings.
	sink.mu.Lock()
	var rootModels []string
	for _, st := range sink.streams {
		if st.ID == "root" && st.ModelID != "" {
			rootModels = append(rootModels, st.ModelID)
		}
	}
	sentByTurn := make(map[string]*domain.ExecutionSettings)
	for _, ev := range sink.events {
		if ev.Kind != domain.StreamEventKindTurn || ev.StreamID != "root" {
			continue
		}
		var p domain.TurnEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &p); err == nil && p.DeliveryAttemptID == "" && p.RuntimeSettings != nil && p.RuntimeSettings.Sent != nil {
			sentByTurn[ev.TurnID] = p.RuntimeSettings.Sent
		}
	}
	sink.mu.Unlock()

	wantRootModels := []string{"gpt-6.2-sol", "gpt-6.3-astra", "gpt-5.4-mini"}
	if !reflect.DeepEqual(rootModels, wantRootModels) {
		t.Fatalf("root stream upserts = %v, want %v", rootModels, wantRootModels)
	}
	wantSent := map[string]*domain.ExecutionSettings{
		"local-1": {ModelID: "gpt-6.2-sol", ThinkingLevel: "medium", ServiceTier: "default"},
		"local-2": {ModelID: "gpt-6.3-astra", ThinkingLevel: "high", ServiceTier: "ultrafast"},
		"local-3": {ModelID: "gpt-5.4-mini", ThinkingLevel: "low"},
	}
	for turnID, want := range wantSent {
		if got := sentByTurn[turnID]; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s RuntimeSettings.Sent = %+v, want %+v", turnID, got, want)
		}
	}
}
