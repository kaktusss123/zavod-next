package zavodmcp_test

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/workspace"
	"github.com/kaktusss123/zavod-next/internal/zavodmcp"
)

func TestInlineVisualTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ins := workspace.New(t.TempDir())
	dir, err := ins.EnsureSessionDir("one")
	if err != nil {
		t.Fatal(err)
	}
	a, b := mcp.NewInMemoryTransports()
	server, err := zavodmcp.NewServer(dir).Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	tools, err := client.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 2 {
		t.Fatalf("tools: %v %v", tools, err)
	}
	call := func(name string, args map[string]any) string {
		t.Helper()
		r, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || r.IsError || len(r.Content) != 1 {
			t.Fatalf("%s: %+v %v", name, r, err)
		}
		return r.Content[0].(*mcp.TextContent).Text
	}
	guide := call("zavod_visualize_guide", map[string]any{})
	if !strings.Contains(guide, "zavod_visualize") || !strings.Contains(guide, "--primary") {
		t.Fatal("missing visual instructions")
	}
	const html = "<button>Compare</button>"
	marker := call("zavod_visualize", map[string]any{"title": "Сравнение", "html": html, "mode": "wide"})
	match := regexp.MustCompile(`^!\[Сравнение\]\((zavod-viz:[0-9a-f]{64})\?wide\)$`).FindStringSubmatch(marker)
	if len(match) != 2 {
		t.Fatalf("bad reference: %s", marker)
	}
	file, err := ins.ReadVisualization(ctx, domain.Session{WorkspaceDir: dir}, match[1])
	if err != nil || file.Content != html {
		t.Fatalf("snapshot: %+v %v", file, err)
	}
	for _, args := range []map[string]any{
		{"title": "Hidden](link)", "html": html}, {"title": "One\nTwo", "html": html}, {"title": "x", "html": ""}, {"title": "x", "html": html, "sessionDir": "/other"}, {"title": "x", "html": html, "mode": "invalid"}, {"title": "x", "path": "elsewhere"},
	} {
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "zavod_visualize", Arguments: args})
		if err == nil && !result.IsError {
			t.Errorf("accepted invalid input %v", args)
		}
	}
}
