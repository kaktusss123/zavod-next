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
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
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

func TestDuplicateActiveDialogIDAbortsWithoutWireResponse(t *testing.T) {
	for _, tc := range []struct {
		name           string
		prompt         string
		raceBeforeSend bool
	}{
		{"conflicting_command_during_before_write", "command", true},
		{"conflicting_unknown_method", "unknown", false},
		{"conflicting_secret_question", "secret", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			logPath := filepath.Join(dir, "codex-stdin.jsonl")
			env := map[string]string{"ZAVOD_CODEX_LOG_FILE": logPath}
			releasePath := ""
			if tc.raceBeforeSend {
				releasePath = filepath.Join(dir, "release-dup")
				env["ZAVOD_CODEX_RELEASE_FILE"] = releasePath
			}
			sink := newRecordingSink()
			sess, err := fakeDriver("duplicate_active_dialog_id", env).Start(ctx, domain.LaunchSpec{
				SessionID: "dup-" + tc.name, LaunchAttemptID: 1, WorkspaceDir: dir,
			}, nil, sink)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sess.Close(ctx) }()

			if out := sess.SendInput(ctx, domain.TurnInput{Text: tc.prompt}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
				t.Fatalf("send input: %+v", out)
			}
			waitUntil(t, 3*time.Second, func() bool {
				sink.mu.Lock()
				defer sink.mu.Unlock()
				return len(sink.dialogs) >= 1
			})
			sink.mu.Lock()
			firstID := sink.dialogs[0].RequestID
			sink.mu.Unlock()

			if tc.raceBeforeSend {
				out := sess.RespondDialog(ctx, firstID, []byte(`{"decision":"accept"}`), domain.DeliveryGuard{
					BeforeWrite: func() error {
						if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
							t.Fatal(err)
						}
						waitUntil(t, 3*time.Second, func() bool {
							sink.mu.Lock()
							defer sink.mu.Unlock()
							return len(sink.canceledDialogs) == 1 && sink.canceledDialogs[0] == firstID
						})
						return nil
					},
				})
				// Duplicate-ID abort both clears pendingDialogs and triggers background
				// transport close; close can beat WithWriteAttempt after BeforeWrite returns.
				validErr := (out.ErrorCode == "dialog_not_found" && errors.Is(out.Err, domain.ErrNotFound)) ||
					(out.ErrorCode == "transport_closed" && errors.Is(out.Err, transport.ErrTransportClosed))
				if out.State != domain.DeliveryStateNotSent || !validErr {
					t.Fatalf("raced RespondDialog = %+v, want NotSent with dialog_not_found or transport_closed", out)
				}
			}

			waitUntil(t, 3*time.Second, func() bool {
				sink.mu.Lock()
				defer sink.mu.Unlock()
				return sink.exitCalled && len(sink.canceledDialogs) == 1
			})
			sink.mu.Lock()
			openedCount, canceled, exitErr := len(sink.dialogs), append([]string(nil), sink.canceledDialogs...), sink.exitErr
			sink.mu.Unlock()
			if openedCount != 1 || len(canceled) != 1 || canceled[0] != firstID || exitErr == nil || strings.Contains(exitErr.Error(), "401") {
				t.Fatalf("unexpected abort state: opened=%d canceled=%v exitErr=%v", openedCount, canceled, exitErr)
			}
			if late := sess.RespondDialog(ctx, firstID, []byte(`{"decision":"accept"}`), domain.DeliveryGuard{}); late.State != domain.DeliveryStateNotSent {
				t.Fatalf("late RespondDialog = %+v, want NotSent", late)
			}
			raw, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), `"id":401`) {
				t.Fatalf("wire log must not contain any response for conflicting id 401:\n%s", raw)
			}
		})
	}
}

func TestReusedDialogIDAfterFullResponseSucceeds(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "codex-stdin.jsonl")
	sink := newRecordingSink()
	sess, err := fakeDriver("reuse_dialog_id", map[string]string{"ZAVOD_CODEX_LOG_FILE": logPath}).Start(ctx, domain.LaunchSpec{
		SessionID: "reuse-id", LaunchAttemptID: 1, WorkspaceDir: dir,
	}, nil, sink)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close(ctx) }()

	if out := sess.SendInput(ctx, domain.TurnInput{Text: "reuse"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("send input: %+v", out)
	}
	waitUntil(t, 3*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return len(sink.dialogs) == 1
	})
	sink.mu.Lock()
	firstID := sink.dialogs[0].RequestID
	sink.mu.Unlock()

	if out := sess.RespondDialog(ctx, firstID, []byte(`{"decision":"accept"}`), domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("first RespondDialog: %+v", out)
	}
	waitUntil(t, 3*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return len(sink.dialogs) == 2
	})
	sink.mu.Lock()
	secondID := sink.dialogs[1].RequestID
	exitCalled := sink.exitCalled
	sink.mu.Unlock()
	if secondID == firstID || exitCalled {
		t.Fatalf("unexpected reused dialog state: first=%q second=%q exitCalled=%v", firstID, secondID, exitCalled)
	}
	if out := sess.RespondDialog(ctx, secondID, []byte(`{"decision":"decline"}`), domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("second RespondDialog: %+v", out)
	}
	waitUntil(t, 3*time.Second, func() bool {
		raw, _ := os.ReadFile(logPath)
		s := string(raw)
		return strings.Contains(s, `"id":402,"result":{"decision":"accept"}`) &&
			strings.Contains(s, `"id":402,"result":{"decision":"decline"}`)
	})
}
