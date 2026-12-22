package agy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func TestZavodAutoApproveNativeModeAndRevocation(t *testing.T) {
	for _, tc := range []struct {
		name, fixture, nativeID, method, param string
	}{
		{"resume", "normal", "native-1", "session/set_mode", `"modeId":"auto"`},
		{"fallback", "default-only", "", "session/set_mode", `"modeId":"default"`},
		{"config", "config-only", "", "session/set_config_option", `"value":"auto"`},
		{"rejected change", "reject-plan", "", "session/set_mode", `"modeId":"auto"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, log := fakeConfig(t, tc.fixture)
			sink := recordingSink()
			s := startSession(t, New(cfg), domain.LaunchSpec{
				PermissionMode: domain.PermissionModeZavodAutoApprove, NativeSessionID: tc.nativeID,
			}, sink).(*Session)
			open := "session/new"
			if tc.nativeID != "" {
				open = "session/load"
			}
			frames := wantMethods(t, log, "initialize", open, tc.method)
			if !strings.Contains(string(frames[2].Params), tc.param) {
				t.Fatalf("%s params = %s", tc.method, frames[2].Params)
			}
			check := func(turn, prompt string, wantAuto bool) {
				t.Helper()
				send(t, s, t.Context(), turn, prompt)
				d := receive(t, sink.dialogs)
				if d.AutoApproveOnce != wantAuto {
					t.Fatalf("%s: auto approval = %v, want %v", turn, d.AutoApproveOnce, wantAuto)
				}
				answer := `{"decision":"cancel"}`
				if prompt == "elicitation" {
					answer = `{"action":"cancel"}`
				}
				if result := s.RespondDialog(t.Context(), d.RequestID, []byte(answer), domain.DeliveryGuard{}); result.Err != nil {
					t.Fatal(result.Err)
				}
				terminal(t, sink, turn)
			}
			s.handleNotification("session/update", modeUpdateRaw("foreign", "plan"))
			check("initial", "permission", true)
			if tc.fixture == "reject-plan" {
				if err := s.SetPermissionMode(t.Context(), "plan"); err == nil {
					t.Fatal("expected plan switch to fail")
				}
			} else {
				check("form", "elicitation", false)
				check("permanent", "permission-persistent-only", false)
				s.handleNotification("session/update", modeUpdateRaw("native-1", "plan"))
				s.handleNotification("session/update", modeUpdateRaw("native-1", "auto"))
			}
			check("revoked", "permission", false)
		})
	}
}

func TestConfigOptionUpdateRefreshesAutoApproveBase(t *testing.T) {
	s := newSession(Config{}, domain.LaunchSpec{}, nil, "")
	s.mu.Lock()
	s.nativeID = "native-1"
	s.autoApproveBase = "default"
	s.autoApprove = true
	s.observed = &domain.ExecutionSettings{PermissionMode: "default"}
	s.mu.Unlock()

	// config_option_update announces "auto" in mode options while current mode remains "default".
	s.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-1",
		"update": {
			"sessionUpdate": "config_option_update",
			"configOptions": [{
				"id": "mode",
				"category": "mode",
				"currentValue": "default",
				"options": [{"value": "default"}, {"value": "auto"}, {"value": "plan"}]
			}]
		}
	}`))

	s.mu.Lock()
	gotBase := s.autoApproveBase
	gotAutoApprove := s.autoApprove
	s.mu.Unlock()
	if gotBase != "auto" {
		t.Fatalf("autoApproveBase = %q, want %q", gotBase, "auto")
	}
	if !gotAutoApprove {
		t.Fatal("active autoApprove must not be revoked when native mode stayed on previous base")
	}

	// A subsequent config_option_update repeating currentValue "default" must keep autoApprove active.
	s.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-1",
		"update": {
			"sessionUpdate": "config_option_update",
			"configOptions": [{
				"id": "mode",
				"category": "mode",
				"currentValue": "default",
				"options": [{"value": "default"}, {"value": "auto"}, {"value": "plan"}]
			}]
		}
	}`))

	s.mu.Lock()
	gotAutoApproveSecond := s.autoApprove
	s.mu.Unlock()
	if !gotAutoApproveSecond {
		t.Fatal("active autoApprove must not be revoked on repeated config_option_update with unchanged default mode")
	}

	// Switching currentValue to "plan" revokes active autoApprove.
	s.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "native-1",
		"update": {
			"sessionUpdate": "config_option_update",
			"configOptions": [{
				"id": "mode",
				"category": "mode",
				"currentValue": "plan",
				"options": [{"value": "default"}, {"value": "auto"}, {"value": "plan"}]
			}]
		}
	}`))

	s.mu.Lock()
	gotAutoApproveAfter := s.autoApprove
	s.mu.Unlock()
	if gotAutoApproveAfter {
		t.Fatal("autoApprove must be revoked when currentValue drifts to plan")
	}

	// Dropping "auto" from options while reporting "default" must invalidate
	// a pending activation bound to the prior "auto" base.
	s.mu.Lock()
	s.autoApproveBase = "auto"
	s.autoApproveMode = ""
	s.autoApprove = false
	s.modeRevision = 1
	s.observed = &domain.ExecutionSettings{PermissionMode: "default"}
	s.mu.Unlock()
	s.handleNotification("session/update", configUpdateRaw("native-1",
		`[{"id":"mode","category":"mode","currentValue":"default","options":[{"value":"default"},{"value":"plan"}]}]`))
	s.mu.Lock()
	gotBaseAfterShift := s.autoApproveBase
	gotRevAfterShift := s.modeRevision
	s.mu.Unlock()
	if gotBaseAfterShift != "default" || gotRevAfterShift != 2 {
		t.Fatalf("pending base shift: base=%q rev=%d, want default / 2", gotBaseAfterShift, gotRevAfterShift)
	}

	// Dropping "auto" while reporting "default" must also revoke active
	// autoApprove pinned to "auto".
	s.mu.Lock()
	s.autoApproveBase = "auto"
	s.autoApproveMode = "auto"
	s.autoApprove = true
	s.observed = &domain.ExecutionSettings{PermissionMode: "auto"}
	s.mu.Unlock()
	s.handleNotification("session/update", configUpdateRaw("native-1",
		`[{"id":"mode","category":"mode","currentValue":"default","options":[{"value":"default"},{"value":"plan"}]}]`))
	s.mu.Lock()
	gotAutoAfterShift := s.autoApprove
	gotModeAfterShift := s.autoApproveMode
	s.mu.Unlock()
	if gotAutoAfterShift || gotModeAfterShift != "" {
		t.Fatalf("active autoApprove must be revoked when mode drops from auto to default (auto=%v, mode=%q)", gotAutoAfterShift, gotModeAfterShift)
	}
}

