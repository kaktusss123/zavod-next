package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/process"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func TestSessionMCPOnNewAndLoad(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	workspace, project := t.TempDir(), t.TempDir()
	for native, method := range map[string]string{"": "session/new", "native-1": "session/load"} {
		cfg, log := fakeConfig(t, "normal")
		startSession(t, New(cfg), domain.LaunchSpec{
			WorkspaceDir: workspace, NativeSessionID: native,
			Projects: []domain.ProjectRef{{CanonicalPath: project}},
		}, recordingSink())
		frames := wantMethods(t, log, "initialize", method)
		var params struct {
			Cwd        string
			MCPServers []map[string]any
		}
		if err := json.Unmarshal(frames[1].Params, &params); err != nil {
			t.Fatal(err)
		}
		want := []map[string]any{{
			"name": "zavod", "command": executable, "env": []any{},
			"args": []any{"mcp", "--session-dir", workspace},
		}}
		if params.Cwd != project || !reflect.DeepEqual(params.MCPServers, want) {
			t.Fatalf("wrong %s settings: %+v", method, params)
		}
		wantACPArgs(t, log, "acp", "--process-per-session", "--add-dir", workspace)
	}
}

func TestStartSendAndCancelActivePrompt(t *testing.T) {
	cfg, log := fakeConfig(t, "normal")
	sink := recordingSink()
	spec := domain.LaunchSpec{ModelID: "pro", ThinkingLevel: "medium", PermissionMode: "auto"}
	session := startSession(t, New(cfg), spec, sink)
	if session.NativeSessionID() != "native-1" || session.PID() <= 0 || session.PGID() <= 0 {
		t.Fatalf("invalid session identity: %q, pid=%d pgid=%d", session.NativeSessionID(), session.PID(), session.PGID())
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	send(t, session, ctx, "held-turn", "hold")
	cancel()
	ev := receive(t, sink.events)
	var thought domain.ThinkingEventPayload
	if err := json.Unmarshal(ev.PayloadJSON, &thought); err != nil || ev.Kind != domain.StreamEventKindThinking ||
		ev.TurnID != "held-turn" || thought.Text != "Thinking" || !thought.Delta {
		t.Fatalf("unexpected thought event %+v (%v)", ev, err)
	}

	if err := session.StopTurn(t.Context()); err != nil {
		t.Fatal(err)
	}
	stopped, events := terminal(t, sink, "held-turn")
	wantCacheRead := int64(4)
	wantCtxUsed := int64(16384)
	wantCtxLimit := int64(32768)
	if stopped.Status != domain.TurnStatusInterrupted || !reflect.DeepEqual(stopped.Usage, &domain.TokenUsage{
		InputTokens: 21, CacheReadTokens: &wantCacheRead, OutputTokens: 9,
		ContextUsed: &wantCtxUsed, ContextLimit: &wantCtxLimit, UsageScope: domain.TokenUsageScopeTurn,
	}) {
		t.Fatalf("unexpected cancel result %+v", stopped)
	}
	var tools []domain.ToolCallEventPayload
	var msg domain.MessageEventPayload
	for _, event := range events {
		switch event.Kind {
		case domain.StreamEventKindToolCall:
			var tool domain.ToolCallEventPayload
			if err := json.Unmarshal(event.PayloadJSON, &tool); err != nil {
				t.Fatal(err)
			}
			tools = append(tools, tool)
		case domain.StreamEventKindMessage:
			if err := json.Unmarshal(event.PayloadJSON, &msg); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(tools) != 2 || tools[0].Status != domain.ToolCallStatusRunning || tools[1].Status != domain.ToolCallStatusCompleted ||
		tools[1].Category != domain.ToolCallCategoryBash || tools[1].Name != "run_command" ||
		tools[1].ToolCallID != "call" || !tools[1].OutputTruncated || len(tools[1].Output) != maxToolOutputBytes {
		t.Fatalf("unexpected tool updates (%d)", len(tools))
	}
	if msg.Text != "Answer" || msg.Role != "assistant" || !msg.Delta {
		t.Fatalf("unexpected assistant chunk %+v", msg)
	}
	send(t, session, t.Context(), "second", "continue")
	completed, _ := terminal(t, sink, "second")
	if completed.Status != domain.TurnStatusCompleted || completed.Usage == nil || completed.Usage.InputTokens != 15 {
		t.Fatalf("unexpected terminal %+v", completed)
	}
	frames := wantMethods(t, log, "initialize", "session/new", "session/set_config_option",
		"session/set_config_option", "session/set_mode", "session/prompt", "session/cancel", "session/prompt")
	for idx, fields := range map[int]map[string]string{
		2: {"sessionId": "native-1", "configId": "model", "value": "pro"},
		3: {"sessionId": "native-1", "configId": "thought_level", "value": "medium"},
		4: {"sessionId": "native-1", "modeId": "auto"},
		6: {"sessionId": "native-1"},
	} {
		var params map[string]string
		if err := json.Unmarshal(frames[idx].Params, &params); err != nil || !reflect.DeepEqual(params, fields) {
			t.Fatalf("unexpected params for %s: %v (%v)", frames[idx].Method, params, err)
		}
	}
	if len(frames[6].ID) != 0 {
		t.Fatalf("cancel was a request: %s", frames[6].ID)
	}
	for range 2 {
		if err := session.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	_ = receive(t, sink.exits)
}

func TestPromptGuardFrameLimitAndAttachments(t *testing.T) {
	cfg, log := fakeConfig(t, "normal")
	cfg.MaxFrameBytes = 2500
	sink := recordingSink()
	dir := t.TempDir()
	session := startSession(t, New(cfg), domain.LaunchSpec{WorkspaceDir: dir}, sink)
	guard := domain.DeliveryGuard{BeforeWrite: func() error { return domain.ErrLaunchSuperseded }}
	outcome := session.SendInput(t.Context(), domain.TurnInput{Text: "refused"}, guard)
	if outcome.State != domain.DeliveryStateNotSent || !errors.Is(outcome.Err, domain.ErrLaunchSuperseded) {
		t.Fatalf("guard refusal %+v", outcome)
	}
	guard = domain.DeliveryGuard{WithWriteAttempt: func(write func()) error { return domain.ErrForbidden }}
	outcome = session.SendInput(t.Context(), domain.TurnInput{Text: "refused again"}, guard)
	if outcome.State != domain.DeliveryStateNotSent || !errors.Is(outcome.Err, domain.ErrForbidden) {
		t.Fatalf("guard syscall refusal %+v", outcome)
	}
	outcome = session.SendInput(t.Context(), domain.TurnInput{Text: strings.Repeat("<", 500)}, domain.DeliveryGuard{})
	if outcome.State != domain.DeliveryStateNotSent || !errors.Is(outcome.Err, domain.ErrPayloadTooLarge) {
		t.Fatalf("oversized prompt %+v", outcome)
	}
	image := domain.AttachmentRef{RelativePath: "uploads/image.png", MimeType: "image/png", Data: []byte("PNG"), SizeBytes: 3}
	file := domain.AttachmentRef{RelativePath: "uploads/report.txt", MimeType: "text/plain"}
	image.SizeBytes = 2000
	outcome = session.SendInput(t.Context(), domain.TurnInput{Attachments: []domain.AttachmentRef{image}}, domain.DeliveryGuard{})
	if outcome.State != domain.DeliveryStateNotSent || !errors.Is(outcome.Err, domain.ErrPayloadTooLarge) {
		t.Fatalf("oversized image %+v", outcome)
	}
	wantMethods(t, log, "initialize", "session/new")
	image.SizeBytes = 3
	outcome = session.SendInput(t.Context(), domain.TurnInput{
		TurnID: "with-attachments", Text: "read the files", Attachments: []domain.AttachmentRef{image, file},
	}, domain.DeliveryGuard{})
	if outcome.State != domain.DeliveryStateDelivered {
		t.Fatalf("attachments were not delivered: %+v", outcome)
	}
	terminal(t, sink, "with-attachments")
	frames := wantMethods(t, log, "initialize", "session/new", "session/prompt")
	var params promptParams
	if err := json.Unmarshal(frames[2].Params, &params); err != nil || !reflect.DeepEqual(params.Prompt, []contentBlock{
		{Type: "text", Text: "read the files"},
		{Type: "image", MIMEType: "image/png", Data: "UE5H"},
		{Type: "text", Text: "Attached file: " + filepath.Join(dir, "uploads/report.txt")},
	}) {
		t.Fatalf("wrong ACP blocks %+v (%v)", params.Prompt, err)
	}
}

func TestOnSpawnedRefusalPrecedesInitializeAndKillsGroup(t *testing.T) {
	cfg, log := fakeConfig(t, "normal")
	var lease domain.RuntimeLease
	session, err := New(cfg).Start(t.Context(), domain.LaunchSpec{
		SessionID: "owner", LaunchAttemptID: 2, WorkspaceDir: t.TempDir(),
	}, func(spawned domain.RuntimeLease) error {
		lease = spawned
		return domain.ErrLaunchSuperseded
	}, nil)
	if session != nil || !errors.Is(err, domain.ErrLaunchSuperseded) ||
		lease.PGID <= 0 || lease.PID <= 0 || lease.SessionID != "owner" || lease.LaunchAttemptID != 2 {
		t.Fatalf("unexpected result %+v %+v (%v)", session, lease, err)
	}
	if live, err := process.GroupAlive(lease.PGID, 0); err != nil || live {
		t.Fatalf("refused child group still live: %v (%v)", live, err)
	}
	wantMethods(t, log)
}

func TestResumeAndMissingNativeSession(t *testing.T) {
	cfg, log := fakeConfig(t, "normal")
	d := New(cfg)
	sink := recordingSink()
	session := startSession(t, d, domain.LaunchSpec{NativeSessionID: "native-1"}, sink)
	if session.NativeSessionID() != "native-1" {
		t.Fatalf("unexpected resumed identity %q", session.NativeSessionID())
	}
	select {
	case event := <-sink.events:
		t.Fatalf("resume replay leaked into durable history: %+v", event)
	default:
	}
	if err := session.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, err := d.Start(t.Context(), domain.LaunchSpec{
		NativeSessionID: "unknown", WorkspaceDir: t.TempDir(), AllowMissingNativeSession: true,
	}, nil, nil)
	if !errors.Is(err, domain.ErrNativeSessionNotFound) {
		t.Fatalf("missing native session was not classified: %v", err)
	}
	wantMethods(t, log, "initialize", "session/load", "initialize", "session/load")
}

func TestPromptFailureAndTransportExitSettleTurn(t *testing.T) {
	for _, input := range []string{"error", "exit"} {
		t.Run(input, func(t *testing.T) {
			cfg, _ := fakeConfig(t, "normal")
			sink := recordingSink()
			session := startSession(t, New(cfg), domain.LaunchSpec{}, sink)
			send(t, session, t.Context(), "failed-turn", input)
			failed, _ := terminal(t, sink, "failed-turn")
			if failed.Status != domain.TurnStatusFailed || failed.ErrorMessage == "" {
				t.Fatalf("unexpected failed result %+v", failed)
			}
			if input == "exit" {
				if err := receive(t, sink.exits); err == nil {
					t.Fatal("expected process exit failure")
				}
			}
		})
	}
}

func TestPermissionIdentifiesScheduleResultWithoutInitialToolCall(t *testing.T) {
	cfg, _ := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink)
	send(t, session, t.Context(), "turn", "schedule-permission-only")
	dialog := receive(t, sink.dialogs)
	outcome := session.RespondDialog(t.Context(), dialog.RequestID, []byte(`{"decision":"approved"}`), domain.DeliveryGuard{})
	if outcome.State != domain.DeliveryStateDelivered || outcome.Err != nil {
		t.Fatalf("answer: %+v", outcome)
	}
	_, events := terminal(t, sink, "turn")
	for _, event := range events {
		if event.Kind != domain.StreamEventKindToolCall {
			continue
		}
		var tool domain.ToolCallEventPayload
		if err := json.Unmarshal(event.PayloadJSON, &tool); err != nil {
			t.Fatal(err)
		}
		if tool.Status == domain.ToolCallStatusCompleted && tool.ToolCallID == "schedule-call" {
			if tool.Name != "zavod/zavod_schedules" {
				t.Fatalf("schedule result was attributed to %q", tool.Name)
			}
			return
		}
	}
	t.Fatal("missing completed schedule result")
}

func TestPermissionAndElicitationDialogs(t *testing.T) {
	for _, tc := range []struct {
		name      string
		prompt    string
		kind      string
		decisions []string
		answer    string
		native    string
		openError bool
	}{
		{"approve", "permission", "confirm", []string{"approved", "denied", "allow_always", "cancel"}, `{"decision":"approved"}`, `{"outcome":{"outcome":"selected","optionId":"option-A"}}`, false},
		{"reject", "permission", "confirm", []string{"approved", "denied", "allow_always", "cancel"}, `{"decision":"denied"}`, `{"outcome":{"outcome":"selected","optionId":"option-B"}}`, false},
		{"allow always", "permission", "confirm", []string{"approved", "denied", "allow_always", "cancel"}, `{"decision":"allow_always"}`, `{"outcome":{"outcome":"selected","optionId":"option-forever"}}`, false},
		{"cancel", "permission", "confirm", []string{"approved", "denied", "allow_always", "cancel"}, `{"decision":"cancel"}`, `{"outcome":{"outcome":"cancelled"}}`, false},
		{"persistent only deny always", "permission-persistent-only", "confirm", []string{"allow_always", "deny_always", "cancel"}, `{"decision":"deny_always"}`, `{"outcome":{"outcome":"selected","optionId":"option-never"}}`, false},
		{"persistent only cancel", "permission-persistent-only", "confirm", []string{"allow_always", "deny_always", "cancel"}, `{"decision":"cancel"}`, `{"outcome":{"outcome":"cancelled"}}`, false},
		{"sink refuses", "permission", "", nil, "", `{"outcome":{"outcome":"cancelled"}}`, true},
		{"permission missing name", "permission-missing-name", "", nil, "", `{"outcome":{"outcome":"cancelled"}}`, false},
		{"permission blank name", "permission-blank-name", "", nil, "", `{"outcome":{"outcome":"cancelled"}}`, false},
		{"permission wrong name type", "permission-wrong-name-type", "", nil, "", `{"outcome":{"outcome":"cancelled"}}`, false},
		{"form", "elicitation", domain.DialogKindMCPElicitation, nil, `{"action":"accept","content":{"name":"yes"}}`, `{"action":"accept","content":{"name":"yes"}}`, false},
		{"form sink refuses", "elicitation", "", nil, "", `{"action":"cancel"}`, true},
		{"url unsupported", "elicitation-unsupported", "", nil, "", `{"action":"cancel"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, log := fakeConfig(t, "normal")
			sink := recordingSink()
			if tc.openError {
				sink.openErr = domain.ErrLaunchSuperseded
			}
			session := startSession(t, New(cfg), domain.LaunchSpec{}, sink)
			send(t, session, t.Context(), "dialog-turn", tc.prompt)
			if tc.kind != "" {
				dialog := receive(t, sink.dialogs)
				if dialog.Kind != tc.kind || dialog.StreamID != "root" {
					t.Fatalf("unexpected dialog %+v", dialog)
				}
				if tc.kind == "confirm" {
					var params struct {
						Decisions []string `json:"availableDecisions"`
					}
					if err := json.Unmarshal(dialog.PayloadJSON, &params); err != nil || !slices.Equal(params.Decisions, tc.decisions) {
						t.Fatalf("invalid confirm decisions: %+v, want %v (%v)", params, tc.decisions, err)
					}
					for _, rejected := range []string{`{"decision":"Always allow"}`, `{"decision":"option-forever"}`} {
						res := session.RespondDialog(t.Context(), dialog.RequestID, []byte(rejected), domain.DeliveryGuard{})
						if res.State != domain.DeliveryStateNotSent || !errors.Is(res.Err, domain.ErrBadRequest) {
							t.Fatalf("excluded persistent decision %s result %+v", rejected, res)
						}
					}
				}
				result := session.RespondDialog(t.Context(), dialog.RequestID, []byte(`{"decision":"unavailable"}`), domain.DeliveryGuard{})
				if result.State != domain.DeliveryStateNotSent || !errors.Is(result.Err, domain.ErrBadRequest) {
					t.Fatalf("invalid dialog answer result %+v", result)
				}
				guard := domain.DeliveryGuard{WithWriteAttempt: func(func()) error { return domain.ErrForbidden }}
				result = session.RespondDialog(t.Context(), dialog.RequestID, []byte(tc.answer), guard)
				if result.State != domain.DeliveryStateNotSent || !errors.Is(result.Err, domain.ErrForbidden) {
					t.Fatalf("guard-refused dialog response %+v", result)
				}
				result = session.RespondDialog(t.Context(), dialog.RequestID, []byte(tc.answer), domain.DeliveryGuard{})
				if result.State != domain.DeliveryStateDelivered || result.Err != nil {
					t.Fatalf("valid dialog response %+v", result)
				}
			}
			end, _ := terminal(t, sink, "dialog-turn")
			if end.Status != domain.TurnStatusCompleted {
				t.Fatalf("unexpected terminal %+v", end)
			}
			if tc.kind == "" && len(sink.dialogs) != 0 {
				t.Fatal("refused dialog was opened")
			}
			frames := wantMethods(t, log, "initialize", "session/new", "session/prompt", "")
			if string(frames[3].Result) != tc.native {
				t.Fatalf("wrong ACP dialog response %s, want %s", frames[3].Result, tc.native)
			}
		})
	}
}

func TestJournalObservationDegradesWithoutBreakingPrompt(t *testing.T) {
	const (
		journalStart = `{"type":"USER_INPUT","content":"child request"}` + "\n" +
			`{"type":"PLANNER_RESPONSE","thinking":"child thinking","tool_calls":[{"id":"child-tool","name":"read_file","args":{"path":"README.md"}}]}` + "\n" +
			`{"type":"TOOL_RESULT","call_id":"child-tool","content":"file content"}` + "\n"
		journalEnd = `{"type":"PLANNER_RESPONSE","response":"child answer"}` + "\n"
	)
	for _, mode := range []string{"valid", "env", "trusted-prefix", "missing", "malformed", "partial", "symlink", "parent-symlink", "large"} {
		t.Run(mode, func(t *testing.T) {
			cfg, log := fakeConfig(t, "normal")
			appDataDir := cfg.AppDataDir
			if mode == "env" {
				t.Setenv("ANTIGRAVITY_APP_DATA_DIR", appDataDir)
				cfg.AppDataDir = ""
			}
			if mode == "trusted-prefix" {
				alias := filepath.Join(t.TempDir(), "system-alias")
				if err := os.Symlink(appDataDir, alias); err != nil {
					t.Fatal(err)
				}
				appDataDir = filepath.Join(alias, "app")
				cfg.AppDataDir = appDataDir
			}
			brain := filepath.Join(appDataDir, "brain")
			dir := filepath.Join(brain, "child-1", ".system_generated", "logs")
			journal := filepath.Join(dir, "transcript.jsonl")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "valid", "env", "trusted-prefix", "malformed", "partial":
				content := journalStart
				switch mode {
				case "valid", "env", "trusted-prefix":
					content += journalEnd
				case "malformed":
					content += "bad-json\n" + journalEnd
				case "partial":
					content += `{"type":`
				}
				if err := os.WriteFile(journal, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				external := filepath.Join(t.TempDir(), "outside.jsonl")
				if err := os.WriteFile(external, []byte(journalEnd), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(external, journal); err != nil {
					t.Fatal(err)
				}
			case "parent-symlink":
				target := filepath.Join(appDataDir, "real-brain")
				if err := os.WriteFile(journal, []byte(journalEnd), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(brain, target); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, brain); err != nil {
					t.Fatal(err)
				}
			case "large":
				f, err := os.Create(journal)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.Truncate(maxJournalBytes + 1); err != nil {
					t.Fatal(err)
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			}
			sink := recordingSink()
			session := startSession(t, New(cfg), domain.LaunchSpec{}, sink)
			wantACPArgs(t, log, "acp", "--process-per-session")
			send(t, session, t.Context(), "root-turn", "child")
			stream := receive(t, sink.streams)
			if stream.Role != domain.StreamRoleSubagent || stream.ParentStreamID != "root" || stream.ParentToolCallID != "invoke" {
				t.Fatalf("invalid child stream %+v", stream)
			}
			var rootEnd, childEnd domain.TurnStatus
			var childText, childThinking, childTool, rootTool bool
			for rootEnd == "" || childEnd == "" {
				event := receive(t, sink.events)
				switch event.Kind {
				case domain.StreamEventKindTurn:
					var state domain.TurnEventPayload
					if err := json.Unmarshal(event.PayloadJSON, &state); err != nil {
						t.Fatal(err)
					}
					if state.Status == domain.TurnStatusStarted {
						continue
					}
					switch event.StreamID {
					case "root":
						rootEnd = state.Status
					case stream.ID:
						childEnd = state.Status
					}
				case domain.StreamEventKindThinking:
					childThinking = event.StreamID == stream.ID
				case domain.StreamEventKindToolCall:
					var tool domain.ToolCallEventPayload
					if err := json.Unmarshal(event.PayloadJSON, &tool); err != nil {
						t.Fatal(err)
					}
					childTool = childTool || event.StreamID == stream.ID && tool.Output == "file content"
					rootTool = rootTool || event.StreamID == "root" && tool.ChildStreamID == stream.ID
				case domain.StreamEventKindMessage:
					childText = childText || event.StreamID == stream.ID && strings.Contains(string(event.PayloadJSON), "child answer")
				}
			}
			if rootEnd != domain.TurnStatusCompleted || !rootTool {
				t.Fatalf("root session affected by journal: %s, linked=%v", rootEnd, rootTool)
			}
			if mode == "valid" || mode == "env" || mode == "trusted-prefix" {
				if childEnd != domain.TurnStatusCompleted || !childText || !childThinking || !childTool {
					t.Fatalf("journal missing events: terminal=%s text=%v thinking=%v tool=%v", childEnd, childText, childThinking, childTool)
				}
			} else if childEnd != domain.TurnStatusInterrupted || childText {
				t.Fatalf("invalid journal was consumed: terminal=%s childText=%v", childEnd, childText)
			}
			send(t, session, t.Context(), "after-child", "still available")
			end, _ := terminal(t, sink, "after-child")
			if end.Status != domain.TurnStatusCompleted {
				t.Fatalf("root session unavailable after journal: %+v", end)
			}
		})
	}
}

func TestJournalFollowsLateTranscriptThroughLaterChildTurns(t *testing.T) {
	cfg, _ := fakeConfig(t, "normal")
	dir := filepath.Join(cfg.AppDataDir, "brain", "child-1", ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "transcript.jsonl")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink)
	send(t, session, t.Context(), "root-turn", "child")
	stream := receive(t, sink.streams)
	time.Sleep(150 * time.Millisecond)
	const first = `{"type":"USER_INPUT","content":"first task"}
{"type":"PLANNER_RESPONSE","tool_calls":[{"id":"read","name":"read_file","step_index":11},{"id":"search","name":"search_files","step_index":12}]}
{"type":"TOOL_RESULT","call_id":"read","call_step_index":12,"content":"conflicting"}
{"type":"TOOL_RESULT","tool_step_index":404,"content":"unmatched"}
{"type":"TOOL_RESULT","tool_step_index":12,"content":"search result"}
{"type":"TOOL_RESULT","call_id":"read","call_step_index":11,"content":"read result"}
{"type":"PLANNER_RESPONSE","response":"first answer"}
`
	if err := os.WriteFile(journal, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	observeTurn := func(wantMessages []string) (string, map[string]string) {
		t.Helper()
		var turnID string
		var messages []string
		results := make(map[string]string)
		for {
			event := receive(t, sink.events)
			if event.StreamID != stream.ID {
				continue
			}
			if event.Kind == domain.StreamEventKindTurn {
				var turn domain.TurnEventPayload
				if err := json.Unmarshal(event.PayloadJSON, &turn); err != nil {
					t.Fatal(err)
				}
				switch turn.Status {
				case domain.TurnStatusStarted:
					if turnID != "" || event.TurnID == "" {
						t.Fatalf("unexpected start for child turn: %+v", event)
					}
					turnID = event.TurnID
				case domain.TurnStatusCompleted:
					if turnID == "" || event.TurnID != turnID || !slices.Equal(messages, wantMessages) {
						t.Fatalf("unexpected completed child turn %q, messages %v, want %v", event.TurnID, messages, wantMessages)
					}
					return turnID, results
				default:
					t.Fatalf("unexpected child turn status %+v", turn)
				}
			}
			if turnID == "" || event.TurnID != turnID {
				t.Fatalf("child event outside its turn: %+v", event)
			}
			switch event.Kind {
			case domain.StreamEventKindMessage:
				var msg domain.MessageEventPayload
				if err := json.Unmarshal(event.PayloadJSON, &msg); err != nil {
					t.Fatal(err)
				}
				messages = append(messages, msg.Text)
			case domain.StreamEventKindToolCall:
				var tool domain.ToolCallEventPayload
				if err := json.Unmarshal(event.PayloadJSON, &tool); err != nil {
					t.Fatal(err)
				}
				if tool.Status == domain.ToolCallStatusCompleted {
					results[tool.ToolCallID] = tool.Output
				}
			}
		}
	}
	firstTurn, results := observeTurn([]string{"first task", "first answer"})
	if want := map[string]string{"search": "search result", "read": "read result"}; !reflect.DeepEqual(results, want) {
		t.Fatalf("mismatched child tool results: got %v, want %v", results, want)
	}
	const later = `{"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"<SYSTEM_MESSAGE>\n[Message] sender=parent content=next task\n</SYSTEM_MESSAGE>"}
{"type":"PLANNER_RESPONSE","response":"later answer"}
`
	f, err := os.OpenFile(journal, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString(later)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		t.Fatal(err)
	}
	laterTurn, _ := observeTurn([]string{"next task", "later answer"})
	if laterTurn == firstTurn {
		t.Fatalf("reused child turn ID %q", laterTurn)
	}
}

func TestToolOutputUTF8Bound(t *testing.T) {
	text := strings.Repeat("x", maxToolOutputBytes-1) + "ж"
	var tool toolSnapshot
	out, _ := json.Marshal(text)
	tool.apply(toolUpdate{ID: "x", RawOutput: out, Status: "completed"}, nil)
	if len(tool.payload.Output) != maxToolOutputBytes-1 || !tool.payload.OutputTruncated {
		t.Fatal("output was truncated mid-rune")
	}
}

func TestCapabilitiesOverrideAvoidsProcess(t *testing.T) {
	cfg, log := fakeConfig(t, "auth")
	disabled := false
	cfg.EnableJournalObserver = &disabled
	cfg.Models = []domain.ModelInfo{{ID: "fake"}}
	caps, err := New(cfg).Capabilities(t.Context())
	if err != nil || caps.SupportsSubagents || len(caps.Models) != 1 || caps.Models[0].ID != "fake" {
		t.Fatalf("unexpected override %+v (%v)", caps, err)
	}
	wantMethods(t, log)
}

func TestRuntimeCloseCancelsIdleJournal(t *testing.T) {
	cfg, _ := fakeConfig(t, "normal")
	dir := filepath.Join(cfg.AppDataDir, "brain", "child-1", ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink)
	send(t, session, t.Context(), "root-turn", "child")
	receive(t, sink.streams)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := session.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestCloseWaitsForTerminalEventAndHonorsContext(t *testing.T) {
	cfg, _ := fakeConfig(t, "normal")
	sink := recordingSink()
	terminalCalled := make(chan struct{})
	releaseTerminal := make(chan struct{})
	var releaseTerminalOnce sync.Once
	release := func() { releaseTerminalOnce.Do(func() { close(releaseTerminal) }) }
	defer release()
	sink.beforeEvent = func(ctx context.Context, event domain.NewStreamEvent) {
		if event.Kind == domain.StreamEventKindTurn {
			close(terminalCalled)
			select {
			case <-releaseTerminal:
			case <-ctx.Done():
			}
		}
	}
	exitCalled := make(chan struct{})
	releaseExit := make(chan struct{})
	defer close(releaseExit)
	sink.beforeExit = func() {
		close(exitCalled)
		<-releaseExit
	}
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink)
	send(t, session, t.Context(), "closing-turn", "hold")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- session.Close(ctx) }()
	receive(t, session.(*Session).tr.Load().Done())
	receive(t, terminalCalled)
	select {
	case err := <-result:
		t.Fatalf("close returned while the terminal event was blocked: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	if err := receive(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("close did not honor cancellation: %v", err)
	}
	release()
	receive(t, exitCalled)
	retryCtx, retryCancel := context.WithTimeout(t.Context(), time.Second)
	defer retryCancel()
	if err := session.Close(retryCtx); err != nil {
		t.Fatalf("close waited on process exit callback: %v", err)
	}
	end, _ := terminal(t, sink, "closing-turn")
	if end.Status != domain.TurnStatusInterrupted || end.ErrorCode != "" || end.ErrorMessage != "" {
		t.Fatalf("unexpected terminal event after explicit close: %+v", end)
	}
}

func TestAgyFrameBudgetUsesTransportEncoder(t *testing.T) {
	const id = "some-session"
	block := contentBlock{Type: "image", MIMEType: "image/png", Data: "UE5H"}
	params := promptParams{SessionID: id, Prompt: []contentBlock{{Type: "text", Text: "<&"}, block}}
	size, err := transport.RequestFrameSize(promptMethod, params)
	if err != nil {
		t.Fatal(err)
	}
	input := domain.TurnInput{Text: "<&", Attachments: []domain.AttachmentRef{{
		RelativePath: "uploads/image.png", MimeType: "image/png", SizeBytes: 3, Data: []byte("PNG"),
	}}}
	if _, err := buildPrompt(size, id, t.TempDir(), input); err != nil {
		t.Fatalf("valid bounded frame rejected: %v", err)
	}
	if _, err := buildPrompt(size-1, id, t.TempDir(), input); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("invalid frame limit error: %v", err)
	}
}

func TestStartUsesDistinctAdditionalProjects(t *testing.T) {
	cfg, log := fakeConfig(t, "normal")
	parent := t.TempDir()
	realWorkspace := filepath.Join(parent, "workspace")
	alias := filepath.Join(parent, "workspace-link")
	if err := os.Mkdir(realWorkspace, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realWorkspace, alias); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(realWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(parent, "extra")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	sink := recordingSink()
	startSession(t, New(cfg), domain.LaunchSpec{
		WorkspaceDir: alias,
		Projects: []domain.ProjectRef{
			{CanonicalPath: canonical}, {CanonicalPath: alias}, {CanonicalPath: project}, {CanonicalPath: project + "/."},
		},
	}, sink)
	wantACPArgs(t, log, "acp", "--process-per-session", "--add-dir", project)
}

func TestStartAddsCommonGitDirForLinkedWorktree(t *testing.T) {
	cfg, log := fakeConfig(t, "normal")
	tmp := t.TempDir()
	wsDir := filepath.Join(tmp, "session")
	repoDir := filepath.Join(tmp, "repo")
	wtDir := filepath.Join(wsDir, "worktrees", "repo")
	for _, d := range []string{wsDir, repoDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit(repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(repoDir, "add", "README.md")
	runGit(repoDir, "commit", "-m", "init")
	runGit(repoDir, "worktree", "add", "-b", "feat/wt", wtDir)

	canonicalWT, err := filepath.EvalSymlinks(wtDir)
	if err != nil {
		t.Fatal(err)
	}
	wantCommonGitDir, err := filepath.EvalSymlinks(filepath.Join(repoDir, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	sink := recordingSink()
	startSession(t, New(cfg), domain.LaunchSpec{
		WorkspaceDir: wsDir,
		Projects:     []domain.ProjectRef{{CanonicalPath: canonicalWT}},
	}, sink)
	wantACPArgs(t, log, "acp", "--process-per-session", "--add-dir", wsDir, "--add-dir", wantCommonGitDir)
}

func TestStopTurnReleasesPromptWriterOnStalledStdin(t *testing.T) {
	cfg, _ := fakeConfig(t, "stalled-stdin")
	cfg.InterruptTimeout = 2 * time.Second
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink)
	began := make(chan struct{}, 1)
	outcome := make(chan domain.DeliveryOutcome, 1)
	go func() {
		outcome <- session.SendInput(t.Context(), domain.TurnInput{
			TurnID: "blocked-on-pipe", Text: strings.Repeat("x", 1<<20),
		}, domain.DeliveryGuard{WithWriteAttempt: func(write func()) error {
			write()
			select {
			case began <- struct{}{}:
			default:
			}
			return nil
		}})
	}()
	receive(t, began)
	stopCtx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := session.StopTurn(stopCtx); err != nil && !errors.Is(err, transport.ErrTransportClosed) {
		t.Fatalf("cancel waited on a stalled prompt: %v", err)
	}
	res := receive(t, outcome)
	// StopTurn sets stopping and cancels the write context under s.mu: before
	// the context check or while polling stdin the writer sees context.Canceled;
	// between the context check and acquiring s.mu in the guard it sees
	// ErrLaunchSuperseded.
	if res.State != domain.DeliveryStateUncertain || res.ErrorCode != "write_interrupted" ||
		(!errors.Is(res.Err, context.Canceled) && !errors.Is(res.Err, domain.ErrLaunchSuperseded)) {
		t.Fatalf("unexpected interrupted write %+v", res)
	}
	failed, _ := terminal(t, sink, "blocked-on-pipe")
	if failed.Status != domain.TurnStatusFailed {
		t.Fatalf("unexpected partial-frame terminal %+v", failed)
	}
}

func TestSteerRejectsIdleAndDialog(t *testing.T) {
	cfg, log := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink)
	input := domain.TurnInput{TurnID: "turn", Text: "steer"}
	checkSteerRejection(t, session.Steer(t.Context(), input, domain.DeliveryGuard{}), "no_active_turn", domain.ErrConflict)

	send(t, session, t.Context(), "turn", "permission")
	dialog := receive(t, sink.dialogs)
	checkSteerRejection(t, session.Steer(t.Context(), input, domain.DeliveryGuard{}), "dialog_pending", domain.ErrConflict)

	answer := session.RespondDialog(t.Context(), dialog.RequestID, []byte(`{"decision":"approved"}`), domain.DeliveryGuard{})
	if answer.State != domain.DeliveryStateDelivered {
		t.Fatalf("dialog answer: %+v", answer)
	}
	terminal(t, sink, "turn")
	wantMethods(t, log, "initialize", "session/new", "session/prompt", "")
}

func TestSteerKeepsUpdatesInOneTurn(t *testing.T) {
	cfg, log := fakeConfig(t, "normal")
	cfg.MaxWriteFrameBytes = 4 << 20
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)
	send(t, session, t.Context(), "turn", "steer-primary")
	if event := receive(t, sink.events); event.Kind != domain.StreamEventKindMessage || event.TurnID != "turn" {
		t.Fatalf("primary update: %+v", event)
	}

	steer := domain.TurnInput{TurnID: "turn", Text: "steer-settle-primary", Attachments: []domain.AttachmentRef{{
		RelativePath: "uploads/image.png", MimeType: "image/png", Data: []byte("PNG"), SizeBytes: 3,
	}}}
	guard := domain.DeliveryGuard{WithWriteAttempt: func(func()) error { return domain.ErrForbidden }}
	checkSteerRejection(t, session.Steer(t.Context(), steer, guard), "forbidden", domain.ErrForbidden)
	oversize := domain.TurnInput{TurnID: "turn", Text: strings.Repeat("<", 1<<20)}
	checkSteerRejection(t, session.Steer(t.Context(), oversize, domain.DeliveryGuard{}),
		domain.DeliveryErrorPayloadTooLarge, domain.ErrPayloadTooLarge)

	ctx, cancel := context.WithCancel(t.Context())
	outcome := session.Steer(ctx, steer, domain.DeliveryGuard{})
	cancel()
	if outcome.State != domain.DeliveryStateDelivered {
		t.Fatalf("steer prompt: %+v", outcome)
	}
	if event := receive(t, sink.events); event.Kind != domain.StreamEventKindThinking || event.TurnID != "turn" {
		t.Fatalf("steer update: %+v", event)
	}

	waitForPrimarySettlement(t, session)
	select {
	case event := <-sink.events:
		t.Fatalf("first reply should leave turn open: %+v", event)
	default:
	}
	if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
		t.Fatal(err)
	}
	result, events := terminal(t, sink, "turn")
	if result.Status != domain.TurnStatusCompleted || !reflect.DeepEqual(result.Usage, &domain.TokenUsage{
		InputTokens: 21, OutputTokens: 9, UsageScope: domain.TokenUsageScopeTurn,
	}) {
		t.Fatalf("terminal result: %+v", result)
	}
	var text string
	for _, event := range events {
		if event.TurnID != "turn" {
			t.Fatalf("update outside steered turn: %+v", event)
		}
		if event.Kind == domain.StreamEventKindMessage {
			var message domain.MessageEventPayload
			if err := json.Unmarshal(event.PayloadJSON, &message); err != nil {
				t.Fatal(err)
			}
			text += message.Text
		}
	}
	if text != "Response after primary settled" {
		t.Fatalf("unexpected post-primary updates: %q", text)
	}
	if err := session.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(sink.events) != 0 {
		t.Fatalf("unexpected events after terminal: %d", len(sink.events))
	}
	frames := wantMethods(t, log, "initialize", "session/new", "session/prompt", "session/prompt", "test/settle")
	var params promptParams
	if err := json.Unmarshal(frames[3].Params, &params); err != nil ||
		params.SessionID != "native-1" || !reflect.DeepEqual(params.Prompt, []contentBlock{
		{Type: "text", Text: steer.Text},
		{Type: "image", MIMEType: "image/png", Data: "UE5H"},
	}) {
		t.Fatalf("steer frame: %+v (%v)", params, err)
	}
}

func TestSteerStopTurn(t *testing.T) {
	cfg, log := fakeConfig(t, "hold-cancel")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)
	send(t, session, t.Context(), "turn", "steer-primary")
	steer := domain.TurnInput{TurnID: "turn", Text: "steer-hold"}
	if outcome := session.Steer(t.Context(), steer, domain.DeliveryGuard{}); outcome.State != domain.DeliveryStateDelivered {
		t.Fatalf("steer prompt: %+v", outcome)
	}
	if err := session.StopTurn(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkSteerRejection(t, session.Steer(t.Context(), steer, domain.DeliveryGuard{}), "turn_stopping", domain.ErrConflict)
	if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
		t.Fatal(err)
	}
	result, _ := terminal(t, sink, "turn")
	if result.Status != domain.TurnStatusInterrupted {
		t.Fatalf("terminal result: %+v", result)
	}
	if err := session.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(sink.events) != 0 {
		t.Fatalf("unexpected events after terminal: %d", len(sink.events))
	}
	wantMethods(t, log, "initialize", "session/new", "session/prompt", "session/prompt", "session/cancel", "test/settle")
}

func TestSteerWaitsWithoutTimeoutAfterEarlyPrimaryEndTurn(t *testing.T) {
	cfg, log := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)
	send(t, session, t.Context(), "turn", "steer-primary")
	_ = receive(t, sink.events)
	steer := domain.TurnInput{TurnID: "turn", Text: "steer-permission-then-settle"}
	if outcome := session.Steer(t.Context(), steer, domain.DeliveryGuard{}); outcome.State != domain.DeliveryStateDelivered {
		t.Fatalf("steer prompt: %+v", outcome)
	}
	dialog := receive(t, sink.dialogs)
	waitForPrimarySettlement(t, session)
	// Confirm the turn remains open without retiring the transport while the
	// steered continuation waits on a permission dialog.
	select {
	case event := <-sink.events:
		t.Fatalf("steered turn settled prematurely: %+v", event)
	case err := <-sink.exits:
		t.Fatalf("transport exited during steered wait: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	answer := session.RespondDialog(t.Context(), dialog.RequestID, []byte(`{"decision":"approved"}`), domain.DeliveryGuard{})
	if answer.State != domain.DeliveryStateDelivered {
		t.Fatalf("dialog answer: %+v", answer)
	}
	result, _ := terminal(t, sink, "turn")
	if result.Status != domain.TurnStatusCompleted {
		t.Fatalf("terminal result: %+v", result)
	}
	send(t, session, t.Context(), "later", "next")
	later, _ := terminal(t, sink, "later")
	if later.Status != domain.TurnStatusCompleted {
		t.Fatalf("subsequent turn failed: %+v", later)
	}
	wantMethods(t, log, "initialize", "session/new", "session/prompt", "session/prompt", "", "session/prompt")
}

func checkSteerRejection(t *testing.T, outcome domain.DeliveryOutcome, code string, err error) {
	t.Helper()
	if outcome.State != domain.DeliveryStateNotSent || outcome.ErrorCode != code || !errors.Is(outcome.Err, err) {
		t.Fatalf("got %+v, want not_sent with %s (%v)", outcome, code, err)
	}
}

func waitForPrimarySettlement(t *testing.T, session *Session) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		session.mu.Lock()
		turn := session.turn
		settled := turn != nil && turn.primarySettled && turn.promptsInFlight == 1
		session.mu.Unlock()
		if settled {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("primary reply did not settle with a steer pending")
		case <-tick.C:
		}
	}
}

func TestDuplicateAndReusedDialogRPCID(t *testing.T) {
	for _, prompt := range []string{"permission-duplicate-id", "permission-duplicate-unknown"} {
		t.Run(prompt, func(t *testing.T) {
			cfg, log := fakeConfig(t, "normal")
			sink := recordingSink()
			driver := New(cfg)
			session := startSession(t, driver, domain.LaunchSpec{}, sink)
			send(t, session, t.Context(), "dup-turn", prompt)

			first := receive(t, sink.dialogs)
			canceledID := receive(t, sink.canceled)
			if canceledID != first.RequestID {
				t.Fatalf("canceled dialog = %q, want %q", canceledID, first.RequestID)
			}
			if exitErr := receive(t, sink.exits); exitErr == nil || strings.Contains(exitErr.Error(), "dup-1") {
				t.Fatalf("unexpected process exit error on duplicate active RPC ID: %v", exitErr)
			}
			if len(sink.dialogs) != 0 {
				t.Fatal("conflicting duplicate request opened a second dialog")
			}
			if late := session.RespondDialog(t.Context(), first.RequestID, []byte(`{"decision":"approved"}`), domain.DeliveryGuard{}); late.State != domain.DeliveryStateNotSent {
				t.Fatalf("late RespondDialog = %+v, want NotSent", late)
			}
			for _, frame := range readFrames(t, log) {
				if frame.Method == "" {
					t.Fatalf("unexpected wire response on duplicate active RPC ID: %+v", frame)
				}
			}

			if prompt == "permission-duplicate-id" {
				// A fresh session starts cleanly after the faulty channel closed.
				freshSink := recordingSink()
				fresh := startSession(t, driver, domain.LaunchSpec{}, freshSink)
				send(t, fresh, t.Context(), "clean-turn", "ok")
				if end, _ := terminal(t, freshSink, "clean-turn"); end.Status != domain.TurnStatusCompleted {
					t.Fatalf("fresh session terminal = %+v, want completed", end)
				}
			}
		})
	}

	t.Run("sequential id reuse after full response", func(t *testing.T) {
		cfg, log := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink)
		send(t, session, t.Context(), "reuse-turn", "permission-reuse-id")

		first := receive(t, sink.dialogs)
		if out := session.RespondDialog(t.Context(), first.RequestID, []byte(`{"decision":"approved"}`), domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
			t.Fatalf("first RespondDialog = %+v", out)
		}
		second := receive(t, sink.dialogs)
		if second.RequestID == first.RequestID {
			t.Fatalf("reused RPC ID collided on RequestID %q", second.RequestID)
		}
		if out := session.RespondDialog(t.Context(), second.RequestID, []byte(`{"decision":"denied"}`), domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
			t.Fatalf("second RespondDialog = %+v", out)
		}
		if end, _ := terminal(t, sink, "reuse-turn"); end.Status != domain.TurnStatusCompleted {
			t.Fatalf("reuse terminal = %+v, want completed", end)
		}
		frames := wantMethods(t, log, "initialize", "session/new", "session/prompt", "", "")
		if string(frames[3].ID) != `"reuse-1"` || string(frames[4].ID) != `"reuse-1"` ||
			string(frames[3].Result) != `{"outcome":{"outcome":"selected","optionId":"option-A"}}` ||
			string(frames[4].Result) != `{"outcome":{"outcome":"selected","optionId":"option-B"}}` {
			t.Fatalf("unexpected reused responses: %+v %+v", frames[3], frames[4])
		}
	})
}

func TestSecretMarkedACPPayloadsNeverReachSink(t *testing.T) {
	const sentinel = "SYNTHETIC_SECRET_MARKER_9F8E7D"
	cfg, log := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink)
	send(t, session, t.Context(), "secret-turn", "secret-flow")

	dialog := receive(t, sink.dialogs)
	if strings.Contains(string(dialog.PayloadJSON), sentinel) || strings.Contains(string(dialog.SchemaJSON), sentinel) {
		t.Fatalf("synthetic secret leaked into opened dialog: %s %s", dialog.PayloadJSON, dialog.SchemaJSON)
	}
	if !strings.Contains(string(dialog.PayloadJSON), "Run normal command") {
		t.Fatalf("expected only normal permission dialog, got: %s", dialog.PayloadJSON)
	}
	if out := session.RespondDialog(t.Context(), dialog.RequestID, []byte(`{"decision":"approved"}`), domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("normal permission response failed: %+v", out)
	}
	end, events := terminal(t, sink, "secret-turn")
	if end.Status != domain.TurnStatusCompleted {
		t.Fatalf("unexpected terminal: %+v", end)
	}
	if len(sink.dialogs) != 0 {
		t.Fatalf("unexpected extra dialogs opened: %d", len(sink.dialogs))
	}
	var (
		sawNormalTool       bool
		secretToolEvents    int
		secretDialogEvents  int
		secretToolIDsMarked = map[string]int{}
	)
	for _, ev := range events {
		raw := string(ev.PayloadJSON)
		if strings.Contains(raw, sentinel) {
			t.Fatalf("secret sentinel leaked into event %s: %s", ev.Kind, raw)
		}
		if ev.SecretToolCallID != "" {
			secretToolIDsMarked[ev.SecretToolCallID]++
		}
		switch ev.Kind {
		case domain.StreamEventKindToolCall:
			var p domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatalf("unmarshal tool_call: %v", err)
			}
			switch p.ToolCallID {
			case "tc-normal":
				sawNormalTool = true
			case "tc-secret-tool":
				secretToolEvents++
				if p.Name != "tool" || p.Category != domain.ToolCallCategoryOther || p.Summary != "" || p.RawArguments != "" || p.Output != "" {
					t.Fatalf("secret tool_call not redacted: %+v", p)
				}
			case "tc-secret-perm":
				t.Fatalf("suppressed tool_call_update for tc-secret-perm unexpectedly emitted: %s", raw)
			}
		case domain.StreamEventKindDialog:
			var p domain.DialogEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatalf("unmarshal dialog event: %v", err)
			}
			secretDialogEvents++
			if p.Dialog.Kind != "confirm" || p.Dialog.State != domain.DialogStateCancelled ||
				string(p.Dialog.SchemaJSON) != `{}` || string(p.Dialog.PayloadJSON) != `{"isSecret":true}` ||
				strings.Contains(p.Dialog.RequestID, "secret-perm") || strings.Contains(p.Dialog.RequestID, "secret-elicit") {
				t.Fatalf("unexpected safe cancelled dialog event: %+v", p.Dialog)
			}
		}
	}
	if !sawNormalTool {
		t.Fatal("independent normal tool call was not emitted")
	}
	if secretToolEvents != 1 {
		t.Fatalf("secretToolEvents = %d, want 1 (no duplicate on follow-up update)", secretToolEvents)
	}
	if secretDialogEvents != 4 {
		t.Fatalf("secretDialogEvents = %d, want 4 (3 permission + 1 elicitation)", secretDialogEvents)
	}
	if secretToolIDsMarked["tc-secret-tool"] == 0 || secretToolIDsMarked["tc-secret-perm"] == 0 {
		t.Fatalf("expected SecretToolCallID marks for both secret tool calls, got %v", secretToolIDsMarked)
	}
	frames := wantMethods(t, log, "initialize", "session/new", "session/prompt", "", "", "", "", "")
	if string(frames[3].ID) != `"secret-tool-perm"` || string(frames[3].Result) != `{"outcome":{"outcome":"cancelled"}}` {
		t.Fatalf("unmarked permission for marked tool_call was not refused natively: %+v", frames[3])
	}
	if string(frames[4].ID) != `"secret-perm"` || string(frames[4].Result) != `{"outcome":{"outcome":"cancelled"}}` {
		t.Fatalf("secret permission was not refused natively: %+v", frames[4])
	}
	if string(frames[5].ID) != `"secret-perm-repeat"` || string(frames[5].Result) != `{"outcome":{"outcome":"cancelled"}}` {
		t.Fatalf("unmarked repeat permission for marked toolCallId was not refused natively: %+v", frames[5])
	}
	if string(frames[6].ID) != `"secret-elicit"` || string(frames[6].Result) != `{"action":"cancel"}` {
		t.Fatalf("secret elicitation was not refused natively: %+v", frames[6])
	}
	if string(frames[7].ID) != `"normal-perm"` || string(frames[7].Result) != `{"outcome":{"outcome":"selected","optionId":"option-A"}}` {
		t.Fatalf("normal permission response mismatch: %+v", frames[7])
	}
}

func TestLateSecretMarkCancelsPendingPermission(t *testing.T) {
	const sentinel = "SYNTHETIC_LATE_SECRET_7A6B5C"
	for _, tc := range []struct {
		name               string
		triggerMethod      string
		wantSecretTools    int
		wantSecretDialogs  int
		wantExtraCancelled bool
	}{
		{"via session/update", "test/late-secret-update", 1, 0, false},
		{"via marked permission", "test/late-secret-perm", 0, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, log := fakeConfig(t, "normal")
			sink := recordingSink()
			session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)
			send(t, session, t.Context(), "late-secret-turn", "secret-late-pending")

			lateDlg := receive(t, sink.dialogs)
			neighborDlg := receive(t, sink.dialogs)
			if _, err := session.tr.Load().Notify(t.Context(), tc.triggerMethod, nil, nil); err != nil {
				t.Fatal(err)
			}

			if canceledID := receive(t, sink.canceled); canceledID != lateDlg.RequestID {
				t.Fatalf("canceled dialog = %q, want %q", canceledID, lateDlg.RequestID)
			}
			if late := session.RespondDialog(t.Context(), lateDlg.RequestID, []byte(`{"decision":"approved"}`), domain.DeliveryGuard{}); late.State != domain.DeliveryStateNotSent || !errors.Is(late.Err, domain.ErrNotFound) {
				t.Fatalf("late RespondDialog = %+v, want NotSent/ErrNotFound", late)
			}
			if out := session.RespondDialog(t.Context(), neighborDlg.RequestID, []byte(`{"decision":"denied"}`), domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered || out.Err != nil {
				t.Fatalf("neighbor RespondDialog = %+v", out)
			}

			end, events := terminal(t, sink, "late-secret-turn")
			if end.Status != domain.TurnStatusCompleted {
				t.Fatalf("unexpected terminal: %+v", end)
			}
			if len(sink.canceled) != 0 {
				t.Fatalf("unexpected extra dialog cancellations: %d", len(sink.canceled))
			}

			var secretTools, secretDialogs int
			for _, ev := range events {
				if strings.Contains(string(ev.PayloadJSON), sentinel) {
					t.Fatalf("secret sentinel leaked into event %s: %s", ev.Kind, ev.PayloadJSON)
				}
				switch ev.Kind {
				case domain.StreamEventKindToolCall:
					if ev.SecretToolCallID == "tc-late" {
						secretTools++
					}
				case domain.StreamEventKindDialog:
					var p domain.DialogEventPayload
					if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
						t.Fatal(err)
					}
					if p.Dialog.RequestID == lateDlg.RequestID {
						t.Fatalf("duplicate safe dialog card emitted for original request %q", lateDlg.RequestID)
					}
					secretDialogs++
				}
			}
			if secretTools != tc.wantSecretTools || secretDialogs != tc.wantSecretDialogs {
				t.Fatalf("secret events = (tools=%d, dialogs=%d), want (%d, %d)",
					secretTools, secretDialogs, tc.wantSecretTools, tc.wantSecretDialogs)
			}

			got := responseFramesByID(t, log)
			want := map[string][]string{
				`"late-perm-1"`:     {`{"outcome":{"outcome":"cancelled"}}`},
				`"neighbor-perm-1"`: {`{"outcome":{"outcome":"selected","optionId":"option-B"}}`},
			}
			if tc.wantExtraCancelled {
				want[`"late-perm-2"`] = []string{`{"outcome":{"outcome":"cancelled"}}`}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("native RPC responses = %v, want %v", got, want)
			}
		})
	}
}

func TestLateSecretMarkPreemptsRespondDialogBeforeWrite(t *testing.T) {
	cfg, log := fakeConfig(t, "normal")
	sink := recordingSink()
	var markOnce sync.Once
	markEmitted := make(chan struct{})
	sink.beforeEvent = func(_ context.Context, ev domain.NewStreamEvent) {
		if ev.SecretToolCallID == "tc-late" {
			markOnce.Do(func() { close(markEmitted) })
		}
	}
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)
	send(t, session, t.Context(), "late-race-turn", "secret-late-pending")

	lateDlg := receive(t, sink.dialogs)
	neighborDlg := receive(t, sink.dialogs)

	enteredBeforeWrite := make(chan struct{})
	respondDone := make(chan domain.DeliveryOutcome, 1)
	go func() {
		respondDone <- session.RespondDialog(t.Context(), lateDlg.RequestID, []byte(`{"decision":"approved"}`), domain.DeliveryGuard{
			BeforeWrite: func() error {
				close(enteredBeforeWrite)
				<-markEmitted
				return nil
			},
		})
	}()

	<-enteredBeforeWrite
	// Deliver the late secret mark directly while RespondDialog holds the
	// transport write semaphore in BeforeWrite, exercising the real guarded
	// write and native cancellation path without blocking on stdin.
	session.handleNotification("session/update", json.RawMessage(
		`{"sessionId":"native-1","update":{"sessionUpdate":"tool_call_update","toolCallId":"tc-late","status":"in_progress","rawInput":{"isSecret":true,"value":"SYNTHETIC_LATE_SECRET_7A6B5C"}}}`,
	))

	outcome := receive(t, respondDone)
	if outcome.State != domain.DeliveryStateNotSent || !errors.Is(outcome.Err, domain.ErrLaunchSuperseded) {
		t.Fatalf("raced RespondDialog = %+v, want NotSent/ErrLaunchSuperseded", outcome)
	}
	if canceledID := receive(t, sink.canceled); canceledID != lateDlg.RequestID {
		t.Fatalf("canceled dialog = %q, want %q", canceledID, lateDlg.RequestID)
	}
	if out := session.RespondDialog(t.Context(), neighborDlg.RequestID, []byte(`{"decision":"denied"}`), domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered || out.Err != nil {
		t.Fatalf("neighbor RespondDialog = %+v", out)
	}

	end, _ := terminal(t, sink, "late-race-turn")
	if end.Status != domain.TurnStatusCompleted {
		t.Fatalf("unexpected terminal: %+v", end)
	}
	got := responseFramesByID(t, log)
	want := map[string][]string{
		`"late-perm-1"`:     {`{"outcome":{"outcome":"cancelled"}}`},
		`"neighbor-perm-1"`: {`{"outcome":{"outcome":"selected","optionId":"option-B"}}`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("native RPC responses = %v, want %v", got, want)
	}
}

func TestLateSecretCancelHoldsRPCIDUntilWriteCompletes(t *testing.T) {
	t.Run("duplicate RPC ID while refusal write is suspended closes ambiguous channel", func(t *testing.T) {
		cfg, log := fakeConfig(t, "normal")
		sink := recordingSink()
		var markOnce sync.Once
		markSeen := make(chan struct{})
		sink.beforeEvent = func(_ context.Context, ev domain.NewStreamEvent) {
			if ev.SecretToolCallID == "tc-late" {
				markOnce.Do(func() { close(markSeen) })
			}
		}
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)
		send(t, session, t.Context(), "late-dup-turn", "secret-late-pending")

		lateDlg := receive(t, sink.dialogs)
		_ = receive(t, sink.dialogs) // neighborDlg

		dir := t.TempDir()
		markFile := filepath.Join(dir, "mark")
		dupFile := filepath.Join(dir, "dup")
		if _, err := session.tr.Load().Notify(t.Context(), "test/late-secret-dup", map[string]string{
			"markFile": markFile,
			"dupFile":  dupFile,
		}, nil); err != nil {
			t.Fatal(err)
		}

		writeHeld := make(chan struct{})
		releaseWrite := make(chan struct{})
		notifyDone := make(chan struct{})
		go func() {
			defer close(notifyDone)
			_, _ = session.tr.Load().Notify(t.Context(), "test/noop", nil, func() error {
				close(writeHeld)
				<-releaseWrite
				return errors.New("abort test hold")
			})
		}()
		<-writeHeld
		defer func() {
			select {
			case <-releaseWrite:
			default:
				close(releaseWrite)
			}
			<-notifyDone
		}()

		if err := os.WriteFile(markFile, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		select {
		case <-markSeen:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for late secret mark")
		}

		// User answer must be rejected while the dialog is locally cancelled and awaiting refusal write.
		if late := session.RespondDialog(t.Context(), lateDlg.RequestID, []byte(`{"decision":"approved"}`), domain.DeliveryGuard{}); late.State != domain.DeliveryStateNotSent || !errors.Is(late.Err, domain.ErrNotFound) {
			t.Fatalf("RespondDialog on locally cancelled dialog = %+v, want NotSent/ErrNotFound", late)
		}

		// Send a second native request with the same RPC ID while refusal write is still suspended.
		if err := os.WriteFile(dupFile, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		exitErr := receive(t, sink.exits)
		if !errors.Is(exitErr, errAmbiguousServerRequestID) {
			t.Fatalf("process exit err = %v, want %v", exitErr, errAmbiguousServerRequestID)
		}
		close(releaseWrite)
		<-notifyDone

		if len(sink.dialogs) != 0 {
			t.Fatalf("duplicate active RPC ID opened a second dialog: %d", len(sink.dialogs))
		}
		if responses := responseFramesByID(t, log); len(responses[`"late-perm-1"`]) != 0 {
			t.Fatalf("unexpected wire response written for ambiguous RPC ID: %v", responses)
		}
	})

	t.Run("reusing same RPC ID after full refusal write succeeds", func(t *testing.T) {
		cfg, log := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)
		send(t, session, t.Context(), "late-reuse-turn", "secret-late-pending")

		lateDlg := receive(t, sink.dialogs)
		neighborDlg := receive(t, sink.dialogs)
		if _, err := session.tr.Load().Notify(t.Context(), "test/late-secret-reuse", nil, nil); err != nil {
			t.Fatal(err)
		}

		if canceledID := receive(t, sink.canceled); canceledID != lateDlg.RequestID {
			t.Fatalf("canceled dialog = %q, want %q", canceledID, lateDlg.RequestID)
		}
		reusedDlg := receive(t, sink.dialogs)
		if reusedDlg.RequestID == lateDlg.RequestID {
			t.Fatalf("reused RPC ID collided on RequestID %q", reusedDlg.RequestID)
		}
		if out := session.RespondDialog(t.Context(), reusedDlg.RequestID, []byte(`{"decision":"approved"}`), domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered || out.Err != nil {
			t.Fatalf("reused RespondDialog = %+v", out)
		}
		if out := session.RespondDialog(t.Context(), neighborDlg.RequestID, []byte(`{"decision":"denied"}`), domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered || out.Err != nil {
			t.Fatalf("neighbor RespondDialog = %+v", out)
		}

		if end, _ := terminal(t, sink, "late-reuse-turn"); end.Status != domain.TurnStatusCompleted {
			t.Fatalf("unexpected terminal: %+v", end)
		}
		got := responseFramesByID(t, log)
		want := map[string][]string{
			`"late-perm-1"`: {
				`{"outcome":{"outcome":"cancelled"}}`,
				`{"outcome":{"outcome":"selected","optionId":"option-A"}}`,
			},
			`"neighbor-perm-1"`: {`{"outcome":{"outcome":"selected","optionId":"option-B"}}`},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("native RPC responses = %v, want %v", got, want)
		}
	})
}

func responseFramesByID(t *testing.T, log string) map[string][]string {
	t.Helper()
	responses := make(map[string][]string)
	for _, frame := range readFrames(t, log) {
		if frame.Method == "" {
			id := string(frame.ID)
			responses[id] = append(responses[id], string(frame.Result))
		}
	}
	return responses
}

func TestChildJournalSecretMarkedRecords(t *testing.T) {
	const sentinel = "SYNTHETIC_CHILD_SECRET_42"
	sink := recordingSink()
	child := childJournal{session: &Session{sink: sink}, streamID: "agy-child-secret"}
	lines := []string{
		`{"type":"PLANNER_RESPONSE","thinking":"hidden ` + sentinel + `","tool_calls":[{"id":"sec-in","name":"run_command","args":{"is_secret":true,"token":"` + sentinel + `"}},{"name":"run_command","args":{"is_secret":true,"token":"` + sentinel + `"}}]}`,
		`{"type":"TOOL_RESULT","call_id":"sec-in","content":"linked output ` + sentinel + `"}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"id":"vis-then-sec","name":"run_command","args":{"cmd":"env"}},{"id":"normal-1","name":"read_file","step_index":21,"args":{"path":"README.md"}}]}`,
		`{"type":"TOOL_RESULT","step_index":21,"content":"unmarked bare step ` + sentinel + `"}`,
		`{"type":"TOOL_RESULT","content":"unmarked fifo ` + sentinel + `"}`,
		`{"type":"TOOL_RESULT","is_secret":true,"output":{"stdout":"unlinked ` + sentinel + `"}}`,
		`{"type":"TOOL_RESULT","call_id":"vis-then-sec","is_secret":true,"output":{"stdout":"linked ` + sentinel + `"}}`,
		`{"type":"TOOL_RESULT","call_id":"normal-1","content":"normal output"}`,
		`{"type":"PLANNER_RESPONSE","response":"done"}`,
	}
	for _, line := range lines {
		if err := child.apply(t.Context(), []byte(line)); err != nil {
			t.Fatalf("apply(%s): %v", line, err)
		}
	}
	close(sink.events)

	var (
		turnID          string
		turnCompleted   bool
		sawNormalOutput bool
		secretMark      *domain.NewStreamEvent
	)
	for ev := range sink.events {
		if ev.StreamID != "agy-child-secret" {
			t.Fatalf("unexpected stream ID: %+v", ev)
		}
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("secret sentinel leaked into child event %s: %s", ev.Kind, ev.PayloadJSON)
		}
		if turnID == "" {
			turnID = ev.TurnID
		}
		switch ev.Kind {
		case domain.StreamEventKindTurn:
			var p domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			if p.Status == domain.TurnStatusCompleted {
				turnCompleted = true
			}
		case domain.StreamEventKindToolCall:
			var p domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			switch p.ToolCallID {
			case "sec-in":
				t.Fatalf("marked input tool call leaked: %+v", p)
			case "vis-then-sec":
				if ev.SecretToolCallID != "" {
					if secretMark != nil {
						t.Fatalf("duplicate secret mark: %+v", ev)
					}
					evCopy := ev
					secretMark = &evCopy
					if p.Name != "tool" || p.Category != domain.ToolCallCategoryOther ||
						p.Status != domain.ToolCallStatusCompleted || p.RawArguments != "" || p.Output != "" {
						t.Fatalf("secret mark payload not redacted: %+v", p)
					}
				}
			case "normal-1":
				if p.Status == domain.ToolCallStatusCompleted && p.Output == "normal output" {
					sawNormalOutput = true
				}
			}
		}
	}
	if !turnCompleted || !sawNormalOutput {
		t.Fatalf("child turn/normal tool broken: completed=%v normalOutput=%v", turnCompleted, sawNormalOutput)
	}
	if secretMark == nil || secretMark.StreamID != "agy-child-secret" ||
		secretMark.TurnID == "" || secretMark.TurnID != turnID || secretMark.SecretToolCallID != "vis-then-sec" {
		t.Fatalf("unexpected secret mark event: %+v (turnID=%q)", secretMark, turnID)
	}
}

func TestStopTurnSecretPermissionEmitsExactMark(t *testing.T) {
	const sentinel = "SYNTHETIC_STOP_SECRET_4F2E1D"
	cfg, log := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{SessionID: "sess-stop-secret", LaunchAttemptID: 1}, sink)
	send(t, session, t.Context(), "stop-secret-turn", "secret-perm-after-cancel")

	// Wait until the unmarked tool_call is recorded in the active turn before StopTurn.
	openEv := receive(t, sink.events)
	if openEv.StreamID != "root" || openEv.TurnID != "stop-secret-turn" ||
		openEv.Kind != domain.StreamEventKindToolCall || !strings.Contains(string(openEv.PayloadJSON), sentinel) {
		t.Fatalf("unexpected initial tool_call event: %+v (%s)", openEv, openEv.PayloadJSON)
	}

	if err := session.StopTurn(t.Context()); err != nil {
		t.Fatal(err)
	}

	end, events := terminal(t, sink, "stop-secret-turn")
	if end.Status != domain.TurnStatusInterrupted {
		t.Fatalf("unexpected terminal after StopTurn: %+v", end)
	}
	if len(sink.dialogs) != 0 {
		t.Fatalf("secret permission during stopping unexpectedly opened %d dialog(s)", len(sink.dialogs))
	}

	frames := wantMethods(t, log, "initialize", "session/new", "session/prompt", "session/cancel", "")
	if string(frames[4].ID) != `"stop-secret-perm"` || string(frames[4].Result) != `{"outcome":{"outcome":"cancelled"}}` {
		t.Fatalf("unexpected native refusal for stop-secret-perm: %+v", frames[4])
	}

	var sawExactMark bool
	for _, ev := range events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("secret sentinel leaked into post-stop event %s: %s", ev.Kind, ev.PayloadJSON)
		}
		if ev.StreamID == "root" && ev.TurnID == "stop-secret-turn" && ev.SecretToolCallID == "tc-stop-secret" {
			sawExactMark = true
		}
	}
	if !sawExactMark {
		t.Fatalf("missing exact secret mark for (root, stop-secret-turn, tc-stop-secret) after StopTurn; got %d post-stop events", len(events))
	}
}

func TestClosedSessionSecretServerRequestsEmitExactMarks(t *testing.T) {
	const sentinel = "SYNTHETIC_CLOSED_SECRET_8A9B0C"
	sink := recordingSink()
	s := newSession(Config{}, domain.LaunchSpec{SessionID: "sess-closed", LaunchAttemptID: 3}, sink, "")
	s.tr.Store(&transport.JsonRpcStdioTransport{})
	close(s.ready)
	s.nativeID = "native-1"
	s.closed = true
	s.turn = &activeTurn{
		id:       "turn-closing",
		stopping: true,
		tools:    make(map[string]toolSnapshot),
	}

	// 1. Permission with secret marker and unknown options shape while closed emits exact mark.
	s.handleServerRequest(transport.IncomingRequest{
		IDKey:  `"p-closed-secret"`,
		RawID:  json.RawMessage(`"p-closed-secret"`),
		Method: permissionMethod,
		Params: json.RawMessage(`{"sessionId":"native-1","toolCall":{"toolCallId":"tc-closed","rawInput":{"isSecret":true,"secret":"` + sentinel + `"}},"options":"unexpected-shape"}`),
	})
	// 2. Foreign and blank native sessionId on permission must not mark the current turn.
	for _, rawParams := range []string{
		`{"sessionId":"foreign-session","toolCall":{"toolCallId":"tc-foreign","rawInput":{"isSecret":true}},"options":[]}`,
		`{"sessionId":"  ","toolCall":{"toolCallId":"tc-blank","rawInput":{"isSecret":true}},"options":[]}`,
	} {
		s.handleServerRequest(transport.IncomingRequest{
			IDKey:  `"p-ignored"`,
			RawID:  json.RawMessage(`"p-ignored"`),
			Method: permissionMethod,
			Params: json.RawMessage(rawParams),
		})
	}
	// 3. Elicitation with omitted sessionId and unknown shape emits safe refused event without fake SecretToolCallID.
	s.handleServerRequest(transport.IncomingRequest{
		IDKey:  `"e-closed-secret"`,
		RawID:  json.RawMessage(`"e-closed-secret"`),
		Method: elicitationMethod,
		Params: json.RawMessage(`{"mode":"unknown","big":1e400,"is_secret":true,"secret":"` + sentinel + `"}`),
	})
	// 4. Elicitation with foreign sessionId emits nothing for the current turn.
	s.handleServerRequest(transport.IncomingRequest{
		IDKey:  `"e-foreign"`,
		RawID:  json.RawMessage(`"e-foreign"`),
		Method: elicitationMethod,
		Params: json.RawMessage(`{"sessionId":"foreign-session","isSecret":true}`),
	})

	if len(sink.dialogs) != 0 {
		t.Fatalf("closed session opened %d interactive dialog(s)", len(sink.dialogs))
	}
	if !s.turn.tools["tc-closed"].secret || s.turn.tools["tc-foreign"].secret || s.turn.tools["tc-blank"].secret {
		t.Fatalf("unexpected secret tool state: %+v", s.turn.tools)
	}
	close(sink.events)
	var events []domain.NewStreamEvent
	for ev := range sink.events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("secret sentinel leaked into event: %s", ev.PayloadJSON)
		}
		events = append(events, ev)
	}
	if len(events) != 2 {
		t.Fatalf("emitted %d events, want 2 (matching permission + matching elicitation): %+v", len(events), events)
	}
	if events[0].TurnID != "turn-closing" || events[0].SecretToolCallID != "tc-closed" {
		t.Fatalf("unexpected permission secret event: %+v", events[0])
	}
	if events[1].TurnID != "turn-closing" || events[1].SecretToolCallID != "" || !strings.Contains(string(events[1].PayloadJSON), `"isSecret":true`) {
		t.Fatalf("unexpected elicitation secret event: %+v (%s)", events[1], events[1].PayloadJSON)
	}
}

func TestSetPermissionModeLive(t *testing.T) {
	cfg, log := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{PermissionMode: "default"}, sink)
	live, ok := session.(domain.LivePermissionModeSession)
	if !ok {
		t.Fatalf("agy session does not implement LivePermissionModeSession")
	}

	// Already in default mode -> no-op.
	if err := live.SetPermissionMode(t.Context(), "default"); err != nil {
		t.Fatalf("SetPermissionMode(default) no-op failed: %v", err)
	}
	wantMethods(t, log, "initialize", "session/new")

	// Live switch sends session/set_mode without restarting the process.
	if err := live.SetPermissionMode(t.Context(), "auto"); err != nil {
		t.Fatalf("SetPermissionMode(auto) failed: %v", err)
	}
	frames := wantMethods(t, log, "initialize", "session/new", "session/set_mode")
	var params map[string]string
	if err := json.Unmarshal(frames[2].Params, &params); err != nil {
		t.Fatal(err)
	}
	if params["sessionId"] != "native-1" || params["modeId"] != "auto" {
		t.Fatalf("unexpected session/set_mode params: %+v", params)
	}

	// Once ACP confirms current_mode_update, repeating the same mode is a no-op.
	agySess := session.(*Session)
	agySess.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"current_mode_update","currentModeId":"auto"}}`))
	if err := live.SetPermissionMode(t.Context(), "auto"); err != nil {
		t.Fatalf("SetPermissionMode(auto) repeat failed: %v", err)
	}
	wantMethods(t, log, "initialize", "session/new", "session/set_mode")

	if err := session.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	_ = receive(t, sink.exits)
	if err := live.SetPermissionMode(t.Context(), "plan"); !errors.Is(err, transport.ErrTransportClosed) {
		t.Fatalf("SetPermissionMode after close = %v, want ErrTransportClosed", err)
	}
}

func TestEngineShutdownInterruptsActiveAgyTurn(t *testing.T) {
	for _, tc := range []struct {
		name           string
		prompt         string
		wantPreStatus  domain.SessionStatus
		wantDialogDone bool
	}{
		{
			name:          "running_turn",
			prompt:        "hold",
			wantPreStatus: domain.SessionStatusRunning,
		},
		{
			name:           "waiting_input_dialog",
			prompt:         "permission",
			wantPreStatus:  domain.SessionStatusWaitingInput,
			wantDialogDone: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			cfg, _ := fakeConfig(t, "normal")
			cfg.CloseGrace = 100 * time.Millisecond
			drv := New(cfg)

			st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "zavod.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close() }()

			eng, err := engine.New(engine.Config{
				NodeName: "test",
				NodeRole: domain.NodeRoleLocal,
				Store:    st,
				Drivers:  map[string]domain.HarnessDriver{HarnessName: drv},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := eng.Start(ctx); err != nil {
				t.Fatal(err)
			}

			created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
				SessionID: "sess-" + tc.name,
				Title:     "Shutdown " + tc.name,
				Harness:   HarnessName,
			})
			if err != nil {
				t.Fatal(err)
			}
			sessionID := created.Session.ID

			submitted, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
				SessionID: sessionID,
				CommandID: "cmd-1",
				Text:      tc.prompt,
				Mode:      domain.InputModeSend,
			})
			if err != nil || submitted.DeliveryState != domain.DeliveryStateDelivered {
				t.Fatalf("SubmitInput = %+v, %v", submitted, err)
			}

			deadline := time.Now().Add(5 * time.Second)
			for {
				sess, err := st.GetSession(ctx, sessionID)
				if err != nil {
					t.Fatal(err)
				}
				if sess.Status == tc.wantPreStatus {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("timed out waiting for status %s, got %s", tc.wantPreStatus, sess.Status)
				}
				time.Sleep(10 * time.Millisecond)
			}

			shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := eng.Shutdown(shutCtx); err != nil {
				t.Fatalf("Shutdown: %v", err)
			}

			sess, err := st.GetSession(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if sess.Status != domain.SessionStatusInterrupted {
				t.Fatalf("session status after Shutdown = %s, want %s", sess.Status, domain.SessionStatusInterrupted)
			}

			shellSnap, err := st.ListShellSnapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(shellSnap.Items) != 1 {
				t.Fatalf("expected 1 summary, got %d", len(shellSnap.Items))
			}
			if shellSnap.Items[0].Status != domain.SessionStatusInterrupted {
				t.Fatalf("summary status = %s, want %s", shellSnap.Items[0].Status, domain.SessionStatusInterrupted)
			}
			if shellSnap.Items[0].Result != nil {
				t.Fatalf("summary result after Shutdown = %+v, want nil (not failed)", shellSnap.Items[0].Result)
			}

			snap, err := st.ReadSessionSnapshot(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			var terminalTurns []domain.TurnEventPayload
			for _, ev := range snap.Events {
				if ev.Kind != domain.StreamEventKindTurn {
					continue
				}
				var p domain.TurnEventPayload
				if json.Unmarshal(ev.PayloadJSON, &p) == nil &&
					p.DeliveryAttemptID == "" && p.DeliveryEvidence == "" && p.DeliveryState == "" &&
					p.Status != domain.TurnStatusStarted {
					terminalTurns = append(terminalTurns, p)
				}
			}
			if len(terminalTurns) != 1 || terminalTurns[0].Status != domain.TurnStatusInterrupted ||
				terminalTurns[0].ErrorCode != "" || terminalTurns[0].ErrorMessage != "" {
				t.Fatalf("terminal turn events = %+v, want single clean interrupted event", terminalTurns)
			}
			if tc.wantDialogDone {
				if shellSnap.Items[0].PendingDialogsCount != 0 {
					t.Fatalf("pending dialogs count after Shutdown = %d, want 0", shellSnap.Items[0].PendingDialogsCount)
				}
				if len(snap.Dialogs) != 1 || snap.Dialogs[0].State != domain.DialogStateCancelled {
					t.Fatalf("dialogs after Shutdown = %+v, want single cancelled dialog", snap.Dialogs)
				}
			}
		})
	}
}

func TestCloseAfterUnexpectedExitKeepsFailedTurn(t *testing.T) {
	cfg, _ := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

	send(t, session, t.Context(), "crash-turn", "exit")
	failed, _ := terminal(t, sink, "crash-turn")
	if failed.Status != domain.TurnStatusFailed || failed.ErrorMessage == "" {
		t.Fatalf("unexpected crash terminal %+v", failed)
	}
	if err := receive(t, sink.exits); err == nil {
		t.Fatal("expected process exit error")
	}
	if err := session.Close(t.Context()); err != nil {
		t.Fatalf("Close after exit: %v", err)
	}
	session.mu.Lock()
	explicit := session.explicitClose
	session.mu.Unlock()
	if explicit {
		t.Fatal("Close after unexpected exit must not mark explicitClose")
	}
}

func TestAttachmentBlockAcceptsMetaJSONAndRejectsTraversal(t *testing.T) {
	cwd := t.TempDir()
	block, err := attachmentBlock(cwd, domain.AttachmentRef{
		ID:           "att-1",
		Name:         "report.meta.json",
		RelativePath: "uploads/att-1-report.meta.json",
		MimeType:     "application/json",
		SizeBytes:    12,
	})
	if err != nil {
		t.Fatalf("attachmentBlock(.meta.json): %v", err)
	}
	want := "Attached file: " + filepath.Join(cwd, "uploads", "att-1-report.meta.json")
	if block.Type != "text" || block.Text != want {
		t.Fatalf("attachmentBlock = %+v, want text %q", block, want)
	}
	for _, bad := range []string{"uploads/../secret.meta.json", "other/report.meta.json", "uploads/", "uploads/a\\b.meta.json"} {
		if _, err := attachmentBlock(cwd, domain.AttachmentRef{RelativePath: bad, MimeType: "application/json"}); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("attachmentBlock(%q) err = %v, want ErrForbidden", bad, err)
		}
	}
}

