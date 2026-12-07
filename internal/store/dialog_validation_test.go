package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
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
	rawDlg := func(schema, payload string) domain.Dialog {
		return domain.Dialog{Kind: "confirm", SchemaJSON: json.RawMessage(schema), PayloadJSON: json.RawMessage(payload)}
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
			name:    "corrupted_permission_meta",
			dlg:     rawDlg(`{"type":"object","required":["decision"],"properties":{"decision":{"anyOf":[{"const":"accept"}]}},"x-zavod-permission":null}`, `{"availableDecisions":["accept"]}`),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name:    "missing_anyof",
			dlg:     rawDlg(`{"type":"object","required":["decision"],"properties":{"decision":{}},"x-zavod-permission":{}}`, `{"availableDecisions":["accept"]}`),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name:    "anyof_branch_missing_const",
			dlg:     rawDlg(`{"type":"object","required":["decision"],"properties":{"decision":{"anyOf":[{"const":"accept"},{"type":"string"}]}},"x-zavod-permission":{}}`, `{"availableDecisions":["accept"]}`),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
		{
			name:    "conflicting_enum_alongside_anyof",
			dlg:     rawDlg(`{"type":"object","required":["decision"],"properties":{"decision":{"enum":["accept"],"anyOf":[{"const":"accept"}]}},"x-zavod-permission":{}}`, `{"availableDecisions":["accept"]}`),
			answer:  `{"decision":"accept"}`,
			wantErr: domain.ErrBadRequest,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateDialogAnswer(tc.dlg, json.RawMessage(tc.answer))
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
