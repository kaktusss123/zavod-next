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

type wsMockCapsSub struct {
	ch   chan []domain.Capabilities
	once sync.Once
}

func (s *wsMockCapsSub) Events() <-chan []domain.Capabilities { return s.ch }
func (s *wsMockCapsSub) Close()                               { s.once.Do(func() { close(s.ch) }) }

type wsMockCapsEngine struct {
	domain.EngineService
	nodeID string
	sub    *wsMockCapsSub
}

func (e *wsMockCapsEngine) NodeMeta(context.Context) (domain.NodeMeta, error) {
	return domain.NodeMeta{NodeID: e.nodeID, NodeEpoch: "local-ep"}, nil
}

func (e *wsMockCapsEngine) SubscribeShell(context.Context) (domain.ShellSubscription, error) {
	return &wsMockShellSub{
		snap: domain.ShellSnapshot{NodeID: e.nodeID, NodeEpoch: "local-ep", Seq: 1, Items: []domain.SessionSummary{}},
		ch:   make(chan domain.ShellDelta),
	}, nil
}

func (e *wsMockCapsEngine) RefreshNodeInfo(context.Context) (domain.NodeInfo, error) {
	return domain.NodeInfo{NodeID: e.nodeID}, nil
}

func (e *wsMockCapsEngine) SubscribeCapabilities(context.Context) (domain.CapabilitiesSubscription, error) {
	return e.sub, nil
}

