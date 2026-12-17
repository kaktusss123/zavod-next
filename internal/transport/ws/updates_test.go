package ws_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
	"github.com/kaktusss123/zavod-next/internal/transport/ws"
)

type wsMockUpdateSub struct {
	initial domain.NodeUpdateStatus
	ch      chan domain.NodeUpdateStatus
	once    sync.Once
}

func (s *wsMockUpdateSub) Initial() domain.NodeUpdateStatus       { return s.initial }
func (s *wsMockUpdateSub) Events() <-chan domain.NodeUpdateStatus { return s.ch }
func (s *wsMockUpdateSub) Close()                                 { s.once.Do(func() { close(s.ch) }) }

type wsMockShellSub struct {
	snap domain.ShellSnapshot
	ch   chan domain.ShellDelta
	once sync.Once
}

func (s *wsMockShellSub) Snapshot() domain.ShellSnapshot   { return s.snap }
func (s *wsMockShellSub) Events() <-chan domain.ShellDelta { return s.ch }
func (s *wsMockShellSub) NeedsResync() bool                { return false }
func (s *wsMockShellSub) Close()                           { s.once.Do(func() { close(s.ch) }) }

type wsMockUpdateEngine struct {
	domain.EngineService
	nodeID string
	sub    *wsMockUpdateSub
}

func (e *wsMockUpdateEngine) NodeMeta(context.Context) (domain.NodeMeta, error) {
	return domain.NodeMeta{NodeID: e.nodeID, NodeEpoch: "local-ep"}, nil
}

func (e *wsMockUpdateEngine) SubscribeShell(context.Context) (domain.ShellSubscription, error) {
	return &wsMockShellSub{
		snap: domain.ShellSnapshot{NodeID: e.nodeID, NodeEpoch: "local-ep", Seq: 1, Items: []domain.SessionSummary{}},
		ch:   make(chan domain.ShellDelta),
	}, nil
}

func (e *wsMockUpdateEngine) GetUpdateStatus(context.Context) (domain.NodeUpdateStatus, error) {
	return e.sub.initial, nil
}
func (e *wsMockUpdateEngine) CheckForUpdates(context.Context) (domain.NodeUpdateStatus, error) {
	return e.sub.initial, nil
}
func (e *wsMockUpdateEngine) SetUpdateChannel(context.Context, domain.UpdateChannel) (domain.NodeUpdateStatus, error) {
	return e.sub.initial, nil
}
func (e *wsMockUpdateEngine) ApplyUpdate(context.Context, domain.ApplyUpdateOptions) (domain.NodeUpdateStatus, error) {
	return e.sub.initial, nil
}
func (e *wsMockUpdateEngine) SubscribeUpdates(context.Context) (domain.UpdateSubscription, error) {
	return e.sub, nil
}

type mockPeerUpdateRouter struct {
	*mockPeerRouter
	peerStatus map[string]domain.NodeUpdateStatus
	onGet      func(ctx context.Context, nodeID string) (domain.NodeUpdateStatus, error)
}

func (m *mockPeerUpdateRouter) GetUpdateStatus(ctx context.Context, nodeID string) (domain.NodeUpdateStatus, error) {
	if m.onGet != nil {
		return m.onGet(ctx, nodeID)
	}
	if st, ok := m.peerStatus[nodeID]; ok {
		return st, nil
	}
	return domain.NodeUpdateStatus{}, domain.ErrUnsupportedCapability
}

