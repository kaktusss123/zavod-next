package peer

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestDirectPeerRequiresHTTPSAndValidPin(t *testing.T) {
	for _, tc := range []struct{ address, pin string }{
		{"http://127.0.0.1:7420", strings.Repeat("a", 64)},
		{"https://127.0.0.1:7444", "incomplete"},
		{"https://127.0.0.1:7444", strings.Repeat("g", 64)},
	} {
		input := ConnectRequest{HubURL: tc.address, Pin: InvitationPin(tc.pin), Token: "test"}
		if _, err := JoinHub(t.Context(), t.TempDir(), nil, input, "local"); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("expected rejection before dial, got %v", err)
		}
	}
}

func TestRejectExplicitInvalidInvitationPin(t *testing.T) {
	for _, raw := range []string{`{"pin":""}`, `{"pin":null}`, `{"pin":"bad"}`} {
		var req ConnectRequest
		if err := json.Unmarshal([]byte(raw), &req); err == nil {
			t.Fatalf("accepted %s as a regular HTTPS invitation", raw)
		}
	}
}

func TestLatestPairingWinsAcrossCLIAndWeb(t *testing.T) {
	dir := t.TempDir()
	mgr := &OutboundManager{dataDir: dir}
	for _, tc := range []struct {
		web, cli int64
		want     string
	}{
		{0, 0, "web"}, {1, 2, "cli"}, {3, 2, "web"},
	} {
		err := saveOutboundPeersFile(dir, []OutboundPeerConfig{
			{HubNodeID: "hub", HubURL: "https://public.example", Credential: "web", PairedAt: tc.web},
			{HubNodeID: "other", HubURL: "https://other.example", Credential: "other"},
		})
		if err != nil {
			t.Fatal(err)
		}
		cli, err := json.Marshal(OutboundPeerConfig{
			HubNodeID: "hub", HubURL: "https://192.0.2.1:7444", Pin: strings.Repeat("a", 64), Credential: "cli", PairedAt: tc.cli,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, legacyPeerConfigFile), cli, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := mgr.loadPersistedConfigs()
		if err != nil || len(got) != 2 || got[0].Credential != tc.want || got[1].HubNodeID != "other" || (got[0].Pin != "") != (tc.want == "cli") {
			t.Fatalf("expected %s binding and unrelated peer: %v", tc.want, err)
		}
	}
}

func TestPeerNetworkPolicy(t *testing.T) {
	for _, base := range []string{"http://home.example", "http://192.0.2.1:7420", "http://[2001:db8::1]"} {
		if _, err := ValidateHubHTTPURL(base); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("accepted join URL %s: %v", base, err)
		}
		for _, endpoint := range []string{base, strings.Replace(base, "http:", "ws:", 1)} {
			if _, err := resolvePeerConnectURL(endpoint); !errors.Is(err, domain.ErrBadRequest) {
				t.Fatalf("accepted peer URL %s: %v", endpoint, err)
			}
		}
	}
	for base, want := range map[string]string{
		"https://home.example":  "wss://home.example/api/peer/connect",
		"wss://home.example":    "wss://home.example/api/peer/connect",
		"http://127.0.0.1:7420": "ws://127.0.0.1:7420/api/peer/connect",
		"ws://[::1]:7420":       "ws://[::1]:7420/api/peer/connect",
	} {
		got, err := resolvePeerConnectURL(base)
		if err != nil || got != want {
			t.Fatalf("resolvePeerConnectURL(%s) = %q, %v", base, got, err)
		}
	}
}

func TestInsecureSavedPeerRemainsOfflineAndRemovable(t *testing.T) {
	node := newBidirTestNode(t, "test-node", "Local", domain.NodeRoleLocal)
	if err := saveOutboundPeersFile(node.dataDir, []OutboundPeerConfig{
		{ID: "old", HubNodeID: "remote", HubURL: "http://old.example", Credential: "dummy"},
	}); err != nil {
		t.Fatal(err)
	}
	mgr, err := NewOutboundManager(OutboundManagerConfig{DataDir: node.dataDir, Engine: node.engine})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	if err := mgr.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	entries := mgr.List()
	if len(entries) != 1 || entries[0].Online || !strings.Contains(entries[0].LastError, "HTTPS") || mgr.snapshotEntries()[0].client != nil {
		t.Fatalf("expected disabled peer, got %+v", entries)
	}
	legacy := []byte(`{"hubNodeId":"remote","hubUrl":"https://new.example","credential":"new"}`)
	if err := os.WriteFile(filepath.Join(node.dataDir, legacyPeerConfigFile), legacy, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := mgr.loadPersistedConfigs()
	if err != nil || len(loaded) != 1 || loaded[0].HubURL != "https://new.example" {
		t.Fatalf("new HTTPS CLI join was ignored: %v", err)
	}
	if err := mgr.Disconnect(t.Context(), "old"); err != nil {
		t.Fatal(err)
	}
	if len(mgr.List()) != 0 {
		t.Fatal("disabled entry not removed")
	}
}

func TestPeerJoinAndWebSocketRejectRedirects(t *testing.T) {
	var redirected, attempts atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Add(1) }))
	defer target.Close()
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	node := newBidirTestNode(t, "test-node", "Local", domain.NodeRoleLocal)
	mgr, err := NewOutboundManager(OutboundManagerConfig{DataDir: node.dataDir, Engine: node.engine, HTTPClient: origin.Client()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	if _, err := mgr.Connect(t.Context(), origin.URL, "dummy", "test"); err == nil {
		t.Fatal("redirected join succeeded")
	}
	client, err := NewClient(ClientConfig{HubURL: origin.URL, Engine: node.engine, HTTPClient: origin.Client(), Credential: "dummy"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := client.DialOnce(t.Context()); err == nil {
		t.Fatal("redirected WebSocket succeeded")
	}
	if attempts.Load() != 2 || redirected.Load() != 0 {
		t.Fatalf("requests: %d attempts, %d redirected", attempts.Load(), redirected.Load())
	}
}