func TestZavodAutoApproveRequiresCompatibleNativeReply(t *testing.T) {
	for _, fixture := range []string{"config-conflict", "mode-conflict"} {
		t.Run(fixture, func(t *testing.T) {
			cfg, _ := fakeConfig(t, fixture)
			sink := recordingSink()
			s := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)
			if err := s.SetPermissionMode(t.Context(), domain.PermissionModeZavodAutoApprove); err == nil {
				t.Fatal("ACP returned plan instead of auto")
			}
			send(t, s, t.Context(), "manual", "permission")
			if d := receive(t, sink.dialogs); d.AutoApproveOnce {
				t.Fatal("rejected activation must keep approvals manual")
			}
		})
	}
}

func TestZavodAutoApproveLive(t *testing.T) {
	ctx := t.Context()
	cfg, log := fakeConfig(t, "normal")
	st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	eng, err := engine.New(engine.Config{
		NodeName: "test", NodeRole: domain.NodeRoleLocal, Store: st,
		Drivers: map[string]domain.HarnessDriver{HarnessName: New(cfg)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title: "Approvals", Harness: HarnessName, PermissionMode: domain.PermissionModeZavodAutoApprove,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	submit := func(commandID, prompt string) {
		t.Helper()
		out, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			SessionID: id, CommandID: commandID, Text: prompt, Mode: domain.InputModeSend,
		})
		if err != nil || out.DeliveryState != domain.DeliveryStateDelivered {
			t.Fatalf("submit %s: %+v, %v", commandID, out, err)
		}
	}
	waitFor := func(count int, state domain.DialogState, status domain.SessionStatus) domain.Dialog {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for {
			snap, err := st.ReadSessionSnapshot(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if len(snap.Dialogs) == count && snap.Dialogs[count-1].State == state && snap.Session.Status == status {
				return snap.Dialogs[count-1]
			}
			if time.Now().After(deadline) {
				t.Fatalf("wanted dialog %d %s, status %s, got %+v / %s", count, state, status, snap.Dialogs, snap.Session.Status)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	selectMode := func(mode string) {
		t.Helper()
		if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, PermissionMode: &mode}); err != nil {
			t.Fatal(err)
		}
	}

	submit("first", "permission")
	waitFor(1, domain.DialogStateAnswered, domain.SessionStatusIdle)
	args, err := os.ReadFile(log + ".args")
	if err != nil || strings.Contains(string(args), "skip-permissions") || strings.Contains(string(args), domain.PermissionModeZavodAutoApprove) {
		t.Fatalf("unexpected launch args: %s (%v)", args, err)
	}
	frames := wantMethods(t, log, "initialize", "session/new", "session/set_mode", "session/prompt", "")
	if !strings.Contains(string(frames[2].Params), `"modeId":"auto"`) ||
		string(frames[4].Result) != `{"outcome":{"outcome":"selected","optionId":"option-A"}}` {
		t.Fatalf("expected native auto and allow_once, got %s / %s", frames[2].Params, frames[4].Result)
	}

	legacy := domain.HarnessPermissionRules{Allow: []string{"*"}, Deny: []string{"git status*"}}
	settings := domain.NodeSettings{PermissionRules: map[string]domain.HarnessPermissionRules{HarnessName: legacy}}
	if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{Settings: settings}); err != nil {
		t.Fatal(err)
	}
	submit("denied", "permission")
	denied := waitFor(2, domain.DialogStateAnswered, domain.SessionStatusIdle)
	if string(denied.AnswerJSON) != `{"decision":"denied"}` {
		t.Fatalf("legacy deny must still win: %s", denied.AnswerJSON)
	}

	settings.PermissionRules[HarnessName] = domain.HarnessPermissionRules{Allow: []string{"*"}}
	if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{ExpectedVersion: 1, Settings: settings}); err != nil {
		t.Fatal(err)
	}
	selectMode("auto")
	submit("manual", "permission")
	pending := waitFor(3, domain.DialogStatePending, domain.SessionStatusWaitingInput)
	selectMode(domain.PermissionModeZavodAutoApprove)
	if _, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		SessionID: id, RequestID: pending.RequestID, CommandID: "manual-reply", AnswerJSON: json.RawMessage(`{"decision":"denied"}`),
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(3, domain.DialogStateAnswered, domain.SessionStatusIdle)
	submit("automated", "permission")
	last := waitFor(4, domain.DialogStateAnswered, domain.SessionStatusIdle)
	if string(last.AnswerJSON) != `{"decision":"approved"}` || countMethod(readFrames(t, log), "initialize") != 1 {
		t.Fatalf("expected live approval without restart, got %s", last.AnswerJSON)
	}
	submit("secret", "permission-secret")
	waitFor(4, domain.DialogStateAnswered, domain.SessionStatusIdle)
	frames = readFrames(t, log)
	if got := string(frames[len(frames)-1].Result); got != `{"outcome":{"outcome":"cancelled"}}` {
		t.Fatalf("secret request must be refused despite wildcard and auto-approval, got %s", got)
	}
}

func TestZavodAutoApproveStartupOrderAndConflicts(t *testing.T) {
	t.Run("belated thought_level config update avoided, nil turn refused, and active consent revokes on default", func(t *testing.T) {
		cfg, log := fakeConfig(t, "belated-thought-config")
		sink := recordingSink()
		s := startSession(t, New(cfg), domain.LaunchSpec{
			ModelID:        "pro",
			ThinkingLevel:  "off",
			PermissionMode: domain.PermissionModeZavodAutoApprove,
		}, sink).(*Session)

		frames := wantMethods(t, log,
			"initialize",
			"session/new",
			"session/set_mode",
			"session/set_config_option",
			"session/set_config_option",
		)
		if !strings.Contains(string(frames[2].Params), `"modeId":"auto"`) {
			t.Fatalf("session/set_mode params = %s, want auto", frames[2].Params)
		}

		// With s.turn == nil, a stray permission request must be refused even when autoApprove is armed.
		s.handleServerRequest(transport.IncomingRequest{
			RawID:  json.RawMessage(`"nil-turn-perm"`),
			IDKey:  "string:nil-turn-perm",
			Method: permissionMethod,
			Params: json.RawMessage(`{"sessionId":"native-1","toolCall":{"toolCallId":"tc-nil","kind":"execute","title":"Run git status","rawInput":{"CommandLine":"git status"}},"options":[{"optionId":"option-A","name":"Allow once","kind":"allow_once"}]}`),
		})
		select {
		case dlg := <-sink.dialogs:
			t.Fatalf("unexpected dialog opened with nil turn: %+v", dlg)
		default:
		}

		check := func(turn string, wantAuto bool) {
			t.Helper()
			send(t, s, t.Context(), turn, "permission")
			d := receive(t, sink.dialogs)
			if d.AutoApproveOnce != wantAuto {
				t.Fatalf("%s: AutoApproveOnce = %v, want %v", turn, d.AutoApproveOnce, wantAuto)
			}
			if res := s.RespondDialog(t.Context(), d.RequestID, []byte(`{"decision":"cancel"}`), domain.DeliveryGuard{}); res.Err != nil {
				t.Fatal(res.Err)
			}
			terminal(t, sink, turn)
		}

		check("initial", true)
		var sawRefusal bool
		for _, frame := range readFrames(t, log) {
			if string(frame.ID) == `"nil-turn-perm"` && string(frame.Result) == `{"outcome":{"outcome":"cancelled"}}` {
				sawRefusal = true
			}
		}
		if !sawRefusal {
			t.Fatal("expected cancelled refusal for nil-turn permission request")
		}
		// Negative control: real mode change on already-active consent revokes auto-approval.
		s.handleNotification("session/update", configUpdateRaw("native-1",
			`[{"id":"mode","currentValue":"default","options":[{"value":"default"},{"value":"auto"},{"value":"plan"}]}]`))
		check("after-downgrade", false)
	})

	t.Run("contradictory synchronous setter reply during startup fails closed", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "confirmed-options")
		sink := recordingSink()
		_, err := New(cfg).Start(t.Context(), domain.LaunchSpec{
			ThinkingLevel:  "off",
			PermissionMode: domain.PermissionModeZavodAutoApprove,
		}, nil, sink)
		if !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("Start(confirmed-options) error = %v, want ErrConflict", err)
		}
	})

	t.Run("reconcileObservedSetter revokes active autoApprove on incompatible reply", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			base      string
			active    string
			replyMode string
			wantAuto  bool
		}{
			{"plan revokes auto", "auto", "auto", "plan", false},
			{"default revokes auto", "auto", "auto", "default", false},
			{"base shifted to default revokes auto", "default", "auto", "default", false},
			{"preferred auto differs from pinned default", "auto", "default", "auto", false},
			{"fallback default stays active", "auto", "default", "default", true},
			{"omitted mode stays active", "auto", "auto", "", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := newSession(Config{}, domain.LaunchSpec{}, nil, "")
				s.mu.Lock()
				s.nativeID = "native-1"
				s.autoApproveBase = tc.base
				s.autoApproveMode = tc.active
				s.autoApprove = true
				s.observed = &domain.ExecutionSettings{ModelID: "pro", PermissionMode: tc.active}
				s.mu.Unlock()

				before := s.observedVersion()
				s.handleNotification("session/update", modeUpdateRaw("native-1", tc.active))
				s.reconcileObservedSetter(before, &domain.ExecutionSettings{ModelID: "pro", PermissionMode: tc.replyMode}, true, setterTargetModel, "pro")

				s.mu.Lock()
				gotAuto := s.autoApprove
				s.mu.Unlock()
				if gotAuto != tc.wantAuto {
					t.Fatalf("autoApprove = %v, want %v", gotAuto, tc.wantAuto)
				}
			})
		}
	})
}
