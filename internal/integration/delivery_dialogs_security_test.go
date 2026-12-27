package integration_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	drivertransport "github.com/kaktusss123/zavod-next/internal/driver/transport"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/workspace"
	"github.com/kaktusss123/zavod-next/internal/zavodmcp"
)

func TestMain(m *testing.M) {
	drivertransport.MaybeRunWatchdog()
	if os.Getenv("ZAVOD_TEST_FAKE_PI_RPC") == "1" {
		runFakePiOneShotRPC()
		os.Exit(0)
	}
	// Real harnesses start this test executable as the session MCP server.
	if len(os.Args) == 4 && os.Args[1] == "mcp" && os.Args[2] == "--session-dir" {
		if err := zavodmcp.Serve(context.Background(), os.Args[3], os.Getenv("ZAVOD_TEST_MCP_SOCKET")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestHelperIntegrationCodexProcess simulates codex app-server over NDJSON stdio for real end-to-end integration tests.
func TestHelperIntegrationCodexProcess(t *testing.T) {
	scenario := os.Getenv("ZAVOD_INTEGRATION_CODEX_SCENARIO")
	if scenario == "" {
		return
	}
	runIntegrationFakeCodex(scenario)
	os.Exit(0)
}

func runIntegrationFakeCodex(scenario string) {
	logDir := os.Getenv("ZAVOD_INTEGRATION_CODEX_LOG_DIR")
	releaseFile := os.Getenv("ZAVOD_INTEGRATION_RELEASE_FILE")
	pidFile := os.Getenv("ZAVOD_INTEGRATION_PID_FILE")
	stdinMarker := os.Getenv("ZAVOD_INTEGRATION_STDIN_MARKER")
	turnStdinLogPath := os.Getenv("ZAVOD_INTEGRATION_STDIN_LOG")

	if path := os.Getenv("ZAVOD_INTEGRATION_DESCENDANT_PID_FILE"); path != "" {
		descendant := exec.Command("sleep", "60")
		if err := descendant.Start(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "start CLI descendant: %v\n", err)
			return
		}
		defer func() {
			_ = descendant.Process.Kill()
			_ = descendant.Wait()
		}()
		if err := os.WriteFile(path, []byte(fmt.Sprint(descendant.Process.Pid)), 0o600); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "record CLI descendant: %v\n", err)
			return
		}
	}

	var logFile *os.File
	if logDir != "" {
		path := filepath.Join(logDir, fmt.Sprintf("proc-%d.jsonl", os.Getpid()))
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			logFile = f
			defer func() { _ = f.Close() }()
		}
	}
	var turnStdinLog *os.File
	if turnStdinLogPath != "" {
		if f, err := os.OpenFile(turnStdinLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			turnStdinLog = f
			defer func() { _ = f.Close() }()
		}
	}

	var outMu sync.Mutex
	writeFrame := func(v any) {
		raw, _ := json.Marshal(v)
		outMu.Lock()
		_, _ = os.Stdout.Write(append(raw, '\n'))
		outMu.Unlock()
	}
	appendLog := func(line string) {
		if logFile != nil {
			_, _ = logFile.WriteString(line + "\n")
			_ = logFile.Sync()
		}
	}
	appendTurnStdin := func(raw []byte) {
		if turnStdinLog != nil {
			_, _ = turnStdinLog.Write(raw)
			_ = turnStdinLog.Sync()
		}
	}
	writePID := func() {
		if pidFile != "" {
			tmp := pidFile + ".tmp"
			if os.WriteFile(tmp, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600) == nil {
				_ = os.Rename(tmp, pidFile)
			}
		}
	}

	type rpcMsg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}

	var input io.Reader = os.Stdin
	if scenario == "record_stop_write" && turnStdinLog != nil {
		input = io.TeeReader(input, turnStdinLog)
	}
	reader := bufio.NewReaderSize(input, 256*1024)
	threadID := fmt.Sprintf("thread-int-%d", os.Getpid())
	turnCount := 0
	dialogResponses := 0
	gotSecretErr := false
	gotLegacyResult := false

	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimRight(string(line), "\r\n")
			appendLog(trimmed)

			var msg rpcMsg
			if json.Unmarshal(line, &msg) != nil {
				continue
			}

			// Client response to server-initiated dialog request.
			if msg.Method == "" && len(msg.ID) > 0 {
				switch scenario {
				case "native_forms_and_children":
					if string(msg.ID) == `"form"` {
						writeFrame(map[string]any{
							"method": "turn/completed",
							"params": json.RawMessage(`{"threadId":"child-a","turn":{"id":"child-turn","status":"completed","items":[],"error":null}}`),
						})
					}
				case "dialogs_and_parallel_id_collision":
					dialogResponses++
					if dialogResponses == 3 {
						writeFrame(map[string]any{
							"method": "item/agentMessage/delta",
							"params": map[string]any{
								"threadId": threadID,
								"turnId":   "native-dlg-turn",
								"itemId":   "dlg-msg-1",
								"delta":    "dialogs done",
							},
						})
						writeFrame(map[string]any{
							"method": "turn/completed",
							"params": map[string]any{
								"threadId": threadID,
								"turn":     map[string]any{"id": "native-dlg-turn", "status": "completed"},
							},
						})
					}
				case "dialogs_secret_and_legacy":
					if string(bytes.TrimSpace(msg.ID)) == "10" && len(msg.Error) > 0 {
						gotSecretErr = true
					}
					if string(bytes.TrimSpace(msg.ID)) == "11" && len(msg.Result) > 0 {
						gotLegacyResult = true
					}
					if gotSecretErr && gotLegacyResult {
						writeFrame(map[string]any{
							"method": "item/agentMessage/delta",
							"params": map[string]any{
								"threadId": threadID,
								"turnId":   "native-secret-legacy-turn",
								"itemId":   "dlg-msg-secret-legacy",
								"delta":    "secret rejected and legacy answered",
							},
						})
						writeFrame(map[string]any{
							"method": "turn/completed",
							"params": map[string]any{
								"threadId": threadID,
								"turn":     map[string]any{"id": "native-secret-legacy-turn", "status": "completed"},
							},
						})
					}
				}
				continue
			}

			switch msg.Method {
			case "initialize":
				writeFrame(map[string]any{
					"id": msg.ID,
					"result": map[string]any{
						"userAgent":      "codex-fake/0.166.0",
						"codexHome":      "/tmp/codex",
						"platformFamily": "unix",
						"platformOs":     "linux",
					},
				})
			case "initialized":
			case "thread/start", "thread/resume":
				writePID()
				writeFrame(map[string]any{
					"id": msg.ID,
					"result": map[string]any{
						"thread": map[string]any{"id": threadID},
						"model":  "gpt-5.3-codex",
					},
				})
			case "turn/steer":
				if scenario == "async_questions" {
					appendTurnStdin(line)
					writeFrame(map[string]any{"id": msg.ID, "result": map[string]any{"turnId": "ask-turn"}})
				}
				if scenario == "record_stop_write" {
					writeFrame(map[string]any{"id": msg.ID, "result": map[string]any{"turnId": "acked-turn"}})
				}
			case "turn/interrupt":
				if scenario == "record_stop_write" {
					writeFrame(map[string]any{"id": msg.ID, "result": nil})
				}
			case "turn/start":
				if scenario != "record_stop_write" {
					appendTurnStdin(line)
				}
				turnCount++
				var p struct {
					Input []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"input"`
				}
				_ = json.Unmarshal(msg.Params, &p)
				inputText := ""
				for _, it := range p.Input {
					if it.Type == "text" {
						inputText = it.Text
						break
					}
				}

				switch scenario {
				case "async_questions":
					turn := map[string]any{"id": "ask-turn", "status": "inProgress"}
					writeFrame(map[string]any{"id": msg.ID, "result": map[string]any{"turn": turn}})
					writeFrame(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": threadID, "turn": turn}})
					// Codex 0.177.3 emits a rendered message alongside the structured questions.
					item := map[string]any{
						"type": "agentMessage", "id": "call_1", "phase": "final_answer", "delivery": "async",
						"text": "Scope?\n- Report\n- Fix\n- Trim\n- All\nNote?",
						"questions": []any{
							map[string]any{"title": "Scope?", "options": []string{"Report", "Fix", "Trim", "All"}},
							map[string]any{"title": "Note?"},
						},
					}
					for _, method := range []string{"item/started", "item/completed"} {
						writeFrame(map[string]any{"method": method, "params": map[string]any{
							"threadId": threadID, "turnId": "ask-turn", "item": item,
						}})
					}
				case "native_forms_and_children":
					writeNativeFormsAndChildren(writeFrame, threadID, msg.ID)
				case "queue_and_native_turn_id":
					nativeTurnID := fmt.Sprintf("native-turn-%d", turnCount)
					writeFrame(map[string]any{
						"id": msg.ID,
						"result": map[string]any{
							"turn": map[string]any{"id": nativeTurnID, "status": "inProgress"},
						},
					})
					writeFrame(map[string]any{
						"method": "turn/started",
						"params": map[string]any{
							"threadId": threadID,
							"turn":     map[string]any{"id": nativeTurnID, "status": "inProgress"},
						},
					})
					// Emit completion in a goroutine so Turn 1 can wait for releaseFile while stdin stays responsive.
					go func(tid, txt string, num int) {
						if num == 1 && releaseFile != "" {
							deadline := time.Now().Add(5 * time.Second)
							for time.Now().Before(deadline) {
								if _, statErr := os.Stat(releaseFile); statErr == nil {
									break
								}
								time.Sleep(10 * time.Millisecond)
							}
						}
						writeFrame(map[string]any{
							"method": "item/agentMessage/delta",
							"params": map[string]any{
								"threadId": threadID,
								"turnId":   tid,
								"itemId":   fmt.Sprintf("msg-%d", num),
								"delta":    "echo: " + txt,
							},
						})
						writeFrame(map[string]any{
							"method": "turn/completed",
							"params": map[string]any{
								"threadId": threadID,
								"turn":     map[string]any{"id": tid, "status": "completed"},
							},
						})
					}(nativeTurnID, inputText, turnCount)

				case "dialogs_and_parallel_id_collision":
					nativeTurnID := "native-dlg-turn"
					writeFrame(map[string]any{
						"id": msg.ID,
						"result": map[string]any{
							"turn": map[string]any{"id": nativeTurnID, "status": "inProgress"},
						},
					})
					writeFrame(map[string]any{
						"method": "turn/started",
						"params": map[string]any{
							"threadId": threadID,
							"turn":     map[string]any{"id": nativeTurnID, "status": "inProgress"},
						},
					})
					// JSON-RPC id: 1 (identical across parallel sessions!) with custom availableDecisions.
					writeFrame(map[string]any{
						"id":     1,
						"method": "item/commandExecution/requestApproval",
						"params": map[string]any{
							"threadId": threadID,
							"turnId":   nativeTurnID,
							"itemId":   "cmd-1",
							"command":  "git status",
							"availableDecisions": []any{
								"accept",
								map[string]any{
									"acceptWithExecpolicyAmendment": map[string]any{
										"execpolicy_amendment": []string{"git", "status"},
									},
								},
								"decline",
							},
						},
					})
					// Permissions request approval.
					writeFrame(map[string]any{
						"id":     2,
						"method": "item/permissions/requestApproval",
						"params": map[string]any{
							"threadId": threadID,
							"turnId":   nativeTurnID,
							"itemId":   "perm-1",
							"permissions": map[string]any{
								"network": map[string]any{"enabled": true},
							},
						},
					})
					// Tool requestUserInput with two required questions.
					writeFrame(map[string]any{
						"id":     3,
						"method": "item/tool/requestUserInput",
						"params": map[string]any{
							"threadId": threadID,
							"turnId":   nativeTurnID,
							"itemId":   "ui-1",
							"questions": []any{
								map[string]any{"id": "q1", "question": "Mode?"},
								map[string]any{"id": "q2", "question": "Note?"},
							},
						},
					})

				case "dialogs_secret_and_legacy":
					nativeTurnID := "native-secret-legacy-turn"
					writeFrame(map[string]any{
						"id": msg.ID,
						"result": map[string]any{
							"turn": map[string]any{"id": nativeTurnID, "status": "inProgress"},
						},
					})
					writeFrame(map[string]any{
						"method": "turn/started",
						"params": map[string]any{
							"threadId": threadID,
							"turn":     map[string]any{"id": nativeTurnID, "status": "inProgress"},
						},
					})
					// Secret user input question -> driver must natively refuse with JSON-RPC error without opening a dialog.
					writeFrame(map[string]any{
						"id":     10,
						"method": "item/tool/requestUserInput",
						"params": map[string]any{
							"threadId": threadID,
							"turnId":   nativeTurnID,
							"itemId":   "ui-secret",
							"questions": []any{
								map[string]any{"id": "api_key", "question": "Paste API token", "isSecret": true},
							},
						},
					})
					// Legacy execCommandApproval -> expects ReviewDecision (approved | approved_for_session | abort | {denied:{rejection}}).
					writeFrame(map[string]any{
						"id":     11,
						"method": "execCommandApproval",
						"params": map[string]any{
							"threadId": threadID,
							"turnId":   nativeTurnID,
							"callId":   "legacy-call-1",
							"command":  []string{"git", "push"},
							"cwd":      "/tmp",
						},
					})

				case "echo_attachments":
					nativeTurnID := fmt.Sprintf("native-att-turn-%d", turnCount)
					writeFrame(map[string]any{
						"id": msg.ID,
						"result": map[string]any{
							"turn": map[string]any{"id": nativeTurnID, "status": "inProgress"},
						},
					})
					writeFrame(map[string]any{
						"method": "turn/started",
						"params": map[string]any{
							"threadId": threadID,
							"turn":     map[string]any{"id": nativeTurnID, "status": "inProgress"},
						},
					})
					writeFrame(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{
							"threadId": threadID,
							"turnId":   nativeTurnID,
							"itemId":   fmt.Sprintf("att-msg-%d", turnCount),
							"delta":    "attachment received",
						},
					})
					writeFrame(map[string]any{
						"method": "turn/completed",
						"params": map[string]any{
							"threadId": threadID,
							"turn":     map[string]any{"id": nativeTurnID, "status": "completed"},
						},
					})

				case "sigkill_hold_after_ack", "record_stop_write":
					writeFrame(map[string]any{
						"id": msg.ID,
						"result": map[string]any{
							"turn": map[string]any{"id": "acked-turn", "status": "inProgress"},
						},
					})
					if scenario == "sigkill_hold_after_ack" {
						for _, childID := range []string{"active-child", "finished-child"} {
							writeFrame(map[string]any{
								"method": "thread/started",
								"params": map[string]any{"thread": map[string]any{
									"id": childID, "parentThreadId": threadID,
								}},
							})
							writeFrame(map[string]any{
								"method": "turn/started",
								"params": map[string]any{
									"threadId": childID,
									"turn":     map[string]any{"id": childID + "-turn", "status": "inProgress"},
								},
							})
						}
						writeFrame(map[string]any{
							"method": "turn/completed",
							"params": map[string]any{
								"threadId": "finished-child",
								"turn":     map[string]any{"id": "finished-child-turn", "status": "completed"},
							},
						})
					}

				case "sigkill_hold_no_reply":
					// Intentionally never respond to turn/start so the owner process stays blocked
					// right after writing turn/start to stdin until it receives SIGKILL.

				case "stall_stdin_after_turn_start":
					nativeTurnID := "turn-known-1"
					writeFrame(map[string]any{
						"id": msg.ID,
						"result": map[string]any{
							"turn": map[string]any{"id": nativeTurnID, "status": "inProgress"},
						},
					})
					writeFrame(map[string]any{
						"method": "turn/started",
						"params": map[string]any{
							"threadId": threadID,
							"turn":     map[string]any{"id": nativeTurnID, "status": "inProgress"},
						},
					})
					// Consume one byte to acknowledge the steer frame, then leave the rest blocked in the pipe.
					if _, err := reader.ReadByte(); err != nil {
						return
					}
					if stdinMarker != "" {
						_ = os.WriteFile(stdinMarker, []byte("partial"), 0o600)
					}
					// Stay alive without reading stdin or busy-looping until Stop terminates
					// the process; select {} triggers a Go deadlock crash before Stop runs.
					time.Sleep(time.Hour)
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func TestResumeQueueDuringStoppedHandshake(t *testing.T) {
	ctx := context.Background()
	oldHandshake := make(chan struct{})
	releaseHandshake := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseHandshake) })
	drv := newScriptedDriver("codex")
	drv.onStart = func() {
		if drv.startCount.Load() == 1 {
			close(oldHandshake)
			<-releaseHandshake
		}
	}
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() {
		release()
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()
	srv, err := transport.NewServer(transport.Config{Engine: eng, AuthStore: st})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	const sessionsURL = "/api/nodes/local/sessions"
	request := func(url, key, body string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7420"+url, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		return req
	}
	post := func(url, key, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		resp := httptest.NewRecorder()
		srv.ServeHTTP(resp, request(url, key, body))
		if resp.Code != want {
			t.Fatalf("POST %s = %d, want %d: %s", url, resp.Code, want, resp.Body)
		}
		return resp
	}
	created := post(sessionsURL, "create", `{"harness":"codex"}`, http.StatusCreated)
	var session api.CreateSessionResponse
	if err := json.Unmarshal(created.Body.Bytes(), &session); err != nil || session.Session.Id == "" {
		t.Fatalf("create session: %s (%v)", created.Body, err)
	}
	sessionURL := sessionsURL + "/" + session.Session.Id
	oldSend := httptest.NewRecorder()
	oldSendDone := make(chan struct{})
	go func() {
		defer close(oldSendDone)
		srv.ServeHTTP(oldSend, request(sessionURL+"/input", "direct", `{"mode":"send","text":"direct"}`))
	}()
	select {
	case <-oldHandshake:
	case <-oldSendDone:
		t.Fatalf("direct input did not reach handshake: %d %s", oldSend.Code, oldSend.Body)
	case <-time.After(3 * time.Second):
		t.Fatal("direct input did not reach handshake")
	}
	queued := post(sessionURL+"/input", "queue", `{"mode":"queue","text":"queued"}`, http.StatusOK)
	var input api.SubmitInputResponse
	if err := json.Unmarshal(queued.Body.Bytes(), &input); err != nil || input.QueuedMessage == nil {
		t.Fatalf("enqueue: %s (%v)", queued.Body, err)
	}
	post(sessionURL+"/stop", "", "", http.StatusOK)
	post(sessionURL+"/queue/resume", "", "", http.StatusOK)
	if got := drv.startCount.Load(); got != 1 {
		t.Fatalf("replacement started before old handshake settled: %d launches", got)
	}
	release()
	select {
	case <-oldSendDone:
		if oldSend.Code != http.StatusConflict {
			t.Fatalf("stopped direct input: %d %s", oldSend.Code, oldSend.Body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stopped direct input did not return after release")
	}
	waitUntil(t, 3*time.Second, "delivered queued input after resume", func() bool {
		_, err := st.GetQueuedMessage(ctx, session.Session.Id, input.QueuedMessage.Id)
		return errors.Is(err, domain.ErrNotFound)
	})
	if got := drv.startCount.Load(); got != 2 || drv.sendCount.Load() != 1 {
		t.Fatalf("launches=%d, sends=%d, want two launches and only the queued send", got, drv.sendCount.Load())
	}
}

func TestIntegrationHardening_QueueDispatchEmptyDoesNotCauseFalse409(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	drv := newScriptedDriver("codex")
	st, eng, _ := newRealNodeStack(t, dataDir, drv, nil)
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-race-create",
		Title:     "Direct Send After Turn Complete",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID

	// Repeatedly complete a turn (which triggers async empty queue dispatch) and immediately
	// submit a direct send; claiming/claimDone must serialize cleanly without false 409 conflict.
	for i := 1; i <= 25; i++ {
		res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: fmt.Sprintf("cmd-race-send-%d", i),
			SessionID: sessID,
			Mode:      domain.InputModeSend,
			Text:      fmt.Sprintf("turn %d", i),
		})
		if err != nil {
			t.Fatalf("iteration %d SubmitInput failed (false 409?): %v", i, err)
		}
		if res.DeliveryState != domain.DeliveryStateDelivered {
			t.Fatalf("iteration %d deliveryState = %q, want delivered", i, res.DeliveryState)
		}
		ds := drv.latestSession(sessID)
		if err := ds.completeLatestTurn(ctx, fmt.Sprintf("reply %d", i)); err != nil {
			t.Fatalf("iteration %d complete turn: %v", i, err)
		}
		waitUntil(t, 3*time.Second, fmt.Sprintf("idle after iteration %d", i), func() bool {
			s, gErr := st.GetSession(ctx, sessID)
			return gErr == nil && s.Status == domain.SessionStatusIdle
		})
	}
}

func TestStopIdempotentResumeAndWaitingInputCrash(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	// Part A: CreateSession -> StopSession (no driver) -> repeat StopSession -> ResumeQueue -> Send succeeds without 409!
	drv1 := newScriptedDriver("codex")
	st1, eng1, _ := newRealNodeStack(t, dataDir, drv1, nil)

	created, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "stop-create-a",
		Title:     "Stop Idle Session",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessA := created.Session.ID

	if err := eng1.StopSession(ctx, sessA); err != nil {
		t.Fatalf("first StopSession: %v", err)
	}
	if err := eng1.StopSession(ctx, sessA); err != nil {
		t.Fatalf("second (idempotent) StopSession: %v", err)
	}
	if err := eng1.ResumeQueue(ctx, sessA); err != nil {
		t.Fatalf("ResumeQueue: %v", err)
	}
	resSend, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "stop-send-after-resume",
		SessionID: sessA,
		Mode:      domain.InputModeSend,
		Text:      "works after stop and resume",
	})
	if err != nil {
		t.Fatalf("SubmitInput after StopSession + ResumeQueue failed (409?): %v", err)
	}
	if resSend.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("delivery state = %q, want delivered", resSend.DeliveryState)
	}

	// Part B: Session in waiting_input with an open pending dialog -> hard crash -> Engine.Start marks session interrupted and dialog expired!
	createdB, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "stop-create-b",
		Title:     "Waiting Input Crash",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}
	sessB := createdB.Session.ID

	if _, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "stop-turn-b",
		SessionID: sessB,
		Mode:      domain.InputModeSend,
		Text:      "trigger approval",
	}); err != nil {
		t.Fatalf("SubmitInput B: %v", err)
	}
	dsB := drv1.latestSession(sessB)
	if err := dsB.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID:   "waiting-dlg-pending",
		SessionID:   sessB,
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["decision"],"properties":{"decision":{"type":"string","enum":["accept","decline"]}}}`),
		PayloadJSON: json.RawMessage(`{"command":"echo hi","availableDecisions":["accept","decline"]}`),
	}); err != nil {
		t.Fatalf("OnDialogOpen: %v", err)
	}

	waitUntil(t, 2*time.Second, "sessB waiting_input", func() bool {
		s, gErr := st1.GetSession(ctx, sessB)
		return gErr == nil && s.Status == domain.SessionStatusWaitingInput
	})

	// Simulate hard crash (close SQLite without calling eng1.Shutdown).
	_ = st1.Close()

	drv2 := newScriptedDriver("codex")
	st2, eng2, _ := newRealNodeStack(t, dataDir, drv2, nil)
	defer func() {
		_ = eng2.Shutdown(ctx)
		_ = st2.Close()
	}()

	snapB, err := st2.ReadSessionSnapshot(ctx, sessB)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot after restart: %v", err)
	}
	if snapB.Session.Status != domain.SessionStatusInterrupted {
		t.Fatalf("sessB status after waiting_input crash = %q, want interrupted", snapB.Session.Status)
	}
	var foundExpired bool
	for _, d := range snapB.Dialogs {
		if d.RequestID == "waiting-dlg-pending" {
			if d.State != domain.DialogStateExpired {
				t.Fatalf("dialog waiting-dlg-pending state = %q, want expired", d.State)
			}
			foundExpired = true
		}
		if d.State == domain.DialogStatePending {
			t.Fatalf("expected 0 pending dialogs after crash recovery, found %+v", d)
		}
	}
	if !foundExpired {
		t.Fatalf("expected dialog waiting-dlg-pending in snapshot dialogs as expired, got %+v", snapB.Dialogs)
	}
}