func TestWSNodeUpdateFramesLocalInitialDeltaAndPeers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	localSub := &wsMockUpdateSub{
		initial: domain.NodeUpdateStatus{
			Channel:       domain.UpdateChannelEdge,
			State:         domain.UpdateStateIdle,
			CanSelfUpdate: true,
			Current:       domain.UpdateBuildInfo{Version: "edge", Commit: "1111111111111111111111111111111111111111", OS: "linux", Arch: "amd64"},
		},
		ch: make(chan domain.NodeUpdateStatus, 4),
	}
	eng := &wsMockUpdateEngine{nodeID: "hub-local", sub: localSub}

	basePeers := &mockPeerRouter{
		nodes: []domain.NodeInfo{
			{NodeID: "peer-new", Name: "Peer New", Role: domain.NodeRoleNode, State: domain.NodeStateOnline, NodeEpoch: "p1", SupportsUpdates: true},
			{NodeID: "peer-old", Name: "Peer Old", Role: domain.NodeRoleNode, State: domain.NodeStateOnline, NodeEpoch: "p2", SupportsUpdates: false},
		},
		onFetch: func(_ context.Context, nodeID string, _ func(peer.HubEvent)) (domain.ShellSnapshot, error) {
			return domain.ShellSnapshot{NodeID: nodeID, NodeEpoch: "p1", Seq: 1, Items: []domain.SessionSummary{}}, nil
		},
	}
	peers := &mockPeerUpdateRouter{
		mockPeerRouter: basePeers,
		peerStatus: map[string]domain.NodeUpdateStatus{
			"peer-new": {
				Channel:       domain.UpdateChannelStable,
				State:         domain.UpdateStateAvailable,
				CanSelfUpdate: true,
				Current:       domain.UpdateBuildInfo{Version: "v1.0.0", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", OS: "darwin", Arch: "arm64"},
				Available:     &domain.UpdateRelease{Tag: "v1.1.0", Version: "v1.1.0", Commit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
			},
		},
	}

	h := ws.NewHandler(ws.Config{Engine: eng, Peers: peers})
	defer func() { _ = h.Close() }()
	srv := httptest.NewServer(h)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	subReq, _ := json.Marshal(api.SubscribeShellFrame{
		Type:    api.SubscribeShellFrameTypeSubscribeShell,
		Cursors: map[string]api.NodeCursor{},
	})
	if err := conn.Write(ctx, websocket.MessageText, subReq); err != nil {
		t.Fatalf("write subscribe.shell: %v", err)
	}

	gotFrames := make(chan api.NodeUpdateFrame, 16)
	go func() {
		for {
			_, raw, rErr := conn.Read(ctx)
			if rErr != nil {
				return
			}
			var frame api.WSServerFrame
			if json.Unmarshal(raw, &frame) != nil {
				continue
			}
			if disc, _ := frame.Discriminator(); disc == string(api.NodeUpdateFrameTypeNodeUpdate) {
				if nf, err := frame.AsNodeUpdateFrame(); err == nil {
					gotFrames <- nf
				}
			}
		}
	}()

	seen := map[string]api.UpdateState{}
	waitKey := func(nodeID string, want api.UpdateState) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for seen[nodeID] != want {
			select {
			case nf := <-gotFrames:
				seen[nf.NodeId] = nf.Status.State
			case <-deadline:
				t.Fatalf("timed out waiting for node.update node=%s state=%s (seen=%+v)", nodeID, want, seen)
			}
		}
	}

	// 1. Initial local node.update and initial peer-new node.update arrive after subscribe.shell.
	waitKey("hub-local", api.UpdateStateIdle)
	waitKey("peer-new", api.UpdateStateAvailable)

	// 2. Live local status transition pushes node.update.
	localSub.ch <- domain.NodeUpdateStatus{
		Channel:       domain.UpdateChannelEdge,
		State:         domain.UpdateStateRestarting,
		CanSelfUpdate: true,
		Current:       localSub.initial.Current,
	}
	waitKey("hub-local", api.UpdateStateRestarting)

	// 3. HubEventNodeUpdate from peer pushes node.update.
	peers.emit(peer.HubEvent{
		Type:   peer.HubEventNodeUpdate,
		NodeID: "peer-new",
		UpdateStatus: &domain.NodeUpdateStatus{
			Channel:       domain.UpdateChannelStable,
			State:         domain.UpdateStateDownloading,
			CanSelfUpdate: true,
			Current:       peers.peerStatus["peer-new"].Current,
		},
	})
	waitKey("peer-new", api.UpdateStateDownloading)

	if _, gotOld := seen["peer-old"]; gotOld {
		t.Fatalf("legacy peer-old without SupportsUpdates must not produce initial node.update")
	}
}

