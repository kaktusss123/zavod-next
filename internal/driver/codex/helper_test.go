package codex_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

func TestMain(m *testing.M) {
	transport.MaybeRunWatchdog()
	os.Exit(m.Run())
}

// TestHelperCodexProcess simulates codex app-server over NDJSON stdio for deterministic tests.
func TestHelperCodexProcess(t *testing.T) {
	scenario := os.Getenv("ZAVOD_CODEX_HELPER_SCENARIO")
	if scenario == "" {
		return
	}
	os.Exit(runFakeCodexServer(scenario))
}

type fakeReq struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func runFakeCodexServer(scenario string) int {
	logPath := os.Getenv("ZAVOD_CODEX_LOG_FILE")
	markerPath := os.Getenv("ZAVOD_CODEX_MARKER_FILE")
	releasePath := os.Getenv("ZAVOD_CODEX_RELEASE_FILE")

	var logFile *os.File
	if logPath != "" {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			logFile = f
			defer func() { _ = f.Close() }()
		}
	}

	writeFrame := func(v any) {
		raw, _ := json.Marshal(v)
		_, _ = os.Stdout.Write(append(raw, '\n'))
	}
	appendLog := func(line string) {
		if logFile != nil {
			_, _ = logFile.WriteString(line + "\n")
			_ = logFile.Sync()
		}
	}

	reader := bufio.NewReaderSize(os.Stdin, 256*1024)
	threadID := "thread-fake-1"
	var firstTurnStartID json.RawMessage
	reusedDialogSent := false

	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			appendLog(string(line[:len(line)-1]))

			var req fakeReq
			if json.Unmarshal(line, &req) != nil {
				continue
			}

			// Handle client response to our server-initiated approval request.
			if req.Method == "" && len(req.ID) > 0 {
				if scenario == "reuse_dialog_id" && !reusedDialogSent {
					reusedDialogSent = true
					writeFrame(map[string]any{
						"id":     402,
						"method": "item/commandExecution/requestApproval",
						"params": map[string]any{
							"threadId": threadID,
							"turnId":   "turn-reuse",
							"itemId":   "cmd-reuse-2",
							"command":  "echo second",
						},
					})
				}
				continue
			}

			switch req.Method {
			case "initialize":
				writeFrame(map[string]any{
					"id": req.ID,
					"result": map[string]any{
						"userAgent":      "codex-fake/0.166.0",
						"codexHome":      "/tmp/codex",
						"platformFamily": "unix",
						"platformOs":     "linux",
					},
				})

			case "initialized":
				// Client notification; no response.

			case "account/read":
				result := os.Getenv("ZAVOD_CODEX_ACCOUNT")
				if result == "unsupported" {
					writeFrame(map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "unsupported method"}})
					continue
				}
				if result == "" {
					result = `{"requiresOpenaiAuth":true,"account":{"type":"apiKey"}}`
				}
				writeFrame(map[string]any{"id": req.ID, "result": json.RawMessage(result)})

			case "account/rateLimits/read":
				if scenario == "quota_warm_exit_nonzero" && markerPath != "" {
					if f, createErr := os.OpenFile(markerPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); createErr == nil {
						_ = f.Close()
						return 2
					}
				}
				if scenario == "quota_warm_sigterm" && markerPath != "" {
					if f, createErr := os.OpenFile(markerPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); createErr == nil {
						_ = f.Close()
						// Block until SIGTERM or stdin close from session teardown, then exit
						// with SIGTERM status so the helper never hangs if signaling is blocked.
						_, _ = reader.ReadBytes('\n')
						return 128 + int(syscall.SIGTERM)
					}
				}
				result := os.Getenv("ZAVOD_CODEX_RATE_LIMITS")
				if msg, ok := strings.CutPrefix(result, "rpc_error:"); ok {
					writeFrame(map[string]any{"id": req.ID, "error": map[string]any{"code": -32000, "message": msg}})
					continue
				}
				if result == "rpc_error" {
					writeFrame(map[string]any{"id": req.ID, "error": map[string]any{"code": -32000, "message": "rate limit backend unavailable"}})
					continue
				}
				if result == "auth_error" {
					writeFrame(map[string]any{"id": req.ID, "error": map[string]any{"code": -32001, "message": "authentication required"}})
					continue
				}
				if result == "" {
					result = `{"rateLimits":null}`
				}
				writeFrame(map[string]any{"id": req.ID, "result": json.RawMessage(result)})

			case "model/list":
				handleFakeModelList(scenario, req, releasePath, writeFrame)

			case "permissionProfile/list":
				raw := os.Getenv("ZAVOD_CODEX_PERMISSION_PROFILES")
				if raw == "unsupported" {
					writeFrame(map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "unsupported method"}})
					continue
				}
				if raw == "" {
					raw = `{"data":[{"id":":read-only","allowed":true},{"id":":workspace","allowed":true},{"id":":danger-full-access","allowed":true}],"nextCursor":null}`
				}
				writeFrame(map[string]any{"id": req.ID, "result": json.RawMessage(raw)})

			case "configRequirements/read":
				raw := os.Getenv("ZAVOD_CODEX_CONFIG_REQUIREMENTS")
				if raw == "unsupported" {
					writeFrame(map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "unsupported method"}})
					continue
				}
				if raw == "" {
					raw = `{"requirements":null}`
				}
				writeFrame(map[string]any{"id": req.ID, "result": json.RawMessage(raw)})

			case "config/read":
				raw := os.Getenv("ZAVOD_CODEX_CONFIG_READ")
				if raw == "" || raw == "unsupported" {
					writeFrame(map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "unsupported method"}})
					continue
				}
				writeFrame(map[string]any{"id": req.ID, "result": json.RawMessage(raw)})

			case "thread/start":
				res := map[string]any{
					"thread": map[string]any{"id": threadID},
					"model":  "gpt-5.3-codex",
				}
				if scenario == "runtime_settings_seam" {
					delete(res, "model")
				}
				writeFrame(map[string]any{
					"id":     req.ID,
					"result": res,
				})

			case "thread/resume":
				var p struct {
					ThreadID string `json:"threadId"`
				}
				_ = json.Unmarshal(req.Params, &p)
				if scenario == "missing_native_thread" {
					writeFrame(map[string]any{
						"id": req.ID,
						"error": map[string]any{
							"code":    -32600,
							"message": "no rollout found for thread id " + p.ThreadID,
						},
					})
					continue
				}
				if p.ThreadID != "" {
					threadID = p.ThreadID
				}
				writeFrame(map[string]any{
					"id": req.ID,
					"result": map[string]any{
						"thread": map[string]any{"id": threadID},
						"model":  "gpt-5.3-codex",
					},
				})

			case "turn/start":
				if scenario == "complete_before_start_ack" {
					if firstTurnStartID == nil {
						firstTurnStartID = req.ID
						writeFakeTurnNotification(writeFrame, "turn/started", threadID, "turn-old", "inProgress")
						writeFakeTurnNotification(writeFrame, "turn/completed", threadID, "turn-old", "completed")
					} else {
						writeFakeTurnStartResult(writeFrame, firstTurnStartID, "turn-old")
						writeFakeTurnNotification(writeFrame, "turn/started", threadID, "turn-old", "inProgress")
						writeFakeTurnNotification(writeFrame, "turn/completed", threadID, "turn-old", "completed")
						writeFakeTurnStartResult(writeFrame, req.ID, "turn-new")
					}
					continue
				}
				handleFakeTurnStart(scenario, req, threadID, markerPath, releasePath, reader, writeFrame)

			case "turn/steer":
				if scenario == "async_questions" {
					switch {
					case bytes.Contains(req.Params, []byte("reject")):
						writeFrame(map[string]any{"id": req.ID, "error": map[string]any{"code": -32602, "message": "rejected"}})
						continue
					case bytes.Contains(req.Params, []byte("no-reply")):
						continue
					}
				}
				if scenario == "reject_steer" {
					writeFrame(map[string]any{
						"id": req.ID,
						"error": map[string]any{
							"code":    -32602,
							"message": "expectedTurnId mismatch",
						},
					})
				} else {
					var params struct {
						ExpectedTurnID string `json:"expectedTurnId"`
					}
					_ = json.Unmarshal(req.Params, &params)
					turnID := params.ExpectedTurnID
					switch scenario {
					case "mismatched_steer_ack":
						turnID = "unrelated-turn"
					case "empty_steer_ack":
						turnID = ""
					}
					writeFrame(map[string]any{
						"id":     req.ID,
						"result": map[string]any{"turnId": turnID},
					})
				}

			case "turn/interrupt":
				var result any = map[string]any{}
				if scenario == "null_interrupt_result" {
					result = nil
				}
				writeFrame(map[string]any{
					"id":     req.ID,
					"result": result,
				})
				writeFrame(map[string]any{
					"method": "turn/completed",
					"params": map[string]any{
						"threadId": threadID,
						"turn": map[string]any{
							"id":     "turn-delayed-1",
							"status": "interrupted",
						},
					},
				})
			}
		}
		if err != nil {
			return 0
		}
	}
}

