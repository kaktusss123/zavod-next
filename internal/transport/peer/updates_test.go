package peer

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

type fakePeerUpdateSub struct {
	initial domain.NodeUpdateStatus
	ch      chan domain.NodeUpdateStatus
	once    sync.Once
	onClose func()
}

func (s *fakePeerUpdateSub) Initial() domain.NodeUpdateStatus       { return s.initial }
func (s *fakePeerUpdateSub) Events() <-chan domain.NodeUpdateStatus { return s.ch }
func (s *fakePeerUpdateSub) Close() {
	s.once.Do(func() {
		if s.onClose != nil {
			s.onClose()
		}
		close(s.ch)
	})
}

type fakePeerUpdater struct {
	mu     sync.Mutex
	status domain.NodeUpdateStatus
	subs   map[*fakePeerUpdateSub]struct{}
}

func newFakePeerUpdater(initial domain.NodeUpdateStatus) *fakePeerUpdater {
	return &fakePeerUpdater{
		status: initial,
		subs:   make(map[*fakePeerUpdateSub]struct{}),
	}
}

func (u *fakePeerUpdater) setStatus(next domain.NodeUpdateStatus) {
	u.mu.Lock()
	u.status = next
	subs := make([]*fakePeerUpdateSub, 0, len(u.subs))
	for sub := range u.subs {
		subs = append(subs, sub)
	}
	u.mu.Unlock()
	for _, sub := range subs {
		select {
		case sub.ch <- next:
		default:
		}
	}
}

func (u *fakePeerUpdater) GetUpdateStatus(context.Context) (domain.NodeUpdateStatus, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.status, nil
}

func (u *fakePeerUpdater) CheckForUpdates(context.Context) (domain.NodeUpdateStatus, error) {
	u.mu.Lock()
	u.status.State = domain.UpdateStateAvailable
	u.status.Available = &domain.UpdateRelease{Tag: "edge", Version: "edge", Commit: "2222222222222222222222222222222222222222"}
	next := u.status
	u.mu.Unlock()
	u.setStatus(next)
	return next, nil
}

func (u *fakePeerUpdater) SetUpdateChannel(_ context.Context, ch domain.UpdateChannel) (domain.NodeUpdateStatus, error) {
	u.mu.Lock()
	u.status.Channel = ch
	u.status.State = domain.UpdateStateIdle
	next := u.status
	u.mu.Unlock()
	u.setStatus(next)
	return next, nil
}

func (u *fakePeerUpdater) ApplyUpdate(_ context.Context, opts domain.ApplyUpdateOptions) (domain.NodeUpdateStatus, error) {
	u.mu.Lock()
	u.status.State = domain.UpdateStateDownloading
	if opts.AllowDowngrade && u.status.Available != nil {
		u.status.Available.IsDowngrade = true
	}
	next := u.status
	u.mu.Unlock()
	u.setStatus(next)
	return next, nil
}

func (u *fakePeerUpdater) SubscribeUpdates(context.Context) (domain.UpdateSubscription, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	sub := &fakePeerUpdateSub{
		initial: u.status,
		ch:      make(chan domain.NodeUpdateStatus, 16),
	}
	sub.onClose = func() {
		u.mu.Lock()
		delete(u.subs, sub)
		u.mu.Unlock()
	}
	u.subs[sub] = struct{}{}
	return sub, nil
}

