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
		_ = waitTurnStarted(t, sink.testSink, "t3")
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
		_, _ = collectTurnUntilTerminal(t, sink.testSink, "t4")
		if got := countCommands(readTrace(t, trace), "set_model"); got != 2 {
			t.Fatalf("set_model count after thinking-only t4 = %d, want 2", got)
		}
		if got := countCommands(readTrace(t, trace), "set_thinking_level"); got != 3 {
			t.Fatalf("set_thinking_level count after thinking-only t4 = %d, want 3", got)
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
}
