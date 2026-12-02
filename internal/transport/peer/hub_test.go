package peer

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
)

type trackingListener struct {
	net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func (l *trackingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.conns = append(l.conns, c)
	l.mu.Unlock()
	return c, nil
}

func (l *trackingListener) connAt(idx int) net.Conn {
	l.mu.Lock()
	defer l.mu.Unlock()
	if idx < 0 || idx >= len(l.conns) {
		return nil
	}
	return l.conns[idx]
}

// TestHelloAckWriteFailureRestoresPreviousTunnel verifies that when a replacement tunnel fails
// while writing FrameHelloAck, Hub restores the existing live tunnel (and its NodeInfo) in h.peers
// instead of leaving the peer disconnected, and the previous tunnel continues serving RPCs.
func TestHelloAckWriteFailureRestoresPreviousTunnel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "hub.db"), store.WithNodeID("home-vm"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	authSvc := auth.NewService(auth.Config{Store: st})
	_, invToken, err := authSvc.CreatePeerInvite(ctx, "Work Mac", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite: %v", err)
	}
	_, peerCred, err := authSvc.JoinPeer(ctx, invToken, "work-mac", "Work Mac")
	if err != nil {
		t.Fatalf("JoinPeer: %v", err)
	}

	var (
		listener      *trackingListener
		localIDCalls  atomic.Int32
		secondDone    = make(chan struct{})
		offlineEvents atomic.Int32
	)

	hub := NewHub(HubConfig{
		Auth: authSvc,
		LocalNodeIDFunc: func(context.Context) (string, error) {
			if localIDCalls.Add(1) == 2 {
				// Close the server-side socket for the replacement tunnel right after
				// FrameHello was read and before FrameHelloAck is written so writeEnvelopeLocked fails.
				if c := listener.connAt(1); c != nil {
					_ = c.Close()
				}
			}
			return "home-vm", nil
		},
	})
	t.Cleanup(func() { _ = hub.Close() })

	unsub := hub.SubscribeHubEvents(func(ev HubEvent) {
		if ev.Type == HubEventPeerOffline && ev.NodeID == "work-mac" {
			offlineEvents.Add(1)
		}
	})
	t.Cleanup(unsub)

	var connectCount atomic.Int32
	httpSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := connectCount.Add(1)
		if n == 2 {
			defer close(secondDone)
		}
		hub.HandlePeerConnect(w, r)
	}))
	listener = &trackingListener{Listener: httpSrv.Listener}
	httpSrv.Listener = listener
	httpSrv.Start()
	t.Cleanup(httpSrv.Close)

	wsURL := "ws" + httpSrv.URL[len("http"):]
	headers := http.Header{"Authorization": {"Bearer " + peerCred}}

	// 1. Connect previous live tunnel (epoch "e1") and serve RPC requests on it.
	prevConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		t.Fatalf("dial prev tunnel: %v", err)
	}
	t.Cleanup(func() { _ = prevConn.CloseNow() })

	hello1, _ := json.Marshal(Envelope{
		Type:    FrameHello,
		Payload: json.RawMessage(`{"nodeInfo":{"nodeId":"work-mac","nodeEpoch":"e1","name":"Work Mac","role":"node"}}`),
	})
	if err := prevConn.Write(ctx, websocket.MessageText, hello1); err != nil {
		t.Fatalf("write prev hello: %v", err)
	}
	_, rawAck, err := prevConn.Read(ctx)
	if err != nil {
		t.Fatalf("read prev hello.ack: %v", err)
	}
	var ack Envelope
	if err := json.Unmarshal(rawAck, &ack); err != nil || ack.Type != FrameHelloAck {
		t.Fatalf("expected hello.ack on prev tunnel, got %s (err=%v)", string(rawAck), err)
	}

	// Serve MethodShellSnapshot RPCs on prevConn.
	prevCtx, cancelPrev := context.WithCancel(context.Background())
	prevLoopDone := make(chan struct{})
	go func() {
		defer close(prevLoopDone)
		for {
			_, raw, rErr := prevConn.Read(prevCtx)
			if rErr != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(raw, &env) != nil {
				continue
			}
			if env.Type == FrameRPCRequest && env.Method == MethodShellSnapshot {
				payload, _ := marshalPayload(domain.ShellSnapshot{
					NodeID:    "work-mac",
					NodeEpoch: "e1",
					Seq:       42,
					Items:     []domain.SessionSummary{},
				})
				respRaw, _ := json.Marshal(Envelope{
					Type:    FrameRPCResponse,
					ID:      env.ID,
					Payload: payload,
				})
				_ = prevConn.Write(prevCtx, websocket.MessageText, respRaw)
			}
		}
	}()
	t.Cleanup(func() {
		cancelPrev()
		_ = prevConn.CloseNow()
		<-prevLoopDone
	})

	hub.mu.RLock()
	prevPC := hub.peers["work-mac"]
	hub.mu.RUnlock()
	if prevPC == nil {
		t.Fatal("expected prev tunnel to be registered in hub.peers")
	}

	snap1, err := hub.FetchShellSnapshot(ctx, "work-mac")
	if err != nil {
		t.Fatalf("initial RPC on prev tunnel failed: %v", err)
	}
	if snap1.NodeEpoch != "e1" || snap1.Seq != 42 {
		t.Fatalf("unexpected initial snapshot: %+v", snap1)
	}

	// 2. Dial replacement tunnel (epoch "e2"); its FrameHelloAck write fails deterministically.
	replConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		t.Fatalf("dial replacement tunnel: %v", err)
	}
	t.Cleanup(func() { _ = replConn.CloseNow() })

	hello2, _ := json.Marshal(Envelope{
		Type:    FrameHello,
		Payload: json.RawMessage(`{"nodeInfo":{"nodeId":"work-mac","nodeEpoch":"e2","name":"Work Mac","role":"node"}}`),
	})
	if err := replConn.Write(ctx, websocket.MessageText, hello2); err != nil {
		t.Fatalf("write replacement hello: %v", err)
	}

	select {
	case <-secondDone:
	case <-ctx.Done():
		t.Fatal("timed out waiting for failed replacement tunnel handler to return")
	}

	// 3. Verify prev is still registered in hub.peers with its original NodeInfo,
	// no offline event was emitted, and prev continues serving RPCs!
	hub.mu.RLock()
	curPC := hub.peers["work-mac"]
	curInfo := hub.lastInfo["work-mac"]
	hub.mu.RUnlock()

	if curPC != prevPC {
		t.Fatalf("expected hub.peers[work-mac] to be restored to prev (%p), got %p", prevPC, curPC)
	}
	if prevPC.isClosed() {
		t.Fatal("expected prev tunnel to remain open after replacement hello.ack write failure")
	}
	if curInfo.NodeEpoch != "e1" {
		t.Fatalf("expected hub.lastInfo[work-mac].NodeEpoch to be restored to e1, got %q", curInfo.NodeEpoch)
	}
	if offlineEvents.Load() != 0 {
		t.Fatalf("expected no HubEventPeerOffline during failed replacement, got %d", offlineEvents.Load())
	}

	snap2, err := hub.FetchShellSnapshot(ctx, "work-mac")
	if err != nil {
		t.Fatalf("post-rollback RPC on prev tunnel failed: %v", err)
	}
	if snap2.NodeEpoch != "e1" || snap2.Seq != 42 {
		t.Fatalf("unexpected post-rollback snapshot: %+v", snap2)
	}
}

