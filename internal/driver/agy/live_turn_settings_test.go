package agy

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestAgyLiveTurnSettingsAppliedBeforePrompt(t *testing.T) {
	cfg, log := fakeConfig(t, "confirmed-options")
	sink := recordingSink()
	spec := domain.LaunchSpec{
		SessionID:      "s-agy-live",
		Harness:        HarnessName,
		ModelID:        "pro",
		ThinkingLevel:  "medium",
		PermissionMode: "auto",
	}
	s := startSession(t, New(cfg), spec, sink)

	// Turn 1 with unchanged settings: no extra session/set_config_option RPCs.
	if got := s.SendInput(t.Context(), domain.TurnInput{
		TurnID:   "t1",
		Text:     "continue",
		Settings: &domain.TurnSettings{ModelID: "pro", ThinkingLevel: "medium"},
	}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("t1 send = %+v, want delivered", got)
	}
	completed1, _ := terminal(t, sink, "t1")
	if completed1.Status != domain.TurnStatusCompleted {
		t.Fatalf("t1 terminal = %+v", completed1)
	}
	wantMethods(t, log,
		"initialize",
		"session/new",
		"session/set_config_option", // startup model=pro
		"session/set_config_option", // startup thought_level=medium
		"session/set_mode",
		"session/prompt",
	)

	// Rejected guard (BeforeWrite and WithWriteAttempt) before live switch returns not_sent without mutating ACP config or leaking s.turn.
	guardErr := errors.New("not authorized")
	rejected := s.SendInput(t.Context(), domain.TurnInput{
		TurnID:   "t-guard-reject",
		Text:     "continue",
		Settings: &domain.TurnSettings{ModelID: "flash", ThinkingLevel: "high"},
	}, domain.DeliveryGuard{
		BeforeWrite: func() error { return guardErr },
	})
	if rejected.State != domain.DeliveryStateNotSent {
		t.Fatalf("guard-rejected live switch = %+v, want not_sent", rejected)
	}

	attemptCalled := false
	attemptRejected := s.SendInput(t.Context(), domain.TurnInput{
		TurnID:   "t-attempt-reject",
		Text:     "continue",
		Settings: &domain.TurnSettings{ModelID: "flash", ThinkingLevel: "high"},
	}, domain.DeliveryGuard{
		WithWriteAttempt: func(write func()) error {
			attemptCalled = true
			return domain.ErrLaunchSuperseded
		},
	})
	if !attemptCalled {
		t.Fatalf("expected live setConfigOption to invoke WithWriteAttempt")
	}
	if attemptRejected.State != domain.DeliveryStateNotSent || attemptRejected.ErrorCode != "launch_superseded" {
		t.Fatalf("WithWriteAttempt-rejected live switch = %+v, want not_sent/launch_superseded", attemptRejected)
	}

	// Turn 2 switches model and thinking level live before session/prompt.
	if got := s.SendInput(t.Context(), domain.TurnInput{
		TurnID:   "t2",
		Text:     "continue",
		Settings: &domain.TurnSettings{ModelID: "flash", ThinkingLevel: "high"},
	}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("t2 send = %+v, want delivered", got)
	}
	completed2, _ := terminal(t, sink, "t2")
	if completed2.Status != domain.TurnStatusCompleted {
		t.Fatalf("t2 terminal = %+v", completed2)
	}
	if completed2.RuntimeSettings == nil || completed2.RuntimeSettings.Observed == nil ||
		completed2.RuntimeSettings.Observed.ModelID != "flash" ||
		completed2.RuntimeSettings.Observed.ThinkingLevel != "high" {
		t.Fatalf("t2 observed runtimeSettings = %+v, want flash/high", completed2.RuntimeSettings)
	}

	// RPC rejection on live session/set_config_option aborts before session/prompt and leaves session reusable.
	rpcRejected := s.SendInput(t.Context(), domain.TurnInput{
		TurnID:   "t-rpc-reject",
		Text:     "continue",
		Settings: &domain.TurnSettings{ModelID: "rejected-model", ThinkingLevel: "high"},
	}, domain.DeliveryGuard{})
	if rpcRejected.State != domain.DeliveryStateNotSent {
		t.Fatalf("RPC-rejected live switch = %+v, want not_sent", rpcRejected)
	}

	// Turn 3 with unchanged active settings (flash/high) sends zero extra set_config_option RPCs.
	if got := s.SendInput(t.Context(), domain.TurnInput{
		TurnID:   "t3",
		Text:     "continue",
		Settings: &domain.TurnSettings{ModelID: "flash", ThinkingLevel: "high"},
	}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("t3 send = %+v, want delivered", got)
	}
	completed3, _ := terminal(t, sink, "t3")
	if completed3.Status != domain.TurnStatusCompleted {
		t.Fatalf("t3 terminal = %+v", completed3)
	}

	frames := wantMethods(t, log,
		"initialize",
		"session/new",
		"session/set_config_option", // startup model=pro
		"session/set_config_option", // startup thought_level=medium
		"session/set_mode",
		"session/prompt",            // t1
		"session/set_config_option", // t2 model=flash
		"session/set_config_option", // t2 thought_level=high
		"session/prompt",            // t2
		"session/set_config_option", // t-rpc-reject model=rejected-model (rejected by RPC)
		"session/prompt",            // t3 (flash/high unchanged)
	)
	for idx, want := range map[int]map[string]string{
		6: {"sessionId": "native-1", "configId": "model", "value": "flash"},
		7: {"sessionId": "native-1", "configId": "thought_level", "value": "high"},
	} {
		var got map[string]string
		if err := json.Unmarshal(frames[idx].Params, &got); err != nil {
			t.Fatalf("decode frame %d: %v", idx, err)
		}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("frame %d %s = %q, want %q (%v)", idx, k, got[k], v, got)
			}
		}
	}
}
