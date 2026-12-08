package convert_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

func assertWireJSON(t *testing.T, got any, wantJSON string) {
	t.Helper()
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal got: %v", err)
	}
	var gotVal, wantVal any
	if err := json.Unmarshal(raw, &gotVal); err != nil {
		t.Fatalf("unmarshal got (%s): %v", raw, err)
	}
	if err := json.Unmarshal([]byte(wantJSON), &wantVal); err != nil {
		t.Fatalf("unmarshal want: %v", err)
	}
	if !reflect.DeepEqual(gotVal, wantVal) {
		t.Fatalf("wire JSON mismatch:\n got: %s\nwant: %s", raw, wantJSON)
	}
}

func TestContractExtensionsWireOutput(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	assertWireJSON(t, convert.CapabilitiesToAPI(domain.Capabilities{
		Harness: "codex", DialogAnswerMode: domain.DialogAckModeProtocolAcked, PermissionModes: []string{"workspace"},
	}), `{"harness":"codex","supportsSteer":false,"supportsThinking":false,"supportsNativeResume":false,"supportsSubagents":false,"dialogAnswerMode":"protocol_acked","models":[],"permissionModes":["workspace"]}`)

	assertWireJSON(t, convert.CapabilitiesToAPI(domain.Capabilities{
		Harness: "codex", DialogAnswerMode: domain.DialogAckModeProtocolAcked, PermissionModes: []string{"default", "custom"},
		PermissionModeKinds: map[string]domain.PermissionModeKind{
			"default": domain.PermissionModeKindWorkspaceOnRequest,
			"custom":  "unknown_kind",
			"":        domain.PermissionModeKindPlan,
		},
	}), `{"harness":"codex","supportsSteer":false,"supportsThinking":false,"supportsNativeResume":false,"supportsSubagents":false,"dialogAnswerMode":"protocol_acked","models":[],"permissionModes":["default","custom"],"permissionModeKinds":{"default":"workspace_on_request"}}`)

	eventCases := []struct {
		name     string
		kind     domain.StreamEventKind
		raw      string
		wantJSON string
	}{
		{"legacy_message", domain.StreamEventKindMessage, `{"kind":"message","role":"user","text":"hi"}`, `{"kind":"message","role":"user","text":"hi"}`},
		{"message_saved_settings", domain.StreamEventKindMessage, `{"kind":"message","role":"user","text":"hi","savedSettings":{"harness":"codex","modelId":"gpt-5"}}`, `{"kind":"message","role":"user","text":"hi","savedSettings":{"harness":"codex","modelId":"gpt-5"}}`},
		{"legacy_turn", domain.StreamEventKindTurn, `{"kind":"turn","status":"completed"}`, `{"kind":"turn","status":"completed"}`},
		{"turn_observed_with_scope", domain.StreamEventKindTurn, `{"kind":"turn","status":"completed","runtimeSettings":{"launch":{"harness":"codex"},"sent":{"modelId":"gpt-5"},"observed":{"provider":"openai"},"scope":"response"}}`, `{"kind":"turn","status":"completed","runtimeSettings":{"launch":{"harness":"codex"},"sent":{"modelId":"gpt-5"},"observed":{"provider":"openai"},"scope":"response"}}`},
		{"turn_unknown_scope", domain.StreamEventKindTurn, `{"kind":"turn","status":"completed","runtimeSettings":{"launch":{"harness":"codex"},"sent":{"modelId":"gpt-5"},"observed":{"provider":"openai"},"scope":"unknown"}}`, `{"kind":"turn","status":"completed","runtimeSettings":{"launch":{"harness":"codex"},"sent":{"modelId":"gpt-5"}}}`},
		{"turn_scope_without_observed", domain.StreamEventKindTurn, `{"kind":"turn","status":"completed","runtimeSettings":{"observed":{},"scope":"session"}}`, `{"kind":"turn","status":"completed"}`},
	}
	for _, tc := range eventCases {
		ev, err := convert.StreamEventToAPI(domain.StreamEvent{
			Seq: 1, SessionID: "s-1", StreamID: "s-1:root", Kind: tc.kind, CreatedAt: now, PayloadJSON: json.RawMessage(tc.raw),
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		assertWireJSON(t, ev.Payload, tc.wantJSON)
	}

	schema := `{"type":"object","required":["decision"],"properties":{"decision":{"anyOf":[{"const":"accept","x-zavod-option":{"kind":"allow_once"}},{"const":{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["git","commit","-m","hi"]}},"x-zavod-option":{"kind":"allow_rule","prefix":["git","commit","-m","hi"]}}]}},"x-zavod-permission":{"command":"git commit -m hi","answerMode":"protocol_acked"}}`
	dlg := domain.Dialog{
		RequestID: "d-1", SessionID: "s-1", StreamID: "s-1:root", Kind: "confirm",
		SchemaJSON: json.RawMessage(schema), PayloadJSON: json.RawMessage(`{}`),
		State: domain.DialogStatePending, CreatedAt: now,
	}
	assertWireJSON(t, convert.DialogToAPI(dlg).SchemaJson, schema)

	evRaw, err := json.Marshal(domain.DialogEventPayload{Kind: domain.StreamEventKindDialog, Dialog: dlg})
	if err != nil {
		t.Fatalf("marshal dialog event: %v", err)
	}
	ev, err := convert.StreamEventToAPI(domain.StreamEvent{
		Seq: 2, SessionID: "s-1", StreamID: "s-1:root", Kind: domain.StreamEventKindDialog, CreatedAt: now, PayloadJSON: evRaw,
	})
	if err != nil {
		t.Fatalf("StreamEventToAPI(dialog): %v", err)
	}
	dp, err := ev.Payload.AsDialogEventPayload()
	if err != nil {
		t.Fatalf("AsDialogEventPayload: %v", err)
	}
	assertWireJSON(t, dp.Dialog.SchemaJson, schema)
}