func writeFakeTurnNotification(writeFrame func(any), method, threadID, turnID, status string) {
	writeFrame(map[string]any{
		"method": method,
		"params": map[string]any{
			"threadId": threadID,
			"turn":     map[string]any{"id": turnID, "status": status},
		},
	})
}

func writeFakeTurnStartResult(writeFrame func(any), id json.RawMessage, turnID string) {
	writeFrame(map[string]any{
		"id":     id,
		"result": map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress"}},
	})
}

func handleFakeTurnStart(
	scenario string,
	req fakeReq,
	threadID string,
	markerPath string,
	releasePath string,
	reader *bufio.Reader,
	writeFrame func(any),
) {
	switch scenario {
	case "oneshot_completed":
		writeFakeTurnStartResult(writeFrame, req.ID, "turn-oneshot-1")
		writeFakeTurnNotification(writeFrame, "turn/started", threadID, "turn-oneshot-1", "inProgress")
		writeFrame(map[string]any{
			"method": "item/agentMessage/delta",
			"params": map[string]any{"threadId": threadID, "turnId": "turn-oneshot-1", "itemId": "m-1", "delta": "partial"},
		})
		writeFrame(map[string]any{
			"method": "item/completed",
			"params": map[string]any{
				"threadId": threadID,
				"turnId":   "turn-oneshot-1",
				"item": map[string]any{
					"type":  "agentMessage",
					"id":    "m-1",
					"phase": "final_answer",
					"text":  "Migrate OIDC auth middleware",
				},
			},
		})
		writeFakeTurnNotification(writeFrame, "turn/completed", threadID, "turn-oneshot-1", "completed")

	case "oneshot_delta_and_server_req":
		writeFakeTurnStartResult(writeFrame, req.ID, "turn-oneshot-2")
		writeFakeTurnNotification(writeFrame, "turn/started", threadID, "turn-oneshot-2", "inProgress")
		// Send an unsolicited server approval request and verify the client immediately rejects it.
		writeFrame(map[string]any{
			"id":     777,
			"method": "item/commandExecution/requestApproval",
			"params": map[string]any{
				"threadId": threadID,
				"turnId":   "turn-oneshot-2",
				"itemId":   "cmd-1",
				"command":  "ls",
			},
		})
		// Wait for client's JSON-RPC error response to request 777.
		line, err := reader.ReadBytes('\n')
		if err == nil && bytes.Contains(line, []byte(`"error"`)) && bytes.Contains(line, []byte("777")) {
			writeFrame(map[string]any{
				"method": "item/agentMessage/delta",
				"params": map[string]any{"threadId": threadID, "turnId": "turn-oneshot-2", "itemId": "m-2", "delta": "Fix "},
			})
			writeFrame(map[string]any{
				"method": "item/agentMessage/delta",
				"params": map[string]any{"threadId": threadID, "turnId": "turn-oneshot-2", "itemId": "m-2", "delta": "WAL lock"},
			})
			writeFakeTurnNotification(writeFrame, "turn/completed", threadID, "turn-oneshot-2", "completed")
		} else {
			writeFrame(map[string]any{
				"method": "turn/completed",
				"params": map[string]any{
					"threadId": threadID,
					"turn": map[string]any{
						"id":     "turn-oneshot-2",
						"status": "failed",
						"error":  map[string]any{"message": "server request was not rejected"},
					},
				},
			})
		}

	case "oneshot_failed":
		writeFakeTurnStartResult(writeFrame, req.ID, "turn-oneshot-3")
		writeFakeTurnNotification(writeFrame, "turn/started", threadID, "turn-oneshot-3", "inProgress")
		writeFrame(map[string]any{
			"method": "turn/completed",
			"params": map[string]any{
				"threadId": threadID,
				"turn": map[string]any{
					"id":     "turn-oneshot-3",
					"status": "failed",
					"error":  map[string]any{"message": "model quota exceeded"},
				},
			},
		})

	case "provider_error_then_completion":
		if bytes.Contains(req.Params, []byte("queued-turn")) {
			writeFakeTurnStartResult(writeFrame, req.ID, "turn-b")
			writeFakeTurnNotification(writeFrame, "turn/started", threadID, "turn-b", "inProgress")
			writeFakeTurnNotification(writeFrame, "turn/completed", threadID, "turn-b", "completed")
			return
		}
		writeFakeTurnStartResult(writeFrame, req.ID, "turn-a")
		writeFakeTurnNotification(writeFrame, "turn/started", threadID, "turn-a", "inProgress")
		writeError := func(thread, turn, message string, retry bool) {
			writeFrame(map[string]any{
				"method": "error",
				"params": map[string]any{
					"threadId": thread, "turnId": turn, "willRetry": retry,
					"error": map[string]any{"message": message, "codexErrorInfo": "other"},
				},
			})
		}
		writeError(threadID, "turn-a", "Provider refused request", false)
		writeError(threadID, "turn-a", "Retrying", true)
		writeError(threadID, "foreign-turn", "Foreign turn error", false)
		writeError("foreign-thread", "turn-a", "Foreign thread error", false)
		writeError(threadID, "", "No turn ID", false)
		writeFakeTurnNotification(writeFrame, "turn/completed", "foreign-thread", "turn-a", "failed")
		writeFakeTurnNotification(writeFrame, "turn/completed", threadID, "foreign-turn", "failed")
		writeFrame(map[string]any{
			"method": "item/agentMessage/delta",
			"params": map[string]any{"threadId": threadID, "turnId": "turn-a", "delta": "After error"},
		})
		for {
			if _, err := os.Stat(releasePath); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		writeFakeTurnNotification(writeFrame, "turn/completed", threadID, "turn-a", "failed")
		writeFakeTurnNotification(writeFrame, "turn/completed", threadID, "turn-a", "failed")

	case "invalid_turn_start_response":
		if bytes.Contains(req.Params, []byte("invalid-ack-turn")) {
			for {
				if _, err := os.Stat(releasePath); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			var response map[string]json.RawMessage
			if err := json.Unmarshal([]byte(os.Getenv("ZAVOD_CODEX_TURN_START_RESPONSE")), &response); err != nil {
				os.Exit(2)
			}
			response["id"] = req.ID
			writeFrame(response)
		} else {
			writeFakeTurnStartResult(writeFrame, req.ID, "turn-replacement")
			writeFakeTurnNotification(writeFrame, "turn/completed", threadID, "turn-replacement", "completed")
		}
	case "null_interrupt_result":
		writeFakeTurnStartResult(writeFrame, req.ID, "turn-delayed-1")

	case "malformed_frame", "oversized_frame":
		writeFakeTurnStartResult(writeFrame, req.ID, "turn-1")
		writeFakeTurnNotification(writeFrame, "turn/started", threadID, "turn-1", "inProgress")
		if bytes.Contains(req.Params, []byte("active-turn")) {
			for {
				if _, err := os.Stat(releasePath); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			frame := []byte("{broken json}\n")
			if scenario == "oversized_frame" {
				frame = append(bytes.Repeat([]byte("x"), transport.DefaultMaxFrameBytes), '\n')
			}
			_, _ = os.Stdout.Write(frame)
		} else {
			writeFakeTurnNotification(writeFrame, "turn/completed", threadID, "turn-1", "completed")
		}

	case "crash_after_turn_start":
		if markerPath != "" {
			_ = os.WriteFile(markerPath, []byte("received"), 0o600)
		}
		os.Exit(1)

	case "hang_turn_start":
		if markerPath != "" {
			_ = os.WriteFile(markerPath, []byte("hanging"), 0o600)
		}
		// Never respond to turn/start.
		return

	case "delayed_turn_id":
		if markerPath != "" {
			_ = os.WriteFile(markerPath, []byte("waiting_release"), 0o600)
		}
		if releasePath != "" {
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(releasePath); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		writeFrame(map[string]any{
			"method": "turn/started",
			"params": map[string]any{
				"threadId": threadID,
				"turn":     map[string]any{"id": "turn-delayed-1", "status": "inProgress"},
			},
		})
		writeFrame(map[string]any{
			"id": req.ID,
			"result": map[string]any{
				"turn": map[string]any{"id": "turn-delayed-1", "status": "inProgress"},
			},
		})

	case "rich_events":
		turnID := "turn-1"
		writeFrame(map[string]any{
			"id":     req.ID,
			"result": map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress"}},
		})
		emitRichEventSequence(threadID, turnID, writeFrame)
		if releasePath != "" {
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
				if _, err := os.Stat(releasePath); err == nil {
					writeFrame(map[string]any{
						"method": "serverRequest/resolved",
						"params": map[string]any{"threadId": threadID, "requestId": 901},
					})
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		}

	case "native_turn_mapping":
		turnID := "native-99"
		writeFrame(map[string]any{
			"id":     req.ID,
			"result": map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress"}},
		})
		emitRichEventSequence(threadID, turnID, writeFrame)

	case "async_questions":
		const turn = "turn-delayed-1"
		writeFakeTurnStartResult(writeFrame, req.ID, turn)
		writeFakeTurnNotification(writeFrame, "turn/started", threadID, turn, "inProgress")
		for _, id := range []string{"a", "a", "b", "c", "d"} {
			writeFrame(map[string]any{"method": "item/completed", "params": map[string]any{
				"threadId": threadID, "turnId": turn,
				"item": map[string]any{
					"id": id, "type": "agentMessage", "delivery": "async", "text": "Question " + id,
					"questions": []any{map[string]string{"title": "Question " + id}},
				},
			}})
		}

	case "dialogs_protocol":
		turnID := "turn-dlg-1"
		writeFrame(map[string]any{
			"id":     req.ID,
			"result": map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress"}},
		})
		// Distinct server requests receive distinct UUID RequestIDs.
		writeFrame(map[string]any{
			"id":     1,
			"method": "item/commandExecution/requestApproval",
			"params": map[string]any{
				"threadId": threadID,
				"turnId":   turnID,
				"itemId":   "cmd-a",
				"command":  "git status",
				"availableDecisions": []any{
					"accept",
					"acceptForSession",
					map[string]any{
						"acceptWithExecpolicyAmendment": map[string]any{
							"execpolicy_amendment": []string{"git", "status"},
						},
					},
					"decline",
					"cancel",
				},
			},
		})
		writeFrame(map[string]any{
			"id":     4,
			"method": "item/fileChange/requestApproval",
			"params": map[string]any{
				"threadId":    threadID,
				"turnId":      turnID,
				"itemId":      "fc-default",
				"startedAtMs": 1,
			},
		})
		// Permissions approval dialog.
		writeFrame(map[string]any{
			"id":     2,
			"method": "item/permissions/requestApproval",
			"params": map[string]any{
				"threadId": threadID,
				"turnId":   turnID,
				"itemId":   "perm-1",
				"permissions": map[string]any{
					"network": map[string]any{"enabled": true},
				},
			},
		})
		// Tool user input dialog with two required questions.
		writeFrame(map[string]any{
			"id":     3,
			"method": "item/tool/requestUserInput",
			"params": map[string]any{
				"threadId": threadID,
				"turnId":   turnID,
				"itemId":   "ui-1",
				"questions": []any{
					map[string]any{"id": "q1", "question": "Choose mode"},
					map[string]any{"id": "q2", "question": "Provide note"},
				},
			},
		})

	case "duplicate_active_dialog_id":
		writeFakeTurnStartResult(writeFrame, req.ID, "turn-dup")
		writeFrame(map[string]any{
			"id":     401,
			"method": "item/commandExecution/requestApproval",
			"params": map[string]any{
				"threadId": threadID, "turnId": "turn-dup", "itemId": "cmd-dup-1", "command": "echo first",
			},
		})
		if releasePath != "" {
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
				if _, err := os.Stat(releasePath); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		switch {
		case bytes.Contains(req.Params, []byte("unknown")):
			writeFrame(map[string]any{"id": 401, "method": "item/tool/call", "params": map[string]any{}})
		case bytes.Contains(req.Params, []byte("secret")):
			writeFrame(map[string]any{
				"id": 401, "method": "item/tool/requestUserInput",
				"params": map[string]any{
					"threadId": threadID, "turnId": "turn-dup",
					"questions": []any{map[string]any{"id": "tok", "question": "Token", "isSecret": true}},
				},
			})
		default:
			writeFrame(map[string]any{
				"id":     401,
				"method": "item/commandExecution/requestApproval",
				"params": map[string]any{
					"threadId": threadID, "turnId": "turn-dup", "itemId": "cmd-dup-2", "command": "echo second",
				},
			})
		}

	case "reuse_dialog_id":
		writeFakeTurnStartResult(writeFrame, req.ID, "turn-reuse")
		writeFrame(map[string]any{
			"id":     402,
			"method": "item/commandExecution/requestApproval",
			"params": map[string]any{
				"threadId": threadID, "turnId": "turn-reuse", "itemId": "cmd-reuse-1", "command": "echo first",
			},
		})

	case "native_dialogs":
		turnID := "native-dialog-turn"
		writeFrame(map[string]any{
			"id":     req.ID,
			"result": map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress"}},
		})
		for _, fixture := range []struct {
			id, method, params string
		}{
			{"command-default", "item/commandExecution/requestApproval", `{"itemId":"command-default","startedAtMs":1,"command":"git status","availableDecisions":null}`},
			{"command-restricted", "item/commandExecution/requestApproval", `{"itemId":"command-restricted","startedAtMs":1,"command":"git status","availableDecisions":["cancel","accept"]}`},
			{"command-empty", "item/commandExecution/requestApproval", `{"itemId":"command-empty","startedAtMs":1,"command":"git status","availableDecisions":[]}`},
			{"form", "mcpServer/elicitation/request", `{"mode":"form","serverName":"tracker","message":"Select project","requestedSchema":{"type":"object","properties":{"name":{"type":"string","minLength":1}},"required":["name"]}}`},
			{"decline", "mcpServer/elicitation/request", `{"mode":"form","serverName":"tracker","message":"Select project","requestedSchema":{"type":"object","properties":{}}}`},
			{"cancel", "mcpServer/elicitation/request", `{"mode":"form","serverName":"tracker","message":"Select project","requestedSchema":{"type":"object","properties":{}}}`},
			{"url", "mcpServer/elicitation/request", `{"mode":"url","serverName":"tracker","message":"Sign in","elicitationId":"sign-in","url":"https://tracker.example/sign-in"}`},
			{"unsupported-form", "mcpServer/elicitation/request", `{"mode":"form","serverName":"tracker","message":"Select project","requestedSchema":{"type":"object","properties":{"nested":{"type":"object"}}}}`},
			{"unsupported-url", "mcpServer/elicitation/request", `{"mode":"url","serverName":"tracker","message":"Read file","elicitationId":"file","url":"file:///tmp/report"}`},
			{"dynamic-tool", "item/tool/call", `{}`},
			{"auth-refresh", "account/chatgptAuthTokens/refresh", `{}`},
			{"attestation", "attestation/generate", `{}`},
			{"current-time", "currentTime/read", `{}`},
		} {
			var params map[string]any
			_ = json.Unmarshal([]byte(fixture.params), &params)
			params["threadId"], params["turnId"] = threadID, turnID
			writeFrame(map[string]any{"id": fixture.id, "method": fixture.method, "params": params})
		}

	case "legacy_and_secret_dialogs":
		turnID := "turn-legacy-1"
		writeFrame(map[string]any{
			"id":     req.ID,
			"result": map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress"}},
		})
		writeFrame(map[string]any{
			"id":     101,
			"method": "execCommandApproval",
			"params": map[string]any{
				"threadId": threadID,
				"turnId":   turnID,
				"command":  []string{"git", "push"},
			},
		})
		writeFrame(map[string]any{
			"id":     102,
			"method": "applyPatchApproval",
			"params": map[string]any{
				"threadId": threadID,
				"turnId":   turnID,
				"changes":  map[string]any{},
			},
		})
		writeFrame(map[string]any{
			"id":     103,
			"method": "execCommandApproval",
			"params": map[string]any{
				"threadId": threadID,
				"turnId":   turnID,
				"command":  []string{"rm", "-rf", "tmp"},
			},
		})
		writeFrame(map[string]any{
			"id":     104,
			"method": "item/permissions/requestApproval",
			"params": map[string]any{
				"threadId": threadID,
				"turnId":   turnID,
				"itemId":   "perm-sub",
				"permissions": map[string]any{
					"network":    map[string]any{"enabled": true},
					"fileSystem": map[string]any{"read": []string{"/repo/a", "/repo/b"}},
				},
			},
		})
		writeFrame(map[string]any{
			"id":     105,
			"method": "item/permissions/requestApproval",
			"params": map[string]any{
				"threadId": threadID,
				"turnId":   turnID,
				"itemId":   "perm-deny",
				"permissions": map[string]any{
					"network": map[string]any{"enabled": true},
				},
			},
		})
		writeFrame(map[string]any{
			"id":     107,
			"method": "item/permissions/requestApproval",
			"params": map[string]any{
				"threadId":    threadID,
				"turnId":      turnID,
				"itemId":      "perm-rules",
				"permissions": json.RawMessage(`{"fileSystem":{"globScanMaxDepth":3,"entries":[{"access":"read","path":{"type":"path","path":"/repo/a"}},{"access":"deny","path":{"type":"glob_pattern","pattern":"/repo/a/**/.env"}}]}}`),
			},
		})
		writeFrame(map[string]any{
			"id":     106,
			"method": "item/tool/requestUserInput",
			"params": map[string]any{
				"threadId": threadID,
				"turnId":   turnID,
				"itemId":   "ui-secret",
				"questions": []any{
					map[string]any{"id": "api_key", "question": "Enter API token", "isSecret": true},
				},
			},
		})

	case "dialog_open_refusals":
		turnID := "turn-refuse-1"
		writeFrame(map[string]any{
			"id":     req.ID,
			"result": map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress"}},
		})
		writeFrame(map[string]any{
			"id":     201,
			"method": "item/commandExecution/requestApproval",
			"params": map[string]any{"threadId": threadID, "turnId": turnID, "itemId": "cmd-r"},
		})
		writeFrame(map[string]any{
			"id":     202,
			"method": "execCommandApproval",
			"params": map[string]any{"threadId": threadID, "turnId": turnID, "command": []string{"echo", "hi"}},
		})
		writeFrame(map[string]any{
			"id":     203,
			"method": "item/permissions/requestApproval",
			"params": map[string]any{
				"threadId":    threadID,
				"turnId":      turnID,
				"itemId":      "perm-r",
				"permissions": map[string]any{"network": map[string]any{"enabled": true}},
			},
		})
		writeFrame(map[string]any{
			"id":     "204",
			"method": "item/tool/requestUserInput",
			"params": map[string]any{
				"threadId":  threadID,
				"turnId":    turnID,
				"itemId":    "ui-r",
				"questions": []any{map[string]any{"id": "q1", "question": "Name?"}},
			},
		})

		writeFrame(map[string]any{
			"id":     "205",
			"method": "mcpServer/elicitation/request",
			"params": map[string]any{
				"threadId": threadID, "turnId": turnID, "serverName": "tracker",
				"mode": "form", "message": "Enter name",
				"requestedSchema": json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}}}`),
			},
		})

	case "stall_stdin_after_turn_start":
		writeFrame(map[string]any{
			"id":     req.ID,
			"result": map[string]any{"turn": map[string]any{"id": "turn-known-1", "status": "inProgress"}},
		})
		writeFrame(map[string]any{
			"method": "turn/started",
			"params": map[string]any{
				"threadId": threadID,
				"turn":     map[string]any{"id": "turn-known-1", "status": "inProgress"},
			},
		})
		signal.Ignore(syscall.SIGTERM)
		// Consume one byte to acknowledge the steer, then leave the rest blocked in the pipe.
		if _, err := reader.ReadByte(); err != nil {
			return
		}
		if markerPath != "" {
			_ = os.WriteFile(markerPath, []byte("partial"), 0o600)
		}
		if releasePath != "" {
			// When releasePath is configured, wait for release signal before emitting a server request
			// so the test can confirm OnDialogOpen refusal failure closes the wedged session.
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(releasePath); err == nil {
					writeFrame(map[string]any{
						"id":     301,
						"method": "item/commandExecution/requestApproval",
						"params": map[string]any{"threadId": threadID, "turnId": "turn-known-1", "itemId": "cmd-wedged"},
					})
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		time.Sleep(60 * time.Second)
		os.Exit(0)

	case "runtime_settings_seam":
		switch {
		case bytes.Contains(req.Params, []byte("turn-2")):
			writeFakeTurnStartResult(writeFrame, req.ID, "turn-2")
			writeFakeTurnNotification(writeFrame, "turn/completed", threadID, "turn-2", "completed")
		case bytes.Contains(req.Params, []byte("turn-3")):
			writeFrame(map[string]any{
				"method": "thread/settings/updated",
				"params": map[string]any{
					"threadId":       threadID,
					"threadSettings": map[string]any{"model": "gpt-5.4-mini"},
				},
			})
			writeFakeTurnStartResult(writeFrame, req.ID, "turn-3")
			writeFakeTurnNotification(writeFrame, "turn/started", threadID, "turn-3", "inProgress")
			writeFakeTurnNotification(writeFrame, "turn/completed", threadID, "turn-3", "completed")
		default:
			writeFrame(map[string]any{
				"method": "thread/settings/updated",
				"params": map[string]any{
					"threadId": threadID,
					"threadSettings": map[string]any{
						"model":          "gpt-5.4",
						"effort":         "high",
						"approvalPolicy": "on-request",
						"sandboxPolicy": map[string]any{
							"type":          "workspaceWrite",
							"writableRoots": []string{"/repo"},
							"networkAccess": false,
						},
						"unknownFutureField": map[string]any{"v": 1},
					},
				},
			})
			writeFakeTurnStartResult(writeFrame, req.ID, "turn-1")
			writeFakeTurnNotification(writeFrame, "turn/started", threadID, "turn-1", "inProgress")
			writeFrame(map[string]any{
				"method": "thread/started",
				"params": map[string]any{
					"thread": map[string]any{"id": "sub-thread-rs", "parentThreadId": threadID},
				},
			})
			writeFrame(map[string]any{
				"method": "thread/settings/updated",
				"params": map[string]any{
					"threadId":       "sub-thread-rs",
					"threadSettings": map[string]any{"model": "gpt-5.3-codex", "effort": "low"},
				},
			})
			writeFakeTurnNotification(writeFrame, "turn/started", "sub-thread-rs", "sub-turn-1", "inProgress")
			writeFakeTurnNotification(writeFrame, "turn/completed", "sub-thread-rs", "sub-turn-1", "completed")
			writeFakeTurnNotification(writeFrame, "turn/completed", threadID, "turn-1", "completed")
		}

	default:
		writeFrame(map[string]any{
			"id":     req.ID,
			"result": map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}},
		})
		writeFrame(map[string]any{
			"method": "turn/started",
			"params": map[string]any{
				"threadId": threadID,
				"turn":     map[string]any{"id": "turn-1", "status": "inProgress"},
			},
		})
	}
}

func emitRichEventSequence(threadID, turnID string, writeFrame func(any)) {
	writeFrame(map[string]any{
		"method": "turn/started",
		"params": map[string]any{"threadId": threadID, "turn": map[string]any{"id": turnID, "status": "inProgress"}},
	})
	writeFrame(map[string]any{
		"method": "item/reasoning/summaryTextDelta",
		"params": map[string]any{"threadId": threadID, "turnId": turnID, "itemId": "rs-1", "delta": "Checking files..."},
	})
	writeFrame(map[string]any{
		"method": "item/completed",
		"params": map[string]any{
			"threadId": threadID,
			"turnId":   turnID,
			"item": map[string]any{
				"type":    "reasoning",
				"id":      "rs-1",
				"summary": []string{"Checking files..."},
				"content": []string{},
			},
		},
	})
	writeFrame(map[string]any{
		"method": "item/started",
		"params": map[string]any{
			"threadId": threadID,
			"turnId":   turnID,
			"item": map[string]any{
				"type":    "commandExecution",
				"id":      "cmd-1",
				"command": "ls -la",
				"cwd":     "/repo",
				"status":  "inProgress",
			},
		},
	})
	writeFrame(map[string]any{
		"method": "item/commandExecution/outputDelta",
		"params": map[string]any{"threadId": threadID, "turnId": turnID, "itemId": "cmd-1", "delta": "README.md\n"},
	})
	writeFrame(map[string]any{
		"method": "item/completed",
		"params": map[string]any{
			"threadId": threadID,
			"turnId":   turnID,
			"item": map[string]any{
				"type":             "commandExecution",
				"id":               "cmd-1",
				"command":          "ls -la",
				"cwd":              "/repo",
				"status":           "completed",
				"aggregatedOutput": "README.md\nmain.go\n",
				"exitCode":         0,
			},
		},
	})
	// Subagent spawn + child message routed to child stream.
	writeFrame(map[string]any{
		"method": "item/started",
		"params": map[string]any{
			"threadId": threadID,
			"turnId":   turnID,
			"item": map[string]any{
				"type":              "collabAgentToolCall",
				"id":                "collab-1",
				"tool":              "spawnAgent",
				"status":            "inProgress",
				"senderThreadId":    threadID,
				"receiverThreadIds": []string{"sub-thread-1"},
				"prompt":            "Inspect tests",
				"model":             "gpt-5.3-codex",
			},
		},
	})
	writeFrame(map[string]any{
		"method": "thread/started",
		"params": map[string]any{
			"thread": map[string]any{
				"id":             "sub-thread-1",
				"parentThreadId": threadID,
				"agentNickname":  "tester",
				"model":          "gpt-5.3-codex",
			},
		},
	})
	writeFrame(map[string]any{
		"method": "item/agentMessage/delta",
		"params": map[string]any{"threadId": "sub-thread-1", "turnId": "sub-turn-1", "itemId": "sm-1", "delta": "subagent output"},
	})
	// Server-initiated approval dialogs (one answered, one server-resolved/cancelled).
	writeFrame(map[string]any{
		"id":     901,
		"method": "item/commandExecution/requestApproval",
		"params": map[string]any{
			"threadId": threadID,
			"turnId":   turnID,
			"itemId":   "cmd-2",
			"command":  "rm -rf build",
			"cwd":      "/repo",
		},
	})
	writeFrame(map[string]any{
		"id":     "dlg-cancel-1",
		"method": "item/fileChange/requestApproval",
		"params": map[string]any{
			"threadId": threadID,
			"turnId":   turnID,
			"itemId":   "fc-1",
		},
	})
	writeFrame(map[string]any{
		"method": "serverRequest/resolved",
		"params": map[string]any{
			"threadId":  threadID,
			"requestId": "dlg-cancel-1",
		},
	})
	writeFrame(map[string]any{
		"method": "item/agentMessage/delta",
		"params": map[string]any{"threadId": threadID, "turnId": turnID, "itemId": "msg-1", "delta": "Done!"},
	})
	writeFrame(map[string]any{
		"method": "thread/tokenUsage/updated",
		"params": map[string]any{
			"threadId": threadID,
			"turnId":   turnID,
			"tokenUsage": map[string]any{
				"last": map[string]any{
					"inputTokens":           120,
					"cachedInputTokens":     40,
					"cacheWriteInputTokens": 10,
					"outputTokens":          55,
				},
			},
		},
	})
	writeFrame(map[string]any{
		"method": "turn/completed",
		"params": map[string]any{
			"threadId": threadID,
			"turn":     map[string]any{"id": turnID, "status": "completed"},
		},
	})
}

type recordingSink struct {
	mu              sync.Mutex
	events          []domain.NewStreamEvent
	streams         []domain.Stream
	dialogs         []domain.Dialog
	canceledDialogs []string
	dialogOpenErr   error
	exitCalled      bool
	exitLaunchID    int64
	exitErr         error
	notifyCh        chan struct{}
}

func newRecordingSink() *recordingSink {
	return &recordingSink{notifyCh: make(chan struct{}, 64)}
}

func (s *recordingSink) signal() {
	select {
	case s.notifyCh <- struct{}{}:
	default:
	}
}

func (s *recordingSink) OnEvent(_ context.Context, event domain.NewStreamEvent) error {
	s.mu.Lock()
	s.events = append(s.events, event)
	s.mu.Unlock()
	s.signal()
	return nil
}

func (s *recordingSink) OnStreamUpsert(_ context.Context, stream domain.Stream) error {
	s.mu.Lock()
	s.streams = append(s.streams, stream)
	s.mu.Unlock()
	s.signal()
	return nil
}

func (s *recordingSink) OnDialogOpen(_ context.Context, dialog domain.Dialog) error {
	s.mu.Lock()
	openErr := s.dialogOpenErr
	if openErr == nil {
		s.dialogs = append(s.dialogs, dialog)
	}
	s.mu.Unlock()
	s.signal()
	return openErr
}

func (s *recordingSink) OnDialogCancel(_ context.Context, requestID string) error {
	s.mu.Lock()
	s.canceledDialogs = append(s.canceledDialogs, requestID)
	s.mu.Unlock()
	s.signal()
	return nil
}

func (s *recordingSink) OnProcessExit(_ context.Context, launchAttemptID int64, err error) {
	s.mu.Lock()
	s.exitCalled = true
	s.exitLaunchID = launchAttemptID
	s.exitErr = err
	s.mu.Unlock()
	s.signal()
}

func testCodexModels() []domain.ModelInfo {
	levels := []string{"low", "medium", "high", "xhigh"}
	return []domain.ModelInfo{
		{ID: "gpt-5.4", DisplayName: "GPT-5.4", ThinkingLevels: append([]string(nil), levels...)},
		{ID: "gpt-5.3-codex", DisplayName: "GPT-5.3 Codex", ThinkingLevels: append([]string(nil), levels...)},
		{ID: "gpt-5.2-codex", DisplayName: "GPT-5.2 Codex", ThinkingLevels: append([]string(nil), levels...)},
		{ID: "o3", DisplayName: "o3", ThinkingLevels: []string{"low", "medium", "high"}},
	}
}

func fakeDriver(scenario string, extraEnv map[string]string) *codex.Driver {
	env := map[string]string{
		"ZAVOD_CODEX_HELPER_SCENARIO": scenario,
	}
	for k, v := range extraEnv {
		env[k] = v
	}
	return codex.New(codex.Config{
		BinaryPath:       os.Args[0],
		BaseArgs:         []string{"-test.run=^TestHelperCodexProcess$"},
		ExtraEnv:         env,
		CloseGrace:       100 * time.Millisecond,
		InitTimeout:      5 * time.Second,
		InterruptTimeout: 250 * time.Millisecond,
		Models:           testCodexModels(),
	})
}

func handleFakeModelList(scenario string, req fakeReq, releasePath string, writeFrame func(any)) {
	switch scenario {
	case "model_list_paginated":
		var p struct {
			Cursor string `json:"cursor"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if p.Cursor == "" {
			if releasePath != "" {
				// Optional delay gate for concurrency deduplication tests.
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					if _, err := os.Stat(releasePath); err == nil {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			writeFrame(map[string]any{
				"id": req.ID,
				"result": map[string]any{
					"data": []map[string]any{
						{
							"id":          "gpt-6.2-astra",
							"model":       "gpt-6.2-astra",
							"displayName": "GPT-6.2-Astra",
							"hidden":      false,
							"isDefault":   false,
							"supportedReasoningEfforts": []map[string]any{
								{"reasoningEffort": "low", "description": "Fast"},
								{"reasoningEffort": "high", "description": "Deep"},
							},
							"defaultReasoningEffort": "high",
						},
						{
							"id":          "secret-internal",
							"model":       "secret-internal",
							"displayName": "Hidden Model",
							"hidden":      true,
							"isDefault":   false,
						},
						{
							"id":          "",
							"model":       "fallback-model-id",
							"displayName": "",
							"hidden":      false,
							"isDefault":   false,
							"supportedReasoningEfforts": []map[string]any{
								{"reasoningEffort": "medium"},
								{"reasoningEffort": "medium"},
							},
						},
					},
					"nextCursor": "page-2",
				},
			})
			return
		}
		if p.Cursor == "page-2" {
			writeFrame(map[string]any{
				"id": req.ID,
				"result": map[string]any{
					"data": []map[string]any{
						{
							"id":          "gpt-6.2-sol",
							"model":       "gpt-6.2-sol",
							"displayName": "GPT-6.2-Sol",
							"hidden":      false,
							"isDefault":   true,
							"supportedReasoningEfforts": []map[string]any{
								{"reasoningEffort": "low"},
								{"reasoningEffort": "medium"},
								{"reasoningEffort": "xhigh"},
							},
							"defaultReasoningEffort": "low",
						},
					},
					"nextCursor": nil,
				},
			})
			return
		}
		writeFrame(map[string]any{
			"id":     req.ID,
			"result": map[string]any{"data": []any{}, "nextCursor": nil},
		})

	case "model_list_error":
		writeFrame(map[string]any{
			"id": req.ID,
			"error": map[string]any{
				"code":    -32601,
				"message": "model/list unavailable",
			},
		})

	case "model_list_all_hidden":
		writeFrame(map[string]any{
			"id": req.ID,
			"result": map[string]any{
				"data": []map[string]any{
					{"id": "hidden-only", "model": "hidden-only", "displayName": "Hidden", "hidden": true},
				},
				"nextCursor": nil,
			},
		})

	case "model_list_hang":
		time.Sleep(10 * time.Second)

	case "model_list_recover":
		if releasePath == "" {
			writeFrame(map[string]any{
				"id":    req.ID,
				"error": map[string]any{"code": -32000, "message": "not ready"},
			})
			return
		}
		if _, err := os.Stat(releasePath); err != nil {
			writeFrame(map[string]any{
				"id":    req.ID,
				"error": map[string]any{"code": -32000, "message": "temporarily unavailable"},
			})
			return
		}
		writeFrame(map[string]any{
			"id": req.ID,
			"result": map[string]any{
				"data": []map[string]any{
					{
						"id":          "gpt-6.2-recovered",
						"model":       "gpt-6.2-recovered",
						"displayName": "GPT-6.2-Recovered",
						"hidden":      false,
						"isDefault":   true,
						"supportedReasoningEfforts": []map[string]any{
							{"reasoningEffort": "medium"},
						},
					},
				},
				"nextCursor": nil,
			},
		})

	case "model_list_control":
		state, _ := os.ReadFile(releasePath)
		switch strings.TrimSpace(string(state)) {
		case "fail":
			writeFrame(map[string]any{
				"id":    req.ID,
				"error": map[string]any{"code": -32000, "message": "temporary outage"},
			})
		case "empty":
			writeFrame(map[string]any{
				"id":     req.ID,
				"result": map[string]any{"data": []any{}, "nextCursor": nil},
			})
		case "updated":
			writeFrame(map[string]any{
				"id": req.ID,
				"result": map[string]any{
					"data": []map[string]any{
						{
							"id":          "gpt-7.0-next",
							"model":       "gpt-7.0-next",
							"displayName": "GPT-7.0-Next",
							"hidden":      false,
							"isDefault":   true,
							"supportedReasoningEfforts": []map[string]any{
								{"reasoningEffort": "medium"},
								{"reasoningEffort": "high"},
							},
							"defaultReasoningEffort": "high",
						},
					},
					"nextCursor": nil,
				},
			})
		default:
			writeFrame(map[string]any{
				"id": req.ID,
				"result": map[string]any{
					"data": []map[string]any{
						{
							"id":          "gpt-6.2-sol",
							"model":       "gpt-6.2-sol",
							"displayName": "GPT-6.2-Sol",
							"hidden":      false,
							"isDefault":   true,
							"supportedReasoningEfforts": []map[string]any{
								{"reasoningEffort": "low"},
								{"reasoningEffort": "high"},
							},
							"defaultReasoningEffort": "low",
						},
					},
					"nextCursor": nil,
				},
			})
		}

	case "model_list_service_tiers":
		state := ""
		if releasePath != "" {
			if raw, err := os.ReadFile(releasePath); err == nil {
				state = strings.TrimSpace(string(raw))
			}
		}
		solTiers := []map[string]any{
			{"id": "priority", "name": "Fast", "description": "2x speed, increased usage"},
			{"id": "ultrafast", "name": "Ultrafast", "description": "The fastest available responses"},
			{"id": "priority", "name": "Duplicate", "description": "Should be ignored"},
			{"id": "", "name": "Empty", "description": "Should be ignored"},
		}
		solDefaultTier := "default"
		if state == "tiers_v2" {
			solTiers = []map[string]any{
				{"id": "priority", "name": "Fast", "description": "2x speed, increased usage"},
			}
			solDefaultTier = "priority"
		}
		writeFrame(map[string]any{
			"id": req.ID,
			"result": map[string]any{
				"data": []map[string]any{
					{
						"id":                 "gpt-6.2-sol",
						"model":              "gpt-6.2-sol",
						"displayName":        "GPT-6.2-Sol",
						"hidden":             false,
						"isDefault":          true,
						"serviceTiers":       solTiers,
						"defaultServiceTier": solDefaultTier,
						"supportedReasoningEfforts": []map[string]any{
							{"reasoningEffort": "medium"},
							{"reasoningEffort": "high"},
						},
						"defaultReasoningEffort": "medium",
					},
					{
						"id":          "gpt-6.3-astra",
						"model":       "gpt-6.3-astra",
						"displayName": "GPT-6.3-Astra",
						"hidden":      false,
						"isDefault":   false,
						"serviceTiers": []map[string]any{
							{"id": "priority", "name": "Fast", "description": "2x speed, increased usage"},
						},
						"defaultServiceTier": "priority",
						"supportedReasoningEfforts": []map[string]any{
							{"reasoningEffort": "high"},
						},
					},
					{
						"id":          "gpt-5.3-mini",
						"model":       "gpt-5.3-mini",
						"displayName": "GPT-5.3-Mini",
						"hidden":      false,
						"isDefault":   false,
					},
				},
				"nextCursor": nil,
			},
		})
	}
}
