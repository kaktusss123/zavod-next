package codex

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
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

func TestCodexCommandApprovalPermissionSchema(t *testing.T) {
	rawParams := json.RawMessage(`{
		"threadId": "thread-1",
		"turnId": "native-turn-1",
		"itemId": "item-1",
		"command": "touch  probe.txt",
		"cwd": "/repo/work",
		"proposedExecpolicyAmendment": ["rm", "-rf"],
		"availableDecisions": [
			"accept",
			{"acceptWithExecpolicyAmendment": {"execpolicy_amendment": ["touch", "probe.txt"]}},
			"cancel"
		]
	}`)

	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "s-1"}, nil)
	sess.setNativeThread("thread-1", "gpt-5")
	sess.activeTurn = &turnBinding{localTurnID: "local-turn-1", nativeID: "native-turn-1"}

	kind, schemaJSON, payloadJSON := sess.buildDialogSpec(
		"item/commandExecution/requestApproval",
		rawParams,
		"root",
	)
	if kind != "confirm" {
		t.Fatalf("expected confirm kind, got %q", kind)
	}

	meta, opts := decodePermissionSchema(t, schemaJSON)
	wantMeta := domain.PermissionMetadata{
		ActionKind: domain.PermissionActionKindExecute,
		Command:    "touch  probe.txt",
		Cwd:        "/repo/work",
		TurnID:     "local-turn-1",
		ToolCallID: "item-1",
		AnswerMode: domain.DialogAckModeWrittenToStdin,
	}
	if meta != wantMeta {
		t.Fatalf("permission metadata mismatch:\ngot:  %+v\nwant: %+v", meta, wantMeta)
	}

	wantRuleConst := map[string]any{
		"acceptWithExecpolicyAmendment": map[string]any{
			"execpolicy_amendment": []any{"touch", "probe.txt"},
		},
	}
	wantOpts := []domain.PermissionDecisionOption{
		{Const: "accept", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce}},
		{Const: wantRuleConst, Option: domain.PermissionOptionMetadata{
			Kind:   domain.PermissionOptionKindAllowRule,
			Prefix: []string{"touch", "probe.txt"},
		}},
		{Const: "cancel", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel}},
	}
	if !reflect.DeepEqual(opts, wantOpts) {
		t.Fatalf("anyOf options mismatch:\ngot:  %+v\nwant: %+v", opts, wantOpts)
	}

	var payload map[string]any
	if err := json.Unmarshal(payloadJSON, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	wantAvail := []any{"accept", wantRuleConst, "cancel"}
	if !reflect.DeepEqual(payload["availableDecisions"], wantAvail) {
		t.Fatalf("availableDecisions = %#v, want %#v", payload["availableDecisions"], wantAvail)
	}
}

