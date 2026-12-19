package pi

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestRecordObserved(t *testing.T) {
	msg := func(provider, model, thinking, responseID, stopReason string) assistantMessage {
		return assistantMessage{
			messageWire:   messageWire{Role: "assistant", StopReason: stopReason},
			Provider:      optionalString(provider),
			Model:         optionalString(model),
			ThinkingLevel: optionalString(thinking),
			ResponseID:    optionalString(responseID),
		}
	}
	obs := func(provider, modelID, thinking string) *domain.ExecutionSettings {
		return &domain.ExecutionSettings{
			Harness:       HarnessName,
			Provider:      provider,
			ModelID:       modelID,
			ThinkingLevel: thinking,
		}
	}

	cases := []struct {
		name string
		msgs []assistantMessage
		want *domain.ExecutionSettings
	}{
		{
			name: "single_proven_response",
			msgs: []assistantMessage{msg("openai", "gpt-5", "high", "resp-1", "stop")},
			want: obs("openai", "gpt-5", "high"),
		},
		{
			name: "model_with_slash_kept_separate",
			msgs: []assistantMessage{msg("openrouter", "anthropic/claude-sonnet-4", "high", "resp-1", "stop")},
			want: obs("openrouter", "anthropic/claude-sonnet-4", "high"),
		},
		{
			name: "legacy_proven_stop_reasons",
			msgs: []assistantMessage{
				msg("openai", "gpt-5", "medium", "", "toolUse"),
				msg("openai", "gpt-5", "medium", "", "length"),
			},
			want: obs("openai", "gpt-5", "medium"),
		},
		{
			name: "missing_fields_no_fallback",
			msgs: []assistantMessage{msg("", "", "", "resp-2", "stop")},
			want: obs("", "", ""),
		},
		{
			name: "provider_only",
			msgs: []assistantMessage{msg("openai", "", "", "resp-3", "stop")},
			want: obs("openai", "", ""),
		},
		{
			name: "model_only",
			msgs: []assistantMessage{msg("", "gpt-5", "", "resp-4", "stop")},
			want: obs("", "gpt-5", ""),
		},
		{
			name: "untrimmed_identifiers_not_merged",
			msgs: []assistantMessage{
				msg("openai", "gpt-5", "high", "r1", "toolUse"),
				msg("openai", " gpt-5 ", "high", "r2", "stop"),
			},
			want: obs("openai", "", "high"),
		},
		{
			name: "synthetic_error_before_response",
			msgs: []assistantMessage{msg("openai", "gpt-5", "high", "", "error")},
		},
		{
			name: "synthetic_abort_before_response",
			msgs: []assistantMessage{msg("openai", "gpt-5", "high", "", "aborted")},
		},
		{
			name: "abort_after_response_id",
			msgs: []assistantMessage{msg("openai", "gpt-5", "high", "resp-a", "aborted")},
			want: obs("openai", "gpt-5", "high"),
		},
		{
			name: "retry_after_synthetic_error",
			msgs: []assistantMessage{
				msg("wrong", "wrong-m", "low", "", "error"),
				msg("openai", "gpt-5", "high", "resp-ok", "stop"),
			},
			want: obs("openai", "gpt-5", "high"),
		},
		{
			name: "unknown_stop_reason_without_response_id",
			msgs: []assistantMessage{msg("openai", "gpt-5", "high", "", "content_filter")},
		},
		{
			name: "proven_then_unknown_stop_reason_is_ambiguous",
			msgs: []assistantMessage{
				msg("openai", "gpt-5", "high", "r1", "toolUse"),
				msg("anthropic", "claude", "low", "", "content_filter"),
			},
		},
		{
			name: "unknown_stop_reason_then_proven_is_ambiguous",
			msgs: []assistantMessage{
				msg("anthropic", "claude", "low", "", "content_filter"),
				msg("openai", "gpt-5", "high", "r1", "stop"),
			},
		},
		{
			name: "same_model_different_providers",
			msgs: []assistantMessage{
				msg("openai", "gpt-5", "high", "r1", "toolUse"),
				msg("azure", "gpt-5", "high", "r2", "stop"),
			},
			want: obs("", "", "high"),
		},
		{
			name: "same_model_missing_provider_in_one",
			msgs: []assistantMessage{
				msg("openai", "gpt-5", "high", "r1", "toolUse"),
				msg("", "gpt-5", "high", "r2", "stop"),
			},
			want: obs("", "", "high"),
		},
		{
			name: "incomplete_first_not_overwritten",
			msgs: []assistantMessage{
				msg("", "", "", "r1", "toolUse"),
				msg("openai", "gpt-5", "high", "r2", "stop"),
			},
			want: obs("", "", ""),
		},
		{
			name: "same_provider_different_model_and_thinking",
			msgs: []assistantMessage{
				msg("openai", "gpt-5", "high", "r1", "toolUse"),
				msg("openai", "gpt-4", "low", "r2", "stop"),
			},
			want: obs("openai", "", ""),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var turn activeTurn
			for _, m := range tc.msgs {
				turn.recordObserved(m)
			}
			if !reflect.DeepEqual(turn.observed, tc.want) {
				t.Fatalf("observed = %+v, want %+v", turn.observed, tc.want)
			}
		})
	}
}

