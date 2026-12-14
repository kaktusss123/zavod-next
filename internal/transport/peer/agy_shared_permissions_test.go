package peer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/agy"
	httpapi "github.com/kaktusss123/zavod-next/internal/transport/http"
)

func TestAgySharedPermissionsHTTPAndPeer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	a := newBidirTestNode(t, "node-a", "Node A", domain.NodeRoleHub)
	b := newBidirTestNode(t, "node-b", "Node B", domain.NodeRoleNode, agy.New(agy.Config{
		Models: []domain.ModelInfo{{ID: "fake", DisplayName: "Fake"}},
	}))
	_, token, err := a.authSvc.CreatePeerInvite(ctx, "Node B", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, cred, err := a.authSvc.JoinPeer(ctx, token, "node-b", "Node B")
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(ClientConfig{
		HubURL: a.server.URL, Credential: cred, Engine: b.engine, Hub: b.hub,
		BaseBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = client.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	if err := client.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	waitForPeerState(t, a.hub, "node-b", true)
	waitForPeerState(t, b.hub, "node-a", true)

	router := func(n *bidirTestNode) http.Handler {
		t.Helper()
		srv, err := httpapi.NewServer(httpapi.ServerConfig{Engine: n.engine, Peers: n.hub})
		if err != nil {
			t.Fatal(err)
		}
		r := chi.NewRouter()
		httpapi.MountOpenAPI(r, srv)
		return r
	}
	hub, local := router(a), router(b)
	call := func(r http.Handler, path, body string, status int) string {
		t.Helper()
		method := http.MethodGet
		if body != "" {
			method = http.MethodPut
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s = %d want %d: %s", method, path, rec.Code, status, rec.Body.String())
		}
		return rec.Body.String()
	}
	if nodes := call(hub, "/api/nodes", "", 200); !strings.Contains(nodes, `"supportsAgySharedPermissions":true`) {
		t.Fatalf("missing capability: %s", nodes)
	}
	const path = "/api/nodes/node-b/agy/shared-permissions"
	var initial domain.AgySharedPermissions
	if err := json.Unmarshal([]byte(call(hub, path, "", 200)), &initial); err != nil || initial.Version == "" || initial.Allow == nil {
		t.Fatalf("empty profile: %+v, %v", initial, err)
	}
	body := fmt.Sprintf(`{"expectedVersion":%q,"allow":["command(git status)"],"deny":[],"ask":[]}`, initial.Version)
	call(hub, path, strings.ReplaceAll(body, `"ask":[]`, `"ask":null`), 400)
	call(local, path, strings.ReplaceAll(body, `"ask":[]`, `"ask":[],"ask":[]`), 400)
	call(hub, path, body+"{}", 400)
	call(hub, path, strings.Repeat("x", 256*1024+1), 413)
	saved := call(hub, path, body, 200)
	call(hub, path, body, 409)
	if got := call(local, path, "", 200); got != saved || !strings.Contains(got, "command(git status)") {
		t.Fatalf("local = %s, peer = %s", got, saved)
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "config", "config.json")); err != nil {
		t.Fatal(err)
	}
	var current domain.AgySharedPermissions
	if err := json.Unmarshal([]byte(saved), &current); err != nil {
		t.Fatal(err)
	}
	remove := fmt.Sprintf(`{"expectedVersion":%q,"allow":[],"deny":[],"ask":[]}`, current.Version)
	if got := call(local, path, remove, 200); got != call(hub, path, "", 200) || strings.Contains(got, "command(git status)") {
		t.Fatalf("deleted rule leaked: %s", got)
	}
	if settings, err := b.engine.GetNodeSettings(ctx); err != nil || settings.Version != 0 {
		t.Fatalf("Shared writes changed persisted node settings: %+v, %v", settings, err)
	}
	call(hub, "/api/nodes/local/agy/shared-permissions", "", 400)
	call(hub, "/api/nodes/offline/agy/shared-permissions", body, 503)
	if _, err := b.hub.UpdateAgySharedPermissions(ctx, "node-a", domain.UpdateAgySharedPermissionsRequest{}); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("unsupported peer update: %v", err)
	}
}
