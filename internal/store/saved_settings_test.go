package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestUserMessageSavedSettingsSnapshotLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	const sessionID = "sess-saved-settings"
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID:      sessionID,
		Title:          "Saved Settings",
		Harness:        "codex",
		ModelID:        "model-1",
		ThinkingLevel:  "low",
		PermissionMode: "manual",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	patchSettings := func(modelID, thinkingLevel, permissionMode string) {
		t.Helper()
		if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
			SessionID:      sessionID,
			ModelID:        &modelID,
			ThinkingLevel:  &thinkingLevel,
			PermissionMode: &permissionMode,
		}); err != nil {
			t.Fatalf("PatchSession(%s,%s,%s): %v", modelID, thinkingLevel, permissionMode, err)
		}
	}
	beginDirect := func(req domain.BeginDirectInputReq) domain.DirectInputLease {
		t.Helper()
		req.SessionID = sessionID
		req.TurnID = "turn-1"
		lease, err := st.BeginDirectInput(ctx, req)
		if err != nil {
			t.Fatalf("BeginDirectInput(%s): %v", req.CommandID, err)
		}
		return lease
	}
	enqueue := func(id, text string) domain.QueuedMessage {
		t.Helper()
		msg, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
			CommandID: "cmd-" + id,
			BodyHash:  "hash-" + id,
			SessionID: sessionID,
			MessageID: id,
			Text:      text,
		})
		if err != nil {
			t.Fatalf("EnqueueMessage(%s): %v", id, err)
		}
		return msg
	}
	msgEvent := func(turnID, role, text string) domain.NewStreamEvent {
		t.Helper()
		raw, err := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage,
			Role: role,
			Text: text,
		})
		if err != nil {
			t.Fatalf("marshal %s payload: %v", text, err)
		}
		return domain.NewStreamEvent{
			StreamID:    "root",
			TurnID:      turnID,
			Kind:        domain.StreamEventKindMessage,
			PayloadJSON: raw,
		}
	}

	// 1. Direct send captures initial session settings.
	if lease := beginDirect(domain.BeginDirectInputReq{
		CommandID: "cmd-send-1",
		BodyHash:  "hash-send-1",
		AttemptID: "att-send-1",
		Mode:      domain.InputModeSend,
		Text:      "direct-send",
	}); lease.Event == nil {
		t.Fatalf("BeginDirectInput send: expected event, got %+v", lease)
	}

	// 2. Patch session, then replay the same command key: original snapshot must remain intact.
	patchSettings("model-2", "high", "automatic")
	if replay := beginDirect(domain.BeginDirectInputReq{
		CommandID: "cmd-send-1",
		BodyHash:  "hash-send-1",
		AttemptID: "att-send-1-retry",
		Mode:      domain.InputModeSend,
		Text:      "direct-send",
	}); !replay.Replayed || replay.Event != nil {
		t.Fatalf("BeginDirectInput replay: got %+v", replay)
	}

	// 3. Direct steer captures the patched settings.
	if lease := beginDirect(domain.BeginDirectInputReq{
		CommandID: "cmd-steer-1",
		BodyHash:  "hash-steer-1",
		AttemptID: "att-steer-1",
		Mode:      domain.InputModeSteer,
		Text:      "direct-steer",
	}); lease.Event == nil {
		t.Fatalf("BeginDirectInput steer: expected event, got %+v", lease)
	}

	// 4. Enqueue two messages under model-2, then change settings before promotion and dispatch.
	qPromote := enqueue("q-promote", "promoted-from-queue")
	enqueue("q-auto", "auto-dispatched-from-queue")

	patchSettings("model-3", "medium", "plan")
	if lease := beginDirect(domain.BeginDirectInputReq{
		CommandID:     "cmd-promote-steer",
		BodyHash:      "hash-promote-steer",
		AttemptID:     "att-promote-1",
		Mode:          domain.InputModeSteer,
		QueuedMessage: &domain.SteerQueuedMessageRef{ID: qPromote.ID, Version: qPromote.Version},
	}); lease.Event == nil {
		t.Fatalf("BeginDirectInput promote: expected event, got %+v", lease)
	}

	patchSettings("model-4", "", "unrestricted")
	if autoLease, err := st.ClaimNextQueuedForDispatch(ctx, sessionID); err != nil || autoLease == nil || autoLease.MessageEvent == nil {
		t.Fatalf("ClaimNextQueuedForDispatch: lease=%+v err=%v", autoLease, err)
	}

	// 5. Assistant messages and legacy user messages without savedSettings remain untouched.
	if _, err := st.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		msgEvent("turn-1", "assistant", "assistant-reply"),
		msgEvent("turn-legacy", "user", "legacy-user-without-settings"),
	}); err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}

	// Final patch proves reads never substitute current session settings onto past events.
	patchSettings("model-5", "low", "manual")

	wantByText := map[string]*domain.ExecutionSettings{
		"direct-send": {
			Harness:        "codex",
			ModelID:        "model-1",
			ThinkingLevel:  "low",
			PermissionMode: "manual",
		},
		"direct-steer": {
			Harness:        "codex",
			ModelID:        "model-2",
			ThinkingLevel:  "high",
			PermissionMode: "automatic",
		},
		"promoted-from-queue": {
			Harness:        "codex",
			ModelID:        "model-3",
			ThinkingLevel:  "medium",
			PermissionMode: "plan",
		},
		"auto-dispatched-from-queue": {
			Harness:        "codex",
			ModelID:        "model-4",
			PermissionMode: "unrestricted",
		},
		"assistant-reply":              nil,
		"legacy-user-without-settings": nil,
	}

	verifyEvents := func(source string, events []domain.StreamEvent) {
		t.Helper()
		seen := make(map[string]int, len(wantByText))
		for _, ev := range events {
			if ev.Kind != domain.StreamEventKindMessage {
				continue
			}
			var payload domain.MessageEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
				t.Fatalf("%s unmarshal seq %d: %v", source, ev.Seq, err)
			}
			want, ok := wantByText[payload.Text]
			if !ok {
				continue
			}
			seen[payload.Text]++
			if !reflect.DeepEqual(payload.SavedSettings, want) {
				t.Fatalf("%s message %q savedSettings = %+v, want %+v", source, payload.Text, payload.SavedSettings, want)
			}
			if payload.Text == "auto-dispatched-from-queue" {
				var raw map[string]any
				if err := json.Unmarshal(ev.PayloadJSON, &raw); err != nil {
					t.Fatalf("%s unmarshal raw seq %d: %v", source, ev.Seq, err)
				}
				saved, _ := raw["savedSettings"].(map[string]any)
				if _, exists := saved["thinkingLevel"]; exists {
					t.Fatalf("%s unexpected empty thinkingLevel in %s", source, ev.PayloadJSON)
				}
			}
		}
		for text := range wantByText {
			if seen[text] != 1 {
				t.Fatalf("%s message %q count = %d, want 1", source, text, seen[text])
			}
		}
	}

	snap, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	verifyEvents("snapshot", snap.Events)

	afterEvents, _, err := st.ReadEventsAfter(ctx, sessionID, 0, 0)
	if err != nil {
		t.Fatalf("ReadEventsAfter: %v", err)
	}
	verifyEvents("events_after", afterEvents)
}
