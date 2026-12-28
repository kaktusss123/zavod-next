package zavodmcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
	"github.com/kaktusss123/zavod-next/internal/workspace"
	"github.com/kaktusss123/zavod-next/internal/zavodmcp"
)

type mcpFakeDriver struct {
	name     string
	caps     *domain.Capabilities
	capCalls atomic.Int32

	mu           sync.Mutex
	holdTurn     bool
	notSent      bool
	turnStarted  chan string
	releaseTurn  chan struct{}
	steeredTexts []string
}

func (d *mcpFakeDriver) Name() string { return d.name }

func (d *mcpFakeDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	d.capCalls.Add(1)
	if d.caps != nil {
		return *d.caps, nil
	}
	return domain.Capabilities{
		Harness:               d.name,
		Availability:          domain.HarnessReady,
		SupportsSteer:         true,
		SupportsThinking:      true,
		SupportsNativeResume:  true,
		DialogAnswerMode:      domain.DialogAckModeWrittenToStdin,
		DefaultModelID:        "gpt-5.4",
		DefaultThinkingLevel:  "medium",
		DefaultPermissionMode: "workspace",
		PermissionModes:       []string{"read-only", "workspace", "full"},
		Models: []domain.ModelInfo{{
			ID:                 "gpt-5.4",
			DisplayName:        "GPT-5.4",
			Provider:           "openai-codex",
			ThinkingLevels:     []string{"low", "medium", "high"},
			ServiceTiers:       []domain.ServiceTierOption{{ID: "fast", Name: "Fast"}},
			DefaultServiceTier: "fast",
			IsDefault:          true,
		}},
	}, nil
}

func (d *mcpFakeDriver) Start(
	_ context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	if onSpawned != nil {
		if err := onSpawned(domain.RuntimeLease{
			SessionID:       spec.SessionID,
			LaunchAttemptID: spec.LaunchAttemptID,
			PID:             2001,
			PGID:            2001,
			StartedAt:       time.Now().UTC(),
		}); err != nil {
			return nil, err
		}
	}
	return &mcpFakeDriverSession{driver: d, sessionID: spec.SessionID, sink: sink}, nil
}

type mcpFakeDriverSession struct {
	driver    *mcpFakeDriver
	sessionID string
	sink      domain.DriverEventSink
}

func (s *mcpFakeDriverSession) PID() int                { return 2001 }
func (s *mcpFakeDriverSession) PGID() int               { return 2001 }
func (s *mcpFakeDriverSession) NativeSessionID() string { return "native-" + s.sessionID }

func (s *mcpFakeDriverSession) SendInput(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "guard_rejected", Err: err}
		}
	}
	s.driver.mu.Lock()
	hold := s.driver.holdTurn
	notSent := s.driver.notSent
	started := s.driver.turnStarted
	release := s.driver.releaseTurn
	s.driver.mu.Unlock()
	if notSent {
		return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "send_rejected"}
	}

	go func() {
		if hold {
			if started != nil {
				select {
				case started <- input.TurnID:
				default:
				}
			}
			if release != nil {
				<-release
			}
		} else {
			time.Sleep(10 * time.Millisecond)
		}
		msgRaw, _ := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage,
			Role: "assistant",
			Text: "echo:" + input.Text,
		})
		_ = s.sink.OnEvent(context.Background(), domain.NewStreamEvent{
			StreamID: s.sessionID + ":root", TurnID: input.TurnID, Kind: domain.StreamEventKindMessage, PayloadJSON: msgRaw, CreatedAt: time.Now().UTC(),
		})
		turnRaw, _ := json.Marshal(domain.TurnEventPayload{
			Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
		})
		_ = s.sink.OnEvent(context.Background(), domain.NewStreamEvent{
			StreamID: s.sessionID + ":root", TurnID: input.TurnID, Kind: domain.StreamEventKindTurn, PayloadJSON: turnRaw, CreatedAt: time.Now().UTC(),
		})
	}()
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *mcpFakeDriverSession) Steer(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	s.driver.mu.Lock()
	s.driver.steeredTexts = append(s.driver.steeredTexts, input.Text)
	s.driver.mu.Unlock()
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *mcpFakeDriverSession) RespondDialog(context.Context, string, []byte, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *mcpFakeDriverSession) StopTurn(context.Context) error { return nil }
func (s *mcpFakeDriverSession) Close(context.Context) error    { return nil }

type mcpTestNode struct {
	dataDir string
	driver  *mcpFakeDriver
	store   *store.Store
	engine  *engine.Engine
	server  *transport.Server
	httpSrv *httptest.Server
}

