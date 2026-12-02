package ws_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
	"github.com/kaktusss123/zavod-next/internal/transport/ws"
)

type mockPeerRouter struct {
	mu        sync.Mutex
	nodes     []domain.NodeInfo
	listeners []peer.HubEventListener
	onFetch   func(ctx context.Context, nodeID string, emit func(peer.HubEvent)) (domain.ShellSnapshot, error)
}

func (m *mockPeerRouter) ListPeerNodes(context.Context) ([]domain.NodeInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.NodeInfo, len(m.nodes))
	copy(out, m.nodes)
	return out, nil
}

func (m *mockPeerRouter) FetchShellSnapshot(ctx context.Context, nodeID string) (domain.ShellSnapshot, error) {
	return m.onFetch(ctx, nodeID, m.emit)
}

func (m *mockPeerRouter) SubscribeSession(context.Context, string, string, string, int64) (domain.SessionSubscription, error) {
	return nil, domain.ErrNodeOffline
}

func (m *mockPeerRouter) SubscribeHubEvents(fn peer.HubEventListener) func() {
	m.mu.Lock()
	idx := len(m.listeners)
	m.listeners = append(m.listeners, fn)
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		if idx < len(m.listeners) {
			m.listeners[idx] = nil
		}
		m.mu.Unlock()
	}
}

func (m *mockPeerRouter) emit(ev peer.HubEvent) {
	m.mu.Lock()
	ls := make([]peer.HubEventListener, 0, len(m.listeners))
	for _, fn := range m.listeners {
		if fn != nil {
			ls = append(ls, fn)
		}
	}
	m.mu.Unlock()
	for _, fn := range ls {
		fn(ev)
	}
}

