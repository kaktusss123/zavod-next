package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func mustBuildPermissionDialog(t *testing.T, options []domain.PermissionDecisionOption) domain.Dialog {
	t.Helper()
	schemaJSON, avail, err := domain.BuildPermissionDialog(
		domain.PermissionMetadata{
			Command:    "ls -la",
			AnswerMode: domain.DialogAckModeWrittenToStdin,
		},
		options,
	)
	if err != nil {
		t.Fatalf("BuildPermissionDialog: %v", err)
	}
	payloadJSON, err := json.Marshal(map[string]any{
		"title":              "Run ls -la",
		"availableDecisions": avail,
	})
	if err != nil {
		t.Fatalf("Marshal payload: %v", err)
	}
	return domain.Dialog{
		Kind:        "confirm",
		SchemaJSON:  schemaJSON,
		PayloadJSON: payloadJSON,
	}
}

func TestBeginDialogAnswerPermissionSchemaRejectsBeforeCaptureAndAllowsValidRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-perm-strict",
		Title:     "Permission Strict Validation",
		Harness:   "agy",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	dlg := mustBuildPermissionDialog(t, []domain.PermissionDecisionOption{
		{Const: "approved", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce, OptionID: "allow", Name: "Allow"}},
		{Const: "denied", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindDenyOnce, OptionID: "deny", Name: "Deny"}},
		{Const: "cancel", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel}},
	})
	dlg.RequestID = "req-perm-1"
	dlg.SessionID = "sess-perm-strict"
	if _, err := s.OpenDialog(ctx, dlg); err != nil {
		t.Fatalf("OpenDialog: %v", err)
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{"legacy_denied_object", `{"decision":{"denied":{"rejection":"no"}}}`},
		{"extra_top_level_field", `{"decision":"denied","extra":true}`},
	} {
		cmdID := "cmd-bad-" + tc.name
		if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
			CommandID:  cmdID,
			BodyHash:   "hash-" + tc.name,
			SessionID:  "sess-perm-strict",
			RequestID:  "req-perm-1",
			AnswerJSON: json.RawMessage(tc.body),
		}); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("%s: expected ErrBadRequest, got %v", tc.name, err)
		}

		snap, err := s.ReadSessionSnapshot(ctx, "sess-perm-strict")
		if err != nil {
			t.Fatalf("ReadSessionSnapshot: %v", err)
		}
		if len(snap.Dialogs) != 1 || snap.Dialogs[0].State != domain.DialogStatePending {
			t.Fatalf("%s: expected dialog to remain pending, got %+v", tc.name, snap.Dialogs)
		}
		if rec, err := s.LookupReceipt(ctx, cmdID, opRespondDialog, "req-perm-1", "hash-"+tc.name); err != nil || rec != nil {
			t.Fatalf("%s: expected no receipt, got rec=%+v err=%v", tc.name, rec, err)
		}
	}

	lease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-deny-ok",
		BodyHash:   "hash-deny-ok",
		SessionID:  "sess-perm-strict",
		RequestID:  "req-perm-1",
		AnswerJSON: json.RawMessage(`{"decision":"denied"}`),
	})
	if err != nil || lease.Replayed || lease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid denied answer failed: lease=%+v err=%v", lease, err)
	}
	if _, err := s.FinishDialogAnswer(ctx, lease, domain.DialogStateAnswered, ""); err != nil {
		t.Fatalf("FinishDialogAnswer: %v", err)
	}

	replay, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-deny-ok",
		BodyHash:   "hash-deny-ok",
		SessionID:  "sess-perm-strict",
		RequestID:  "req-perm-1",
		AnswerJSON: json.RawMessage(`{"decision":"denied"}`),
	})
	if err != nil || !replay.Replayed || replay.Dialog.State != domain.DialogStateAnswered || replay.Attempt.State != domain.DeliveryStateDelivered {
		t.Fatalf("replay failed: lease=%+v err=%v", replay, err)
	}

	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-deny-ok",
		BodyHash:   "hash-different",
		SessionID:  "sess-perm-strict",
		RequestID:  "req-perm-1",
		AnswerJSON: json.RawMessage(`{"decision":"approved"}`),
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on body_hash mismatch, got %v", err)
	}

	// Contradictory permission schema (e.g. decision.type: "number" with string const) must be rejected before capture.
	contradictoryDlg := domain.Dialog{
		RequestID:   "req-perm-contradictory",
		SessionID:   "sess-perm-strict",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["decision"],"properties":{"decision":{"type":"number","anyOf":[{"const":"accept","x-zavod-option":{"kind":"allow_once"}}]}},"x-zavod-permission":{"command":"ls -la"}}`),
		PayloadJSON: json.RawMessage(`{"availableDecisions":["accept"]}`),
	}
	if _, err := s.OpenDialog(ctx, contradictoryDlg); err != nil {
		t.Fatalf("OpenDialog contradictory: %v", err)
	}
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-contradictory",
		BodyHash:   "hash-contradictory",
		SessionID:  "sess-perm-strict",
		RequestID:  "req-perm-contradictory",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("contradictory schema: expected ErrBadRequest, got %v", err)
	}
	snap, err := s.ReadSessionSnapshot(ctx, "sess-perm-strict")
	if err != nil {
		t.Fatalf("ReadSessionSnapshot contradictory: %v", err)
	}
	for _, d := range snap.Dialogs {
		if d.RequestID == "req-perm-contradictory" && d.State != domain.DialogStatePending {
			t.Fatalf("contradictory schema dialog captured: state=%s", d.State)
		}
	}
	if rec, err := s.LookupReceipt(ctx, "cmd-contradictory", opRespondDialog, "req-perm-contradictory", "hash-contradictory"); err != nil || rec != nil {
		t.Fatalf("contradictory schema wrote receipt: rec=%+v err=%v", rec, err)
	}
}

func TestValidatePermissionSchemaAnswer(t *testing.T) {
	t.Parallel()

	basicDlg := mustBuildPermissionDialog(t, []domain.PermissionDecisionOption{
		{Const: "accept", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce}},
		{Const: "decline", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindDenyOnce}},
	})
	dupDlg := mustBuildPermissionDialog(t, []domain.PermissionDecisionOption{
		{Const: "accept", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce}},
		{Const: "decline", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindDenyOnce}},
		{Const: "decline", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindDenyOnce}},
	})
	compositeDlg := mustBuildPermissionDialog(t, []domain.PermissionDecisionOption{
		{Const: "decline", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindDenyOnce}},
		{
			Const: map[string]any{
				"acceptWithExecpolicyAmendment": map[string]any{
					"execpolicy_amendment": []string{"git", "status"},
					"ruleId":               int64(9007199254740993),
				},
				"meta": map[string]any{"b": 2, "a": 1},
			},
			Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowRule, Prefix: []string{"git", "status"}},
		},
	})

	withPayload := func(base domain.Dialog, payload string) domain.Dialog {
		base.PayloadJSON = json.RawMessage(payload)
		return base
	}
	mutateSchema := func(mutate func(root, props, decision, branch map[string]any)) domain.Dialog {
		branch := map[string]any{"const": "accept", "x-zavod-option": map[string]any{"kind": "allow_once"}}
		decision := map[string]any{"anyOf": []any{branch}}
		props := map[string]any{"decision": decision}
		root := map[string]any{
			"type":               "object",
			"required":           []any{"decision"},
			"properties":         props,
			"x-zavod-permission": map[string]any{"command": "git status"},
		}
		mutate(root, props, decision, branch)
		rawSchema, err := json.Marshal(root)
		if err != nil {
			t.Fatalf("marshal mutated schema: %v", err)
		}
		return domain.Dialog{Kind: "confirm", SchemaJSON: rawSchema, PayloadJSON: json.RawMessage(`{"availableDecisions":["accept"]}`)}
	}

	for _, tc := range []struct {
		name    string
		dlg     domain.Dialog
		answer  string
		wantErr error
	}{
		{
			name:   "composite_reordered_keys_exact_number",
			dlg:    compositeDlg,
			answer: `{"decision":{"meta":{"a":1,"b":2},"acceptWithExecpolicyAmendment":{"ruleId":9007199254740993,"execpolicy_amendment":["git","status"]}}}`,
		},
		{
			name:    "composite_float64_rounding_rejected",
			dlg:     compositeDlg,
			answer:  `{"decision":{"meta":{"a":1,"b":2},"acceptWithExecpolicyAmendment":{"ruleId":9007199254740992,"execpolicy_amendment":["git","status"]}}}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name:    "composite_different_number_token_rejected",
			dlg:     compositeDlg,
			answer:  `{"decision":{"meta":{"a":1,"b":2},"acceptWithExecpolicyAmendment":{"ruleId":9007199254740993.0,"execpolicy_amendment":["git","status"]}}}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name:   "duplicate_other_option_allows_unique_choice",
			dlg:    dupDlg,
			answer: `{"decision":"accept"}`,
		},
		{
			name:    "duplicate_chosen_option_rejected",
			dlg:     dupDlg,
			answer:  `{"decision":"decline"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name:   "absent_available_decisions_uses_unique_const",
			dlg:    withPayload(basicDlg, `{"title":"Allow?"}`),
			answer: `{"decision":"accept"}`,
		},
		{
			name:    "empty_available_decisions",
			dlg:     withPayload(basicDlg, `{"availableDecisions":[]}`),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name:    "null_available_decisions",
			dlg:     withPayload(basicDlg, `{"availableDecisions":null}`),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name:    "available_decisions_disagrees_with_const",
			dlg:     withPayload(basicDlg, `{"availableDecisions":["decline"]}`),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name:    "malformed_payload_json",
			dlg:     withPayload(basicDlg, `{broken`),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "unknown_descriptive_metadata_allowed",
			dlg: mutateSchema(func(root, _, _, branch map[string]any) {
				root["x-zavod-permission"].(map[string]any)["futureHint"] = map[string]any{"note": "ok"}
				branch["x-zavod-option"].(map[string]any)["futureTag"] = "v2"
			}),
			answer: `{"decision":"accept"}`,
		},
		{
			name: "corrupted_permission_meta",
			dlg: mutateSchema(func(root, _, _, _ map[string]any) {
				root["x-zavod-permission"] = nil
			}),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "missing_anyof",
			dlg: mutateSchema(func(_, _, decision, _ map[string]any) {
				delete(decision, "anyOf")
			}),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "anyof_branch_missing_const",
			dlg: mutateSchema(func(_, _, decision, branch map[string]any) {
				decision["anyOf"] = []any{branch, map[string]any{"type": "string", "x-zavod-option": map[string]any{"kind": "deny_once"}}}
			}),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "null_const",
			dlg: mutateSchema(func(_, _, _, branch map[string]any) {
				branch["const"] = nil
			}),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "decision_incompatible_type",
			dlg: mutateSchema(func(_, _, decision, _ map[string]any) {
				decision["type"] = "number"
			}),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "branch_incompatible_type",
			dlg: mutateSchema(func(_, _, _, branch map[string]any) {
				branch["type"] = "number"
			}),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "extra_root_keyword",
			dlg: mutateSchema(func(root, _, _, _ map[string]any) {
				root["additionalProperties"] = false
			}),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "extra_property_in_properties",
			dlg: mutateSchema(func(_, props, _, _ map[string]any) {
				props["reason"] = map[string]any{"type": "string"}
			}),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "extra_required_field",
			dlg: mutateSchema(func(root, _, _, _ map[string]any) {
				root["required"] = []any{"decision", "reason"}
			}),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "required_answers_stays_in_permission_branch",
			dlg: mutateSchema(func(root, _, _, _ map[string]any) {
				root["required"] = []any{"answers"}
			}),
			answer:  `{"answers":{}}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "conflicting_enum_alongside_anyof",
			dlg: mutateSchema(func(_, _, decision, _ map[string]any) {
				decision["enum"] = []any{"accept"}
			}),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "conflicting_branch_oneof",
			dlg: mutateSchema(func(_, _, _, branch map[string]any) {
				branch["oneOf"] = []any{map[string]any{"const": "decline"}}
			}),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "missing_option_metadata",
			dlg: mutateSchema(func(_, _, _, branch map[string]any) {
				delete(branch, "x-zavod-option")
			}),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "option_extension_without_root_meta",
			dlg: mutateSchema(func(root, _, _, _ map[string]any) {
				delete(root, "x-zavod-permission")
			}),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name:   "permission_schema_confirm_beats_legacy_mcp_payload_heuristic",
			dlg:    withPayload(basicDlg, `{"serverName":"tracker","mode":"url","availableDecisions":["accept","decline"]}`),
			answer: `{"decision":"accept"}`,
		},
		{
			name:    "permission_schema_confirm_rejects_mcp_answer_despite_mcp_payload_fields",
			dlg:     withPayload(basicDlg, `{"serverName":"tracker","mode":"url","availableDecisions":["accept","decline"]}`),
			answer:  `{"action":"decline"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name: "explicit_mcp_elicitation_kind_is_not_approval",
			dlg: domain.Dialog{
				Kind:        domain.DialogKindMCPElicitation,
				SchemaJSON:  basicDlg.SchemaJSON,
				PayloadJSON: json.RawMessage(`{"serverName":"tracker","mode":"url"}`),
			},
			answer: `{"action":"decline"}`,
		},
		{
			name: "legacy_confirm_without_permission_extension_keeps_mcp_heuristic",
			dlg: domain.Dialog{
				Kind:        "confirm",
				SchemaJSON:  json.RawMessage(`{}`),
				PayloadJSON: json.RawMessage(`{"serverName":"tracker","mode":"url"}`),
			},
			answer: `{"action":"decline"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateDialogAnswer(tc.dlg, json.RawMessage(tc.answer), false)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("expected nil error, got %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected %v, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestExactPermissionChoiceRejectsLegacyNumericCollisions(t *testing.T) {
	for _, tc := range []struct {
		name        string
		legacy      string
		other       string
		payloadOnly bool
	}{
		{name: "decimal spellings", legacy: "1", other: "1.0"},
		{name: "large neighboring integers", legacy: "9007199254740992", other: "9007199254740993"},
		{name: "payload collision only", legacy: "1", other: "1.0", payloadOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			option := func(number string) domain.PermissionDecisionOption {
				return domain.PermissionDecisionOption{
					Const:  map[string]any{"limits": []any{json.Number(number)}},
					Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindUnknown},
				}
			}
			answer := func(number string) json.RawMessage {
				return json.RawMessage(`{"decision":{"limits":[` + number + `]}}`)
			}
			unique := mustBuildPermissionDialog(t, []domain.PermissionDecisionOption{option(tc.legacy)})
			if err := validateDialogAnswer(unique, answer(tc.legacy), false); err != nil {
				t.Fatalf("unique legacy answer: %v", err)
			}
			colliding := mustBuildPermissionDialog(t, []domain.PermissionDecisionOption{option(tc.legacy), option(tc.other)})
			if tc.payloadOnly {
				colliding.SchemaJSON = unique.SchemaJSON
			}
			if err := validateDialogAnswer(colliding, answer(tc.legacy), false); !errors.Is(err, domain.ErrBadRequest) {
				t.Fatalf("lossy legacy answer = %v, want ErrBadRequest", err)
			}
			if err := validateDialogAnswer(colliding, answer(tc.legacy), true); err != nil {
				t.Fatalf("explicit exact answer: %v", err)
			}
			if !tc.payloadOnly {
				if err := validateDialogAnswer(colliding, answer(tc.other), true); err != nil {
					t.Fatalf("explicit exact neighboring answer: %v", err)
				}
			}
		})
	}
}

func TestReadProjectionRedactsMarkedHistoricalRecordsWithoutMutatingDB(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	const (
		sessionID = "sess-hist-secret"
		sentinel  = "HIST_SECRET_TOKEN_7A6B5C"
	)
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID,
		Title:     "Historical Secret Projection",
		Harness:   "agy",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Seed dlg-secret directly as a historical pre-existing raw row so this test
	// verifies read-side projection redacts old DB bytes without mutating them.
	if err := s.withWriterTx(ctx, func(q *db.Queries) error {
		now := s.now()
		stamp := formatTime(now)
		histDlg := domain.Dialog{
			RequestID:   "dlg-secret",
			SessionID:   sessionID,
			StreamID:    rootStreamID(sessionID),
			Kind:        "confirm",
			SchemaJSON:  json.RawMessage(`{"type":"object","required":["decision"]}`),
			PayloadJSON: json.RawMessage(`{"title":"Run ` + sentinel + `","big":1e400,"toolCall":{"rawInput":{"isSecret":true,"token":"` + sentinel + `"}}}`),
			State:       domain.DialogStatePending,
			CreatedAt:   now,
		}
		if err := q.InsertDialog(ctx, db.InsertDialogParams{
			RequestID:   histDlg.RequestID,
			SessionID:   histDlg.SessionID,
			StreamID:    histDlg.StreamID,
			Kind:        histDlg.Kind,
			SchemaJson:  string(histDlg.SchemaJSON),
			PayloadJson: string(histDlg.PayloadJSON),
			State:       string(histDlg.State),
			CreatedAt:   stamp,
		}); err != nil {
			return err
		}
		seq, err := q.IncrementLastSeq(ctx)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(domain.DialogEventPayload{Kind: domain.StreamEventKindDialog, Dialog: histDlg})
		if err != nil {
			return err
		}
		return q.InsertStreamEvent(ctx, db.InsertStreamEventParams{
			Seq: seq, SessionID: sessionID, StreamID: histDlg.StreamID, TurnID: "",
			Kind: string(domain.StreamEventKindDialog), PayloadJson: string(raw), CreatedAt: stamp,
		})
	}); err != nil {
		t.Fatalf("seed historical dlg-secret: %v", err)
	}
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-normal",
		SessionID:   sessionID,
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["decision"],"properties":{"decision":{"enum":["accept","decline"]}}}`),
		PayloadJSON: json.RawMessage(`{"title":"Normal confirm"}`),
	}); err != nil {
		t.Fatalf("OpenDialog dlg-normal: %v", err)
	}

	exitZero := 0
	rawToolSecret, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   "tc-secret",
		Name:         "Run " + sentinel,
		Category:     domain.ToolCallCategoryBash,
		Status:       domain.ToolCallStatusCompleted,
		Cwd:          "/secret/" + sentinel,
		ExitCode:     &exitZero,
		Summary:      "Summary " + sentinel,
		RawArguments: `{"big":1e400,"is_secret":true,"token":"` + sentinel + `"}`,
		Output:       "stdout " + sentinel,
	})
	rawToolNormal, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   "tc-normal",
		Name:         "run_command",
		Category:     domain.ToolCallCategoryBash,
		Status:       domain.ToolCallStatusCompleted,
		Summary:      "grep isSecret file.go",
		RawArguments: "grep isSecret file.go",
		Output:       "ok",
	})
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: rawToolSecret},
		{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: rawToolNormal},
	}); err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}

	snap, err := s.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	dlgByID := make(map[string]domain.Dialog, len(snap.Dialogs))
	for _, d := range snap.Dialogs {
		dlgByID[d.RequestID] = d
	}
	if d := dlgByID["dlg-secret"]; string(d.SchemaJSON) != `{}` || string(d.PayloadJSON) != `{"isSecret":true}` || len(d.AnswerJSON) != 0 {
		t.Fatalf("dlg-secret not redacted: schema=%s payload=%s answer=%s", d.SchemaJSON, d.PayloadJSON, d.AnswerJSON)
	}
	if d := dlgByID["dlg-normal"]; !strings.Contains(string(d.PayloadJSON), "Normal confirm") {
		t.Fatalf("dlg-normal altered: %s", d.PayloadJSON)
	}

	var sawSecretTool, sawNormalTool bool
	for _, ev := range snap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked in event seq=%d kind=%s: %s", ev.Seq, ev.Kind, ev.PayloadJSON)
		}
		if ev.Kind != domain.StreamEventKindToolCall {
			continue
		}
		var p domain.ToolCallEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
			t.Fatalf("unmarshal tool_call seq=%d: %v", ev.Seq, err)
		}
		switch p.ToolCallID {
		case "tc-secret":
			sawSecretTool = true
			if p.Name != "tool" || p.Status != domain.ToolCallStatusCompleted || p.Category != domain.ToolCallCategoryBash ||
				p.Summary != "" || p.RawArguments != "" || p.Output != "" || p.Cwd != "" || p.ExitCode != nil {
				t.Fatalf("tc-secret not properly redacted: %+v", p)
			}
		case "tc-normal":
			sawNormalTool = true
			if p.Name != "run_command" || p.Summary != "grep isSecret file.go" || p.Output != "ok" {
				t.Fatalf("tc-normal altered: %+v", p)
			}
		}
	}
	if !sawSecretTool || !sawNormalTool {
		t.Fatalf("missing tool_call events: secret=%v normal=%v", sawSecretTool, sawNormalTool)
	}

	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-old-secret",
		BodyHash:   "h-secret",
		SessionID:  sessionID,
		RequestID:  "dlg-secret",
		AnswerJSON: json.RawMessage(`{"decision":"approved"}`),
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden answering redacted secret dialog, got %v", err)
	}
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-normal",
		BodyHash:   "h-normal",
		SessionID:  sessionID,
		RequestID:  "dlg-normal",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	}); err != nil {
		t.Fatalf("normal dialog must remain answerable: %v", err)
	}

	var storedPayload string
	if err := s.readers.QueryRowContext(ctx, `SELECT payload_json FROM dialogs WHERE request_id = ?`, "dlg-secret").Scan(&storedPayload); err != nil {
		t.Fatalf("query raw dialog row: %v", err)
	}
	if !strings.Contains(storedPayload, sentinel) {
		t.Fatalf("expected stored dialog bytes to remain untouched, got %s", storedPayload)
	}
}