func newMCPTestNode(t *testing.T, nodeID, name string, role domain.NodeRole) *mcpTestNode {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "zavod.sqlite"), store.WithNodeID(nodeID), store.WithNodeEpoch("ep-"+nodeID))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	drv := &mcpFakeDriver{name: "codex"}
	ws := workspace.New(dataDir)
	eng, err := engine.New(engine.Config{
		DataDir:   dataDir,
		NodeName:  name,
		NodeRole:  role,
		Store:     st,
		Workspace: ws,
		Drivers: map[string]domain.HarnessDriver{
			"codex": drv,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	srv, err := transport.NewServer(transport.Config{
		Engine:    eng,
		AuthStore: st,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	httpSrv := httptest.NewServer(srv)
	t.Cleanup(httpSrv.Close)

	return &mcpTestNode{
		dataDir: dataDir,
		driver:  drv,
		store:   st,
		engine:  eng,
		server:  srv,
		httpSrv: httpSrv,
	}
}

func connectPeerForMCPTest(t *testing.T, ctx context.Context, hubNode, peerNode *mcpTestNode, peerID, peerName string) {
	t.Helper()
	_, token, err := hubNode.server.Auth.CreatePeerInvite(ctx, peerName, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, cred, err := hubNode.server.Auth.JoinPeer(ctx, token, peerID, peerName)
	if err != nil {
		t.Fatal(err)
	}
	client, err := peer.NewClient(peer.ClientConfig{
		HubURL:      hubNode.httpSrv.URL,
		Credential:  cred,
		Engine:      peerNode.engine,
		BaseBackoff: 20 * time.Millisecond,
		MaxBackoff:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = client.Run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })
	if err := client.WaitConnected(ctx); err != nil {
		t.Fatalf("peer WaitConnected: %v", err)
	}
}

func checkScheduleTool(t *testing.T, tool *mcp.Tool) {
	t.Helper()
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties map[string]struct {
			Properties map[string]json.RawMessage
			Required   []string
		}
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	fields := schema.Properties
	if len(fields) != 4 {
		t.Errorf("unexpected schedule input: %s", raw)
	}
	for _, key := range []string{"action", "expectedSeq", "ruleId", "spec"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("missing schedule argument %s", key)
		}
	}
	if required := fields["spec"].Required; len(required) != 0 {
		t.Errorf("a linked review watch may use the current message with just a URL, required fields: %v", required)
	}
	specKeys := []string{"condition", "reason", "reviewUrl", "daily", "at", "zone"}
	if len(fields["spec"].Properties) != len(specKeys) {
		t.Errorf("unexpected schedule spec: %s", raw)
	}
	for _, key := range specKeys {
		if _, ok := fields["spec"].Properties[key]; !ok || !strings.Contains(tool.Description, "spec."+key) {
			t.Errorf("missing or undocumented spec.%s", key)
		}
	}
	if !strings.Contains(string(fields["spec"].Properties["at"]), ":SS") {
		t.Error("missing seconds in schedule time format")
	}
	for _, term := range []string{"action=propose_discussion", "discussionTargets", "action=notify_only", "action=create", "action=run_agent", "action=create with spec.reviewUrl", "action=notify_only with spec.reviewUrl"} {
		if !strings.Contains(tool.Description, term) {
			t.Errorf("missing schedule guidance: %s", term)
		}
	}
}

type trackingCreateRouter struct {
	*transport.NodeRouter
	syncRepos atomic.Bool
}

func (r *trackingCreateRouter) CreateSession(ctx context.Context, nodeID string, cmd domain.CreateSessionCmd) (domain.CreateSessionResult, error) {
	r.syncRepos.Store(cmd.SyncRepos)
	return r.NodeRouter.CreateSession(ctx, nodeID, cmd)
}

func TestSessionMCPToolsEndToEndLocalRemoteLargePayloadsAndSecurity(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	hubNode := newMCPTestNode(t, "local-hub", "Local Hub", domain.NodeRoleHub)
	remoteNode := newMCPTestNode(t, "remote-worker", "Remote Worker", domain.NodeRoleNode)
	connectPeerForMCPTest(t, ctx, hubNode, remoteNode, "remote-worker", "Remote Worker")

	// Create a project directory on local node so knownProjects and projectPaths can be tested.
	projDir := filepath.Join(t.TempDir(), "demo-repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}

	callerCreated, err := hubNode.engine.CreateSession(ctx, domain.CreateSessionCmd{
		Title:        "Caller Orchestrator",
		Harness:      "codex",
		ProjectPaths: []string{projDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	callerSess := callerCreated.Session

	bridge, err := zavodmcp.Listen(nil, hubNode.store.GetSession)
	if err != nil {
		t.Fatal(err)
	}
	router := &trackingCreateRouter{NodeRouter: hubNode.server.NodeRouter}
	bridge.SetRouter(router)
	t.Cleanup(bridge.Close)

	// Connect MCP client to SessionServer backed by the real Unix socket bridge.
	a, b := mcp.NewInMemoryTransports()
	srvConn, err := zavodmcp.SessionServer(ctx, callerSess.WorkspaceDir, bridge.Path).Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srvConn.Close() }()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	firstLine, _, _ := strings.Cut(client.InitializeResult().Instructions, "\n")
	for _, name := range []string{"MR/PR", "approvals", "action=propose_discussion", "zavod_schedules", "zavod_schedule_change", "client-native timers or automations", "action=run_agent", "action=notify_only", "action=create", "zavod_visualize_guide"} {
		if !strings.Contains(firstLine, name) {
			t.Errorf("missing initial session tool hint for %s", name)
		}
	}

	// 1. Verify registered tools (including two scoped schedule operations; strictly no delete or respond_dialog).
	toolList, err := client.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	toolNames := make([]string, 0, len(toolList.Tools))
	for _, tl := range toolList.Tools {
		toolNames = append(toolNames, tl.Name)
		if tl.Name == "zavod_schedule_change" {
			checkScheduleTool(t, tl)
		}
	}
	slices.Sort(toolNames)
	wantTools := []string{
		"zavod_control_session",
		"zavod_create_session",
		"zavod_get_session",
		"zavod_list_nodes",
		"zavod_list_sessions",
		"zavod_schedule_change",
		"zavod_schedules",
		"zavod_send_message",
		"zavod_visualize",
		"zavod_visualize_guide",
	}
	if !slices.Equal(toolNames, wantTools) {
		t.Fatalf("tools = %v, want %v", toolNames, wantTools)
	}

	callOK := func(name string, args map[string]any) string {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError || len(res.Content) != 1 {
			t.Fatalf("CallTool(%s) failed: res=%+v err=%v", name, res, err)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}
	callErr := func(name string, args map[string]any) string {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			return err.Error()
		}
		if !res.IsError || len(res.Content) == 0 {
			t.Fatalf("CallTool(%s) unexpectedly succeeded: %+v", name, res)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}

	disabledMsg := callErr("zavod_schedules", map[string]any{})
	if strings.Contains(disabledMsg, "enable notifications") ||
		!strings.Contains(disabledMsg, "«Автоматизации» → «Включить автоматизации»") ||
		strings.Contains(disabledMsg, "archived") {
		t.Fatalf("unexpected disabled zavod_schedules refusal: %q", disabledMsg)
	}
	callErr("zavod_schedule_change", map[string]any{"action": "enable", "expectedSeq": 0})

	// 2. zavod_list_nodes lists local + remote peer with compact harnesses (models omitted by default), modelCount, and knownProjects.
	nodesRaw := callOK("zavod_list_nodes", map[string]any{})
	var nodesResp struct {
		LocalNodeID string `json:"localNodeId"`
		Nodes       []struct {
			NodeID        string   `json:"nodeId"`
			State         string   `json:"state"`
			KnownProjects []string `json:"knownProjects"`
			Harnesses     []struct {
				Harness    string `json:"harness"`
				ModelCount int    `json:"modelCount"`
				Models     []struct {
					ID             string   `json:"id"`
					Provider       string   `json:"provider"`
					ThinkingLevels []string `json:"thinkingLevels"`
				} `json:"models"`
			} `json:"harnesses"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(nodesRaw), &nodesResp); err != nil {
		t.Fatal(err)
	}
	if nodesResp.LocalNodeID != "local-hub" || len(nodesResp.Nodes) != 2 {
		t.Fatalf("zavod_list_nodes = %s", nodesRaw)
	}
	if strings.Contains(nodesRaw, `"models"`) {
		t.Fatalf("default zavod_list_nodes should omit models array: %s", nodesRaw)
	}
	var sawLocalProj bool
	for _, n := range nodesResp.Nodes {
		if n.NodeID == "local-hub" && len(n.KnownProjects) > 0 {
			sawLocalProj = true
		}
		if len(n.Harnesses) == 0 || n.Harnesses[0].ModelCount != 1 || len(n.Harnesses[0].Models) != 0 {
			t.Fatalf("node %s unexpected compact harness summary: %+v", n.NodeID, n)
		}
	}
	if !sawLocalProj {
		t.Fatalf("expected knownProjects on local node: %s", nodesRaw)
	}

	nodesWithModelsRaw := callOK("zavod_list_nodes", map[string]any{"includeModels": true})
	nodesResp.Nodes = nil
	if err := json.Unmarshal([]byte(nodesWithModelsRaw), &nodesResp); err != nil {
		t.Fatal(err)
	}
	for _, n := range nodesResp.Nodes {
		if len(n.Harnesses) == 0 || len(n.Harnesses[0].Models) != 1 || n.Harnesses[0].Models[0].ID != "gpt-5.4" {
			t.Fatalf("node %s missing harness models when includeModels=true: %+v", n.NodeID, n)
		}
		if n.Harnesses[0].Models[0].Provider != "openai-codex" {
			t.Fatalf("node %s model provider = %q, want openai-codex", n.NodeID, n.Harnesses[0].Models[0].Provider)
		}
	}

	// 3. zavod_create_session with optional prompt on local node AND on remote peer.
	localCreateRaw := callOK("zavod_create_session", map[string]any{
		"harness":        "codex",
		"title":          "Local Worker",
		"syncRepos":      true,
		"projectPaths":   []string{projDir},
		"modelId":        "gpt-5.4",
		"thinkingLevel":  "high",
		"permissionMode": "workspace",
		"prompt":         "Start local task",
	})
	if !router.syncRepos.Load() {
		t.Fatal("local create did not forward syncRepos=true")
	}
	var localCreated struct {
		NodeID      string                     `json:"nodeId"`
		Session     struct{ ID, Title string } `json:"session"`
		InitialTurn *struct {
			Accepted bool `json:"accepted"`
		} `json:"initialTurn"`
	}
	if err := json.Unmarshal([]byte(localCreateRaw), &localCreated); err != nil {
		t.Fatal(err)
	}
	if localCreated.NodeID != "local-hub" || localCreated.Session.ID == "" || localCreated.InitialTurn == nil || !localCreated.InitialTurn.Accepted {
		t.Fatalf("local create+prompt = %s", localCreateRaw)
	}

	task := &domain.SessionTask{Key: "ENG-42", Source: domain.SessionTaskSourceJira, Title: "Remote task", URL: "https://jira.example.com/browse/ENG-42"}
	remoteCreateRaw := callOK("zavod_create_session", map[string]any{
		"nodeId":  "remote-worker",
		"harness": "codex",
		"task":    task,
		"title":   "Remote Worker Task",
		"prompt":  "Start remote task",
	})
	if router.syncRepos.Load() {
		t.Fatal("remote create enabled syncRepos by default")
	}
	var remoteCreated struct {
		NodeID  string `json:"nodeId"`
		Session struct {
			ID   string              `json:"id"`
			Task *domain.SessionTask `json:"task"`
		} `json:"session"`
		InitialTurn *struct{ Accepted bool } `json:"initialTurn"`
	}
	if err := json.Unmarshal([]byte(remoteCreateRaw), &remoteCreated); err != nil {
		t.Fatal(err)
	}
	if remoteCreated.NodeID != "remote-worker" || remoteCreated.Session.ID == "" || remoteCreated.InitialTurn == nil || !remoteCreated.InitialTurn.Accepted {
		t.Fatalf("remote create+prompt = %s", remoteCreateRaw)
	}

	if !remoteCreated.Session.Task.Equal(task) {
		t.Fatalf("remote create task = %+v, want %+v", remoteCreated.Session.Task, task)
	}
	if msg := callErr("zavod_create_session", map[string]any{
		"harness": "codex", "task": map[string]any{"key": "bad key"},
	}); !strings.Contains(msg, "task.key") {
		t.Fatalf("invalid task error = %q", msg)
	}

	// Wait briefly for fake driver async completions to settle.
	waitIdle := func(nodeID, sessionID string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			raw := callOK("zavod_get_session", map[string]any{"nodeId": nodeID, "sessionId": sessionID})
			if strings.Contains(raw, `"status":"idle"`) && strings.Contains(raw, "echo:") {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("session %s/%s did not reach idle with echo reply", nodeID, sessionID)
	}
	waitIdle("local-hub", localCreated.Session.ID)
	waitIdle("remote-worker", remoteCreated.Session.ID)

	// Keep ordinary cross-node access, while private tool data never appears
	// in the generic list or the targeted dialogue (including tool outputs).
	const privateReason = "private-schedule-marker"
	grantSchedules := func(node *mcpTestNode, id string) int64 {
		t.Helper()
		state, err := node.engine.SessionSchedules(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(map[string]any{"operation": "change_schedule", "sessionId": id, "body": domain.ScheduleChange{Action: "enable", ExpectedSeq: state.Seq}})
		if err != nil {
			t.Fatal(err)
		}
		receipt, err := node.engine.AcceptCommand(ctx, domain.IntakeSubmission{
			Address: domain.IntakeAddress{NodeID: state.NodeID, NodeEpoch: state.NodeEpoch, CommandID: uuid.NewString()}, Request: body,
		})
		if err != nil {
			t.Fatal(err)
		}
		return receipt.Seq
	}
	seq := grantSchedules(hubNode, callerSess.ID)
	spec := domain.ScheduleSpec{Reason: privateReason, Zone: "UTC", At: "2099-02-01T12:00:22"}
	// Unknown fields or removed actions must be rejected instead of falling back to an ordinary reminder.
	callErr("zavod_schedule_change", map[string]any{
		"action": "create", "expectedSeq": seq, "spec": spec, "playbookId": "book", "playbookVersion": 1,
	})
	callErr("zavod_schedule_change", map[string]any{
		"action": "rerun_inbox", "expectedSeq": seq, "ruleId": "r", "resultSeq": 1, "versionId": "2", "plan": "p",
	})
	callErr("zavod_schedule_change", map[string]any{
		"action": "save_playbook", "expectedSeq": seq, "playbook": map[string]any{"name": "book", "text": "body"},
	})
	receipt := callOK("zavod_schedule_change", map[string]any{"action": "notify_only", "expectedSeq": seq, "spec": spec})
	var reminders domain.SessionSchedules
	if err := json.Unmarshal([]byte(receipt), &reminders); err != nil || len(reminders.Rules) != 1 ||
		reminders.Rules[0].Continuation != "" || reminders.Rules[0].Watch != nil || reminders.Rules[0].NextAt == nil {
		t.Fatalf("expected one notification without a model turn, got %s (%v)", receipt, err)
	}
	if raw := callOK("zavod_schedules", map[string]any{}); !strings.Contains(raw, privateReason) || !strings.Contains(raw, spec.At) {
		t.Fatalf("missing own rule: %s", raw)
	}
	// Archived caller gets archived-specific refusal without disclosing private rules.
	archTrue := true
	if _, err := hubNode.engine.PatchSession(ctx, domain.PatchSessionCmd{SessionID: callerSess.ID, Archived: &archTrue}); err != nil {
		t.Fatal(err)
	}
	archivedMsg := callErr("zavod_schedules", map[string]any{})
	if !strings.Contains(archivedMsg, "archived") ||
		!strings.Contains(archivedMsg, "«Автоматизации» → «Включить автоматизации»") ||
		strings.Contains(archivedMsg, privateReason) {
		t.Fatalf("unexpected archived zavod_schedules refusal: %q", archivedMsg)
	}
	archFalse := false
	if _, err := hubNode.engine.PatchSession(ctx, domain.PatchSessionCmd{SessionID: callerSess.ID, Archived: &archFalse}); err != nil {
		t.Fatal(err)
	}
	remoteID := remoteCreated.Session.ID
	seq = grantSchedules(remoteNode, remoteID)
	spec.Reason += "-remote"
	remoteState, err := remoteNode.engine.OwnSchedules(ctx, remoteID, &domain.ScheduleChange{Action: "create", ExpectedSeq: seq, Spec: &spec})
	if err != nil {
		t.Fatal(err)
	}
	output, err := json.Marshal(remoteState)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-schedule", Name: "mcp__zavod__zavod_schedules",
		Status: domain.ToolCallStatusCompleted, Output: string(output),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remoteNode.store.AppendEvents(ctx, remoteID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "schedule", Kind: domain.StreamEventKindToolCall, PayloadJSON: payload,
	}}); err != nil {
		t.Fatal(err)
	}
	remoteDialogue := callOK("zavod_get_session", map[string]any{"nodeId": "remote-worker", "sessionId": remoteID, "includeToolOutputs": true})
	if strings.Contains(remoteDialogue, privateReason) || !strings.Contains(remoteDialogue, "echo:") {
		t.Fatalf("remote dialogue lost manual context or disclosed a private schedule: %s", remoteDialogue)
	}

	// 4. zavod_list_sessions without nodeId returns sessions from BOTH local and remote peer.
	allListRaw := callOK("zavod_list_sessions", map[string]any{"includePreview": true})
	if strings.Contains(allListRaw, privateReason) {
		t.Fatalf("schedule disclosed by list: %s", allListRaw)
	}
	if !strings.Contains(allListRaw, localCreated.Session.ID) || !strings.Contains(allListRaw, remoteCreated.Session.ID) {
		t.Fatalf("cross-node zavod_list_sessions missing local or remote session: %s", allListRaw)
	}
	remoteOnlyRaw := callOK("zavod_list_sessions", map[string]any{"nodeId": "remote-worker", "query": "Remote Worker"})
	if !strings.Contains(remoteOnlyRaw, remoteCreated.Session.ID) || strings.Contains(remoteOnlyRaw, localCreated.Session.ID) {
		t.Fatalf("remote-only zavod_list_sessions mismatch: %s", remoteOnlyRaw)
	}

	// 5. Large payload (> 32 KiB) via zavod_send_message AND large response (> 192 KiB) via zavod_get_session.
	largePrompt := "LARGE_PROMPT_" + strings.Repeat("A", 48<<10) // 48 KiB > 32 KiB old bridge limit
	sendLargeRaw := callOK("zavod_send_message", map[string]any{
		"nodeId":    "local-hub",
		"sessionId": localCreated.Session.ID,
		"text":      largePrompt,
		"mode":      "queue",
	})
	if !strings.Contains(sendLargeRaw, `"accepted":true`) || !strings.Contains(sendLargeRaw, `"mode":"queue"`) {
		t.Fatalf("large prompt queue failed: %s", sendLargeRaw)
	}

	// Append 12 x 24 KiB assistant messages (~288 KiB > 192 KiB old bridge response limit) + secret dialog/tool.
	const secretLeakSentinel = "MCP_BRIDGE_SECRET_DO_NOT_LEAK_777"
	bigChunk := strings.Repeat("Z", 24<<10)
	var batch []domain.NewStreamEvent
	for i := range 12 {
		rawMsg, _ := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Text: fmt.Sprintf("chunk-%02d:%s", i, bigChunk),
		})
		batch = append(batch, domain.NewStreamEvent{
			StreamID: "root", TurnID: fmt.Sprintf("bulk-%d", i), Kind: domain.StreamEventKindMessage, PayloadJSON: rawMsg,
		})
	}
	secToolRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-mcp-sec", Name: "bash",
		Status: domain.ToolCallStatusCompleted, Output: secretLeakSentinel,
	})
	batch = append(batch, domain.NewStreamEvent{
		StreamID: "root", TurnID: "bulk-sec", Kind: domain.StreamEventKindToolCall, PayloadJSON: secToolRaw, SecretToolCallID: "tc-mcp-sec",
	})
	if _, err := hubNode.store.AppendEvents(ctx, localCreated.Session.ID, batch); err != nil {
		t.Fatal(err)
	}
	if _, err := hubNode.store.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-mcp-sec",
		SessionID:   localCreated.Session.ID,
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{}`),
		PayloadJSON: json.RawMessage(`{"title":"` + secretLeakSentinel + `","isSecret":true}`),
	}); err != nil {
		t.Fatal(err)
	}

	largeGetRaw := callOK("zavod_get_session", map[string]any{
		"nodeId":       "local-hub",
		"sessionId":    localCreated.Session.ID,
		"tail":         30,
		"includeTools": true,
	})
	if len(largeGetRaw) <= 192<<10 {
		t.Fatalf("expected large response > 192 KiB, got %d bytes", len(largeGetRaw))
	}
	if strings.Contains(largeGetRaw, secretLeakSentinel) {
		t.Fatalf("zavod_get_session leaked secret sentinel")
	}
	if !strings.Contains(largeGetRaw, `"isSecret":true`) || !strings.Contains(largeGetRaw, `"redacted":true`) {
		t.Fatalf("zavod_get_session missing redacted markers for secret dialog/tool")
	}

	// 6. zavod_control_session: patch, stop, restart, safe guarded archive/unarchive, and forbidden actions.
	patchRaw := callOK("zavod_control_session", map[string]any{
		"nodeId":    "remote-worker",
		"sessionId": remoteCreated.Session.ID,
		"action":    "patch",
		"title":     "Renamed Remote Worker",
	})
	if !strings.Contains(patchRaw, `"Renamed Remote Worker"`) {
		t.Fatalf("patch failed: %s", patchRaw)
	}
	callOK("zavod_control_session", map[string]any{
		"nodeId":    "remote-worker",
		"sessionId": remoteCreated.Session.ID,
		"action":    "stop",
	})
	callOK("zavod_control_session", map[string]any{
		"nodeId":    "remote-worker",
		"sessionId": remoteCreated.Session.ID,
		"action":    "restart",
	})
	// Idle clean remote session archives cleanly via guarded archive, then unarchives.
	archRaw := callOK("zavod_control_session", map[string]any{
		"nodeId":    "remote-worker",
		"sessionId": remoteCreated.Session.ID,
		"action":    "archive",
	})
	if !strings.Contains(archRaw, `"archivedAt"`) {
		t.Fatalf("archive did not set archivedAt: %s", archRaw)
	}
	callOK("zavod_control_session", map[string]any{
		"nodeId":    "remote-worker",
		"sessionId": remoteCreated.Session.ID,
		"action":    "unarchive",
	})

	// Local session has a pending dialog AND queued message -> safe archive MUST fail with conflict.
	archConflict := callErr("zavod_control_session", map[string]any{
		"nodeId":    "local-hub",
		"sessionId": localCreated.Session.ID,
		"action":    "archive",
	})
	if !strings.Contains(strings.ToLower(archConflict), "conflict") && !strings.Contains(strings.ToLower(archConflict), "dialog") {
		t.Fatalf("expected conflict archiving session with pending dialog, got: %s", archConflict)
	}

	// Forbidden control actions are explicitly rejected.
	for _, forbidden := range []string{"delete", "respond_dialog"} {
		errMsg := callErr("zavod_control_session", map[string]any{
			"nodeId":    "remote-worker",
			"sessionId": remoteCreated.Session.ID,
			"action":    forbidden,
		})
		if !strings.Contains(strings.ToLower(errMsg), "not permitted") && !strings.Contains(strings.ToLower(errMsg), "forbidden") {
			t.Fatalf("expected forbidden error for %q, got: %s", forbidden, errMsg)
		}
	}

	// Oversized request (> 1 MiB) is rejected cleanly.
	oversizeErr := callErr("zavod_send_message", map[string]any{
		"nodeId":    "local-hub",
		"sessionId": localCreated.Session.ID,
		"text":      strings.Repeat("X", (1<<20)+1024),
	})
	if !strings.Contains(oversizeErr, "limit") && !strings.Contains(oversizeErr, "too large") {
		t.Fatalf("expected payload limit error, got: %s", oversizeErr)
	}

	// 7. Caller validation: invalid sessionDir is rejected with 403, and deleting caller invalidates further MCP calls.
	unixClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(c context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(c, "unix", bridge.Path)
			},
		},
	}
	for _, badDir := range []string{"", "relative/dir", "/nonexistent/session-dir"} {
		body, _ := json.Marshal(map[string]any{"sessionDir": badDir, "args": map[string]any{}})
		resp, err := unixClient.Post("http://zavod/sessions/nodes", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("bad sessionDir %q status = %d, want 403", badDir, resp.StatusCode)
		}
	}

	if err := hubNode.engine.DeleteSession(ctx, callerSess.ID); err != nil {
		t.Fatal(err)
	}
	deletedErr := callErr("zavod_list_sessions", map[string]any{})
	if !strings.Contains(deletedErr, "session unavailable") {
		t.Fatalf("expected deleted caller rejection, got: %s", deletedErr)
	}
}

type failingSubmitRouter struct {
	*transport.NodeRouter
	submitErr error
}

func (r *failingSubmitRouter) SubmitInput(context.Context, string, domain.SubmitInputCmd) (domain.SubmitInputResult, error) {
	return domain.SubmitInputResult{}, r.submitErr
}

func TestSessionMCPAfterSeqZeroSteerPartialCreateAndLegacyWarnings(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	hubNode := newMCPTestNode(t, "local-hub", "Local Hub", domain.NodeRoleHub)
	remoteNode := newMCPTestNode(t, "remote-worker", "Remote Worker", domain.NodeRoleNode)
	connectPeerForMCPTest(t, ctx, hubNode, remoteNode, "remote-worker", "Remote Worker")

	callerCreated, err := hubNode.engine.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Caller",
		Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	callerSess := callerCreated.Session

	bridge, err := zavodmcp.Listen(nil, hubNode.store.GetSession)
	if err != nil {
		t.Fatal(err)
	}
	bridge.SetRouter(hubNode.server.NodeRouter)
	t.Cleanup(bridge.Close)

	a, b := mcp.NewInMemoryTransports()
	srvConn, err := zavodmcp.SessionServer(ctx, callerSess.WorkspaceDir, bridge.Path).Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srvConn.Close() }()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	callOK := func(name string, args map[string]any) string {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError || len(res.Content) != 1 {
			t.Fatalf("CallTool(%s) failed: res=%+v err=%v", name, res, err)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}
	callErr := func(name string, args map[string]any) string {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			return err.Error()
		}
		if !res.IsError || len(res.Content) == 0 {
			t.Fatalf("CallTool(%s) unexpectedly succeeded: %+v", name, res)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}

	// 1. Cross-node zavod_list_sessions must NOT trigger driver Capabilities probes or peer MethodNodeInfo RPCs.
	localCapsBefore := hubNode.driver.capCalls.Load()
	remoteCapsBefore := remoteNode.driver.capCalls.Load()
	_ = callOK("zavod_list_sessions", map[string]any{})
	if got := hubNode.driver.capCalls.Load(); got != localCapsBefore {
		t.Fatalf("cross-node zavod_list_sessions invoked local Capabilities probe: before=%d after=%d", localCapsBefore, got)
	}
	if got := remoteNode.driver.capCalls.Load(); got != remoteCapsBefore {
		t.Fatalf("cross-node zavod_list_sessions invoked remote Capabilities probe: before=%d after=%d", remoteCapsBefore, got)
	}

	// 2. zavod_get_session with explicit afterSeq=0 vs omitted afterSeq.
	appendMessages := func(st *store.Store, sessionID string, count int) {
		t.Helper()
		batch := make([]domain.NewStreamEvent, 0, count)
		for i := 1; i <= count; i++ {
			raw, _ := json.Marshal(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "user", Text: fmt.Sprintf("mcp-msg-%03d", i),
			})
			batch = append(batch, domain.NewStreamEvent{
				StreamID: "root", TurnID: fmt.Sprintf("mt-%03d", i), Kind: domain.StreamEventKindMessage, PayloadJSON: raw,
			})
		}
		if _, err := st.AppendEvents(ctx, sessionID, batch); err != nil {
			t.Fatal(err)
		}
	}

	emptyCreated, err := hubNode.engine.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "MCP Empty Poll",
		Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	emptyRaw := callOK("zavod_get_session", map[string]any{"sessionId": emptyCreated.Session.ID})
	var pageResp struct {
		HasMore      bool  `json:"hasMore"`
		NextAfterSeq int64 `json:"nextAfterSeq"`
		Messages     []struct {
			Seq  int64  `json:"seq"`
			Text string `json:"text"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(emptyRaw), &pageResp); err != nil {
		t.Fatal(err)
	}
	if len(pageResp.Messages) != 0 {
		t.Fatalf("empty zavod_get_session = %s, want empty messages", emptyRaw)
	}

	// Add 25 entries (> default tail of 20) and poll using afterSeq=0 -> returns all 25 from entry 1 (not tail 20).
	appendMessages(hubNode.store, emptyCreated.Session.ID, 25)
	polledRaw := callOK("zavod_get_session", map[string]any{
		"sessionId": emptyCreated.Session.ID,
		"afterSeq":  0,
	})
	pageResp.Messages = nil
	if err := json.Unmarshal([]byte(polledRaw), &pageResp); err != nil {
		t.Fatal(err)
	}
	if len(pageResp.Messages) != 25 || pageResp.HasMore || pageResp.Messages[0].Seq <= 0 || pageResp.Messages[0].Text != "mcp-msg-001" || pageResp.Messages[24].Text != "mcp-msg-025" {
		t.Fatalf("zavod_get_session(afterSeq=0) = len %d hasMore=%v first=%+v", len(pageResp.Messages), pageResp.HasMore, pageResp.Messages[0])
	}

	// Reading start of a >100-entry session with afterSeq=0 & limit=50 returns entries 1..50.
	longCreated, err := remoteNode.engine.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "MCP Long Remote",
		Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	appendMessages(remoteNode.store, longCreated.Session.ID, 105)
	firstPageRaw := callOK("zavod_get_session", map[string]any{
		"nodeId":    "remote-worker",
		"sessionId": longCreated.Session.ID,
		"afterSeq":  0,
		"limit":     50,
	})
	pageResp.Messages = nil
	if err := json.Unmarshal([]byte(firstPageRaw), &pageResp); err != nil {
		t.Fatal(err)
	}
	if len(pageResp.Messages) != 50 || !pageResp.HasMore || pageResp.Messages[0].Seq <= 0 || pageResp.Messages[0].Text != "mcp-msg-001" || pageResp.Messages[49].Text != "mcp-msg-050" {
		t.Fatalf("remote zavod_get_session(afterSeq=0,limit=50) = len %d hasMore=%v first=%+v", len(pageResp.Messages), pageResp.HasMore, pageResp.Messages[0])
	}

	// Explicit afterSeq=0 + tail=5 MUST be rejected.
	badComboErr := callErr("zavod_get_session", map[string]any{
		"sessionId": emptyCreated.Session.ID,
		"afterSeq":  0,
		"tail":      5,
	})
	if !strings.Contains(strings.ToLower(badComboErr), "mutually exclusive") {
		t.Fatalf("expected mutually exclusive error for afterSeq=0&tail=5, got: %s", badComboErr)
	}

	// 3. zavod_send_message with mode="steer" and expectedTurnId.
	turnStarted := make(chan string, 1)
	releaseTurn := make(chan struct{})
	hubNode.driver.mu.Lock()
	hubNode.driver.holdTurn = true
	hubNode.driver.turnStarted = turnStarted
	hubNode.driver.releaseTurn = releaseTurn
	hubNode.driver.mu.Unlock()
	t.Cleanup(func() {
		select {
		case <-releaseTurn:
		default:
			close(releaseTurn)
		}
	})

	steerTarget, err := hubNode.engine.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Steer Target",
		Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	callOK("zavod_send_message", map[string]any{
		"sessionId": steerTarget.Session.ID,
		"text":      "Long running turn",
		"mode":      "send",
	})

	var activeTurnID string
	select {
	case activeTurnID = <-turnStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for active turn to start")
	}

	// expectedTurnId is rejected when mode is not 'steer'.
	badModeErr := callErr("zavod_send_message", map[string]any{
		"sessionId":      steerTarget.Session.ID,
		"text":           "Not a steer",
		"mode":           "send",
		"expectedTurnId": activeTurnID,
	})
	if !strings.Contains(strings.ToLower(badModeErr), "steer") {
		t.Fatalf("expected steer-only error for expectedTurnId with mode=send, got: %s", badModeErr)
	}

	// Mismatched expectedTurnId is rejected with conflict.
	mismatchErr := callErr("zavod_send_message", map[string]any{
		"sessionId":      steerTarget.Session.ID,
		"text":           "Wrong turn steer",
		"mode":           "steer",
		"expectedTurnId": "turn-does-not-match",
	})
	if !strings.Contains(strings.ToLower(mismatchErr), "conflict") && !strings.Contains(strings.ToLower(mismatchErr), "turn") {
		t.Fatalf("expected turn mismatch conflict error, got: %s", mismatchErr)
	}

	// Matching expectedTurnId succeeds and delivers text to driver Steer.
	steerRaw := callOK("zavod_send_message", map[string]any{
		"sessionId":      steerTarget.Session.ID,
		"text":           "Focus on tests",
		"mode":           "steer",
		"expectedTurnId": activeTurnID,
	})
	if !strings.Contains(steerRaw, `"accepted":true`) || !strings.Contains(steerRaw, `"mode":"steer"`) {
		t.Fatalf("guarded steer failed: %s", steerRaw)
	}
	hubNode.driver.mu.Lock()
	steered := slices.Clone(hubNode.driver.steeredTexts)
	hubNode.driver.holdTurn = false
	hubNode.driver.mu.Unlock()
	if !slices.Contains(steered, "Focus on tests") {
		t.Fatalf("driver Steer did not receive steered text; got %v", steered)
	}
	close(releaseTurn)

	// 4. Cross-node zavod_list_sessions reports warnings for an online legacy peer lacking SupportsSessionReadAPI.
	_, legacyToken, err := hubNode.server.Auth.CreatePeerInvite(ctx, "Legacy Worker", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, legacyCred, err := hubNode.server.Auth.JoinPeer(ctx, legacyToken, "legacy-worker", "Legacy Worker")
	if err != nil {
		t.Fatal(err)
	}
	wsURL := "ws" + strings.TrimPrefix(hubNode.httpSrv.URL, "http") + "/api/peer/connect"
	legacyConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + legacyCred}},
	})
	if err != nil {
		t.Fatalf("dial legacy peer: %v", err)
	}
	t.Cleanup(func() { _ = legacyConn.CloseNow() })
	helloPayload, _ := json.Marshal(map[string]any{
		"nodeInfo": domain.NodeInfo{
			NodeID:                 "legacy-worker",
			Name:                   "Legacy Worker",
			NodeEpoch:              "ep-legacy",
			SupportsSessionReadAPI: false,
		},
	})
	helloFrame, _ := json.Marshal(peer.Envelope{Type: peer.FrameHello, Payload: helloPayload})
	if err := legacyConn.Write(ctx, websocket.MessageText, helloFrame); err != nil {
		t.Fatal(err)
	}
	if _, _, err := legacyConn.Read(ctx); err != nil {
		t.Fatal(err)
	}

	warnListRaw := callOK("zavod_list_sessions", map[string]any{})
	var listResp struct {
		Sessions []struct {
			NodeID string `json:"nodeId"`
			ID     string `json:"id"`
		} `json:"sessions"`
		Warnings []struct {
			NodeID string `json:"nodeId"`
			Error  string `json:"error"`
		} `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(warnListRaw), &listResp); err != nil {
		t.Fatal(err)
	}
	var sawLocal, sawRemote, sawLegacyWarn bool
	for _, s := range listResp.Sessions {
		if s.ID == emptyCreated.Session.ID {
			sawLocal = true
		}
		if s.ID == longCreated.Session.ID {
			sawRemote = true
		}
	}
	for _, w := range listResp.Warnings {
		if w.NodeID == "legacy-worker" && strings.Contains(w.Error, "does not support session read API") {
			sawLegacyWarn = true
		}
	}
	if !sawLocal || !sawRemote || !sawLegacyWarn {
		t.Fatalf("cross-node list with legacy peer: sawLocal=%v sawRemote=%v sawLegacyWarn=%v raw=%s",
			sawLocal, sawRemote, sawLegacyWarn, warnListRaw)
	}

	// 5. zavod_create_session partial failure when initial prompt fails: reports created session ID and preserves domain error mapping.
	injectedErr := fmt.Errorf("%w: prompt queue rejected", domain.ErrConflict)
	bridge.SetRouter(&failingSubmitRouter{
		NodeRouter: hubNode.server.NodeRouter,
		submitErr:  injectedErr,
	})
	t.Cleanup(func() { bridge.SetRouter(hubNode.server.NodeRouter) })

	partialErrMsg := callErr("zavod_create_session", map[string]any{
		"harness": "codex",
		"title":   "Partial Failure Session",
		"prompt":  "This prompt will fail",
	})
	if !strings.Contains(partialErrMsg, "created session ") || !strings.Contains(partialErrMsg, "prompt queue rejected") {
		t.Fatalf("partial create error = %q, want created session ID and underlying error", partialErrMsg)
	}

	// Also call the Bridge directly to verify HTTP status preserves domain.ErrConflict -> 409 Conflict.
	unixClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(c context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(c, "unix", bridge.Path)
			},
		},
	}
	reqBody, _ := json.Marshal(map[string]any{
		"sessionDir": callerSess.WorkspaceDir,
		"args": map[string]any{
			"harness": "codex",
			"title":   "Partial Status Session",
			"prompt":  "Trigger conflict",
		},
	})
	resp, err := unixClient.Post("http://zavod/sessions/create", "application/json", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("partial create bridge status = %d (body=%q), want 409 Conflict", resp.StatusCode, string(respBody))
	}
	// Verify the reported session ID was actually persisted.
	bodyText := strings.TrimSpace(string(respBody))
	prefix := "created session "
	idx := strings.Index(bodyText, prefix)
	if idx < 0 {
		t.Fatalf("bridge error body missing created session prefix: %q", bodyText)
	}
	rest := bodyText[idx+len(prefix):]
	createdID, _, ok := strings.Cut(rest, ",")
	if !ok || strings.TrimSpace(createdID) == "" {
		t.Fatalf("cannot extract created session ID from %q", bodyText)
	}
	if _, err := hubNode.store.GetSession(ctx, createdID); err != nil {
		t.Fatalf("reported created session %q not found in store: %v", createdID, err)
	}
}

type trackingProjectPathsRouter struct {
	zavodmcp.SessionRouter
	mu           sync.Mutex
	projectNodes []string
}

func (r *trackingProjectPathsRouter) ListProjectPaths(ctx context.Context, nodeID string) ([]string, error) {
	r.mu.Lock()
	r.projectNodes = append(r.projectNodes, nodeID)
	r.mu.Unlock()
	return r.SessionRouter.ListProjectPaths(ctx, nodeID)
}

func TestSessionMCPCompactResponsesAndFilters(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// Build local hub with two harnesses (codex + pi) and a paired remote peer.
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "zavod.sqlite"), store.WithNodeID("local-hub"), store.WithNodeEpoch("ep-local"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	codexDrv := &mcpFakeDriver{name: "codex"}
	piDrv := &mcpFakeDriver{name: "pi"}
	eng, err := engine.New(engine.Config{
		DataDir:   dataDir,
		NodeName:  "Local Hub",
		NodeRole:  domain.NodeRoleHub,
		Store:     st,
		Workspace: workspace.New(dataDir),
		Drivers: map[string]domain.HarnessDriver{
			"codex": codexDrv,
			"pi":    piDrv,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	srv, err := transport.NewServer(transport.Config{Engine: eng, AuthStore: st})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	httpSrv := httptest.NewServer(srv)
	t.Cleanup(httpSrv.Close)
	hubNode := &mcpTestNode{dataDir: dataDir, driver: codexDrv, store: st, engine: eng, server: srv, httpSrv: httpSrv}

	remoteNode := newMCPTestNode(t, "remote-worker", "Remote Worker", domain.NodeRoleNode)
	connectPeerForMCPTest(t, ctx, hubNode, remoteNode, "remote-worker", "Remote Worker")

	projDir := filepath.Join(t.TempDir(), "compact-repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	callerCreated, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:        "Compact Caller",
		Harness:      "codex",
		ProjectPaths: []string{projDir},
	})
	if err != nil {
		t.Fatal(err)
	}

	tracker := &trackingProjectPathsRouter{SessionRouter: srv.NodeRouter}
	bridge, err := zavodmcp.Listen(nil, st.GetSession)
	if err != nil {
		t.Fatal(err)
	}
	bridge.SetRouter(tracker)
	t.Cleanup(bridge.Close)

	a, b := mcp.NewInMemoryTransports()
	srvConn, err := zavodmcp.SessionServer(ctx, callerCreated.Session.WorkspaceDir, bridge.Path).Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srvConn.Close() }()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	callOK := func(name string, args map[string]any) string {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError || len(res.Content) != 1 {
			t.Fatalf("CallTool(%s) failed: res=%+v err=%v", name, res, err)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}
	callErr := func(name string, args map[string]any) string {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			return err.Error()
		}
		if !res.IsError || len(res.Content) == 0 {
			t.Fatalf("CallTool(%s) unexpectedly succeeded: %+v", name, res)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}

	// 1. zavod_list_nodes filters (nodeId, harness, includeModels).
	type parsedNodes struct {
		LocalNodeID string `json:"localNodeId"`
		Nodes       []struct {
			NodeID    string `json:"nodeId"`
			Harnesses []struct {
				Harness    string `json:"harness"`
				ModelCount int    `json:"modelCount"`
				Models     []struct {
					ID string `json:"id"`
				} `json:"models"`
			} `json:"harnesses"`
		} `json:"nodes"`
	}

	// Filter to local node + pi harness -> implies includeModels=true and skips remote ListProjectPaths.
	tracker.mu.Lock()
	tracker.projectNodes = nil
	tracker.mu.Unlock()
	localPiRaw := callOK("zavod_list_nodes", map[string]any{"nodeId": "local", "harness": "pi"})
	var gotNodes parsedNodes
	if err := json.Unmarshal([]byte(localPiRaw), &gotNodes); err != nil {
		t.Fatal(err)
	}
	if len(gotNodes.Nodes) != 1 || gotNodes.Nodes[0].NodeID != "local-hub" {
		t.Fatalf("nodeId=local filter = %s", localPiRaw)
	}
	if len(gotNodes.Nodes[0].Harnesses) != 1 || gotNodes.Nodes[0].Harnesses[0].Harness != "pi" ||
		gotNodes.Nodes[0].Harnesses[0].ModelCount != 1 || len(gotNodes.Nodes[0].Harnesses[0].Models) != 1 {
		t.Fatalf("harness=pi should filter and include models: %s", localPiRaw)
	}
	tracker.mu.Lock()
	queriedNodes := slices.Clone(tracker.projectNodes)
	tracker.mu.Unlock()
	if !slices.Equal(queriedNodes, []string{"local-hub"}) {
		t.Fatalf("nodeId=local queried ListProjectPaths for %v, want [local-hub]", queriedNodes)
	}

	// Explicit includeModels=false overrides harness filter default.
	noModelsRaw := callOK("zavod_list_nodes", map[string]any{"nodeId": "local", "harness": "codex", "includeModels": false})
	if strings.Contains(noModelsRaw, `"models"`) {
		t.Fatalf("explicit includeModels=false still returned models: %s", noModelsRaw)
	}

	// Nonexistent harness returns empty harnesses array (not null).
	missingHarnessRaw := callOK("zavod_list_nodes", map[string]any{"nodeId": "local", "harness": "nonexistent"})
	if !strings.Contains(missingHarnessRaw, `"harnesses":[]`) {
		t.Fatalf("unknown harness should return empty harnesses array: %s", missingHarnessRaw)
	}

	// Filter to remote node -> returns only remote node and skips local ListProjectPaths.
	tracker.mu.Lock()
	tracker.projectNodes = nil
	tracker.mu.Unlock()
	remoteOnlyNodesRaw := callOK("zavod_list_nodes", map[string]any{"nodeId": "remote-worker"})
	gotNodes.Nodes = nil
	if err := json.Unmarshal([]byte(remoteOnlyNodesRaw), &gotNodes); err != nil {
		t.Fatal(err)
	}
	if len(gotNodes.Nodes) != 1 || gotNodes.Nodes[0].NodeID != "remote-worker" {
		t.Fatalf("nodeId=remote-worker filter = %s", remoteOnlyNodesRaw)
	}
	if strings.Contains(remoteOnlyNodesRaw, `"models"`) {
		t.Fatalf("nodeId=remote-worker without harness/includeModels should omit models: %s", remoteOnlyNodesRaw)
	}
	tracker.mu.Lock()
	queriedNodes = slices.Clone(tracker.projectNodes)
	tracker.mu.Unlock()
	if !slices.Equal(queriedNodes, []string{"remote-worker"}) {
		t.Fatalf("nodeId=remote-worker queried ListProjectPaths for %v, want [remote-worker]", queriedNodes)
	}

	// Unknown nodeId returns not found error.
	missingNodeErr := callErr("zavod_list_nodes", map[string]any{"nodeId": "no-such-node"})
	if !strings.Contains(strings.ToLower(missingNodeErr), "not found") {
		t.Fatalf("unknown nodeId err = %q, want not found", missingNodeErr)
	}

	// 2. zavod_list_sessions default limit=20 and includePreview=false vs true (camelCase).
	for i := range 22 {
		created, cErr := eng.CreateSession(ctx, domain.CreateSessionCmd{
			Title:   fmt.Sprintf("Listed Session %02d", i),
			Harness: "codex",
		})
		if cErr != nil {
			t.Fatal(cErr)
		}
		if i == 21 {
			// Populate a completed assistant result preview on the newest session.
			msgRaw, _ := json.Marshal(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Final preview answer text",
			})
			turnRaw, _ := json.Marshal(domain.TurnEventPayload{
				Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
			})
			if _, aErr := st.AppendEvents(ctx, created.Session.ID, []domain.NewStreamEvent{
				{StreamID: "root", TurnID: "t-prev", Kind: domain.StreamEventKindMessage, PayloadJSON: msgRaw},
				{StreamID: "root", TurnID: "t-prev", Kind: domain.StreamEventKindTurn, PayloadJSON: turnRaw},
			}); aErr != nil {
				t.Fatal(aErr)
			}
		}
	}

	defaultListRaw := callOK("zavod_list_sessions", map[string]any{})
	var listParsed struct {
		Sessions []struct {
			ID            string `json:"id"`
			ResultPreview *struct {
				TurnID string `json:"turnId"`
				Status string `json:"status"`
				Text   string `json:"text"`
			} `json:"resultPreview"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(defaultListRaw), &listParsed); err != nil {
		t.Fatal(err)
	}
	if len(listParsed.Sessions) != 20 {
		t.Fatalf("default zavod_list_sessions returned %d sessions, want 20", len(listParsed.Sessions))
	}
	if strings.Contains(defaultListRaw, `"resultPreview"`) {
		t.Fatalf("default zavod_list_sessions should omit resultPreview: %s", defaultListRaw)
	}

	previewListRaw := callOK("zavod_list_sessions", map[string]any{"limit": 25, "includePreview": true})
	listParsed.Sessions = nil
	if err := json.Unmarshal([]byte(previewListRaw), &listParsed); err != nil {
		t.Fatal(err)
	}
	if len(listParsed.Sessions) != 23 {
		t.Fatalf("zavod_list_sessions(limit=25) returned %d sessions, want 23", len(listParsed.Sessions))
	}
	if strings.Contains(previewListRaw, `"TurnID"`) || strings.Contains(previewListRaw, `"Text"`) {
		t.Fatalf("resultPreview leaked PascalCase JSON keys: %s", previewListRaw)
	}
	var sawPreview bool
	for _, s := range listParsed.Sessions {
		if s.ResultPreview != nil && s.ResultPreview.TurnID == "t-prev" && s.ResultPreview.Status == "completed" && strings.Contains(s.ResultPreview.Text, "Final preview answer text") {
			sawPreview = true
			break
		}
	}
	if !sawPreview {
		t.Fatalf("includePreview=true missing camelCase resultPreview: %s", previewListRaw)
	}
	negLimitErr := callErr("zavod_list_sessions", map[string]any{"limit": -1})
	if !strings.Contains(strings.ToLower(negLimitErr), "limit") {
		t.Fatalf("negative limit err = %q, want limit validation error", negLimitErr)
	}

	// 3. zavod_get_session default tail=10, compact metadata, and includeToolOutputs gating.
	diagCreated, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:        "Dialogue Session",
		Harness:      "codex",
		ProjectPaths: []string{projDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	var events []domain.NewStreamEvent
	for i := 1; i <= 12; i++ {
		msgRaw, _ := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Text: fmt.Sprintf("reply-%02d", i),
		})
		events = append(events, domain.NewStreamEvent{
			StreamID: "root", TurnID: fmt.Sprintf("tr-%02d", i), Kind: domain.StreamEventKindMessage, PayloadJSON: msgRaw,
		})
	}
	normalToolRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:            domain.StreamEventKindToolCall,
		ToolCallID:      "tc-public",
		Name:            "run_command",
		Status:          domain.ToolCallStatusCompleted,
		Summary:         "go test ./...",
		Output:          "PUBLIC_TOOL_STDOUT_PAYLOAD",
		OutputTruncated: true,
		Error:           "exit status 1",
	})
	const secretSentinel = "SECRET_TOOL_OUTPUT_NEVER_LEAK"
	secretToolRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:       domain.StreamEventKindToolCall,
		ToolCallID: "tc-secret",
		Name:       "run_command",
		Status:     domain.ToolCallStatusCompleted,
		Output:     secretSentinel,
	})
	turnDoneRaw, _ := json.Marshal(domain.TurnEventPayload{
		Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
	})
	events = append(events,
		domain.NewStreamEvent{StreamID: "root", TurnID: "tr-11", Kind: domain.StreamEventKindToolCall, PayloadJSON: normalToolRaw},
		domain.NewStreamEvent{StreamID: "root", TurnID: "tr-11", Kind: domain.StreamEventKindToolCall, PayloadJSON: secretToolRaw, SecretToolCallID: "tc-secret"},
		domain.NewStreamEvent{StreamID: "root", TurnID: "tr-12", Kind: domain.StreamEventKindTurn, PayloadJSON: turnDoneRaw},
	)
	if _, err := st.AppendEvents(ctx, diagCreated.Session.ID, events); err != nil {
		t.Fatal(err)
	}

	// Default tail=10, compact projects, no archive, no duplicate result when messages non-empty.
	defGetRaw := callOK("zavod_get_session", map[string]any{"sessionId": diagCreated.Session.ID})
	var defGet struct {
		Projects []struct {
			Name string `json:"name"`
			Path string `json:"path"`
			Kind string `json:"kind"`
		} `json:"projects"`
		HasMore      bool  `json:"hasMore"`
		NextAfterSeq int64 `json:"nextAfterSeq"`
		Messages     []struct {
			Text string `json:"text"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(defGetRaw), &defGet); err != nil {
		t.Fatal(err)
	}
	if len(defGet.Messages) != 10 || !defGet.HasMore || defGet.Messages[0].Text != "reply-03" || defGet.Messages[9].Text != "reply-12" {
		t.Fatalf("default zavod_get_session tail=10 mismatch: len=%d hasMore=%v msgs=%+v", len(defGet.Messages), defGet.HasMore, defGet.Messages)
	}
	if len(defGet.Projects) != 1 || defGet.Projects[0].Name != "compact-repo" || defGet.Projects[0].Path == "" {
		t.Fatalf("unexpected compact projects: %+v", defGet.Projects)
	}
	for _, forbiddenKey := range []string{`"BindingID"`, `"CanonicalPath"`, `"AgentKitTaskRef"`, `"archive"`, `"result"`} {
		if strings.Contains(defGetRaw, forbiddenKey) {
			t.Fatalf("zavod_get_session unexpectedly contained %s: %s", forbiddenKey, defGetRaw)
		}
	}

	// A polling caller must be able to read a pending question even without new chat messages.
	for requestID, payload := range map[string]string{
		"ask": `{"questions":[
			{"id":"question_1","question":"Scope?","options":["Report","Fix"],"isOther":true},
			{"id":"question_2","question":"Note?","options":null}
		]}`,
		"long":         `{"questions":[{"question":"Mode?","options":[{"label":"` + strings.Repeat("Ж", 310) + `","description":"PRIVATE_METADATA"}]}]}`,
		"secret-ask":   `{"questions":[{"id":"token","question":"PRIVATE_QUESTION","is_secret":true}]}`,
		"secret-label": `{"questions":[{"question":"PRIVATE_PROMPT","options":["{\"isSecret\":true}"]}]}`,
	} {
		if _, err := st.OpenDialog(ctx, domain.Dialog{
			RequestID: requestID, SessionID: diagCreated.Session.ID, Kind: "user_input",
			PayloadJSON: json.RawMessage(payload),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// When messages is empty (polling past lastSeq), result preview is included in camelCase.
	caughtUpRaw := callOK("zavod_get_session", map[string]any{
		"sessionId": diagCreated.Session.ID,
		"afterSeq":  defGet.NextAfterSeq,
	})
	var poll struct {
		Messages       []json.RawMessage
		PendingDialogs []struct{ RequestID, Summary string }
	}
	if err := json.Unmarshal([]byte(caughtUpRaw), &poll); err != nil {
		t.Fatal(err)
	}
	summaries := map[string]string{}
	for _, d := range poll.PendingDialogs {
		summaries[d.RequestID] = d.Summary
	}
	if len(poll.Messages) != 0 || summaries["ask"] != "Scope?\n- Report\n- Fix\nNote?" ||
		summaries["long"] != "Mode?\n- "+strings.Repeat("Ж", 292)+"…" ||
		strings.Contains(caughtUpRaw, "PRIVATE_") || strings.Contains(caughtUpRaw, "question_1") {
		t.Fatalf("unexpected question summary or leaked payload: %s", caughtUpRaw)
	}
	if !strings.Contains(caughtUpRaw, `"result":{"turnId":"tr-12","status":"completed","text":"reply-12"}`) {
		t.Fatalf("empty-page zavod_get_session missing camelCase result fallback: %s", caughtUpRaw)
	}

	// includeTools=true omits tool output & outputTruncated while preserving summary/error/redacted.
	toolsSummaryRaw := callOK("zavod_get_session", map[string]any{
		"sessionId":    diagCreated.Session.ID,
		"tail":         5,
		"includeTools": true,
	})
	if strings.Contains(toolsSummaryRaw, "PUBLIC_TOOL_STDOUT_PAYLOAD") || strings.Contains(toolsSummaryRaw, `"outputTruncated"`) {
		t.Fatalf("includeTools=true without includeToolOutputs should strip output/outputTruncated: %s", toolsSummaryRaw)
	}
	if !strings.Contains(toolsSummaryRaw, `"summary":"go test ./..."`) || !strings.Contains(toolsSummaryRaw, `"error":"exit status 1"`) || !strings.Contains(toolsSummaryRaw, `"redacted":true`) {
		t.Fatalf("includeTools=true missing expected summary/error/redacted fields: %s", toolsSummaryRaw)
	}

	// includeToolOutputs=true implies includeTools=true, includes public output, keeps secret redacted.
	toolsOutputRaw := callOK("zavod_get_session", map[string]any{
		"sessionId":          diagCreated.Session.ID,
		"tail":               5,
		"includeToolOutputs": true,
	})
	if !strings.Contains(toolsOutputRaw, "PUBLIC_TOOL_STDOUT_PAYLOAD") || !strings.Contains(toolsOutputRaw, `"outputTruncated":true`) {
		t.Fatalf("includeToolOutputs=true missing tool output or outputTruncated: %s", toolsOutputRaw)
	}
	if strings.Contains(toolsOutputRaw, secretSentinel) || !strings.Contains(toolsOutputRaw, `"redacted":true`) {
		t.Fatalf("includeToolOutputs=true failed secret redaction: %s", toolsOutputRaw)
	}

	// Passing limit without afterSeq or tail preserves limit-only tail fallback instead of forcing tail=10.
	limitOnlyRaw := callOK("zavod_get_session", map[string]any{
		"sessionId": diagCreated.Session.ID,
		"limit":     12,
	})
	var limitOnly struct {
		HasMore  bool `json:"hasMore"`
		Messages []struct {
			Text string `json:"text"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(limitOnlyRaw), &limitOnly); err != nil {
		t.Fatal(err)
	}
	if len(limitOnly.Messages) != 12 || limitOnly.HasMore || limitOnly.Messages[0].Text != "reply-01" || limitOnly.Messages[11].Text != "reply-12" {
		t.Fatalf("zavod_get_session(limit=12) = len %d hasMore=%v", len(limitOnly.Messages), limitOnly.HasMore)
	}

	// Negative tail is still rejected by domain validation.
	negTailErr := callErr("zavod_get_session", map[string]any{
		"sessionId": diagCreated.Session.ID,
		"tail":      -1,
	})
	if !strings.Contains(strings.ToLower(negTailErr), "tail") {
		t.Fatalf("negative tail err = %q, want tail validation error", negTailErr)
	}
}

func TestSessionMCPAccessModesAndLiveDowngradeEnforcement(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	hubNode := newMCPTestNode(t, "local-hub", "Local Hub", domain.NodeRoleLocal)
	caller, err := hubNode.engine.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "mcp-mode-caller",
		Harness:   "codex",
		Title:     "Caller",
	})
	if err != nil {
		t.Fatal(err)
	}

	var modeMu sync.RWMutex
	currentMode := domain.MCPSessionAccessFull
	setMode := func(m domain.MCPSessionAccessMode) {
		modeMu.Lock()
		currentMode = m
		modeMu.Unlock()
	}

	bridge, err := zavodmcp.Listen(nil, hubNode.store.GetSession)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bridge.Close)
	bridge.SetRouter(hubNode.server.NodeRouter)
	bridge.SetSubagentCoordinator(hubNode.server.Subagents)
	bridge.SetSessionAccessModeFunc(func() domain.MCPSessionAccessMode {
		modeMu.RLock()
		defer modeMu.RUnlock()
		return currentMode
	})

	connectClient := func(t *testing.T) (*mcp.ClientSession, []string) {
		t.Helper()
		srv := zavodmcp.SessionServer(ctx, caller.Session.WorkspaceDir, bridge.Path)
		cT, sT := mcp.NewInMemoryTransports()
		if _, err := srv.Connect(ctx, sT, nil); err != nil {
			t.Fatal(err)
		}
		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
		cs, err := client.Connect(ctx, cT, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cs.Close() })
		list, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(list.Tools))
		for _, tool := range list.Tools {
			names = append(names, tool.Name)
		}
		return cs, names
	}

	hasTool := func(names []string, want string) bool {
		for _, n := range names {
			if n == want {
				return true
			}
		}
		return false
	}

	// 1. Full mode registers all 8 session tools (including schedules).
	fullCS, fullTools := connectClient(t)
	for _, want := range []string{
		"zavod_schedules", "zavod_schedule_change",
		"zavod_list_nodes", "zavod_list_sessions", "zavod_get_session",
		"zavod_create_session", "zavod_send_message", "zavod_control_session",
	} {
		if !hasTool(fullTools, want) {
			t.Fatalf("full mode missing tool %q in %v", want, fullTools)
		}
	}

	// 2. Live downgrade to read_only: new SessionServer registers only read tools;
	// ALREADY-CONNECTED fullCS can still call reads (including zavod_schedules)
	// but is blocked from mutating tools (including zavod_schedule_change).
	setMode(domain.MCPSessionAccessReadOnly)
	_, roTools := connectClient(t)
	for _, want := range []string{"zavod_schedules", "zavod_list_nodes", "zavod_list_sessions", "zavod_get_session"} {
		if !hasTool(roTools, want) {
			t.Fatalf("read_only mode missing read tool %q in %v", want, roTools)
		}
	}
	for _, forbidden := range []string{"zavod_schedule_change", "zavod_create_session", "zavod_send_message", "zavod_control_session"} {
		if hasTool(roTools, forbidden) {
			t.Fatalf("read_only mode exposed write tool %q in %v", forbidden, roTools)
		}
	}

	if res, err := fullCS.CallTool(ctx, &mcp.CallToolParams{Name: "zavod_list_nodes", Arguments: map[string]any{}}); err != nil || res.IsError {
		t.Fatalf("read tool under read_only failed: res=%+v err=%v", res, err)
	}
	if res, err := fullCS.CallTool(ctx, &mcp.CallToolParams{
		Name:      "zavod_schedule_change",
		Arguments: map[string]any{"action": "notify_only", "expectedSeq": 0},
	}); err == nil && !res.IsError {
		t.Fatalf("zavod_schedule_change succeeded under live read_only downgrade: %+v", res)
	}
	if res, err := fullCS.CallTool(ctx, &mcp.CallToolParams{
		Name:      "zavod_create_session",
		Arguments: map[string]any{"harness": "codex", "title": "Should Fail"},
	}); err == nil && !res.IsError {
		t.Fatalf("write tool succeeded under live read_only downgrade: %+v", res)
	}
	if res, err := fullCS.CallTool(ctx, &mcp.CallToolParams{
		Name:      "zavod_send_message",
		Arguments: map[string]any{"sessionId": caller.Session.ID, "text": "blocked"},
	}); err == nil && !res.IsError {
		t.Fatalf("send_message succeeded under live read_only downgrade: %+v", res)
	}
	if res, err := fullCS.CallTool(ctx, &mcp.CallToolParams{
		Name:      "zavod_control_session",
		Arguments: map[string]any{"sessionId": caller.Session.ID, "action": "stop"},
	}); err == nil && !res.IsError {
		t.Fatalf("control_session succeeded under live read_only downgrade: %+v", res)
	}

	// 3. Live downgrade to disabled: new SessionServer exposes zero session tools,
	// and ALREADY-CONNECTED fullCS fails closed even on read tools.
	setMode(domain.MCPSessionAccessDisabled)
	_, disabledTools := connectClient(t)
	for _, forbidden := range []string{
		"zavod_schedules", "zavod_schedule_change",
		"zavod_list_nodes", "zavod_list_sessions", "zavod_get_session",
		"zavod_create_session", "zavod_send_message", "zavod_control_session",
	} {
		if hasTool(disabledTools, forbidden) {
			t.Fatalf("disabled mode exposed session tool %q in %v", forbidden, disabledTools)
		}
	}
	if res, err := fullCS.CallTool(ctx, &mcp.CallToolParams{Name: "zavod_list_nodes", Arguments: map[string]any{}}); err == nil && !res.IsError {
		t.Fatalf("read tool succeeded under live disabled downgrade: %+v", res)
	}
	if res, err := fullCS.CallTool(ctx, &mcp.CallToolParams{Name: "zavod_schedules", Arguments: map[string]any{}}); err == nil && !res.IsError {
		t.Fatalf("zavod_schedules succeeded under live disabled downgrade: %+v", res)
	}
}
