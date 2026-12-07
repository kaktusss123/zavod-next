package codex_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func TestHelperCodexDeliveryProcess(t *testing.T) {
	scenario := os.Getenv("ZAVOD_CODEX_DELIVERY_SCENARIO")
	if scenario == "" {
		return
	}
	runFakeCodexDeliveryServer(scenario)
	os.Exit(0)
}

func runFakeCodexDeliveryServer(scenario string) {
	logPath := os.Getenv("ZAVOD_CODEX_LOG_FILE")
	markerPath := os.Getenv("ZAVOD_CODEX_MARKER_FILE")
	releasePath := os.Getenv("ZAVOD_CODEX_RELEASE_FILE")

	var logFile *os.File
	if logPath != "" {
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			logFile = f
			defer func() { _ = f.Close() }()
		}
	}

	writeFrame := func(v any) {
		raw, _ := json.Marshal(v)
		_, _ = os.Stdout.Write(append(raw, '\n'))
	}
	writeRawUserItem := func(method, threadID, turnID string, item map[string]any) {
		writeFrame(map[string]any{
			"method": method,
			"params": map[string]any{
				"threadId": threadID,
				"turnId":   turnID,
				"item":     item,
			},
		})
	}
	writeUserItem := func(method, threadID, turnID, itemID, clientID, text string) {
		payloadText := text
		if payloadText == "" {
			payloadText = "payload"
		}
		item := map[string]any{
			"type": "userMessage",
			"id":   itemID,
			"content": []map[string]any{
				{
					"type":          "text",
					"text":          payloadText,
					"text_elements": []any{},
				},
			},
		}
		if clientID != "" {
			item["clientId"] = clientID
		}
		writeRawUserItem(method, threadID, turnID, item)
	}
	waitForRelease := func() {
		if releasePath == "" {
			return
		}
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			if _, statErr := os.Stat(releasePath); statErr == nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	reader := bufio.NewReaderSize(os.Stdin, 256*1024)
	threadID := "thread-delivery-1"
	turnCount := 0
	var deferredStartReqID json.RawMessage
	var deferredTurnID string
	var lateSteerClientID string
	var steerClientIDs []string

	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if logFile != nil {
				_, _ = logFile.WriteString(string(line[:len(line)-1]) + "\n")
				_ = logFile.Sync()
			}
			var req fakeReq
			if json.Unmarshal(line, &req) != nil || req.Method == "" {
				continue
			}

			switch req.Method {
			case "initialize":
				writeFrame(map[string]any{
					"id":     req.ID,
					"result": map[string]any{"userAgent": "codex-fake/0.174.0"},
				})
			case "initialized":
			case "thread/start":
				writeFrame(map[string]any{
					"id": req.ID,
					"result": map[string]any{
						"thread": map[string]any{"id": threadID},
						"model":  "gpt-5.3-codex",
					},
				})
			case "turn/start":
				turnCount++
				var p struct {
					ClientUserMessageID string `json:"clientUserMessageId"`
				}
				_ = json.Unmarshal(req.Params, &p)
				turnID := fmt.Sprintf("native-turn-%d", turnCount)

				if scenario == "reject_turn_start" && turnCount == 1 {
					writeFrame(map[string]any{
						"id":    req.ID,
						"error": map[string]any{"code": -32602, "message": "turn start rejected"},
					})
					continue
				}
				switch scenario {
				case "start_ack_then_exit":
					writeFakeTurnStartResult(writeFrame, req.ID, turnID)
					return
				case "start_reject_then_exit":
					writeFrame(map[string]any{
						"id":    req.ID,
						"error": map[string]any{"code": -32602, "message": "start rejected before exit"},
					})
					return
				case "late_start_ack_then_exit", "late_start_reject_then_exit", "start_silent_exit":
					if markerPath != "" {
						_ = os.WriteFile(markerPath, []byte("received"), 0o600)
					}
					waitForRelease()
					switch scenario {
					case "late_start_ack_then_exit":
						writeFakeTurnStartResult(writeFrame, req.ID, turnID)
					case "late_start_reject_then_exit":
						writeFrame(map[string]any{
							"id":    req.ID,
							"error": map[string]any{"code": -32602, "message": "late start rejected before exit"},
						})
					}
					return
				}
				if (scenario == "late_start_after_next_turn_ack" ||
					scenario == "late_start_after_next_turn_conflict" ||
					scenario == "late_start_after_next_turn_bad_frame") && turnCount == 1 {
					deferredStartReqID = append(json.RawMessage(nil), req.ID...)
					deferredTurnID = turnID
					writeFakeTurnNotification(writeFrame, "turn/started", threadID, turnID, "inProgress")
					writeFakeTurnNotification(writeFrame, "turn/completed", threadID, turnID, "completed")
					if markerPath != "" {
						_ = os.WriteFile(markerPath, []byte("received"), 0o600)
					}
					continue
				}
				if (scenario == "late_turn_start_reject" ||
					scenario == "late_turn_start_ack" ||
					scenario == "late_turn_start_reject_after_started" ||
					scenario == "late_turn_start_mismatched_ack") && turnCount == 1 {
					if scenario == "late_turn_start_ack" || scenario == "late_turn_start_mismatched_ack" {
						writeFakeTurnNotification(writeFrame, "turn/started", threadID, turnID, "inProgress")
						writeFakeTurnNotification(writeFrame, "turn/completed", threadID, turnID, "completed")
					}
					if scenario == "late_turn_start_reject_after_started" {
						writeFakeTurnNotification(writeFrame, "turn/started", threadID, turnID, "inProgress")
					}
					if markerPath != "" {
						_ = os.WriteFile(markerPath, []byte("received"), 0o600)
					}
					waitForRelease()
					switch scenario {
					case "late_turn_start_reject", "late_turn_start_reject_after_started":
						writeFrame(map[string]any{
							"id":    req.ID,
							"error": map[string]any{"code": -32602, "message": "late start rejected: fake-secret-codex-start-7b2c"},
						})
					case "late_turn_start_mismatched_ack":
						writeFakeTurnStartResult(writeFrame, req.ID, "native-wrong")
					default:
						writeFakeTurnStartResult(writeFrame, req.ID, turnID)
					}
					continue
				}

				if scenario == "send_early_registration_gated" {
					turnID = "native-send-1"
					// Emit both a bogus unknown native turn and an early real turn item
					// before turn/started and turn/start response.
					writeUserItem("item/started", threadID, "native-bogus-turn", "um-bogus", p.ClientUserMessageID, "")
					writeUserItem("item/started", threadID, turnID, "um-send-early", p.ClientUserMessageID, "")
					if markerPath != "" {
						_ = os.WriteFile(markerPath, []byte("early-sent"), 0o600)
					}
					waitForRelease()
					writeFakeTurnNotification(writeFrame, "turn/started", threadID, turnID, "inProgress")
					writeFakeTurnStartResult(writeFrame, req.ID, turnID)
					writeUserItem("item/completed", threadID, turnID, "um-send-1", p.ClientUserMessageID, "")
					continue
				}

				writeFakeTurnStartResult(writeFrame, req.ID, turnID)
				writeFakeTurnNotification(writeFrame, "turn/started", threadID, turnID, "inProgress")
				if turnCount == 2 && len(deferredStartReqID) > 0 {
					switch scenario {
					case "late_start_after_next_turn_ack":
						writeFakeTurnStartResult(writeFrame, deferredStartReqID, deferredTurnID)
					case "late_start_after_next_turn_conflict":
						writeFakeTurnStartResult(writeFrame, deferredStartReqID, "native-conflict")
					case "late_start_after_next_turn_bad_frame":
						writeFrame(map[string]any{"id": deferredStartReqID, "result": map[string]any{"turn": map[string]any{"id": ""}}})
					}
					deferredStartReqID = nil
				}
				if scenario == "bogus_addresses" && turnCount == 1 {
					writeFrame(map[string]any{
						"method": "thread/started",
						"params": map[string]any{
							"thread": map[string]any{
								"id":             "sub-thread-1",
								"parentThreadId": threadID,
							},
						},
					})
				}
				if scenario == "late_after_turn_change" && turnCount == 2 && lateSteerClientID != "" {
					writeUserItem("item/completed", threadID, "native-turn-1", "um-late-1", lateSteerClientID, "")
					writeUserItem("item/completed", threadID, "native-turn-1", "um-late-1", lateSteerClientID, "")
				}

			case "turn/steer":
				var p struct {
					ClientUserMessageID string `json:"clientUserMessageId"`
					ExpectedTurnID      string `json:"expectedTurnId"`
				}
				_ = json.Unmarshal(req.Params, &p)

				switch scenario {
				case "early_and_dup_steer":
					writeUserItem("item/started", threadID, p.ExpectedTurnID, "um-early-1", p.ClientUserMessageID, "")
					writeFrame(map[string]any{"id": req.ID, "result": map[string]any{"turnId": p.ExpectedTurnID}})
					writeUserItem("item/completed", threadID, p.ExpectedTurnID, "um-early-1", p.ClientUserMessageID, "")

				case "late_after_turn_change":
					lateSteerClientID = p.ClientUserMessageID
					writeFrame(map[string]any{"id": req.ID, "result": map[string]any{"turnId": p.ExpectedTurnID}})
					writeFakeTurnNotification(writeFrame, "turn/completed", threadID, p.ExpectedTurnID, "completed")

				case "bogus_addresses":
					writeFrame(map[string]any{"id": req.ID, "result": map[string]any{"turnId": p.ExpectedTurnID}})
					writeUserItem("item/started", "sub-thread-1", p.ExpectedTurnID, "um-sub", p.ClientUserMessageID, "")
					writeUserItem("item/started", "foreign-thread", p.ExpectedTurnID, "um-foreign-th", p.ClientUserMessageID, "")
					writeUserItem("item/started", "", p.ExpectedTurnID, "um-empty-th", p.ClientUserMessageID, "")
					writeUserItem("item/started", threadID, "native-turn-other", "um-wrong-turn", p.ClientUserMessageID, "")
					writeUserItem("item/started", threadID, p.ExpectedTurnID, "um-padded-id", " "+p.ClientUserMessageID+" ", "")
					writeUserItem("item/started", threadID, p.ExpectedTurnID, "um-unknown-id", "foreign-client-id", "")
					writeRawUserItem("item/started", threadID, p.ExpectedTurnID, map[string]any{
						"type":     "userMessage",
						"id":       "um-bad-client-id",
						"clientId": map[string]any{"id": p.ClientUserMessageID},
						"content":  []map[string]any{{"type": "text", "text": p.ClientUserMessageID, "text_elements": []any{}}},
					})
					writeUserItem("item/completed", threadID, p.ExpectedTurnID, "um-real", p.ClientUserMessageID, "")
					writeFrame(map[string]any{
						"method": "item/completed",
						"params": map[string]any{
							"threadId": threadID,
							"turnId":   p.ExpectedTurnID,
							"item": map[string]any{
								"type":    "reasoning",
								"id":      "r-1",
								"content": []string{"first thought", "second thought"},
							},
						},
					})
					writeFrame(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{"threadId": threadID, "turnId": p.ExpectedTurnID, "itemId": "m-alive", "delta": "still-running"},
					})

				case "many_steers_late_registration":
					steerClientIDs = append(steerClientIDs, p.ClientUserMessageID)
					writeFrame(map[string]any{"id": req.ID, "result": map[string]any{"turnId": p.ExpectedTurnID}})
					if len(steerClientIDs) == 70 {
						writeUserItem("item/completed", threadID, p.ExpectedTurnID, "um-1", steerClientIDs[0], "")
						writeUserItem("item/completed", threadID, p.ExpectedTurnID, "um-70", steerClientIDs[69], "")
					}

				case "legacy_no_client_id":
					writeFrame(map[string]any{"id": req.ID, "result": map[string]any{"turnId": p.ExpectedTurnID}})
					writeUserItem("item/started", threadID, p.ExpectedTurnID, "um-legacy", "", p.ClientUserMessageID)
					writeRawUserItem("item/completed", threadID, p.ExpectedTurnID, map[string]any{
						"type": "userMessage",
						"id":   "um-legacy-no-content",
						"text": p.ClientUserMessageID,
					})
					writeRawUserItem("item/started", threadID, p.ExpectedTurnID, map[string]any{
						"type":     "userMessage",
						"id":       "um-numeric-client-id",
						"clientId": 123,
						"content":  []map[string]any{{"type": "text", "text": p.ClientUserMessageID, "text_elements": []any{}}},
					})
					writeRawUserItem("item/completed", threadID, p.ExpectedTurnID, map[string]any{
						"type":     "userMessage",
						"id":       "um-object-client-id",
						"clientId": map[string]any{"id": p.ClientUserMessageID},
						"content":  []map[string]any{{"type": "text", "text": p.ClientUserMessageID, "text_elements": []any{}}},
					})
					writeRawUserItem("item/completed", threadID, p.ExpectedTurnID, map[string]any{
						"type":     "userMessage",
						"id":       "um-null-client-id",
						"clientId": nil,
						"content":  []map[string]any{{"type": "text", "text": p.ClientUserMessageID, "text_elements": []any{}}},
					})
					writeFrame(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{"threadId": threadID, "turnId": p.ExpectedTurnID, "itemId": "m1", "delta": "still-alive"},
					})

				case "reject_steer_then_bogus_item":
					writeFrame(map[string]any{
						"id":    req.ID,
						"error": map[string]any{"code": -32602, "message": "steer rejected"},
					})
					waitForRelease()
					writeUserItem("item/started", threadID, p.ExpectedTurnID, "um-unknown", "unknown-after-reject", "")
					writeFrame(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{"threadId": threadID, "turnId": p.ExpectedTurnID, "itemId": "m2", "delta": "after-reject"},
					})

				case "late_steer_reject", "late_steer_ack", "late_steer_mismatched_ack":
					writeFakeTurnNotification(writeFrame, "turn/completed", threadID, p.ExpectedTurnID, "completed")
					if markerPath != "" {
						_ = os.WriteFile(markerPath, []byte("received"), 0o600)
					}
					waitForRelease()
					switch scenario {
					case "late_steer_reject":
						writeFrame(map[string]any{
							"id":    req.ID,
							"error": map[string]any{"code": -32602, "message": "late steer rejected"},
						})
					case "late_steer_mismatched_ack":
						writeFrame(map[string]any{"id": req.ID, "result": map[string]any{"turnId": "unrelated-turn"}})
					default:
						writeFrame(map[string]any{"id": req.ID, "result": map[string]any{"turnId": p.ExpectedTurnID}})
					}

				case "mismatched_steer_ack":
					writeFrame(map[string]any{"id": req.ID, "result": map[string]any{"turnId": "unrelated-turn"}})

				case "steer_ack_then_exit":
					writeFrame(map[string]any{"id": req.ID, "result": map[string]any{"turnId": p.ExpectedTurnID}})
					return

				case "late_steer_ack_then_exit", "steer_silent_exit":
					if markerPath != "" {
						_ = os.WriteFile(markerPath, []byte("received"), 0o600)
					}
					waitForRelease()
					if scenario == "late_steer_ack_then_exit" {
						writeFrame(map[string]any{"id": req.ID, "result": map[string]any{"turnId": p.ExpectedTurnID}})
					}
					return

				case "late_steer_active_ack":
					if markerPath != "" {
						_ = os.WriteFile(markerPath, []byte("received"), 0o600)
					}
					waitForRelease()
					writeFrame(map[string]any{"id": req.ID, "result": map[string]any{"turnId": p.ExpectedTurnID}})

				case "late_steer_never_responds":
					writeFakeTurnNotification(writeFrame, "turn/completed", threadID, p.ExpectedTurnID, "completed")
					if markerPath != "" {
						_ = os.WriteFile(markerPath, []byte("received"), 0o600)
					}

				default:
					writeFrame(map[string]any{"id": req.ID, "result": map[string]any{"turnId": p.ExpectedTurnID}})
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func deliveryFakeDriver(scenario string, extraEnv map[string]string, maxFrameBytes int) *codex.Driver {
	env := map[string]string{
		"ZAVOD_CODEX_DELIVERY_SCENARIO": scenario,
	}
	for k, v := range extraEnv {
		env[k] = v
	}
	return codex.New(codex.Config{
		BinaryPath:       os.Args[0],
		BaseArgs:         []string{"-test.run=^TestHelperCodexDeliveryProcess$"},
		ExtraEnv:         env,
		MaxFrameBytes:    maxFrameBytes,
		CloseGrace:       100 * time.Millisecond,
		InitTimeout:      5 * time.Second,
		InterruptTimeout: 250 * time.Millisecond,
		Models:           codex.DefaultModels(),
	})
}