func TestDeleteSessionKeepsLeaseUntilCloseConfirmed(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	drv := newScriptedDriver("codex")

	closeEntered := make(chan struct{})
	releaseClose := make(chan struct{})
	var closeOnce sync.Once
	drv.onClose = func(_ *scriptedSession, _ context.Context) error {
		closeOnce.Do(func() { close(closeEntered) })
		<-releaseClose
		return nil
	}

	st, eng, _ := newRealNodeStack(t, dataDir, drv, nil)
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "delete-lease-create",
		Title:     "Delete Lease Retention",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "delete-lease-send",
		SessionID: sessID,
		Mode:      domain.InputModeSend,
		Text:      "spawn process",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}

	// Verify runtime lease exists before delete.
	leasesBefore, err := st.ListStaleLeases(ctx)
	if err != nil || len(leasesBefore) != 1 || leasesBefore[0].SessionID != sessID {
		t.Fatalf("expected 1 runtime lease before DeleteSession, got %+v (err=%v)", leasesBefore, err)
	}

	// DeleteSession must return immediately without clearing runtime_leases while Close() is still blocked.
	if err := eng.DeleteSession(ctx, sessID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	select {
	case <-closeEntered:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for async Close() to start")
	}

	leasesDuring, err := st.ListStaleLeases(ctx)
	if err != nil || len(leasesDuring) != 1 || leasesDuring[0].SessionID != sessID {
		t.Fatalf("runtime_leases MUST be retained until Close() confirms exit; got %+v (err=%v)", leasesDuring, err)
	}

	// Unblock Close() -> lease must now be cleared cleanly.
	close(releaseClose)
	waitUntil(t, 3*time.Second, "runtime_leases cleared after Close() returns nil", func() bool {
		leases, lErr := st.ListStaleLeases(ctx)
		return lErr == nil && len(leases) == 0
	})
}

