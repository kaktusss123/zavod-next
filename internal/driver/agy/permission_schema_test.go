package agy

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

func decodePermissionSchema(t *testing.T, raw json.RawMessage) (domain.PermissionMetadata, []domain.PermissionDecisionOption) {
	t.Helper()
	var env struct {
		Type       string   `json:"type"`
		Required   []string `json:"required"`
		Properties struct {
			Decision struct {
				AnyOf []domain.PermissionDecisionOption `json:"anyOf"`
			} `json:"decision"`
		} `json:"properties"`
		Permission domain.PermissionMetadata `json:"x-zavod-permission"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal permission schema: %v (raw=%s)", err, raw)
	}
	if env.Type != "object" || !reflect.DeepEqual(env.Required, []string{"decision"}) {
		t.Fatalf("unexpected schema envelope: type=%q required=%v", env.Type, env.Required)
	}
	return env.Permission, env.Properties.Decision.AnyOf
}

func TestAgyPermissionSchemaAndMetadata(t *testing.T) {
	reqParams := json.RawMessage(`{
		"sessionId": "native-1",
		"toolCall": {
			"toolCallId": "tc-sleep",
			"title": "Run command: sleep 1",
			"rawInput": {"CommandLine": "sleep 1", "toolSummary": "Sleep for 1 second"},
			"args": {"CommandLine": "sleep 1"}
		},
		"options": [
			{"optionId": "opt-allow", "name": "Allow once", "kind": "allow_once"},
			{"optionId": "opt-deny", "name": "Deny once", "kind": "reject_once"},
			{"optionId": "opt-always", "name": "Always allow", "kind": "allow_always"},
			{"optionId": "opt-never", "name": "Always deny", "kind": "reject_always"}
		]
	}`)

	pending := &pendingDialog{request: transport.IncomingRequest{Method: permissionMethod, Params: reqParams}}
	dlg, nativeID, ok := buildPermissionDialog(pending, "local-turn-42")
	if !ok || nativeID != "native-1" || dlg.Kind != "confirm" {
		t.Fatalf("buildPermissionDialog failed: ok=%v nativeID=%q kind=%q", ok, nativeID, dlg.Kind)
	}

	meta, opts := decodePermissionSchema(t, dlg.SchemaJSON)
	wantMeta := domain.PermissionMetadata{
		Command:    "sleep 1",
		Summary:    "Sleep for 1 second",
		TurnID:     "local-turn-42",
		ToolCallID: "tc-sleep",
		AnswerMode: domain.DialogAckModeWrittenToStdin,
	}
	if meta != wantMeta {
		t.Fatalf("permission metadata mismatch:\ngot:  %+v\nwant: %+v", meta, wantMeta)
	}

	wantOpts := []domain.PermissionDecisionOption{
		{Const: "approved", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce, OptionID: "opt-allow", Name: "Allow once", NativeKind: "allow_once"}},
		{Const: "denied", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindDenyOnce, OptionID: "opt-deny", Name: "Deny once", NativeKind: "reject_once"}},
		{Const: "Always allow", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindUnknown, OptionID: "opt-always", Name: "Always allow", NativeKind: "allow_always"}},
		{Const: "Always deny", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindUnknown, OptionID: "opt-never", Name: "Always deny", NativeKind: "reject_always"}},
		{Const: "cancel", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel}},
	}
	if !reflect.DeepEqual(opts, wantOpts) {
		t.Fatalf("anyOf options mismatch:\ngot:  %+v\nwant: %+v", opts, wantOpts)
	}

	var payload map[string]any
	if err := json.Unmarshal(dlg.PayloadJSON, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	wantAvail := []any{"approved", "denied", "Always allow", "Always deny", "cancel"}
	if payload["toolCall"] == nil || !reflect.DeepEqual(payload["availableDecisions"], wantAvail) {
		t.Fatalf("unexpected payload: %s", dlg.PayloadJSON)
	}

	for name, tc := range map[string]struct {
		toolCall map[string]any
		want     domain.PermissionMetadata
	}{
		"title never guessed as command": {
			map[string]any{"title": "Run command: echo hi"},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
		"conflicting rawInput and args cleared": {
			map[string]any{
				"rawInput": map[string]any{"CommandLine": "echo a", "Cwd": "/a"},
				"args":     map[string]any{"CommandLine": "echo b", "Cwd": "/b"},
			},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
		"non-string CommandLine ignored": {
			map[string]any{"rawInput": map[string]any{"CommandLine": []any{"echo"}, "toolSummary": "Print"}},
			domain.PermissionMetadata{Summary: "Print", AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
		"non-object rawInput ignored": {
			map[string]any{"rawInput": "echo hi"},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
	} {
		if got := extractAgyPermissionMeta(tc.toolCall, "", ""); got != tc.want {
			t.Fatalf("%s: got %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestAgyPermissionOptionsCollisionsAndLiveValidation(t *testing.T) {
	// Two allow_once options with the same name but distinct optionIds and decisions
	// both keep allow_once because each option is uniquely addressable.
	reqParams := json.RawMessage(`{
		"sessionId": "native-1",
		"toolCall": {"title": "Run tool"},
		"options": [
			{"optionId": "id-first", "name": "Allow", "kind": "allow_once"},
			{"optionId": "id-second", "name": "Allow", "kind": "allow_once"},
			{"optionId": "id-deny", "name": "Deny", "kind": "reject_once"}
		]
	}`)
	pending := &pendingDialog{request: transport.IncomingRequest{Method: permissionMethod, Params: reqParams}}
	dlg, _, ok := buildPermissionDialog(pending, "turn-c")
	if !ok {
		t.Fatal("buildPermissionDialog failed")
	}
	_, opts := decodePermissionSchema(t, dlg.SchemaJSON)
	if len(opts) != 4 ||
		opts[0].Const != "approved" || opts[0].Option.Kind != domain.PermissionOptionKindAllowOnce || opts[0].Option.OptionID != "id-first" ||
		opts[1].Const != "id-second" || opts[1].Option.Kind != domain.PermissionOptionKindAllowOnce || opts[1].Option.OptionID != "id-second" ||
		opts[2].Const != "denied" || opts[2].Option.Kind != domain.PermissionOptionKindDenyOnce || opts[2].Option.OptionID != "id-deny" {
		t.Fatalf("unexpected collision options: %+v", opts)
	}
	if pending.decisions["approved"] != "id-first" || pending.decisions["id-second"] != "id-second" || pending.decisions["denied"] != "id-deny" {
		t.Fatalf("unexpected reverse decision map: %+v", pending.decisions)
	}

	for name, badReq := range map[string]string{
		"duplicate optionId": `{"sessionId":"s","options":[{"optionId":"dup","name":"A","kind":"allow_once"},{"optionId":"dup","name":"B","kind":"reject_once"}]}`,
		"reserved collision": `{"sessionId":"s","options":[{"optionId":"a","name":"A","kind":"allow_once"},{"optionId":"cancel","name":"B","kind":"allow_once"}]}`,
		"missing sessionId":  `{"options":[{"optionId":"a","name":"A","kind":"allow_once"}]}`,
	} {
		p := &pendingDialog{request: transport.IncomingRequest{Method: permissionMethod, Params: json.RawMessage(badReq)}}
		if _, _, ok := buildPermissionDialog(p, "turn-c"); ok {
			t.Fatalf("%s must be rejected", name)
		}
	}

	cfg, _ := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{WorkspaceDir: t.TempDir()}, sink)
	send(t, session, t.Context(), "perm-turn", "permission")
	opened := receive(t, sink.dialogs)

	openedMeta, _ := decodePermissionSchema(t, opened.SchemaJSON)
	if openedMeta.Cwd != "" || openedMeta.TurnID != "perm-turn" || openedMeta.AnswerMode != domain.DialogAckModeWrittenToStdin {
		t.Fatalf("unexpected live permission metadata: %+v", openedMeta)
	}
	for _, bad := range []string{
		`{"decision":{"denied":{"rejection":"no"}}}`,
		`{"decision":"approved","extra":true}`,
		`{"decision":"option-A"}`,
	} {
		out := session.RespondDialog(t.Context(), opened.RequestID, []byte(bad), domain.DeliveryGuard{})
		if out.State != domain.DeliveryStateNotSent || !errors.Is(out.Err, domain.ErrBadRequest) {
			t.Fatalf("expected NotSent+ErrBadRequest for %s, got %+v", bad, out)
		}
	}
	if out := session.RespondDialog(t.Context(), opened.RequestID, []byte(`{"decision":"cancel"}`), domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("cancel failed: %+v", out)
	}
	terminal(t, sink, "perm-turn")
}