type recordedEvidence struct {
	seq          int64
	streamID     string
	turnID       string
	attemptID    string
	evidence     domain.DeliveryEvidence
	errorCode    string
	errorMessage string
	rawPayload   string
}

func collectDeliveryEvidence(t *testing.T, sink *recordingSink) []recordedEvidence {
	t.Helper()
	sink.mu.Lock()
	events := append([]domain.NewStreamEvent(nil), sink.events...)
	sink.mu.Unlock()

	var out []recordedEvidence
	for _, ev := range events {
		if ev.Kind != domain.StreamEventKindTurn {
			continue
		}
		var p domain.TurnEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
			t.Fatalf("unmarshal turn payload: %v", err)
		}
		if p.DeliveryEvidence == "" {
			continue
		}
		out = append(out, recordedEvidence{
			streamID:     ev.StreamID,
			turnID:       ev.TurnID,
			attemptID:    p.DeliveryAttemptID,
			evidence:     p.DeliveryEvidence,
			errorCode:    p.ErrorCode,
			errorMessage: p.ErrorMessage,
			rawPayload:   string(ev.PayloadJSON),
		})
	}
	return out
}

func collectStoredEvidence(t *testing.T, st *store.Store, sessionID string) []recordedEvidence {
	t.Helper()
	snap, err := st.ReadSessionSnapshot(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	var out []recordedEvidence
	for _, ev := range snap.Events {
		if ev.Kind != domain.StreamEventKindTurn {
			continue
		}
		var p domain.TurnEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
			t.Fatalf("unmarshal stored turn payload: %v", err)
		}
		if p.DeliveryEvidence == "" {
			continue
		}
		out = append(out, recordedEvidence{
			seq:          ev.Seq,
			streamID:     ev.StreamID,
			turnID:       ev.TurnID,
			attemptID:    p.DeliveryAttemptID,
			evidence:     p.DeliveryEvidence,
			errorCode:    p.ErrorCode,
			errorMessage: p.ErrorMessage,
			rawPayload:   string(ev.PayloadJSON),
		})
	}
	return out
}

