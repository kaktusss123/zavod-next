package pi

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

const fakeTraceEnv = "PI_ZAVOD_TEST_TRACE"
const fakeBehaviorEnv = "PI_ZAVOD_TEST_BEHAVIOR"
const fakeControlEnv = "PI_ZAVOD_TEST_CONTROL"

func TestMain(m *testing.M) {
	transport.MaybeRunWatchdog()
	if len(os.Args) >= 3 && slices.Equal(os.Args[1:3], []string{"--mode", "rpc"}) {
		os.Exit(fakePi())
	}
	if len(os.Args) > 1 && (os.Args[1] == "--" || os.Args[1] == "--mode") {
		fmt.Fprintln(os.Stderr, "unexpected Pi subprocess invocation")
		os.Exit(2)
	}
	os.Exit(m.Run())
}

type fakeRequest struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Message   string          `json:"message"`
	Provider  string          `json:"provider"`
	ModelID   string          `json:"modelId"`
	Level     string          `json:"level"`
	Images    []imageInput    `json:"images"`
	Value     string          `json:"value"`
	Confirmed *bool           `json:"confirmed"`
	Cancelled bool            `json:"cancelled"`
	Params    json.RawMessage `json:"params,omitempty"`
}

type fakeTrace struct {
	Cwd      string      `json:"cwd"`
	Args     []string    `json:"args"`
	Request  fakeRequest `json:"request"`
	ChildPID int         `json:"childPid,omitempty"`
}

