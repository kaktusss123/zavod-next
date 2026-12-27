package codex

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestAsyncQuestionAnswerBoundaries(t *testing.T) {
	dlg := pendingDialog{
		method: "item/tool/requestUserInput", asyncTurnID: "turn",
		params: json.RawMessage(`{"threadId":"thread","itemId":"call","questions":[{"id":"question_1"},{"id":"question_2"}]}`),
	}
	encode := func(first, second []string) string {
		t.Helper()
		result, err := buildDialogResponse(dlg, mustMarshalRaw(t, map[string]any{"answers": map[string]any{
			"question_1": map[string]any{"answers": first},
			"question_2": map[string]any{"answers": second},
		}}))
		if err != nil {
			t.Fatal(err)
		}
		text := result.(turnSteerParams).Input[0].Text
		_, body, ok := strings.Cut(text, "\n")
		var decoded [][]string
		if !ok || json.Unmarshal([]byte(body), &decoded) != nil || len(decoded) != 2 ||
			!slices.Equal(decoded[0], first) || !slices.Equal(decoded[1], second) {
			t.Fatalf("answer boundaries lost: %q", text)
		}
		return text
	}
	first := encode([]string{"A\n2. B"}, []string{"C"})
	second := encode([]string{"A"}, []string{"B\n2. C"})
	if first == second {
		t.Fatalf("different answers produced the same input: %q", first)
	}
	if encode([]string{"A", "B"}, []string{"C"}) == encode([]string{"A\nB"}, []string{"C"}) {
		t.Fatal("multiple answers collapsed into one")
	}
}

func TestCodexApprovalExactNumericTokens(t *testing.T) {
	rawParams := json.RawMessage(`{
		"command":"curl https://example.com",
		"availableDecisions":[
			"accept",
			{"applyNetworkPolicyAmendment":{"limit":1.0,"id":9007199254740993}},
			{"applyNetworkPolicyAmendment":{"limit":1,"id":9007199254740992}},
			"decline"
		]
	}`)

	s := &Session{}
	kind, schemaRaw, payloadRaw := s.buildApprovalDialog(rawParams, true, "")
	if kind != "confirm" {
		t.Fatalf("kind = %q, want confirm", kind)
	}
	if !strings.Contains(string(schemaRaw), `"limit":1.0`) ||
		!strings.Contains(string(schemaRaw), `"id":9007199254740993`) ||
		!strings.Contains(string(payloadRaw), `"limit":1.0`) {
		t.Fatalf("exact numeric tokens lost in offer: schema=%s payload=%s", schemaRaw, payloadRaw)
	}

	dlg := pendingDialog{
		method: "item/commandExecution/requestApproval",
		params: rawParams,
	}

	// Exact token 1.0 + 9007199254740993 returns exact native response.
	resp1, err := buildDialogResponse(dlg, []byte(`{"decision":{"applyNetworkPolicyAmendment":{"id":9007199254740993,"limit":1.0}}}`))
	if err != nil {
		t.Fatalf("buildDialogResponse(1.0): %v", err)
	}
	wire1, err := json.Marshal(resp1)
	if err != nil {
		t.Fatalf("marshal resp1: %v", err)
	}
	if string(wire1) != `{"decision":{"applyNetworkPolicyAmendment":{"id":9007199254740993,"limit":1.0}}}` {
		t.Fatalf("wire1 = %s", wire1)
	}

	// Neighboring float-equal token 1 + 9007199254740992 returns its own exact native response.
	resp2, err := buildDialogResponse(dlg, []byte(`{"decision":{"applyNetworkPolicyAmendment":{"limit":1,"id":9007199254740992}}}`))
	if err != nil {
		t.Fatalf("buildDialogResponse(1): %v", err)
	}
	wire2, err := json.Marshal(resp2)
	if err != nil {
		t.Fatalf("marshal resp2: %v", err)
	}
	if string(wire2) != `{"decision":{"applyNetworkPolicyAmendment":{"id":9007199254740992,"limit":1}}}` {
		t.Fatalf("wire2 = %s", wire2)
	}

	// Standard text option still works unchanged.
	respText, err := buildDialogResponse(dlg, []byte(`{"decision":"accept"}`))
	if err != nil {
		t.Fatalf("buildDialogResponse(accept): %v", err)
	}
	wireText, _ := json.Marshal(respText)
	if string(wireText) != `{"decision":"accept"}` {
		t.Fatalf("wireText = %s, want {\"decision\":\"accept\"}", wireText)
	}
}

func TestCodexApprovalExactNumericDuplicateAndMismatch(t *testing.T) {
	// Mismatch: 1.0 offered, 1 sent -> ErrBadRequest.
	mismatchDlg := pendingDialog{
		method: "item/commandExecution/requestApproval",
		params: json.RawMessage(`{
			"availableDecisions":[
				"accept",
				{"applyNetworkPolicyAmendment":{"limit":1.0}}
			]
		}`),
	}
	if _, err := buildDialogResponse(mismatchDlg, []byte(`{"decision":{"applyNetworkPolicyAmendment":{"limit":1}}}`)); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("mismatch: expected ErrBadRequest, got %v", err)
	}

	// Duplicate exact policy object in availableDecisions -> ErrBadRequest.
	dupDlg := pendingDialog{
		method: "item/commandExecution/requestApproval",
		params: json.RawMessage(`{
			"availableDecisions":[
				{"applyNetworkPolicyAmendment":{"limit":1.0}},
				{"applyNetworkPolicyAmendment":{"limit":1.0}}
			]
		}`),
	}
	if _, err := buildDialogResponse(dupDlg, []byte(`{"decision":{"applyNetworkPolicyAmendment":{"limit":1.0}}}`)); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("duplicate: expected ErrBadRequest, got %v", err)
	}

	// Unknown numeric object is never treated as an allowed policy decision.
	unknownDlg := pendingDialog{
		method: "item/commandExecution/requestApproval",
		params: json.RawMessage(`{"availableDecisions":[{"customPolicy":{"limit":1.0}}]}`),
	}
	if _, err := buildDialogResponse(unknownDlg, []byte(`{"decision":{"customPolicy":{"limit":1.0}}}`)); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("unknown policy: expected ErrBadRequest, got %v", err)
	}
}

func TestUnsupportedApprovalDoesNotEnterOffer(t *testing.T) {
	params := json.RawMessage(`{"availableDecisions":[{"customPolicy":{"limit":1.0}},"decline"]}`)
	s := &Session{}
	_, schema, payload := s.buildApprovalDialog(params, true, "")
	if strings.Contains(string(schema), "customPolicy") || strings.Contains(string(payload), "customPolicy") {
		t.Fatalf("unwritable option remains selectable: schema=%s payload=%s", schema, payload)
	}
	if !strings.Contains(string(schema), `"decline"`) || !strings.Contains(string(payload), `"decline"`) {
		t.Fatalf("valid alternative was lost: schema=%s payload=%s", schema, payload)
	}
}
