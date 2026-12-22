package agy

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func mustMeta(t *testing.T, raw string) sessionMetadata {
	t.Helper()
	var m sessionMetadata
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func configUpdateRaw(sessionID, options string) json.RawMessage {
	return json.RawMessage(`{"sessionId":"` + sessionID + `","update":{"sessionUpdate":"config_option_update","configOptions":` + options + `}}`)
}

func modeUpdateRaw(sessionID, modeID string) json.RawMessage {
	return json.RawMessage(`{"sessionId":"` + sessionID + `","update":{"sessionUpdate":"current_mode_update","currentModeId":"` + modeID + `"}}`)
}

func findTurnEvidencePayload(t *testing.T, events []domain.NewStreamEvent, attemptID string, want domain.DeliveryEvidence) domain.TurnEventPayload {
	t.Helper()
	for _, ev := range events {
		if ev.Kind != domain.StreamEventKindTurn {
			continue
		}
		var payload domain.TurnEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.DeliveryAttemptID == attemptID && payload.DeliveryEvidence == want {
			return payload
		}
	}
	t.Fatalf("missing delivery evidence %q for attempt %q", want, attemptID)
	return domain.TurnEventPayload{}
}

func assertRuntimeSettings(t *testing.T, got *domain.RuntimeSettings, spec domain.LaunchSpec, wantObs *domain.ExecutionSettings) {
	t.Helper()
	want := domain.NewLaunchRuntimeSettings(spec)
	if wantObs != nil {
		want.Observed = wantObs
		want.Scope = domain.RuntimeSettingsScopeSession
	}
	if got == nil {
		t.Fatalf("runtimeSettings = nil, want %+v (observed=%+v)", want, want.Observed)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("runtimeSettings = %+v (observed=%+v), want %+v (observed=%+v)",
			got, got.Observed, want, want.Observed)
	}
}

func snapshotRuntimeSettings(s *Session) *domain.RuntimeSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runtimeSettingsLocked()
}