func fakePi() int {
	cwd, err := os.Getwd()
	if err != nil {
		return 2
	}
	traceFile, err := os.OpenFile(os.Getenv(fakeTraceEnv), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 2
	}
	defer func() { _ = traceFile.Close() }()
	trace := json.NewEncoder(traceFile)
	out := json.NewEncoder(os.Stdout)
	flagValue := func(flag string) string {
		if i := slices.Index(os.Args, flag); i >= 0 && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
		return ""
	}
	var sessionFile string
	if !slices.Contains(os.Args, "--no-session") {
		sessionFile = flagValue("--session")
		if sessionFile == "" {
			sessionFile = filepath.Join(flagValue("--session-dir"), fmt.Sprintf("fake-%d.jsonl", os.Getpid()))
		}
	}
	behavior := os.Getenv(fakeBehaviorEnv)
	if behavior == "group" {
		child := exec.Command("sh", "-c", "trap '' TERM; exec sleep 60")
		if err := child.Start(); err != nil {
			return 2
		}
		_ = trace.Encode(fakeTrace{ChildPID: child.Process.Pid})
	}
	if behavior == "drain" {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM)
		defer signal.Stop(signals)
	}
	send := func(event map[string]any) { _ = out.Encode(event) }
	respond := func(req fakeRequest, data any, failure string) {
		send(map[string]any{"type": "response", "id": req.ID, "command": req.Type,
			"success": failure == "", "data": data, "error": failure})
	}
	dialog := func(id, method string, params map[string]any) {
		params["type"], params["id"], params["method"] = "extension_ui_request", id, method
		send(params)
	}
	if behavior == "startup-dialog" {
		dialog("startup", "confirm", map[string]any{"title": "Startup"})
	}
	dialog("status", "setStatus", map[string]any{"statusKey": "test", "statusText": "ready"})
	dialog("widget", "setWidget", map[string]any{
		"widgetLines": []string{"ready"}, "options": map[string]any{"placement": "aboveEditor"},
	})

	reader := bufio.NewScanner(os.Stdin)
	reader.Buffer(make([]byte, 4096), 4<<20)
	var handledPrompt fakeRequest
	getStateCalls := 0
	setModelCalls := 0
	steerCalls := 0
	for reader.Scan() {
		var req fakeRequest
		if err := json.Unmarshal(reader.Bytes(), &req); err != nil {
			continue
		}
		if err := trace.Encode(fakeTrace{Cwd: cwd, Args: os.Args[1:], Request: req}); err != nil {
			return 2
		}
		switch req.Type {
		case "get_state":
			getStateCalls++
			if behavior == "reject-state" || (behavior == "reject-state-after-open" && getStateCalls > 1) {
				respond(req, nil, "state rejected")
				break
			}
			if behavior == "hang-get-state" && getStateCalls > 1 {
				select {}
			}
			if behavior == "exit-on-get-state" && getStateCalls > 1 {
				return 1
			}
			if behavior == "settling-events-and-dialog" && getStateCalls > 1 {
				send(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{
					"type": "text_delta", "contentIndex": 0, "delta": "ghost",
				}})
				send(map[string]any{"type": "agent_start"})
				dialog("settling-dlg", "confirm", map[string]any{"title": "Ghost dialog"})
				time.Sleep(30 * time.Millisecond)
			}
			state := map[string]any{
				"sessionFile": sessionFile,
				"model":       map[string]any{"provider": "example", "id": "mapped"},
			}
			if behavior == "context-window" {
				state["model"] = map[string]any{"provider": "example", "id": "mapped", "contextWindow": 200000}
			}
			if behavior == "control-catalog" {
				ctrl, _ := os.ReadFile(os.Getenv(fakeControlEnv))
				if strings.TrimSpace(string(ctrl)) == "updated" {
					state["model"] = map[string]any{"provider": "other", "id": "base"}
					state["thinkingLevel"] = "medium"
				} else {
					state["thinkingLevel"] = "high"
				}
			}
			switch {
			case getStateCalls == 1:
				state["pendingMessageCount"] = 0
			case behavior == "pending-1" || behavior == "settled-before-steer-reply" || behavior == "two-identical-steers-pending":
				state["pendingMessageCount"] = 1
			case behavior == "pending-2":
				state["pendingMessageCount"] = 2
			case behavior == "missing-pending" || behavior == "legacy-missing-pending":
				// Intentionally omit pendingMessageCount.
			case behavior == "invalid-pending":
				state["pendingMessageCount"] = -1
			default:
				state["pendingMessageCount"] = 0
			}
			respond(req, state, "")
		case "get_available_models":
			if behavior == "reject-catalog" {
				respond(req, nil, "catalog rejected")
				break
			}
			if behavior == "control-catalog" {
				ctrl, _ := os.ReadFile(os.Getenv(fakeControlEnv))
				switch strings.TrimSpace(string(ctrl)) {
				case "fail":
					respond(req, nil, "temporary outage")
					continue
				case "empty":
					respond(req, map[string]any{"models": []any{}}, "")
					continue
				case "updated":
					respond(req, map[string]any{"models": []any{
						map[string]any{"provider": "other", "id": "base", "reasoning": true},
					}}, "")
					continue
				}
			}
			respond(req, map[string]any{"models": []any{
				map[string]any{"provider": "example", "id": "plain", "reasoning": false,
					"name": "Plain", "baseUrl": "https://fake.example/private",
					"headers": map[string]string{"Authorization": "test-secret"}, "cost": map[string]any{"private": 5}},
				map[string]any{"provider": "example", "id": "mapped", "reasoning": true,
					"thinkingLevelMap": map[string]any{"off": nil, "low": nil, "xhigh": "extra", "max": 7}},
				map[string]any{"provider": "other", "id": "base", "reasoning": true},
				map[string]any{"provider": "other", "id": "strict", "reasoning": true,
					"thinkingLevelMap": map[string]any{"xhigh": nil, "max": nil}},
			}}, "")
		case "set_model":
			setModelCalls++
			failure := ""
			if behavior == "reject-model" {
				failure = "model rejected"
			}
			var data any
			if behavior == "context-window" && req.ModelID == "base" {
				data = map[string]any{"provider": req.Provider, "id": req.ModelID, "contextWindow": 128000}
			}
			respond(req, data, failure)
			if behavior == "exit-after-live-set-model" && setModelCalls >= 2 {
				return 1
			}
		case "set_thinking_level":
			failure := ""
			if behavior == "reject-thinking-high" && req.Level == "high" {
				failure = "thinking level rejected"
			}
			respond(req, nil, failure)
		case "steer":
			steerCalls++
			if behavior == "two-identical-steers-pending" {
				respond(req, nil, "")
				if steerCalls == 2 {
					send(map[string]any{"type": "agent_end", "willRetry": false})
					send(map[string]any{"type": "agent_settled", "aborted": false})
				}
				break
			}
			switch req.Message {
			case "settle-now":
				respond(req, nil, "")
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			case "settle-before-reply":
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
				time.Sleep(30 * time.Millisecond)
				respond(req, nil, "")
			case "delayed-settle":
				respond(req, nil, "")
				send(map[string]any{"type": "agent_end", "willRetry": false})
				time.Sleep(60 * time.Millisecond)
				send(map[string]any{"type": "agent_settled", "aborted": false})
			case "legacy-settle":
				respond(req, nil, "")
				send(map[string]any{"type": "agent_end"})
			case "late-reply-settle":
				time.Sleep(80 * time.Millisecond)
				respond(req, nil, "")
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			case "reject-steer":
				respond(req, nil, "steer rejected")
			case "reject-steer-and-finish":
				respond(req, nil, "steer rejected")
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			case "hang-steer-settle":
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
				time.Sleep(150 * time.Millisecond)
				respond(req, nil, "")
			case "drop-steer-reply-settle":
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			case "register-steer-and-finish", "hold-with-primary":
				respond(req, nil, "")
				content := []any{map[string]any{"type": "text", "text": req.Message}}
				for _, img := range req.Images {
					content = append(content, map[string]any{"type": "image", "mimeType": img.MIMEType, "data": img.Data})
				}
				userMsg := map[string]any{"role": "user", "content": content}
				send(map[string]any{"type": "message_start", "message": userMsg})
				send(map[string]any{"type": "message_end", "message": userMsg})
				send(map[string]any{"type": "message_start", "message": map[string]any{"role": "assistant"}})
				send(map[string]any{"type": "message_end", "message": map[string]any{
					"role": "assistant", "stopReason": "stop",
					"content": []any{map[string]any{"type": "text", "text": "applied steer"}},
				}})
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			case "settle-before-late-ack":
				time.Sleep(40 * time.Millisecond)
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
				time.Sleep(50 * time.Millisecond)
				respond(req, nil, "")
			case "late-reject-settle":
				time.Sleep(60 * time.Millisecond)
				respond(req, nil, "steer rejected late")
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			default:
				respond(req, nil, "")
			}
		case "prompt":
			if req.Message == "reject" {
				respond(req, nil, "prompt rejected")
				break
			}
			if req.Message == "/extension" || req.Message == "/extension-reject" {
				handledPrompt = req
				dialog("extension", "confirm", map[string]any{"title": "Extension command"})
				break
			}
			if sessionFile != "" {
				if err := os.WriteFile(sessionFile, []byte("{}\n"), 0o600); err != nil {
					return 2
				}
			}
			if req.Message != "park" {
				respond(req, nil, "")
			}
			send(map[string]any{"type": "agent_start"})
			switch req.Message {
			case "oneshot-ok":
				send(map[string]any{"type": "message_start", "message": map[string]any{"role": "assistant"}})
				send(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{
					"type": "text_delta", "contentIndex": 0, "delta": "Fix ",
				}})
				send(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{
					"type": "text_delta", "contentIndex": 0, "delta": "auth timeout",
				}})
				send(map[string]any{"type": "message_end", "message": map[string]any{
					"role": "assistant", "stopReason": "stop",
					"content": []any{map[string]any{"type": "text", "text": "Fix auth timeout"}},
				}})
				send(map[string]any{"type": "agent_end", "willRetry": false})
			case "oneshot-delta-only":
				send(map[string]any{"type": "message_start", "message": map[string]any{"role": "assistant"}})
				send(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{
					"type": "text_delta", "contentIndex": 0, "delta": "Refactor ",
				}})
				send(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{
					"type": "text_delta", "contentIndex": 0, "delta": "peer hub",
				}})
				send(map[string]any{"type": "agent_end", "willRetry": false})
			case "oneshot-error":
				send(map[string]any{"type": "message_end", "message": map[string]any{
					"role": "assistant", "stopReason": "error", "errorMessage": "rate limit exceeded",
				}})
				send(map[string]any{"type": "agent_end", "willRetry": false})
			case "oneshot-aborted":
				send(map[string]any{"type": "agent_end", "willRetry": false, "aborted": true, "stopReason": "aborted"})
			case "stream":
				fakeStream(send)
			case "dialog":
				dialog("confirm", "confirm", map[string]any{"title": "Confirm", "message": "Proceed?"})
			case "close-dialog", "stop-dialog":
				dialog("cancel", "input", map[string]any{"title": "Cancel me"})
			case "reject-dialog":
				dialog("rejected", "input", map[string]any{"title": "Do not publish"})
			case "ask-v2-single":
				dialog("ask-q1", "select", map[string]any{
					"title": "Need a Git task?",
					"options": []string{
						`{"v":1,"kind":"meta","label":"ask-v2","qid":"task_identity","invocationId":"inv-s","i":0,"n":1}`,
						`{"v":1,"kind":"option","label":"Ticketless","desc":"Work without ticket","rec":true}`,
						`{"v":1,"kind":"option","label":"Use ticket","desc":"Provide ticket"}`,
						`{"v":1,"kind":"other","label":"Type a response…"}`,
					},
				})
			case "ask-v2-other":
				dialog("ask-o1", "select", map[string]any{
					"title": "Enter ticket",
					"options": []string{
						`{"v":1,"kind":"meta","label":"ask-v2","qid":"ticket","invocationId":"inv-o","i":0,"n":1}`,
						`{"v":1,"kind":"option","label":"None"}`,
						`{"v":1,"kind":"other","label":"Type a response…"}`,
					},
				})
			case "ask-v2-multi":
				dialog("ask-m1", "select", map[string]any{
					"title": "Pick checks",
					"options": []string{
						`{"v":1,"kind":"meta","label":"ask-v2","qid":"checks","invocationId":"inv-m","i":0,"n":1,"multi":true}`,
						`{"v":1,"kind":"option","label":"Alpha"}`,
						`{"v":1,"kind":"option","label":"Beta"}`,
						`{"v":1,"kind":"done","label":"✓ Done selecting"}`,
						`{"v":1,"kind":"other","label":"Type a response…"}`,
					},
				})
			case "ask-v2-unsolicited-review":
				dialog("ask-unsol-rev", "select", map[string]any{
					"title": "Review your answers",
					"options": []string{
						`{"v":1,"kind":"meta","label":"ask-v2 review","qid":"review","invocationId":"inv-unsol","i":1,"n":1}`,
						`{"v":1,"kind":"revise-q","label":"Revise Q1","desc":"1/1 [q] A","q":0,"qid":"q"}`,
						`{"v":1,"kind":"submit","label":"Submit answers"}`,
						`{"v":1,"kind":"revise-all","label":"Revise answers"}`,
					},
				})
			case "ask-v2-unexpected-followup":
				dialog("ask-unexp1", "select", map[string]any{
					"title": "Enter ticket",
					"options": []string{
						`{"v":1,"kind":"meta","label":"ask-v2","qid":"ticket","invocationId":"inv-u","i":0,"n":1}`,
						`{"v":1,"kind":"option","label":"None"}`,
						`{"v":1,"kind":"other","label":"Type a response…"}`,
					},
				})
			case "ask-v2-other-no-followup":
				dialog("ask-o-hang", "select", map[string]any{
					"title": "Enter ticket",
					"options": []string{
						`{"v":1,"kind":"meta","label":"ask-v2","qid":"ticket","invocationId":"inv-h","i":0,"n":1}`,
						`{"v":1,"kind":"option","label":"None"}`,
						`{"v":1,"kind":"other","label":"Type a response…"}`,
					},
				})
			case "park", "hold":
			case "hold-with-primary":
				primaryMsg := map[string]any{
					"role":    "user",
					"content": []any{map[string]any{"type": "text", "text": req.Message}},
				}
				send(map[string]any{"type": "message_start", "message": primaryMsg})
				send(map[string]any{"type": "message_end", "message": primaryMsg})
			case "legacy":
				send(map[string]any{"type": "agent_end"})
			case "observed":
				send(map[string]any{"type": "message_end", "message": map[string]any{
					"role": "assistant", "provider": "actual", "model": "vendor/model-b",
					"thinkingLevel": "high", "responseId": "resp-1", "stopReason": "stop",
					"content": []any{map[string]any{"type": "text", "text": "ok"}},
				}})
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			default:
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			}
		case "abort":
			send(map[string]any{"type": "agent_end", "willRetry": false, "messages": []any{
				map[string]any{"role": "assistant", "stopReason": "aborted", "errorMessage": "Request was aborted"},
			}})
			send(map[string]any{"type": "agent_settled", "aborted": true})
			respond(req, nil, "")
		case "extension_ui_response":
			switch req.ID {
			case "extension":
				if handledPrompt.Message == "/extension-reject" {
					respond(handledPrompt, nil, "extension rejected the prompt: fake-secret-pi-prompt-9f3a")
				} else {
					respond(handledPrompt, map[string]string{"disposition": "handled"}, "")
				}
			case "confirm":
				dialog("select", "select", map[string]any{"title": "Choose", "options": []string{"A", "B"}})
			case "select":
				dialog("input", "input", map[string]any{"title": "Type", "placeholder": "Enter a value"})
			case "input":
				dialog("editor", "editor", map[string]any{"title": "Edit", "prefill": "old\ntext"})
			case "editor":
				dialog("dismissed", "confirm", map[string]any{"title": "Dismiss"})
				send(map[string]any{"type": "extension_ui_dismiss", "id": "dismissed"})
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			case "ask-q1":
				dialog("ask-review", "select", map[string]any{
					"title": "Review your answers",
					"options": []string{
						`{"v":1,"kind":"meta","label":"ask-v2 review","qid":"review","invocationId":"inv-s","i":1,"n":1}`,
						`{"v":1,"kind":"revise-q","label":"Revise Q1","desc":"1/1 [task_identity] Ticketless","q":0,"qid":"task_identity"}`,
						`{"v":1,"kind":"submit","label":"Submit answers"}`,
						`{"v":1,"kind":"revise-all","label":"Revise answers"}`,
					},
				})
			case "ask-review":
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			case "ask-o1":
				dialog("ask-other-input", "input", map[string]any{"title": "Enter ticket"})
			case "ask-other-input":
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			case "ask-m1":
				dialog("ask-m2", "select", map[string]any{
					"title": "Pick checks",
					"options": []string{
						`{"v":1,"kind":"meta","label":"ask-v2","qid":"checks","invocationId":"inv-m","i":0,"n":1,"multi":true,"checked":["Alpha"]}`,
						`{"v":1,"kind":"option","label":"Alpha"}`,
						`{"v":1,"kind":"option","label":"Beta"}`,
						`{"v":1,"kind":"done","label":"✓ Done selecting"}`,
						`{"v":1,"kind":"other","label":"Type a response…"}`,
					},
				})
			case "ask-m2":
				dialog("ask-m3", "select", map[string]any{
					"title": "Pick checks",
					"options": []string{
						`{"v":1,"kind":"meta","label":"ask-v2","qid":"checks","invocationId":"inv-m","i":0,"n":1,"multi":true,"checked":["Alpha","Beta"]}`,
						`{"v":1,"kind":"option","label":"Alpha"}`,
						`{"v":1,"kind":"option","label":"Beta"}`,
						`{"v":1,"kind":"done","label":"✓ Done selecting"}`,
						`{"v":1,"kind":"other","label":"Type a response…"}`,
					},
				})
			case "ask-m3":
				dialog("ask-m-input", "input", map[string]any{"title": "Pick checks"})
			case "ask-m-input":
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			case "ask-unsol-rev":
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			case "ask-unexp1":
				dialog("ask-unexp2", "input", map[string]any{"title": "Different question"})
			case "ask-unexp2":
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			case "rejected":
				send(map[string]any{"type": "agent_end", "willRetry": false})
				send(map[string]any{"type": "agent_settled", "aborted": false})
			}
		}
	}
	return 0
}

