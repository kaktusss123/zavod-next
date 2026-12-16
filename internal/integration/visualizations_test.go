package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func TestTwoNodePeerVisualization(t *testing.T) {
	hub, node, nodeID, _ := startPeerPayloadNodes(t)
	id := createPeerPayloadSession(t, node, "visual")
	other := createPeerPayloadSession(t, node, "unrelated")
	sess, err := node.store.GetSession(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	const html = "<style>button{color:var(--primary)}</style><button>Показать</button><script>void 0</script>"
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	proc := exec.CommandContext(ctx, bin, "mcp", "--session-dir", sess.WorkspaceDir)
	proc.Stderr = os.Stderr
	client, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: proc}, nil)
	if err != nil {
		t.Fatal(err)
	}
	call, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "zavod_visualize", Arguments: map[string]any{"title": "Chart", "html": html}})
	if err != nil || call.IsError || len(call.Content) != 1 {
		_ = client.Close()
		t.Fatalf("publish: %+v %v", call, err)
	}
	const fileHTML = "<div class=\"proto\">Assembled on disk</div>"
	draftPath := filepath.Join(sess.WorkspaceDir, "drafts", "proto.html")
	if err := os.MkdirAll(filepath.Dir(draftPath), 0700); err != nil {
		_ = client.Close()
		t.Fatal(err)
	}
	if err := os.WriteFile(draftPath, []byte(fileHTML), 0600); err != nil {
		_ = client.Close()
		t.Fatal(err)
	}
	fileCall, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "zavod_visualize", Arguments: map[string]any{"title": "Proto", "file": "drafts/proto.html", "mode": "wide"}})
	_ = client.Close()
	if err != nil || fileCall.IsError || len(fileCall.Content) != 1 {
		t.Fatalf("publish file: %+v %v", fileCall, err)
	}
	if err := os.Remove(draftPath); err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSuffix(strings.TrimPrefix(call.Content[0].(*mcp.TextContent).Text, "![Chart]("), ")")
	fileKey := strings.TrimSuffix(strings.TrimPrefix(fileCall.Content[0].(*mcp.TextContent).Text, "![Proto]("), "?wide)")
	get := func(sessionID, targetKey string) (int, []byte) {
		target := fmt.Sprintf("%s/api/nodes/%s/sessions/%s/file?path=%s", hub.baseURL, nodeID, sessionID, url.QueryEscape(targetKey))
		return httpJSON(t, http.MethodGet, target, "", nil)
	}
	status, raw := get(id, key)
	var result api.FileContent
	if err := json.Unmarshal(raw, &result); err != nil || status != http.StatusOK || result.Content == nil || *result.Content != html || result.Path != key || result.Truncated || result.Binary {
		t.Fatalf("read through hub: %d %s (%v)", status, raw, err)
	}
	status, raw = get(id, fileKey)
	var fileResult api.FileContent
	if err := json.Unmarshal(raw, &fileResult); err != nil || status != http.StatusOK || fileResult.Content == nil || *fileResult.Content != fileHTML || fileResult.Path != fileKey || fileResult.Truncated || fileResult.Binary {
		t.Fatalf("read file snapshot through hub: %d %s (%v)", status, raw, err)
	}
	if status, raw = get(other, key); status != http.StatusNotFound || strings.Contains(string(raw), "button") {
		t.Fatalf("cross-session read: %d %s", status, raw)
	}
	if status, raw = get(other, fileKey); status != http.StatusNotFound || strings.Contains(string(raw), "Assembled") {
		t.Fatalf("cross-session file snapshot read: %d %s", status, raw)
	}
	target := fmt.Sprintf("%s/api/nodes/%s/sessions/%s/file?path=%s&ref=HEAD", hub.baseURL, nodeID, id, url.QueryEscape(key))
	if status, raw = httpJSON(t, http.MethodGet, target, "", nil); status != http.StatusBadRequest {
		t.Fatalf("visualization with Git ref: %d %s", status, raw)
	}
}