func TestBeginDialogAnswerEditorRequiresStringValueBeforeCapture(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-editor-val",
		Title:     "Editor Validation",
		Harness:   "pi",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	schema := json.RawMessage(`{"type":"object","properties":{"value":{"type":"string"}},"required":["value"]}`)
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "req-editor-1",
		SessionID:   "sess-editor-val",
		Kind:        "editor",
		SchemaJSON:  schema,
		PayloadJSON: json.RawMessage(`{"title":"Edit","prefill":"old"}`),
	}); err != nil {
		t.Fatalf("OpenDialog: %v", err)
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{"numeric_value", `{"value":42}`},
		{"bool_value", `{"value":true}`},
		{"null_value", `{"value":null}`},
		{"extra_field", `{"value":"ok","extra":1}`},
		{"missing_value", `{}`},
	} {
		cmdID := "cmd-bad-" + tc.name
		if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
			CommandID:  cmdID,
			BodyHash:   "hash-" + tc.name,
			SessionID:  "sess-editor-val",
			RequestID:  "req-editor-1",
			AnswerJSON: json.RawMessage(tc.body),
		}); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("%s: expected ErrBadRequest, got %v", tc.name, err)
		}

		snap, err := s.ReadSessionSnapshot(ctx, "sess-editor-val")
		if err != nil {
			t.Fatalf("ReadSessionSnapshot: %v", err)
		}
		if len(snap.Dialogs) != 1 || snap.Dialogs[0].State != domain.DialogStatePending {
			t.Fatalf("%s: expected dialog to stay pending, got %+v", tc.name, snap.Dialogs)
		}
		if rec, err := s.LookupReceipt(ctx, cmdID, opRespondDialog, "req-editor-1", "hash-"+tc.name); err != nil || rec != nil {
			t.Fatalf("%s: expected no receipt before capture, got rec=%+v err=%v", tc.name, rec, err)
		}
	}

	lease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-editor-ok",
		BodyHash:   "hash-editor-ok",
		SessionID:  "sess-editor-val",
		RequestID:  "req-editor-1",
		AnswerJSON: json.RawMessage(`{"value":"updated text"}`),
	})
	if err != nil || lease.Replayed || lease.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("valid editor string failed: lease=%+v err=%v", lease, err)
	}
	if _, err := s.FinishDialogAnswer(ctx, lease, domain.DialogStateAnswered, ""); err != nil {
		t.Fatalf("FinishDialogAnswer: %v", err)
	}
}