func newDeliveryEngineStack(t *testing.T, scenario string, extraEnv map[string]string) (*store.Store, *engine.Engine, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "delivery.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	drv := deliveryFakeDriver(scenario, extraEnv, 0)
	eng, err := engine.New(engine.Config{
		Store:   st,
		Drivers: map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-" + scenario,
		Title:     scenario,
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return st, eng, created.Session.ID
}

func TestSteerDeliveryEvidenceEarlyAndDuplicateRegistration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	logPath := filepath.Join(t.TempDir(), "stdin.log")
	st, eng, sessionID := newDeliveryEngineStack(t, "early_and_dup_steer", map[string]string{
		"ZAVOD_CODEX_LOG_FILE": logPath,
	})

	sendRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-send-1", SessionID: sessionID, Mode: domain.InputModeSend, Text: "start",
	})
	if err != nil || sendRes.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SubmitInput send: res=%+v err=%v", sendRes, err)
	}
	steerRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-steer-1", SessionID: sessionID, Mode: domain.InputModeSteer, Text: "steer early",
	})
	if err != nil || steerRes.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SubmitInput steer: res=%+v err=%v", steerRes, err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		var sawReg, sawAck bool
		for _, ev := range collectStoredEvidence(t, st, sessionID) {
			if ev.attemptID != steerRes.DeliveryAttemptID {
				continue
			}
			if ev.evidence == domain.DeliveryEvidenceRegistered {
				sawReg = true
			}
			if ev.evidence == domain.DeliveryEvidenceAcknowledged {
				sawAck = true
			}
		}
		return sawReg && sawAck
	})
	// Allow trailing duplicate item/completed to arrive and be deduplicated by the store.
	time.Sleep(50 * time.Millisecond)

	var regSeq, ackSeq int64
	var regCount, ackCount int
	for _, ev := range collectStoredEvidence(t, st, sessionID) {
		if ev.attemptID != steerRes.DeliveryAttemptID {
			continue
		}
		switch ev.evidence {
		case domain.DeliveryEvidenceRegistered:
			regSeq = ev.seq
			regCount++
		case domain.DeliveryEvidenceAcknowledged:
			ackSeq = ev.seq
			ackCount++
		default:
			t.Fatalf("unexpected evidence kind: %+v", ev)
		}
	}
	if regCount != 1 || ackCount != 1 {
		t.Fatalf("got registered=%d acknowledged=%d, want 1 each", regCount, ackCount)
	}
	if regSeq >= ackSeq {
		t.Fatalf("expected early registered (seq=%d) before acknowledged (seq=%d)", regSeq, ackSeq)
	}

	// Ensure userMessage did not synthesize a duplicate user message event.
	snap, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	var userMsgs int
	for _, ev := range snap.Events {
		if ev.Kind == domain.StreamEventKindMessage && strings.Contains(string(ev.PayloadJSON), `"role":"user"`) {
			userMsgs++
		}
	}
	if userMsgs != 2 {
		t.Fatalf("expected 2 user message events (send+steer), got %d", userMsgs)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if !strings.Contains(string(raw), `"method":"turn/steer"`) ||
		!strings.Contains(string(raw), `"clientUserMessageId":"`+steerRes.DeliveryAttemptID+`"`) {
		t.Fatalf("turn/steer missing clientUserMessageId: %s", raw)
	}
}