func fakeStream(send func(map[string]any)) {
	messageStart := func(role string) {
		send(map[string]any{"type": "message_start", "message": map[string]any{"role": role}})
	}
	update := func(kind, delta, content string, index int) {
		send(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{
			"type": kind, "contentIndex": index, "delta": delta, "content": content,
		}})
	}
	messageEnd := func(reason, err string, input, output int, cost float64, blocks ...any) {
		send(map[string]any{"type": "message_end", "message": map[string]any{
			"role": "assistant", "stopReason": reason, "errorMessage": err, "content": blocks,
			"usage": map[string]any{"input": input, "output": output, "cacheRead": 2, "cacheWrite": 1,
				"totalTokens": input + output + 3, "cost": map[string]any{"total": cost}},
		}})
	}
	tool := func(kind string, params map[string]any) {
		params["type"], params["toolCallId"] = "tool_execution_"+kind, "bash-1"
		send(params)
	}

	messageStart("assistant")
	update("thinking_start", "", "", 0)
	update("thinking_delta", "think", "", 0)
	update("thinking_end", "", "think", 0)
	messageEnd("toolUse", "", 4, 5, 0.1)
	tool("start", map[string]any{"toolName": "bash", "args": map[string]any{"command": "pwd"}})
	tool("update", map[string]any{"partialResult": map[string]any{"text": "/tmp"}})
	tool("end", map[string]any{"result": make([]int, 40_000)})
	send(map[string]any{"type": "agent_end", "willRetry": true, "stopReason": "error", "errorMessage": "transient"})

	send(map[string]any{"type": "agent_start"})
	messageStart("assistant")
	update("text_start", "", "", 0)
	update("text_delta", "hel", "", 0)
	update("text_delta", "lo", "", 0)
	update("text_end", "", "hello", 0)
	messageEnd("stop", "", 8, 2, 0.2, map[string]any{"type": "text", "text": "hello"})
	send(map[string]any{"type": "agent_end", "willRetry": false})
	send(map[string]any{"type": "agent_settled", "aborted": false})
}