func TestCodexCommandApprovalEdgeCases(t *testing.T) {
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "s-1"}, nil)

	t.Run("classifications, prefix rules, and duplicates", func(t *testing.T) {
		rawParams := json.RawMessage(`{
			"command": "curl example.com",
			"reason": "Needs network access",
			"availableDecisions": [
				"acceptForSession",
				"decline",
				{"acceptWithExecpolicyAmendment": {"execpolicy_amendment": ["git", "commit", "-m", ""]}},
				{"acceptWithExecpolicyAmendment": {"execpolicy_amendment": ["", "arg"]}},
				{"acceptWithExecpolicyAmendment": {"execpolicy_amendment": ["curl"], "extra": true}},
				{"acceptWithExecpolicyAmendment": {"execpolicy_amendment": []}},
				{"applyNetworkPolicyAmendment": {"action": "allow", "host": "example.com"}},
				{"applyNetworkPolicyAmendment": {"host": "example.com", "action": "allow"}},
				"accept",
				"accept",
				"cancel"
			]
		}`)
		_, schemaJSON, _ := sess.buildDialogSpec("item/commandExecution/requestApproval", rawParams, "root")
		meta, opts := decodePermissionSchema(t, schemaJSON)
		if meta.Reason != "Needs network access" {
			t.Fatalf("expected reason preserved, got %+v", meta)
		}
		gotKinds := make([]domain.PermissionOptionKind, len(opts))
		for i, opt := range opts {
			gotKinds[i] = opt.Option.Kind
			if opt.Option.Kind != domain.PermissionOptionKindAllowRule && len(opt.Option.Prefix) != 0 {
				t.Fatalf("option %d must not carry prefix: %+v", i, opt)
			}
		}
		wantKinds := []domain.PermissionOptionKind{
			domain.PermissionOptionKindAllowSession,
			domain.PermissionOptionKindDenyOnce,
			domain.PermissionOptionKindAllowRule,
			domain.PermissionOptionKindUnknown,
			domain.PermissionOptionKindUnknown,
			domain.PermissionOptionKindUnknown,
			domain.PermissionOptionKindUnknown,
			domain.PermissionOptionKindUnknown,
			domain.PermissionOptionKindUnknown,
			domain.PermissionOptionKindUnknown,
			domain.PermissionOptionKindCancel,
		}
		if !reflect.DeepEqual(gotKinds, wantKinds) {
			t.Fatalf("option kinds = %v, want %v", gotKinds, wantKinds)
		}
		if !reflect.DeepEqual(opts[2].Option.Prefix, []string{"git", "commit", "-m", ""}) {
			t.Fatalf("unexpected prefix with empty trailing arg: %+v", opts[2].Option.Prefix)
		}
	})

	t.Run("empty, malformed, and corrupted payloads stay closed", func(t *testing.T) {
		for name, tc := range map[string]struct {
			method string
			raw    string
		}{
			"empty":        {"item/commandExecution/requestApproval", `{"command":"ls","availableDecisions":[]}`},
			"string":       {"item/commandExecution/requestApproval", `{"command":"ls","availableDecisions":"accept"}`},
			"object":       {"item/commandExecution/requestApproval", `{"command":"ls","availableDecisions":{"accept":true}}`},
			"corrupt-root": {"item/commandExecution/requestApproval", `["accept"]`},
			"broken-json":  {"item/commandExecution/requestApproval", `{bad`},
			"file-bad":     {"item/fileChange/requestApproval", `{"availableDecisions":123}`},
		} {
			_, schemaJSON, payloadJSON := sess.buildDialogSpec(tc.method, json.RawMessage(tc.raw), "root")
			if strings.Contains(string(schemaJSON), `"anyOf"`) || strings.Contains(string(schemaJSON), `"x-zavod-permission"`) {
				t.Fatalf("%s must not emit PermissionSchema: %s", name, schemaJSON)
			}
			if !strings.Contains(string(payloadJSON), `"availableDecisions":[]`) {
				t.Fatalf("%s must keep empty availableDecisions: %s", name, payloadJSON)
			}
			dlg := pendingDialog{method: tc.method, params: payloadJSON}
			if _, err := buildDialogResponse(dlg, []byte(`{"decision":"accept"}`)); !errors.Is(err, domain.ErrBadRequest) {
				t.Fatalf("%s must reject accept, got %v", name, err)
			}
		}
	})

	t.Run("absent or null availableDecisions keeps legacy defaults", func(t *testing.T) {
		for name, raw := range map[string]string{
			"absent": `{"command":"ls"}`,
			"null":   `{"command":"ls","availableDecisions":null}`,
		} {
			_, schemaJSON, payloadJSON := sess.buildDialogSpec("item/commandExecution/requestApproval", json.RawMessage(raw), "root")
			if strings.Contains(string(schemaJSON), `"x-zavod-permission"`) || strings.Contains(string(schemaJSON), `"anyOf"`) {
				t.Fatalf("%s must stay legacy schema: %s", name, schemaJSON)
			}
			if !strings.Contains(string(payloadJSON), `"availableDecisions":["accept","acceptForSession","decline","cancel"]`) {
				t.Fatalf("%s unexpected default decisions: %s", name, payloadJSON)
			}
		}
	})

	t.Run("non-command dialogs stay compatible", func(t *testing.T) {
		_, schemaJSON, payloadJSON := sess.buildDialogSpec(
			"item/fileChange/requestApproval",
			json.RawMessage(`{"availableDecisions":["accept","cancel"]}`),
			"root",
		)
		if strings.Contains(string(schemaJSON), `"x-zavod-permission"`) {
			t.Fatalf("fileChange must not emit PermissionSchema: %s", schemaJSON)
		}
		dlg := pendingDialog{method: "item/fileChange/requestApproval", params: payloadJSON}
		if _, err := buildDialogResponse(dlg, []byte(`{"decision":"decline"}`)); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("restricted fileChange must reject decline, got %v", err)
		}
		for _, tc := range []struct{ method, params string }{
			{"execCommandApproval", `{"command":["git","status"]}`},
			{"applyPatchApproval", `{"changes":{}}`},
			{"item/permissions/requestApproval", `{"permissions":{"network":{"enabled":true}}}`},
			{mcpElicitationMethod, `{"mode":"form","serverName":"srv","message":"hi","requestedSchema":{"type":"object","properties":{}}}`},
		} {
			_, s, _ := sess.buildDialogSpec(tc.method, json.RawMessage(tc.params), "root")
			if strings.Contains(string(s), `"x-zavod-permission"`) {
				t.Fatalf("%s must not emit PermissionSchema: %s", tc.method, s)
			}
		}
	})
}