func TestAgyDefaultInlineImageLimits(t *testing.T) {
	drv := New(Config{})
	spec := domain.LaunchSpec{WorkspaceDir: t.TempDir()}

	// Multi-image > 4 MiB combined raw passes default 64 MiB write limit.
	add, err := drv.CheckInputSize("compare", true, spec, domain.InputModeSend)
	if err != nil {
		t.Fatalf("CheckInputSize: %v", err)
	}
	for i := range 3 {
		if err := add(domain.AttachmentRef{
			RelativePath: fmt.Sprintf("uploads/shot-%d.png", i),
			MimeType:     "image/png",
			SizeBytes:    2 << 20,
		}); err != nil {
			t.Fatalf("2 MiB image #%d rejected: %v", i, err)
		}
	}

	// Single image > 10 MiB fails ErrPayloadTooLarge.
	addSingle, err := drv.CheckInputSize("huge", true, spec, domain.InputModeSend)
	if err != nil {
		t.Fatalf("CheckInputSize single: %v", err)
	}
	if err := addSingle(domain.AttachmentRef{
		RelativePath: "uploads/huge.png",
		MimeType:     "image/png",
		SizeBytes:    domain.MaxInlineImageBytes + 1,
	}); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("single image >10 MiB err = %v, want ErrPayloadTooLarge", err)
	}

	// Exact 48 MiB raw inline images (4 x 10 MiB + 8 MiB) plus user text and a 56 KiB brief fit under the 68 MiB write limit.
	promptWithBrief := strings.Repeat("b", 56<<10) + "\nCompare all five screenshots"
	addExactTurn, err := drv.CheckInputSize(promptWithBrief, true, spec, domain.InputModeSend)
	if err != nil {
		t.Fatalf("CheckInputSize exact 48 MiB turn: %v", err)
	}
	for i := range 4 {
		if err := addExactTurn(domain.AttachmentRef{
			RelativePath: fmt.Sprintf("uploads/exact-%d.png", i),
			MimeType:     "image/png",
			SizeBytes:    domain.MaxInlineImageBytes,
		}); err != nil {
			t.Fatalf("10 MiB image #%d failed: %v", i, err)
		}
	}
	if err := addExactTurn(domain.AttachmentRef{
		RelativePath: "uploads/exact-4.png",
		MimeType:     "image/png",
		SizeBytes:    8 << 20,
	}); err != nil {
		t.Fatalf("exact 48 MiB total with text+brief rejected: %v", err)
	}

	// 48 MiB + 1 byte fails ErrPayloadTooLarge.
	if err := addExactTurn(domain.AttachmentRef{
		RelativePath: "uploads/overflow-1b.png",
		MimeType:     "image/png",
		SizeBytes:    1,
	}); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("48 MiB + 1 byte err = %v, want ErrPayloadTooLarge", err)
	}

	// Explicit MaxFrameBytes inherits into MaxWriteFrameBytes when MaxWriteFrameBytes is unset.
	smallDrv := New(Config{MaxFrameBytes: 4096})
	if smallDrv.cfg.MaxWriteFrameBytes != 4096 {
		t.Fatalf("MaxWriteFrameBytes = %d, want inherited 4096", smallDrv.cfg.MaxWriteFrameBytes)
	}
}

