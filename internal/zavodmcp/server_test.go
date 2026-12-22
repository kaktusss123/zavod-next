package zavodmcp_test

import (
	"context"
	"os"
	"path/filepath"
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
	if !strings.Contains(guide, "zavod_visualize") ||
		!strings.Contains(guide, "--primary") ||
		!strings.Contains(guide, "--font-mono") ||
		!strings.Contains(guide, "--focus-ring") ||
		!strings.Contains(guide, "0.85rem") ||
		!strings.Contains(guide, dir) {
		t.Fatalf("missing visual instructions or sessionDir: %s", guide)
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

	draftDir := filepath.Join(dir, "drafts")
	if err := os.MkdirAll(draftDir, 0700); err != nil {
		t.Fatal(err)
	}
	draftPath := filepath.Join(draftDir, "proto.html")
	const fileHTML = "<section>Prototype from file</section>"
	if err := os.WriteFile(draftPath, []byte(fileHTML), 0600); err != nil {
		t.Fatal(err)
	}
	fileMarker := call("zavod_visualize", map[string]any{"title": "Прототип", "file": "drafts/proto.html", "mode": "wide"})
	fileMatch := regexp.MustCompile(`^!\[Прототип\]\((zavod-viz:[0-9a-f]{64})\?wide\)$`).FindStringSubmatch(fileMarker)
	if len(fileMatch) != 2 {
		t.Fatalf("bad file reference: %s", fileMarker)
	}
	absMarker := call("zavod_visualize", map[string]any{"title": "Прототип", "file": draftPath})
	if absMarker != "![Прототип]("+fileMatch[1]+")" {
		t.Fatalf("abs file marker = %q, want %q", absMarker, "![Прототип]("+fileMatch[1]+")")
	}
	if err := os.WriteFile(draftPath, []byte("<div>mutated</div>"), 0600); err != nil {
		t.Fatal(err)
	}
	snap, err := ins.ReadVisualization(ctx, domain.Session{WorkspaceDir: dir}, fileMatch[1])
	if err != nil || snap.Content != fileHTML {
		t.Fatalf("file snapshot: %+v %v", snap, err)
	}

	outside := filepath.Join(t.TempDir(), "escape.html")
	if err := os.WriteFile(outside, []byte("<b>nope</b>"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "uploads", "att.html"), []byte("<b>upload</b>"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.html")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("uploads/att.html", filepath.Join(dir, "rel-upload.html")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("drafts/proto.html", filepath.Join(dir, "rel-draft.html")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("<b>txt</b>"), 0600); err != nil {
		t.Fatal(err)
	}

	for _, args := range []map[string]any{
		{"title": "Hidden](link)", "html": html},
		{"title": "One\nTwo", "html": html},
		{"title": "x"},
		{"title": "x", "html": ""},
		{"title": "x", "file": ""},
		{"title": "x", "html": html, "file": "drafts/proto.html"},
		{"title": "x", "html": " ", "file": "drafts/proto.html"},
		{"title": "x", "html": html, "sessionDir": "/other"},
		{"title": "x", "html": html, "mode": "invalid"},
		{"title": "x", "path": "elsewhere"},
		{"title": "x", "file": outside},
		{"title": "x", "file": "../escape.html"},
		{"title": "x", "file": "uploads/att.html"},
		{"title": "x", "file": "link.html"},
		{"title": "x", "file": "rel-upload.html"},
		{"title": "x", "file": "rel-draft.html"},
		{"title": "x", "file": "missing.html"},
		{"title": "x", "file": "notes.txt"},
	} {
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "zavod_visualize", Arguments: args})
		if err == nil && !result.IsError {
			t.Errorf("accepted invalid input %v", args)
		}
		if result != nil && len(result.Content) == 1 {
			if txt, ok := result.Content[0].(*mcp.TextContent); ok && strings.Contains(txt.Text, "nope") {
				t.Errorf("leaked external file content for %v: %s", args, txt.Text)
			}
		}
	}
	missingRes, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "zavod_visualize", Arguments: map[string]any{"title": "x", "file": "missing.html"}})
	if err != nil || !missingRes.IsError || len(missingRes.Content) != 1 || !strings.Contains(missingRes.Content[0].(*mcp.TextContent).Text, dir) {
		t.Fatalf("missing file error should name sessionDir %q: %+v %v", dir, missingRes, err)
	}
	forbiddenRes, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "zavod_visualize", Arguments: map[string]any{"title": "x", "file": outside}})
	if err != nil || !forbiddenRes.IsError || len(forbiddenRes.Content) != 1 || !strings.Contains(forbiddenRes.Content[0].(*mcp.TextContent).Text, dir) {
		t.Fatalf("forbidden file error should name sessionDir %q: %+v %v", dir, forbiddenRes, err)
	}
}
