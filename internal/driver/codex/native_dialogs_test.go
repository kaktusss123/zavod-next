package codex_test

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
)

func TestNativeDialogWireResponses(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "codex-stdin.jsonl")
	driver := fakeDriver("native_dialogs", map[string]string{"ZAVOD_CODEX_LOG_FILE": path})
	sink := newRecordingSink()
	session, err := driver.Start(ctx, domain.LaunchSpec{SessionID: "native-dialogs", WorkspaceDir: dir}, nil, sink)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close(ctx) }()
	if result := session.SendInput(ctx, domain.TurnInput{Text: "Choose a project"}, domain.DeliveryGuard{}); result.State != domain.DeliveryStateDelivered {
		t.Fatalf("send input: %+v", result)
	}

	refused := map[string]string{
		"unsupported-form": `"result":{"action":"decline"}`,
		"unsupported-url":  `"result":{"action":"decline"}`,
		"dynamic-tool":     `"error":{"code":-32601,"message":"Method not found"}`,
		"auth-refresh":     `"error":{"code":-32601,"message":"Method not found"}`,
		"attestation":      `"error":{"code":-32601,"message":"Method not found"}`,
		"current-time":     `"error":{"code":-32601,"message":"Method not found"}`,
	}
	waitForNativeResponses(t, path, refused)

	sink.mu.Lock()
	dialogs := append([]domain.Dialog(nil), sink.dialogs...)
	sink.mu.Unlock()
	if len(dialogs) != 7 {
		t.Fatalf("expected seven supported dialogs, got %+v", dialogs)
	}

	choices := []string{
		`["accept","acceptForSession","decline","cancel"]`,
		`["cancel","accept"]`,
		`[]`,
	}
	for i, want := range choices {
		var params map[string]json.RawMessage
		if err := json.Unmarshal(dialogs[i].PayloadJSON, &params); err != nil || string(params["availableDecisions"]) != want {
			t.Fatalf("dialog %d expected choices %s, got %s (%v)", i, want, dialogs[i].PayloadJSON, err)
		}
	}
	for i, bad := range map[int][]string{
		0: {`{"decision":{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["git","status"]}}}`},
		1: {`{"decision":"acceptForSession"}`, `{"decision":"decline"}`},
		2: {`{"decision":"accept"}`, `{"decision":"cancel"}`},
		3: {`{"decision":"accept"}`, `{"action":"accept"}`, `{"action":"accept","content":{"name":1}}`, `{"action":"accept","content":{"name":"Docs","extra":true}}`},
		4: {`{"action":"decline","content":{"name":"Docs"}}`},
		6: {`{"action":"accept","content":{"name":"Docs"}}`},
	} {
		for _, answer := range bad {
			result := session.RespondDialog(ctx, dialogs[i].RequestID, []byte(answer), domain.DeliveryGuard{})
			if result.State != domain.DeliveryStateNotSent || !errors.Is(result.Err, domain.ErrBadRequest) {
				t.Fatalf("dialog %d with answer %s: %+v", i, answer, result)
			}
		}
	}

	answers := []struct {
		index int
		rpcID string
		body  string
	}{
		{0, "command-default", `{"decision":"acceptForSession"}`},
		{1, "command-restricted", `{"decision":"cancel"}`},
		{3, "form", `{"action":"accept","content":{"name":"Docs"}}`},
		{4, "decline", `{"action":"decline"}`},
		{5, "cancel", `{"action":"cancel"}`},
		{6, "url", `{"action":"accept"}`},
	}
	expected := make(map[string]string, len(answers))
	for _, answer := range answers {
		if answer.index >= 3 && dialogs[answer.index].Kind != domain.DialogKindMCPElicitation {
			t.Fatalf("expected MCP dialog, got %+v", dialogs[answer.index])
		}
		if result := session.RespondDialog(ctx, dialogs[answer.index].RequestID, []byte(answer.body), domain.DeliveryGuard{}); result.State != domain.DeliveryStateDelivered {
			t.Fatalf("send %s: %+v", answer.rpcID, result)
		}
		expected[answer.rpcID] = `"result":` + answer.body
	}
	waitForNativeResponses(t, path, expected)
}

func waitForNativeResponses(t *testing.T, path string, expected map[string]string) {
	t.Helper()
	waitUntil(t, 3*time.Second, func() bool {
		raw, _ := os.ReadFile(path)
		for id, result := range expected {
			if !strings.Contains(string(raw), `"id":"`+id+`",`+result) {
				return false
			}
		}
		return true
	})
}