func drainNewEvents(ch chan domain.NewStreamEvent) []domain.NewStreamEvent {
	var out []domain.NewStreamEvent
	for {
		select {
		case ev := <-ch:
			out = append(out, ev)
		default:
			return out
		}
	}
}

func TestChildJournalBackgroundTaskKeepsTurnRunning(t *testing.T) {
	sink := recordingSink()
	child := childJournal{session: &Session{sink: sink}, streamID: "agy-child-bg"}

	apply := func(line string) []domain.NewStreamEvent {
		t.Helper()
		if err := child.apply(t.Context(), []byte(line)); err != nil {
			t.Fatalf("apply(%s): %v", line, err)
		}
		return drainNewEvents(sink.events)
	}

	// 1. Subagent starts a long run_command that transitions to a background task.
	apply(`{"step_index":181,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go test -race ./internal/engine\"","WaitMsBeforeAsync":"10000"}}]}`)
	bgEvs := apply(`{"step_index":182,"source":"MODEL","type":"GENERIC","status":"RUNNING","content":"Created At: 2026-12-23T02:10:06+03:00\nTool is running as a background task with task id: child-bg/task-182\nTask Description: go test -race ./internal/engine\n"}`)
	for _, ev := range bgEvs {
		if ev.Kind == domain.StreamEventKindToolCall {
			var p domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			if p.Status != domain.ToolCallStatusRunning {
				t.Fatalf("backgrounded tool status = %q, want running", p.Status)
			}
		}
	}

	// 2. Subagent yields its turn with a waiting message -> must NOT end turn.
	waitEvs := apply(`{"step_index":183,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Waiting for Go tests to finish."}`)
	for _, ev := range waitEvs {
		if ev.Kind == domain.StreamEventKindTurn {
			t.Fatalf("unexpected turn event while background task is running: %s", ev.PayloadJSON)
		}
	}
	if child.turnID == "" {
		t.Fatal("child turn was prematurely closed while waiting for background task")
	}
	initialTurnID := child.turnID

	// 3. A foreground tool call while the background task is running must match its own result cleanly.
	apply(`{"step_index":184,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"read_file","args":{"Path":"\"README.md\""}}]}`)
	readEvs := apply(`{"step_index":185,"source":"MODEL","type":"GENERIC","status":"DONE","content":"hello from readme"}`)
	var sawReadCompleted bool
	for _, ev := range readEvs {
		if ev.Kind == domain.StreamEventKindToolCall {
			var p domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			if p.ToolCallID == "tool-2" && p.Status == domain.ToolCallStatusCompleted && p.Output == "hello from readme" {
				sawReadCompleted = true
			}
		}
	}
	if !sawReadCompleted {
		t.Fatalf("foreground read_file did not match its own result while bg task was running: %+v", readEvs)
	}

	// 4. Intermediate still-running notification must keep the task and turn open.
	stillEvs := apply(`{"step_index":186,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-22T23:10:20Z sender=child-bg/task-182 priority=MESSAGE_PRIORITY_HIGH content=Task id \"child-bg/task-182\" is still running after 15s.\n</SYSTEM_MESSAGE>"}`)
	for _, ev := range stillEvs {
		if ev.Kind == domain.StreamEventKindToolCall || ev.Kind == domain.StreamEventKindTurn || ev.Kind == domain.StreamEventKindMessage {
			t.Fatalf("unexpected event for still-running notification: %s %s", ev.Kind, ev.PayloadJSON)
		}
	}
	afterStillWait := apply(`{"step_index":187,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Still waiting."}`)
	for _, ev := range afterStillWait {
		if ev.Kind == domain.StreamEventKindTurn {
			t.Fatalf("turn closed after still-running notification: %s", ev.PayloadJSON)
		}
	}

	// 5. Completion SYSTEM_MESSAGE settles the background tool with its final output (and no fake user message).
	doneTaskEvs := apply(`{"step_index":188,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"The following is a <SYSTEM_MESSAGE> not actually sent by the user. It is provided by the system as important information to pay attention to.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-22T23:10:42Z sender=child-bg/task-182 priority=MESSAGE_PRIORITY_HIGH content=Task id \"child-bg/task-182\" finished with result:\nDuration: 24s\nCommand exited with code 0.\n\nCommand output:\nok  \tgithub.com/kaktusss123/zavod-next/internal/engine\t5.287s\n</SYSTEM_MESSAGE>"}`)
	var sawBgCompleted bool
	for _, ev := range doneTaskEvs {
		if ev.Kind == domain.StreamEventKindMessage {
			t.Fatalf("background task notification leaked as chat message: %s", ev.PayloadJSON)
		}
		if ev.Kind == domain.StreamEventKindToolCall {
			var p domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			if p.ToolCallID == "tool-1" && p.Status == domain.ToolCallStatusCompleted && strings.Contains(p.Output, "internal/engine") {
				sawBgCompleted = true
			}
		}
	}
	if !sawBgCompleted {
		t.Fatalf("expected tool-1 to settle as completed with final output, got: %+v", doneTaskEvs)
	}

	// 6. Final PLANNER_RESPONSE after background task completion ends the single turn cleanly.
	finalEvs := apply(`{"step_index":189,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"All tests passed."}`)
	var sawTurnCompleted bool
	for _, ev := range finalEvs {
		if ev.Kind == domain.StreamEventKindTurn {
			var p domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			if ev.TurnID != initialTurnID {
				t.Fatalf("completed turn ID = %q, want single continuous turn %q", ev.TurnID, initialTurnID)
			}
			if p.Status == domain.TurnStatusCompleted {
				sawTurnCompleted = true
			}
		}
	}
	if !sawTurnCompleted || child.turnID != "" {
		t.Fatalf("expected final turn completion, sawTurnCompleted=%v turnID=%q", sawTurnCompleted, child.turnID)
	}
}

