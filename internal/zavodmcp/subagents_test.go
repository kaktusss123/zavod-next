package zavodmcp_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/workspace"
	"github.com/kaktusss123/zavod-next/internal/zavodmcp"
)

type fakeRemoteRouter struct {
	zavodmcp.SessionRouter
	remoteNode domain.NodeInfo
}

func (r *fakeRemoteRouter) ResolveNodeID(ctx context.Context, nodeID string) (string, bool, error) {
	if strings.TrimSpace(nodeID) == r.remoteNode.NodeID {
		return r.remoteNode.NodeID, false, nil
	}
	return r.SessionRouter.ResolveNodeID(ctx, nodeID)
}

func (r *fakeRemoteRouter) ListNodes(ctx context.Context, refresh bool) (string, []domain.NodeInfo, error) {
	localID, nodes, err := r.SessionRouter.ListNodes(ctx, refresh)
	if err != nil {
		return "", nil, err
	}
	return localID, append(nodes, r.remoteNode), nil
}

func (r *fakeRemoteRouter) ListKnownNodes(ctx context.Context) (string, []domain.NodeInfo, error) {
	localID, nodes, err := r.SessionRouter.ListKnownNodes(ctx)
	if err != nil {
		return "", nil, err
	}
	return localID, append(nodes, r.remoteNode), nil
}

func connectMCPClientForSession(
	t *testing.T,
	ctx context.Context,
	sessionDir string,
	bridgePath string,
) *mcp.ClientSession {
	t.Helper()
	a, b := mcp.NewInMemoryTransports()
	srvConn, err := zavodmcp.SessionServer(ctx, sessionDir, bridgePath).Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srvConn.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "subagent-test", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func callMCPJSON(t *testing.T, ctx context.Context, client *mcp.ClientSession, name string, args map[string]any, dst any) {
	t.Helper()
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s error: %v", name, err)
	}
	if res.IsError || len(res.Content) != 1 {
		t.Fatalf("%s unexpected tool result: isError=%v content=%+v", name, res.IsError, res.Content)
	}
	raw := res.Content[0].(*mcp.TextContent).Text
	if dst != nil {
		if err := json.Unmarshal([]byte(raw), dst); err != nil {
			t.Fatalf("%s decode JSON (%s): %v", name, raw, err)
		}
	}
}

func callMCPError(t *testing.T, ctx context.Context, client *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err.Error()
	}
	if !res.IsError {
		t.Fatalf("%s expected tool error, got success: %+v", name, res.Content)
	}
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			return tc.Text
		}
	}
	return "error"
}

