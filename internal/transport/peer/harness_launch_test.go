package peer

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

type peerConfigurableDriver struct {
	bidirFakeDriver
	defaultBinary string

	mu           sync.Mutex
	applied      []domain.HarnessLaunchSpec
	availability string
}

func (d *peerConfigurableDriver) DefaultBinary() string { return d.defaultBinary }
func (d *peerConfigurableDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	spec, _ := d.latestSpec()
	models := []domain.ModelInfo{{ID: "default-model", DisplayName: "Default"}}
	if spec.Env["HTTPS_PROXY"] != "" {
		models = []domain.ModelInfo{{ID: "proxy-model-v2", DisplayName: "Proxy Model V2"}}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return domain.Capabilities{
		Availability: d.availability,
		Harness:      d.Name(),
		Models:       models,
	}, nil
}
func (d *peerConfigurableDriver) ApplyLaunchSpec(spec domain.HarnessLaunchSpec) {
	d.mu.Lock()
	d.applied = append(d.applied, spec.Clone())
	d.mu.Unlock()
}
func (d *peerConfigurableDriver) latestSpec() (domain.HarnessLaunchSpec, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.applied) == 0 {
		return domain.HarnessLaunchSpec{}, 0
	}
	return d.applied[len(d.applied)-1].Clone(), len(d.applied)
}

type engineWithoutHarnessLaunch struct {
	domain.EngineService
}