func TestObservedSettingsReconciliation(t *testing.T) {
	launchSpec := domain.LaunchSpec{
		Harness:        HarnessName,
		ModelID:        "pro",
		ThinkingLevel:  "medium",
		PermissionMode: "auto",
	}

	setterCases := []struct {
		name      string
		initial   *domain.ExecutionSettings
		notifyRaw json.RawMessage
		replyRaw  string
		target    setterTarget
		requested string
		wantObs   *domain.ExecutionSettings
	}{
		{
			name:      "partial setter snapshot drops omitted stale fields",
			initial:   &domain.ExecutionSettings{ModelID: "flash", ThinkingLevel: "low", PermissionMode: "default"},
			replyRaw:  `{"configOptions":[{"id":"model","currentValue":"pro"}]}`,
			target:    setterTargetModel,
			requested: "pro",
			wantObs:   &domain.ExecutionSettings{ModelID: "pro"},
		},
		{
			name:      "explicit empty setter snapshot clears all fields",
			initial:   &domain.ExecutionSettings{ModelID: "flash", ThinkingLevel: "low", PermissionMode: "default"},
			replyRaw:  `{"configOptions":[]}`,
			target:    setterTargetModel,
			requested: "pro",
			wantObs:   nil,
		},
		{
			name:      "empty model setter invalidates model and thought without fabricating",
			initial:   &domain.ExecutionSettings{ModelID: "flash", ThinkingLevel: "low", PermissionMode: "default"},
			replyRaw:  `{}`,
			target:    setterTargetModel,
			requested: "pro",
			wantObs:   &domain.ExecutionSettings{PermissionMode: "default"},
		},
		{
			name:      "empty set_mode invalidates only mode",
			initial:   &domain.ExecutionSettings{ModelID: "pro", ThinkingLevel: "medium", PermissionMode: "default"},
			target:    setterTargetMode,
			requested: "auto",
			wantObs:   &domain.ExecutionSettings{ModelID: "pro", ThinkingLevel: "medium"},
		},
		{
			name: "concurrent notification race keeps only proven intersection",
			notifyRaw: configUpdateRaw("native-1",
				`[{"id":"model","currentValue":"pro"},{"id":"thought_level","currentValue":"high"},{"id":"mode","currentValue":"auto"}]`),
			replyRaw:  `{"configOptions":[{"id":"model","currentValue":"pro"},{"id":"thought_level","currentValue":"low"},{"id":"mode","currentValue":"default"}]}`,
			target:    setterTargetModel,
			requested: "pro",
			wantObs:   &domain.ExecutionSettings{ModelID: "pro"},
		},
		{
			name:      "concurrent current_mode_update matching set_mode survives empty reply",
			initial:   &domain.ExecutionSettings{ModelID: "pro", ThinkingLevel: "medium", PermissionMode: "default"},
			notifyRaw: modeUpdateRaw("native-1", "auto"),
			target:    setterTargetMode,
			requested: "auto",
			wantObs:   &domain.ExecutionSettings{ModelID: "pro", ThinkingLevel: "medium", PermissionMode: "auto"},
		},
		{
			name:      "concurrent stale current_mode_update is cleared by set_mode",
			initial:   &domain.ExecutionSettings{ModelID: "pro", PermissionMode: "default"},
			notifyRaw: modeUpdateRaw("native-1", "plan"),
			target:    setterTargetMode,
			requested: "auto",
			wantObs:   &domain.ExecutionSettings{ModelID: "pro"},
		},
	}

	for _, tc := range setterCases {
		t.Run(tc.name, func(t *testing.T) {
			s := newSession(Config{}, launchSpec, nil, "")
			s.nativeID = "native-1"
			s.observed = tc.initial

			before := s.observedVersion()
			if tc.notifyRaw != nil {
				s.handleNotification("session/update", tc.notifyRaw)
			}
			var returned *domain.ExecutionSettings
			var hasSnapshot bool
			if tc.replyRaw != "" {
				meta := mustMeta(t, tc.replyRaw)
				returned, hasSnapshot = observedFromMetadata(meta, meta.options())
			}
			s.reconcileObservedSetter(before, returned, hasSnapshot, tc.target, tc.requested)

			assertRuntimeSettings(t, snapshotRuntimeSettings(s), launchSpec, tc.wantObs)
		})
	}

	t.Run("legacy metadata, filtering, immutability, and clearing", func(t *testing.T) {
		legacy := mustMeta(t, `{"models":{"currentModelId":"flash-low"},"modes":{"currentModeId":"default"}}`)
		obs, ok := observedFromMetadata(legacy, legacy.options())
		if !ok || !reflect.DeepEqual(obs, &domain.ExecutionSettings{ModelID: "flash-low", PermissionMode: "default"}) {
			t.Fatalf("legacy observed = (%+v, %v), want verbatim flash-low/default", obs, ok)
		}

		s := newSession(Config{}, launchSpec, nil, "")
		// Replay before nativeID registration and foreign session updates are ignored.
		s.handleNotification("session/update", configUpdateRaw("native-1", `[{"id":"model","currentValue":"replayed"}]`))
		s.nativeID = "native-1"
		s.handleNotification("session/update", configUpdateRaw("other-session", `[{"id":"model","currentValue":"foreign"}]`))
		s.handleNotification("session/update", modeUpdateRaw("other-session", "plan"))
		assertRuntimeSettings(t, snapshotRuntimeSettings(s), launchSpec, nil)

		// Published snapshot stays immutable across subsequent updates.
		s.handleNotification("session/update", configUpdateRaw("native-1",
			`[{"id":"model","currentValue":"pro"},{"id":"thought_level","currentValue":"medium"}]`))
		first := snapshotRuntimeSettings(s)
		s.handleNotification("session/update", configUpdateRaw("native-1",
			`[{"id":"model","currentValue":"flash"},{"id":"thought_level","currentValue":"high"}]`))
		assertRuntimeSettings(t, first, launchSpec, &domain.ExecutionSettings{ModelID: "pro", ThinkingLevel: "medium"})
		assertRuntimeSettings(t, snapshotRuntimeSettings(s), launchSpec, &domain.ExecutionSettings{ModelID: "flash", ThinkingLevel: "high"})

		// Empty config_option_update clears previous snapshot and omits scope.
		s.handleNotification("session/update", configUpdateRaw("native-1", `[]`))
		assertRuntimeSettings(t, snapshotRuntimeSettings(s), launchSpec, nil)
	})

	t.Run("child journal turn events do not inherit root runtimeSettings", func(t *testing.T) {
		sink := recordingSink()
		s := newSession(Config{}, launchSpec, sink, "")
		s.nativeID = "native-1"
		s.observed = &domain.ExecutionSettings{ModelID: "pro", ThinkingLevel: "medium", PermissionMode: "auto"}
		child := childJournal{session: s, streamID: "agy-child-1"}
		child.beginTurn(t.Context())
		child.endTurn(t.Context(), domain.TurnStatusCompleted, "")
		for range 2 {
			ev := receive(t, sink.events)
			var payload domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
				t.Fatal(err)
			}
			if ev.StreamID != "agy-child-1" || payload.RuntimeSettings != nil {
				t.Fatalf("child turn leaked runtimeSettings: stream=%q payload=%+v", ev.StreamID, payload)
			}
		}
	})
}