func TestRuntimeSettingsEventFlow(t *testing.T) {
	spec := domain.LaunchSpec{
		SessionID:     "s1",
		Harness:       HarnessName,
		ModelID:       "launch/model",
		ThinkingLevel: "low",
	}
	launchOnly := domain.NewLaunchRuntimeSettings(spec)

	t.Run("ignores_non_assistant_and_blank_response_id", func(t *testing.T) {
		sink := newTestSink()
		s := newSession(Config{}, spec, sink)
		defer s.closeCancel()
		s.turn = &activeTurn{id: "t1", ref: &rpcTurn{}, writes: make(map[*turnWrite]struct{}), tools: make(map[string]domain.ToolCallEventPayload)}

		feed := func(kind, raw string) {
			t.Helper()
			if err := s.handleEvent(kind, json.RawMessage(raw)); err != nil {
				t.Fatalf("handleEvent(%s): %v", kind, err)
			}
		}

		// Pre-start, non-assistant, whitespace-only responseId with aborted stopReason are ignored.
		feed("message_end", `{"type":"message_end","message":{"role":"assistant","provider":"stale","model":"m","responseId":"r0","stopReason":"stop"}}`)
		feed("agent_start", `{"type":"agent_start"}`)
		feed("custom_event", `{"type":"custom_event","provider":"bad","model":"bad"}`)
		feed("message_start", `{"type":"message_start","message":{"role":"assistant","provider":"bad","model":"bad"}}`)
		feed("message_end", `{"type":"message_end","message":{"role":"user","provider":"openai","model":"gpt-5","responseId":"r1","stopReason":"stop"}}`)
		feed("message_end", `{"type":"message_end","message":{"role":"toolResult","provider":"openai","model":"gpt-5","responseId":"r1","stopReason":"stop"}}`)
		feed("message_end", `{"type":"message_end","message":{"role":"assistant","provider":"openai","model":"gpt-5","responseId":"   ","stopReason":"aborted"}}`)
		feed("agent_end", `{"type":"agent_end","willRetry":false}`)
		feed("agent_settled", `{"type":"agent_settled","aborted":false}`)

		started := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON)
		if !reflect.DeepEqual(started.RuntimeSettings, launchOnly) {
			t.Fatalf("started = %+v, want launch only", started.RuntimeSettings)
		}
		termEv := receive(t, sink.events)
		terminal := decode[domain.TurnEventPayload](t, termEv.PayloadJSON)
		if !reflect.DeepEqual(terminal.RuntimeSettings, launchOnly) {
			t.Fatalf("terminal = %+v, want launch only", terminal.RuntimeSettings)
		}
		if strings.Contains(string(termEv.PayloadJSON), "responseId") {
			t.Fatalf("terminal leaked responseId: %s", termEv.PayloadJSON)
		}
	})

	t.Run("malformed_metadata_keeps_text_and_settling_freezes_observed", func(t *testing.T) {
		sink := newTestSink()
		s := newSession(Config{}, spec, sink)
		defer s.closeCancel()
		turn := &activeTurn{id: "t1", ref: &rpcTurn{}, writes: make(map[*turnWrite]struct{}), tools: make(map[string]domain.ToolCallEventPayload)}
		s.turn = turn

		feed := func(kind, raw string) {
			t.Helper()
			if err := s.handleEvent(kind, json.RawMessage(raw)); err != nil {
				t.Fatalf("handleEvent(%s): %v", kind, err)
			}
		}

		feed("agent_start", `{"type":"agent_start"}`)
		feed("message_end", `{"type":"message_end","message":{"role":"assistant","provider":123,"model":{"id":"x"},"thinkingLevel":true,"responseId":["r"],"stopReason":"stop","content":[{"type":"text","text":"kept"}]}}`)
		turn.settling = true
		feed("message_end", `{"type":"message_end","message":{"role":"assistant","provider":"late","model":"late","responseId":"r2","stopReason":"stop"}}`)
		turn.settling = false
		feed("agent_end", `{"type":"agent_end","willRetry":false}`)
		feed("agent_settled", `{"type":"agent_settled","aborted":false}`)

		_ = receive(t, sink.events) // started
		msgEv := decode[domain.MessageEventPayload](t, receive(t, sink.events).PayloadJSON)
		if msgEv.Text != "kept" {
			t.Fatalf("text = %q, want kept", msgEv.Text)
		}
		termEv := receive(t, sink.events)
		terminal := decode[domain.TurnEventPayload](t, termEv.PayloadJSON)
		wantTerm := domain.NewLaunchRuntimeSettings(spec)
		wantTerm.Observed = &domain.ExecutionSettings{Harness: HarnessName}
		wantTerm.Scope = domain.RuntimeSettingsScopeResponse
		if !reflect.DeepEqual(terminal.RuntimeSettings, wantTerm) {
			t.Fatalf("terminal = %+v, want %+v", terminal.RuntimeSettings, wantTerm)
		}
		if strings.Contains(string(termEv.PayloadJSON), "responseId") {
			t.Fatalf("terminal leaked responseId: %s", termEv.PayloadJSON)
		}
	})
}