func TestCodexBuildDialogResponseValidation(t *testing.T) {
	rawParams := json.RawMessage(`{
		"command": "curl example.com",
		"availableDecisions": [
			"accept",
			{"acceptWithExecpolicyAmendment": {"execpolicy_amendment": ["touch", "probe.txt"]}},
			{"applyNetworkPolicyAmendment": {"action": "allow", "host": "example.com"}}
		]
	}`)
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "s-1"}, nil)
	_, _, payloadJSON := sess.buildDialogSpec("item/commandExecution/requestApproval", rawParams, "root")
	dlg := pendingDialog{method: "item/commandExecution/requestApproval", params: payloadJSON}

	res, err := buildDialogResponse(dlg, []byte(`{"decision":{"applyNetworkPolicyAmendment":{"host":"example.com","action":"allow"}}}`))
	if err != nil {
		t.Fatalf("key-order-independent match failed: %v", err)
	}
	if resMap, _ := res.(map[string]any); len(resMap) != 1 {
		t.Fatalf("unexpected response fields: %#v", resMap)
	}

	res, err = buildDialogResponse(dlg, []byte(`{"decision":"accept","extra":"should-not-leak"}`))
	if err != nil {
		t.Fatalf("valid accept with extra field failed: %v", err)
	}
	if resMap, _ := res.(map[string]any); len(resMap) != 1 || resMap["decision"] != "accept" {
		t.Fatalf("extra fields leaked into CLI response: %#v", resMap)
	}

	for _, bad := range []string{
		`{"decision":{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["probe.txt","touch"]}}}`,
		`{"decision":{"denied":{"rejection":"no"}}}`,
	} {
		if _, err := buildDialogResponse(dlg, []byte(bad)); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("expected ErrBadRequest for %s, got %v", bad, err)
		}
	}
}

type dialogCaptureSink struct {
	domain.DriverEventSink
	dialogs []domain.Dialog
}

func (s *dialogCaptureSink) OnDialogOpen(_ context.Context, dlg domain.Dialog) error {
	s.dialogs = append(s.dialogs, dlg)
	return nil
}