func TestTwoPhasePeerShellBufferingF11(t *testing.T) {
	router := &mockPeerRouter{
		nodes: []domain.NodeInfo{
			{
				NodeID:    "work-mac",
				Name:      "Work Mac",
				Role:      domain.NodeRoleNode,
				State:     domain.NodeStateOnline,
				NodeEpoch: "epoch-1",
			},
		},
		onFetch: func(_ context.Context, nodeID string, emit func(peer.HubEvent)) (domain.ShellSnapshot, error) {
			// Emit deltas while FetchShellSnapshot is in flight:
			// - seq 4 (stale, <= snapshot seq 5) -> must be dropped
			// - epoch-0 seq 99 (wrong epoch) -> must be dropped
			// - seq 7 then seq 6 (out of order) -> must be flushed in ascending order 6, 7 after snapshot
			emit(peer.HubEvent{
				Type:      peer.HubEventShellDelta,
				NodeID:    nodeID,
				NodeEpoch: "epoch-1",
				ShellDelta: &domain.ShellDelta{
					NodeID:    nodeID,
					NodeEpoch: "epoch-1",
					Seq:       4,
					Upserts:   []domain.SessionSummary{{ID: "s-stale", NodeID: nodeID, Title: "Stale", Harness: "codex", Status: domain.SessionStatusIdle}},
				},
			})
			emit(peer.HubEvent{
				Type:      peer.HubEventShellDelta,
				NodeID:    nodeID,
				NodeEpoch: "epoch-0",
				ShellDelta: &domain.ShellDelta{
					NodeID:    nodeID,
					NodeEpoch: "epoch-0",
					Seq:       99,
					Upserts:   []domain.SessionSummary{{ID: "s-old-epoch", NodeID: nodeID, Title: "Old Epoch", Harness: "codex", Status: domain.SessionStatusIdle}},
				},
			})
			emit(peer.HubEvent{
				Type:      peer.HubEventShellDelta,
				NodeID:    nodeID,
				NodeEpoch: "epoch-1",
				ShellDelta: &domain.ShellDelta{
					NodeID:    nodeID,
					NodeEpoch: "epoch-1",
					Seq:       7,
					Upserts:   []domain.SessionSummary{{ID: "s-7", NodeID: nodeID, Title: "Delta 7", Harness: "codex", Status: domain.SessionStatusIdle}},
				},
			})
			emit(peer.HubEvent{
				Type:      peer.HubEventShellDelta,
				NodeID:    nodeID,
				NodeEpoch: "epoch-1",
				ShellDelta: &domain.ShellDelta{
					NodeID:    nodeID,
					NodeEpoch: "epoch-1",
					Seq:       6,
					Upserts:   []domain.SessionSummary{{ID: "s-6", NodeID: nodeID, Title: "Delta 6", Harness: "codex", Status: domain.SessionStatusIdle}},
				},
			})
			return domain.ShellSnapshot{
				NodeID:    nodeID,
				NodeEpoch: "epoch-1",
				Seq:       5,
				Items:     []domain.SessionSummary{{ID: "s-5", NodeID: nodeID, Title: "Snap 5", Harness: "codex", Status: domain.SessionStatusIdle}},
			}, nil
		},
	}

	h := ws.NewHandler(ws.Config{Peers: router})
	t.Cleanup(func() { _ = h.Close() })

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws" + srv.URL[len("http"):]
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "done") })

	var subFrame api.WSClientFrame
	_ = subFrame.FromSubscribeShellFrame(api.SubscribeShellFrame{
		Type:    api.SubscribeShellFrameTypeSubscribeShell,
		Cursors: map[string]api.NodeCursor{},
	})
	rawSub, err := json.Marshal(subFrame)
	if err != nil {
		t.Fatalf("marshal subscribe.shell: %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, rawSub); err != nil {
		t.Fatalf("write subscribe.shell: %v", err)
	}

	readFrame := func() (string, api.WSServerFrame) {
		t.Helper()
		_, raw, rErr := conn.Read(ctx)
		if rErr != nil {
			t.Fatalf("read ws frame: %v", rErr)
		}
		var f api.WSServerFrame
		if uErr := json.Unmarshal(raw, &f); uErr != nil {
			t.Fatalf("unmarshal server frame: %v", uErr)
		}
		disc, dErr := f.Discriminator()
		if dErr != nil {
			t.Fatalf("discriminator: %v", dErr)
		}
		return disc, f
	}

	// 1. node.status(online)
	disc, f := readFrame()
	if disc != "node.status" {
		t.Fatalf("frame 1: got %q, want node.status", disc)
	}
	ns, _ := f.AsNodeStatusFrame()
	if ns.NodeId != "work-mac" || ns.State != api.NodeStateOnline {
		t.Fatalf("unexpected node.status: %+v", ns)
	}

	// 2. shell.snapshot(seq=5)
	disc, f = readFrame()
	if disc != "shell.snapshot" {
		t.Fatalf("frame 2: got %q, want shell.snapshot", disc)
	}
	snap, _ := f.AsShellSnapshotFrame()
	if snap.NodeId != "work-mac" || snap.NodeEpoch != "epoch-1" || snap.Seq != 5 {
		t.Fatalf("unexpected shell.snapshot: %+v", snap)
	}

	// 3. buffered shell.delta(seq=6) strictly after snapshot
	disc, f = readFrame()
	if disc != "shell.delta" {
		t.Fatalf("frame 3: got %q, want shell.delta", disc)
	}
	d6, _ := f.AsShellDeltaFrame()
	if d6.Seq != 6 || d6.NodeEpoch != "epoch-1" {
		t.Fatalf("frame 3 delta: got epoch=%q seq=%d, want epoch-1 seq=6", d6.NodeEpoch, d6.Seq)
	}

	// 4. buffered shell.delta(seq=7) in ascending seq order
	disc, f = readFrame()
	if disc != "shell.delta" {
		t.Fatalf("frame 4: got %q, want shell.delta", disc)
	}
	d7, _ := f.AsShellDeltaFrame()
	if d7.Seq != 7 || d7.NodeEpoch != "epoch-1" {
		t.Fatalf("frame 4 delta: got epoch=%q seq=%d, want epoch-1 seq=7", d7.NodeEpoch, d7.Seq)
	}

	// 5. Duplicate live seq=7 must be skipped; live seq=8 must flow through immediately.
	router.emit(peer.HubEvent{
		Type:      peer.HubEventShellDelta,
		NodeID:    "work-mac",
		NodeEpoch: "epoch-1",
		ShellDelta: &domain.ShellDelta{
			NodeID:    "work-mac",
			NodeEpoch: "epoch-1",
			Seq:       7,
		},
	})
	router.emit(peer.HubEvent{
		Type:      peer.HubEventShellDelta,
		NodeID:    "work-mac",
		NodeEpoch: "epoch-1",
		ShellDelta: &domain.ShellDelta{
			NodeID:    "work-mac",
			NodeEpoch: "epoch-1",
			Seq:       8,
			Upserts:   []domain.SessionSummary{{ID: "s-8", NodeID: "work-mac", Title: "Delta 8", Harness: "codex", Status: domain.SessionStatusIdle}},
		},
	})

	disc, f = readFrame()
	if disc != "shell.delta" {
		t.Fatalf("frame 5: got %q, want shell.delta", disc)
	}
	d8, _ := f.AsShellDeltaFrame()
	if d8.Seq != 8 || d8.NodeEpoch != "epoch-1" {
		t.Fatalf("frame 5 delta: got epoch=%q seq=%d, want epoch-1 seq=8", d8.NodeEpoch, d8.Seq)
	}
}
