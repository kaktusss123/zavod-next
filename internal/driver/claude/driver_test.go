package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

func TestMain(m *testing.M) {
	transport.MaybeRunWatchdog()
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "-p":
			fakeCLI()
			os.Exit(0)
		case "mcp":
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

func fakeCLI() {
	mode := os.Getenv("FAKE_CLAUDE")
	if mode == "managed" && slices.Contains(os.Args, "--mcp-config") {
		fmt.Fprintln(os.Stderr, "--mcp-config is disabled by managed settings (disableSideloadFlags)")
		return
	}
	if i := slices.Index(os.Args, "--resume"); i >= 0 && mode == "missing" {
		fmt.Fprintln(os.Stderr, "No conversation found with session ID: "+os.Args[i+1])
		return
	}
	if !slices.Contains(os.Args, "--no-session-persistence") && ((mode != "managed" && !slices.Contains(os.Args, "--mcp-config")) || !slices.Contains(os.Args, "--permission-prompt-tool")) {
		return
	}
	var appliedMode, appliedEffort string
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var f struct {
			Type, UUID string
			RequestID  string `json:"request_id"`
			Request    struct {
				Subtype, Model, Mode string
				Settings             struct{ EffortLevel string }
			}
			Response struct {
				Response struct {
					Behavior     string
					UpdatedInput struct{ Answers map[string]string }
				}
			}
		}
		if json.Unmarshal(scanner.Bytes(), &f) != nil {
			return
		}
		switch f.Type {
		case "control_request":
			switch f.Request.Subtype {
			case "initialize":
				fmt.Printf(`{"type":"control_response","response":{"request_id":%q,"subtype":"success","response":{"account":{"tokenSource":"ANTHROPIC_AUTH_TOKEN"},"current_permission_mode":"default","models":[{"value":"default","resolvedModel":"custom[1m]"},{"value":"opus","resolvedModel":"custom","supportsEffort":true,"supportedEffortLevels":["low","high"]},{"value":"sonnet","resolvedModel":"second","supportsEffort":true,"supportedEffortLevels":["medium","max"]}]}}}`+"\n", f.RequestID)
			case "set_permission_mode":
				appliedMode = f.Request.Mode
				if appliedMode == "auto" || (mode == "reject" && !slices.Contains(os.Args, "--no-session-persistence")) {
					appliedMode = "default"
				}
				fmt.Printf(`{"type":"control_response","response":{"request_id":%q,"subtype":"success","response":{"mode":%q}}}`+"\n", f.RequestID, appliedMode)
			case "apply_flag_settings":
				appliedEffort = f.Request.Settings.EffortLevel
				fmt.Printf(`{"type":"control_response","response":{"request_id":%q,"subtype":"success","response":{}}}`+"\n", f.RequestID)
			case "set_model":
				if f.Request.Model != "sonnet" {
					return
				}
				fmt.Printf(`{"type":"control_response","response":{"request_id":%q,"subtype":"success","response":{"model":"second"}}}`+"\n", f.RequestID)
			case "interrupt":
				fmt.Println(`{"type":"control_cancel_request","request_id":"ask"}`)
				fmt.Println(`{"type":"result","subtype":"error_during_execution","is_error":true}`)
			}
		case "user":
			if i := slices.Index(os.Args, "--effort"); i >= 0 {
				if appliedMode != "acceptEdits" || appliedEffort != "max" || i+1 >= len(os.Args) || os.Args[i+1] != "high" {
					return
				}
			}
			fmt.Println(`{"type":"command_lifecycle","command_uuid":"wrong","state":"queued"}`)
			if mode == "stale" {
				fmt.Println(`{"type":"result","subtype":"success"}`)
				return
			}
			if mode == "exit" {
				return
			}
			fmt.Printf(`{"type":"command_lifecycle","command_uuid":%q,"state":"queued"}`+"\n", f.UUID)
			fmt.Printf(`{"type":"command_lifecycle","command_uuid":%q,"state":"started"}`+"\n", f.UUID)
			fmt.Println(`{"type":"assistant","message":{"model":"second","content":[{"type":"tool_use","id":"tool1","name":"Bash","input":{"command":"pwd"}}]}}`)
			if mode == "permission" {
				fmt.Println(`{"type":"control_request","request_id":"ask","request":{"subtype":"can_use_tool","tool_name":"Bash","decision_reason_rule_source":"policySettings","tool_use_id":"tool1","input":{"command":"pwd"}}}`)
			} else {
				fmt.Println(`{"type":"control_request","request_id":"ask","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":[{"question":"Color?","header":"Color","options":[{"label":"Blue"},{"label":"Red"}]}]}}}`)
			}
		case "control_response":
			a := f.Response.Response
			if mode == "permission" {
				if a.Behavior != "deny" {
					return
				}
			} else if a.Behavior != "allow" || a.UpdatedInput.Answers["Color?"] != "Blue" {
				return
			}
			fmt.Println(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool1","content":"done"}]}}`)
			fmt.Println(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"ok"}}}`)
			fmt.Println(`{"type":"assistant","parent_tool_use_id":"nested","message":{"content":[{"type":"text","text":"hidden"}]}}`)
			fmt.Println(`{"type":"assistant","message":{"model":"second","content":[{"type":"text","text":"ok"}]}}`)
			fmt.Println(`{"type":"result","subtype":"success","result":"ok","usage":{"input_tokens":7,"output_tokens":3}}`)
		}
	}
}

type recorder struct {
	events   chan domain.NewStreamEvent
	dialogs  chan domain.Dialog
	canceled chan string
	exit     chan struct{}
}

func record() *recorder {
	return &recorder{make(chan domain.NewStreamEvent, 128), make(chan domain.Dialog, 8), make(chan string, 8), make(chan struct{})}
}

func (r *recorder) OnEvent(_ context.Context, e domain.NewStreamEvent) error {
	r.events <- e
	return nil
}

func (*recorder) OnStreamUpsert(context.Context, domain.Stream) error { return nil }

func (r *recorder) OnDialogOpen(_ context.Context, d domain.Dialog) error { r.dialogs <- d; return nil }

func (r *recorder) OnDialogCancel(_ context.Context, id string) error { r.canceled <- id; return nil }

func (r *recorder) OnProcessExit(context.Context, int64, error) { close(r.exit) }

func next[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(15 * time.Second):
		t.Fatal("missing driver event")
		panic("unreachable")
	}
}

func fakeDriver(t *testing.T, mode string) *Driver {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	d := New(Config{BinaryPath: bin})
	t.Cleanup(d.Close)
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{Env: map[string]string{"FAKE_CLAUDE": mode, "GORACE": "atexit_sleep_ms=0"}})
	return d
}

func start(t *testing.T, d *Driver, spec domain.LaunchSpec) (domain.DriverSession, *recorder) {
	t.Helper()
	r := record()
	spawned := false
	ds, err := d.Start(t.Context(), spec, func(domain.RuntimeLease) error { spawned = true; return nil }, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := ds.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if !spawned || uuid.Validate(ds.NativeSessionID()) != nil {
		t.Fatal("missing native session or lease")
	}
	return ds, r
}

func TestDialogTurns(t *testing.T) {
	for _, mode := range []string{"question", "permission"} {
		t.Run(mode, func(t *testing.T) {
			d := fakeDriver(t, mode)
			caps, err := d.Capabilities(t.Context())
			if err != nil || caps.Availability != domain.HarnessReady || caps.DefaultModelID != "opus" || len(caps.Models) != 2 || caps.Models[0].DisplayName != "custom" || caps.SupportsSteer {
				t.Fatalf("caps: %+v %v", caps, err)
			}
			if !caps.SupportsThinking || caps.DefaultThinkingLevel != "high" || !slices.Equal(caps.Models[1].ThinkingLevels, []string{"medium", "max"}) || !slices.Equal(caps.PermissionModes, []string{"default", "plan", "acceptEdits"}) || caps.PermissionModeKinds["plan"] != domain.PermissionModeKindPlan {
				t.Fatalf("composer: %+v", caps)
			}
			ds, r := start(t, d, domain.LaunchSpec{Harness: HarnessName, WorkspaceDir: t.TempDir(), ModelID: "opus", ThinkingLevel: "high", PermissionMode: "acceptEdits"})
			invalid := ds.SendInput(t.Context(), domain.TurnInput{Text: "invalid", Settings: &domain.TurnSettings{ModelID: "sonnet", ThinkingLevel: "low"}}, domain.DeliveryGuard{})
			if invalid.State != domain.DeliveryStateNotSent || !errors.Is(invalid.Err, domain.ErrUnsupportedCapability) {
				t.Fatal(invalid)
			}
			for i := range 2 {
				id := fmt.Sprint(i)
				writes := 0
				outcome := ds.SendInput(t.Context(), domain.TurnInput{TurnID: id, Text: "test", Settings: &domain.TurnSettings{ModelID: "sonnet", ThinkingLevel: "max"}}, domain.DeliveryGuard{DeliveryAttemptID: "attempt" + id, OnWriteComplete: func() { writes++ }})
				if outcome.State != domain.DeliveryStateDelivered || writes != 1 {
					t.Fatalf("send: %+v writes %d", outcome, writes)
				}
				dlg := next(t, r.dialogs)
				answer := `{"answers":{"q0":{"answers":["Blue"]}}}`
				if mode == "permission" {
					if dlg.Kind != "confirm" || !strings.Contains(string(dlg.PayloadJSON), "правилам организации") || !strings.Contains(string(dlg.SchemaJSON), "tool1") {
						t.Fatal(dlg.Kind)
					}
					answer = `{"decision":"deny"}`
				} else if dlg.Kind != "user_input" {
					t.Fatal(dlg.Kind)
				}
				send := func(raw string) domain.DeliveryOutcome {
					return ds.RespondDialog(t.Context(), dlg.RequestID, []byte(raw), domain.DeliveryGuard{})
				}
				if send("{}").State != domain.DeliveryStateNotSent || send(answer).State != domain.DeliveryStateDelivered || send(answer).ErrorCode != "dialog_not_pending" {
					t.Fatal("dialog delivery")
				}
				var starts, finals, tools int
				for {
					ev := next(t, r.events)
					if ev.TurnID != id {
						t.Fatal(ev.TurnID)
					}
					switch ev.Kind {
					case domain.StreamEventKindTurn:
						var p domain.TurnEventPayload
						if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
							t.Fatal(err)
						}
						if p.Status == domain.TurnStatusStarted {
							starts++
							continue
						}
						if p.Status != domain.TurnStatusCompleted || p.Usage.OutputTokens != 3 || p.RuntimeSettings.Sent.ThinkingLevel != "max" || p.RuntimeSettings.Sent.ModelID != "sonnet" || p.RuntimeSettings.Observed.ModelID != "second" {
							t.Fatalf("turn: %+v", p)
						}
					case domain.StreamEventKindMessage:
						var p domain.MessageEventPayload
						if json.Unmarshal(ev.PayloadJSON, &p) != nil || p.Text != "ok" {
							t.Fatal("message")
						}
						if !p.Delta {
							finals++
						}
						continue
					case domain.StreamEventKindToolCall:
						tools++
						continue
					}
					break
				}
				if starts != 1 || finals != 1 || tools != 2 {
					t.Fatalf("starts=%d finals=%d tools=%d", starts, finals, tools)
				}
			}
		})
	}
}

func TestDeliveryAndInterrupt(t *testing.T) {
	spec := domain.LaunchSpec{WorkspaceDir: t.TempDir()}
	input := domain.TurnInput{TurnID: "turn", Text: "hello"}
	ds, r := start(t, fakeDriver(t, "question"), spec)
	blocked := domain.DeliveryGuard{WithWriteAttempt: func(func()) error { return domain.ErrLaunchSuperseded }}
	if ds.SendInput(t.Context(), input, blocked).State != domain.DeliveryStateNotSent {
		t.Fatal("revoked input delivered")
	}
	if ds.SendInput(t.Context(), input, domain.DeliveryGuard{}).State != domain.DeliveryStateDelivered {
		t.Fatal("missing ack")
	}
	dlg := next(t, r.dialogs)
	if err := ds.StopTurn(t.Context()); err != nil {
		t.Fatal(err)
	}
	if next(t, r.canceled) != dlg.RequestID {
		t.Fatal("wrong canceled request")
	}
	if ds.RespondDialog(t.Context(), dlg.RequestID, nil, blocked).ErrorCode != "dialog_not_pending" {
		t.Fatal("stale dialog")
	}
	ds, _ = start(t, fakeDriver(t, "exit"), spec)
	if got := ds.SendInput(t.Context(), input, domain.DeliveryGuard{}); got.State != domain.DeliveryStateUncertain {
		t.Fatalf("exit before ack: %+v", got)
	}
}

func TestMissingConversation(t *testing.T) {
	spec := domain.LaunchSpec{NativeSessionID: uuid.NewString(), WorkspaceDir: t.TempDir()}
	d := fakeDriver(t, "missing")
	if _, err := d.Start(t.Context(), spec, nil, record()); !errors.Is(err, domain.ErrNativeSessionNotFound) {
		t.Fatalf("resume: %v", err)
	}
	spec.AllowMissingNativeSession = true
	ds, _ := start(t, d, spec)
	if ds.NativeSessionID() == spec.NativeSessionID {
		t.Fatal("expected new native id")
	}
}

func TestManagedSettingsAndUploads(t *testing.T) {
	spec := domain.LaunchSpec{WorkspaceDir: t.TempDir()}
	d := fakeDriver(t, "managed")
	ds, _ := start(t, d, spec)
	if !d.catalog.Get(t.Context()).managedMCP {
		t.Fatal("did not detect managed MCP restriction")
	}
	s := ds.(*session)
	in := domain.TurnInput{Attachments: []domain.AttachmentRef{
		{RelativePath: "uploads/a.png", MimeType: "image/png", SizeBytes: 3, Data: []byte("abc")},
		{RelativePath: "uploads/b.txt", MimeType: "text/plain"},
	}}
	b, err := s.userFrame(uuid.NewString(), in)
	if err != nil || !strings.Contains(string(b), "YWJj") || !strings.Contains(string(b), spec.WorkspaceDir+"/uploads/b.txt") {
		t.Fatalf("attachments: %s %v", b, err)
	}
	in.Attachments[0].Data = nil
	if _, err = s.userFrame(uuid.NewString(), in); !errors.Is(err, domain.ErrForbidden) {
		t.Fatal("missing bytes accepted")
	}
	in.Attachments[0].SizeBytes = domain.MaxInlineImageBytes + 1
	if _, err = s.userFrame(uuid.NewString(), in); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatal("oversize image accepted")
	}
}

func TestUnacknowledgedResultCannotSettleTurn(t *testing.T) {
	ds, r := start(t, fakeDriver(t, "stale"), domain.LaunchSpec{WorkspaceDir: t.TempDir()})
	got := ds.SendInput(t.Context(), domain.TurnInput{TurnID: "current", Text: "test"}, domain.DeliveryGuard{})
	if got.State != domain.DeliveryStateUncertain {
		t.Fatalf("unexpected delivery: %+v", got)
	}
	next(t, r.exit)
	if len(r.events) != 0 {
		t.Fatal("unacknowledged result advanced the turn")
	}
}

func TestMCPArgumentsAreOpaque(t *testing.T) {
	d := dialog{wire: "req", req: request{Name: "mcp__example__foo", Input: json.RawMessage(`{"command":["example"],"questions":["hello"],"file_path":12}`)}}
	out, err := d.build("req", "turn", "/tmp")
	if err != nil || out.Kind != "confirm" {
		t.Fatalf("MCP dialog: %v", err)
	}
	b, err := d.answer([]byte(`{"decision":"allow"}`))
	if err != nil || !strings.Contains(string(b), string(d.req.Input)) {
		t.Fatalf("MCP arguments changed %s: %v", b, err)
	}
}

func TestProtectedToolHistory(t *testing.T) {
	r := record()
	tr := &turn{id: "turn", written: true, ack: make(chan struct{}), tools: make(map[string]toolCall)}
	close(tr.ack)
	s := &session{sink: r, turn: tr}
	for _, raw := range []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"read","name":"Read","input":{"file_path":"/private/secret-files/opaque.secret"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"read","content":"private data"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"read","name":"Read","input":{"file_path":"/private/vault/0123456789abcdef0123456789abcdef.secret"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"read","content":"private data"}]}}`,
	} {
		if err := s.frame([]byte(raw)); err != nil {
			t.Fatal(err)
		}
		e := next(t, r.events)
		if e.SecretToolCallID != "read" || strings.Contains(string(e.PayloadJSON), "private") {
			t.Fatalf("unsafe event %s", e.PayloadJSON)
		}
	}
	raw, _ := json.Marshal(map[string]string{"content": `{"text":"` + strings.Repeat("x", 70000) + `","isSecret":true}`})
	if !sensitive(raw) {
		t.Fatal("lost marker after long tool output")
	}
}

func TestPermissionDowngradeStopsLaunch(t *testing.T) {
	d := fakeDriver(t, "reject")
	_, err := d.Start(t.Context(), domain.LaunchSpec{WorkspaceDir: t.TempDir(), PermissionMode: "plan"}, func(domain.RuntimeLease) error { return nil }, record())
	if err == nil || !strings.Contains(err.Error(), "permission mode") {
		t.Fatalf("unexpected launch: %v", err)
	}
}