func TestCodexPermissionAttributionAndChildRouting(t *testing.T) {
	sink := &dialogCaptureSink{}
	sess := newSession(Config{}, domain.LaunchSpec{SessionID: "s-1"}, sink)
	sess.setNativeThread("thread-root", "gpt-5")
	sess.activeTurn = &turnBinding{localTurnID: "local-turn-7", nativeID: "native-turn-7"}
	sess.streamByThread["thread-child"] = "thread-child"

	cases := []struct {
		name     string
		streamID string
		payload  map[string]any
		want     permissionContext
	}{
		{
			"active root turn declares itemId",
			"root",
			map[string]any{"threadId": "thread-root", "turnId": "native-turn-7", "itemId": "item-root"},
			permissionContext{turnID: "local-turn-7", toolCallID: "item-root"},
		},
		{
			"missing threadId never falls back to root",
			"root",
			map[string]any{"turnId": "native-turn-7", "itemId": "item-root"},
			permissionContext{},
		},
		{
			"changed root turn rejected",
			"root",
			map[string]any{"threadId": "thread-root", "turnId": "native-turn-old", "itemId": "item-root"},
			permissionContext{},
		},
		{
			"unknown child thread routed to root is never attributed to root",
			"root",
			map[string]any{"threadId": "thread-unknown", "turnId": "native-turn-7", "itemId": "item-x"},
			permissionContext{},
		},
		{
			"known child thread routed to root stays unattributed",
			"root",
			map[string]any{"threadId": "thread-child", "turnId": "child-turn-1", "itemId": "item-child"},
			permissionContext{},
		},
		{
			"known child thread preserves canonical turnId and itemId",
			"thread-child",
			map[string]any{"threadId": "thread-child", "turnId": "child-turn-1", "itemId": "item-child"},
			permissionContext{turnID: "child-turn-1", toolCallID: "item-child"},
		},
		{
			"case-mismatched threadId is rejected",
			"root",
			map[string]any{"ThreadId": "thread-root", "turnId": "native-turn-7", "itemId": "item-root"},
			permissionContext{},
		},
		{
			"case-mismatched itemId is ignored",
			"root",
			map[string]any{"threadId": "thread-root", "turnId": "native-turn-7", "ItemId": "item-root"},
			permissionContext{turnID: "local-turn-7"},
		},
		{
			"non-string itemId suppresses attribution",
			"thread-child",
			map[string]any{"threadId": "thread-child", "turnId": "child-turn-1", "itemId": float64(123)},
			permissionContext{},
		},
	}
	for _, tc := range cases {
		if got := sess.provenPermissionContext(tc.streamID, tc.payload); got != tc.want {
			t.Fatalf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}

	requests := []struct {
		id         string
		method     string
		params     string
		wantStream string
		checkMeta  bool
	}{
		{
			id:         `"r-cmd-bad-item"`,
			method:     "item/commandExecution/requestApproval",
			params:     `{"threadId":"thread-child","turnId":"child-turn-1","itemId":123,"command":"ls","availableDecisions":["accept","cancel"]}`,
			wantStream: "thread-child",
			checkMeta:  true,
		},
		{
			id:         `"r-mcp-bad-item"`,
			method:     mcpElicitationMethod,
			params:     `{"threadId":"thread-child","itemId":123,"mode":"form","serverName":"srv","message":"hi","requestedSchema":{"type":"object","properties":{}}}`,
			wantStream: "thread-child",
		},
		{
			id:         `"r-input-bad-item"`,
			method:     "item/tool/requestUserInput",
			params:     `{"threadId":"thread-child","itemId":123,"questions":[{"id":"q1","question":"Continue?"}]}`,
			wantStream: "thread-child",
		},
		{
			id:         `"r-cmd-unknown-child"`,
			method:     "item/commandExecution/requestApproval",
			params:     `{"threadId":"thread-new-child","turnId":"native-turn-7","itemId":"item-x","command":"ls","availableDecisions":["accept","cancel"]}`,
			wantStream: "root",
			checkMeta:  true,
		},
	}
	for i, req := range requests {
		sess.handleServerRequest(transport.IncomingRequest{
			RawID:  json.RawMessage(req.id),
			IDKey:  req.id,
			Method: req.method,
			Params: json.RawMessage(req.params),
		})
		if len(sink.dialogs) != i+1 {
			t.Fatalf("%s: expected dialog %d to open, got %d", req.id, i+1, len(sink.dialogs))
		}
		dlg := sink.dialogs[i]
		if dlg.StreamID != req.wantStream {
			t.Fatalf("%s: StreamID = %q, want %q", req.id, dlg.StreamID, req.wantStream)
		}
		if req.checkMeta {
			meta, _ := decodePermissionSchema(t, dlg.SchemaJSON)
			if meta.TurnID != "" || meta.ToolCallID != "" {
				t.Fatalf("%s: expected empty attribution, got %+v", req.id, meta)
			}
		}
	}
}