func TestSteerDeliveryEvidenceLateRegistrationAfterTurnChange(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, eng, sessionID := newDeliveryEngineStack(t, "late_after_turn_change", nil)

	send1, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-1", SessionID: sessionID, Mode: domain.InputModeSend, Text: "first",
	})
	if err != nil || send1.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SubmitInput 1: res=%+v err=%v", send1, err)
	}
	steer1, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-steer-late", SessionID: sessionID, Mode: domain.InputModeSteer, Text: "steer late",
	})
	if err != nil || steer1.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SubmitInput steer: res=%+v err=%v", steer1, err)
	}

	var turn1ID string
	waitUntil(t, 2*time.Second, func() bool {
		snap, snapErr := st.ReadSessionSnapshot(ctx, sessionID)
		if snapErr != nil || snap.Session.Status != domain.SessionStatusIdle {
			return false
		}
		for _, ev := range snap.Events {
			if ev.Kind == domain.StreamEventKindTurn && strings.Contains(string(ev.PayloadJSON), `"status":"completed"`) {
				turn1ID = ev.TurnID
				return true
			}
		}
		return false
	})

	send2, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-2", SessionID: sessionID, Mode: domain.InputModeSend, Text: "second",
	})
	if err != nil || send2.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SubmitInput 2: res=%+v err=%v", send2, err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		for _, ev := range collectStoredEvidence(t, st, sessionID) {
			if ev.evidence == domain.DeliveryEvidenceRegistered && ev.attemptID == steer1.DeliveryAttemptID {
				return true
			}
		}
		return false
	})
	time.Sleep(50 * time.Millisecond)

	var regs []recordedEvidence
	for _, ev := range collectStoredEvidence(t, st, sessionID) {
		if ev.evidence == domain.DeliveryEvidenceRegistered {
			regs = append(regs, ev)
		}
	}
	if len(regs) != 1 || regs[0].turnID != turn1ID || regs[0].attemptID != steer1.DeliveryAttemptID {
		t.Fatalf("expected single late registration attributed to %q, got %+v", turn1ID, regs)
	}
}