func TestFinishDialogAnswerPendingReopensDialogAndMarksAttemptNotSent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-reopen-dlg",
		Title:     "Reopen Dialog",
		Harness:   "pi",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "req-reopen-1",
		SessionID:   "sess-reopen-dlg",
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["decision"],"properties":{"decision":{"type":"string","enum":["accept","decline"]}}}`),
		PayloadJSON: json.RawMessage(`{"availableDecisions":["accept","decline"]}`),
	}); err != nil {
		t.Fatalf("OpenDialog: %v", err)
	}

	lease1, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-reopen-1",
		BodyHash:   "hash-accept",
		SessionID:  "sess-reopen-dlg",
		RequestID:  "req-reopen-1",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	})
	if err != nil || lease1.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("BeginDialogAnswer #1: lease=%+v err=%v", lease1, err)
	}

	finEv, err := s.FinishDialogAnswer(ctx, lease1, domain.DialogStatePending, "write_not_authorized")
	if err != nil {
		t.Fatalf("FinishDialogAnswer(pending): %v", err)
	}
	var evPayload domain.DialogEventPayload
	if err := json.Unmarshal(finEv.PayloadJSON, &evPayload); err != nil {
		t.Fatalf("unmarshal finish event: %v", err)
	}
	if evPayload.Dialog.State != domain.DialogStatePending ||
		(len(evPayload.Dialog.AnswerJSON) > 0 && string(evPayload.Dialog.AnswerJSON) != "null") ||
		evPayload.Dialog.ResolvedAt != nil {
		t.Fatalf("expected reopened pending dialog event with cleared answer/resolvedAt, got %+v", evPayload.Dialog)
	}
	reopenedSnap, err := s.ReadSessionSnapshot(ctx, "sess-reopen-dlg")
	if err != nil {
		t.Fatalf("ReadSessionSnapshot after reopen: %v", err)
	}
	if len(reopenedSnap.Dialogs) != 1 || reopenedSnap.Dialogs[0].State != domain.DialogStatePending ||
		reopenedSnap.Dialogs[0].AnswerJSON != nil || reopenedSnap.Dialogs[0].ResolvedAt != nil {
		t.Fatalf("expected SQLite dialog reopened to pending with NULL answer/resolved_at, got %+v", reopenedSnap.Dialogs)
	}
	if evPayload.CommandID != "cmd-reopen-1" || evPayload.DeliveryAttemptID != lease1.Attempt.AttemptID {
		t.Fatalf("expected command/attempt IDs on reopen event, got %+v", evPayload)
	}

	// Replaying the failed command returns deliveryState=not_sent (never uncertain).
	replay1, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-reopen-1",
		BodyHash:   "hash-accept",
		SessionID:  "sess-reopen-dlg",
		RequestID:  "req-reopen-1",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	})
	if err != nil || !replay1.Replayed || replay1.Attempt.State != domain.DeliveryStateNotSent {
		t.Fatalf("replay of reopened attempt = (%+v, %v), want Replayed with NotSent", replay1, err)
	}

	// A new command can answer the reopened pending dialog cleanly.
	lease2, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "cmd-reopen-2",
		BodyHash:   "hash-decline",
		SessionID:  "sess-reopen-dlg",
		RequestID:  "req-reopen-1",
		AnswerJSON: json.RawMessage(`{"decision":"decline"}`),
	})
	if err != nil || lease2.Replayed || lease2.Dialog.State != domain.DialogStateAnswering {
		t.Fatalf("BeginDialogAnswer #2: lease=%+v err=%v", lease2, err)
	}
	if _, err := s.FinishDialogAnswer(ctx, lease2, domain.DialogStateAnswered, ""); err != nil {
		t.Fatalf("FinishDialogAnswer(answered): %v", err)
	}

	snap, err := s.ReadSessionSnapshot(ctx, "sess-reopen-dlg")
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	if len(snap.Dialogs) != 1 || snap.Dialogs[0].State != domain.DialogStateAnswered {
		t.Fatalf("expected answered dialog after retry, got %+v", snap.Dialogs)
	}
}
