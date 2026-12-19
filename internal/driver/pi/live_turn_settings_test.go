package pi

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type streamRecordingSink struct {
	*testSink
	streams chan domain.Stream
}

func newStreamRecordingSink() *streamRecordingSink {
	return &streamRecordingSink{
		testSink: newTestSink(),
		streams:  make(chan domain.Stream, 16),
	}
}

func (s *streamRecordingSink) OnStreamUpsert(_ context.Context, st domain.Stream) error {
	s.streams <- st
	return nil
}

func TestLiveTurnSettingsSwitchAndFailure(t *testing.T) {
	t.Run("applies changed model and thinking level before prompt without redundant RPCs", func(t *testing.T) {
		cfg, trace := fakeConfig(t, "context-window")
		sink := newStreamRecordingSink()
		spec := launchSpec(t)
		spec.Harness = HarnessName
		spec.ModelID = "example/mapped"
		spec.ThinkingLevel = "low"
		ds := startSession(t, New(cfg), spec, sink)
		s := ds.(*Session)

		// Consume initial stream upsert from open().
		initialStream := receive(t, sink.streams)
		if initialStream.ModelID != "example/mapped" {
			t.Fatalf("initial stream model = %q, want example/mapped", initialStream.ModelID)
		}

		// Turn 1 with unchanged settings: zero extra set_model / set_thinking_level RPCs and Sent stays nil.
		if got := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "t1",
			Text:     "ordinary",
			Settings: &domain.TurnSettings{ModelID: "example/mapped", ThinkingLevel: "low"},
		}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("t1 send = %+v, want delivered", got)
		}
		t1Start := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON)
		if t1Start.RuntimeSettings == nil || t1Start.RuntimeSettings.Sent != nil {
			t.Fatalf("t1 start unexpectedly set Sent: %+v", t1Start.RuntimeSettings)
		}
		_, t1Term := collectTurnUntilTerminal(t, sink.testSink, "t1")
		if t1Term.RuntimeSettings == nil || t1Term.RuntimeSettings.Sent != nil {
			t.Fatalf("t1 terminal unexpectedly set Sent: %+v", t1Term.RuntimeSettings)
		}
		if got := countCommands(readTrace(t, trace), "set_model"); got != 1 {
			t.Fatalf("set_model count after t1 = %d, want 1 (startup only)", got)
		}
		if got := countCommands(readTrace(t, trace), "set_thinking_level"); got != 1 {
			t.Fatalf("set_thinking_level count after t1 = %d, want 1 (startup only)", got)
		}

		// Turn 2 switches model and thinking level live on the running process.
		if got := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "t2",
			Text:     "observed",
			Settings: &domain.TurnSettings{ModelID: "other/base", ThinkingLevel: "high"},
		}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("t2 send = %+v, want delivered", got)
		}
		updatedStream := receive(t, sink.streams)
		if updatedStream.ModelID != "other/base" {
			t.Fatalf("updated stream model = %q, want other/base", updatedStream.ModelID)
		}
		wantSent2 := &domain.ExecutionSettings{
			Harness:       HarnessName,
			ModelID:       "other/base",
			ThinkingLevel: "high",
		}
		t2Start := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON)
		if t2Start.RuntimeSettings == nil || !reflect.DeepEqual(t2Start.RuntimeSettings.Sent, wantSent2) {
			t.Fatalf("t2 start Sent = %+v, want %+v", t2Start.RuntimeSettings, wantSent2)
		}
		_, t2Term := collectTurnUntilTerminal(t, sink.testSink, "t2")
		if t2Term.RuntimeSettings == nil || !reflect.DeepEqual(t2Term.RuntimeSettings.Sent, wantSent2) {
			t.Fatalf("t2 terminal Sent = %+v, want %+v", t2Term.RuntimeSettings, wantSent2)
		}
		if t2Term.RuntimeSettings.Observed == nil || t2Term.RuntimeSettings.Observed.Provider != "actual" {
			t.Fatalf("t2 terminal lost response-proven observed settings: %+v", t2Term.RuntimeSettings)
		}

		rows := readTrace(t, trace)
		var setModels, setThinkings []fakeRequest
		for _, row := range rows {
			switch row.Request.Type {
			case "set_model":
				setModels = append(setModels, row.Request)
			case "set_thinking_level":
				setThinkings = append(setThinkings, row.Request)
			}
		}
		if len(setModels) != 2 || setModels[1].Provider != "other" || setModels[1].ModelID != "base" {
			t.Fatalf("set_model calls = %+v, want second call other/base", setModels)
		}
		if len(setThinkings) != 2 || setThinkings[1].Level != "high" {
			t.Fatalf("set_thinking_level calls = %+v, want second call high", setThinkings)
		}

		// Verify contextLimit updated from live set_model response (128000 for model "base").
		s.mu.Lock()
		gotLimit := s.contextLimit
		s.mu.Unlock()
		if gotLimit != 128000 {
			t.Fatalf("contextLimit after live set_model = %d, want 128000", gotLimit)
		}

		// Turn 3 with same settings sends zero additional setter RPCs.
		if got := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "t3",
			Text:     "ordinary",
			Settings: &domain.TurnSettings{ModelID: "other/base", ThinkingLevel: "high"},
		}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("t3 send = %+v, want delivered", got)
		}
		t3Start := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON)
		wantSession3 := &domain.ExecutionSettings{
			Harness:       HarnessName,
			Provider:      "other",
			ModelID:       "base",
			ThinkingLevel: "high",
		}
		if t3Start.RuntimeSettings == nil ||
			t3Start.RuntimeSettings.Scope != domain.RuntimeSettingsScopeSession ||
			!reflect.DeepEqual(t3Start.RuntimeSettings.Observed, wantSession3) {
			t.Fatalf("t3 start Observed/Scope = (%+v, %q), want (%+v, session)",
				t3Start.RuntimeSettings.Observed, t3Start.RuntimeSettings.Scope, wantSession3)
		}
		_, _ = collectTurnUntilTerminal(t, sink.testSink, "t3")
		if got := countCommands(readTrace(t, trace), "set_model"); got != 2 {
			t.Fatalf("set_model count after unchanged t3 = %d, want 2", got)
		}
		if got := countCommands(readTrace(t, trace), "set_thinking_level"); got != 2 {
			t.Fatalf("set_thinking_level count after unchanged t3 = %d, want 2", got)
		}

		// Turn 4 changes thinking level only -> sends set_thinking_level without set_model.
		if got := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "t4",
			Text:     "ordinary",
			Settings: &domain.TurnSettings{ModelID: "other/base", ThinkingLevel: "medium"},
		}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("t4 send = %+v, want delivered", got)
		}
		t4Start := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON)
		wantSent4 := &domain.ExecutionSettings{Harness: HarnessName, ThinkingLevel: "medium"}
		if t4Start.RuntimeSettings == nil || !reflect.DeepEqual(t4Start.RuntimeSettings.Sent, wantSent4) {
			t.Fatalf("t4 start Sent = %+v, want %+v", t4Start.RuntimeSettings, wantSent4)
		}
		wantSession4 := &domain.ExecutionSettings{
			Harness:       HarnessName,
			Provider:      "other",
			ModelID:       "base",
			ThinkingLevel: "medium",
		}
		if t4Start.RuntimeSettings.Scope != domain.RuntimeSettingsScopeSession ||
			!reflect.DeepEqual(t4Start.RuntimeSettings.Observed, wantSession4) {
			t.Fatalf("t4 start Observed/Scope = (%+v, %q), want (%+v, session)",
				t4Start.RuntimeSettings.Observed, t4Start.RuntimeSettings.Scope, wantSession4)
		}
		_, _ = collectTurnUntilTerminal(t, sink.testSink, "t4")
		if got := countCommands(readTrace(t, trace), "set_model"); got != 2 {
			t.Fatalf("set_model count after thinking-only t4 = %d, want 2", got)
		}
		if got := countCommands(readTrace(t, trace), "set_thinking_level"); got != 3 {
			t.Fatalf("set_thinking_level count after thinking-only t4 = %d, want 3", got)
		}

		// Turn 5 switches to a multi-slash provider/model ID -> splits on the first slash only.
		if got := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "t5",
			Text:     "ordinary",
			Settings: &domain.TurnSettings{ModelID: "openrouter/openai/gpt-6-astra", ThinkingLevel: "medium"},
		}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("t5 send = %+v, want delivered", got)
		}
		updatedStream5 := receive(t, sink.streams)
		if updatedStream5.ModelID != "openrouter/openai/gpt-6-astra" {
			t.Fatalf("updated stream model for t5 = %q, want openrouter/openai/gpt-6-astra", updatedStream5.ModelID)
		}
		t5Start := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON)
		wantSession5 := &domain.ExecutionSettings{
			Harness:       HarnessName,
			Provider:      "openrouter",
			ModelID:       "openai/gpt-6-astra",
			ThinkingLevel: "medium",
		}
		if t5Start.RuntimeSettings == nil ||
			t5Start.RuntimeSettings.Scope != domain.RuntimeSettingsScopeSession ||
			!reflect.DeepEqual(t5Start.RuntimeSettings.Observed, wantSession5) {
			t.Fatalf("t5 start Observed/Scope = (%+v, %q), want (%+v, session)",
				t5Start.RuntimeSettings.Observed, t5Start.RuntimeSettings.Scope, wantSession5)
		}
		_, _ = collectTurnUntilTerminal(t, sink.testSink, "t5")
		var multiSlashSetModels []fakeRequest
		for _, row := range readTrace(t, trace) {
			if row.Request.Type == "set_model" {
				multiSlashSetModels = append(multiSlashSetModels, row.Request)
			}
		}
		lastSetModel := multiSlashSetModels[len(multiSlashSetModels)-1]
		if lastSetModel.Provider != "openrouter" || lastSetModel.ModelID != "openai/gpt-6-astra" {
			t.Fatalf("multi-slash set_model = %+v, want provider=openrouter modelId=openai/gpt-6-astra", lastSetModel)
		}
	})

	t.Run("rejected live set_model returns not_sent before prompt and keeps session reusable", func(t *testing.T) {
		cfg, trace := fakeConfig(t, "reject-model")
		sink := newTestSink()
		spec := launchSpec(t)
		spec.Harness = HarnessName
		// Leave launch ModelID empty so startup skips set_model and opens cleanly.
		s := startSession(t, New(cfg), spec, sink)

		// Invalid model format is rejected before any RPC.
		bad := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "bad-format",
			Text:     "ordinary",
			Settings: &domain.TurnSettings{ModelID: "missing-provider"},
		}, domain.DeliveryGuard{})
		if bad.State != domain.DeliveryStateNotSent || bad.ErrorCode != "bad_request" {
			t.Fatalf("bad format outcome = %+v, want not_sent/bad_request", bad)
		}

		// Live set_model rejection aborts before prompt and detaches s.turn cleanly.
		rej := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "t-reject",
			Text:     "ordinary",
			Settings: &domain.TurnSettings{ModelID: "other/base", ThinkingLevel: "high"},
		}, domain.DeliveryGuard{})
		if rej.State != domain.DeliveryStateNotSent || rej.ErrorCode != "pi_command_rejected" {
			t.Fatalf("rejected set_model outcome = %+v, want not_sent/pi_command_rejected", rej)
		}
		if got := countCommands(readTrace(t, trace), "prompt"); got != 0 {
			t.Fatalf("prompt count after rejected set_model = %d, want 0", got)
		}

		// Session remains usable for a subsequent turn using the active default model.
		ok := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "t-ok",
			Text:     "ordinary",
			Settings: &domain.TurnSettings{ModelID: "example/mapped"},
		}, domain.DeliveryGuard{})
		if ok.State != domain.DeliveryStateDelivered {
			t.Fatalf("recovery send after rejected set_model = %+v, want delivered", ok)
		}
		_ = waitTurnStarted(t, sink, "t-ok")
		_, term := collectTurnUntilTerminal(t, sink, "t-ok")
		if term.Status != domain.TurnStatusCompleted {
			t.Fatalf("recovery turn status = %q, want completed", term.Status)
		}
		if raw, err := json.Marshal(term); err != nil || len(raw) == 0 {
			t.Fatalf("marshal terminal: %v", err)
		}
	})

	t.Run("resets activeThinkingLevel when set_model succeeds and set_thinking_level is rejected", func(t *testing.T) {
		cfg, trace := fakeConfig(t, "reject-thinking-high")
		sink := newTestSink()
		spec := launchSpec(t)
		spec.Harness = HarnessName
		spec.ModelID = "example/mapped"
		spec.ThinkingLevel = "low"
		s := startSession(t, New(cfg), spec, sink)

		// Turn 1: set_model succeeds to other/base, then set_thinking_level("high") is rejected.
		rej := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "t-reject-thinking",
			Text:     "ordinary",
			Settings: &domain.TurnSettings{ModelID: "other/base", ThinkingLevel: "high"},
		}, domain.DeliveryGuard{})
		if rej.State != domain.DeliveryStateNotSent || rej.ErrorCode != "pi_command_rejected" {
			t.Fatalf("rejected set_thinking_level outcome = %+v, want not_sent/pi_command_rejected", rej)
		}
		if got := countCommands(readTrace(t, trace), "prompt"); got != 0 {
			t.Fatalf("prompt count after rejected set_thinking_level = %d, want 0", got)
		}

		// Turn 2: return to previous thinking level ("low") on the already-switched model ("other/base").
		// set_model must NOT be re-sent, while set_thinking_level("low") MUST be re-sent because
		// activeThinkingLevel was cleared after the model switch.
		ok := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "t-restore-low",
			Text:     "ordinary",
			Settings: &domain.TurnSettings{ModelID: "other/base", ThinkingLevel: "low"},
		}, domain.DeliveryGuard{})
		if ok.State != domain.DeliveryStateDelivered {
			t.Fatalf("turn after rejected set_thinking_level = %+v, want delivered", ok)
		}
		_ = waitTurnStarted(t, sink, "t-restore-low")
		_, term := collectTurnUntilTerminal(t, sink, "t-restore-low")
		if term.Status != domain.TurnStatusCompleted {
			t.Fatalf("turn status = %q, want completed", term.Status)
		}
		if got := countCommands(readTrace(t, trace), "set_model"); got != 2 {
			t.Fatalf("set_model count = %d, want 2 (startup + turn 1)", got)
		}
		if got := countCommands(readTrace(t, trace), "set_thinking_level"); got != 3 {
			t.Fatalf("set_thinking_level count = %d, want 3 (startup low + rejected high + re-applied low)", got)
		}
	})

	t.Run("revoked delivery guard blocks live setter writes before stdin and keeps session reusable", func(t *testing.T) {
		cfg, trace := fakeConfig(t, "context-window")
		sink := newTestSink()
		spec := launchSpec(t)
		spec.Harness = HarnessName
		spec.ModelID = "example/mapped"
		spec.ThinkingLevel = "low"
		s := startSession(t, New(cfg), spec, sink)

		// BeforeWrite revocation prevents set_model from reaching stdin.
		out1 := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "t-before-write",
			Text:     "ordinary",
			Settings: &domain.TurnSettings{ModelID: "other/base", ThinkingLevel: "high"},
		}, domain.DeliveryGuard{
			BeforeWrite: func() error { return domain.ErrQueuePaused },
		})
		if out1.State != domain.DeliveryStateNotSent || out1.ErrorCode != "queue_paused" {
			t.Fatalf("BeforeWrite revoked outcome = %+v, want not_sent/queue_paused", out1)
		}

		// WithWriteAttempt revocation prevents set_model syscall from running.
		attemptCalled := false
		out2 := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "t-with-attempt",
			Text:     "ordinary",
			Settings: &domain.TurnSettings{ModelID: "other/base", ThinkingLevel: "high"},
		}, domain.DeliveryGuard{
			WithWriteAttempt: func(write func()) error {
				attemptCalled = true
				return domain.ErrLaunchSuperseded
			},
		})
		if !attemptCalled {
			t.Fatalf("expected setterGuard to invoke WithWriteAttempt")
		}
		if out2.State != domain.DeliveryStateNotSent || out2.ErrorCode != "launch_superseded" {
			t.Fatalf("WithWriteAttempt revoked outcome = %+v, want not_sent/launch_superseded", out2)
		}
		if got := countCommands(readTrace(t, trace), "set_model"); got != 1 {
			t.Fatalf("set_model count after revoked guards = %d, want 1 (startup only)", got)
		}
		if got := countCommands(readTrace(t, trace), "prompt"); got != 0 {
			t.Fatalf("prompt count after revoked guards = %d, want 0", got)
		}

		// Session remains usable for a subsequent authorized turn.
		ok := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "t-after-revoke",
			Text:     "ordinary",
			Settings: &domain.TurnSettings{ModelID: "other/base", ThinkingLevel: "high"},
		}, domain.DeliveryGuard{})
		if ok.State != domain.DeliveryStateDelivered {
			t.Fatalf("turn after revoked guards = %+v, want delivered", ok)
		}
		_ = waitTurnStarted(t, sink, "t-after-revoke")
		_, _ = collectTurnUntilTerminal(t, sink, "t-after-revoke")
	})

	t.Run("process exit immediately after live set_model response settles without data race", func(t *testing.T) {
		// Deterministic interleaving: hold applyTurnSettings in OnStreamUpsert until onExit
		// detaches and finishes the turn, verifying applyTurnSettings detects detachment and
		// aborts with not_sent without writing turn.sent or calling prompt.
		cfg, trace := fakeConfig(t, "exit-after-live-set-model")
		baseSink := newTestSink()
		exitObserved := make(chan struct{})
		detSink := &hookedStreamSink{
			testSink: baseSink,
			onStream: func(st domain.Stream) {
				if st.ModelID == "other/base" {
					<-exitObserved
				}
			},
			onExit: func() { close(exitObserved) },
		}
		spec := launchSpec(t)
		spec.Harness = HarnessName
		spec.ModelID = "example/mapped"
		spec.ThinkingLevel = "low"
		s := startSession(t, New(cfg), spec, detSink)

		out := s.SendInput(t.Context(), domain.TurnInput{
			TurnID:   "t-exit-det",
			Text:     "ordinary",
			Settings: &domain.TurnSettings{ModelID: "other/base"},
		}, domain.DeliveryGuard{})
		if out.State != domain.DeliveryStateNotSent {
			t.Fatalf("deterministic exit during applyTurnSettings outcome = %+v, want not_sent", out)
		}
		if got := countCommands(readTrace(t, trace), "prompt"); got != 0 {
			t.Fatalf("prompt count after exit during applyTurnSettings = %d, want 0", got)
		}

		// Unsynchronized interleavings under -race: outcome may be not_sent (exit won before
		// prompt write) or uncertain/transport_closed (prompt wrote before pipe closed), never delivered.
		for i := range 3 {
			cfg, _ := fakeConfig(t, "exit-after-live-set-model")
			sink := newTestSink()
			spec := launchSpec(t)
			spec.Harness = HarnessName
			spec.ModelID = "example/mapped"
			spec.ThinkingLevel = "low"
			s := startSession(t, New(cfg), spec, sink)

			out := s.SendInput(t.Context(), domain.TurnInput{
				TurnID:   "t-exit-race",
				Text:     "ordinary",
				Settings: &domain.TurnSettings{ModelID: "other/base"},
			}, domain.DeliveryGuard{})
			if out.State == domain.DeliveryStateDelivered {
				t.Fatalf("iter %d: exit during applyTurnSettings unexpectedly delivered: %+v", i, out)
			}
			_ = receive(t, sink.exits)
		}
	})
}

type hookedStreamSink struct {
	*testSink
	onStream func(domain.Stream)
	onExit   func()
}

func (s *hookedStreamSink) OnStreamUpsert(_ context.Context, st domain.Stream) error {
	if s.onStream != nil {
		s.onStream(st)
	}
	return nil
}

func (s *hookedStreamSink) OnProcessExit(ctx context.Context, launchAttemptID int64, err error) {
	if s.onExit != nil {
		s.onExit()
	}
	s.testSink.OnProcessExit(ctx, launchAttemptID, err)
}