func TestDeliveryEvidenceIgnoresForeignSubagentWrongTurnAndUnknownClientID(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, eng, sessionID := newDeliveryEngineStack(t, "bogus_addresses", nil)

	if res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-1", SessionID: sessionID, Mode: domain.InputModeSend, Text: "first",
	}); err != nil || res.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SubmitInput: res=%+v err=%v", res, err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		snap, snapErr := st.ReadSessionSnapshot(ctx, sessionID)
		if snapErr != nil {
			return false
		}
		for _, strm := range snap.Streams {
			if strm.ID == "sub-thread-1" {
				return true
			}
		}
		return false
	})

	steerRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-steer", SessionID: sessionID, Mode: domain.InputModeSteer, Text: "steer",
	})
	if err != nil || steerRes.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("Steer: res=%+v err=%v", steerRes, err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		snap, snapErr := st.ReadSessionSnapshot(ctx, sessionID)
		if snapErr != nil {
			return false
		}
		for _, ev := range snap.Events {
			if ev.Kind == domain.StreamEventKindMessage && strings.Contains(string(ev.PayloadJSON), "still-running") {
				return true
			}
		}
		return false
	})

	var regs []recordedEvidence
	for _, ev := range collectStoredEvidence(t, st, sessionID) {
		if ev.evidence == domain.DeliveryEvidenceRegistered {
			regs = append(regs, ev)
		}
	}
	if len(regs) != 1 || regs[0].attemptID != steerRes.DeliveryAttemptID {
		t.Fatalf("expected exactly one valid registration for %q, got %+v", steerRes.DeliveryAttemptID, regs)
	}

	// Verify non-userMessage items (including reasoning with []string content) still decode normally.
	snap, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	var sawReasoning bool
	for _, ev := range snap.Events {
		if ev.Kind == domain.StreamEventKindThinking && strings.Contains(string(ev.PayloadJSON), `first thought\nsecond thought`) {
			sawReasoning = true
		}
	}
	if !sawReasoning {
		t.Fatalf("expected reasoning item with []string content to decode normally")
	}
}