func TestClientCtxCancelAfterStdinWriteFinalizesSQLite(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	node := startRealServerNode(t, dataDir, "cancel-node", domain.NodeRoleLocal, "127.0.0.1:0")
	defer node.stop(t)

	// Create session via HTTP.
	status, rawCreate := httpJSON(t, http.MethodPost,
		node.baseURL+"/api/nodes/local/sessions",
		"cancel-create-sess",
		api.CreateSessionRequest{Title: strPtr("Context Cancel Finalization"), Harness: "codex"},
	)
	if status != http.StatusCreated {
		t.Fatalf("create session status=%d body=%s", status, string(rawCreate))
	}
	var createResp api.CreateSessionResponse
	if err := json.Unmarshal(rawCreate, &createResp); err != nil {
		t.Fatalf("decode create session: %v", err)
	}
	sessID := createResp.Session.Id

	// Part A: SubmitInput — cancel HTTP client ctx AFTER stdin write is committed.
	reqCtx1, cancelReq1 := context.WithCancel(ctx)
	node.driver.mu.Lock()
	node.driver.onSend = func(s *scriptedSession, _ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
		if guard.BeforeWrite != nil {
			if err := guard.BeforeWrite(); err != nil {
				return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
			}
		}
		// Simulate bytes already written to child stdin, then client drops HTTP connection.
		node.driver.stdinBytes.Add(int64(len(input.Text)))
		s.mu.Lock()
		s.sentInputs = append(s.sentInputs, input)
		s.mu.Unlock()
		cancelReq1()
		time.Sleep(30 * time.Millisecond)
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}
	node.driver.mu.Unlock()

	body1, _ := json.Marshal(api.SubmitInputRequest{Mode: api.InputModeSend, Text: "commit despite disconnect"})
	req1, _ := http.NewRequestWithContext(reqCtx1, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", node.baseURL, sessID),
		bytes.NewReader(body1),
	)
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Idempotency-Key", "cancel-cmd-input")
	resp1, err1 := http.DefaultClient.Do(req1)
	if resp1 != nil {
		_ = resp1.Body.Close()
	}
	if err1 == nil {
		t.Fatalf("expected client request ctx cancellation error")
	}

	// Verify SQLite finalized the delivery as delivered (NOT stuck in dispatching, NOT uncertain!).
	waitUntil(t, 3*time.Second, "SubmitInput finalized in SQLite after HTTP ctx cancel", func() bool {
		snap, sErr := node.store.ReadSessionSnapshot(ctx, sessID)
		if sErr != nil {
			return false
		}
		for _, ev := range snap.Events {
			if ev.Kind == domain.StreamEventKindTurn {
				var tp domain.TurnEventPayload
				if json.Unmarshal(ev.PayloadJSON, &tp) == nil && tp.DeliveryState == domain.DeliveryStateDelivered {
					return true
				}
			}
		}
		return false
	})

	// Part B: RespondDialog — cancel HTTP client ctx AFTER stdin write is committed.
	ds := node.driver.latestSession(sessID)
	if ds == nil {
		t.Fatalf("expected active driver session")
	}
	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID:   "cancel-dlg-1",
		SessionID:   sessID,
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{"type":"object","required":["decision"],"properties":{"decision":{"type":"string","enum":["accept","decline"]}}}`),
		PayloadJSON: json.RawMessage(`{"command":"ls","availableDecisions":["accept","decline"]}`),
	}); err != nil {
		t.Fatalf("OnDialogOpen: %v", err)
	}

	reqCtx2, cancelReq2 := context.WithCancel(ctx)
	node.driver.mu.Lock()
	node.driver.onRespond = func(s *scriptedSession, _ context.Context, requestID string, answer []byte, guard domain.DeliveryGuard) domain.DeliveryOutcome {
		if guard.BeforeWrite != nil {
			if err := guard.BeforeWrite(); err != nil {
				return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
			}
		}
		s.mu.Lock()
		if s.dialogAnswers == nil {
			s.dialogAnswers = make(map[string]string)
		}
		s.dialogAnswers[requestID] = string(answer)
		s.mu.Unlock()
		cancelReq2()
		time.Sleep(30 * time.Millisecond)
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}
	node.driver.mu.Unlock()

	body2, _ := json.Marshal(map[string]any{"answer": map[string]any{"decision": "accept"}})
	req2, _ := http.NewRequestWithContext(reqCtx2, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/local/sessions/%s/dialogs/cancel-dlg-1", node.baseURL, sessID),
		bytes.NewReader(body2),
	)
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Idempotency-Key", "cancel-cmd-dialog")
	resp2, err2 := http.DefaultClient.Do(req2)
	if resp2 != nil {
		_ = resp2.Body.Close()
	}
	if err2 == nil {
		t.Fatalf("expected client dialog request ctx cancellation error")
	}

	// Verify SQLite finalized the dialog as answered (NOT stuck in answering!).
	waitUntil(t, 3*time.Second, "RespondDialog finalized in SQLite after HTTP ctx cancel", func() bool {
		snap, sErr := node.store.ReadSessionSnapshot(ctx, sessID)
		if sErr != nil {
			return false
		}
		for _, ev := range snap.Events {
			if ev.Kind == domain.StreamEventKindDialog {
				var dp domain.DialogEventPayload
				if json.Unmarshal(ev.PayloadJSON, &dp) == nil && dp.Dialog.RequestID == "cancel-dlg-1" && dp.Dialog.State == domain.DialogStateAnswered {
					return true
				}
			}
		}
		return false
	})
}

func startCodexHTTPNode(t *testing.T, scenario string, extraEnv map[string]string) (*store.Store, *engine.Engine, string, func()) {
	t.Helper()
	_, st, eng, baseURL, cleanup := startCodexHTTPNodeWithDir(t, t.TempDir(), scenario, extraEnv)
	return st, eng, baseURL, cleanup
}

func startCodexHTTPNodeWithDir(t *testing.T, dataDir, scenario string, extraEnv map[string]string) (string, *store.Store, *engine.Engine, string, func()) {
	t.Helper()
	ctx := context.Background()

	st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	env := map[string]string{
		"ZAVOD_INTEGRATION_CODEX_SCENARIO": scenario,
	}
	for k, v := range extraEnv {
		env[k] = v
	}

	drv := codex.New(codex.Config{
		BinaryPath:       os.Args[0],
		BaseArgs:         []string{"-test.run=^TestHelperIntegrationCodexProcess$"},
		ExtraEnv:         env,
		CloseGrace:       200 * time.Millisecond,
		InitTimeout:      5 * time.Second,
		InterruptTimeout: 500 * time.Millisecond,
		Models:           testCodexModels(),
	})

	eng, err := engine.New(engine.Config{
		NodeName:  "codex-e2e",
		NodeRole:  domain.NodeRoleLocal,
		Store:     st,
		Workspace: workspace.New(dataDir),
		Drivers:   map[string]domain.HarnessDriver{drv.Name(): drv},
		ProcessKiller: &engine.UnixProcessKiller{
			IdentityFunc: drivertransport.InspectProcessIdentity,
		},
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		_ = st.Close()
		t.Fatalf("engine.Start: %v", err)
	}

	srv, err := transport.NewServer(transport.Config{
		Engine:    eng,
		AuthStore: st,
	})
	if err != nil {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
		t.Fatalf("transport.NewServer: %v", err)
	}
	httpSrv := httptest.NewServer(srv)

	cleanup := func() {
		httpSrv.Close()
		_ = srv.Close()
		_ = eng.Shutdown(context.Background())
		_ = st.Close()
	}
	return dataDir, st, eng, httpSrv.URL, cleanup
}

func TestCodexAsyncQuestions(t *testing.T) {
	ctx := t.Context()
	logPath := filepath.Join(t.TempDir(), "input.jsonl")
	st, eng, baseURL, cleanup := startCodexHTTPNode(t, "async_questions", map[string]string{
		"ZAVOD_INTEGRATION_STDIN_LOG": logPath,
	})
	defer cleanup()
	sid := createInputSession(t, ctx, eng)
	url := baseURL + "/api/nodes/local/sessions/" + sid
	status, raw := httpJSON(t, http.MethodPost, url+"/input", "ask", api.SubmitInputRequest{Mode: api.InputModeSend, Text: "Clarify scope"})
	if status != http.StatusOK {
		t.Fatalf("submit: %d %s", status, raw)
	}
	var dlg domain.Dialog
	waitUntil(t, 3*time.Second, "waiting for one question form", func() bool {
		snap, err := st.ReadSessionSnapshot(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range snap.Events {
			if ev.Kind == domain.StreamEventKindMessage && bytes.Contains(ev.PayloadJSON, []byte("Scope?")) {
				t.Fatalf("question leaked into chat: %s", ev.PayloadJSON)
			}
		}
		if snap.Session.Status != domain.SessionStatusWaitingInput || len(snap.Dialogs) != 1 {
			return false
		}
		dlg = snap.Dialogs[0]
		return dlg.State == domain.DialogStatePending
	})
	var payload struct {
		Questions []struct {
			ID, Question string
			IsOther      bool
			Options      []string
		}
	}
	if dlg.Kind != "user_input" || json.Unmarshal(dlg.PayloadJSON, &payload) != nil || len(payload.Questions) != 2 {
		t.Fatalf("unexpected question form: %s %s", dlg.Kind, dlg.PayloadJSON)
	}
	q1, q2 := payload.Questions[0], payload.Questions[1]
	if q1.Question != "Scope?" || strings.Join(q1.Options, ",") != "Report,Fix,Trim,All" || !q1.IsOther ||
		q2.Question != "Note?" || len(q2.Options) != 0 || q1.ID == q2.ID {
		t.Fatalf("unexpected questions: %+v", payload.Questions)
	}
	status, raw = httpJSON(t, http.MethodPost, url+"/dialogs/"+dlg.RequestID, "answer", map[string]any{
		"answer": map[string]any{"answers": map[string]any{
			q1.ID: map[string]any{"answers": []string{"All"}},
			q2.ID: map[string]any{"answers": []string{"Keep the tests"}},
		}},
	})
	if status != http.StatusOK {
		t.Fatalf("respond: %d %s", status, raw)
	}
	waitUntil(t, 3*time.Second, "return to running after the answer", func() bool {
		snap, err := st.ReadSessionSnapshot(ctx, sid)
		return err == nil && snap.Session.Status == domain.SessionStatusRunning &&
			len(snap.Dialogs) == 1 && snap.Dialogs[0].State == domain.DialogStateAnswered
	})
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(log), []byte("\n"))
	var req struct {
		Method string
		Params struct {
			ThreadID, ExpectedTurnID, ClientUserMessageID string
			Input                                         []struct{ Type, Text string }
		}
	}
	if len(lines) != 2 || json.Unmarshal(lines[1], &req) != nil || req.Method != "turn/steer" ||
		req.Params.ThreadID == "" || req.Params.ExpectedTurnID != "ask-turn" || req.Params.ClientUserMessageID != "" ||
		len(req.Params.Input) != 1 || req.Params.Input[0].Type != "text" ||
		req.Params.Input[0].Text != "Reply to request_user_input_async (call_id=\"call_1\")\n[[\"All\"],[\"Keep the tests\"]]" {
		t.Fatalf("unexpected answer delivery: %s", log)
	}
}

func TestRealCodexDriverEndToEnd(t *testing.T) {
	ctx := context.Background()

	t.Run("direct input + edited queue + native turnId stitched to local turnId", func(t *testing.T) {
		releaseFile := filepath.Join(t.TempDir(), "release-turn-1")
		st, _, baseURL, cleanup := startCodexHTTPNode(t, "queue_and_native_turn_id", map[string]string{
			"ZAVOD_INTEGRATION_RELEASE_FILE": releaseFile,
		})
		defer cleanup()

		status, rawCreate := httpJSON(t, http.MethodPost,
			baseURL+"/api/nodes/local/sessions",
			"codex-e2e-create",
			api.CreateSessionRequest{Title: strPtr("Codex E2E Queue"), Harness: "codex"},
		)
		if status != http.StatusCreated {
			t.Fatalf("create session status=%d body=%s", status, string(rawCreate))
		}
		var createResp api.CreateSessionResponse
		_ = json.Unmarshal(rawCreate, &createResp)
		sessID := createResp.Session.Id

		// Direct send Turn 1.
		status, rawSend := httpJSON(t, http.MethodPost,
			fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", baseURL, sessID),
			"codex-turn-1",
			api.SubmitInputRequest{Mode: api.InputModeSend, Text: "direct prompt 1"},
		)
		if status != http.StatusOK {
			t.Fatalf("turn 1 status=%d body=%s", status, string(rawSend))
		}

		// While Turn 1 is waiting on releaseFile, enqueue draft and edit it.
		status, rawEnq := httpJSON(t, http.MethodPost,
			fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", baseURL, sessID),
			"codex-queue-draft",
			api.SubmitInputRequest{Mode: api.InputModeQueue, Text: "draft queued prompt"},
		)
		if status != http.StatusOK {
			t.Fatalf("enqueue status=%d body=%s", status, string(rawEnq))
		}
		var enqResp api.SubmitInputResponse
		if err := json.Unmarshal(rawEnq, &enqResp); err != nil || enqResp.QueuedMessage == nil {
			t.Fatalf("decode enqueue resp: err=%v body=%s", err, string(rawEnq))
		}

		status, rawEdit := httpJSON(t, http.MethodPatch,
			fmt.Sprintf("%s/api/nodes/local/sessions/%s/queue/%s", baseURL, sessID, enqResp.QueuedMessage.Id),
			"",
			api.UpdateQueuedMessageRequest{Text: "edited queued prompt"},
		)
		if status != http.StatusOK {
			t.Fatalf("edit queue status=%d body=%s", status, string(rawEdit))
		}

		// Release Turn 1 -> completes -> auto-dispatches edited queued prompt -> Turn 2 completes!
		if err := os.WriteFile(releaseFile, []byte("go"), 0o600); err != nil {
			t.Fatalf("write release file: %v", err)
		}

		waitUntil(t, 5*time.Second, "both codex turns completed and session idle", func() bool {
			snap, err := st.ReadSessionSnapshot(ctx, sessID)
			if err != nil || snap.Session.Status != domain.SessionStatusIdle || len(snap.Queue) != 0 {
				return false
			}
			assistants := 0
			for _, ev := range snap.Events {
				if ev.Kind == domain.StreamEventKindMessage {
					var mp domain.MessageEventPayload
					if json.Unmarshal(ev.PayloadJSON, &mp) == nil && mp.Role == "assistant" {
						assistants++
					}
				}
			}
			return assistants == 2
		})

		snap, err := st.ReadSessionSnapshot(ctx, sessID)
		if err != nil {
			t.Fatalf("ReadSessionSnapshot: %v", err)
		}

		var userMsgs, assistantMsgs []struct {
			turnID string
			text   string
		}
		for _, ev := range snap.Events {
			if ev.TurnID == "native-turn-1" || ev.TurnID == "native-turn-2" {
				t.Fatalf("raw native turn.id %q leaked into StreamEvent seq=%d kind=%s; expected canonical local turnId", ev.TurnID, ev.Seq, ev.Kind)
			}
			if ev.Kind == domain.StreamEventKindMessage {
				var mp domain.MessageEventPayload
				if json.Unmarshal(ev.PayloadJSON, &mp) == nil {
					switch mp.Role {
					case "user":
						userMsgs = append(userMsgs, struct{ turnID, text string }{ev.TurnID, mp.Text})
					case "assistant":
						assistantMsgs = append(assistantMsgs, struct{ turnID, text string }{ev.TurnID, mp.Text})
					}
				}
			}
		}

		if len(userMsgs) != 2 || userMsgs[0].text != "direct prompt 1" || userMsgs[1].text != "edited queued prompt" {
			t.Fatalf("unexpected user messages: %+v", userMsgs)
		}
		if len(assistantMsgs) != 2 || assistantMsgs[0].text != "echo: direct prompt 1" || assistantMsgs[1].text != "echo: edited queued prompt" {
			t.Fatalf("unexpected assistant messages: %+v", assistantMsgs)
		}
		if userMsgs[0].turnID == "" || userMsgs[0].turnID != assistantMsgs[0].turnID {
			t.Fatalf("turn 1 native turnId not stitched to local turnId: user=%q assistant=%q", userMsgs[0].turnID, assistantMsgs[0].turnID)
		}
		if userMsgs[1].turnID == "" || userMsgs[1].turnID != assistantMsgs[1].turnID {
			t.Fatalf("turn 2 native turnId not stitched to local turnId: user=%q assistant=%q", userMsgs[1].turnID, assistantMsgs[1].turnID)
		}
		if userMsgs[0].turnID == userMsgs[1].turnID {
			t.Fatalf("turn 1 and turn 2 must have distinct canonical turnIds: %q", userMsgs[0].turnID)
		}
	})

	t.Run("parallel sessions id:1 UUID uniqueness + dialog schema validation", func(t *testing.T) {
		logDir := t.TempDir()
		st, _, baseURL, cleanup := startCodexHTTPNode(t, "dialogs_and_parallel_id_collision", map[string]string{
			"ZAVOD_INTEGRATION_CODEX_LOG_DIR": logDir,
		})
		defer cleanup()

		createSession := func(cmdID, title string) string {
			status, raw := httpJSON(t, http.MethodPost,
				baseURL+"/api/nodes/local/sessions",
				cmdID,
				api.CreateSessionRequest{Title: strPtr(title), Harness: "codex"},
			)
			if status != http.StatusCreated {
				t.Fatalf("create %s status=%d body=%s", title, status, string(raw))
			}
			var resp api.CreateSessionResponse
			_ = json.Unmarshal(raw, &resp)
			return resp.Session.Id
		}

		sessA := createSession("par-create-a", "Parallel A")
		sessB := createSession("par-create-b", "Parallel B")

		for _, pair := range []struct{ cmdID, sid string }{{"par-send-a", sessA}, {"par-send-b", sessB}} {
			status, raw := httpJSON(t, http.MethodPost,
				fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", baseURL, pair.sid),
				pair.cmdID,
				api.SubmitInputRequest{Mode: api.InputModeSend, Text: "open dialogs"},
			)
			if status != http.StatusOK {
				t.Fatalf("send %s status=%d body=%s", pair.sid, status, string(raw))
			}
		}

		// Both parallel sessions must receive 3 pending dialogs (confirm id:1, permissions id:2, user_input id:3)
		// with globally unique UUID requestIds (ZERO SQLite PK collision!).
		pendingOnly := func(dlgs []domain.Dialog) []domain.Dialog {
			out := make([]domain.Dialog, 0, len(dlgs))
			for _, d := range dlgs {
				if d.State == domain.DialogStatePending {
					out = append(out, d)
				}
			}
			return out
		}
		var snapA, snapB domain.SessionSnapshot
		waitUntil(t, 5*time.Second, "both parallel sessions have 3 pending dialogs", func() bool {
			var errA, errB error
			snapA, errA = st.ReadSessionSnapshot(ctx, sessA)
			snapB, errB = st.ReadSessionSnapshot(ctx, sessB)
			return errA == nil && errB == nil && len(pendingOnly(snapA.Dialogs)) == 3 && len(pendingOnly(snapB.Dialogs)) == 3
		})

		seenReqIDs := make(map[string]struct{}, 6)
		byKind := func(dlgs []domain.Dialog) map[string]domain.Dialog {
			m := make(map[string]domain.Dialog, len(dlgs))
			for _, d := range dlgs {
				if d.RequestID == "1" || d.RequestID == "2" || d.RequestID == "3" {
					t.Fatalf("expected UUID dialog requestId, got raw JSON-RPC id %q", d.RequestID)
				}
				if _, dup := seenReqIDs[d.RequestID]; dup {
					t.Fatalf("duplicate dialog requestId %q across parallel sessions", d.RequestID)
				}
				seenReqIDs[d.RequestID] = struct{}{}
				m[d.Kind] = d
			}
			return m
		}
		dlgsA := byKind(pendingOnly(snapA.Dialogs))
		dlgsB := byKind(pendingOnly(snapB.Dialogs))

		// 1) requestUserInput validation: {value, text} -> 400, {answers: {...}} -> 200.
		uiA := dlgsA["user_input"]
		status, raw := httpJSON(t, http.MethodPost,
			fmt.Sprintf("%s/api/nodes/local/sessions/%s/dialogs/%s", baseURL, sessA, uiA.RequestID),
			"dlg-ui-bad",
			map[string]any{"answer": map[string]any{"value": "fast", "text": "note"}},
		)
		if status != http.StatusBadRequest {
			t.Fatalf("user_input invalid {value,text} status=%d, want 400 (body=%s)", status, string(raw))
		}
		status, raw = httpJSON(t, http.MethodPost,
			fmt.Sprintf("%s/api/nodes/local/sessions/%s/dialogs/%s", baseURL, sessA, uiA.RequestID),
			"dlg-ui-good",
			map[string]any{"answer": map[string]any{
				"answers": map[string]any{
					"q1": map[string]any{"answers": []string{"fast"}},
					"q2": map[string]any{"answers": []string{"note"}},
				},
			}},
		)
		if status != http.StatusOK {
			t.Fatalf("user_input valid {answers:{...}} status=%d, want 200 (body=%s)", status, string(raw))
		}

		// 2) permissions validation: {approved, decision} -> 400, unrequested permission category -> 400, {permissions, scope} subset -> 200.
		permA := dlgsA["permissions"]
		status, raw = httpJSON(t, http.MethodPost,
			fmt.Sprintf("%s/api/nodes/local/sessions/%s/dialogs/%s", baseURL, sessA, permA.RequestID),
			"dlg-perm-bad",
			map[string]any{"answer": map[string]any{"approved": true, "decision": "accept"}},
		)
		if status != http.StatusBadRequest {
			t.Fatalf("permissions invalid {approved,decision} status=%d, want 400 (body=%s)", status, string(raw))
		}
		status, raw = httpJSON(t, http.MethodPost,
			fmt.Sprintf("%s/api/nodes/local/sessions/%s/dialogs/%s", baseURL, sessA, permA.RequestID),
			"dlg-perm-unrequested",
			map[string]any{"answer": map[string]any{
				"permissions": map[string]any{
					"fileSystem": map[string]any{"read": []string{"/etc"}},
				},
				"scope": "turn",
			}},
		)
		if status != http.StatusBadRequest {
			t.Fatalf("permissions unrequested fileSystem category status=%d, want 400 (body=%s)", status, string(raw))
		}
		status, raw = httpJSON(t, http.MethodPost,
			fmt.Sprintf("%s/api/nodes/local/sessions/%s/dialogs/%s", baseURL, sessA, permA.RequestID),
			"dlg-perm-good",
			map[string]any{"answer": map[string]any{
				"permissions": map[string]any{"network": map[string]any{"enabled": true}},
				"scope":       "turn",
			}},
		)
		if status != http.StatusOK {
			t.Fatalf("permissions valid {permissions,scope} status=%d, want 200 (body=%s)", status, string(raw))
		}

		// 3) confirm availableDecisions validation: disallowed decision -> 400, policy object in availableDecisions -> 200.
		confirmA := dlgsA["confirm"]
		if !strings.Contains(string(confirmA.PayloadJSON), "availableDecisions") {
			t.Fatalf("expected availableDecisions in confirm dialog payload: %s", string(confirmA.PayloadJSON))
		}
		status, raw = httpJSON(t, http.MethodPost,
			fmt.Sprintf("%s/api/nodes/local/sessions/%s/dialogs/%s", baseURL, sessA, confirmA.RequestID),
			"dlg-confirm-bad",
			map[string]any{"answer": map[string]any{"decision": "acceptForSession"}},
		)
		if status != http.StatusBadRequest {
			t.Fatalf("confirm disallowed decision status=%d, want 400 (body=%s)", status, string(raw))
		}
		status, raw = httpJSON(t, http.MethodPost,
			fmt.Sprintf("%s/api/nodes/local/sessions/%s/dialogs/%s", baseURL, sessA, confirmA.RequestID),
			"dlg-confirm-good",
			map[string]any{"answer": map[string]any{
				"decision": map[string]any{
					"acceptWithExecpolicyAmendment": map[string]any{
						"execpolicy_amendment": []string{"git", "status"},
					},
				},
			}},
		)
		if status != http.StatusOK {
			t.Fatalf("confirm policy decision status=%d, want 200 (body=%s)", status, string(raw))
		}

		// Answer all 3 dialogs on parallel Session B as well (verifies independent routing of JSON-RPC id:1/2/3).
		for kind, ans := range map[string]any{
			"confirm":     map[string]any{"decision": "accept"},
			"permissions": map[string]any{"permissions": map[string]any{"network": map[string]any{"enabled": true}}, "scope": "session"},
			"user_input":  map[string]any{"answers": map[string]any{"q1": map[string]any{"answers": []string{"b1"}}, "q2": map[string]any{"answers": []string{"b2"}}}},
		} {
			d := dlgsB[kind]
			status, raw = httpJSON(t, http.MethodPost,
				fmt.Sprintf("%s/api/nodes/local/sessions/%s/dialogs/%s", baseURL, sessB, d.RequestID),
				"dlg-b-"+kind,
				map[string]any{"answer": ans},
			)
			if status != http.StatusOK {
				t.Fatalf("sessB respond %s status=%d body=%s", kind, status, string(raw))
			}
		}

		// Both parallel sessions must receive "dialogs done" and complete cleanly to idle.
		for _, sid := range []string{sessA, sessB} {
			waitUntil(t, 5*time.Second, "session "+sid+" idle after all dialogs answered", func() bool {
				s, err := st.GetSession(ctx, sid)
				return err == nil && s.Status == domain.SessionStatusIdle
			})
		}

		// Verify both fake CLI processes actually received the validated JSON-RPC responses on stdin.
		logFiles, err := filepath.Glob(filepath.Join(logDir, "proc-*.jsonl"))
		if err != nil || len(logFiles) != 2 {
			t.Fatalf("expected 2 fake CLI log files in %s, got %v (err=%v)", logDir, logFiles, err)
		}
		var combinedLogs strings.Builder
		for _, lf := range logFiles {
			rawLog, rErr := os.ReadFile(lf)
			if rErr != nil {
				t.Fatalf("read log %s: %v", lf, rErr)
			}
			combinedLogs.Write(rawLog)
		}
		allLogs := combinedLogs.String()
		for _, needle := range []string{"acceptWithExecpolicyAmendment", `"scope":"turn"`, `"answers":{"q1":{"answers":["fast"]}`} {
			if !strings.Contains(allLogs, needle) {
				t.Fatalf("expected fake CLI stdin logs to contain %q, logs:\n%s", needle, allLogs)
			}
		}
	})

	t.Run("secret question natively refused without SQLite dialog + legacy execCommandApproval ReviewDecision validation", func(t *testing.T) {
		logDir := t.TempDir()
		st, _, baseURL, cleanup := startCodexHTTPNode(t, "dialogs_secret_and_legacy", map[string]string{
			"ZAVOD_INTEGRATION_CODEX_LOG_DIR": logDir,
		})
		defer cleanup()

		status, rawCreate := httpJSON(t, http.MethodPost,
			baseURL+"/api/nodes/local/sessions",
			"secret-legacy-create",
			api.CreateSessionRequest{Title: strPtr("Secret And Legacy Dialogs"), Harness: "codex"},
		)
		if status != http.StatusCreated {
			t.Fatalf("create session status=%d body=%s", status, string(rawCreate))
		}
		var createResp api.CreateSessionResponse
		_ = json.Unmarshal(rawCreate, &createResp)
		sessID := createResp.Session.Id

		status, rawSend := httpJSON(t, http.MethodPost,
			fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", baseURL, sessID),
			"secret-legacy-send",
			api.SubmitInputRequest{Mode: api.InputModeSend, Text: "trigger secret and legacy"},
		)
		if status != http.StatusOK {
			t.Fatalf("send status=%d body=%s", status, string(rawSend))
		}

		// Wait until the legacy execCommandApproval dialog is pending AND the system notice for secret rejection is recorded.
		var legacyDlg domain.Dialog
		waitUntil(t, 5*time.Second, "legacy dialog pending and secret refusal emitted", func() bool {
			snap, err := st.ReadSessionSnapshot(ctx, sessID)
			if err != nil {
				return false
			}
			var foundLegacy, foundSystemMsg bool
			for _, d := range snap.Dialogs {
				if d.Kind == "user_input" {
					t.Errorf("secret user_input dialog must NOT be opened in SQLite: %+v", d)
				}
				if d.Kind == "confirm" && d.State == domain.DialogStatePending {
					legacyDlg = d
					foundLegacy = true
				}
			}
			for _, ev := range snap.Events {
				if ev.Kind == domain.StreamEventKindMessage {
					var mp domain.MessageEventPayload
					if json.Unmarshal(ev.PayloadJSON, &mp) == nil && mp.Role == "system" && strings.Contains(strings.ToLower(mp.Text), "secret") {
						foundSystemMsg = true
					}
				}
			}
			return foundLegacy && foundSystemMsg
		})

		// Verify SQLite contains ONLY the legacy confirm dialog (never the secret user_input dialog).
		snapBefore, err := st.ReadSessionSnapshot(ctx, sessID)
		if err != nil {
			t.Fatalf("ReadSessionSnapshot: %v", err)
		}
		if len(snapBefore.Dialogs) != 1 || snapBefore.Dialogs[0].RequestID != legacyDlg.RequestID {
			t.Fatalf("expected exactly 1 dialog (legacy confirm) in SQLite, got %+v", snapBefore.Dialogs)
		}

		// Legacy execCommandApproval MUST reject v2 decisions ("accept"/"decline") and malformed denied objects with 400.
		for idx, badAns := range []any{
			map[string]any{"decision": "accept"},
			map[string]any{"decision": "decline"},
			map[string]any{"decision": map[string]any{"denied": map[string]any{}}},
		} {
			status, raw := httpJSON(t, http.MethodPost,
				fmt.Sprintf("%s/api/nodes/local/sessions/%s/dialogs/%s", baseURL, sessID, legacyDlg.RequestID),
				fmt.Sprintf("legacy-bad-%d", idx),
				map[string]any{"answer": badAns},
			)
			if status != http.StatusBadRequest {
				t.Fatalf("legacy bad answer[%d] status=%d, want 400 (body=%s)", idx, status, string(raw))
			}
		}

		// Valid legacy ReviewDecision ({denied: {rejection: ...}}) MUST succeed with 200.
		status, raw := httpJSON(t, http.MethodPost,
			fmt.Sprintf("%s/api/nodes/local/sessions/%s/dialogs/%s", baseURL, sessID, legacyDlg.RequestID),
			"legacy-good-denied",
			map[string]any{"answer": map[string]any{
				"decision": map[string]any{
					"denied": map[string]any{
						"rejection": "manual review required",
					},
				},
			}},
		)
		if status != http.StatusOK {
			t.Fatalf("legacy valid ReviewDecision status=%d, want 200 (body=%s)", status, string(raw))
		}

		// Fake CLI completes the turn only after receiving BOTH the JSON-RPC error for id:10 and the legacy decision for id:11.
		waitUntil(t, 5*time.Second, "session idle after secret error + legacy approval", func() bool {
			s, gErr := st.GetSession(ctx, sessID)
			return gErr == nil && s.Status == domain.SessionStatusIdle
		})

		logFiles, err := filepath.Glob(filepath.Join(logDir, "proc-*.jsonl"))
		if err != nil || len(logFiles) != 1 {
			t.Fatalf("expected 1 fake CLI log file in %s, got %v (err=%v)", logDir, logFiles, err)
		}
		rawLog, err := os.ReadFile(logFiles[0])
		if err != nil {
			t.Fatalf("read log: %v", err)
		}
		logText := string(rawLog)
		if !strings.Contains(logText, `"id":10`) || !strings.Contains(logText, `"code":-32000`) {
			t.Fatalf("expected JSON-RPC error response for secret request id:10 in stdin log:\n%s", logText)
		}
		if !strings.Contains(logText, `"id":11`) || !strings.Contains(logText, `"rejection":"manual review required"`) {
			t.Fatalf("expected legacy ReviewDecision response for id:11 in stdin log:\n%s", logText)
		}
	})
}

func TestWSOriginRejectedOnLoopbackAndTrustedLAN(t *testing.T) {
	ctx := context.Background()

	for _, trustedLAN := range []bool{false, true} {
		name := "loopback"
		if trustedLAN {
			name = "trusted_lan"
		}
		t.Run(name, func(t *testing.T) {
			dataDir := t.TempDir()
			st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.sqlite"))
			if err != nil {
				t.Fatalf("store.Open: %v", err)
			}
			defer func() { _ = st.Close() }()

			drv := newScriptedDriver("codex")
			eng, err := engine.New(engine.Config{
				NodeName:      "origin-" + name,
				NodeRole:      domain.NodeRoleLocal,
				Store:         st,
				Workspace:     workspace.New(dataDir),
				Drivers:       map[string]domain.HarnessDriver{drv.Name(): drv},
				ProcessKiller: &recordingKiller{},
			})
			if err != nil {
				t.Fatalf("engine.New: %v", err)
			}
			if err := eng.Start(ctx); err != nil {
				t.Fatalf("engine.Start: %v", err)
			}
			defer func() { _ = eng.Shutdown(ctx) }()

			srv, err := transport.NewServer(transport.Config{
				Engine:     eng,
				AuthStore:  st,
				TrustedLAN: trustedLAN,
			})
			if err != nil {
				t.Fatalf("transport.NewServer: %v", err)
			}
			defer func() { _ = srv.Close() }()

			httpSrv := httptest.NewServer(srv)
			defer httpSrv.Close()

			wsURL := "ws" + httpSrv.URL[len("http"):] + "/api/ws"
			dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			conn, resp, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
				HTTPHeader: http.Header{"Origin": {"https://evil.example"}},
			})
			if err == nil {
				_ = conn.Close(websocket.StatusNormalClosure, "unexpected")
				t.Fatalf("expected evil origin to be rejected on %s", name)
			}
			if resp == nil || resp.StatusCode != http.StatusForbidden {
				t.Fatalf("evil origin on %s: resp=%v err=%v, want 403 Forbidden", name, resp, err)
			}
		})
	}
}

func TestAttachmentForgeryRejectedAndPrivateRegistryImmutable(t *testing.T) {
	ctx := context.Background()
	logDir := t.TempDir()
	dataDir, st, _, baseURL, cleanup := startCodexHTTPNodeWithDir(t, t.TempDir(), "echo_attachments", map[string]string{
		"ZAVOD_INTEGRATION_CODEX_LOG_DIR": logDir,
	})
	defer cleanup()

	status, rawCreate := httpJSON(t, http.MethodPost,
		baseURL+"/api/nodes/local/sessions",
		"att-create",
		api.CreateSessionRequest{Title: strPtr("Attachments Integrity"), Harness: "codex"},
	)
	if status != http.StatusCreated {
		t.Fatalf("create session status=%d body=%s", status, string(rawCreate))
	}
	var createResp api.CreateSessionResponse
	_ = json.Unmarshal(rawCreate, &createResp)
	sessID := createResp.Session.Id

	// 1) Forged attachment pointing to /etc/passwd MUST be rejected with 403 Forbidden before spawning/sending to Codex.
	forged := []api.AttachmentRef{
		{
			Id:           "fake",
			RelativePath: "/etc/passwd",
			MimeType:     "image/png",
		},
	}
	status, rawForged := httpJSON(t, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", baseURL, sessID),
		"att-forged-input",
		api.SubmitInputRequest{
			Mode:        api.InputModeSend,
			Text:        "read secret",
			Attachments: forged,
		},
	)
	if status != http.StatusForbidden {
		t.Fatalf("forged attachment status=%d, want 403 Forbidden (body=%s)", status, string(rawForged))
	}
	if matches, _ := filepath.Glob(filepath.Join(logDir, "proc-*.jsonl")); len(matches) != 0 {
		t.Fatalf("codex driver must never be spawned on forged attachment, found logs: %v", matches)
	}

	// 2) Upload a real PNG via POST /uploads -> server writes authoritative metadata + immutable blob in private upload-registry.
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
		0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41, 0x54,
		0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01,
		0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00, 0x00, 0x00,
		0x49, 0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
	}

	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", `form-data; name="file"; filename="pixel.png"`)
	h.Set("Content-Type", "image/png")
	part, err := mw.CreatePart(h)
	if err != nil {
		t.Fatalf("CreatePart: %v", err)
	}
	if _, err := part.Write(pngBytes); err != nil {
		t.Fatalf("write png: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}

	uploadURL := fmt.Sprintf("%s/api/nodes/local/sessions/%s/uploads", baseURL, sessID)
	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, &mpBuf)
	if err != nil {
		t.Fatalf("new upload request: %v", err)
	}
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upResp, err := http.DefaultClient.Do(upReq)
	if err != nil {
		t.Fatalf("POST /uploads: %v", err)
	}
	upBody, _ := io.ReadAll(upResp.Body)
	_ = upResp.Body.Close()
	if upResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /uploads status=%d body=%s", upResp.StatusCode, string(upBody))
	}

	var uploaded api.AttachmentRef
	if err := json.Unmarshal(upBody, &uploaded); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}
	if uploaded.Id == "" || !strings.HasPrefix(uploaded.RelativePath, "uploads/") {
		t.Fatalf("unexpected uploaded attachment ref: %+v", uploaded)
	}

	// Verify authoritative metadata + SHA-256 live outside <sessionDir> in <dataDir>/upload-registry/<sessID>/.
	sess, err := st.GetSession(ctx, sessID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sess.WorkspaceDir, "uploads", uploaded.Id+".meta.json")); !os.IsNotExist(err) {
		t.Fatalf("metadata sidecar must NOT be stored inside agent-writable sessionDir/uploads/")
	}
	registryDir := filepath.Join(dataDir, "upload-registry", sessID)
	if _, err := os.Stat(filepath.Join(registryDir, uploaded.Id+".meta.json")); err != nil {
		t.Fatalf("expected private registry metadata at %s: %v", registryDir, err)
	}

	// 3) POST /input referencing the uploaded ID with client-tampered relativePath and mimeType.
	// Codex MUST receive an inline data:image/png;base64,... URL built from the verified upload,
	// with NO localImage entry.
	tamperedRef := []api.AttachmentRef{
		{
			Id:           uploaded.Id,
			RelativePath: "/etc/passwd",
			MimeType:     "text/plain",
		},
	}
	status, rawOK := httpJSON(t, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", baseURL, sessID),
		"att-valid-input",
		api.SubmitInputRequest{
			Mode:        api.InputModeSend,
			Text:        "inspect uploaded image",
			Attachments: tamperedRef,
		},
	)
	if status != http.StatusOK {
		t.Fatalf("valid upload input status=%d, want 200 (body=%s)", status, string(rawOK))
	}

	waitUntil(t, 5*time.Second, "attachment turn completed", func() bool {
		s, gErr := st.GetSession(ctx, sessID)
		return gErr == nil && s.Status == domain.SessionStatusIdle
	})

	// 4) Tampering with the uploaded file on disk must be detected via SHA-256/size and rejected with 403.
	sessionUploadFile := filepath.Join(sess.WorkspaceDir, filepath.FromSlash(uploaded.RelativePath))
	tamperedPayload := []byte("ATTACKER_TAMPERED_SECRET_BYTES_NOT_A_PNG")
	if err := os.WriteFile(sessionUploadFile, tamperedPayload, 0o600); err != nil {
		t.Fatalf("tamper session uploads copy: %v", err)
	}
	tamperStatus, tamperBody := httpJSON(t, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", baseURL, sessID),
		"att-tampered-input",
		api.SubmitInputRequest{
			Mode:        api.InputModeSend,
			Text:        "inspect tampered image",
			Attachments: []api.AttachmentRef{{Id: uploaded.Id}},
		},
	)
	if tamperStatus != http.StatusForbidden {
		t.Fatalf("tampered upload input status=%d, want 403 (body=%s)", tamperStatus, string(tamperBody))
	}

	logFiles, err := filepath.Glob(filepath.Join(logDir, "proc-*.jsonl"))
	if err != nil || len(logFiles) != 1 {
		t.Fatalf("expected 1 fake Codex stdin log file, got %v (err=%v)", logFiles, err)
	}
	rawLog, err := os.ReadFile(logFiles[0])
	if err != nil {
		t.Fatalf("read fake Codex stdin log: %v", err)
	}

	wantDataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	var sawTurnStart bool
	var sawExpectedImage bool
	for _, line := range strings.Split(strings.TrimSpace(string(rawLog)), "\n") {
		var frame struct {
			Method string `json:"method"`
			Params struct {
				Input []struct {
					Type string `json:"type"`
					Text string `json:"text"`
					URL  string `json:"url"`
					Path string `json:"path"`
				} `json:"input"`
			} `json:"params"`
		}
		if json.Unmarshal([]byte(line), &frame) != nil || frame.Method != "turn/start" {
			continue
		}
		sawTurnStart = true
		if strings.Contains(line, "localImage") {
			t.Fatalf("turn/start must NOT use localImage: %s", line)
		}
		if strings.Contains(line, base64.StdEncoding.EncodeToString(tamperedPayload)) {
			t.Fatalf("tampered sessionDir/uploads bytes leaked to Codex: %s", line)
		}
		for _, item := range frame.Params.Input {
			if item.Type == "image" && item.URL == wantDataURL {
				sawExpectedImage = true
			}
		}
	}
	if !sawTurnStart || !sawExpectedImage {
		t.Fatalf("expected turn/start with exact data URL %q, sawTurnStart=%v sawExpectedImage=%v\nlog:\n%s",
			wantDataURL, sawTurnStart, sawExpectedImage, string(rawLog))
	}
}

func TestLiveDialogValidationPreByteRetryConcurrencyAndTerminalGuards(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()

	st, err := store.Open(ctx, filepath.Join(base, "zavod.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	drv := newScriptedDriver("pi")
	var mu sync.Mutex
	var deliveredByReq = map[string][]string{}
	var failReqOnce = map[string]bool{"dlg-live-notsent": true}
	var uncertainReqs = map[string]bool{"dlg-uncertain": true}
	var slowGate = make(chan struct{})
	drv.onRespond = func(_ *scriptedSession, _ context.Context, requestID string, answer []byte, _ domain.DeliveryGuard) domain.DeliveryOutcome {
		if requestID == "dlg-concurrent" {
			<-slowGate
		}
		mu.Lock()
		defer mu.Unlock()
		if failReqOnce[requestID] {
			delete(failReqOnce, requestID)
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "write_failed"}
		}
		if uncertainReqs[requestID] {
			return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain, ErrorCode: "write_interrupted"}
		}
		deliveredByReq[requestID] = append(deliveredByReq[requestID], string(answer))
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}

	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     workspace.New(filepath.Join(base, "data")),
		Drivers:       map[string]domain.HarnessDriver{"pi": drv},
		ProcessKiller: &recordingKiller{},
		NodeName:      "LiveDialogNode",
		NodeRole:      domain.NodeRoleLocal,
		DataDir:       filepath.Join(base, "data"),
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Live dialogs", Harness: "pi"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-start-live-dlg", SessionID: sessID, Mode: domain.InputModeSend, Text: "ask",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	waitUntil(t, 3*time.Second, "driver started", func() bool {
		drv.mu.Lock()
		defer drv.mu.Unlock()
		return len(drv.sessions[sessID]) > 0
	})
	drv.mu.Lock()
	ds := drv.sessions[sessID][0]
	drv.mu.Unlock()

	// 1. Editor dialog rejects value=42 before capture; string retry delivers once.
	editorSchema := json.RawMessage(`{"type":"object","properties":{"value":{"type":"string"}},"required":["value"]}`)
	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID: "dlg-editor", Kind: "editor", SchemaJSON: editorSchema, PayloadJSON: json.RawMessage(`{"title":"Edit"}`),
	}); err != nil {
		t.Fatalf("OnDialogOpen(editor): %v", err)
	}
	if _, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID: "cmd-ed-bad", SessionID: sessID, RequestID: "dlg-editor", AnswerJSON: json.RawMessage(`{"value":42}`),
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("editor value=42 err = %v, want ErrBadRequest", err)
	}
	edRes, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID: "cmd-ed-ok", SessionID: sessID, RequestID: "dlg-editor", AnswerJSON: json.RawMessage(`{"value":"hello"}`),
	})
	if err != nil || edRes.State != domain.DialogStateAnswered {
		t.Fatalf("editor string retry = (%+v, %v), want answered", edRes, err)
	}
	// Already answered dialog blocks retry with a new commandId.
	if _, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID: "cmd-ed-after-answered", SessionID: sessID, RequestID: "dlg-editor", AnswerJSON: json.RawMessage(`{"value":"again"}`),
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("retry after answered err = %v, want ErrConflict", err)
	}

	// 2. Live manual dialog failing pre-byte (not_sent) stays pending and accepts a new answer.
	confirmSchema := json.RawMessage(`{"type":"object","required":["decision"],"properties":{"decision":{"type":"string","enum":["accept","decline"]}}}`)
	confirmPayload := json.RawMessage(`{"availableDecisions":["accept","decline"]}`)
	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID: "dlg-live-notsent", Kind: "confirm", SchemaJSON: confirmSchema, PayloadJSON: confirmPayload,
	}); err != nil {
		t.Fatalf("OnDialogOpen(live-notsent): %v", err)
	}
	firstRes, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID: "cmd-ns-1", SessionID: sessID, RequestID: "dlg-live-notsent", AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	})
	if err != nil || firstRes.State != domain.DialogStatePending || firstRes.DeliveryState != domain.DeliveryStateNotSent {
		t.Fatalf("live not_sent result = (%+v, %v), want pending/not_sent", firstRes, err)
	}
	retryRes, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID: "cmd-ns-2", SessionID: sessID, RequestID: "dlg-live-notsent", AnswerJSON: json.RawMessage(`{"decision":"decline"}`),
	})
	if err != nil || retryRes.State != domain.DialogStateAnswered || retryRes.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("retry after live not_sent = (%+v, %v), want answered/delivered", retryRes, err)
	}

	// 3. Concurrent answers on the same pending dialog deliver exactly once.
	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID: "dlg-concurrent", Kind: "confirm", SchemaJSON: confirmSchema, PayloadJSON: confirmPayload,
	}); err != nil {
		t.Fatalf("OnDialogOpen(concurrent): %v", err)
	}
	var wg sync.WaitGroup
	var okCount, conflictCount atomic.Int32
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, rErr := eng.RespondDialog(ctx, domain.RespondDialogCmd{
				CommandID:  fmt.Sprintf("cmd-conc-%d", idx),
				SessionID:  sessID,
				RequestID:  "dlg-concurrent",
				AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
			})
			if rErr == nil && res.State == domain.DialogStateAnswered {
				okCount.Add(1)
			} else if errors.Is(rErr, domain.ErrConflict) {
				conflictCount.Add(1)
			}
		}(i)
	}
	time.Sleep(30 * time.Millisecond)
	close(slowGate)
	wg.Wait()
	if okCount.Load() != 1 || conflictCount.Load() != 1 {
		t.Fatalf("concurrent dialog answers: ok=%d conflict=%d, want 1 and 1", okCount.Load(), conflictCount.Load())
	}

	// 4. Uncertain and cancelled dialogs block retry.
	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID: "dlg-uncertain", Kind: "confirm", SchemaJSON: confirmSchema, PayloadJSON: confirmPayload,
	}); err != nil {
		t.Fatalf("OnDialogOpen(uncertain): %v", err)
	}
	uncRes, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID: "cmd-unc-1", SessionID: sessID, RequestID: "dlg-uncertain", AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	})
	if err != nil || uncRes.State != domain.DialogStateUncertain {
		t.Fatalf("uncertain dialog result = (%+v, %v), want uncertain", uncRes, err)
	}
	if _, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID: "cmd-unc-2", SessionID: sessID, RequestID: "dlg-uncertain", AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("retry after uncertain err = %v, want ErrConflict", err)
	}

	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID: "dlg-cancelled", Kind: "confirm", SchemaJSON: confirmSchema, PayloadJSON: confirmPayload,
	}); err != nil {
		t.Fatalf("OnDialogOpen(cancelled): %v", err)
	}
	if err := ds.sink.OnDialogCancel(ctx, "dlg-cancelled"); err != nil {
		t.Fatalf("OnDialogCancel: %v", err)
	}
	if _, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
		CommandID: "cmd-canc-retry", SessionID: sessID, RequestID: "dlg-cancelled", AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("retry after cancelled err = %v, want ErrConflict", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(deliveredByReq["dlg-editor"]) != 1 || deliveredByReq["dlg-editor"][0] != `{"value":"hello"}` {
		t.Fatalf("editor deliveries = %+v, want single string", deliveredByReq["dlg-editor"])
	}
	if len(deliveredByReq["dlg-live-notsent"]) != 1 || deliveredByReq["dlg-live-notsent"][0] != `{"decision":"decline"}` {
		t.Fatalf("live-notsent deliveries = %+v, want single decline", deliveredByReq["dlg-live-notsent"])
	}
	if len(deliveredByReq["dlg-concurrent"]) != 1 {
		t.Fatalf("concurrent deliveries = %+v, want 1", deliveredByReq["dlg-concurrent"])
	}
}
