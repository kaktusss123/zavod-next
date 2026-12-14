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
}

func (m *mockPeerUpdateRouter) GetUpdateStatus(_ context.Context, nodeID string) (domain.NodeUpdateStatus, error) {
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
