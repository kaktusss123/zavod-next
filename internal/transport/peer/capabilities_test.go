package peer

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

type peerLiveCapsDriver struct {
	bidirFakeDriver

	mu           sync.Mutex
	caps         domain.Capabilities
	refreshed    domain.Capabilities
	observer     func()
	refreshCalls atomic.Int32
}

var _ domain.LiveCapabilitiesDriver = (*peerLiveCapsDriver)(nil)

func (d *peerLiveCapsDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.caps, nil
}

func (d *peerLiveCapsDriver) RefreshCapabilities(context.Context) (domain.Capabilities, error) {
	d.refreshCalls.Add(1)
	d.mu.Lock()
	if d.refreshed.Harness != "" {
		d.caps = d.refreshed
	}
	out := d.caps
	d.mu.Unlock()
	return out, nil
}

func (d *peerLiveCapsDriver) SetCapabilitiesObserver(fn func()) {
	d.mu.Lock()
	d.observer = fn
	d.mu.Unlock()
}

func (d *peerLiveCapsDriver) Close() {}

func (d *peerLiveCapsDriver) updateAndNotify(next domain.Capabilities) {
	d.mu.Lock()
	d.caps = next
	obs := d.observer
	d.mu.Unlock()
	if obs != nil {
		obs()
	}
}

func TestPeerNodeCapabilitiesPushAndListCatalogsPersistence(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	hubNode := newBidirTestNode(t, "hub-cap", "Hub", domain.NodeRoleHub)

	remoteStore, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "remote.sqlite"), store.WithNodeID("remote-cap"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = remoteStore.Close() })

	codexDrv := &peerLiveCapsDriver{
		bidirFakeDriver: bidirFakeDriver{name: "codex"},
		caps: domain.Capabilities{
			Harness:      "codex",
			Availability: domain.HarnessUnavailable,
		},
		refreshed: domain.Capabilities{
			Harness:         "codex",
			Availability:    domain.HarnessReady,
			Models:          []domain.ModelInfo{{ID: "gpt-refreshed", DisplayName: "GPT Refreshed"}},
			PermissionModes: []string{"read-only", "on-request", "auto", "never"},
		},
	}

	remoteEng, err := engine.New(engine.Config{
		Store:    remoteStore,
		NodeName: "Remote Cap",
		NodeRole: domain.NodeRoleNode,
		Drivers:  map[string]domain.HarnessDriver{"codex": codexDrv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := remoteEng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = remoteEng.Shutdown(context.Background()) })

	_, token, err := hubNode.authSvc.CreatePeerInvite(ctx, "Remote Cap", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, cred, err := hubNode.authSvc.JoinPeer(ctx, token, "remote-cap", "Remote Cap")
	if err != nil {
		t.Fatal(err)
	}

	hubEvents := make(chan HubEvent, 16)
	unsub := hubNode.hub.SubscribeHubEvents(func(ev HubEvent) {
		if ev.Type == HubEventNodeCapabilities {
			hubEvents <- ev
		}
	})
	defer unsub()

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
	waitForPeerState(t, hubNode.hub, "remote-cap", true)

	// Wait until remote responder subscribes to capabilities (inside startShellSub).
	waitUntilCap := func(cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("condition not met in time")
	}

	// 1. Live capability change on remote node pushes FrameNodeCapabilities -> Hub updates pc.info + h.lastInfo + broadcasts HubEventNodeCapabilities.
	// Retry notify briefly in case startShellSub goroutine hasn't finished registering yet.
	pushed := domain.Capabilities{
		Harness:         "codex",
		Availability:    domain.HarnessReady,
		Models:          []domain.ModelInfo{{ID: "gpt-live", DisplayName: "GPT Live"}},
		PermissionModes: []string{"read-only", "on-request"},
	}
	step1Ctx, stopStep1 := context.WithCancel(ctx)
	defer stopStep1()
	step1Done := make(chan struct{})
	go func() {
		defer close(step1Done)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		codexDrv.updateAndNotify(pushed)
		for {
			select {
			case <-step1Ctx.Done():
				return
			case <-ticker.C:
				codexDrv.updateAndNotify(pushed)
			}
		}
	}()

	select {
	case ev := <-hubEvents:
		if ev.NodeID != "remote-cap" || len(ev.Capabilities) != 1 || ev.Capabilities[0].Models[0].ID != "gpt-live" {
			t.Fatalf("unexpected HubEventNodeCapabilities: %+v", ev)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for HubEventNodeCapabilities")
	}
	stopStep1()
	<-step1Done

	// Hub's cached ListPeerNodes and lastInfo must already reflect pushed capabilities.
	listed, err := hubNode.hub.ListPeerNodes(ctx)
	if err != nil || len(listed) != 1 || len(listed[0].Capabilities) != 1 || listed[0].Capabilities[0].Models[0].ID != "gpt-live" {
		t.Fatalf("ListPeerNodes did not reflect pushed capabilities: %+v (err=%v)", listed, err)
	}

	// 2. RefreshPeerCatalogs sends {"refresh": true} over MethodNodeInfo, invokes RefreshCapabilities on peer, and persists into pc.info and h.lastInfo.
	codexDrv.mu.Lock()
	codexDrv.caps = domain.Capabilities{
		Harness:      "codex",
		Availability: domain.HarnessReady,
		Models:       []domain.ModelInfo{{ID: "gpt-stale", DisplayName: "GPT Stale"}},
	}
	codexDrv.mu.Unlock()

	refreshedNodes, err := hubNode.hub.RefreshPeerCatalogs(ctx)
	if err != nil {
		t.Fatalf("RefreshPeerCatalogs: %v", err)
	}
	if codexDrv.refreshCalls.Load() < 1 {
		t.Fatal("RefreshPeerCatalogs did not invoke peer RefreshCapabilities")
	}
	if len(refreshedNodes) != 1 || !slices.ContainsFunc(refreshedNodes[0].Capabilities, func(c domain.Capabilities) bool {
		return c.Harness == "codex" && len(c.Models) == 1 && c.Models[0].ID == "gpt-refreshed"
	}) {
		t.Fatalf("RefreshPeerCatalogs = %+v, want gpt-refreshed", refreshedNodes)
	}

	// 3. ListPeerCatalogs must also persist fresh capabilities into pc.info and h.lastInfo.
	codexDrv.mu.Lock()
	codexDrv.caps = domain.Capabilities{
		Harness:      "codex",
		Availability: domain.HarnessReady,
		Models:       []domain.ModelInfo{{ID: "gpt-persisted", DisplayName: "GPT Persisted"}},
	}
	codexDrv.mu.Unlock()
	if _, err := hubNode.hub.ListPeerCatalogs(ctx); err != nil {
		t.Fatalf("ListPeerCatalogs: %v", err)
	}
	waitUntilCap(func() bool {
		nodes, listErr := hubNode.hub.ListPeerNodes(ctx)
		if listErr != nil || len(nodes) != 1 || len(nodes[0].Capabilities) != 1 || len(nodes[0].Capabilities[0].Models) != 1 {
			return false
		}
		return nodes[0].Capabilities[0].Models[0].ID == "gpt-persisted"
	})
	hubNode.hub.mu.RLock()
	last := hubNode.hub.lastInfo["remote-cap"]
	hubNode.hub.mu.RUnlock()
	if len(last.Capabilities) != 1 || len(last.Capabilities[0].Models) != 1 || last.Capabilities[0].Models[0].ID != "gpt-persisted" {
		t.Fatalf("hub.lastInfo not updated by ListPeerCatalogs: %+v", last.Capabilities)
	}
}
