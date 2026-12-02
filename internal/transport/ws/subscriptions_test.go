package ws_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"sync"
	"sync/atomic"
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

func TestTwoPhasePeerShellBuffering(t *testing.T) {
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

func dialAndSubscribeShell(t *testing.T, router ws.PeerRouter) (*websocket.Conn, func(context.Context) (string, api.WSServerFrame), func(context.Context)) {
	t.Helper()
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

	sendSub := func(wCtx context.Context) {
		t.Helper()
		var subFrame api.WSClientFrame
		_ = subFrame.FromSubscribeShellFrame(api.SubscribeShellFrame{
			Type:    api.SubscribeShellFrameTypeSubscribeShell,
			Cursors: map[string]api.NodeCursor{},
		})
		rawSub, mErr := json.Marshal(subFrame)
		if mErr != nil {
			t.Fatalf("marshal subscribe.shell: %v", mErr)
		}
		if wErr := conn.Write(wCtx, websocket.MessageText, rawSub); wErr != nil {
			t.Fatalf("write subscribe.shell: %v", wErr)
		}
	}

	readFrame := func(rCtx context.Context) (string, api.WSServerFrame) {
		t.Helper()
		_, raw, rErr := conn.Read(rCtx)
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

	sendSub(ctx)
	return conn, readFrame, sendSub
}

func TestFetchShellSnapshotFailurePreservesSubscriptionAndRecovers(t *testing.T) {
	t.Run("recovers via HubEventShellSnapshot after initial fetch failure", func(t *testing.T) {
		firstFetchDone := make(chan struct{}, 1)
		var fetchCalls atomic.Int32
		router := &mockPeerRouter{
			nodes: []domain.NodeInfo{
				{
					NodeID:    "work-mac",
					Name:      "Work Mac",
					Role:      domain.NodeRoleNode,
					State:     domain.NodeStateOnline,
					NodeEpoch: "e1",
				},
			},
			onFetch: func(_ context.Context, _ string, _ func(peer.HubEvent)) (domain.ShellSnapshot, error) {
				if fetchCalls.Add(1) == 1 {
					select {
					case firstFetchDone <- struct{}{}:
					default:
					}
				}
				return domain.ShellSnapshot{}, errors.New("transient rpc failure")
			},
		}

		_, readFrame, _ := dialAndSubscribeShell(t, router)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		select {
		case <-firstFetchDone:
		case <-ctx.Done():
			t.Fatal("timed out waiting for initial FetchShellSnapshot")
		}

		// Delta emitted while node is still buffering after initial fetch failure MUST be buffered, not dropped.
		router.emit(peer.HubEvent{
			Type:      peer.HubEventShellDelta,
			NodeID:    "work-mac",
			NodeEpoch: "e1",
			ShellDelta: &domain.ShellDelta{
				NodeID:    "work-mac",
				NodeEpoch: "e1",
				Seq:       11,
				Upserts:   []domain.SessionSummary{{ID: "s-11", NodeID: "work-mac", Title: "Buffered 11", Harness: "codex", Status: domain.SessionStatusIdle}},
			},
		})

		// Subsequent HubEventShellSnapshot transitions the tracked node to live and flushes buffered seq=11.
		router.emit(peer.HubEvent{
			Type:      peer.HubEventShellSnapshot,
			NodeID:    "work-mac",
			NodeEpoch: "e1",
			ShellSnapshot: &domain.ShellSnapshot{
				NodeID:    "work-mac",
				NodeEpoch: "e1",
				Seq:       10,
				Items:     []domain.SessionSummary{{ID: "s-10", NodeID: "work-mac", Title: "Snap 10", Harness: "codex", Status: domain.SessionStatusIdle}},
			},
		})

		// Live delta after recovery MUST be delivered.
		router.emit(peer.HubEvent{
			Type:      peer.HubEventShellDelta,
			NodeID:    "work-mac",
			NodeEpoch: "e1",
			ShellDelta: &domain.ShellDelta{
				NodeID:    "work-mac",
				NodeEpoch: "e1",
				Seq:       12,
				Upserts:   []domain.SessionSummary{{ID: "s-12", NodeID: "work-mac", Title: "Live 12", Harness: "codex", Status: domain.SessionStatusIdle}},
			},
		})

		disc, f := readFrame(ctx)
		if disc != "shell.snapshot" {
			t.Fatalf("frame 1: got %q, want shell.snapshot", disc)
		}
		snap, _ := f.AsShellSnapshotFrame()
		if snap.Seq != 10 || snap.NodeEpoch != "e1" {
			t.Fatalf("unexpected snapshot: %+v", snap)
		}

		disc, f = readFrame(ctx)
		if disc != "shell.delta" {
			t.Fatalf("frame 2: got %q, want shell.delta", disc)
		}
		d11, _ := f.AsShellDeltaFrame()
		if d11.Seq != 11 {
			t.Fatalf("frame 2 delta seq: got %d, want 11", d11.Seq)
		}

		disc, f = readFrame(ctx)
		if disc != "shell.delta" {
			t.Fatalf("frame 3: got %q, want shell.delta", disc)
		}
		d12, _ := f.AsShellDeltaFrame()
		if d12.Seq != 12 {
			t.Fatalf("frame 3 delta seq: got %d, want 12", d12.Seq)
		}
	})

	t.Run("recovers via bounded async retry after initial fetch failure", func(t *testing.T) {
		var calls atomic.Int32
		router := &mockPeerRouter{
			nodes: []domain.NodeInfo{
				{
					NodeID:    "work-mac",
					Name:      "Work Mac",
					Role:      domain.NodeRoleNode,
					State:     domain.NodeStateOnline,
					NodeEpoch: "e1",
				},
			},
			onFetch: func(_ context.Context, nodeID string, emit func(peer.HubEvent)) (domain.ShellSnapshot, error) {
				n := calls.Add(1)
				if n == 1 {
					// Buffer a delta during the failed initial fetch; retry must preserve and flush it.
					emit(peer.HubEvent{
						Type:      peer.HubEventShellDelta,
						NodeID:    nodeID,
						NodeEpoch: "e1",
						ShellDelta: &domain.ShellDelta{
							NodeID:    nodeID,
							NodeEpoch: "e1",
							Seq:       6,
							Upserts:   []domain.SessionSummary{{ID: "s-6", NodeID: nodeID, Title: "Buffered 6", Harness: "codex", Status: domain.SessionStatusIdle}},
						},
					})
					return domain.ShellSnapshot{}, errors.New("temporary timeout")
				}
				return domain.ShellSnapshot{
					NodeID:    nodeID,
					NodeEpoch: "e1",
					Seq:       5,
					Items:     []domain.SessionSummary{{ID: "s-5", NodeID: nodeID, Title: "Snap 5", Harness: "codex", Status: domain.SessionStatusIdle}},
				}, nil
			},
		}

		_, readFrame, _ := dialAndSubscribeShell(t, router)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		disc, _ := readFrame(ctx)
		if disc != "node.status" {
			t.Fatalf("frame 1: got %q, want node.status", disc)
		}

		disc, f := readFrame(ctx)
		if disc != "shell.snapshot" {
			t.Fatalf("frame 2: got %q, want shell.snapshot", disc)
		}
		snap, _ := f.AsShellSnapshotFrame()
		if snap.Seq != 5 || snap.NodeEpoch != "e1" {
			t.Fatalf("unexpected retry snapshot: %+v", snap)
		}

		disc, f = readFrame(ctx)
		if disc != "shell.delta" {
			t.Fatalf("frame 3: got %q, want shell.delta", disc)
		}
		d6, _ := f.AsShellDeltaFrame()
		if d6.Seq != 6 {
			t.Fatalf("frame 3 delta seq: got %d, want 6", d6.Seq)
		}

		// Subsequent live delta flows through.
		router.emit(peer.HubEvent{
			Type:      peer.HubEventShellDelta,
			NodeID:    "work-mac",
			NodeEpoch: "e1",
			ShellDelta: &domain.ShellDelta{
				NodeID:    "work-mac",
				NodeEpoch: "e1",
				Seq:       7,
				Upserts:   []domain.SessionSummary{{ID: "s-7", NodeID: "work-mac", Title: "Live 7", Harness: "codex", Status: domain.SessionStatusIdle}},
			},
		})
		disc, f = readFrame(ctx)
		if disc != "shell.delta" {
			t.Fatalf("frame 4: got %q, want shell.delta", disc)
		}
		d7, _ := f.AsShellDeltaFrame()
		if d7.Seq != 7 {
			t.Fatalf("frame 4 delta seq: got %d, want 7", d7.Seq)
		}
	})

	t.Run("fetch failure on already live node preserves live delta delivery", func(t *testing.T) {
		var calls atomic.Int32
		secondFetchDone := make(chan struct{}, 1)
		router := &mockPeerRouter{
			nodes: []domain.NodeInfo{
				{
					NodeID:    "work-mac",
					Name:      "Work Mac",
					Role:      domain.NodeRoleNode,
					State:     domain.NodeStateOnline,
					NodeEpoch: "e1",
				},
			},
			onFetch: func(_ context.Context, nodeID string, _ func(peer.HubEvent)) (domain.ShellSnapshot, error) {
				if calls.Add(1) == 1 {
					return domain.ShellSnapshot{
						NodeID:    nodeID,
						NodeEpoch: "e1",
						Seq:       10,
						Items:     []domain.SessionSummary{{ID: "s-10", NodeID: nodeID, Title: "Snap 10", Harness: "codex", Status: domain.SessionStatusIdle}},
					}, nil
				}
				select {
				case secondFetchDone <- struct{}{}:
				default:
				}
				return domain.ShellSnapshot{}, errors.New("refresh snapshot rpc failed")
			},
		}

		_, readFrame, sendSub := dialAndSubscribeShell(t, router)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		// Consume initial node.status + shell.snapshot so work-mac is live at seq=10.
		if disc, _ := readFrame(ctx); disc != "node.status" {
			t.Fatalf("frame 1: got %q, want node.status", disc)
		}
		if disc, _ := readFrame(ctx); disc != "shell.snapshot" {
			t.Fatalf("frame 2: got %q, want shell.snapshot", disc)
		}

		// Re-subscribe to shell while work-mac is already live; its FetchShellSnapshot fails.
		sendSub(ctx)
		select {
		case <-secondFetchDone:
		case <-ctx.Done():
			t.Fatal("timed out waiting for second FetchShellSnapshot")
		}

		// Live delta MUST still be delivered immediately without being dropped.
		router.emit(peer.HubEvent{
			Type:      peer.HubEventShellDelta,
			NodeID:    "work-mac",
			NodeEpoch: "e1",
			ShellDelta: &domain.ShellDelta{
				NodeID:    "work-mac",
				NodeEpoch: "e1",
				Seq:       11,
				Upserts:   []domain.SessionSummary{{ID: "s-11", NodeID: "work-mac", Title: "Live 11", Harness: "codex", Status: domain.SessionStatusIdle}},
			},
		})

		disc, f := readFrame(ctx)
		if disc != "shell.delta" {
			t.Fatalf("expected live shell.delta after failed refresh, got %q", disc)
		}
		d11, _ := f.AsShellDeltaFrame()
		if d11.Seq != 11 {
			t.Fatalf("delta seq: got %d, want 11", d11.Seq)
		}
	})
}

func TestStaleShellSnapshotDoesNotRollbackNewerSeq(t *testing.T) {
	router := &mockPeerRouter{
		nodes: []domain.NodeInfo{
			{
				NodeID:    "work-mac",
				Name:      "Work Mac",
				Role:      domain.NodeRoleNode,
				State:     domain.NodeStateOnline,
				NodeEpoch: "e1",
			},
		},
		onFetch: func(_ context.Context, nodeID string, _ func(peer.HubEvent)) (domain.ShellSnapshot, error) {
			return domain.ShellSnapshot{
				NodeID:    nodeID,
				NodeEpoch: "e1",
				Seq:       15,
				Items:     []domain.SessionSummary{{ID: "s-15", NodeID: nodeID, Title: "Snap 15", Harness: "codex", Status: domain.SessionStatusIdle}},
			}, nil
		},
	}

	_, readFrame, _ := dialAndSubscribeShell(t, router)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Consume initial node.status + shell.snapshot(e1, seq=15).
	if disc, _ := readFrame(ctx); disc != "node.status" {
		t.Fatalf("frame 1: got %q, want node.status", disc)
	}
	disc, f := readFrame(ctx)
	if disc != "shell.snapshot" {
		t.Fatalf("frame 2: got %q, want shell.snapshot", disc)
	}
	snap15, _ := f.AsShellSnapshotFrame()
	if snap15.NodeEpoch != "e1" || snap15.Seq != 15 {
		t.Fatalf("unexpected initial snapshot: %+v", snap15)
	}

	// Emit stale snapshot (same epoch e1, seq=10 < 15) -> MUST be ignored and MUST NOT rollback lastSeq.
	router.emit(peer.HubEvent{
		Type:      peer.HubEventShellSnapshot,
		NodeID:    "work-mac",
		NodeEpoch: "e1",
		ShellSnapshot: &domain.ShellSnapshot{
			NodeID:    "work-mac",
			NodeEpoch: "e1",
			Seq:       10,
			Items:     []domain.SessionSummary{{ID: "s-10", NodeID: "work-mac", Title: "Stale 10", Harness: "codex", Status: domain.SessionStatusIdle}},
		},
	})

	// Emit stale delta (e1, seq=12 <= 15) -> MUST also be ignored because lastSeq remained 15.
	router.emit(peer.HubEvent{
		Type:      peer.HubEventShellDelta,
		NodeID:    "work-mac",
		NodeEpoch: "e1",
		ShellDelta: &domain.ShellDelta{
			NodeID:    "work-mac",
			NodeEpoch: "e1",
			Seq:       12,
			Upserts:   []domain.SessionSummary{{ID: "s-12", NodeID: "work-mac", Title: "Stale Delta 12", Harness: "codex", Status: domain.SessionStatusIdle}},
		},
	})

	// Emit newer delta (e1, seq=16) -> MUST be the very next frame received.
	router.emit(peer.HubEvent{
		Type:      peer.HubEventShellDelta,
		NodeID:    "work-mac",
		NodeEpoch: "e1",
		ShellDelta: &domain.ShellDelta{
			NodeID:    "work-mac",
			NodeEpoch: "e1",
			Seq:       16,
			Upserts:   []domain.SessionSummary{{ID: "s-16", NodeID: "work-mac", Title: "Live 16", Harness: "codex", Status: domain.SessionStatusIdle}},
		},
	})

	disc, f = readFrame(ctx)
	if disc != "shell.delta" {
		t.Fatalf("expected stale snapshot+delta to be skipped and receive shell.delta(16), got %q", disc)
	}
	d16, _ := f.AsShellDeltaFrame()
	if d16.NodeEpoch != "e1" || d16.Seq != 16 {
		t.Fatalf("unexpected delta after stale snapshot: epoch=%q seq=%d, want e1/16", d16.NodeEpoch, d16.Seq)
	}

	// Emit new-epoch snapshot (e2, seq=1) -> MUST be applied even though seq=1 < 16!
	router.emit(peer.HubEvent{
		Type:      peer.HubEventShellSnapshot,
		NodeID:    "work-mac",
		NodeEpoch: "e2",
		ShellSnapshot: &domain.ShellSnapshot{
			NodeID:    "work-mac",
			NodeEpoch: "e2",
			Seq:       1,
			Items:     []domain.SessionSummary{{ID: "s-e2", NodeID: "work-mac", Title: "New Epoch 1", Harness: "codex", Status: domain.SessionStatusIdle}},
		},
	})

	disc, f = readFrame(ctx)
	if disc != "shell.snapshot" {
		t.Fatalf("expected new-epoch shell.snapshot, got %q", disc)
	}
	snapE2, _ := f.AsShellSnapshotFrame()
	if snapE2.NodeEpoch != "e2" || snapE2.Seq != 1 {
		t.Fatalf("unexpected new-epoch snapshot: %+v", snapE2)
	}

	// Verify deltas in new epoch e2 flow with updated lastSeq=1.
	router.emit(peer.HubEvent{
		Type:      peer.HubEventShellDelta,
		NodeID:    "work-mac",
		NodeEpoch: "e2",
		ShellDelta: &domain.ShellDelta{
			NodeID:    "work-mac",
			NodeEpoch: "e2",
			Seq:       2,
			Upserts:   []domain.SessionSummary{{ID: "s-e2-2", NodeID: "work-mac", Title: "New Epoch Delta 2", Harness: "codex", Status: domain.SessionStatusIdle}},
		},
	})

	disc, f = readFrame(ctx)
	if disc != "shell.delta" {
		t.Fatalf("expected shell.delta in e2, got %q", disc)
	}
	d2, _ := f.AsShellDeltaFrame()
	if d2.NodeEpoch != "e2" || d2.Seq != 2 {
		t.Fatalf("unexpected e2 delta: epoch=%q seq=%d, want e2/2", d2.NodeEpoch, d2.Seq)
	}
}