func TestPeerUpdatesRPCsPushFramesAndLegacyGating(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	t.Run("proxies update RPCs and pushes live node.update frames across peer tunnel", func(t *testing.T) {
		nodeA := newBidirTestNode(t, "hub-a", "Hub A", domain.NodeRoleHub)

		// Build nodeB with an updater wired into its Engine.
		dataDirB := t.TempDir()
		stB, err := store.OpenSeeded(ctx, filepath.Join(dataDirB, "b.sqlite"), store.WithNodeID("node-b"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stB.Close() })

		updB := newFakePeerUpdater(domain.NodeUpdateStatus{
			Channel:       domain.UpdateChannelEdge,
			State:         domain.UpdateStateIdle,
			CanSelfUpdate: true,
			Current: domain.UpdateBuildInfo{
				Version: "edge",
				Commit:  "1111111111111111111111111111111111111111",
				OS:      "darwin",
				Arch:    "arm64",
			},
		})
		engB, err := engine.New(engine.Config{
			Store:     stB,
			Workspace: workspace.New(dataDirB),
			NodeName:  "Node B",
			NodeRole:  domain.NodeRoleNode,
			Updater:   updB,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := engB.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = engB.Shutdown(context.Background()) })

		authB := auth.NewService(auth.Config{Store: stB})
		hubB := NewHub(HubConfig{Auth: authB, Engine: engB, PingInterval: 500 * time.Millisecond})
		t.Cleanup(func() { _ = hubB.Close() })
		srvB := httptest.NewServer(http.HandlerFunc(hubB.HandlePeerConnect))
		t.Cleanup(srvB.Close)

		updateEvents := make(chan HubEvent, 16)
		unsub := nodeA.hub.SubscribeHubEvents(func(ev HubEvent) {
			if ev.Type == HubEventNodeUpdate && ev.NodeID == "node-b" {
				updateEvents <- ev
			}
		})
		defer unsub()

		_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, "Node B", 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		_, cred, err := nodeA.authSvc.JoinPeer(ctx, token, "node-b", "Node B")
		if err != nil {
			t.Fatal(err)
		}

		clientCtx, cancelClient := context.WithCancel(ctx)
		client, err := NewClient(ClientConfig{
			HubURL: nodeA.server.URL, Credential: cred, Engine: engB, Hub: hubB,
			BaseBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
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
		waitForPeerState(t, nodeA.hub, "node-b", true)

		peers, err := nodeA.hub.ListPeerNodes(ctx)
		if err != nil || len(peers) != 1 || !peers[0].SupportsUpdates {
			t.Fatalf("ListPeerNodes = %+v (%v), want SupportsUpdates=true", peers, err)
		}

		// Initial FrameNodeUpdate pushed automatically upon connect/sub.shell.start.
		select {
		case ev := <-updateEvents:
			if ev.UpdateStatus == nil || ev.UpdateStatus.State != domain.UpdateStateIdle {
				t.Fatalf("initial HubEventNodeUpdate = %+v, want idle", ev.UpdateStatus)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for initial node.update push from peer")
		}

		// RPC GetUpdateStatus
		st, err := nodeA.hub.GetUpdateStatus(ctx, "node-b")
		if err != nil || st.State != domain.UpdateStateIdle {
			t.Fatalf("GetUpdateStatus = (%+v, %v), want idle", st, err)
		}

		// RPC SetUpdateChannel switches channel and pushes node.update frame.
		switched, err := nodeA.hub.SetUpdateChannel(ctx, "node-b", domain.UpdateChannelStable)
		if err != nil || switched.Channel != domain.UpdateChannelStable {
			t.Fatalf("SetUpdateChannel = (%+v, %v), want stable", switched, err)
		}

		// RPC CheckForUpdates triggers live node.update push too.
		checked, err := nodeA.hub.CheckForUpdates(ctx, "node-b")
		if err != nil || checked.State != domain.UpdateStateAvailable || checked.Available == nil {
			t.Fatalf("CheckForUpdates = (%+v, %v), want available", checked, err)
		}
		waitForUpdateEvent(t, updateEvents, domain.UpdateStateAvailable)

		// RPC ApplyUpdate forwards AllowDowngrade and triggers downloading push.
		applied, err := nodeA.hub.ApplyUpdate(ctx, "node-b", domain.ApplyUpdateOptions{AllowDowngrade: true})
		if err != nil || applied.State != domain.UpdateStateDownloading || applied.Available == nil || !applied.Available.IsDowngrade {
			t.Fatalf("ApplyUpdate = (%+v, %v), want downloading with isDowngrade=true", applied, err)
		}
		waitForUpdateEvent(t, updateEvents, domain.UpdateStateDownloading)
	})

	t.Run("rejects update RPCs on legacy peer without SupportsUpdates", func(t *testing.T) {
		hub, _ := dialRawPeerWithOpts(t, ctx, "legacy-upd-peer", rawPeerOpts{
			nodeInfo: domain.NodeInfo{
				SupportsFirstSendRecovery: true,
				SupportsUpdates:           false,
			},
		})
		if _, err := hub.GetUpdateStatus(ctx, "legacy-upd-peer"); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("GetUpdateStatus(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
		if _, err := hub.CheckForUpdates(ctx, "legacy-upd-peer"); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("CheckForUpdates(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
		if _, err := hub.SetUpdateChannel(ctx, "legacy-upd-peer", domain.UpdateChannelStable); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("SetUpdateChannel(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
		if _, err := hub.ApplyUpdate(ctx, "legacy-upd-peer", domain.ApplyUpdateOptions{}); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("ApplyUpdate(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
	})
}

func waitForUpdateEvent(t *testing.T, ch <-chan HubEvent, want domain.UpdateState) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.UpdateStatus != nil && ev.UpdateStatus.State == want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for HubEventNodeUpdate state=%q", want)
		}
	}
}
