package agy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/drivertest"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

func TestMain(m *testing.M) {
	transport.MaybeRunWatchdog()
	os.Exit(m.Run())
}

type fakeFrame struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
}

const fakeMeta = `{
	"sessionId":"native-1",
	"configOptions":[
		{"id":"model","currentValue":"flash","options":[{"value":"flash","name":"Flash"},{"options":[{"value":"pro","name":"Pro"}]}]},
		{"id":"thought_level","currentValue":"low","options":[{"value":"low"},{"value":"off"}]},
		{"id":"mode","currentValue":"default","options":[{"value":"auto"}]},
		{"id":"other","currentValue":false}
	],
	"models":{"currentModelId":"flash-low","availableModels":[
		{"modelId":"flash-high"},{"modelId":"flash-low"},{"modelId":"pro-high"},{"modelId":"pro-medium"}]},
	"modes":{"currentModeId":"default","availableModes":[{"id":"default"},{"id":"accept-edits"},{"id":"auto"},{"id":"plan"}]}
}`

func TestACPHelper(t *testing.T) {
	mode := os.Getenv("AGY_FAKE_MODE")
	if mode == "" {
		return
	}
	if code := runACPHelper(t, mode); code != 0 {
		os.Exit(code)
	}
}

func runACPHelper(t *testing.T, mode string) int {
	t.Helper()
	out := json.NewEncoder(os.Stdout)
	var argv []string
	if sep := slices.Index(os.Args, "--"); sep >= 0 {
		argv = os.Args[sep+1:]
	}
	argvJSON, err := json.Marshal(argv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("AGY_FAKE_LOG")+".args", argvJSON, 0600); err != nil {
		t.Fatal(err)
	}
	log, err := os.OpenFile(os.Getenv("AGY_FAKE_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	var outMu sync.Mutex
	write := func(frame map[string]any) {
		t.Helper()
		frame["jsonrpc"] = "2.0"
		outMu.Lock()
		defer outMu.Unlock()
		if err := out.Encode(frame); err != nil {
			t.Fatal(err)
		}
	}
	reply := func(id json.RawMessage, result any) {
		write(map[string]any{"id": id, "result": result})
	}
	fail := func(id json.RawMessage, code int, message string) {
		write(map[string]any{"id": id, "error": map[string]any{"code": code, "message": message}})
	}
	update := func(fields map[string]any) {
		write(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": "native-1", "update": fields}})
	}
	chunk := func(kind, text string) {
		update(map[string]any{"sessionUpdate": kind, "content": map[string]string{"type": "text", "text": text}})
	}
	var outstanding json.RawMessage
	var steers []json.RawMessage
	var reuseSecondPending bool
	var lateReusePending bool
	var stopSecretPermPending bool
	var latePending map[string]bool
	curModel, curThought, curMode := "flash", "low", "default"
	deferredConfigMode := ""
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 4096), transport.DefaultMaxWriteFrameBytes)
	for sc.Scan() {
		if _, err := log.Write(append(slices.Clone(sc.Bytes()), '\n')); err != nil {
			t.Fatal(err)
		}
		var inbound fakeFrame
		if err := json.Unmarshal(sc.Bytes(), &inbound); err != nil {
			t.Fatal(err)
		}
		switch inbound.Method {
		case "initialize":
			if mode == "slow" {
				time.Sleep(100 * time.Millisecond)
			}
			if strings.HasPrefix(mode, "status-") {
				reply(inbound.ID, json.RawMessage(`{"protocolVersion":1,"agentCapabilities":{"auth":{"status":{}}}}`))
			} else {
				reply(inbound.ID, map[string]int{"protocolVersion": 1})
			}
		case "auth/status":
			reply(inbound.ID, map[string]string{"state": strings.TrimPrefix(mode, "status-")})
		case "session/new":
			switch mode {
			case "default-only":
				reply(inbound.ID, json.RawMessage(`{"sessionId":"native-1","modes":{"currentModeId":"plan","availableModes":[{"id":"default"},{"id":"plan"}]}}`))
			case "config-only", "config-conflict", "mode-conflict":
				reply(inbound.ID, json.RawMessage(`{"sessionId":"native-1","configOptions":[{"id":"access","category":"mode","currentValue":"plan","options":[{"value":"auto"}]}]}`))
			case "auth":
				fail(inbound.ID, -32000, "Authentication required")
			case "control-file":
				state, _ := os.ReadFile(os.Getenv("AGY_CONTROL_FILE"))
				switch strings.TrimSpace(string(state)) {
				case "fail":
					fail(inbound.ID, -32000, "temporary outage")
				case "empty":
					reply(inbound.ID, json.RawMessage(`{"sessionId":"native-1"}`))
				case "updated":
					reply(inbound.ID, json.RawMessage(`{
						"sessionId":"native-2",
						"configOptions":[
							{"id":"model","currentValue":"pro","options":[{"value":"pro","name":"Pro"}]},
							{"id":"thought_level","currentValue":"high","options":[{"value":"high"}]},
							{"id":"mode","currentValue":"auto","options":[{"value":"auto"}]}
						],
						"modes":{"currentModeId":"auto","availableModes":[{"id":"auto"},{"id":"plan"}]}
					}`))
				default:
					reply(inbound.ID, json.RawMessage(fakeMeta))
				}
			default:
				reply(inbound.ID, json.RawMessage(fakeMeta))
				if mode == "stalled-stdin" {
					time.Sleep(10 * time.Second)
				}
			}
		case "session/load":
			var params sessionOpenParams
			if err := json.Unmarshal(inbound.Params, &params); err != nil {
				t.Fatal(err)
			}
			if params.SessionID != "native-1" {
				fail(inbound.ID, -32002, "Session not found: "+params.SessionID)
			} else {
				chunk("agent_message_chunk", "replayed text")
				update(map[string]any{
					"sessionUpdate": "config_option_update",
					"configOptions": []map[string]string{{"id": "model", "currentValue": "replayed-model"}},
				})
				reply(inbound.ID, struct{}{})
			}
		case "session/set_config_option":
			switch mode {
			case "config-conflict":
				reply(inbound.ID, json.RawMessage(`{"configOptions":[{"id":"access","category":"mode","currentValue":"plan"}]}`))
			case "mode-conflict":
				reply(inbound.ID, json.RawMessage(`{"modes":{"currentModeId":"plan"}}`))
			case "confirmed-options":
				var params struct {
					ConfigID string `json:"configId"`
					Value    string `json:"value"`
				}
				if err := json.Unmarshal(inbound.Params, &params); err != nil {
					t.Fatal(err)
				}
				if params.Value == "rejected-model" {
					fail(inbound.ID, -32602, "Unsupported model")
					continue
				}
				switch params.ConfigID {
				case "model":
					curModel, curThought = params.Value, "low"
				case "thought_level":
					curThought = params.Value
				case "mode":
					curMode = params.Value
				}
				reply(inbound.ID, map[string]any{"configOptions": []map[string]string{
					{"id": "model", "currentValue": curModel},
					{"id": "thought_level", "currentValue": curThought},
					{"id": "mode", "currentValue": curMode},
				}})
			case "belated-thought-config":
				deferredConfigMode = curMode
				reply(inbound.ID, struct{}{})
			default:
				reply(inbound.ID, struct{}{})
			}
		case "session/set_mode", "session/close":
			if mode == "reject-plan" && strings.Contains(string(inbound.Params), `"modeId":"plan"`) {
				fail(inbound.ID, -32602, "Rejected mode")
				continue
			}
			if inbound.Method == "session/set_mode" && mode == "belated-thought-config" {
				var params struct {
					ModeID string `json:"modeId"`
				}
				if err := json.Unmarshal(inbound.Params, &params); err != nil {
					t.Fatal(err)
				}
				if deferredConfigMode != "" {
					update(map[string]any{
						"sessionUpdate": "config_option_update",
						"configOptions": []map[string]any{{"id": "mode", "currentValue": deferredConfigMode}},
					})
					deferredConfigMode = ""
				}
				curMode = params.ModeID
				update(map[string]any{"sessionUpdate": "current_mode_update", "currentModeId": curMode})
				reply(inbound.ID, struct{}{})
				update(map[string]any{
					"sessionUpdate": "config_option_update",
					"configOptions": []map[string]any{{"id": "mode", "currentValue": curMode}},
				})
				continue
			}
			reply(inbound.ID, struct{}{})
		case "session/prompt":
			var params promptParams
			if err := json.Unmarshal(inbound.Params, &params); err != nil || len(params.Prompt) == 0 {
				t.Fatalf("invalid prompt: %s (%v)", inbound.Params, err)
			}
			switch params.Prompt[0].Text {
			case "steer-primary":
				outstanding = inbound.ID
				chunk("agent_message_chunk", "Primary accepted")
			case "steer-hold", "steer-settle-primary":
				if outstanding == nil || len(steers) != 0 {
					t.Fatal("expected a steer over the primary prompt")
				}
				steers = append(steers, inbound.ID)
				if params.Prompt[0].Text == "steer-settle-primary" {
					reply(outstanding, map[string]any{"stopReason": "end_turn", "usage": map[string]int{"inputTokens": 21}})
					outstanding = nil
				}
				chunk("agent_thought_chunk", "Steer accepted")
			case "steer-followup":
				steers = append(steers, inbound.ID)
				chunk("agent_thought_chunk", "Followup accepted")
			case "steer-settle-previous":
				if len(steers) == 0 {
					t.Fatal("expected an active steer before steer-settle-previous")
				}
				prev := steers[0]
				steers = append(steers[1:], inbound.ID)
				reply(prev, map[string]any{"stopReason": "end_turn", "usage": map[string]int{"outputTokens": 5}})
				chunk("agent_thought_chunk", "Followup handoff")
			case "steer-settle-self":
				reply(inbound.ID, map[string]any{"stopReason": "end_turn", "usage": map[string]int{"outputTokens": 5}})
			case "steer-reject-waiting-dialog":
				fail(inbound.ID, -32603, "Can't add this prompt to session native-1: the running prompt is waiting for a permission or question answer; answer it or send session/cancel, then send this prompt again")
			case "steer-reject-wrong-session":
				fail(inbound.ID, -32603, "Can't add this prompt to session other-session: the running prompt is waiting for a permission or question answer; answer it or send session/cancel, then send this prompt again")
			case "steer-internal-error":
				fail(inbound.ID, -32603, "Internal error")
			case "steer-rpc-error":
				fail(inbound.ID, -32000, "continuation failed")
			case "steer-permission-then-settle":
				if outstanding == nil {
					t.Fatal("expected primary prompt before steer-permission-then-settle")
				}
				steers = append(steers, inbound.ID)
				reply(outstanding, map[string]any{"stopReason": "end_turn", "usage": map[string]int{"inputTokens": 21}})
				outstanding = nil
				write(map[string]any{"id": "p-steer", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1", "toolCall": map[string]string{"title": "Run steered command"},
					"options": []map[string]any{
						{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
						{"optionId": "option-B", "name": "Deny once", "kind": "reject_once"},
					},
				}})
			case "hold-silent", "/compact ":
				outstanding = inbound.ID
			case "permission-delayed":
				outstanding = inbound.ID
				chunk("agent_message_chunk", "Waiting before permission")
			case "hold":
				outstanding = inbound.ID
				chunk("agent_thought_chunk", "Thinking")
				update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "call", "status": "in_progress", "_meta": map[string]string{"toolName": "run_command"}})
				update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "call", "status": "completed", "rawOutput": map[string]string{"stdout": strings.Repeat("x", maxToolOutputBytes+1)}})
				chunk("agent_message_chunk", "Answer")
				update(map[string]any{"sessionUpdate": "usage_update", "used": 16384, "size": 32768, "usage": map[string]int{"inputTokens": 21, "cachedReadTokens": 4}})
			case "permission-duplicate-id", "permission-duplicate-unknown":
				outstanding = inbound.ID
				opts := []map[string]any{
					{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
					{"optionId": "option-B", "name": "Deny once", "kind": "reject_once"},
				}
				write(map[string]any{"id": "dup-1", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1", "toolCall": map[string]string{"title": "First command"}, "options": opts,
				}})
				if params.Prompt[0].Text == "permission-duplicate-unknown" {
					write(map[string]any{"id": "dup-1", "method": "fs/read_text_file", "params": map[string]any{}})
				} else {
					write(map[string]any{"id": "dup-1", "method": permissionMethod, "params": map[string]any{
						"sessionId": "native-1", "toolCall": map[string]string{"title": "Second command"}, "options": opts,
					}})
				}
			case "schedule-permission-only":
				outstanding = inbound.ID
				write(map[string]any{"id": "schedule-permission", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1",
					"toolCall": map[string]any{
						"toolCallId": "schedule-call", "name": "call_mcp_tool", "kind": "execute",
						"rawInput": map[string]any{"ServerName": "zavod", "ToolName": "zavod_schedules", "Arguments": map[string]any{}},
					},
					"options": []map[string]any{{"optionId": "allow", "name": "Allow once", "kind": "allow_once"}},
				}})
			case "permission-reuse-id":
				outstanding = inbound.ID
				reuseSecondPending = true
				write(map[string]any{"id": "reuse-1", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1", "toolCall": map[string]string{"title": "First reused"},
					"options": []map[string]any{
						{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
						{"optionId": "option-B", "name": "Deny once", "kind": "reject_once"},
					},
				}})
			case "permission-persistent-only":
				outstanding = inbound.ID
				write(map[string]any{"id": "p-always-only", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1", "toolCall": map[string]string{"title": "Run a command"},
					"options": []map[string]any{
						{"optionId": "option-forever", "name": "Always allow", "kind": "allow_always"},
						{"optionId": "option-never", "name": "Always deny", "kind": "reject_always"},
					},
				}})
			case "secret-flow":
				outstanding = inbound.ID
				const sentinel = "SYNTHETIC_SECRET_MARKER_9F8E7D"
				update(map[string]any{
					"sessionUpdate": "tool_call", "toolCallId": "tc-secret-tool", "status": "in_progress",
					"title":    "Run " + sentinel,
					"rawInput": map[string]any{"isSecret": true, "value": sentinel},
				})
				update(map[string]any{
					"sessionUpdate": "tool_call_update", "toolCallId": "tc-secret-tool", "status": "completed",
					"rawInput":  map[string]any{"value": sentinel},
					"rawOutput": map[string]any{"stdout": sentinel},
				})
				write(map[string]any{"id": "secret-tool-perm", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1",
					"toolCall": map[string]any{
						"toolCallId": "tc-secret-tool",
						"title":      "Unmarked perm for secret tool " + sentinel,
						"rawInput":   map[string]any{"value": sentinel},
					},
					"options": []map[string]any{
						{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
					},
				}})
			case "secret-late-pending":
				outstanding = inbound.ID
				latePending = map[string]bool{`"late-perm-1"`: true, `"neighbor-perm-1"`: true}
				opts := []map[string]any{
					{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
					{"optionId": "option-B", "name": "Deny once", "kind": "reject_once"},
				}
				write(map[string]any{"id": "late-perm-1", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1",
					"toolCall":  map[string]any{"toolCallId": "tc-late", "title": "Run unmarked command"},
					"options":   opts,
				}})
				write(map[string]any{"id": "neighbor-perm-1", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1",
					"toolCall":  map[string]any{"toolCallId": "tc-neighbor", "title": "Run neighbor command"},
					"options":   opts,
				}})
			case "secret-perm-after-cancel":
				outstanding = inbound.ID
				stopSecretPermPending = true
				update(map[string]any{
					"sessionUpdate": "tool_call", "toolCallId": "tc-stop-secret", "status": "in_progress",
					"title": "Run command", "_meta": map[string]string{"toolName": "run_command"},
					"rawInput": map[string]any{"cmd": "SYNTHETIC_STOP_SECRET_4F2E1D"},
				})
			case "permission", "permission-secret", "permission-missing-name", "permission-blank-name", "permission-wrong-name-type":
				outstanding = inbound.ID
				rawInput := map[string]any{"CommandLine": "git status"}
				option := map[string]any{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"}
				switch params.Prompt[0].Text {
				case "permission-secret":
					rawInput["isSecret"] = true
				case "permission-missing-name":
					delete(option, "name")
				case "permission-blank-name":
					option["name"] = " \t"
				case "permission-wrong-name-type":
					option["name"] = true
				}
				write(map[string]any{"id": "p1", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1", "toolCall": map[string]any{
						"toolCallId": "cmd", "title": "Run a command", "kind": "execute",
						"rawInput": rawInput,
					},
					"options": []map[string]any{
						option,
						{"optionId": "option-B", "name": "Deny once", "kind": "reject_once"},
						{"optionId": "option-forever", "name": "Always allow", "kind": "allow_always"},
					},
				}})
			case "elicitation", "elicitation-unsupported":
				outstanding = inbound.ID
				kind := "form"
				if params.Prompt[0].Text == "elicitation-unsupported" {
					kind = "url"
				}
				write(map[string]any{"id": 99, "method": elicitationMethod, "params": map[string]any{
					"sessionId": "native-1", "mode": kind, "message": "Choose a name",
					"requestedSchema": json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`),
				}})
			case "child":
				update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "invoke", "status": "in_progress", "_meta": map[string]string{"toolName": "invoke_subagent"}})
				update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "invoke", "status": "completed", "content": []map[string]any{
					{"type": "content", "content": map[string]string{"type": "text", "text": "Created the following subagent:\n{\"conversationId\":\"child-1\"}"}},
				}})
				chunk("agent_message_chunk", "Root stayed available")
				reply(inbound.ID, map[string]string{"stopReason": "end_turn"})
			case "exit":
				return 11
			case "error":
				fail(inbound.ID, -32000, "prompt rejected")
			case "oneshot-cancelled":
				reply(inbound.ID, map[string]string{"stopReason": "cancelled"})
			case "oneshot-perm":
				outstanding = inbound.ID
				write(map[string]any{"id": "oneshot-perm-1", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1",
					"toolCall":  map[string]string{"toolCallId": "tc-os", "title": "Read file"},
					"options": []map[string]any{
						{"optionId": "allow-1", "name": "Allow once", "kind": "allow_once"},
					},
				}})
			default:
				if strings.Contains(params.Prompt[0].Text, "ONESHOT_CHUNKS") {
					chunk("agent_thought_chunk", "thinking should be ignored")
					chunk("agent_message_chunk", "Add ")
					chunk("agent_message_chunk", "session title regen")
					reply(inbound.ID, map[string]string{"stopReason": "end_turn"})
					break
				}
				chunk("agent_message_chunk", "Done")
				reply(inbound.ID, map[string]any{"stopReason": "end_turn", "usage": map[string]int{"inputTokens": 15, "outputTokens": 6}})
			}
		case "session/cancel":
			if (outstanding == nil && len(steers) == 0) || len(inbound.ID) != 0 {
				t.Fatal("expected cancellation notification for active prompt")
			}
			if mode == "hold-cancel" {
				continue
			}
			if stopSecretPermPending {
				const sentinel = "SYNTHETIC_STOP_SECRET_4F2E1D"
				write(map[string]any{"id": "stop-secret-perm", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1",
					"toolCall": map[string]any{
						"toolCallId": "tc-stop-secret",
						"title":      "Secret after cancel " + sentinel,
						"rawInput":   map[string]any{"isSecret": true, "value": sentinel},
					},
					"options": []map[string]any{
						{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
					},
				}})
				continue
			}
			if outstanding != nil {
				reply(outstanding, map[string]any{"stopReason": "cancelled", "usage": map[string]int{"outputTokens": 9}})
				outstanding = nil
			}
			for _, id := range steers {
				reply(id, map[string]any{"stopReason": "cancelled"})
			}
			steers = nil
		case "test/open-permission":
			write(map[string]any{"id": "p-delayed", "method": permissionMethod, "params": map[string]any{
				"sessionId": "native-1", "toolCall": map[string]string{"title": "Run delayed command"},
				"options": []map[string]any{
					{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
					{"optionId": "option-B", "name": "Deny once", "kind": "reject_once"},
				},
			}})
		case "test/config-update":
			write(map[string]any{"method": "session/update", "params": inbound.Params})
		case "test/late-secret-update":
			const sentinel = "SYNTHETIC_LATE_SECRET_7A6B5C"
			for _, status := range []string{"in_progress", "failed"} {
				update(map[string]any{
					"sessionUpdate": "tool_call_update", "toolCallId": "tc-late", "status": status,
					"rawInput": map[string]any{"isSecret": true, "value": sentinel},
				})
			}
		case "test/late-secret-reuse":
			const sentinel = "SYNTHETIC_LATE_SECRET_7A6B5C"
			lateReusePending = true
			update(map[string]any{
				"sessionUpdate": "tool_call_update", "toolCallId": "tc-late", "status": "in_progress",
				"rawInput": map[string]any{"isSecret": true, "value": sentinel},
			})
		case "test/late-secret-dup":
			var p struct {
				MarkFile string `json:"markFile"`
				DupFile  string `json:"dupFile"`
			}
			if err := json.Unmarshal(inbound.Params, &p); err != nil {
				t.Fatal(err)
			}
			go func() {
				waitFile := func(path string) {
					deadline := time.Now().Add(5 * time.Second)
					for time.Now().Before(deadline) {
						if _, err := os.Stat(path); err == nil {
							return
						}
						time.Sleep(5 * time.Millisecond)
					}
				}
				waitFile(p.MarkFile)
				update(map[string]any{
					"sessionUpdate": "tool_call_update", "toolCallId": "tc-late", "status": "in_progress",
					"rawInput": map[string]any{"isSecret": true, "value": "SYNTHETIC_LATE_SECRET_7A6B5C"},
				})
				waitFile(p.DupFile)
				write(map[string]any{"id": "late-perm-1", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1",
					"toolCall":  map[string]any{"toolCallId": "tc-dup", "title": "Conflicting duplicate RPC ID"},
					"options": []map[string]any{
						{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
					},
				}})
			}()
		case "test/late-secret-perm":
			const sentinel = "SYNTHETIC_LATE_SECRET_7A6B5C"
			latePending[`"late-perm-2"`] = true
			write(map[string]any{"id": "late-perm-2", "method": permissionMethod, "params": map[string]any{
				"sessionId": "native-1",
				"toolCall": map[string]any{
					"toolCallId": "tc-late",
					"title":      "Late marked perm " + sentinel,
					"rawInput":   map[string]any{"isSecret": true, "value": sentinel},
				},
				"options": []map[string]any{
					{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
				},
			}})
		case "test/exit":
			return 11
		case "test/settle":
			if outstanding == nil && len(steers) == 0 {
				t.Fatal("expected a pending prompt")
			}
			switch {
			case outstanding != nil && len(steers) > 0:
				reply(outstanding, map[string]any{"stopReason": "cancelled"})
				outstanding = nil
				for _, id := range steers {
					reply(id, map[string]any{"stopReason": "cancelled", "usage": map[string]int{"outputTokens": 9}})
				}
				steers = nil
			case outstanding != nil:
				reply(outstanding, map[string]any{"stopReason": "end_turn", "usage": map[string]int{"inputTokens": 21}})
				outstanding = nil
			default:
				chunk("agent_message_chunk", "Response after primary settled")
				for _, id := range steers {
					reply(id, map[string]any{"stopReason": "end_turn", "usage": map[string]int{"outputTokens": 9}})
				}
				steers = nil
			}
		case "":
			if string(inbound.ID) == `"secret-tool-perm"` {
				const sentinel = "SYNTHETIC_SECRET_MARKER_9F8E7D"
				write(map[string]any{"id": "secret-perm", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1",
					"toolCall": map[string]any{
						"toolCallId": "tc-secret-perm",
						"title":      "Secret perm " + sentinel,
						"big":        json.RawMessage("1e400"),
						"args":       map[string]any{"items": []any{map[string]any{"is_secret": true, "value": sentinel}}},
					},
					"options": []map[string]any{
						{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
					},
				}})
				continue
			}
			if string(inbound.ID) == `"secret-perm"` {
				const sentinel = "SYNTHETIC_SECRET_MARKER_9F8E7D"
				update(map[string]any{
					"sessionUpdate": "tool_call_update", "toolCallId": "tc-secret-perm", "status": "failed",
					"title":     "Secret perm " + sentinel,
					"rawInput":  map[string]any{"value": sentinel},
					"rawOutput": map[string]any{"stderr": sentinel},
				})
				write(map[string]any{"id": "secret-perm-repeat", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1",
					"toolCall": map[string]any{
						"toolCallId": "tc-secret-perm",
						"title":      "Unmarked repeat perm " + sentinel,
					},
					"options": []map[string]any{
						{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
					},
				}})
				continue
			}
			if string(inbound.ID) == `"secret-perm-repeat"` {
				const sentinel = "SYNTHETIC_SECRET_MARKER_9F8E7D"
				write(map[string]any{"id": "secret-elicit", "method": elicitationMethod, "params": map[string]any{
					"sessionId": "native-1", "mode": "form", "message": "Secret " + sentinel,
					"requestedSchema": map[string]any{
						"type":       "object",
						"properties": map[string]any{"token": map[string]any{"type": "string", "isSecret": true}},
					},
				}})
				continue
			}
			if string(inbound.ID) == `"secret-elicit"` {
				update(map[string]any{
					"sessionUpdate": "tool_call", "toolCallId": "tc-normal", "status": "completed",
					"title": "Run echo ok", "_meta": map[string]string{"toolName": "run_command"},
					"rawOutput": map[string]any{"stdout": "ok"},
				})
				write(map[string]any{"id": "normal-perm", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1", "toolCall": map[string]string{"toolCallId": "tc-normal-perm", "title": "Run normal command"},
					"options": []map[string]any{
						{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
						{"optionId": "option-B", "name": "Deny once", "kind": "reject_once"},
					},
				}})
				continue
			}
			if latePending[string(inbound.ID)] {
				if string(inbound.ID) == `"late-perm-1"` && lateReusePending {
					lateReusePending = false
					write(map[string]any{"id": "late-perm-1", "method": permissionMethod, "params": map[string]any{
						"sessionId": "native-1",
						"toolCall":  map[string]any{"toolCallId": "tc-reused", "title": "Reused RPC ID after cancel"},
						"options": []map[string]any{
							{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
							{"optionId": "option-B", "name": "Deny once", "kind": "reject_once"},
						},
					}})
					continue
				}
				delete(latePending, string(inbound.ID))
				if len(latePending) == 0 && outstanding != nil {
					reply(outstanding, map[string]string{"stopReason": "end_turn"})
					outstanding = nil
				}
				continue
			}
			if string(inbound.ID) == `"nil-turn-perm"` {
				continue
			}
			if stopSecretPermPending && string(inbound.ID) == `"stop-secret-perm"` {
				stopSecretPermPending = false
				if outstanding != nil {
					reply(outstanding, map[string]any{"stopReason": "cancelled"})
					outstanding = nil
				}
				continue
			}
			if string(inbound.ID) == `"schedule-permission"` {
				update(map[string]any{
					"sessionUpdate": "tool_call_update", "toolCallId": "schedule-call", "status": "completed",
					"rawOutput": map[string]string{"text": "Schedule information"},
				})
			}
			if reuseSecondPending {
				reuseSecondPending = false
				write(map[string]any{"id": "reuse-1", "method": permissionMethod, "params": map[string]any{
					"sessionId": "native-1", "toolCall": map[string]string{"title": "Second reused"},
					"options": []map[string]any{
						{"optionId": "option-A", "name": "Allow once", "kind": "allow_once"},
						{"optionId": "option-B", "name": "Deny once", "kind": "reject_once"},
					},
				}})
				continue
			}
			switch {
			case outstanding != nil:
				chunk("agent_message_chunk", string(inbound.Result))
				reply(outstanding, map[string]string{"stopReason": "end_turn"})
				outstanding = nil
			case len(steers) > 0:
				chunk("agent_message_chunk", string(inbound.Result))
				reply(steers[0], map[string]any{"stopReason": "end_turn", "usage": map[string]int{"outputTokens": 9}})
				steers = steers[1:]
			default:
				t.Fatal("unexpected response to inactive request")
			}
		default:
			t.Fatalf("unexpected method %q", inbound.Method)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return 0
}

func fakeConfig(t *testing.T, mode string) (Config, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "agy")
	log := filepath.Join(dir, "frames.jsonl")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nAGY_FAKE_MODE=" + drivertest.ShellQuote(mode) + " AGY_FAKE_LOG=" + drivertest.ShellQuote(log) +
		" exec " + drivertest.ShellQuote(exe) + " -test.run=^TestACPHelper$ -- \"$@\"\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return Config{BinaryPath: path, AppDataDir: dir, CloseGrace: 25 * time.Millisecond, ModelListTimeout: 3 * time.Second}, log
}

func readFrames(t *testing.T, log string) []fakeFrame {
	t.Helper()
	f, err := os.Open(log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	decoder := json.NewDecoder(f)
	var frames []fakeFrame
	for {
		var frame fakeFrame
		if err := decoder.Decode(&frame); errors.Is(err, io.EOF) {
			return frames
		} else if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, frame)
	}
}

func wantMethods(t *testing.T, log string, expected ...string) []fakeFrame {
	t.Helper()
	frames := readFrames(t, log)
	var methods []string
	for _, frame := range frames {
		methods = append(methods, frame.Method)
	}
	if !slices.Equal(methods, expected) {
		t.Fatalf("methods %v, want %v", methods, expected)
	}
	return frames
}

func wantACPArgs(t *testing.T, log string, expected ...string) {
	t.Helper()
	raw, err := os.ReadFile(log + ".args")
	if err != nil {
		t.Fatal(err)
	}
	var args []string
	if err := json.Unmarshal(raw, &args); err != nil || !slices.Equal(args, expected) {
		t.Fatalf("ACP args %v, want %v (%v)", args, expected, err)
	}
}

func checkCatalog(t *testing.T, d *Driver) {
	t.Helper()
	caps, err := d.Capabilities(t.Context())
	want := []domain.ModelInfo{
		{ID: "flash", DisplayName: "Flash", ThinkingLevels: []string{"off", "low"}},
		{ID: "pro", DisplayName: "Pro", ThinkingLevels: []string{"medium", "high"}},
	}
	if err != nil || !reflect.DeepEqual(caps.Models, want) ||
		!slices.Equal(caps.PermissionModes, []string{"default", "accept-edits", "auto", "plan", "zavod-auto-approve"}) ||
		caps.DefaultModelID != "flash" || caps.DefaultThinkingLevel != "low" || caps.DefaultPermissionMode != "default" ||
		!caps.SupportsNativeResume || !caps.SupportsThinking || !caps.SupportsSubagents || !caps.SupportsSteer ||
		caps.DialogAnswerMode != domain.DialogAckModeWrittenToStdin {
		t.Fatalf("unexpected capabilities %+v (%v)", caps, err)
	}
	// The driver keeps independent cached slices.
	caps.Models[0].ThinkingLevels[0] = "mutated"
	caps.PermissionModes[0] = "mutated"
}

func TestCapabilitiesConcurrentCache(t *testing.T) {
	cfg, log := fakeConfig(t, "slow")
	driver := New(cfg)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			caps, err := driver.Capabilities(t.Context())
			if err != nil || len(caps.Models) != 2 {
				t.Errorf("unexpected capabilities %+v (%v)", caps, err)
			}
		})
	}
	wg.Wait()
	checkCatalog(t, driver)
	checkCatalog(t, driver)
	frames := wantMethods(t, log, "initialize", "session/new", "session/close")
	wantACPArgs(t, log, "acp")
	var init map[string]any
	if err := json.Unmarshal(frames[0].Params, &init); err != nil {
		t.Fatal(err)
	}
	expected := map[string]any{
		"fs": map[string]any{"readTextFile": false, "writeTextFile": false}, "terminal": false,
		"elicitation": map[string]any{"form": map[string]any{}},
	}
	if init["protocolVersion"] != float64(1) || !reflect.DeepEqual(init["clientCapabilities"], expected) {
		t.Fatalf("unexpected handshake: %+v", init)
	}
	var fresh sessionOpenParams
	if err := json.Unmarshal(frames[1].Params, &fresh); err != nil || fresh.Cwd == "" || fresh.MCPServers == nil || len(fresh.MCPServers) != 0 {
		t.Fatalf("unexpected probe session params %+v (%v)", fresh, err)
	}
	if _, err := os.Stat(fresh.Cwd); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("probe directory not removed: %v", err)
	}
	if _, err := driver.RefreshCapabilities(t.Context()); err != nil {
		t.Fatalf("RefreshCapabilities: %v", err)
	}
	wantMethods(t, log, "initialize", "session/new", "session/close", "initialize", "session/new", "session/close")
}

func TestCapabilitiesAuthStatus(t *testing.T) {
	for _, tc := range []struct{ state, want string }{
		{"authenticated", domain.HarnessReady}, {"unauthenticated", domain.HarnessAuthRequired},
		{"unknown", domain.HarnessReady}, {"not_required", domain.HarnessReady},
		{"legacy", domain.HarnessReady},
	} {
		t.Run(tc.state, func(t *testing.T) {
			mode := "legacy"
			methods := []string{"initialize"}
			if tc.state != "legacy" {
				methods = append(methods, "auth/status")
				mode = "status-" + tc.state
			}
			cfg, log := fakeConfig(t, mode)
			caps, err := New(cfg).Capabilities(t.Context())
			if err != nil || caps.Availability != tc.want {
				t.Fatalf("availability = %q, want %q (err=%v)", caps.Availability, tc.want, err)
			}
			if tc.want != domain.HarnessAuthRequired {
				methods = append(methods, "session/new", "session/close")
			}
			wantMethods(t, log, methods...)
		})
	}
}

func TestCapabilitiesFallbackAndCooldown(t *testing.T) {
	t.Run("auth", func(t *testing.T) {
		cfg, log := fakeConfig(t, "auth")
		d := New(cfg)
		defer d.Close()
		for range 2 {
			caps, err := d.Capabilities(t.Context())
			if err != nil || caps.Availability != domain.HarnessAuthRequired ||
				len(caps.Models) != 0 || len(caps.PermissionModes) != 0 || len(caps.PermissionModeKinds) != 0 {
				t.Fatalf("unexpected fallback %+v (%v)", caps, err)
			}
		}
		wantMethods(t, log, "initialize", "session/new")
		_, _ = d.RefreshCapabilities(t.Context())
		wantMethods(t, log, "initialize", "session/new", "initialize", "session/new")
		_, err := d.Start(t.Context(), domain.LaunchSpec{WorkspaceDir: t.TempDir()}, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "Authentication required") {
			t.Fatalf("launch must surface auth error: %v", err)
		}
	})
	t.Run("live session open refreshes cached auth failure and updates ready catalog when modes or models change", func(t *testing.T) {
		controlFile := filepath.Join(t.TempDir(), "state")
		if err := os.WriteFile(controlFile, []byte("fail"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, _ := fakeConfig(t, "control-file")
		cfg.ExtraEnv = map[string]string{"AGY_CONTROL_FILE": controlFile}
		cfg.ModelListFailureCooldown = time.Hour
		d := New(cfg)
		defer d.Close()

		changes := 0
		d.SetCapabilitiesObserver(func() { changes++ })

		// Seed a cached auth_required failure via a real failed probe.
		before, err := d.Capabilities(t.Context())
		if err != nil || before.Availability != domain.HarnessAuthRequired || len(before.Models) != 0 || len(before.PermissionModes) != 0 {
			t.Fatalf("before open = (%+v, %v), want auth_required + empty models/modes", before, err)
		}

		// Flip fake CLI to healthy and open a live session.
		if err := os.WriteFile(controlFile, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		sess, err := d.Start(t.Context(), domain.LaunchSpec{WorkspaceDir: t.TempDir()}, nil, nil)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = sess.Close(t.Context()) }()

		after, err := d.Capabilities(t.Context())
		if err != nil || after.Availability != domain.HarnessReady || len(after.Models) == 0 {
			t.Fatalf("after open = (%+v, %v), want ready + populated models", after, err)
		}

		// Live session/new observing a different real mode/model set updates the cached ready entry and fires onChange.
		changesBeforeUpdate := changes
		gen := d.catalogGeneration()
		d.recordOpenedCatalog(gen, true, catalog{
			models:                []domain.ModelInfo{{ID: "other-model", DisplayName: "Other"}},
			modes:                 []string{"default", "auto", "plan"},
			defaultModelID:        "other-model",
			defaultPermissionMode: "auto",
		})
		updated, err := d.Capabilities(t.Context())
		if err != nil || len(updated.Models) != 1 || updated.Models[0].ID != "other-model" ||
			!slices.Equal(updated.PermissionModes, []string{"default", "auto", "plan", domain.PermissionModeZavodAutoApprove}) {
			t.Fatalf("ready cache not updated on changed session/new catalog: %+v (err=%v)", updated, err)
		}
		if changes != changesBeforeUpdate+1 {
			t.Fatalf("expected onChange to fire once on ready catalog update, got %d -> %d", changesBeforeUpdate, changes)
		}

		// Live session/load returning different non-empty modes updates cached ready catalog and fires onChange.
		gen2 := d.catalogGeneration()
		d.recordOpenedCatalog(gen2, false, catalog{
			modes: []string{"default", "plan"},
		})
		updated2, err := d.Capabilities(t.Context())
		if err != nil || !slices.Equal(updated2.PermissionModes, []string{"default", "plan", domain.PermissionModeZavodAutoApprove}) ||
			len(updated2.Models) != 1 || updated2.Models[0].ID != "other-model" {
			t.Fatalf("ready cache not updated on changed session/load modes: %+v (err=%v)", updated2, err)
		}
		if changes != changesBeforeUpdate+2 {
			t.Fatalf("expected onChange to fire on session/load mode change, got %d", changes)
		}
	})
	t.Run("session/load clears failed cooldown without caching partial metadata", func(t *testing.T) {
		controlFile := filepath.Join(t.TempDir(), "state")
		if err := os.WriteFile(controlFile, []byte("fail"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, log := fakeConfig(t, "control-file")
		cfg.ExtraEnv = map[string]string{"AGY_CONTROL_FILE": controlFile}
		cfg.ModelListFailureCooldown = time.Hour
		d := New(cfg)
		defer d.Close()

		before, err := d.Capabilities(t.Context())
		if err != nil || before.Availability != domain.HarnessAuthRequired {
			t.Fatalf("initial failed probe = (%+v, %v), want auth_required", before, err)
		}
		if err := os.WriteFile(controlFile, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}

		// Simulate session/load returning only a partial single-model stub.
		gen := d.catalogGeneration()
		d.recordOpenedCatalog(gen, false, catalog{
			models:         []domain.ModelInfo{{ID: "session-only-stub", DisplayName: "session-only-stub"}},
			defaultModelID: "session-only-stub",
		})

		// Next Capabilities call immediately runs a fresh session/new discovery probe instead of serving the partial stub.
		caps, err := d.Capabilities(t.Context())
		if err != nil || caps.Availability != domain.HarnessReady || len(caps.Models) == 0 || caps.Models[0].ID == "session-only-stub" {
			t.Fatalf("post-load Capabilities = (%+v, %v), want ready + discovered models", caps, err)
		}
		wantMethods(t, log, "initialize", "session/new", "initialize", "session/new", "session/close")
	})
	t.Run("missing binary", func(t *testing.T) {
		d := New(Config{BinaryPath: filepath.Join(t.TempDir(), "missing"), CloseGrace: 25 * time.Millisecond})
		defer d.Close()
		caps, err := d.Capabilities(t.Context())
		if err != nil || caps.Availability != domain.HarnessMissing || len(caps.Models) != 0 || len(caps.PermissionModes) != 0 || caps.Harness != HarnessName {
			t.Fatalf("unexpected fallback %+v (%v)", caps, err)
		}
		_, err = d.Start(t.Context(), domain.LaunchSpec{WorkspaceDir: t.TempDir()}, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "start CLI") {
			t.Fatalf("launch must surface exec error: %v", err)
		}
	})
	t.Run("cancelled probe", func(t *testing.T) {
		cfg, log := fakeConfig(t, "slow")
		d := New(cfg)
		defer d.Close()
		ctx, cancel := context.WithCancel(t.Context())
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			_, _ = d.Capabilities(ctx)
		}()
		deadline := time.Now().Add(2 * time.Second)
		for len(readFrames(t, log)) == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		cancel()
		<-finished
		wantMethods(t, log, "initialize")
		checkCatalog(t, d)
		wantMethods(t, log, "initialize", "initialize", "session/new", "session/close")
	})
	t.Run("caller deadline", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "slow")
		d := New(cfg)
		defer d.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
		defer cancel()
		if caps, err := d.Capabilities(ctx); err != nil || len(caps.Models) != 0 || len(caps.PermissionModes) != 0 {
			t.Fatalf("unexpected deadline fallback %+v (%v)", caps, err)
		}
		checkCatalog(t, d)
	})
	t.Run("probe deadline", func(t *testing.T) {
		cfg, log := fakeConfig(t, "slow")
		cfg.ModelListTimeout = 40 * time.Millisecond
		cfg.ModelListFailureCooldown = time.Minute
		d := New(cfg)
		defer d.Close()
		if caps, err := d.Capabilities(t.Context()); err != nil || len(caps.Models) != 0 || len(caps.PermissionModes) != 0 {
			t.Fatalf("unexpected deadline fallback %+v (%v)", caps, err)
		}
		before := len(readFrames(t, log))
		// Second call during cooldown must not re-spawn.
		if caps, err := d.Capabilities(t.Context()); err != nil || caps.Availability != domain.HarnessUnavailable || len(caps.Models) != 0 {
			t.Fatalf("cooldown call = (%+v, %v)", caps, err)
		}
		if after := len(readFrames(t, log)); after != before {
			t.Fatalf("probe timeout did not trigger cooldown (%d -> %d frames)", before, after)
		}
	})
}

func TestCatalogLegacyModelsAndModes(t *testing.T) {
	var metadata sessionMetadata
	if err := json.Unmarshal([]byte(`{
		"models":{"currentModelId":"flash-low","availableModels":[
			{"modelId":"flash-low","name":"Flash (Low)"},{"modelId":"flash-high","name":"Flash (High)"},
			{"modelId":"standalone-low","name":"Standalone"}]},
		"configOptions":[{"id":"mode","options":[{"options":[{"value":"auto"},{"value":"plan"}]}]}]
	}`), &metadata); err != nil {
		t.Fatal(err)
	}
	result := metadata.catalog()
	if !reflect.DeepEqual(result.models, []domain.ModelInfo{
		{ID: "flash", DisplayName: "Flash", ThinkingLevels: []string{"low", "high"}},
		{ID: "standalone-low", DisplayName: "Standalone"},
	}) || !slices.Equal(result.modes, []string{"auto", "plan"}) ||
		result.defaultModelID != "flash" || result.defaultThinkingLevel != "low" || result.defaultPermissionMode != "" {
		t.Fatalf("unexpected legacy catalog %+v", result)
	}
}

func TestSessionMetadataDefaultExtraction(t *testing.T) {
	t.Run("config options take precedence", func(t *testing.T) {
		var m sessionMetadata
		if err := json.Unmarshal([]byte(`{
			"configOptions":[
				{"id":"model","currentValue":"pro","options":[{"value":"flash","name":"Flash"},{"value":"pro","name":"Pro"}]},
				{"id":"thought_level","currentValue":"high","options":[{"value":"medium"},{"value":"high"}]},
				{"id":"mode","currentValue":"plan","options":[{"value":"default"},{"value":"plan"}]}
			],
			"models":{"currentModelId":"flash-low","availableModels":[{"modelId":"flash-low"},{"modelId":"pro-high"}]},
			"modes":{"currentModeId":"default","availableModes":[{"id":"default"},{"id":"plan"}]}
		}`), &m); err != nil {
			t.Fatal(err)
		}
		cat := m.catalog()
		if cat.defaultModelID != "pro" || cat.defaultThinkingLevel != "high" || cat.defaultPermissionMode != "plan" {
			t.Fatalf("unexpected defaults: %+v", cat)
		}
	})

	t.Run("fallback to models and modes current ids", func(t *testing.T) {
		var m sessionMetadata
		if err := json.Unmarshal([]byte(`{
			"models":{"currentModelId":"pro-medium","availableModels":[{"modelId":"pro-medium","name":"Pro (Medium)"},{"modelId":"pro-high","name":"Pro (High)"}]},
			"modes":{"currentModeId":"auto","availableModes":[{"id":"default"},{"id":"auto"}]}
		}`), &m); err != nil {
			t.Fatal(err)
		}
		cat := m.catalog()
		if cat.defaultModelID != "pro" || cat.defaultThinkingLevel != "medium" || cat.defaultPermissionMode != "auto" {
			t.Fatalf("unexpected fallback defaults: %+v", cat)
		}
	})

	t.Run("unadvertised mode and non-split standalone model ignored", func(t *testing.T) {
		var m sessionMetadata
		if err := json.Unmarshal([]byte(`{
			"configOptions":[
				{"id":"thought_level","currentValue":"invalid-level","options":[{"value":"low"}]},
				{"id":"mode","currentValue":"ghost-mode"}
			],
			"models":{"currentModelId":"standalone-low","availableModels":[{"modelId":"standalone-low","name":"Standalone"}]},
			"modes":{"currentModeId":"ghost-mode","availableModes":[{"id":"default"},{"id":"auto"}]}
		}`), &m); err != nil {
			t.Fatal(err)
		}
		cat := m.catalog()
		if cat.defaultModelID != "standalone-low" || cat.defaultThinkingLevel != "" || cat.defaultPermissionMode != "" {
			t.Fatalf("unexpected defaults for invalid values: %+v", cat)
		}
	})
}

func TestCapabilitiesHonestFailureTransitionsAndRecovery(t *testing.T) {
	controlFile := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(controlFile, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, log := fakeConfig(t, "control-file")
	cfg.ExtraEnv = map[string]string{"AGY_CONTROL_FILE": controlFile}
	cfg.ModelListCacheTTL = time.Minute
	cfg.ModelListFailureCooldown = 150 * time.Millisecond
	d := New(cfg)
	defer d.Close()

	// 1. Populate cache.
	checkCatalog(t, d)
	wantMethods(t, log, "initialize", "session/new", "session/close")

	// 2. Deterministic auth_required failure ("fail" returns RPC -32000) clears models & modes immediately.
	if err := os.WriteFile(controlFile, []byte("fail"), 0o600); err != nil {
		t.Fatal(err)
	}
	authCaps, err := d.RefreshCapabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if authCaps.Availability != domain.HarnessAuthRequired || len(authCaps.Models) != 0 || len(authCaps.PermissionModes) != 0 {
		t.Fatalf("deterministic auth failure must clear catalog immediately, got %+v", authCaps)
	}
	// Second call during cooldown must not re-spawn.
	if got, _ := d.Capabilities(t.Context()); got.Availability != domain.HarnessAuthRequired || len(got.Models) != 0 {
		t.Fatalf("cooldown catalog reported %+v", got)
	}
	wantMethods(t, log, "initialize", "session/new", "session/close", "initialize", "session/new")

	// 3. Recovery restores real models and modes.
	if err := os.WriteFile(controlFile, []byte("updated"), 0o600); err != nil {
		t.Fatal(err)
	}
	caps, err := d.RefreshCapabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if caps.Availability != domain.HarnessReady || len(caps.Models) != 1 || caps.Models[0].ID != "pro" ||
		caps.DefaultModelID != "pro" || caps.DefaultThinkingLevel != "high" || caps.DefaultPermissionMode != "auto" {
		t.Fatalf("expected updated catalog after recovery, got %+v", caps)
	}

	// 4. Transient empty-model failure obeys 2-failure flake filter: 1st preserves lastGood, 2nd clears honestly.
	if err := os.WriteFile(controlFile, []byte("empty"), 0o600); err != nil {
		t.Fatal(err)
	}
	firstFlake, err := d.RefreshCapabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if firstFlake.Availability != domain.HarnessReady || len(firstFlake.Models) != 1 || firstFlake.Models[0].ID != "pro" {
		t.Fatalf("1st transient failure must preserve lastGood, got %+v", firstFlake)
	}
	secondFlake, err := d.RefreshCapabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if secondFlake.Availability != domain.HarnessUnavailable || len(secondFlake.Models) != 0 || len(secondFlake.PermissionModes) != 0 {
		t.Fatalf("2nd consecutive transient failure must clear models & modes, got %+v", secondFlake)
	}

	// 5. ApplyLaunchSpec invalidates cache so a failure does not keep old generation's models.
	if err := os.WriteFile(controlFile, []byte("fail"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
		Env: map[string]string{"AGY_CONTROL_FILE": controlFile},
	})
	capsAfterApply, err := d.Capabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(capsAfterApply.Models) != 0 || len(capsAfterApply.PermissionModes) != 0 {
		t.Fatalf("ApplyLaunchSpec must clear stale models/modes across generations, got %+v", capsAfterApply)
	}
}

func TestStartTransportPreservesAllowedEnvPrefixes(t *testing.T) {
	t.Setenv("AGY_USER_TOKEN", "keep-agy")
	t.Setenv("ANTIGRAVITY_PROFILE", "keep-antigravity")
	t.Setenv("GEMINI_API_KEY", "keep-gemini")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "scrub-aws-secret")

	dir := t.TempDir()
	envOut := filepath.Join(dir, "env.txt")
	scriptPath := filepath.Join(dir, "dump-env.sh")
	script := "#!/bin/sh\n" +
		"printf 'AGY=%s\\nANTIGRAVITY=%s\\nGEMINI=%s\\nAWS=%s\\n' \"$AGY_USER_TOKEN\" \"$ANTIGRAVITY_PROFILE\" \"$GEMINI_API_KEY\" \"$AWS_SECRET_ACCESS_KEY\" > " + drivertest.ShellQuote(envOut) + "\n" +
		"exit 0\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	d := New(Config{BinaryPath: scriptPath, CloseGrace: 25 * time.Millisecond})
	tr, err := d.startTransport(t.Context(), dir, dir, nil, nil, nil)
	if err != nil {
		t.Fatalf("startTransport: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(envOut); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = d.closeTransport(tr)

	raw, err := os.ReadFile(envOut)
	if err != nil {
		t.Fatalf("read dumped env: %v", err)
	}
	want := "AGY=keep-agy\nANTIGRAVITY=keep-antigravity\nGEMINI=keep-gemini\nAWS=\n"
	if string(raw) != want {
		t.Fatalf("child env mismatch:\ngot:\n%s\nwant:\n%s", string(raw), want)
	}
}

type testSink struct {
	events      chan domain.NewStreamEvent
	streams     chan domain.Stream
	dialogs     chan domain.Dialog
	canceled    chan string
	exits       chan error
	openErr     error
	beforeEvent func(context.Context, domain.NewStreamEvent)
	beforeExit  func()
}

func recordingSink() *testSink {
	return &testSink{
		events: make(chan domain.NewStreamEvent, 32), streams: make(chan domain.Stream, 8),
		dialogs: make(chan domain.Dialog, 8), canceled: make(chan string, 8), exits: make(chan error, 1),
	}
}

func (s *testSink) OnEvent(ctx context.Context, event domain.NewStreamEvent) error {
	if s.beforeEvent != nil {
		s.beforeEvent(ctx, event)
	}
	s.events <- event
	return nil
}
func (s *testSink) OnStreamUpsert(_ context.Context, stream domain.Stream) error {
	s.streams <- stream
	return nil
}
func (s *testSink) OnDialogOpen(_ context.Context, dialog domain.Dialog) error {
	if s.openErr != nil {
		return s.openErr
	}
	s.dialogs <- dialog
	return nil
}
func (s *testSink) OnDialogCancel(_ context.Context, requestID string) error {
	if s.canceled != nil {
		select {
		case s.canceled <- requestID:
		default:
		}
	}
	return nil
}
func (s *testSink) OnProcessExit(_ context.Context, _ int64, err error) {
	if s.beforeExit != nil {
		s.beforeExit()
	}
	s.exits <- err
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ACP test event")
		var zero T
		return zero
	}
}

func startSession(t *testing.T, driver *Driver, spec domain.LaunchSpec, sink *testSink) domain.DriverSession {
	t.Helper()
	if spec.SessionID == "" {
		spec.SessionID = "test-session"
	}
	if spec.WorkspaceDir == "" {
		spec.WorkspaceDir = t.TempDir()
	}
	session, err := driver.Start(t.Context(), spec, nil, sink)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := session.Close(ctx); err != nil {
			t.Errorf("close ACP session: %v", err)
		}
	})
	root := receive(t, sink.streams)
	if root.ID != "root" || root.Harness != HarnessName || root.Role != domain.StreamRoleRoot {
		t.Fatalf("unexpected root stream %+v", root)
	}
	return session
}

func send(t *testing.T, session domain.DriverSession, ctx context.Context, turn, text string) {
	t.Helper()
	state := session.SendInput(ctx, domain.TurnInput{TurnID: turn, Text: text}, domain.DeliveryGuard{})
	if state.State != domain.DeliveryStateDelivered || state.Err != nil {
		t.Fatalf("prompt was not delivered: %+v", state)
	}
}

func terminal(t *testing.T, sink *testSink, turnID string) (domain.TurnEventPayload, []domain.NewStreamEvent) {
	t.Helper()
	var events []domain.NewStreamEvent
	for {
		ev := receive(t, sink.events)
		events = append(events, ev)
		if ev.TurnID == turnID && ev.Kind == domain.StreamEventKindTurn {
			var payload domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Status != domain.TurnStatusStarted {
				return payload, events
			}
		}
	}
}

func TestPermissionModeKinds(t *testing.T) {
	staticCaps, err := New(Config{Models: []domain.ModelInfo{{ID: "flash", DisplayName: "Flash"}}}).Capabilities(t.Context())
	if err != nil {
		t.Fatalf("static Capabilities failed: %v", err)
	}
	if len(staticCaps.PermissionModes) != 0 || len(staticCaps.PermissionModeKinds) != 0 || staticCaps.DefaultPermissionMode != "" {
		t.Fatalf("static override must not hardcode fallback modes: (%v, %v, %q)", staticCaps.PermissionModes, staticCaps.PermissionModeKinds, staticCaps.DefaultPermissionMode)
	}

	cfg, _ := fakeConfig(t, "ok")
	d := New(cfg)
	defer d.Close()
	caps, err := d.Capabilities(t.Context())
	if err != nil {
		t.Fatalf("probed Capabilities failed: %v", err)
	}
	wantKinds := map[string]domain.PermissionModeKind{
		"zavod-auto-approve": domain.PermissionModeKindZavodAutoApprove,
		"default":            domain.PermissionModeKindManual,
		"accept-edits":       domain.PermissionModeKindAcceptEdits,
		"auto":               domain.PermissionModeKindAutomatic,
		"plan":               domain.PermissionModeKindPlan,
	}
	if !reflect.DeepEqual(caps.PermissionModes, []string{"default", "accept-edits", "auto", "plan", "zavod-auto-approve"}) ||
		!reflect.DeepEqual(caps.PermissionModeKinds, wantKinds) {
		t.Fatalf("probed capabilities = (%v, %v), want kinds %v", caps.PermissionModes, caps.PermissionModeKinds, wantKinds)
	}
	wantDynamic := map[string]domain.PermissionModeKind{
		"default": domain.PermissionModeKindManual,
		"auto":    domain.PermissionModeKindAutomatic,
		"plan":    domain.PermissionModeKindPlan,
	}
	if got := permissionModeKinds([]string{"auto", "full-readonly", "default", "plan", "future"}); !reflect.DeepEqual(got, wantDynamic) {
		t.Fatalf("dynamic permissionModeKinds = %v, want %v", got, wantDynamic)
	}
	if got := permissionModeKinds([]string{"full-readonly", "future"}); got != nil {
		t.Fatalf("expected nil kinds for unknown-only modes, got %v", got)
	}
}

func TestSubagentToolCallEmitsBeforeChildUpsertAndKeepsChildIDOnSecretMark(t *testing.T) {
	t.Parallel()
	sink := recordingSink()
	var sawParentBeforeUpsert bool
	sink.beforeEvent = func(_ context.Context, ev domain.NewStreamEvent) {
		if ev.StreamID == "root" && ev.Kind == domain.StreamEventKindToolCall && ev.SecretToolCallID == "" {
			if len(sink.streams) != 0 {
				t.Errorf("child stream upserted before parent tool_call event was emitted")
			}
			sawParentBeforeUpsert = true
		}
	}
	receiveMatching := func(desc string, match func(domain.NewStreamEvent) bool) domain.NewStreamEvent {
		t.Helper()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case ev := <-sink.events:
				if match(ev) {
					return ev
				}
			case <-t.Context().Done():
				t.Fatalf("context canceled waiting for %s: %v", desc, t.Context().Err())
			case <-timer.C:
				t.Fatalf("timed out waiting for %s", desc)
			}
		}
	}
	s := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-f3"}, sink, t.TempDir())
	s.nativeID = "native-f3"
	s.turn = &activeTurn{id: "t1", tools: make(map[string]toolSnapshot)}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.Close(ctx)
	})

	initial := json.RawMessage(`{
		"sessionId":"native-f3",
		"update":{
			"sessionUpdate":"tool_call_update",
			"toolCallId":"tc-sub",
			"name":"invoke_subagent",
			"title":"Run helper",
			"status":"in_progress",
			"rawOutput":{"conversationId":"child-1"}
		}
	}`)
	s.handleNotification("session/update", initial)

	parentEv := receiveMatching("parent tool_call event", func(ev domain.NewStreamEvent) bool {
		return ev.StreamID == "root" && ev.Kind == domain.StreamEventKindToolCall && ev.SecretToolCallID == ""
	})
	var parentPayload domain.ToolCallEventPayload
	if err := json.Unmarshal(parentEv.PayloadJSON, &parentPayload); err != nil {
		t.Fatal(err)
	}
	if !sawParentBeforeUpsert || parentPayload.ChildStreamID != "agy-child-1" {
		t.Fatalf("parent event = %+v (beforeUpsert=%v), want ChildStreamID=agy-child-1 before upsert", parentPayload, sawParentBeforeUpsert)
	}
	childStream := receive(t, sink.streams)
	if childStream.ID != "agy-child-1" || childStream.ParentToolCallID != "tc-sub" {
		t.Fatalf("unexpected child stream upsert: %+v", childStream)
	}

	secretUpdate := json.RawMessage(`{
		"sessionId":"native-f3",
		"update":{
			"sessionUpdate":"tool_call_update",
			"toolCallId":"tc-sub",
			"status":"completed",
			"rawOutput":{"isSecret":true,"token":"SYNTHETIC_SECRET"}
		}
	}`)
	s.handleNotification("session/update", secretUpdate)

	secretEv := receiveMatching("secret root tool_call event", func(ev domain.NewStreamEvent) bool {
		return ev.StreamID == "root" && ev.Kind == domain.StreamEventKindToolCall && ev.SecretToolCallID == "tc-sub"
	})
	if secretEv.TurnID != "t1" {
		t.Fatalf("secret event metadata = (%q, %q), want (tc-sub, t1)", secretEv.SecretToolCallID, secretEv.TurnID)
	}
	var secretPayload domain.ToolCallEventPayload
	if err := json.Unmarshal(secretEv.PayloadJSON, &secretPayload); err != nil {
		t.Fatal(err)
	}
	if secretPayload.ChildStreamID != "agy-child-1" || secretPayload.Category != domain.ToolCallCategorySubagent {
		t.Fatalf("secret tool_call dropped child stream link: %+v", secretPayload)
	}
}

func TestEffectiveAgyCwd(t *testing.T) {
	wsDir := t.TempDir()
	projDir := t.TempDir()
	projDir2 := t.TempDir()

	if got := effectiveAgyCwd(domain.LaunchSpec{WorkspaceDir: wsDir}); got != wsDir {
		t.Fatalf("0 projects cwd = %q, want %q", got, wsDir)
	}
	if got := effectiveAgyCwd(domain.LaunchSpec{
		WorkspaceDir: wsDir,
		Projects:     []domain.ProjectRef{{CanonicalPath: projDir}},
	}); got != projDir {
		t.Fatalf("1 project cwd = %q, want %q", got, projDir)
	}
	if got := effectiveAgyCwd(domain.LaunchSpec{
		WorkspaceDir: wsDir,
		Projects:     []domain.ProjectRef{{CanonicalPath: projDir}, {CanonicalPath: projDir2}},
	}); got != wsDir {
		t.Fatalf("2 projects cwd = %q, want %q", got, wsDir)
	}
	if got := effectiveAgyCwd(domain.LaunchSpec{
		WorkspaceDir: wsDir,
		Projects:     []domain.ProjectRef{{CanonicalPath: filepath.Join(wsDir, "missing-dir")}},
	}); got != wsDir {
		t.Fatalf("missing project cwd = %q, want %q", got, wsDir)
	}
}

func TestToolSnapshotBoundsBashRawArgumentsOnly(t *testing.T) {
	largeInput := json.RawMessage(`{"command":"` + strings.Repeat("a", 40<<10) + `"}`)

	var bashSnap toolSnapshot
	bashSnap.apply(toolUpdate{
		ID:       "tc-bash",
		Name:     "run_command",
		Kind:     "execute",
		Status:   "completed",
		RawInput: largeInput,
	}, nil)
	if len(bashSnap.payload.RawArguments) > maxBashRawArgsBytes {
		t.Fatalf("bash RawArguments len = %d, want <= %d", len(bashSnap.payload.RawArguments), maxBashRawArgsBytes)
	}

	var editSnap toolSnapshot
	editSnap.apply(toolUpdate{
		ID:       "tc-edit",
		Name:     "edit_file",
		Kind:     "edit",
		Status:   "completed",
		RawInput: largeInput,
	}, nil)
	if len(editSnap.payload.RawArguments) != len(largeInput) {
		t.Fatalf("edit RawArguments len = %d, want full %d", len(editSnap.payload.RawArguments), len(largeInput))
	}
}