func TestRuntimeSettingsTurnLifecycleSteerAndReuse(t *testing.T) {
	cfg, _ := fakeConfig(t, "confirmed-options")
	sink := recordingSink()
	spec := domain.LaunchSpec{
		Harness:        HarnessName,
		ModelID:        "pro",
		ThinkingLevel:  "medium",
		PermissionMode: "auto",
	}
	session := startSession(t, New(cfg), spec, sink).(*Session)

	sendWithAttempt(t, session, "turn-1", "steer-primary", "att-1")

	// Observe the in-flight written snapshot before triggering mid-turn updates.
	for {
		ev := receive(t, sink.events)
		if ev.Kind != domain.StreamEventKindTurn {
			continue
		}
		var payload domain.TurnEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.DeliveryAttemptID == "att-1" && payload.DeliveryEvidence == domain.DeliveryEvidenceWritten {
			assertRuntimeSettings(t, payload.RuntimeSettings, spec,
				&domain.ExecutionSettings{ModelID: "pro", ThinkingLevel: "medium"})
			break
		}
	}

	steerWithAttempt(t, session, "turn-1", "steer-settle-self", "att-steer")

	// Update session options mid-turn and send a foreign-session update that must be ignored.
	if _, err := session.tr.Load().Notify(t.Context(), "test/config-update", map[string]any{
		"sessionId": "native-1",
		"update": map[string]any{
			"sessionUpdate": "config_option_update",
			"configOptions": []map[string]string{
				{"id": "model", "currentValue": "flash"},
				{"id": "thought_level", "currentValue": "high"},
				{"id": "mode", "currentValue": "auto"},
			},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := session.tr.Load().Notify(t.Context(), "test/config-update", map[string]any{
		"sessionId": "other-session",
		"update": map[string]any{
			"sessionUpdate": "config_option_update",
			"configOptions": []map[string]string{{"id": "model", "currentValue": "wrong"}},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
		t.Fatal(err)
	}

	end1, postEvents := terminal(t, sink, "turn-1")
	steerWritten := findTurnEvidencePayload(t, postEvents, "att-steer", domain.DeliveryEvidenceWritten)
	steerDone := findTurnEvidencePayload(t, postEvents, "att-steer", domain.DeliveryEvidenceCompleted)
	if steerWritten.RuntimeSettings != nil || steerDone.RuntimeSettings != nil {
		t.Fatalf("steer must not attach runtimeSettings: written=%+v done=%+v", steerWritten.RuntimeSettings, steerDone.RuntimeSettings)
	}
	wantUpdatedObs := &domain.ExecutionSettings{ModelID: "flash", ThinkingLevel: "high", PermissionMode: "auto"}
	assertRuntimeSettings(t, end1.RuntimeSettings, spec, wantUpdatedObs)

	// Repeat turn on the same reused process keeps original launch and latest session observed.
	sendWithAttempt(t, session, "turn-2", "continue", "att-2")
	end2, events2 := terminal(t, sink, "turn-2")
	written2 := findTurnEvidencePayload(t, events2, "att-2", domain.DeliveryEvidenceWritten)
	assertRuntimeSettings(t, written2.RuntimeSettings, spec, wantUpdatedObs)
	assertRuntimeSettings(t, end2.RuntimeSettings, spec, wantUpdatedObs)
}

func TestRuntimeSettingsOmittedWhenUnconfirmed(t *testing.T) {
	t.Run("empty setter replies clear stale session/new snapshot", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		spec := domain.LaunchSpec{
			Harness:        HarnessName,
			ModelID:        "pro",
			ThinkingLevel:  "medium",
			PermissionMode: "auto",
		}
		session := startSession(t, New(cfg), spec, sink)
		sendWithAttempt(t, session, "turn-unconfirmed", "continue", "att-unconfirmed")
		end, events := terminal(t, sink, "turn-unconfirmed")
		written := findTurnEvidencePayload(t, events, "att-unconfirmed", domain.DeliveryEvidenceWritten)
		assertRuntimeSettings(t, written.RuntimeSettings, spec, nil)
		assertRuntimeSettings(t, end.RuntimeSettings, spec, nil)
	})

	t.Run("session/load replay does not populate observed", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		spec := domain.LaunchSpec{Harness: HarnessName, NativeSessionID: "native-1"}
		session := startSession(t, New(cfg), spec, sink)
		sendWithAttempt(t, session, "turn-loaded", "continue", "att-loaded")
		end, _ := terminal(t, sink, "turn-loaded")
		assertRuntimeSettings(t, end.RuntimeSettings, spec, nil)
	})
}

func TestResolveChildModelAndThinking(t *testing.T) {
	s := newSession(Config{}, domain.LaunchSpec{
		Harness:       HarnessName,
		ModelID:       "gemini-4-neon",
		ThinkingLevel: "high",
	}, nil, "")
	s.activeModelID = "gemini-4-neon"
	s.activeThinkingLevel = "xhigh"

	cases := []struct {
		raw          string
		wantModel    string
		wantThinking string
	}{
		{raw: "", wantModel: "gemini-4-neon", wantThinking: "xhigh"},
		{raw: `{"Model":"inherit"}`, wantModel: "gemini-4-neon", wantThinking: "xhigh"},
		{raw: `{"Model":"Gemini Neon (High)"}`, wantModel: "Gemini Neon", wantThinking: "high"},
		{raw: `{"Model":"Gemini Neon (XHigh)"}`, wantModel: "Gemini Neon", wantThinking: "xhigh"},
		{raw: `{"model":"gemini-4-neon-medium"}`, wantModel: "gemini-4-neon", wantThinking: "medium"},
		{raw: `{"Model":"flash"}`, wantModel: "flash", wantThinking: ""},
	}
	for _, tc := range cases {
		gotModel, gotThinking := s.resolveChildModelAndThinking(tc.raw)
		if gotModel != tc.wantModel || gotThinking != tc.wantThinking {
			t.Errorf("resolveChildModelAndThinking(%q) = (%q, %q), want (%q, %q)",
				tc.raw, gotModel, gotThinking, tc.wantModel, tc.wantThinking)
		}
	}
}
