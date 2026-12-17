package zavodmcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
	name string
}

func (d *mcpFakeDriver) Name() string { return d.name }

func (d *mcpFakeDriver) Capabilities(context.Context) (domain.Capabilities, error) {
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
	return &mcpFakeDriverSession{sessionID: spec.SessionID, sink: sink}, nil
}

type mcpFakeDriverSession struct {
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
	go func() {
		time.Sleep(10 * time.Millisecond)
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

func (s *mcpFakeDriverSession) Steer(_ context.Context, _ domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *mcpFakeDriverSession) RespondDialog(context.Context, string, []byte, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *mcpFakeDriverSession) StopTurn(context.Context) error { return nil }
func (s *mcpFakeDriverSession) Close(context.Context) error    { return nil }

type mcpTestNode struct {
	dataDir string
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

	ws := workspace.New(dataDir)
	eng, err := engine.New(engine.Config{
		DataDir:   dataDir,
		NodeName:  name,
		NodeRole:  role,
		Store:     st,
		Workspace: ws,
		Drivers: map[string]domain.HarnessDriver{
			"codex": &mcpFakeDriver{name: "codex"},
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
	bridge.SetRouter(hubNode.server.NodeRouter)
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

	// 1. Verify exact 8 registered tools (2 viz + 6 orthogonal session tools; strictly no delete or respond_dialog).
	toolList, err := client.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	toolNames := make([]string, 0, len(toolList.Tools))
	for _, tl := range toolList.Tools {
		toolNames = append(toolNames, tl.Name)
	}
	slices.Sort(toolNames)
	wantTools := []string{
		"zavod_control_session",
		"zavod_create_session",
		"zavod_get_session",
		"zavod_list_nodes",
		"zavod_list_sessions",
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

	// 2. zavod_list_nodes lists local + remote peer with harnesses, models, permission modes, and knownProjects.
	nodesRaw := callOK("zavod_list_nodes", map[string]any{})
	var nodesResp struct {
		LocalNodeID string `json:"localNodeId"`
		Nodes       []struct {
			NodeID        string   `json:"nodeId"`
			State         string   `json:"state"`
			KnownProjects []string `json:"knownProjects"`
			Harnesses     []struct {
				Harness string `json:"harness"`
				Models  []struct {
					ID             string   `json:"id"`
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
	var sawLocalProj bool
	for _, n := range nodesResp.Nodes {
		if n.NodeID == "local-hub" && len(n.KnownProjects) > 0 {
			sawLocalProj = true
		}
		if len(n.Harnesses) == 0 || len(n.Harnesses[0].Models) == 0 {
			t.Fatalf("node %s missing harness models: %+v", n.NodeID, n)
		}
	}
	if !sawLocalProj {
		t.Fatalf("expected knownProjects on local node: %s", nodesRaw)
	}

	// 3. zavod_create_session with optional prompt on local node AND on remote peer.
	localCreateRaw := callOK("zavod_create_session", map[string]any{
		"harness":        "codex",
		"title":          "Local Worker",
		"modelId":        "gpt-5.4",
		"thinkingLevel":  "high",
		"permissionMode": "workspace",
		"prompt":         "Start local task",
	})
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

	remoteCreateRaw := callOK("zavod_create_session", map[string]any{
		"nodeId":  "remote-worker",
		"harness": "codex",
		"title":   "Remote Worker Task",
		"prompt":  "Start remote task",
	})
	var remoteCreated struct {
		NodeID      string                     `json:"nodeId"`
		Session     struct{ ID, Title string } `json:"session"`
		InitialTurn *struct{ Accepted bool }   `json:"initialTurn"`
	}
	if err := json.Unmarshal([]byte(remoteCreateRaw), &remoteCreated); err != nil {
		t.Fatal(err)
	}
	if remoteCreated.NodeID != "remote-worker" || remoteCreated.Session.ID == "" || remoteCreated.InitialTurn == nil || !remoteCreated.InitialTurn.Accepted {
		t.Fatalf("remote create+prompt = %s", remoteCreateRaw)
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

	// 4. zavod_list_sessions without nodeId returns sessions from BOTH local and remote peer.
	allListRaw := callOK("zavod_list_sessions", map[string]any{})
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