func TestWSNodeCapabilitiesFramesLocalAndPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	localSub := &wsMockCapsSub{ch: make(chan []domain.Capabilities, 4)}
	eng := &wsMockCapsEngine{nodeID: "hub-local", sub: localSub}
	peers := &mockPeerRouter{
		nodes: []domain.NodeInfo{
			{NodeID: "peer-1", Name: "Peer 1", Role: domain.NodeRoleNode, State: domain.NodeStateOnline, NodeEpoch: "p1"},
		},
		onFetch: func(_ context.Context, nodeID string, _ func(peer.HubEvent)) (domain.ShellSnapshot, error) {
			return domain.ShellSnapshot{NodeID: nodeID, NodeEpoch: "p1", Seq: 1, Items: []domain.SessionSummary{}}, nil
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

	gotFrames := make(chan api.NodeCapabilitiesFrame, 8)
	gotSnap := make(chan string, 4)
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
			disc, _ := frame.Discriminator()
			switch disc {
			case string(api.ShellSnapshotFrameTypeShellSnapshot):
				if sf, err := frame.AsShellSnapshotFrame(); err == nil {
					gotSnap <- sf.NodeId
				}
			case string(api.NodeCapabilitiesFrameTypeNodeCapabilities):
				if cf, err := frame.AsNodeCapabilitiesFrame(); err == nil {
					gotFrames <- cf
				}
			}
		}
	}()

	// Wait for local shell snapshot so shell subscription is active.
	select {
	case <-gotSnap:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial shell snapshot")
	}

	// 1. Local capability change pushes node.capabilities frame.
	localSub.ch <- []domain.Capabilities{
		{
			Harness:         "codex",
			Availability:    domain.HarnessReady,
			Models:          []domain.ModelInfo{{ID: "gpt-local", DisplayName: "GPT Local"}},
			PermissionModes: []string{"read-only", "on-request"},
			PermissionModeKinds: map[string]domain.PermissionModeKind{
				"read-only":  domain.PermissionModeKindReadOnly,
				"on-request": domain.PermissionModeKindWorkspaceOnRequest,
			},
		},
	}

	select {
	case cf := <-gotFrames:
		if cf.NodeId != "hub-local" || len(cf.Capabilities) != 1 || cf.Capabilities[0].Harness != "codex" ||
			len(cf.Capabilities[0].Models) != 1 || cf.Capabilities[0].Models[0].Id != "gpt-local" ||
			cf.Capabilities[0].PermissionModeKinds["read-only"] != api.PermissionModeKindReadOnly {
			t.Fatalf("unexpected local node.capabilities frame: %+v", cf)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for local node.capabilities frame")
	}

	// 2. Peer HubEventNodeCapabilities pushes node.capabilities frame.
	peers.emit(peer.HubEvent{
		Type:   peer.HubEventNodeCapabilities,
		NodeID: "peer-1",
		Capabilities: []domain.Capabilities{
			{
				Harness:         "agy",
				Availability:    domain.HarnessReady,
				Models:          []domain.ModelInfo{{ID: "flash", DisplayName: "Flash"}},
				PermissionModes: []string{"default", "auto"},
			},
		},
	})

	select {
	case cf := <-gotFrames:
		if cf.NodeId != "peer-1" || len(cf.Capabilities) != 1 || cf.Capabilities[0].Harness != "agy" ||
			len(cf.Capabilities[0].Models) != 1 || cf.Capabilities[0].Models[0].Id != "flash" {
			t.Fatalf("unexpected peer node.capabilities frame: %+v", cf)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for peer node.capabilities frame")
	}
}

type wsMockTitleStateSub struct {
	ch   chan domain.SessionTitleState
	once sync.Once
}

func (s *wsMockTitleStateSub) Events() <-chan domain.SessionTitleState { return s.ch }
func (s *wsMockTitleStateSub) Close()                                  { s.once.Do(func() { close(s.ch) }) }

type wsMockTitleStateEngine struct {
	domain.EngineService
	nodeID string
	sub    *wsMockTitleStateSub
}

func (e *wsMockTitleStateEngine) NodeMeta(context.Context) (domain.NodeMeta, error) {
	return domain.NodeMeta{NodeID: e.nodeID, NodeEpoch: "local-ep"}, nil
}

func (e *wsMockTitleStateEngine) SubscribeShell(context.Context) (domain.ShellSubscription, error) {
	return &wsMockShellSub{
		snap: domain.ShellSnapshot{NodeID: e.nodeID, NodeEpoch: "local-ep", Seq: 1, Items: []domain.SessionSummary{}},
		ch:   make(chan domain.ShellDelta),
	}, nil
}

func (e *wsMockTitleStateEngine) SubscribeTitleState(context.Context) (domain.TitleStateSubscription, error) {
	return e.sub, nil
}

func TestWSSessionTitleStateFramesLocalAndPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	localSub := &wsMockTitleStateSub{ch: make(chan domain.SessionTitleState, 4)}
	eng := &wsMockTitleStateEngine{nodeID: "hub-local", sub: localSub}
	peers := &mockPeerRouter{
		nodes: []domain.NodeInfo{
			{NodeID: "peer-1", Name: "Peer 1", Role: domain.NodeRoleNode, State: domain.NodeStateOnline, NodeEpoch: "p1"},
		},
		onFetch: func(_ context.Context, nodeID string, _ func(peer.HubEvent)) (domain.ShellSnapshot, error) {
			return domain.ShellSnapshot{NodeID: nodeID, NodeEpoch: "p1", Seq: 1, Items: []domain.SessionSummary{}}, nil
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

	gotFrames := make(chan api.SessionTitleStateFrame, 8)
	gotSnap := make(chan string, 4)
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
			disc, _ := frame.Discriminator()
			switch disc {
			case string(api.ShellSnapshotFrameTypeShellSnapshot):
				if sf, err := frame.AsShellSnapshotFrame(); err == nil {
					gotSnap <- sf.NodeId
				}
			case string(api.SessionTitleStateFrameTypeSessionTitleState):
				if tf, err := frame.AsSessionTitleStateFrame(); err == nil {
					gotFrames <- tf
				}
			}
		}
	}()

	select {
	case <-gotSnap:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial shell snapshot")
	}

	localSub.ch <- domain.SessionTitleState{SessionID: "sess-local", Generating: true}
	select {
	case tf := <-gotFrames:
		if tf.NodeId != "hub-local" || tf.SessionId != "sess-local" || !tf.Generating {
			t.Fatalf("unexpected local session.title_state frame: %+v", tf)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for local session.title_state frame")
	}

	peers.emit(peer.HubEvent{
		Type:       peer.HubEventSessionTitleState,
		NodeID:     "peer-1",
		TitleState: &domain.SessionTitleState{SessionID: "sess-remote", Generating: false},
	})
	select {
	case tf := <-gotFrames:
		if tf.NodeId != "peer-1" || tf.SessionId != "sess-remote" || tf.Generating {
			t.Fatalf("unexpected peer session.title_state frame: %+v", tf)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for peer session.title_state frame")
	}
}