func TestDeliveryEvidenceMoreThan64ObservationsNoEviction(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	sink := newRecordingSink()

	sess, err := deliveryFakeDriver("many_steers_late_registration", nil, 0).
		Start(ctx, domain.LaunchSpec{SessionID: "s-many", LaunchAttemptID: 1, WorkspaceDir: dir}, nil, sink)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	if out := sess.SendInput(ctx, domain.TurnInput{TurnID: "local-turn-1", Text: "start"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("SendInput: %+v", out)
	}
	for i := 1; i <= 70; i++ {
		attID := fmt.Sprintf("att-steer-%03d", i)
		out := sess.Steer(ctx, domain.TurnInput{TurnID: "local-turn-1", Text: attID}, domain.DeliveryGuard{DeliveryAttemptID: attID})
		if out.State != domain.DeliveryStateDelivered {
			t.Fatalf("Steer %d: %+v", i, out)
		}
	}

	waitUntil(t, 3*time.Second, func() bool {
		var sawFirst, sawLast bool
		for _, ev := range collectDeliveryEvidence(t, sink) {
			if ev.evidence != domain.DeliveryEvidenceRegistered || ev.turnID != "local-turn-1" {
				continue
			}
			if ev.attemptID == "att-steer-001" {
				sawFirst = true
			}
			if ev.attemptID == "att-steer-070" {
				sawLast = true
			}
		}
		return sawFirst && sawLast
	})
}

func TestDeliveryEvidenceLegacyServerAndMissingGuardID(t *testing.T) {
	t.Run("LegacyServerWithoutClientID", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		dir := t.TempDir()
		logPath := filepath.Join(dir, "legacy.log")
		sink := newRecordingSink()

		sess, err := deliveryFakeDriver("legacy_no_client_id", map[string]string{"ZAVOD_CODEX_LOG_FILE": logPath}, 0).
			Start(ctx, domain.LaunchSpec{SessionID: "s-legacy", LaunchAttemptID: 1, WorkspaceDir: dir}, nil, sink)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = sess.Close(context.Background()) }()

		if out := sess.SendInput(ctx, domain.TurnInput{TurnID: "local-1", Text: "first"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
			t.Fatalf("SendInput: %+v", out)
		}
		if out := sess.Steer(ctx, domain.TurnInput{TurnID: "local-1", Text: "steer without clientId"}, domain.DeliveryGuard{DeliveryAttemptID: "att-legacy"}); out.State != domain.DeliveryStateDelivered {
			t.Fatalf("Steer: %+v", out)
		}

		waitUntil(t, 2*time.Second, func() bool {
			sink.mu.Lock()
			defer sink.mu.Unlock()
			for _, ev := range sink.events {
				if ev.Kind == domain.StreamEventKindMessage && strings.Contains(string(ev.PayloadJSON), "still-alive") {
					return true
				}
			}
			return false
		})

		got := collectDeliveryEvidence(t, sink)
		if len(got) != 1 || got[0].evidence != domain.DeliveryEvidenceAcknowledged || got[0].attemptID != "att-legacy" {
			t.Fatalf("expected only acknowledged without registration on legacy server, got %+v", got)
		}
		raw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read log: %v", err)
		}
		if count := strings.Count(string(raw), `"method":"turn/steer"`); count != 1 {
			t.Fatalf("expected 1 turn/steer without silent retry, got %d", count)
		}
	})

	t.Run("NoGuardIDSkipsObservation", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		dir := t.TempDir()
		sink := newRecordingSink()

		sess, err := deliveryFakeDriver("early_and_dup_steer", nil, 0).
			Start(ctx, domain.LaunchSpec{SessionID: "s-noguard", LaunchAttemptID: 1, WorkspaceDir: dir}, nil, sink)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = sess.Close(context.Background()) }()

		if out := sess.SendInput(ctx, domain.TurnInput{TurnID: "local-1", Text: "first"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
			t.Fatalf("SendInput: %+v", out)
		}
		if out := sess.Steer(ctx, domain.TurnInput{TurnID: "local-1", Text: "steer"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
			t.Fatalf("Steer: %+v", out)
		}
		time.Sleep(50 * time.Millisecond)

		if got := collectDeliveryEvidence(t, sink); len(got) != 0 {
			t.Fatalf("expected no delivery evidence without guard ID, got %+v", got)
		}
	})
}

