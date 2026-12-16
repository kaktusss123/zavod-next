package agy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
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