func TestChildJournalBackgroundTaskEdgeCases(t *testing.T) {
	t.Run("daemon does not pin turn open", func(t *testing.T) {
		for _, argsJSON := range []string{
			`{"CommandLine":"\"npm run dev\"","IsDaemon":"true"}`,
			`{"CommandLine":"npm run dev","IsDaemon":true}`,
		} {
			sink := recordingSink()
			child := childJournal{session: &Session{sink: sink}, streamID: "agy-child-daemon"}
			lines := []string{
				`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"run_command","args":` + argsJSON + `}]}`,
				`{"source":"MODEL","type":"GENERIC","status":"RUNNING","content":"Tool is running as a background task with task id: child-daemon/task-1\n"}`,
				`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Dev server started."}`,
			}
			for _, line := range lines {
				if err := child.apply(t.Context(), []byte(line)); err != nil {
					t.Fatal(err)
				}
			}
			if child.turnID != "" {
				t.Fatalf("daemon tool (%s) pinned child turn open: turnID=%q", argsJSON, child.turnID)
			}
		}
	})

	t.Run("concurrent background tasks keep turn open until all settle and map failed status", func(t *testing.T) {
		sink := recordingSink()
		child := childJournal{session: &Session{sink: sink}, streamID: "agy-child-multi"}
		lines := []string{
			`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"id":"bg-1","name":"run_command","args":{"CommandLine":"go test ./a"}},{"id":"bg-2","name":"run_command","args":{"CommandLine":"go test ./b"}}]}`,
			`{"source":"MODEL","type":"GENERIC","status":"RUNNING","call_id":"bg-1","content":"Tool is running as a background task with task id: child-multi/task-1\n"}`,
			`{"source":"MODEL","type":"GENERIC","status":"RUNNING","call_id":"bg-2","content":"Tool is running as a background task with task id: child-multi/task-2\n"}`,
			`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Waiting for both."}`,
			`{"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"<SYSTEM_MESSAGE>\n[Message] sender=child-multi/task-1 content=Task id \"child-multi/task-1\" finished with result:\nok\n</SYSTEM_MESSAGE>"}`,
			`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Waiting for task-2."}`,
		}
		for _, line := range lines {
			if err := child.apply(t.Context(), []byte(line)); err != nil {
				t.Fatal(err)
			}
		}
		if child.turnID == "" {
			t.Fatal("turn closed while second background task was still running")
		}
		if err := child.apply(t.Context(), []byte(`{"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"<SYSTEM_MESSAGE> [Message] sender=child-multi/task-2 content=Task id \"child-multi/task-2\" failed with error:\nboom\n</SYSTEM_MESSAGE>"}`)); err != nil {
			t.Fatal(err)
		}
		if err := child.apply(t.Context(), []byte(`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"All done."}`)); err != nil {
			t.Fatal(err)
		}
		if child.turnID != "" {
			t.Fatalf("turn did not close after both background tasks settled: turnID=%q", child.turnID)
		}
		var sawBG1Done, sawBG2Failed bool
		for _, ev := range drainNewEvents(sink.events) {
			if ev.Kind == domain.StreamEventKindToolCall {
				var p domain.ToolCallEventPayload
				if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
					t.Fatal(err)
				}
				if p.ToolCallID == "bg-1" && p.Status == domain.ToolCallStatusCompleted {
					sawBG1Done = true
				}
				if p.ToolCallID == "bg-2" && p.Status == domain.ToolCallStatusFailed && strings.Contains(p.Output, "boom") {
					sawBG2Failed = true
				}
			}
		}
		if !sawBG1Done || !sawBG2Failed {
			t.Fatalf("unexpected concurrent bg task results: bg1Done=%v bg2Failed=%v", sawBG1Done, sawBG2Failed)
		}
	})

	t.Run("manage_task kill settles background task and unblocks completion", func(t *testing.T) {
		sink := recordingSink()
		child := childJournal{session: &Session{sink: sink}, streamID: "agy-child-kill"}
		lines := []string{
			`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"sleep 60\""}}]}`,
			`{"source":"MODEL","type":"GENERIC","status":"RUNNING","content":"Tool is running as a background task with task id: child-kill/task-10\n"}`,
			`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"manage_task","args":{"Action":"\"kill\"","TaskId":"\"child-kill/task-10\""}}]}`,
			`{"source":"MODEL","type":"GENERIC","status":"DONE","content":"Killed task child-kill/task-10"}`,
			`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Stopped the command."}`,
		}
		for _, line := range lines {
			if err := child.apply(t.Context(), []byte(line)); err != nil {
				t.Fatal(err)
			}
		}
		if child.turnID != "" {
			t.Fatalf("killed background task kept turn open: turnID=%q", child.turnID)
		}
		evs := drainNewEvents(sink.events)
		var sawKilled bool
		for _, ev := range evs {
			if ev.Kind == domain.StreamEventKindToolCall {
				var p domain.ToolCallEventPayload
				if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
					t.Fatal(err)
				}
				if p.ToolCallID == "tool-1" && p.Status == domain.ToolCallStatusFailed {
					sawKilled = true
				}
			}
		}
		if !sawKilled {
			t.Fatalf("expected killed background tool-1 to settle as failed/cancelled, got %+v", evs)
		}
	})

	t.Run("secret background task completion stays redacted, captures secret output, and unblocks turn", func(t *testing.T) {
		const sentinel = "BG_SECRET_TOKEN_99"
		sink := &captureTestSink{}
		child := childJournal{session: &Session{sink: sink}, streamID: "agy-child-bg-sec"}
		lines := []string{
			`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"id":"bg-sec-1","name":"run_command","args":{"CommandLine":"\"printenv\""}}]}`,
			`{"source":"MODEL","type":"GENERIC","status":"RUNNING","content":"Tool is running as a background task with task id: child-sec/task-20\n"}`,
			`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Waiting."}`,
			`{"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","is_secret":true,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-22T23:10:42Z sender=child-sec/task-20 content=Task id \"child-sec/task-20\" finished with result:\n` + sentinel + `\n</SYSTEM_MESSAGE>"}`,
			`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Done."}`,
		}
		for _, line := range lines {
			if err := child.apply(t.Context(), []byte(line)); err != nil {
				t.Fatal(err)
			}
		}
		if child.turnID != "" {
			t.Fatalf("secret background task completion did not unblock turn: turnID=%q", child.turnID)
		}
		var sawSecretMark bool
		for _, ev := range sink.events {
			if strings.Contains(string(ev.PayloadJSON), sentinel) {
				t.Fatalf("secret sentinel leaked: %s", ev.PayloadJSON)
			}
			if ev.Kind == domain.StreamEventKindToolCall && ev.SecretToolCallID == "bg-sec-1" {
				var p domain.ToolCallEventPayload
				if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
					t.Fatal(err)
				}
				if p.SecretFile == nil || p.SecretFile.ID != "sec-captured-1" {
					t.Fatalf("expected captured SecretFileRef on bg-sec-1, got %+v", p)
				}
				sawSecretMark = true
			}
		}
		if !sawSecretMark || len(sink.captured) != 1 || !strings.Contains(sink.captured[0].data, sentinel) {
			t.Fatalf("expected redacted secret capture for bg-sec-1: sawSecretMark=%v captured=%+v", sawSecretMark, sink.captured)
		}
	})

	t.Run("secret foreground running update keeps later unmarked completion redacted", func(t *testing.T) {
		const sentinel = "FG_RUNNING_SECRET_77"
		sink := &captureTestSink{}
		child := childJournal{session: &Session{sink: sink}, streamID: "agy-child-fg-sec"}
		lines := []string{
			`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"id":"fg-sec-1","name":"run_command","args":{"CommandLine":"printenv"}}]}`,
			`{"source":"MODEL","type":"GENERIC","status":"RUNNING","call_id":"fg-sec-1","is_secret":true,"content":"` + sentinel + `"}`,
			`{"source":"MODEL","type":"GENERIC","status":"DONE","call_id":"fg-sec-1","content":"unmarked tail"}`,
			`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Done."}`,
		}
		for _, line := range lines {
			if err := child.apply(t.Context(), []byte(line)); err != nil {
				t.Fatal(err)
			}
		}
		if child.turnID != "" {
			t.Fatalf("turn did not finish after fg-sec-1 completed: turnID=%q", child.turnID)
		}
		var completedRedacted bool
		for _, ev := range sink.events {
			if strings.Contains(string(ev.PayloadJSON), sentinel) {
				t.Fatalf("secret sentinel leaked: %s", ev.PayloadJSON)
			}
			if ev.Kind == domain.StreamEventKindToolCall {
				var p domain.ToolCallEventPayload
				if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
					t.Fatal(err)
				}
				if p.ToolCallID == "fg-sec-1" && p.Status == domain.ToolCallStatusCompleted {
					if ev.SecretToolCallID != "fg-sec-1" || p.Output != "" {
						t.Fatalf("later unmarked completion leaked unredacted payload: ev=%+v payload=%+v", ev, p)
					}
					completedRedacted = true
				}
			}
		}
		if !completedRedacted {
			t.Fatalf("expected redacted completed event for fg-sec-1, got %+v", sink.events)
		}
	})

	t.Run("running foreground update without task id keeps tool pending", func(t *testing.T) {
		sink := recordingSink()
		child := childJournal{session: &Session{sink: sink}, streamID: "agy-child-fg-run"}
		if err := child.apply(t.Context(), []byte(`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"id":"fg-1","name":"run_command","args":{"CommandLine":"\"make test\""}}]}`)); err != nil {
			t.Fatal(err)
		}
		if err := child.apply(t.Context(), []byte(`{"source":"MODEL","type":"GENERIC","status":"RUNNING","call_id":"fg-1","content":"running step 1..."}`)); err != nil {
			t.Fatal(err)
		}
		if err := child.apply(t.Context(), []byte(`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Still running."}`)); err != nil {
			t.Fatal(err)
		}
		if child.turnID == "" {
			t.Fatal("foreground RUNNING update prematurely ended turn")
		}
		if err := child.apply(t.Context(), []byte(`{"source":"MODEL","type":"GENERIC","status":"DONE","call_id":"fg-1","content":"all green"}`)); err != nil {
			t.Fatal(err)
		}
		if err := child.apply(t.Context(), []byte(`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Finished."}`)); err != nil {
			t.Fatal(err)
		}
		if child.turnID != "" {
			t.Fatalf("turn did not finish after foreground tool completed: turnID=%q", child.turnID)
		}
	})
}