func TestDeliveryEvidenceNotPromotedOnRejectionOrUncertain(t *testing.T) {
	t.Run("RPCRejection", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		releasePath := filepath.Join(t.TempDir(), "after-reject.go")
		st, eng, sessionID := newDeliveryEngineStack(t, "reject_steer_then_bogus_item", map[string]string{
			"ZAVOD_CODEX_RELEASE_FILE": releasePath,
		})

		if res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-send", SessionID: sessionID, Mode: domain.InputModeSend, Text: "first",
		}); err != nil || res.DeliveryState != domain.DeliveryStateDelivered {
			t.Fatalf("SendInput: res=%+v err=%v", res, err)
		}
		steerRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-steer-rej", SessionID: sessionID, Mode: domain.InputModeSteer, Text: "steer",
		})
		if err != nil || steerRes.DeliveryState != domain.DeliveryStateNotSent {
			t.Fatalf("expected NotSent on RPC error, got res=%+v err=%v", steerRes, err)
		}
		if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
			t.Fatalf("write release: %v", err)
		}
		waitUntil(t, 2*time.Second, func() bool {
			snap, snapErr := st.ReadSessionSnapshot(ctx, sessionID)
			if snapErr != nil {
				return false
			}
			for _, ev := range snap.Events {
				if ev.Kind == domain.StreamEventKindMessage && strings.Contains(string(ev.PayloadJSON), "after-reject") {
					return true
				}
			}
			return false
		})
		var steerEvs []recordedEvidence
		for _, ev := range collectStoredEvidence(t, st, sessionID) {
			if ev.attemptID == steerRes.DeliveryAttemptID {
				steerEvs = append(steerEvs, ev)
			}
		}
		if len(steerEvs) != 1 ||
			steerEvs[0].evidence != domain.DeliveryEvidenceRejected ||
			steerEvs[0].errorCode != "rpc_error_-32602" ||
			steerEvs[0].errorMessage != "" ||
			strings.Contains(steerEvs[0].rawPayload, "steer rejected") {
			t.Fatalf("rejected steer must record only rejected evidence without RPC text, got %+v", steerEvs)
		}
	})

	t.Run("UncertainMismatchedAck", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		dir := t.TempDir()
		sink := newRecordingSink()

		sess, err := deliveryFakeDriver("mismatched_steer_ack", nil, 0).
			Start(ctx, domain.LaunchSpec{SessionID: "s-unc", LaunchAttemptID: 1, WorkspaceDir: dir}, nil, sink)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = sess.Close(context.Background()) }()

		if out := sess.SendInput(ctx, domain.TurnInput{TurnID: "local-1", Text: "first"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
			t.Fatalf("SendInput: %+v", out)
		}
		out := sess.Steer(ctx, domain.TurnInput{TurnID: "local-1", Text: "steer"}, domain.DeliveryGuard{DeliveryAttemptID: "att-uncertain"})
		if out.State != domain.DeliveryStateUncertain || out.ErrorCode != "invalid_response" {
			t.Fatalf("expected Uncertain invalid_response, got %+v", out)
		}
		if got := collectDeliveryEvidence(t, sink); len(got) != 0 {
			t.Fatalf("uncertain steer must not emit acknowledged evidence, got %+v", got)
		}
	})

	t.Run("BeforeWriteRejected", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		dir := t.TempDir()
		sink := newRecordingSink()

		sess, err := deliveryFakeDriver("early_and_dup_steer", nil, 0).
			Start(ctx, domain.LaunchSpec{SessionID: "s-bw", LaunchAttemptID: 1, WorkspaceDir: dir}, nil, sink)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = sess.Close(context.Background()) }()

		if out := sess.SendInput(ctx, domain.TurnInput{TurnID: "local-1", Text: "first"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
			t.Fatalf("SendInput: %+v", out)
		}
		out := sess.Steer(ctx, domain.TurnInput{TurnID: "local-1", Text: "steer"}, domain.DeliveryGuard{
			DeliveryAttemptID: "att-bw",
			BeforeWrite:       func() error { return domain.ErrLaunchSuperseded },
		})
		if out.State != domain.DeliveryStateNotSent {
			t.Fatalf("expected NotSent, got %+v", out)
		}
		if got := collectDeliveryEvidence(t, sink); len(got) != 0 {
			t.Fatalf("before-write rejection must not emit delivery evidence, got %+v", got)
		}
	})
}