func TestPeerHarnessLaunchConfig_LiveTunnelRoundtrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	hubNode := newBidirTestNode(t, "hub-node", "Hub", domain.NodeRoleHub)

	// Remote node with DataDir and configurable drivers.
	remoteDataDir := t.TempDir()
	remoteStore, err := store.OpenSeeded(ctx, filepath.Join(remoteDataDir, "zavod.sqlite"), store.WithNodeID("remote-node"))
	if err != nil {
		t.Fatalf("open remote store: %v", err)
	}
	t.Cleanup(func() { _ = remoteStore.Close() })

	agyDrv := &peerConfigurableDriver{bidirFakeDriver: bidirFakeDriver{name: "agy"}, defaultBinary: "/opt/agy"}
	codexDrv := &peerConfigurableDriver{bidirFakeDriver: bidirFakeDriver{name: "codex"}, defaultBinary: "codex", availability: domain.HarnessAuthRequired}
	remoteEng, err := engine.New(engine.Config{
		DataDir:  remoteDataDir,
		Store:    remoteStore,
		NodeName: "Remote",
		NodeRole: domain.NodeRoleNode,
		Drivers: map[string]domain.HarnessDriver{
			"agy":   agyDrv,
			"codex": codexDrv,
		},
	})
	if err != nil {
		t.Fatalf("new remote engine: %v", err)
	}
	if err := remoteEng.Start(ctx); err != nil {
		t.Fatalf("start remote engine: %v", err)
	}
	t.Cleanup(func() { _ = remoteEng.Shutdown(context.Background()) })

	_, token, err := hubNode.authSvc.CreatePeerInvite(ctx, "Remote", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, cred, err := hubNode.authSvc.JoinPeer(ctx, token, "remote-node", "Remote")
	if err != nil {
		t.Fatal(err)
	}

	clientCtx, cancelClient := context.WithCancel(ctx)
	client, err := NewClient(ClientConfig{
		HubURL:      hubNode.server.URL,
		Credential:  cred,
		Engine:      remoteEng,
		BaseBackoff: 20 * time.Millisecond,
		MaxBackoff:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = client.Run(clientCtx) }()
	t.Cleanup(func() { cancelClient(); <-done })

	if err := client.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	waitForPeerState(t, hubNode.hub, "remote-node", true)

	// Signing in outside Zavod does not reconnect the tunnel.
	codexDrv.mu.Lock()
	codexDrv.availability = domain.HarnessReady
	codexDrv.mu.Unlock()
	nodes, err := hubNode.hub.ListPeerCatalogs(ctx)
	if err != nil || len(nodes) != 1 || !slices.ContainsFunc(nodes[0].Capabilities, func(c domain.Capabilities) bool {
		return c.Harness == "codex" && c.Availability == domain.HarnessReady
	}) {
		t.Fatalf("stale peer availability: %+v %v", nodes, err)
	}

	// Offline peer returns ErrNodeOffline.
	if _, err := hubNode.hub.GetHarnessLaunchConfig(ctx, "offline-node"); !errors.Is(err, domain.ErrNodeOffline) {
		t.Fatalf("offline GET err = %v, want ErrNodeOffline", err)
	}

	// GET initial defaults over peer tunnel.
	initial, err := hubNode.hub.GetHarnessLaunchConfig(ctx, "remote-node")
	if err != nil {
		t.Fatalf("GetHarnessLaunchConfig: %v", err)
	}
	if len(initial.Harnesses) != 2 ||
		initial.Harnesses[0].Harness != "agy" ||
		initial.Harnesses[0].DefaultBinary != "/opt/agy" ||
		initial.Harnesses[0].Command == nil ||
		initial.Harnesses[0].Env == nil {
		t.Fatalf("unexpected initial remote config: %+v", initial)
	}

	// PUT wrapper command + env overrides over peer tunnel.
	updated, err := hubNode.hub.SetHarnessLaunchConfig(ctx, "remote-node", domain.NodeHarnessLaunchConfig{
		Harnesses: map[string]domain.HarnessLaunchSpec{
			"agy": {
				Command: []string{"proxychains4", "-q", "agy"},
				Env:     map[string]string{"HTTPS_PROXY": "http://127.0.0.1:8080"},
			},
		},
	})
	if err != nil {
		t.Fatalf("SetHarnessLaunchConfig: %v", err)
	}
	if !slices.Equal(updated.Harnesses[0].Command, []string{"proxychains4", "-q", "agy"}) ||
		updated.Harnesses[0].Env["HTTPS_PROXY"] != "http://127.0.0.1:8080" {
		t.Fatalf("unexpected updated remote config: %+v", updated)
	}

	// Verify live driver on remote node received the spec and disk file exists with 0600.
	if spec, count := agyDrv.latestSpec(); count != 1 || !slices.Equal(spec.Command, []string{"proxychains4", "-q", "agy"}) {
		t.Fatalf("remote agy driver applied = (%+v, %d)", spec, count)
	}
	fi, err := os.Stat(filepath.Join(remoteDataDir, "harnesses.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("remote harnesses.json stat = (%v, %v), want 0600", fi, err)
	}

	// Verify Hub refreshed remote peer Capabilities via MethodNodeInfo so ListPeerNodes
	// immediately reflects models discovered through the newly configured proxy.
	peerNodes, err := hubNode.hub.ListPeerNodes(ctx)
	if err != nil {
		t.Fatalf("ListPeerNodes after PUT: %v", err)
	}
	var foundProxyModel bool
	for _, n := range peerNodes {
		if n.NodeID != "remote-node" {
			continue
		}
		for _, cap := range n.Capabilities {
			if cap.Harness == "agy" && len(cap.Models) == 1 && cap.Models[0].ID == "proxy-model-v2" {
				foundProxyModel = true
			}
		}
	}
	if !foundProxyModel {
		t.Fatalf("ListPeerNodes did not refresh remote capabilities after SetHarnessLaunchConfig: %+v", peerNodes)
	}

	// Subsequent GET reflects the persisted remote config.
	fetched, err := hubNode.hub.GetHarnessLaunchConfig(ctx, "remote-node")
	if err != nil {
		t.Fatalf("GetHarnessLaunchConfig after PUT: %v", err)
	}
	if !slices.Equal(fetched.Harnesses[0].Command, []string{"proxychains4", "-q", "agy"}) {
		t.Fatalf("fetched remote config = %+v", fetched)
	}

	// Invalid harness on remote node returns ErrBadRequest.
	if _, err := hubNode.hub.SetHarnessLaunchConfig(ctx, "remote-node", domain.NodeHarnessLaunchConfig{
		Harnesses: map[string]domain.HarnessLaunchSpec{
			"unknown": {Command: []string{"unknown"}},
		},
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("unknown harness err = %v, want ErrBadRequest", err)
	}

	// Reset to empty over peer tunnel clears remote driver.
	cleared, err := hubNode.hub.SetHarnessLaunchConfig(ctx, "remote-node", domain.NodeHarnessLaunchConfig{})
	if err != nil {
		t.Fatalf("SetHarnessLaunchConfig reset: %v", err)
	}
	if len(cleared.Harnesses[0].Command) != 0 || len(cleared.Harnesses[0].Env) != 0 {
		t.Fatalf("cleared remote config = %+v, want empty", cleared)
	}
	if spec, count := agyDrv.latestSpec(); count != 2 || !spec.IsEmpty() {
		t.Fatalf("remote agy driver after reset = (%+v, %d), want empty", spec, count)
	}
}

func TestPeerHarnessLaunchConfig_UnsupportedAndOlderPeerErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	t.Run("remote engine without HarnessLaunchConfigService returns ErrBadRequest", func(t *testing.T) {
		hubNode := newBidirTestNode(t, "hub-unsup", "Hub", domain.NodeRoleHub)

		remoteStore, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "zavod.sqlite"), store.WithNodeID("unsup-node"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = remoteStore.Close() })
		remoteEng, err := engine.New(engine.Config{Store: remoteStore, NodeName: "Unsup", NodeRole: domain.NodeRoleNode})
		if err != nil {
			t.Fatal(err)
		}
		if err := remoteEng.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = remoteEng.Shutdown(context.Background()) })

		_, token, err := hubNode.authSvc.CreatePeerInvite(ctx, "Unsup", 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		_, cred, err := hubNode.authSvc.JoinPeer(ctx, token, "unsup-node", "Unsup")
		if err != nil {
			t.Fatal(err)
		}

		clientCtx, cancelClient := context.WithCancel(ctx)
		client, err := NewClient(ClientConfig{
			HubURL:      hubNode.server.URL,
			Credential:  cred,
			Engine:      &engineWithoutHarnessLaunch{EngineService: remoteEng},
			BaseBackoff: 20 * time.Millisecond,
			MaxBackoff:  100 * time.Millisecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); _ = client.Run(clientCtx) }()
		t.Cleanup(func() { cancelClient(); <-done })

		if err := client.WaitConnected(ctx); err != nil {
			t.Fatal(err)
		}
		waitForPeerState(t, hubNode.hub, "unsup-node", true)

		if _, err := hubNode.hub.GetHarnessLaunchConfig(ctx, "unsup-node"); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("GET unsupported engine err = %v, want ErrBadRequest", err)
		}
		if _, err := hubNode.hub.SetHarnessLaunchConfig(ctx, "unsup-node", domain.NodeHarnessLaunchConfig{}); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("SET unsupported engine err = %v, want ErrBadRequest", err)
		}
	})

	t.Run("older peer unknown method and invalid response payload", func(t *testing.T) {
		hub, conn := dialRawPeerWithOpts(t, ctx, "legacy-peer", rawPeerOpts{})

		// Older peer responds with unknown method bad_request error.
		errCh := make(chan error, 1)
		go func() {
			_, err := hub.GetHarnessLaunchConfig(ctx, "legacy-peer")
			errCh <- err
		}()
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var reqEnv Envelope
		if err := json.Unmarshal(raw, &reqEnv); err != nil {
			t.Fatal(err)
		}
		if reqEnv.Method != MethodGetHarnessLaunchConfig {
			t.Fatalf("method = %q, want %q", reqEnv.Method, MethodGetHarnessLaunchConfig)
		}
		writeTextEnvelope(t, ctx, conn, Envelope{
			Type: FrameRPCResponse,
			ID:   reqEnv.ID,
			Error: &RPCError{
				Code:    "bad_request",
				Message: `bad request: unknown peer method "get_harness_launch_config"`,
			},
		}, nil)
		if err := <-errCh; !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("older peer err = %v, want ErrBadRequest", err)
		}

		// Peer returning {} without harnesses field -> ErrPeerUncertain.
		go func() {
			_, err := hub.SetHarnessLaunchConfig(ctx, "legacy-peer", domain.NodeHarnessLaunchConfig{})
			errCh <- err
		}()
		_, raw, err = conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &reqEnv); err != nil {
			t.Fatal(err)
		}
		if reqEnv.Method != MethodSetHarnessLaunchConfig {
			t.Fatalf("method = %q, want %q", reqEnv.Method, MethodSetHarnessLaunchConfig)
		}
		writeTextEnvelope(t, ctx, conn, Envelope{
			Type:    FrameRPCResponse,
			ID:      reqEnv.ID,
			Payload: json.RawMessage(`{}`),
		}, nil)
		if err := <-errCh; !errors.Is(err, domain.ErrPeerUncertain) {
			t.Fatalf("invalid payload err = %v, want ErrPeerUncertain", err)
		}
	})
}