func TestWSNodeUpdateDropsStaleInitialAfterLiveUpdateAndResubscribe(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	buildA := domain.UpdateBuildInfo{Version: "v1.0.0", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", OS: "darwin", Arch: "arm64"}
	buildB := domain.UpdateBuildInfo{Version: "v1.0.0", Commit: "cccccccccccccccccccccccccccccccccccccccc", OS: "linux", Arch: "amd64"}

	peerAStarted := make(chan struct{}, 4)
	peerBStarted := make(chan struct{}, 4)
	releasePeerAFirst := make(chan struct{})
	releasePeerBFirst := make(chan struct{})
	resubGen2Started := make(chan struct{}, 2)
	releaseResubGen2 := make(chan struct{})

	var (
		mu         sync.Mutex
		peerACalls int
		peerBCalls int
	)

	basePeers := &mockPeerRouter{
		nodes: []domain.NodeInfo{
			{NodeID: "peer-a", Name: "Peer A", Role: domain.NodeRoleNode, State: domain.NodeStateOnline, NodeEpoch: "pa1", SupportsUpdates: true},
			{NodeID: "peer-b", Name: "Peer B", Role: domain.NodeRoleNode, State: domain.NodeStateOnline, NodeEpoch: "pb1", SupportsUpdates: true},
		},
		onFetch: func(_ context.Context, nodeID string, _ func(peer.HubEvent)) (domain.ShellSnapshot, error) {
			ep := "pa1"
			if nodeID == "peer-b" {
				ep = "pb1"
			}
			return domain.ShellSnapshot{NodeID: nodeID, NodeEpoch: ep, Seq: 1, Items: []domain.SessionSummary{}}, nil
		},
	}
	peers := &mockPeerUpdateRouter{
		mockPeerRouter: basePeers,
		onGet: func(_ context.Context, nodeID string) (domain.NodeUpdateStatus, error) {
			mu.Lock()
			var call int
			if nodeID == "peer-a" {
				peerACalls++
				call = peerACalls
			} else {
				peerBCalls++
				call = peerBCalls
			}
			mu.Unlock()

			switch nodeID {
			case "peer-a":
				switch call {
				case 1:
					peerAStarted <- struct{}{}
					<-releasePeerAFirst
					return domain.NodeUpdateStatus{Channel: domain.UpdateChannelStable, State: domain.UpdateStateAvailable, Current: buildA}, nil
				case 2:
					resubGen2Started <- struct{}{}
					<-releaseResubGen2
					return domain.NodeUpdateStatus{Channel: domain.UpdateChannelStable, State: domain.UpdateStateIdle, Current: buildA}, nil
				default:
					return domain.NodeUpdateStatus{Channel: domain.UpdateChannelStable, State: domain.UpdateStateDownloading, Current: buildA}, nil
				}
			case "peer-b":
				if call == 1 {
					peerBStarted <- struct{}{}
					<-releasePeerBFirst
				}
				return domain.NodeUpdateStatus{Channel: domain.UpdateChannelStable, State: domain.UpdateStateAvailable, Current: buildB}, nil
			default:
				return domain.NodeUpdateStatus{}, domain.ErrUnsupportedCapability
			}
		},
	}

	h := ws.NewHandler(ws.Config{Peers: peers})
	defer func() { _ = h.Close() }()
	srv := httptest.NewServer(h)
	defer srv.Close()

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	subscribeShell := func() {
		t.Helper()
		subReq, _ := json.Marshal(api.SubscribeShellFrame{
			Type:    api.SubscribeShellFrameTypeSubscribeShell,
			Cursors: map[string]api.NodeCursor{},
		})
		if err := conn.Write(ctx, websocket.MessageText, subReq); err != nil {
			t.Fatalf("write subscribe.shell: %v", err)
		}
	}

	gotFrames := make(chan api.NodeUpdateFrame, 32)
	go func() {
		for {
			_, raw, rErr := conn.Read(ctx)
			if rErr != nil {
				return
			}
			var frame api.WSServerFrame
			if json.Unmarshal(raw, &frame) != nil {
				continue
			}
			if disc, _ := frame.Discriminator(); disc == string(api.NodeUpdateFrameTypeNodeUpdate) {
				if nf, err := frame.AsNodeUpdateFrame(); err == nil {
					gotFrames <- nf
				}
			}
		}
	}()

	subscribeShell()
	<-peerAStarted
	<-peerBStarted

	// 1. Live downloading update for peer-a arrives while initial "available" snapshot is in flight.
	peers.emit(peer.HubEvent{
		Type:   peer.HubEventNodeUpdate,
		NodeID: "peer-a",
		UpdateStatus: &domain.NodeUpdateStatus{
			Channel: domain.UpdateChannelStable,
			State:   domain.UpdateStateDownloading,
			Current: buildA,
		},
	})
	first := <-gotFrames
	if first.NodeId != "peer-a" || first.Status.State != api.UpdateStateDownloading {
		t.Fatalf("first update frame = (%s, %s), want (peer-a, downloading)", first.NodeId, first.Status.State)
	}

	// Unblock both initial snapshots: peer-a's stale "available" must be dropped while peer-b's succeeds.
	close(releasePeerAFirst)
	close(releasePeerBFirst)

	second := <-gotFrames
	if second.NodeId != "peer-b" || second.Status.State != api.UpdateStateAvailable {
		t.Fatalf("second update frame = (%s, %s), want (peer-b, available) with peer-a stale initial dropped", second.NodeId, second.Status.State)
	}

	// 2. Subsequent live "available" update for peer-a must still be accepted (order-based, not phase-locked).
	peers.emit(peer.HubEvent{
		Type:   peer.HubEventNodeUpdate,
		NodeID: "peer-a",
		UpdateStatus: &domain.NodeUpdateStatus{
			Channel: domain.UpdateChannelStable,
			State:   domain.UpdateStateAvailable,
			Current: buildA,
		},
	})
	third := <-gotFrames
	if third.NodeId != "peer-a" || third.Status.State != api.UpdateStateAvailable {
		t.Fatalf("third update frame = (%s, %s), want (peer-a, available)", third.NodeId, third.Status.State)
	}

	// 3. Resubscribe cancels/invalidates older generation's delayed initial update.
	subscribeShell()
	<-resubGen2Started
	subscribeShell()

	var seenGen3A, seenGen3B bool
	deadline := time.After(5 * time.Second)
	for !seenGen3A || !seenGen3B {
		select {
		case nf := <-gotFrames:
			if nf.NodeId == "peer-a" && nf.Status.State == api.UpdateStateDownloading {
				seenGen3A = true
			}
			if nf.NodeId == "peer-b" && nf.Status.State == api.UpdateStateAvailable {
				seenGen3B = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for gen3 initial updates (seenA=%v, seenB=%v)", seenGen3A, seenGen3B)
		}
	}

	// Release older gen2 "idle" response for peer-a and verify it does not arrive.
	close(releaseResubGen2)
	peers.emit(peer.HubEvent{
		Type:   peer.HubEventNodeUpdate,
		NodeID: "peer-b",
		UpdateStatus: &domain.NodeUpdateStatus{
			Channel: domain.UpdateChannelStable,
			State:   domain.UpdateStateChecking,
			Current: buildB,
		},
	})
	for {
		select {
		case nf := <-gotFrames:
			if nf.NodeId == "peer-a" && nf.Status.State == api.UpdateStateIdle {
				t.Fatalf("stale gen2 peer-a idle frame leaked after resubscribe")
			}
			if nf.NodeId == "peer-b" && nf.Status.State == api.UpdateStateChecking {
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for barrier peer-b checking frame")
		}
	}
}
