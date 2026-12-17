package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
	"github.com/kaktusss123/zavod-next/internal/zavodmcp"
)

func TestServeAttachesMCPBridgeRouterBeforeEngineStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	dataDir := t.TempDir()

	// Pre-seed one existing session on disk (simulating a session auto-resumed during eng.Start).
	ws := workspace.New(dataDir)
	sessDir, err := ws.EnsureSessionDir("preexisting-sess")
	if err != nil {
		t.Fatal(err)
	}
	seedStore, err := store.Open(ctx, filepath.Join(dataDir, sqliteDBFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seedStore.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID:    "preexisting-sess",
		Title:        "Auto-resumed session",
		Harness:      "codex",
		WorkspaceDir: sessDir,
	}); err != nil {
		_ = seedStore.Close()
		t.Fatal(err)
	}
	if err := seedStore.Close(); err != nil {
		t.Fatal(err)
	}

	hookErrCh := make(chan error, 1)
	hookRan := false
	ready := make(chan string, 1)
	done := make(chan error, 1)
	var stdout, stderr bytes.Buffer

	go func() {
		done <- serve(ctx, serveOptions{
			listen:   "127.0.0.1:0",
			dataDir:  dataDir,
			name:     "mcp-wiring-node",
			role:     domain.NodeRoleLocal,
			codexBin: "missing-codex",
			agyBin:   "missing-agy",
			piBin:    "missing-pi",
			beforeEngineStart: func(dir string) {
				hookRan = true
				probeCtx, probeCancel := context.WithTimeout(ctx, 5*time.Second)
				defer probeCancel()

				rt, rErr := loadRuntimeInfo(dir)
				if rErr != nil || rt == nil || rt.MCPSocket == "" {
					hookErrCh <- fmt.Errorf("runtime.json missing MCPSocket before eng.Start (rt=%+v): %w", rt, rErr)
					return
				}

				// Connect a real MCP SessionServer to the bridge BEFORE eng.Start(ctx) has executed.
				a, b := mcp.NewInMemoryTransports()
				srvConn, cErr := zavodmcp.SessionServer(probeCtx, sessDir, rt.MCPSocket).Connect(probeCtx, a, nil)
				if cErr != nil {
					hookErrCh <- cErr
					return
				}
				defer func() { _ = srvConn.Close() }()
				client, cErr := mcp.NewClient(&mcp.Implementation{Name: "boot-probe", Version: "1"}, nil).Connect(probeCtx, b, nil)
				if cErr != nil {
					hookErrCh <- cErr
					return
				}
				defer func() { _ = client.Close() }()

				tools, tErr := client.ListTools(probeCtx, nil)
				if tErr != nil {
					hookErrCh <- tErr
					return
				}
				names := make([]string, 0, len(tools.Tools))
				for _, tl := range tools.Tools {
					names = append(names, tl.Name)
				}
				if !slices.Contains(names, "zavod_list_sessions") || !slices.Contains(names, "zavod_list_nodes") {
					hookErrCh <- fmt.Errorf("session tools not registered before eng.Start: %v", names)
					return
				}

				res, callErr := client.CallTool(probeCtx, &mcp.CallToolParams{
					Name:      "zavod_list_sessions",
					Arguments: map[string]any{},
				})
				if callErr != nil || res.IsError || len(res.Content) != 1 {
					hookErrCh <- fmt.Errorf("zavod_list_sessions before eng.Start failed (res=%+v): %w", res, callErr)
					return
				}
				body := res.Content[0].(*mcp.TextContent).Text
				if !strings.Contains(body, "preexisting-sess") {
					hookErrCh <- fmt.Errorf("zavod_list_sessions before eng.Start missing preexisting-sess: %s", body)
					return
				}
				hookErrCh <- nil
			},
		}, &stdout, &stderr, func(addr string) {
			ready <- addr
		})
	}()

	var addr string
	select {
	case addr = <-ready:
	case err := <-done:
		t.Fatalf("serve exited before ready: %v (stderr=%s)", err, stderr.String())
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for serve ready")
	}

	if !hookRan {
		t.Fatal("beforeEngineStart hook did not run")
	}
	if err := <-hookErrCh; err != nil {
		t.Fatalf("pre-eng.Start MCP bridge check failed: %v", err)
	}

	// Verify HTTP /api/nodes advertises supportsSessionReadApi and GET /api/nodes/local/sessions works.
	nodesResp, err := http.Get("http://" + addr + "/api/nodes")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = nodesResp.Body.Close() }()
	var nodes api.ListNodesResponse
	if err := json.NewDecoder(nodesResp.Body).Decode(&nodes); err != nil {
		t.Fatal(err)
	}
	if len(nodes.Nodes) != 1 || nodes.Nodes[0].SupportsSessionReadApi == nil || !*nodes.Nodes[0].SupportsSessionReadApi {
		t.Fatalf("GET /api/nodes = %+v, want SupportsSessionReadApi=true", nodes.Nodes)
	}

	sessResp, err := http.Get("http://" + addr + "/api/nodes/local/sessions")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sessResp.Body.Close() }()
	if sessResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/nodes/local/sessions status = %d, want 200", sessResp.StatusCode)
	}
	var list api.ListSessionsResponse
	if err := json.NewDecoder(sessResp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	if len(list.Sessions) != 1 || list.Sessions[0].Id != "preexisting-sess" {
		t.Fatalf("GET /api/nodes/local/sessions = %+v, want [preexisting-sess]", list.Sessions)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve shutdown error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for serve shutdown")
	}
}
