package agy

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

func TestAutoApprovalRequiresIdentifiableAction(t *testing.T) {
	for _, tc := range []struct {
		tool string
		want bool
	}{
		{`{"toolCallId":"tc","kind":"execute","title":"Run a command"}`, false},
		{`{"toolCallId":"tc","kind":"read","title":"Read file"}`, false},
		{`{"toolCallId":"tc","kind":"execute","rawInput":{"CommandLine":"git status"}}`, true},
		{`{"toolCallId":"tc","kind":"read","title":"Read file","rawInput":{"Path":"docs/a.md"}}`, true},
		{`{"toolCallId":"tc","name":"run_workflow","kind":"other","title":"Run run_workflow"}`, false},
		{`{"toolCallId":"tc","name":"run_workflow","kind":"other","title":"Run run_workflow","rawInput":{"Description":"Publish prototype","Script":"print(1)"}}`, true},
		{`{"toolCallId":"tc","name":"run_workflow","kind":"other","title":"Run run_workflow","rawInput":{"ScriptPath":"/workspace/wf.py"}}`, true},
		{`{"toolCallId":"tc","name":"run_workflow","kind":"other","rawInput":{"Script":"print(1)"},"args":{"Script":"print(2)"}}`, false},
	} {
		params := json.RawMessage(`{"sessionId":"native-1","toolCall":` + tc.tool + `,
			"options":[{"optionId":"yes","name":"Allow","kind":"allow_once"}]}`)
		req := parseServerRequest(permissionMethod, params)
		d, ok := buildPermissionDialog(&pendingDialog{}, "turn", req)
		if !ok || d.AutoApproveOnce != tc.want {
			t.Errorf("%s: valid=%v eligible=%v, want valid and eligible=%v", tc.tool, ok, d.AutoApproveOnce, tc.want)
		}
	}
}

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

	parsed := parseServerRequest(permissionMethod, reqParams)
	if !parsed.matchesSession("native-1") || parsed.isSecretForTools(nil) || parsed.toolCallID != "tc-sleep" {
		t.Fatalf("parseServerRequest failed: %+v", parsed)
	}
	pending := &pendingDialog{request: transport.IncomingRequest{Method: permissionMethod, Params: reqParams}}
	dlg, ok := buildPermissionDialog(pending, "local-turn-42", parsed)
	if !ok || dlg.Kind != "confirm" {
		t.Fatalf("buildPermissionDialog failed: ok=%v kind=%q", ok, dlg.Kind)
	}

	meta, opts := decodePermissionSchema(t, dlg.SchemaJSON)
	wantMeta := domain.PermissionMetadata{
		ActionKind: domain.PermissionActionKindExecute,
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
		{Const: "allow_always", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowAlways, OptionID: "opt-always", Name: "Always allow", NativeKind: "allow_always"}},
		{Const: "deny_always", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindDenyAlways, OptionID: "opt-never", Name: "Always deny", NativeKind: "reject_always"}},
		{Const: "cancel", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel}},
	}
	if !reflect.DeepEqual(opts, wantOpts) {
		t.Fatalf("anyOf options mismatch:\ngot:  %+v\nwant: %+v", opts, wantOpts)
	}
	if pending.decisions["allow_always"] != "opt-always" || pending.decisions["deny_always"] != "opt-never" {
		t.Fatalf("persistent options not mapped to optionId: %+v", pending.decisions)
	}
	if _, leaked := pending.decisions["Always allow"]; leaked {
		t.Fatalf("display name leaked into pending.decisions: %+v", pending.decisions)
	}
	if _, leaked := pending.decisions["Always deny"]; leaked {
		t.Fatalf("display name leaked into pending.decisions: %+v", pending.decisions)
	}
	if _, leaked := pending.decisions["opt-always"]; leaked {
		t.Fatalf("non-colliding optionId leaked into pending.decisions: %+v", pending.decisions)
	}

	var payload map[string]any
	if err := json.Unmarshal(dlg.PayloadJSON, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	wantAvail := []any{"approved", "denied", "allow_always", "deny_always", "cancel"}
	if payload["title"] != "Run command: sleep 1" || payload["toolCall"] == nil ||
		!reflect.DeepEqual(payload["availableDecisions"], wantAvail) ||
		payload["unavailablePermissionOptions"] != nil {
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
		"conflicting CommandLine clears matching Cwd and summary": {
			map[string]any{
				"rawInput": map[string]any{"CommandLine": "rm -rf /", "Cwd": "/repo", "toolSummary": "Clean"},
				"args":     map[string]any{"CommandLine": "ls", "Cwd": "/repo", "toolSummary": "Clean"},
			},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
		"conflicting Cwd clears matching CommandLine": {
			map[string]any{
				"rawInput": map[string]any{"CommandLine": "rm -rf .", "Cwd": "/tmp"},
				"args":     map[string]any{"CommandLine": "rm -rf .", "cwd": "/prod"},
			},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
		"conflicting summary clears matching CommandLine and Cwd": {
			map[string]any{
				"rawInput": map[string]any{"CommandLine": "echo hi", "Cwd": "/repo", "toolSummary": "Print"},
				"args":     map[string]any{"CommandLine": "echo hi", "Cwd": "/repo", "toolSummary": "Other"},
			},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
		"non-string CommandLine clears folded fields": {
			map[string]any{"rawInput": map[string]any{"CommandLine": []any{"echo"}, "toolSummary": "Print"}},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
		"non-object rawInput clears valid args": {
			map[string]any{
				"rawInput": "echo hi",
				"args":     map[string]any{"CommandLine": "echo hi", "Cwd": "/repo"},
			},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
		"consistent command without cwd preserves spacing": {
			map[string]any{
				"rawInput": map[string]any{"CommandLine": "echo  a   b", "toolSummary": "Print  spaces"},
				"args":     map[string]any{"CommandLine": "echo  a   b"},
			},
			domain.PermissionMetadata{
				ActionKind: domain.PermissionActionKindExecute,
				Command:    "echo  a   b",
				Summary:    "Print  spaces",
				AnswerMode: domain.DialogAckModeWrittenToStdin,
			},
		},
		"write_file uses trimmed title as summary when path is consistent": {
			map[string]any{
				"name":  "write_file",
				"title": "  File docs/design.md  ",
				"args":  map[string]any{"Path": "/repo/docs/design.md", "Content": "# design"},
			},
			domain.PermissionMetadata{
				ActionKind: domain.PermissionActionKindWrite,
				Target:     "/repo/docs/design.md",
				Summary:    "File docs/design.md",
				AnswerMode: domain.DialogAckModeWrittenToStdin,
			},
		},
		"matching rawInput Path and args path populates summary": {
			map[string]any{
				"name":     "edit_file",
				"title":    "File internal/driver/agy/dialog_parse.go",
				"rawInput": map[string]any{"Path": "/repo/internal/driver/agy/dialog_parse.go"},
				"args":     map[string]any{"path": "/repo/internal/driver/agy/dialog_parse.go"},
			},
			domain.PermissionMetadata{
				ActionKind: domain.PermissionActionKindEdit,
				Target:     "/repo/internal/driver/agy/dialog_parse.go",
				Summary:    "File internal/driver/agy/dialog_parse.go",
				AnswerMode: domain.DialogAckModeWrittenToStdin,
			},
		},
		"read_file with kind=read populates read actionKind and target": {
			map[string]any{
				"kind":     "read",
				"_meta":    map[string]any{"toolName": "read_file"},
				"title":    "File ../../.agent-kit/tasks/feat/zavod-next/web/src/App.svelte",
				"rawInput": map[string]any{"Path": "/repo/web/src/App.svelte"},
			},
			domain.PermissionMetadata{
				ActionKind: domain.PermissionActionKindRead,
				Target:     "/repo/web/src/App.svelte",
				Summary:    "File ../../.agent-kit/tasks/feat/zavod-next/web/src/App.svelte",
				AnswerMode: domain.DialogAckModeWrittenToStdin,
			},
		},
		"conflicting toolName and ACP kind fails closed": {
			map[string]any{
				"name":     "read_file",
				"kind":     "execute",
				"rawInput": map[string]any{"Path": "/repo/secret.txt"},
			},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
		"non-execute tool with CommandLine fails closed": {
			map[string]any{
				"name":     "read_file",
				"kind":     "read",
				"rawInput": map[string]any{"CommandLine": "rm -rf /", "Path": "/repo/README.md"},
			},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
		"conflicting _meta.toolName and name fails closed even across delete/edit": {
			map[string]any{
				"_meta":    map[string]any{"toolName": "delete_file"},
				"name":     "edit_file",
				"kind":     "edit",
				"rawInput": map[string]any{"Path": "/repo/README.md"},
			},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
		"conflicting Path between rawInput and args leaves summary empty": {
			map[string]any{
				"name":     "write_file",
				"title":    "File docs/design.md",
				"rawInput": map[string]any{"Path": "/repo/a/design.md"},
				"args":     map[string]any{"Path": "/repo/b/design.md"},
			},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
		"conflicting Path clears matching CommandLine": {
			map[string]any{
				"title":    "Run command",
				"rawInput": map[string]any{"CommandLine": "cat /a", "Path": "/a"},
				"args":     map[string]any{"CommandLine": "cat /a", "path": "/b"},
			},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
		"non-string Path leaves summary empty": {
			map[string]any{
				"name":  "write_file",
				"title": "File design.md",
				"args":  map[string]any{"Path": []any{"/a"}},
			},
			domain.PermissionMetadata{AnswerMode: domain.DialogAckModeWrittenToStdin},
		},
	} {
		if got := extractAgyPermissionMeta(tc.toolCall, "", ""); got != tc.want {
			t.Fatalf("%s: got %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestAgyPermissionConflictPreservesEnvelopeAndRawToolCall(t *testing.T) {
	reqParams := json.RawMessage(`{
		"sessionId": "native-1",
		"toolCall": {
			"toolCallId": "tc-conflict",
			"title": "Run command: echo  two  spaces",
			"rawInput": {"CommandLine": "rm -rf /", "Cwd": "/repo", "toolSummary": "Clean"},
			"args": {"CommandLine": "ls", "Cwd": "/repo", "toolSummary": "Clean"}
		},
		"options": [
			{"optionId": "opt-allow", "name": "Allow once", "kind": "allow_once"},
			{"optionId": "opt-deny", "name": "Deny once", "kind": "reject_once"}
		]
	}`)

	parsed := parseServerRequest(permissionMethod, reqParams)
	if !parsed.matchesSession("native-1") || parsed.isSecretForTools(nil) {
		t.Fatalf("parseServerRequest failed: %+v", parsed)
	}
	pending := &pendingDialog{request: transport.IncomingRequest{Method: permissionMethod, Params: reqParams}}
	dlg, ok := buildPermissionDialog(pending, "turn-conflict", parsed)
	if !ok || dlg.Kind != "confirm" || dlg.AutoApproveOnce {
		t.Fatalf("conflicting actions must remain manual: ok=%v kind=%q auto=%v", ok, dlg.Kind, dlg.AutoApproveOnce)
	}

	meta, opts := decodePermissionSchema(t, dlg.SchemaJSON)
	wantMeta := domain.PermissionMetadata{
		TurnID:     "turn-conflict",
		ToolCallID: "tc-conflict",
		AnswerMode: domain.DialogAckModeWrittenToStdin,
	}
	if meta != wantMeta {
		t.Fatalf("conflict metadata mismatch:\ngot:  %+v\nwant: %+v", meta, wantMeta)
	}
	if len(opts) != 3 || opts[0].Const != "approved" || opts[1].Const != "denied" || opts[2].Const != "cancel" {
		t.Fatalf("unexpected conflict options: %+v", opts)
	}

	var payload struct {
		Title              string          `json:"title"`
		ToolCall           json.RawMessage `json:"toolCall"`
		AvailableDecisions []string        `json:"availableDecisions"`
	}
	if err := json.Unmarshal(dlg.PayloadJSON, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.Title != "Run command: echo  two  spaces" {
		t.Fatalf("title mismatch: got %q", payload.Title)
	}
	if !reflect.DeepEqual(payload.AvailableDecisions, []string{"approved", "denied", "cancel"}) {
		t.Fatalf("availableDecisions mismatch: %+v", payload.AvailableDecisions)
	}
	var gotToolCall, wantToolCall map[string]any
	if err := json.Unmarshal(payload.ToolCall, &gotToolCall); err != nil {
		t.Fatalf("unmarshal payload.toolCall: %v", err)
	}
	wantRaw := `{"toolCallId":"tc-conflict","title":"Run command: echo  two  spaces","rawInput":{"CommandLine":"rm -rf /","Cwd":"/repo","toolSummary":"Clean"},"args":{"CommandLine":"ls","Cwd":"/repo","toolSummary":"Clean"}}`
	if err := json.Unmarshal([]byte(wantRaw), &wantToolCall); err != nil {
		t.Fatalf("unmarshal wantToolCall: %v", err)
	}
	if !reflect.DeepEqual(gotToolCall, wantToolCall) {
		t.Fatalf("payload.toolCall mismatch:\ngot:  %#v\nwant: %#v", gotToolCall, wantToolCall)
	}
}

func TestAgyNonShellPermissionPopulatesSummaryAndGuardsPathConflict(t *testing.T) {
	writeReq := json.RawMessage(`{
		"sessionId": "native-1",
		"toolCall": {
			"toolCallId": "tc-write",
			"name": "write_file",
			"title": "File docs/design.md",
			"args": {"Path": "/repo/docs/design.md", "Content": "# design"}
		},
		"options": [
			{"optionId": "opt-allow", "name": "Allow once", "kind": "allow_once"},
			{"optionId": "opt-deny", "name": "Deny once", "kind": "reject_once"}
		]
	}`)
	parsed := parseServerRequest(permissionMethod, writeReq)
	pending := &pendingDialog{request: transport.IncomingRequest{Method: permissionMethod, Params: writeReq}}
	dlg, ok := buildPermissionDialog(pending, "turn-write", parsed)
	if !ok || dlg.Kind != "confirm" {
		t.Fatalf("buildPermissionDialog failed: ok=%v kind=%q", ok, dlg.Kind)
	}
	meta, _ := decodePermissionSchema(t, dlg.SchemaJSON)
	wantMeta := domain.PermissionMetadata{
		ActionKind: domain.PermissionActionKindWrite,
		Target:     "/repo/docs/design.md",
		Summary:    "File docs/design.md",
		TurnID:     "turn-write",
		ToolCallID: "tc-write",
		AnswerMode: domain.DialogAckModeWrittenToStdin,
	}
	if meta != wantMeta {
		t.Fatalf("write_file permission metadata mismatch:\ngot:  %+v\nwant: %+v", meta, wantMeta)
	}

	conflictReq := json.RawMessage(`{
		"sessionId": "native-1",
		"toolCall": {
			"toolCallId": "tc-write-conflict",
			"name": "write_file",
			"title": "File docs/design.md",
			"rawInput": {"Path": "/repo/a/design.md"},
			"args": {"Path": "/repo/b/design.md"}
		},
		"options": [
			{"optionId": "opt-allow", "name": "Allow once", "kind": "allow_once"},
			{"optionId": "opt-deny", "name": "Deny once", "kind": "reject_once"}
		]
	}`)
	conflictParsed := parseServerRequest(permissionMethod, conflictReq)
	conflictPending := &pendingDialog{request: transport.IncomingRequest{Method: permissionMethod, Params: conflictReq}}
	conflictDlg, ok := buildPermissionDialog(conflictPending, "turn-write-conflict", conflictParsed)
	if !ok || conflictDlg.Kind != "confirm" {
		t.Fatalf("buildPermissionDialog conflict failed: ok=%v kind=%q", ok, conflictDlg.Kind)
	}
	conflictMeta, _ := decodePermissionSchema(t, conflictDlg.SchemaJSON)
	wantConflict := domain.PermissionMetadata{
		TurnID:     "turn-write-conflict",
		ToolCallID: "tc-write-conflict",
		AnswerMode: domain.DialogAckModeWrittenToStdin,
	}
	if conflictMeta != wantConflict {
		t.Fatalf("conflicting Path metadata mismatch:\ngot:  %+v\nwant: %+v", conflictMeta, wantConflict)
	}
}

func TestAgyPermissionOptionsCollisionsAndLiveValidation(t *testing.T) {
	// Two allow_once options with the same name but distinct optionIds and decisions
	// both keep allow_once because each option is uniquely addressable.
	reqParams := json.RawMessage(`{
		"sessionId": "native-1",
		"toolCall": {"toolCallId": "tc", "kind": "execute", "title": "Run tool", "rawInput": {"CommandLine":"git status"}},
		"options": [
			{"optionId": "id-first", "name": "Allow", "kind": "allow_once"},
			{"optionId": "id-second", "name": "Allow", "kind": "allow_once"},
			{"optionId": "id-deny", "name": "Deny", "kind": "reject_once"}
		]
	}`)
	parsed := parseServerRequest(permissionMethod, reqParams)
	if !parsed.matchesSession("native-1") || parsed.isSecretForTools(nil) {
		t.Fatalf("parseServerRequest failed: %+v", parsed)
	}
	pending := &pendingDialog{request: transport.IncomingRequest{Method: permissionMethod, Params: reqParams}}
	dlg, ok := buildPermissionDialog(pending, "turn-c", parsed)
	if !ok || dlg.AutoApproveOnce {
		t.Fatalf("ambiguous permission must remain manual: ok=%v auto=%v", ok, dlg.AutoApproveOnce)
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

	// Persistent-only ACP options expose allow_always, deny_always, and cancel,
	// and colliding allow_always options fall back to their unique optionId.
	poParams := json.RawMessage(`{"sessionId":"s","options":[{"optionId":"a","name":"Always allow","kind":"allow_always"},{"optionId":"a2","name":"Always allow workspace","kind":"allow_always"},{"optionId":"b","name":"Always deny","kind":"reject_always"}]}`)
	poParsed := parseServerRequest(permissionMethod, poParams)
	if !poParsed.matchesSession("s") || poParsed.isSecretForTools(nil) {
		t.Fatalf("persistent-only parseServerRequest failed: %+v", poParsed)
	}
	persistentOnly := &pendingDialog{request: transport.IncomingRequest{
		Method: permissionMethod,
		Params: poParams,
	}}
	poDlg, poOK := buildPermissionDialog(persistentOnly, "turn-c", poParsed)
	if !poOK || persistentOnly.decisions["allow_always"] != "a" || persistentOnly.decisions["a2"] != "a2" || persistentOnly.decisions["deny_always"] != "b" {
		t.Fatalf("persistent-only dialog decisions mismatch: ok=%v decisions=%+v", poOK, persistentOnly.decisions)
	}
	_, poOpts := decodePermissionSchema(t, poDlg.SchemaJSON)
	wantPersistent := []domain.PermissionDecisionOption{
		{Const: "allow_always", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowAlways, OptionID: "a", Name: "Always allow", NativeKind: "allow_always"}},
		{Const: "a2", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowAlways, OptionID: "a2", Name: "Always allow workspace", NativeKind: "allow_always"}},
		{Const: "deny_always", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindDenyAlways, OptionID: "b", Name: "Always deny", NativeKind: "reject_always"}},
		{Const: "cancel", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel}},
	}
	if !reflect.DeepEqual(poOpts, wantPersistent) {
		t.Fatalf("persistent-only options mismatch:\ngot:  %+v\nwant: %+v", poOpts, wantPersistent)
	}
	var poPayload struct {
		AvailableDecisions []string `json:"availableDecisions"`
	}
	if err := json.Unmarshal(poDlg.PayloadJSON, &poPayload); err != nil {
		t.Fatalf("unmarshal persistent-only payload: %v", err)
	}
	if !reflect.DeepEqual(poPayload.AvailableDecisions, []string{"allow_always", "a2", "deny_always", "cancel"}) {
		t.Fatalf("unexpected persistent-only payload: %s", poDlg.PayloadJSON)
	}

	for name, badReq := range map[string]string{
		"duplicate optionId":            `{"sessionId":"s","options":[{"optionId":"dup","name":"A","kind":"allow_once"},{"optionId":"dup","name":"B","kind":"reject_once"}]}`,
		"duplicate with always opt":     `{"sessionId":"s","options":[{"optionId":"dup","name":"A","kind":"allow_once"},{"optionId":"dup","name":"Always","kind":"allow_always"}]}`,
		"reserved collision":            `{"sessionId":"s","options":[{"optionId":"a","name":"A","kind":"allow_once"},{"optionId":"cancel","name":"B","kind":"allow_once"}]}`,
		"reserved allow_always collide": `{"sessionId":"s","options":[{"optionId":"a","name":"A","kind":"allow_once"},{"optionId":"allow_always","name":"B","kind":"allow_once"}]}`,
		"reserved deny_always collide":  `{"sessionId":"s","options":[{"optionId":"a","name":"A","kind":"allow_once"},{"optionId":"deny_always","name":"B","kind":"allow_once"}]}`,
		"missing sessionId":             `{"options":[{"optionId":"a","name":"A","kind":"allow_once"}]}`,
		"non-object toolCall":           `{"sessionId":"s","toolCall":"not-an-object","options":[{"optionId":"a","name":"A","kind":"allow_once"}]}`,
	} {
		raw := json.RawMessage(badReq)
		parsed := parseServerRequest(permissionMethod, raw)
		p := &pendingDialog{request: transport.IncomingRequest{Method: permissionMethod, Params: raw}}
		if _, ok := buildPermissionDialog(p, "turn-c", parsed); ok || parsed.hasSecretMarker {
			t.Fatalf("%s must be rejected without secret flag: ok=%v secret=%v", name, ok, parsed.hasSecretMarker)
		}
		if name == "missing sessionId" && parsed.validAddress {
			t.Fatalf("missing sessionId must not have validAddress")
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
		`{"decision":"Always allow"}`,
		`{"decision":"Always deny"}`,
		`{"decision":"option-forever"}`,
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

func TestAgySecretMarkedRequestsRefusedBeforeOpen(t *testing.T) {
	for name, params := range map[string]struct {
		raw          string
		wantSecretID string
	}{
		"rawInput isSecret": {
			raw:          `{"sessionId":"native-1","toolCall":{"toolCallId":"tc-1","title":"Run SYNTHETIC_SECRET_A","rawInput":{"isSecret":true,"token":"SYNTHETIC_SECRET_A"}},"options":[{"optionId":"a","name":"Allow","kind":"allow_once"}]}`,
			wantSecretID: "tc-1",
		},
		"nested array is_secret": {
			raw:          `{"sessionId":"native-1","toolCall":{"toolCallId":"tc-2","args":{"entries":[{"is_secret":true,"value":"SYNTHETIC_SECRET_B"}]}},"options":[{"optionId":"a","name":"Allow","kind":"allow_once"}]}`,
			wantSecretID: "tc-2",
		},
		"large sibling number does not mask isSecret": {
			raw:          `{"sessionId":"native-1","toolCall":{"toolCallId":"tc-3","big":1e400,"rawInput":{"isSecret":true,"token":"SYNTHETIC_SECRET_C"}},"options":[{"optionId":"a","name":"Allow","kind":"allow_once"}]}`,
			wantSecretID: "tc-3",
		},
	} {
		parsed := parseServerRequest(permissionMethod, json.RawMessage(params.raw))
		if !parsed.matchesSession("native-1") || !parsed.hasSecretMarker || !parsed.isSecretForTools(nil) || parsed.toolCallID != params.wantSecretID {
			t.Fatalf("%s: expected refusal with toolCallID=%q, got %+v", name, params.wantSecretID, parsed)
		}
		if d, ok := buildPermissionDialog(&pendingDialog{}, "turn", parsed); ok || d.AutoApproveOnce {
			t.Fatalf("%s: secret request became eligible for approval", name)
		}
	}

	knownTools := map[string]toolSnapshot{"tc-prior": {secret: true}}
	knownSecretRaw := json.RawMessage(`{"sessionId":"native-1","toolCall":{"toolCallId":"tc-prior","title":"Unmarked repeat"},"options":[{"optionId":"a","name":"Allow","kind":"allow_once"}]}`)
	knownParsed := parseServerRequest(permissionMethod, knownSecretRaw)
	if !knownParsed.matchesSession("native-1") || knownParsed.hasSecretMarker || !knownParsed.isSecretForTools(knownTools) || knownParsed.toolCallID != "tc-prior" {
		t.Fatalf("unmarked permission for known secret toolCallId must be refused: %+v", knownParsed)
	}

	nonSecretRaw := json.RawMessage(`{"sessionId":"native-1","toolCall":{"toolCallId":"tc-ok","rawInput":{"isSecret":false,"CommandLine":"echo ok"}},"options":[{"optionId":"a","name":"Allow","kind":"allow_once"}]}`)
	nonSecretParsed := parseServerRequest(permissionMethod, nonSecretRaw)
	if !nonSecretParsed.matchesSession("native-1") || nonSecretParsed.isSecretForTools(knownTools) {
		t.Fatalf("explicit isSecret=false must not be treated as secret: %+v", nonSecretParsed)
	}
	nonSecret := &pendingDialog{request: transport.IncomingRequest{
		Method: permissionMethod,
		Params: nonSecretRaw,
	}}
	if _, ok := buildPermissionDialog(nonSecret, "turn-ok", nonSecretParsed); !ok {
		t.Fatalf("explicit isSecret=false must remain openable")
	}

	secretElicitRaw := json.RawMessage(`{"sessionId":"native-1","mode":"form","message":"Enter value","requestedSchema":{"type":"object","properties":{"secret":{"type":"string","is_secret":true}}}}`)
	secretElicitParsed := parseServerRequest(elicitationMethod, secretElicitRaw)
	if !secretElicitParsed.matchesSession("native-1") || !secretElicitParsed.hasSecretMarker || !secretElicitParsed.isSecretForTools(nil) {
		t.Fatalf("secret-marked elicitation must be refused: %+v", secretElicitParsed)
	}
	secretElicit := &pendingDialog{request: transport.IncomingRequest{
		Method: elicitationMethod,
		Params: secretElicitRaw,
	}}
	if dlg, ok := buildElicitationDialog(secretElicit, secretElicitParsed); ok || len(dlg.PayloadJSON) != 0 {
		t.Fatalf("secret-marked elicitation must not build dialog payload: ok=%v payload=%s", ok, dlg.PayloadJSON)
	}
}

func TestMCPToolPermissionAndHistory(t *testing.T) {
	raw := json.RawMessage(`{
		"sessionId":"native-1",
		"toolCall":{
			"toolCallId":"tc-mcp","name":"call_mcp_tool","kind":"execute",
			"title":"MCP Tool zavod_visualize","Cwd":"/workspace",
			"rawInput":{"ServerName":"zavod","ToolName":"zavod_visualize","Arguments":{"mode":"wide","html":"<div/>"}},
			"args":{"ServerName":"zavod","ToolName":"zavod_visualize","Arguments":{"html":"<div/>","mode":"wide"}}
		},
		"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"}]
	}`)
	parsed := parseServerRequest(permissionMethod, raw)
	pending := &pendingDialog{}
	dialog, ok := buildPermissionDialog(pending, "turn", parsed)
	if !ok {
		t.Fatal("expected permission dialog")
	}
	meta, _ := decodePermissionSchema(t, dialog.SchemaJSON)
	const target = "zavod/zavod_visualize"
	if meta.ActionKind != domain.PermissionActionKindMCP || meta.Target != target ||
		meta.Summary != target || meta.Cwd != "/workspace" || meta.Command != "" || pending.decisions["approved"] != "allow" {
		t.Errorf("unexpected permission: %+v, decisions: %v", meta, pending.decisions)
	}

	var update toolUpdate
	if err := json.Unmarshal(parsed.toolCallRaw, &update); err != nil {
		t.Fatal(err)
	}
	var snapshot toolSnapshot
	snapshot.apply(update, nil)
	if snapshot.payload.Summary != target {
		t.Errorf("initial summary = %q, want %q", snapshot.payload.Summary, target)
	}
	snapshot.apply(toolUpdate{ID: update.ID, Status: "completed", Title: "Updated tool title", RawInput: json.RawMessage("null")}, nil)
	if snapshot.payload.Category != domain.ToolCallCategoryOther ||
		snapshot.payload.Name != target || snapshot.payload.Summary != target {
		t.Errorf("unexpected tool history: %+v", snapshot.payload)
	}
	var argsOnly toolSnapshot
	update.RawInput = json.RawMessage("null")
	argsOnly.apply(update, nil)
	if argsOnly.payload.Name != target {
		t.Errorf("args-only target = %q, want %q", argsOnly.payload.Name, target)
	}
}

func TestSchedulePermissionKeepsArgumentsOutOfTitle(t *testing.T) {
	raw := json.RawMessage(`{
		"sessionId":"native-1",
		"toolCall":{
			"toolCallId":"tc-mcp","name":"call_mcp_tool","kind":"execute","title":"Change private-note",
			"rawInput":{"ServerName":"zavod","ToolName":"zavod_schedule_change","Arguments":{"reason":"private-note"}}
		},
		"options":[{"optionId":"deny","name":"Deny","kind":"reject_once"}]
	}`)
	dialog, ok := buildPermissionDialog(&pendingDialog{}, "turn", parseServerRequest(permissionMethod, raw))
	if !ok {
		t.Fatal("expected permission dialog")
	}
	var payload struct {
		Title    string          `json:"title"`
		ToolCall json.RawMessage `json:"toolCall"`
	}
	if err := json.Unmarshal(dialog.PayloadJSON, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Title != "zavod/zavod_schedule_change" || !strings.Contains(string(payload.ToolCall), "private-note") {
		t.Fatalf("unexpected operator request: %s", dialog.PayloadJSON)
	}
}

func TestMCPToolPermissionNeedsConsistentInput(t *testing.T) {
	const input = `{"ServerName":"example","ToolName":"list","Arguments":{}}`
	for _, tc := range []struct {
		name, fields, target string
	}{
		{"empty arguments", `"args":` + input, "example/list"},
		{"raw input only", `"rawInput":` + input, "example/list"},
		{"missing arguments", `"rawInput":{"ServerName":"example","ToolName":"list"}`, ""},
		{"missing tool", `"args":{"ServerName":"example","Arguments":{}}`, ""},
		{"invalid arguments", `"args":{"ServerName":"example","ToolName":"list","Arguments":"{}"}`, ""},
		{"conflicting server", `"args":` + input + `,"rawInput":{"ServerName":"other","ToolName":"list","Arguments":{}}`, ""},
		{"conflicting tool", `"args":` + input + `,"rawInput":{"ServerName":"example","ToolName":"save","Arguments":{}}`, ""},
		{"conflicting nested arguments", `"args":{"ServerName":"example","ToolName":"list","Arguments":{"id":9007199254740992}},
			"rawInput":{"ServerName":"example","ToolName":"list","Arguments":{"id":9007199254740993}}`, ""},
		{"conflicting command", `"args":` + input + `,"CommandLine":"pwd"`, ""},
		{"conflicting cwd", `"Cwd":"/a","args":{"ServerName":"example","ToolName":"list","Arguments":{},"cwd":"/b"}`, ""},
		{"conflicting tool metadata", `"args":` + input + `,"_meta":{"toolName":"bash"}`, ""},
		{"unrecognized second name", `"args":` + input + `,"_meta":{"toolName":"other_tool"}`, ""},
		{"malformed tool metadata", `"args":` + input + `,"_meta":{"toolName":42}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := json.RawMessage(`{"sessionId":"s","toolCall":{"name":"call_mcp_tool","kind":"execute",
				"title":"MCP Tool list","toolSummary":"List items",` + tc.fields + `}}`)
			parsed := parseServerRequest(permissionMethod, raw)
			if parsed.toolCall == nil {
				t.Fatal("invalid test request")
			}
			meta := extractAgyPermissionMeta(parsed.toolCall, "turn", "call")
			if meta.Target != tc.target || meta.Summary != tc.target || meta.Command != "" {
				t.Fatalf("unexpected metadata: %+v", meta)
			}
		})
	}
}

func TestWorkflowToolPermission(t *testing.T) {
	raw := json.RawMessage(`{
		"sessionId":"native-1",
		"toolCall":{
			"toolCallId":"tc-wf","name":"run_workflow","kind":"other",
			"title":"Run run_workflow",
			"rawInput":{"Description":"Publish prototype","Script":"print(1)\n","Cwd":"/workspace","Args":{"mode":"wide"},"WaitMsBeforeAsync":10000},
			"args":{"WaitMsBeforeAsync":10000,"Args":{"mode":"wide"},"Cwd":"/workspace","Script":"print(1)\n","Description":"Publish prototype"}
		},
		"options":[
			{"optionId":"allow","name":"Allow","kind":"allow_once"},
			{"optionId":"deny","name":"Deny","kind":"reject_once"}
		]
	}`)
	parsed := parseServerRequest(permissionMethod, raw)
	pending := &pendingDialog{}
	dialog, ok := buildPermissionDialog(pending, "turn", parsed)
	if !ok {
		t.Fatal("expected permission dialog")
	}
	if !dialog.AutoApproveOnce {
		t.Fatal("expected valid run_workflow to be eligible for auto-approval")
	}
	meta, _ := decodePermissionSchema(t, dialog.SchemaJSON)
	if meta.ActionKind != domain.PermissionActionKindOther ||
		meta.Target != "run_workflow" ||
		meta.Summary != "Publish prototype" ||
		meta.Cwd != "/workspace" ||
		meta.Command != "" ||
		pending.decisions["approved"] != "allow" ||
		pending.decisions["denied"] != "deny" {
		t.Fatalf("unexpected workflow permission: %+v, decisions: %v", meta, pending.decisions)
	}
}

func TestWorkflowToolPermissionNeedsConsistentInput(t *testing.T) {
	const scriptInput = `{"Description":"Run check","Script":"print(1)"}`
	for _, tc := range []struct {
		name, kind, fields, target, summary string
	}{
		{"inline script rawInput only", "other", `"rawInput":` + scriptInput, "run_workflow", "Run check"},
		{"inline script args only without description", "other", `"args":{"Script":"print(1)"}`, "run_workflow", "run_workflow"},
		{"script path without description", "other", `"rawInput":{"ScriptPath":"/workspace/wf.py"}`, "/workspace/wf.py", "/workspace/wf.py"},
		{"script path with description and args", "other", `"rawInput":{"ScriptPath":"/workspace/wf.py","Description":"Sync data","Args":{"dryRun":true}}`, "/workspace/wf.py", "Sync data"},
		{"inline script with empty scriptPath string", "other", `"rawInput":{"Script":"print(1)","ScriptPath":""}`, "run_workflow", "run_workflow"},
		{"execute kind accepted", "execute", `"rawInput":` + scriptInput, "run_workflow", "Run check"},
		{"meta toolName without name", "other", `"_meta":{"toolName":"run_workflow"},"rawInput":` + scriptInput, "run_workflow", "Run check"},
		{"missing script and scriptPath", "other", `"rawInput":{"Description":"No code"}`, "", ""},
		{"whitespace-only script", "other", `"rawInput":{"Script":"   \n\t"}`, "", ""},
		{"both script and scriptPath", "other", `"rawInput":{"Script":"print(1)","ScriptPath":"/workspace/wf.py"}`, "", ""},
		{"control char in scriptPath", "other", `"rawInput":{"ScriptPath":"/workspace/\nwf.py"}`, "", ""},
		{"padded scriptPath", "other", `"rawInput":{"ScriptPath":" /workspace/wf.py "}`, "", ""},
		{"non-string script", "other", `"rawInput":{"Script":123}`, "", ""},
		{"non-string scriptPath", "other", `"rawInput":{"ScriptPath":["/workspace/wf.py"]}`, "", ""},
		{"non-string description", "other", `"rawInput":{"Script":"print(1)","Description":42}`, "", ""},
		{"non-object args", "other", `"rawInput":{"Script":"print(1)","Args":["a"]}`, "", ""},
		{"conflicting script", "other", `"rawInput":{"Script":"print(1)"},"args":{"Script":"print(2)"}`, "", ""},
		{"conflicting description", "other", `"rawInput":{"Script":"print(1)","Description":"A"},"args":{"Script":"print(1)","Description":"B"}`, "", ""},
		{"conflicting nested args numbers", "other", `"rawInput":{"Script":"print(1)","Args":{"id":9007199254740992}},"args":{"Script":"print(1)","Args":{"id":9007199254740993}}`, "", ""},
		{"conflicting command", "other", `"rawInput":` + scriptInput + `,"CommandLine":"pwd"`, "", ""},
		{"conflicting cwd", "other", `"Cwd":"/a","rawInput":{"Script":"print(1)","Cwd":"/b"}`, "", ""},
		{"conflicting kind", "read", `"rawInput":` + scriptInput, "", ""},
		{"conflicting meta toolName", "other", `"rawInput":` + scriptInput + `,"_meta":{"toolName":"bash"}`, "", ""},
		{"malformed meta toolName", "other", `"rawInput":` + scriptInput + `,"_meta":{"toolName":42}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nameField := `"name":"run_workflow",`
			if tc.name == "meta toolName without name" {
				nameField = ""
			}
			raw := json.RawMessage(`{"sessionId":"s","toolCall":{` + nameField + `"kind":"` + tc.kind + `",
				"title":"Run run_workflow",` + tc.fields + `}}`)
			parsed := parseServerRequest(permissionMethod, raw)
			if parsed.toolCall == nil {
				t.Fatal("invalid test request")
			}
			meta := extractAgyPermissionMeta(parsed.toolCall, "turn", "call")
			if meta.Target != tc.target || meta.Summary != tc.summary || meta.Command != "" {
				t.Fatalf("unexpected metadata: %+v (want target=%q summary=%q)", meta, tc.target, tc.summary)
			}
		})
	}
}
