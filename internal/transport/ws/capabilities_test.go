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

	seenSnaps := map[string]bool{}
	for len(seenSnaps) < 2 {
		select {
		case nodeID := <-gotSnap:
			seenSnaps[nodeID] = true
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for initial shell snapshots; got=%v", seenSnaps)
		}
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
		NodeEpoch:  "p1",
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

type wsOrderedTitleEngine struct {
	domain.EngineService
	nodeID      string
	sub         *wsMockTitleStateSub
	mu          sync.Mutex
	subOrder    []string
	onShellOpen func()
}

func (e *wsOrderedTitleEngine) NodeMeta(context.Context) (domain.NodeMeta, error) {
	return domain.NodeMeta{NodeID: e.nodeID, NodeEpoch: "local-ep"}, nil
}

func (e *wsOrderedTitleEngine) SubscribeTitleState(context.Context) (domain.TitleStateSubscription, error) {
	e.mu.Lock()
	e.subOrder = append(e.subOrder, "title_state")
	e.mu.Unlock()
	return e.sub, nil
}

func (e *wsOrderedTitleEngine) SubscribeShell(context.Context) (domain.ShellSubscription, error) {
	e.mu.Lock()
	e.subOrder = append(e.subOrder, "shell")
	e.mu.Unlock()
	if e.onShellOpen != nil {
		e.onShellOpen()
	}
	return &wsMockShellSub{
		snap: domain.ShellSnapshot{
			NodeID:    e.nodeID,
			NodeEpoch: "local-ep",
			Seq:       1,
			Items: []domain.SessionSummary{
				{
					ID:              "sess-local",
					NodeID:          e.nodeID,
					Title:           "Draft local",
					Harness:         "codex",
					Status:          domain.SessionStatusRunning,
					TitleGenerating: true,
				},
			},
		},
		ch: make(chan domain.ShellDelta),
	}, nil
}

func TestWSSessionTitleStateOrderedAfterLocalAndPeerSnapshots(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	localSub := &wsMockTitleStateSub{ch: make(chan domain.SessionTitleState, 4)}
	eng := &wsOrderedTitleEngine{
		nodeID: "hub-local",
		sub:    localSub,
		onShellOpen: func() {
			// Emit stop during local shell snapshot assembly; it must be delivered
			// strictly AFTER shell.snapshot(TitleGenerating: true).
			localSub.ch <- domain.SessionTitleState{SessionID: "sess-local", Generating: false}
		},
	}

	peers := &mockPeerRouter{
		nodes: []domain.NodeInfo{
			{NodeID: "peer-1", Name: "Peer 1", Role: domain.NodeRoleNode, State: domain.NodeStateOnline, NodeEpoch: "p1"},
		},
		onFetch: func(_ context.Context, nodeID string, emit func(peer.HubEvent)) (domain.ShellSnapshot, error) {
			// Emit both a stale-epoch title state (must be dropped) and a current-epoch
			// stop notification while peer shell is still in peerShellBuffering.
			emit(peer.HubEvent{
				Type:       peer.HubEventSessionTitleState,
				NodeID:     nodeID,
				NodeEpoch:  "stale-epoch",
				TitleState: &domain.SessionTitleState{SessionID: "sess-remote", Generating: true},
			})
			emit(peer.HubEvent{
				Type:       peer.HubEventSessionTitleState,
				NodeID:     nodeID,
				NodeEpoch:  "p1",
				TitleState: &domain.SessionTitleState{SessionID: "sess-remote", Generating: false},
			})
			return domain.ShellSnapshot{
				NodeID:    nodeID,
				NodeEpoch: "p1",
				Seq:       5,
				Items: []domain.SessionSummary{
					{
						ID:              "sess-remote",
						NodeID:          nodeID,
						Title:           "Draft remote",
						Harness:         "codex",
						Status:          domain.SessionStatusRunning,
						TitleGenerating: true,
					},
				},
			}, nil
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

	type observedEvent struct {
		kind       string
		generating bool
	}
	byNode := map[string][]observedEvent{}
	deadline := time.After(4 * time.Second)
	for len(byNode["hub-local"]) < 2 || len(byNode["peer-1"]) < 2 {
		readCh := make(chan []byte, 1)
		errCh := make(chan error, 1)
		go func() {
			_, raw, rErr := conn.Read(ctx)
			if rErr != nil {
				errCh <- rErr
				return
			}
			readCh <- raw
		}()
		select {
		case rErr := <-errCh:
			t.Fatalf("ws read failed: %v", rErr)
		case <-deadline:
			t.Fatalf("timed out waiting for ordered frames; got=%+v", byNode)
		case raw := <-readCh:
			var frame api.WSServerFrame
			if json.Unmarshal(raw, &frame) != nil {
				continue
			}
			disc, _ := frame.Discriminator()
			switch disc {
			case string(api.ShellSnapshotFrameTypeShellSnapshot):
				if sf, err := frame.AsShellSnapshotFrame(); err == nil && len(sf.Items) == 1 {
					gen := sf.Items[0].TitleGenerating != nil && *sf.Items[0].TitleGenerating
					byNode[sf.NodeId] = append(byNode[sf.NodeId], observedEvent{kind: "snapshot", generating: gen})
				}
			case string(api.SessionTitleStateFrameTypeSessionTitleState):
				if tf, err := frame.AsSessionTitleStateFrame(); err == nil {
					byNode[tf.NodeId] = append(byNode[tf.NodeId], observedEvent{kind: "title_state", generating: tf.Generating})
				}
			}
		}
	}

	eng.mu.Lock()
	order := append([]string(nil), eng.subOrder...)
	eng.mu.Unlock()
	if len(order) < 2 || order[0] != "title_state" || order[1] != "shell" {
		t.Fatalf("local subscription order = %v, want [title_state shell]", order)
	}

	for _, nodeID := range []string{"hub-local", "peer-1"} {
		events := byNode[nodeID]
		if len(events) != 2 {
			t.Fatalf("node %s events = %+v, want exactly 2 (snapshot then title_state)", nodeID, events)
		}
		if events[0].kind != "snapshot" || !events[0].generating {
			t.Fatalf("node %s first event = %+v, want snapshot(generating=true)", nodeID, events[0])
		}
		if events[1].kind != "title_state" || events[1].generating {
			t.Fatalf("node %s second event = %+v, want title_state(generating=false)", nodeID, events[1])
		}
	}
}