func TestRevocationDetachesBothTunnelsBeforeAckFailureCanRollBack(t *testing.T) {
	for _, revokeFirst := range []bool{false, true} {
		hub := NewHub(HubConfig{})
		prev := newPeerConn(hub, "mac", "", nil, domain.NodeInfo{NodeEpoch: "e1"})
		next := newPeerConn(hub, "mac", "", nil, domain.NodeInfo{NodeEpoch: "e2"})
		next.handshaking = true
		next.previous = prev
		hub.peers["mac"] = next
		rollback := func() {
			if published, _ := hub.finishHandshake(next, net.ErrClosed); published {
				t.Fatal("failed hello.ack published the replacement")
			}
		}

		if !revokeFirst {
			rollback()
		}
		hub.mu.Lock()
		hub.detachPeerLocked("mac")
		hub.mu.Unlock()
		if revokeFirst {
			rollback()
		}
		if _, ok := hub.getPeer("mac"); ok || !prev.isClosed() {
			t.Fatalf("revocation left previous tunnel live (revokeFirst=%t)", revokeFirst)
		}
	}
}

func TestReplacedTunnelCannotBroadcastOrOverwriteCachedEpoch(t *testing.T) {
	hub := NewHub(HubConfig{})
	old := newPeerConn(hub, "mac", "", nil, domain.NodeInfo{NodeEpoch: "e1"})
	current := newPeerConn(hub, "mac", "", nil, domain.NodeInfo{NodeEpoch: "e2"})
	hub.peers["mac"] = current
	var published []string
	hub.SubscribeHubEvents(func(event HubEvent) {
		published = append(published, event.NodeEpoch)
	})
	current.handleIncoming(Envelope{Type: FrameShellSnapshot, Payload: json.RawMessage(`{"nodeEpoch":"e2"}`)})
	old.handleIncoming(Envelope{Type: FrameShellSnapshot, Payload: json.RawMessage(`{"nodeEpoch":"e1"}`)})
	old.handleIncoming(Envelope{Type: FrameShellDelta, Payload: json.RawMessage(`{"nodeEpoch":"e1"}`)})
	if len(published) != 1 || published[0] != "e2" || hub.lastInfo["mac"].NodeEpoch != "e2" {
		t.Fatalf("published epochs = %v; cached=%q", published, hub.lastInfo["mac"].NodeEpoch)
	}
}
