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

	// 2. Spawn local subagent with initial prompt -> inherits caller project by default, auto-wakes parent!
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
			Kind            string `json:"kind"`
			ParentNodeID    string `json:"parentNodeId"`
			ParentSessionID string `json:"parentSessionId"`
			SubagentDepth   int    `json:"subagentDepth"`
		} `json:"session"`
		Projects []domain.ProjectRef `json:"projects"`
	}
	callMCPJSON(t, ctx, client, "zavod_get_session", map[string]any{
		"sessionId": createResp.Session.ID,
	}, &getResp)
	if getResp.Session.Kind != "subagent" || getResp.Session.ParentSessionID != caller.ID || getResp.Session.SubagentDepth != 1 {
		t.Fatalf("zavod_get_session subagent meta = %+v", getResp.Session)
	}
	if len(getResp.Projects) != 1 || getResp.Projects[0].CanonicalPath == "" {
		t.Fatalf("expected subagent to inherit 1 project locally, got %+v", getResp.Projects)
	}

	// Verify parent receives automatic wake message from subagent completion!
	deadline := time.Now().Add(3 * time.Second)
	woke1 := false
	for time.Now().Before(deadline) {
		page, err := node.engine.ReadSessionMessages(ctx, caller.ID, domain.ReadSessionMessagesOpts{Tail: 10})
		if err == nil {
			for _, m := range page.Messages {
				if m.Role == "user" && strings.Contains(m.Text, "echo:inspect repo") {
					woke1 = true
					break
				}
			}
		}
		if woke1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !woke1 {
		t.Fatal("parent session did not receive automatic wake after subagent initial turn completed")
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
		Projects []domain.ProjectRef `json:"projects"`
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