func TestRuntimeSettingsSubprocessReuseAndSteer(t *testing.T) {
	cfg, _ := fakeConfig(t, "")
	sink := newTestSink()
	spec := launchSpec(t)
	spec.Harness, spec.ModelID, spec.ThinkingLevel = HarnessName, "example/models/fast", "low"
	s := startSession(t, New(cfg), spec, sink)
	sessionSnap := domain.NewLaunchRuntimeSettings(spec)
	sessionSnap.Observed = &domain.ExecutionSettings{
		Harness:       HarnessName,
		Provider:      "example",
		ModelID:       "models/fast",
		ThinkingLevel: "low",
	}
	sessionSnap.Scope = domain.RuntimeSettingsScopeSession

	// Turn 1: launch reflects LaunchSpec; startup set_model/set_thinking_level do not populate sent;
	// turn start carries session-scoped observed state and terminal upgrades to response-proven observed.
	if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t1", Text: "observed"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("t1 send: %+v", got)
	}
	if got := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON); !reflect.DeepEqual(got.RuntimeSettings, sessionSnap) {
		t.Fatalf("t1 start = %+v, want %+v", got.RuntimeSettings, sessionSnap)
	}
	_, t1Term := collectTurnUntilTerminal(t, sink, "t1")
	wantT1 := domain.NewLaunchRuntimeSettings(spec)
	wantT1.Observed = &domain.ExecutionSettings{
		Harness:       HarnessName,
		Provider:      "actual",
		ModelID:       "vendor/model-b",
		ThinkingLevel: "high",
	}
	wantT1.Scope = domain.RuntimeSettingsScopeResponse
	if !reflect.DeepEqual(t1Term.RuntimeSettings, wantT1) {
		t.Fatalf("t1 terminal = %+v, want %+v", t1Term.RuntimeSettings, wantT1)
	}

	// Turn 2 on the reused process: launch stays original, response observation resets back to session scope.
	if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t2", Text: "ordinary"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("t2 send: %+v", got)
	}
	if got := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON); !reflect.DeepEqual(got.RuntimeSettings, sessionSnap) {
		t.Fatalf("t2 start = %+v, want %+v", got.RuntimeSettings, sessionSnap)
	}
	if _, t2Term := collectTurnUntilTerminal(t, sink, "t2"); !reflect.DeepEqual(t2Term.RuntimeSettings, sessionSnap) {
		t.Fatalf("t2 terminal = %+v, want %+v", t2Term.RuntimeSettings, sessionSnap)
	}

	// Turn 3 with steer: steer does not emit a second started event or alter launch/session snapshot.
	if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t3", Text: "hold"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("t3 send: %+v", got)
	}
	_ = waitTurnStarted(t, sink, "t3")
	if got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t3", Text: "settle-now"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("t3 steer: %+v", got)
	}
	next := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON)
	if next.Status != domain.TurnStatusCompleted || !reflect.DeepEqual(next.RuntimeSettings, sessionSnap) {
		t.Fatalf("t3 after steer = %+v, want completed with session snapshot", next)
	}
}
