package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestNativeDialogValidationBeforeDurableAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	const sessionID = "native-dialogs"
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{SessionID: sessionID, Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, kind, schema, payload, invalid, valid string
	}{
		{
			"form", domain.DialogKindMCPElicitation, `{"required":["action"]}`,
			`{"mode":"form","serverName":"tracker","message":"Choose a project","requestedSchema":{"type":"object","properties":{"name":{"type":"string","minLength":1}},"required":["name"]}}`,
			`{"action":"accept","content":{"name":false}}`, `{"action":"accept","content":{"name":"Docs"}}`,
		},
		{
			"legacy-form", "confirm", `{"required":["decision"]}`,
			`{"mode":"form","serverName":"tracker","requestedSchema":{"type":"object","properties":{}}}`,
			`{"decision":"accept"}`, `{"action":"cancel"}`,
		},
		{
			"url", domain.DialogKindMCPElicitation, `{"required":["action"]}`,
			`{"mode":"url","serverName":"tracker","message":"Sign in","url":"https://tracker.example/sign-in","elicitationId":"sign-in"}`,
			`{"action":"accept","content":{"name":"Docs"}}`, `{"action":"accept"}`,
		},
		{
			"file", "confirm", `{"required":["decision"]}`,
			`{"availableDecisions":["accept","acceptForSession","decline","cancel"]}`,
			`{"decision":"approved"}`, `{"decision":"cancel"}`,
		},
		{
			"no-command-decisions", "confirm", `{"required":["decision"],"properties":{"decision":{"enum":["accept"]}}}`,
			`{"availableDecisions":[]}`, `{"decision":"accept"}`, "",
		},
	} {
		t.Run(tc.id, func(t *testing.T) {
			if _, err := st.OpenDialog(ctx, domain.Dialog{
				RequestID: tc.id, SessionID: sessionID, Kind: tc.kind,
				SchemaJSON: json.RawMessage(tc.schema), PayloadJSON: json.RawMessage(tc.payload),
			}); err != nil {
				t.Fatal(err)
			}
			req := domain.BeginDialogAnswerReq{
				SessionID: sessionID, RequestID: tc.id, CommandID: "answer-" + tc.id,
				BodyHash: "invalid", AnswerJSON: json.RawMessage(tc.invalid),
			}
			if _, err := st.BeginDialogAnswer(ctx, req); !errors.Is(err, domain.ErrBadRequest) {
				t.Fatalf("invalid answer must fail with ErrBadRequest, got %v", err)
			}
			receipt, err := st.LookupReceipt(ctx, req.CommandID, opRespondDialog, req.RequestID, req.BodyHash)
			if err != nil || receipt != nil {
				t.Fatalf("invalid answer must not create a receipt, got %+v (%v)", receipt, err)
			}
			if tc.valid != "" {
				req.BodyHash = "valid"
				req.AnswerJSON = json.RawMessage(tc.valid)
				lease, err := st.BeginDialogAnswer(ctx, req)
				if err != nil || lease.Dialog.State != domain.DialogStateAnswering {
					t.Fatalf("valid answer should begin without a receipt conflict, got %+v (%v)", lease, err)
				}
			}
		})
	}
}