func TestSendInputDeliveryEvidenceIgnoresUnknownNativeTurnBeforeTurnStarted(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	markerPath := filepath.Join(dir, "early.seen")
	releasePath := filepath.Join(dir, "release.go")
	sink := newRecordingSink()

	sess, err := deliveryFakeDriver("send_early_registration_gated", map[string]string{
		"ZAVOD_CODEX_MARKER_FILE":  markerPath,
		"ZAVOD_CODEX_RELEASE_FILE": releasePath,
	}, 0).Start(ctx, domain.LaunchSpec{SessionID: "s-send-boundary", LaunchAttemptID: 1, WorkspaceDir: dir}, nil, sink)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	sendDone := make(chan domain.DeliveryOutcome, 1)
	go func() {
		sendDone <- sess.SendInput(ctx, domain.TurnInput{
			TurnID: "local-send-1",
			Text:   "hello",
		}, domain.DeliveryGuard{DeliveryAttemptID: "att-send-1"})
	}()

	waitForFile(t, markerPath, 2*time.Second)
	time.Sleep(40 * time.Millisecond)

	// Neither an unknown native turn nor an unproven pre-turn/started item may emit
	// registered or establish activeTurnID before turn/started or turn/start response.
	if got := collectDeliveryEvidence(t, sink); len(got) != 0 {
		t.Fatalf("expected no evidence before turn/started, got %+v", got)
	}
	earlySteer := sess.Steer(ctx, domain.TurnInput{TurnID: "local-send-1", Text: "too early"}, domain.DeliveryGuard{DeliveryAttemptID: "att-early-steer"})
	if earlySteer.State != domain.DeliveryStateNotSent || earlySteer.ErrorCode != "no_active_turn" {
		t.Fatalf("userMessage before turn/started shifted send start boundary; steer=%+v", earlySteer)
	}

	if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
		t.Fatalf("write release: %v", err)
	}
	select {
	case out := <-sendDone:
		if out.State != domain.DeliveryStateDelivered {
			t.Fatalf("SendInput: %+v", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SendInput did not complete")
	}

	waitUntil(t, 2*time.Second, func() bool {
		var regCount, ackCount int
		for _, ev := range collectDeliveryEvidence(t, sink) {
			if ev.turnID == "local-send-1" && ev.attemptID == "att-send-1" {
				if ev.evidence == domain.DeliveryEvidenceRegistered {
					regCount++
				}
				if ev.evidence == domain.DeliveryEvidenceAcknowledged {
					ackCount++
				}
			}
		}
		return regCount == 1 && ackCount == 1
	})
}

func TestSteerDeliveryAttemptIDRespectsFrameSizeLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	attemptID := "att-steer-frame-boundary"
	text := strings.Repeat("s", 1024)
	wire, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      int64(-1 << 63),
		"method":  "turn/steer",
		"params": map[string]any{
			"threadId":            "thread-delivery-1",
			"clientUserMessageId": attemptID,
			"expectedTurnId":      "native-turn-1",
			"input":               []map[string]string{{"type": "text", "text": text}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	exactLimit := len(wire) + 1

	runCase := func(t *testing.T, limit int, wantDelivered bool) {
		t.Helper()
		dir := t.TempDir()
		logPath := filepath.Join(dir, "frame.log")
		sink := newRecordingSink()
		sess, err := deliveryFakeDriver("exact_frame_steer", map[string]string{"ZAVOD_CODEX_LOG_FILE": logPath}, limit).
			Start(ctx, domain.LaunchSpec{SessionID: "s-frame", LaunchAttemptID: 1, WorkspaceDir: dir}, nil, sink)
		if err != nil {
			t.Fatalf("Start(limit=%d): %v", limit, err)
		}
		defer func() { _ = sess.Close(context.Background()) }()

		if out := sess.SendInput(ctx, domain.TurnInput{TurnID: "local-1", Text: "go"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
			t.Fatalf("SendInput: %+v", out)
		}
		out := sess.Steer(ctx, domain.TurnInput{TurnID: "local-1", Text: text}, domain.DeliveryGuard{DeliveryAttemptID: attemptID})
		if wantDelivered {
			if out.State != domain.DeliveryStateDelivered {
				t.Fatalf("expected Delivered at exact limit %d, got %+v", limit, out)
			}
			got := collectDeliveryEvidence(t, sink)
			if len(got) != 1 || got[0].evidence != domain.DeliveryEvidenceAcknowledged || got[0].attemptID != attemptID {
				t.Fatalf("expected acknowledged at exact limit, got %+v", got)
			}
			return
		}
		if out.State != domain.DeliveryStateNotSent || !errors.Is(out.Err, domain.ErrPayloadTooLarge) {
			t.Fatalf("expected NotSent+ErrPayloadTooLarge at limit %d, got %+v", limit, out)
		}
		if got := collectDeliveryEvidence(t, sink); len(got) != 0 {
			t.Fatalf("oversized steer must not emit evidence, got %+v", got)
		}
		raw, _ := os.ReadFile(logPath)
		if strings.Contains(string(raw), `"method":"turn/steer"`) {
			t.Fatalf("oversized turn/steer must not be written to stdin: %s", raw)
		}
	}

	if exactLimit < 256 {
		t.Fatalf("unexpectedly small exactLimit=%d", exactLimit)
	}
	runCase(t, exactLimit, true)
	runCase(t, exactLimit-1, false)
}