func TestSubagentMCPToolsLifecycleLimitsAndFollowUpWake(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	node := newMCPTestNode(t, "local-sub", "Local Sub", domain.NodeRoleLocal)
	if err := node.server.StartSubagents(ctx); err != nil {
		t.Fatal(err)
	}

	projDir := filepath.Join(t.TempDir(), "inherited-repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}

	callerRes, err := node.engine.CreateSession(ctx, domain.CreateSessionCmd{
		Title:        "Main Orchestrator",
		Harness:      "codex",
		ProjectPaths: []string{projDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	caller := callerRes.Session

	bridge, err := zavodmcp.Listen(nil, node.store.GetSession)
	if err != nil {
		t.Fatal(err)
	}
	bridge.SetRouter(node.server.NodeRouter)
	bridge.SetSubagentCoordinator(node.server.Subagents)
	t.Cleanup(bridge.Close)

	client := connectMCPClientForSession(t, ctx, caller.WorkspaceDir, bridge.Path)

	// 1. zavod_list_nodes advertises supportsSubagentSessions: true.
	var listNodesResp struct {
		Nodes []struct {
			NodeID                   string `json:"nodeId"`
			SupportsSubagentSessions bool   `json:"supportsSubagentSessions"`
		} `json:"nodes"`
	}
	callMCPJSON(t, ctx, client, "zavod_list_nodes", map[string]any{"includeProjects": false}, &listNodesResp)
	if len(listNodesResp.Nodes) != 1 || !listNodesResp.Nodes[0].SupportsSubagentSessions {
		t.Fatalf("zavod_list_nodes missing supportsSubagentSessions=true: %+v", listNodesResp)
	}

	// Keep the caller's turn open while the delegated worker runs to completion.
	release := make(chan struct{})
	defer close(release)
	node.driver.mu.Lock()
	node.driver.holdTurn = true
	node.driver.releaseTurn = release
	node.driver.mu.Unlock()
	if _, err := node.engine.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "parent-turn", SessionID: caller.ID, Mode: domain.InputModeSend, Text: "delegate",
	}); err != nil {
		t.Fatal(err)
	}
	node.driver.mu.Lock()
	node.driver.holdTurn = false
	node.driver.mu.Unlock()

	// 2. Spawn a local subagent with inherited projects and an initial prompt.
	var createResp struct {
		NodeID          string `json:"nodeId"`
		Kind            string `json:"kind"`
		StreamID        string `json:"streamId"`
		ParentSessionID string `json:"parentSessionId"`
		Session         struct {
			ID              string `json:"id"`
			Title           string `json:"title"`
			Kind            string `json:"kind"`
			ParentNodeID    string `json:"parentNodeId"`
			ParentSessionID string `json:"parentSessionId"`
			SubagentDepth   int    `json:"subagentDepth"`
		} `json:"session"`
	}
	callMCPJSON(t, ctx, client, "zavod_create_session", map[string]any{
		"kind":    "subagent",
		"harness": "codex",
		"prompt":  "inspect repo",
		"task":    map[string]any{"key": " ENG-17 ", "source": "jira"},
	}, &createResp)
	if createResp.Kind != "subagent" || createResp.StreamID != "ext:"+createResp.Session.ID || createResp.ParentSessionID != caller.ID {
		t.Fatalf("unexpected create subagent response: %+v", createResp)
	}
	if createResp.Session.Title != "codex subagent" || createResp.Session.SubagentDepth != 1 || createResp.Session.ParentNodeID != "local-sub" {
		t.Fatalf("unexpected subagent meta: %+v", createResp.Session)
	}

	// Verify inherited project + metadata via zavod_get_session.
	var getResp struct {
		Session struct {
			Task            *domain.SessionTask `json:"task"`
			Kind            string              `json:"kind"`
			ParentNodeID    string              `json:"parentNodeId"`
			ParentSessionID string              `json:"parentSessionId"`
			SubagentDepth   int                 `json:"subagentDepth"`
		} `json:"session"`
		Projects []struct {
			Name string `json:"name"`
			Path string `json:"path"`
			Kind string `json:"kind"`
		} `json:"projects"`
	}
	callMCPJSON(t, ctx, client, "zavod_get_session", map[string]any{
		"sessionId": createResp.Session.ID,
	}, &getResp)
	if getResp.Session.Kind != "subagent" || getResp.Session.ParentSessionID != caller.ID || getResp.Session.SubagentDepth != 1 {
		t.Fatalf("zavod_get_session subagent meta = %+v", getResp.Session)
	}
	if !getResp.Session.Task.Equal(&domain.SessionTask{Key: "ENG-17", Source: domain.SessionTaskSourceJira}) {
		t.Fatalf("subagent task = %+v", getResp.Session.Task)
	}
	if len(getResp.Projects) != 1 || getResp.Projects[0].Path == "" || getResp.Projects[0].Name == "" {
		t.Fatalf("expected subagent to inherit 1 project locally, got %+v", getResp.Projects)
	}

	// The summary must reach the driver before the caller finishes its turn.
	deadline := time.Now().Add(3 * time.Second)
	for {
		node.driver.mu.Lock()
		steered := len(node.driver.steeredTexts) == 1 && strings.Contains(node.driver.steeredTexts[0], "echo:inspect repo")
		node.driver.mu.Unlock()
		if steered {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("subagent result did not steer the active caller")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 3. zavod_send_message follow-up re-arms watcher and wakes parent again!
	callMCPJSON(t, ctx, client, "zavod_send_message", map[string]any{
		"sessionId": createResp.Session.ID,
		"text":      "second check",
	}, nil)
	deadline = time.Now().Add(3 * time.Second)
	woke2 := false
	for time.Now().Before(deadline) {
		page, err := node.engine.ReadSessionMessages(ctx, caller.ID, domain.ReadSessionMessagesOpts{Tail: 10})
		if err == nil {
			for _, m := range page.Messages {
				if m.Role == "user" && strings.Contains(m.Text, "echo:second check") {
					woke2 = true
					break
				}
			}
		}
		if woke2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !woke2 {
		t.Fatal("parent session did not receive follow-up wake after zavod_send_message")
	}

	// 4. inheritProjects: false creates subagent without attaching caller's projects.
	var noProjResp struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
	}
	callMCPJSON(t, ctx, client, "zavod_create_session", map[string]any{
		"kind":            "subagent",
		"harness":         "codex",
		"title":           "No Projects Subagent",
		"inheritProjects": false,
	}, &noProjResp)
	var noProjGet struct {
		Projects []struct {
			Name string `json:"name"`
			Path string `json:"path"`
		} `json:"projects"`
	}
	callMCPJSON(t, ctx, client, "zavod_get_session", map[string]any{
		"sessionId": noProjResp.Session.ID,
	}, &noProjGet)
	if len(noProjGet.Projects) != 0 {
		t.Fatalf("inheritProjects=false attached unexpected projects: %+v", noProjGet.Projects)
	}

	// 5. zavod_list_sessions hides subagents by default, returns them with includeSubagents or parentSessionId.
	var listDef, listInc, listParent struct {
		Sessions []struct {
			ID              string `json:"id"`
			Kind            string `json:"kind"`
			ParentSessionID string `json:"parentSessionId"`
		} `json:"sessions"`
	}
	callMCPJSON(t, ctx, client, "zavod_list_sessions", map[string]any{}, &listDef)
	for _, s := range listDef.Sessions {
		if s.Kind == "subagent" {
			t.Fatalf("default zavod_list_sessions leaked subagent: %+v", s)
		}
	}
	callMCPJSON(t, ctx, client, "zavod_list_sessions", map[string]any{"includeSubagents": true}, &listInc)
	if len(listInc.Sessions) < 3 {
		t.Fatalf("includeSubagents=true returned %d sessions, want >= 3", len(listInc.Sessions))
	}
	callMCPJSON(t, ctx, client, "zavod_list_sessions", map[string]any{"parentSessionId": caller.ID}, &listParent)
	if len(listParent.Sessions) != 2 {
		t.Fatalf("parentSessionId filter returned %d sessions, want 2: %+v", len(listParent.Sessions), listParent.Sessions)
	}
	for _, s := range listParent.Sessions {
		if s.Kind != "subagent" || s.ParentSessionID != caller.ID {
			t.Fatalf("unexpected filtered session: %+v", s)
		}
	}

	// 6. Archiving a subagent via zavod_control_session is rejected.
	errMsg := callMCPError(t, ctx, client, "zavod_control_session", map[string]any{
		"sessionId": createResp.Session.ID,
		"action":    "archive",
	})
	if errMsg == "" {
		t.Fatal("expected archive subagent to fail")
	}

	// 7. Depth limit <= 3: depth 0 -> 1 -> 2 -> 3 allowed, depth 3 -> 4 rejected!
	depth3Parent, err := node.engine.CreateSession(ctx, domain.CreateSessionCmd{
		Title:           "Depth 3 Subagent",
		TitleManual:     true,
		Kind:            domain.SessionKindSubagent,
		ParentNodeID:    "local-sub",
		ParentSessionID: caller.ID,
		SubagentDepth:   3,
		Harness:         "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	depth3Client := connectMCPClientForSession(t, ctx, depth3Parent.Session.WorkspaceDir, bridge.Path)
	depthErr := callMCPError(t, ctx, depth3Client, "zavod_create_session", map[string]any{
		"kind":    "subagent",
		"harness": "codex",
	})
	if !strings.Contains(strings.ToLower(depthErr), "depth") {
		t.Fatalf("depth 3 -> 4 error = %q, want nesting depth error", depthErr)
	}

	// 8. Remote validation: legacy peer without SupportsSubagentSessions rejected; inheritProjects=true on capable remote peer without projectPaths rejected.
	bridge.SetRouter(&fakeRemoteRouter{
		SessionRouter: node.server.NodeRouter,
		remoteNode: domain.NodeInfo{
			NodeID:                   "legacy-remote",
			State:                    domain.NodeStateOnline,
			SupportsSubagentSessions: false,
		},
	})
	legacyErr := callMCPError(t, ctx, client, "zavod_create_session", map[string]any{
		"nodeId":  "legacy-remote",
		"kind":    "subagent",
		"harness": "codex",
	})
	if !strings.Contains(strings.ToLower(legacyErr), "subagent") {
		t.Fatalf("legacy remote error = %q, want unsupported subagent error", legacyErr)
	}

	bridge.SetRouter(&fakeRemoteRouter{
		SessionRouter: node.server.NodeRouter,
		remoteNode: domain.NodeInfo{
			NodeID:                   "modern-remote",
			State:                    domain.NodeStateOnline,
			SupportsSubagentSessions: true,
		},
	})
	inheritErr := callMCPError(t, ctx, client, "zavod_create_session", map[string]any{
		"nodeId":          "modern-remote",
		"kind":            "subagent",
		"harness":         "codex",
		"inheritProjects": true,
	})
	if !strings.Contains(strings.ToLower(inheritErr), "inheritprojects") {
		t.Fatalf("remote inheritProjects=true error = %q, want inheritProjects validation error", inheritErr)
	}
}

type spySubagentCoordinator struct {
	zavodmcp.SubagentCoordinator
	rewatchCalls int
}

func (s *spySubagentCoordinator) RewatchSubagent(
	ctx context.Context,
	parentSessionID, targetNodeID, targetSessionID string,
) (bool, error) {
	s.rewatchCalls++
	return s.SubagentCoordinator.RewatchSubagent(ctx, parentSessionID, targetNodeID, targetSessionID)
}

func TestSubagentMCPDeliveryNotSentMarksFailedAndSkipsRewatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	node := newMCPTestNode(t, "local-notsent", "Local NotSent", domain.NodeRoleLocal)
	if err := node.server.StartSubagents(ctx); err != nil {
		t.Fatal(err)
	}

	callerRes, err := node.engine.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Orchestrator",
		Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	caller := callerRes.Session

	bridge, err := zavodmcp.Listen(nil, node.store.GetSession)
	if err != nil {
		t.Fatal(err)
	}
	spyCoord := &spySubagentCoordinator{SubagentCoordinator: node.server.Subagents}
	bridge.SetRouter(node.server.NodeRouter)
	bridge.SetSubagentCoordinator(spyCoord)
	t.Cleanup(bridge.Close)

	client := connectMCPClientForSession(t, ctx, caller.WorkspaceDir, bridge.Path)

	// 1. zavod_create_session where initial prompt returns err==nil with DeliveryStateNotSent:
	// parent external stream must be marked failed (not left running).
	node.driver.mu.Lock()
	node.driver.notSent = true
	node.driver.mu.Unlock()

	var failedCreate struct {
		StreamID    string `json:"streamId"`
		InitialTurn *struct {
			DeliveryState domain.DeliveryState `json:"deliveryState"`
		} `json:"initialTurn"`
	}
	callMCPJSON(t, ctx, client, "zavod_create_session", map[string]any{
		"kind":    "subagent",
		"harness": "codex",
		"prompt":  "initial failing send",
	}, &failedCreate)
	if failedCreate.InitialTurn == nil || failedCreate.InitialTurn.DeliveryState != domain.DeliveryStateNotSent {
		t.Fatalf("expected initialTurn deliveryState=not_sent, got %+v", failedCreate)
	}
	failedStream, err := node.store.GetSessionStream(ctx, caller.ID, failedCreate.StreamID)
	if err != nil {
		t.Fatalf("GetSessionStream failed launch: %v", err)
	}
	if failedStream.Status != domain.StreamStatusFailed || failedStream.FinishedAt == nil {
		t.Fatalf("parent stream after not_sent initial prompt = %+v, want failed with FinishedAt", failedStream)
	}

	// 2. Create a healthy subagent, let turn 1 complete, then trigger a not_sent follow-up via zavod_send_message:
	// RewatchSubagent must NOT be called and the stream must remain completed.
	node.driver.mu.Lock()
	node.driver.notSent = false
	node.driver.mu.Unlock()

	var okCreate struct {
		StreamID string `json:"streamId"`
		Session  struct {
			ID string `json:"id"`
		} `json:"session"`
	}
	callMCPJSON(t, ctx, client, "zavod_create_session", map[string]any{
		"kind":    "subagent",
		"harness": "codex",
		"prompt":  "healthy turn 1",
	}, &okCreate)

	deadline := time.Now().Add(3 * time.Second)
	completed := false
	for time.Now().Before(deadline) {
		st, gErr := node.store.GetSessionStream(ctx, caller.ID, okCreate.StreamID)
		if gErr == nil && st.Status == domain.StreamStatusCompleted {
			completed = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !completed {
		t.Fatal("healthy subagent stream did not reach completed status")
	}

	node.driver.mu.Lock()
	node.driver.notSent = true
	node.driver.mu.Unlock()

	var sendResp struct {
		DeliveryState domain.DeliveryState `json:"deliveryState"`
	}
	callMCPJSON(t, ctx, client, "zavod_send_message", map[string]any{
		"sessionId": okCreate.Session.ID,
		"text":      "follow-up not sent",
	}, &sendResp)
	if sendResp.DeliveryState != domain.DeliveryStateNotSent {
		t.Fatalf("zavod_send_message deliveryState = %q, want %q", sendResp.DeliveryState, domain.DeliveryStateNotSent)
	}
	if spyCoord.rewatchCalls != 0 {
		t.Fatalf("RewatchSubagent called %d times on not_sent follow-up, want 0", spyCoord.rewatchCalls)
	}
	streamAfter, err := node.store.GetSessionStream(ctx, caller.ID, okCreate.StreamID)
	if err != nil {
		t.Fatalf("GetSessionStream after not_sent follow-up: %v", err)
	}
	if streamAfter.Status != domain.StreamStatusCompleted {
		t.Fatalf("stream status after not_sent follow-up = %q, want completed", streamAfter.Status)
	}
}

func TestMCPSessionPrivilegeEscalationAndDepthBypassBlocked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	node := newMCPTestNode(t, "local-sec-mcp", "Local Sec MCP", domain.NodeRoleLocal)
	if err := node.server.StartSubagents(ctx); err != nil {
		t.Fatal(err)
	}

	callerRes, err := node.engine.CreateSession(ctx, domain.CreateSessionCmd{
		Title:          "Restricted Caller",
		Harness:        "codex",
		PermissionMode: "workspace",
	})
	if err != nil {
		t.Fatal(err)
	}
	caller := callerRes.Session

	bridge, err := zavodmcp.Listen(nil, node.store.GetSession)
	if err != nil {
		t.Fatal(err)
	}
	bridge.SetRouter(node.server.NodeRouter)
	bridge.SetSubagentCoordinator(node.server.Subagents)
	t.Cleanup(bridge.Close)

	client := connectMCPClientForSession(t, ctx, caller.WorkspaceDir, bridge.Path)

	// 1. Patching permissionMode via zavod_control_session is strictly forbidden.
	for _, mode := range []string{domain.PermissionModeZavodAutoApprove, "never", "full"} {
		errMsg := callMCPError(t, ctx, client, "zavod_control_session", map[string]any{
			"sessionId":      caller.ID,
			"action":         "patch",
			"permissionMode": mode,
		})
		if !strings.Contains(strings.ToLower(errMsg), "not permitted") && !strings.Contains(strings.ToLower(errMsg), "forbidden") {
			t.Fatalf("patch permissionMode=%q error = %q, want forbidden", mode, errMsg)
		}
	}

	// 2. Creating a session with escalated or unadvertised permissionMode is rejected.
	for _, mode := range []string{"never", domain.PermissionModeZavodAutoApprove, "full-access", "AUTO", "workspace-write", "full"} {
		errMsg := callMCPError(t, ctx, client, "zavod_create_session", map[string]any{
			"harness":        "codex",
			"permissionMode": mode,
		})
		low := strings.ToLower(errMsg)
		if !strings.Contains(low, "forbidden") && !strings.Contains(low, "permission") && !strings.Contains(low, "unsupported") {
			t.Fatalf("create permissionMode=%q error = %q, want forbidden/unsupported", mode, errMsg)
		}
	}

	// 3. Realistic Codex capabilities with empty DefaultPermissionMode + unprompted pi:
	//    read-only caller cannot escalate via aliases/case/empty default or by switching to pi,
	//    and omitting permissionMode clamps safely to read-only.
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "zavod.sqlite"), store.WithNodeID("local-codex-sec"), store.WithNodeEpoch("ep-sec"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	codexDrv := &mcpFakeDriver{
		name: "codex",
		caps: &domain.Capabilities{
			Harness:               "codex",
			Availability:          domain.HarnessReady,
			DefaultPermissionMode: "",
			PermissionModes:       []string{"read-only", "on-request", "auto", "never"},
			PermissionModeKinds: map[string]domain.PermissionModeKind{
				"read-only":  domain.PermissionModeKindReadOnly,
				"on-request": domain.PermissionModeKindWorkspaceOnRequest,
				"auto":       domain.PermissionModeKindAutomatic,
				"never":      domain.PermissionModeKindUnrestricted,
			},
		},
	}
	agyDrv := &mcpFakeDriver{name: "agy", caps: &domain.Capabilities{
		Harness: "agy", Availability: domain.HarnessReady,
		DefaultPermissionMode: "auto",
		PermissionModes:       []string{"auto", domain.PermissionModeZavodAutoApprove},
		PermissionModeKinds: map[string]domain.PermissionModeKind{
			"auto":                                domain.PermissionModeKindAutomatic,
			domain.PermissionModeZavodAutoApprove: domain.PermissionModeKindZavodAutoApprove,
		},
	}}
	const piModel = "opencode-go/deepseek-v4.1-flash"
	piDrv := &mcpFakeDriver{
		name: "pi",
		caps: &domain.Capabilities{
			Harness:      "pi",
			Availability: domain.HarnessReady,
			Models:       []domain.ModelInfo{{ID: piModel}},
		},
	}
	eng, err := engine.New(engine.Config{
		DataDir:   dataDir,
		NodeName:  "Codex Sec",
		NodeRole:  domain.NodeRoleLocal,
		Store:     st,
		Workspace: workspace.New(dataDir),
		Drivers:   map[string]domain.HarnessDriver{"codex": codexDrv, "pi": piDrv, "agy": agyDrv},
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

	roCallerRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:          "Read-Only Caller",
		Harness:        "codex",
		PermissionMode: "read-only",
	})
	if err != nil {
		t.Fatal(err)
	}
	roBridge, err := zavodmcp.Listen(nil, st.GetSession)
	if err != nil {
		t.Fatal(err)
	}
	roBridge.SetRouter(srv.NodeRouter)
	roBridge.SetSubagentCoordinator(srv.Subagents)
	t.Cleanup(roBridge.Close)
	roClient := connectMCPClientForSession(t, ctx, roCallerRes.Session.WorkspaceDir, roBridge.Path)

	for _, mode := range []string{"full-access", "AUTO", "workspace-write", "on-request", "auto", "never"} {
		errMsg := callMCPError(t, ctx, roClient, "zavod_create_session", map[string]any{
			"harness":        "codex",
			"permissionMode": mode,
		})
		low := strings.ToLower(errMsg)
		if !strings.Contains(low, "forbidden") && !strings.Contains(low, "unsupported") && !strings.Contains(low, "permission") {
			t.Fatalf("read-only create mode=%q error = %q, want forbidden/unsupported", mode, errMsg)
		}
	}
	if piErr := callMCPError(t, ctx, roClient, "zavod_create_session", map[string]any{
		"harness": "pi",
	}); !strings.Contains(strings.ToLower(piErr), "forbidden") && !strings.Contains(strings.ToLower(piErr), "permission") {
		t.Fatalf("read-only -> pi error = %q, want forbidden", piErr)
	}
	for _, fakeMode := range []string{"read-only", "plan"} {
		if piErr := callMCPError(t, ctx, roClient, "zavod_create_session", map[string]any{
			"harness":        "pi",
			"permissionMode": fakeMode,
		}); !strings.Contains(strings.ToLower(piErr), "unsupported") && !strings.Contains(strings.ToLower(piErr), "forbidden") {
			t.Fatalf("read-only -> pi mode=%q error = %q, want unsupported/forbidden", fakeMode, piErr)
		}
	}
	var clampedResp struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
	}
	callMCPJSON(t, ctx, roClient, "zavod_create_session", map[string]any{
		"harness": "codex",
	}, &clampedResp)
	clampedSess, err := st.GetSession(ctx, clampedResp.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if clampedSess.PermissionMode != "read-only" {
		t.Fatalf("omitted permissionMode for read-only caller resolved to %q, want read-only", clampedSess.PermissionMode)
	}

	// 3b. Default out-of-the-box local Codex caller (empty PermissionMode + empty DefaultPermissionMode):
	//     same-node same-harness omitted permissionMode succeeds, while explicit non-read-only modes and pi are blocked.
	defaultCallerRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Default Codex Caller",
		Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	defaultClient := connectMCPClientForSession(t, ctx, defaultCallerRes.Session.WorkspaceDir, roBridge.Path)
	var sameDefaultResp struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
	}
	callMCPJSON(t, ctx, defaultClient, "zavod_create_session", map[string]any{
		"harness": "codex",
	}, &sameDefaultResp)
	if sameDefaultResp.Session.ID == "" {
		t.Fatal("expected local empty-default Codex caller to create local Codex session with omitted permissionMode")
	}
	for _, mode := range []string{"on-request", "auto", "never"} {
		if errMsg := callMCPError(t, ctx, defaultClient, "zavod_create_session", map[string]any{
			"harness":        "codex",
			"permissionMode": mode,
		}); !strings.Contains(strings.ToLower(errMsg), "forbidden") && !strings.Contains(strings.ToLower(errMsg), "permission") {
			t.Fatalf("empty-default caller -> codex %q error = %q, want forbidden", mode, errMsg)
		}
	}
	if errMsg := callMCPError(t, ctx, defaultClient, "zavod_create_session", map[string]any{
		"harness": "pi",
	}); !strings.Contains(strings.ToLower(errMsg), "forbidden") && !strings.Contains(strings.ToLower(errMsg), "permission") {
		t.Fatalf("empty-default caller -> pi error = %q, want forbidden", errMsg)
	}
	roBridge.SetRouter(&fakeRemoteRouter{
		SessionRouter: srv.NodeRouter,
		remoteNode: domain.NodeInfo{
			NodeID:                   "unprobed-remote",
			State:                    domain.NodeStateOnline,
			SupportsSubagentSessions: true,
			Capabilities: []domain.Capabilities{{
				Harness:      "codex",
				Availability: domain.HarnessUnverified,
			}},
		},
	})
	if errMsg := callMCPError(t, ctx, defaultClient, "zavod_create_session", map[string]any{
		"nodeId":  "unprobed-remote",
		"harness": "codex",
	}); !strings.Contains(strings.ToLower(errMsg), "forbidden") && !strings.Contains(strings.ToLower(errMsg), "permission") {
		t.Fatalf("empty-default caller -> unprobed remote codex error = %q, want forbidden", errMsg)
	}
	if errMsg := callMCPError(t, ctx, roClient, "zavod_create_session", map[string]any{
		"nodeId":         "unprobed-remote",
		"harness":        "codex",
		"permissionMode": "plan",
	}); !strings.Contains(strings.ToLower(errMsg), "unsupported") && !strings.Contains(strings.ToLower(errMsg), "forbidden") {
		t.Fatalf("read-only caller -> unprobed remote codex plan error = %q, want unsupported/forbidden", errMsg)
	}
	roBridge.SetRouter(srv.NodeRouter)

	// 3c. Restricted callers cannot delegate to unprompted Pi.
	onReqRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:          "On-Request Caller",
		Harness:        "codex",
		PermissionMode: "on-request",
	})
	if err != nil {
		t.Fatal(err)
	}
	onReqClient := connectMCPClientForSession(t, ctx, onReqRes.Session.WorkspaceDir, roBridge.Path)
	if errMsg := callMCPError(t, ctx, onReqClient, "zavod_create_session", map[string]any{
		"harness": "pi",
	}); !strings.Contains(strings.ToLower(errMsg), "forbidden") && !strings.Contains(strings.ToLower(errMsg), "permission") {
		t.Fatalf("on-request caller -> pi error = %q, want forbidden", errMsg)
	}
	if errMsg := callMCPError(t, ctx, onReqClient, "zavod_create_session", map[string]any{
		"harness": "missing-harness",
	}); !strings.Contains(strings.ToLower(errMsg), "not available") {
		t.Fatalf("missing harness error = %q, want not available", errMsg)
	}

	implicit, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "agy"})
	if err != nil {
		t.Fatal(err)
	}
	implicitClient := connectMCPClientForSession(t, ctx, implicit.Session.WorkspaceDir, roBridge.Path)
	for _, restricted := range []*mcp.ClientSession{roClient, defaultClient, onReqClient, implicitClient} {
		if msg := callMCPError(t, ctx, restricted, "zavod_create_session", map[string]any{
			"harness": "pi", "kind": "subagent",
		}); !strings.Contains(msg, "forbidden") {
			t.Fatalf("restricted caller -> Pi subagent error = %q", msg)
		}
	}

	// Automatic callers can delegate only to a ready Pi subagent.
	for _, tc := range []struct{ harness, mode string }{
		{"agy", "auto"}, {"agy", domain.PermissionModeZavodAutoApprove}, {"codex", "auto"},
	} {
		t.Run(tc.harness+"/"+tc.mode, func(t *testing.T) {
			parent, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: tc.harness, PermissionMode: tc.mode})
			if err != nil {
				t.Fatal(err)
			}
			c := connectMCPClientForSession(t, ctx, parent.Session.WorkspaceDir, roBridge.Path)
			args := map[string]any{"harness": "pi", "kind": "subagent", "modelId": piModel}
			var resp struct {
				Session struct{ ID string }
			}
			callMCPJSON(t, ctx, c, "zavod_create_session", args, &resp)
			child, err := st.GetSession(ctx, resp.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			if child.Kind != domain.SessionKindSubagent || child.Harness != "pi" || child.PermissionMode != "" || child.ModelID != piModel {
				t.Fatalf("unexpected child: %s %s %q %q", child.Kind, child.Harness, child.PermissionMode, child.ModelID)
			}
			if msg := callMCPError(t, ctx, c, "zavod_create_session", map[string]any{
				"harness": "pi", "kind": "subagent", "permissionMode": "auto",
			}); !strings.Contains(msg, "unsupported permissionMode") {
				t.Fatalf("explicit mode error = %q", msg)
			}
			roBridge.SetRouter(&fakeRemoteRouter{SessionRouter: srv.NodeRouter, remoteNode: domain.NodeInfo{
				NodeID: "remote", State: domain.NodeStateOnline, SupportsSubagentSessions: true,
				Capabilities: []domain.Capabilities{
					{Harness: "pi", Availability: domain.HarnessUnverified},
					{Harness: "other", Availability: domain.HarnessReady},
				},
			}})
			defer roBridge.SetRouter(srv.NodeRouter)
			for _, denied := range []map[string]any{
				{"harness": "pi", "kind": "standard"},
				{"harness": "pi", "kind": "subagent", "nodeId": "remote"},
				{"harness": "other", "kind": "subagent", "nodeId": "remote"},
			} {
				if msg := callMCPError(t, ctx, c, "zavod_create_session", denied); !strings.Contains(msg, "forbidden") {
					t.Fatalf("expected forbidden for %v, got %q", denied, msg)
				}
			}
		})
	}

	neverRes, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:          "Unrestricted Caller",
		Harness:        "codex",
		PermissionMode: "never",
	})
	if err != nil {
		t.Fatal(err)
	}
	neverClient := connectMCPClientForSession(t, ctx, neverRes.Session.WorkspaceDir, roBridge.Path)
	var piFromNever struct {
		Session struct {
			ID           string `json:"id"`
			WorkspaceDir string `json:"workspaceDir"`
		} `json:"session"`
	}
	callMCPJSON(t, ctx, neverClient, "zavod_create_session", map[string]any{
		"harness": "pi",
	}, &piFromNever)
	piClient := connectMCPClientForSession(t, ctx, piFromNever.Session.WorkspaceDir, roBridge.Path)
	var piFromPi struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
	}
	callMCPJSON(t, ctx, piClient, "zavod_create_session", map[string]any{
		"harness": "pi",
	}, &piFromPi)
	if piFromPi.Session.ID == "" {
		t.Fatal("expected pi -> pi creation to succeed")
	}

	// 4. A subagent session cannot escape lineage/depth via kind="standard".
	var subResp struct {
		Session struct {
			ID           string `json:"id"`
			WorkspaceDir string `json:"workspaceDir"`
		} `json:"session"`
	}
	callMCPJSON(t, ctx, client, "zavod_create_session", map[string]any{
		"kind":    "subagent",
		"harness": "codex",
	}, &subResp)

	subClient := connectMCPClientForSession(t, ctx, subResp.Session.WorkspaceDir, bridge.Path)
	stdErr := callMCPError(t, ctx, subClient, "zavod_create_session", map[string]any{
		"kind":    "standard",
		"harness": "codex",
	})
	if !strings.Contains(strings.ToLower(stdErr), "subagent") && !strings.Contains(strings.ToLower(stdErr), "forbidden") {
		t.Fatalf("subagent creating standard session error = %q, want forbidden", stdErr)
	}
}
