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
	wrap  func(net.Conn) net.Conn
}

func (l *trackingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if l.wrap != nil {
		c = l.wrap(c)
	}
	l.mu.Lock()
	l.conns = append(l.conns, c)
	l.mu.Unlock()
	return c, nil
}

type helloAckGate struct {
	net.Conn
	ctx     context.Context
	armed   atomic.Bool
	started chan struct{}
	release chan error
}

func (g *helloAckGate) Write(p []byte) (int, error) {
	if g.armed.Swap(false) {
		close(g.started)
		select {
		case err := <-g.release:
			if err != nil {
				_ = g.Close()
				return 0, err
			}
		case <-g.ctx.Done():
			return 0, g.ctx.Err()
		}
	}
	return g.Conn.Write(p)
}

func TestPeerVisibilityWaitsForHelloAck(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	authSvc := auth.NewService(auth.Config{Store: st})
	_, token, err := authSvc.CreatePeerInvite(ctx, "Work Mac", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	const peerID = "work-mac"
	_, cred, err := authSvc.JoinPeer(ctx, token, peerID, "Work Mac")
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub(HubConfig{Auth: authSvc})
	t.Cleanup(func() { _ = hub.Close() })
	var offlineEvents atomic.Int32
	t.Cleanup(hub.SubscribeHubEvents(func(event HubEvent) {
		if event.Type == HubEventPeerOffline && event.NodeID == peerID {
			offlineEvents.Add(1)
		}
	}))
	finished := make(chan struct{}, 4)
	accepted := make(chan *helloAckGate, 4)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { finished <- struct{}{} }()
		hub.HandlePeerConnect(w, r)
	}))
	srv.Listener = &trackingListener{Listener: srv.Listener, wrap: func(conn net.Conn) net.Conn {
		gate := &helloAckGate{Conn: conn, ctx: ctx, started: make(chan struct{}), release: make(chan error, 1)}
		accepted <- gate
		return gate
	}}
	srv.Start()
	t.Cleanup(srv.Close)

	requireVisible := func(want domain.NodeState, epoch string) {
		t.Helper()
		online := hub.OnlineNodeIDs()
		if want == domain.NodeStateOffline {
			if len(online) != 0 {
				t.Errorf("provisional peer appeared online: %+v", online)
			}
		} else if len(online) != 1 || online[0].NodeID != peerID || online[0].State != want || online[0].NodeEpoch != epoch {
			t.Errorf("online peers = %+v, want %s at epoch %q", online, peerID, epoch)
		}
		peers, err := hub.ListPeerNodes(ctx)
		if err != nil || len(peers) != 1 || peers[0].NodeID != peerID || peers[0].State != want || peers[0].NodeEpoch != epoch {
			t.Errorf("all peers = %+v (%v), want %s at epoch %q in state %s", peers, err, peerID, epoch, want)
		}
	}
	connect := func(epoch string) (*websocket.Conn, *helloAckGate) {
		t.Helper()
		wsURL := "ws" + srv.URL[len("http"):]
		headers := http.Header{"Authorization": {"Bearer " + cred}}
		conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		gate := <-accepted
		gate.armed.Store(true)
		payload, _ := marshalPayload(helloPayload{NodeInfo: domain.NodeInfo{NodeEpoch: epoch}})
		raw, _ := json.Marshal(Envelope{Type: FrameHello, Payload: payload})
		if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
			t.Fatal(err)
		}
		select {
		case <-gate.started:
		case <-ctx.Done():
			t.Fatalf("wait for hello.ack write at epoch %q: %v", epoch, ctx.Err())
		}
		return conn, gate
	}
	failAck := func(gate *helloAckGate) {
		t.Helper()
		gate.release <- net.ErrClosed
		select {
		case <-finished:
		case <-ctx.Done():
			t.Fatalf("wait for failed handshake: %v", ctx.Err())
		}
		if got := offlineEvents.Load(); got != 0 {
			t.Fatalf("failed handshake published %d offline events", got)
		}
	}
	readFrame := func(conn *websocket.Conn, want FrameType) {
		t.Helper()
		_, raw, err := conn.Read(ctx)
		var frame Envelope
		if err != nil || json.Unmarshal(raw, &frame) != nil || frame.Type != want {
			t.Fatalf("read %q: %s (%v)", want, raw, err)
		}
	}
	finishAck := func(conn *websocket.Conn, gate *helloAckGate) {
		t.Helper()
		gate.release <- nil
		readFrame(conn, FrameHelloAck)
		readFrame(conn, FrameSubShellStart)
	}
	respond := func(conn *websocket.Conn, epoch string) {
		go func() {
			for {
				_, raw, err := conn.Read(ctx)
				if err != nil {
					return
				}
				var request Envelope
				if json.Unmarshal(raw, &request) != nil {
					continue
				}
				var response Envelope
				switch {
				case request.Type == FrameRPCRequest && request.Method == MethodShellSnapshot:
					response.Type = FrameRPCResponse
					response.Payload, _ = marshalPayload(domain.ShellSnapshot{NodeEpoch: epoch, Seq: 42})
				case request.Type == FrameSubSessionStart:
					response.Type = FrameSessionSnapshot
					response.Payload, _ = marshalPayload(domain.SessionSnapshot{NodeEpoch: epoch})
				default:
					continue
				}
				response.ID = request.ID
				raw, _ = json.Marshal(response)
				if conn.Write(ctx, websocket.MessageText, raw) != nil {
					return
				}
			}
		}()
	}
	type snapshotResult struct {
		snapshot domain.ShellSnapshot
		err      error
	}
	fetchSnapshot := func() <-chan snapshotResult {
		result := make(chan snapshotResult, 1)
		go func() {
			snapshot, err := hub.FetchShellSnapshot(ctx, peerID)
			result <- snapshotResult{snapshot, err}
		}()
		return result
	}
	requireSnapshot := func(result snapshotResult, epoch string) {
		t.Helper()
		if result.err != nil || result.snapshot.NodeID != peerID || result.snapshot.NodeEpoch != epoch || result.snapshot.Seq != 42 {
			t.Fatalf("shell snapshot = %+v (%v), want node %q at %q/42", result.snapshot, result.err, peerID, epoch)
		}
	}

	_, first := connect("e1")
	requireVisible(domain.NodeStateOffline, "")
	failAck(first)
	requireVisible(domain.NodeStateOffline, "")

	prev, live := connect("e2")
	requireVisible(domain.NodeStateOffline, "")
	finishAck(prev, live)
	respond(prev, "e2")
	requireVisible(domain.NodeStateOnline, "e2")
	requireSnapshot(<-fetchSnapshot(), "e2")

	_, failedReplacement := connect("e3")
	requireVisible(domain.NodeStateOnline, "e2")
	result := fetchSnapshot()
	select {
	case snapshot := <-result:
		requireSnapshot(snapshot, "e2")
	case <-time.After(2 * time.Second):
		failAck(failedReplacement)
		t.Fatalf("snapshot RPC waited for the replacement hello.ack and completed after rollback: %v", (<-result).err)
	}
	sub, err := hub.SubscribeSession(ctx, peerID, "session", "", 0)
	if err != nil {
		t.Fatalf("session subscription during replacement: %v", err)
	}
	if init := sub.Initial(); init.NodeID != peerID || init.NodeEpoch != "e2" || init.Snapshot == nil {
		t.Errorf("unexpected session subscription initial state: %+v", init)
	}
	sub.Close()
	failAck(failedReplacement)
	requireVisible(domain.NodeStateOnline, "e2")
	requireSnapshot(<-fetchSnapshot(), "e2")

	next, replacement := connect("e4")
	requireVisible(domain.NodeStateOnline, "e2")
	finishAck(next, replacement)
	respond(next, "e4")
	requireVisible(domain.NodeStateOnline, "e4")
	requireSnapshot(<-fetchSnapshot(), "e4")

	last, pendingAck := connect("e5")
	hub.mu.RLock()
	provisional := hub.peers[peerID]
	previous := provisional.previous
	hub.mu.RUnlock()
	_ = next.CloseNow()
	select {
	case <-previous.ctx.Done():
	case <-ctx.Done():
		t.Fatal("previous tunnel did not close during replacement")
	}
	requireVisible(domain.NodeStateOffline, "e4")
	result = fetchSnapshot()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		provisional.mu.Lock()
		queued := len(provisional.pendingRPC) == 1
		provisional.mu.Unlock()
		if queued {
			break
		}
		select {
		case snapshot := <-result:
			t.Fatalf("RPC completed before hello.ack: %v", snapshot.err)
		case <-ctx.Done():
			t.Fatal("RPC did not queue behind hello.ack after previous tunnel closed")
		case <-ticker.C:
		}
	}
	pendingAck.release <- nil
	readFrame(last, FrameHelloAck)
	respond(last, "e5")
	requireSnapshot(<-result, "e5")
	requireVisible(domain.NodeStateOnline, "e5")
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

	st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "hub.db"), store.WithNodeID("home-vm"))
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

type blockingVerifyPeerStore struct {
	domain.AuthPeerStore
	onSecondVerify func()
	verifyCalls    atomic.Int32
}

func (s *blockingVerifyPeerStore) VerifyPeerCredential(ctx context.Context, credentialHash string) (*domain.Peer, error) {
	peer, err := s.AuthPeerStore.VerifyPeerCredential(ctx, credentialHash)
	if s.verifyCalls.Add(1) == 2 && s.onSecondVerify != nil {
		s.onSecondVerify()
	}
	return peer, err
}

func TestDisconnectPeerBindingSerializesWithHandshakeAndRevokeOrders(t *testing.T) {
	for _, tc := range []struct {
		name               string
		revokeBeforeVerify bool
	}{
		{name: "revoke_after_verify_before_register", revokeBeforeVerify: false},
		{name: "revoke_before_verify", revokeBeforeVerify: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "hub.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })

			verifyEntered := make(chan struct{})
			verifyRelease := make(chan struct{})
			wrappedStore := &blockingVerifyPeerStore{AuthPeerStore: st}
			if !tc.revokeBeforeVerify {
				wrappedStore.onSecondVerify = func() {
					close(verifyEntered)
					<-verifyRelease
				}
			}

			authSvc := auth.NewService(auth.Config{Store: wrappedStore})
			_, token, err := authSvc.CreatePeerInvite(ctx, "Work Mac", 5*time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			const peerID = "work-mac"
			_, cred, err := authSvc.JoinPeer(ctx, token, peerID, "Work Mac")
			if err != nil {
				t.Fatal(err)
			}
			bindingID := domain.PeerBindingID(auth.HashToken(cred))

			hub := NewHub(HubConfig{Auth: authSvc, WriteTimeout: time.Second})
			t.Cleanup(func() { _ = hub.Close() })

			served := make(chan struct{}, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() { served <- struct{}{} }()
				hub.HandlePeerConnect(w, r)
			}))
			t.Cleanup(srv.Close)

			wsURL := "ws" + srv.URL[len("http"):]
			conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": []string{"Bearer " + cred}},
			})
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer func() { _ = conn.CloseNow() }()

			if tc.revokeBeforeVerify {
				if err := st.RevokePeer(ctx, peerID); err != nil {
					t.Fatal(err)
				}
				hub.DisconnectPeerBinding(peerID, bindingID)
			}

			helloPayloadBytes, _ := marshalPayload(helloPayload{
				NodeInfo: domain.NodeInfo{NodeID: peerID, NodeEpoch: "e1"},
			})
			rawHello, _ := json.Marshal(Envelope{Type: FrameHello, Payload: helloPayloadBytes})
			if err := conn.Write(ctx, websocket.MessageText, rawHello); err != nil {
				t.Fatalf("write hello: %v", err)
			}
			go func() {
				for {
					if _, _, err := conn.Read(ctx); err != nil {
						return
					}
				}
			}()

			if !tc.revokeBeforeVerify {
				select {
				case <-verifyEntered:
				case <-ctx.Done():
					t.Fatal("timed out waiting for second VerifyPeerCredential")
				}
				if err := st.RevokePeer(ctx, peerID); err != nil {
					t.Fatal(err)
				}
				disconnectDone := make(chan struct{})
				go func() {
					defer close(disconnectDone)
					hub.DisconnectPeerBinding(peerID, bindingID)
				}()
				// Give DisconnectPeerBinding a moment to race against servePeerConn.
				time.Sleep(30 * time.Millisecond)
				close(verifyRelease)
				select {
				case <-disconnectDone:
				case <-time.After(3 * time.Second):
					t.Fatal("DisconnectPeerBinding hung")
				}
			}

			// Peer handler must exit promptly and hub must not keep the revoked peer online.
			select {
			case <-served:
			case <-time.After(3 * time.Second):
				t.Fatal("servePeerConn did not exit after DisconnectPeerBinding")
			}
			if _, ok := hub.getPeer(peerID); ok {
				t.Fatal("revoked peer remained registered in hub.peers")
			}
			if online := hub.OnlineNodeIDs(); len(online) != 0 {
				t.Fatalf("revoked peer remained online: %+v", online)
			}
		})
	}
}

type countingNodeInfoEngine struct {
	domain.EngineService
	nodeInfoCalls atomic.Int32
}

func (e *countingNodeInfoEngine) NodeInfo(context.Context) (domain.NodeInfo, error) {
	e.nodeInfoCalls.Add(1)
	return domain.NodeInfo{NodeID: "hub-local", NodeEpoch: "hub-e1"}, nil
}

func TestStoppedPeerConnRejectsIncomingResponderFramesWithoutWaiting(t *testing.T) {
	eng := &countingNodeInfoEngine{}
	hub := NewHub(HubConfig{Engine: eng, WriteTimeout: time.Second})
	pc := newPeerConn(hub, "work-mac", "cred-1", nil, domain.NodeInfo{NodeID: "work-mac", NodeEpoch: "e1"})
	pc.attachResponder(eng, true, false)

	if !pc.stop() {
		t.Fatal("expected first stop() to return true")
	}

	// Neither text RPC nor binary RPC frame may be accepted after stop().
	rpcEnv := Envelope{Type: FrameRPCRequest, ID: "rpc-1", Method: MethodNodeInfo}
	if handled := pc.responder.handleFrame(context.Background(), rpcEnv, &pc.responderWG); handled {
		t.Fatal("stopped responder accepted text RPC frame")
	}
	pc.responder.handleBinaryRPC(context.Background(), rpcEnv, []byte("payload"), &pc.responderWG)
	pc.responderWG.Wait()
	if got := eng.nodeInfoCalls.Load(); got != 0 {
		t.Fatalf("engine NodeInfo called %d times after stop, want 0", got)
	}
}

func TestDisconnectPeerBindingPreservesReplacementBinding(t *testing.T) {
	hub := NewHub(HubConfig{WriteTimeout: time.Second})
	const peerID = "work-mac"
	oldCred := "cred-old-binding"
	newCred := "cred-new-binding"
	oldBindingID := domain.PeerBindingID(auth.HashToken(oldCred))

	oldPC := newPeerConn(hub, peerID, oldCred, nil, domain.NodeInfo{NodeID: peerID, NodeEpoch: "e1"})
	newPC := newPeerConn(hub, peerID, newCred, nil, domain.NodeInfo{NodeID: peerID, NodeEpoch: "e2"})
	newPC.handshaking = true
	newPC.previous = oldPC
	hub.peers[peerID] = newPC

	// Revoking the old binding must stop oldPC, detach it from newPC.previous,
	// and keep newPC registered and open.
	hub.DisconnectPeerBinding(peerID, oldBindingID)
	if !oldPC.isClosed() {
		t.Fatal("expected old binding tunnel to be stopped")
	}
	if newPC.isClosed() {
		t.Fatal("replacement binding tunnel was unexpectedly stopped")
	}
	hub.mu.RLock()
	cur := hub.peers[peerID]
	prev := cur.previous
	hub.mu.RUnlock()
	if cur != newPC || prev != nil {
		t.Fatalf("unexpected peer slot after old-binding revoke: cur=%p prev=%p", cur, prev)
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

func TestReplacementWaitsForAcceptedShellRemoval(t *testing.T) {
	hub := NewHub(HubConfig{})
	old := newPeerConn(hub, "mac", "", nil, domain.NodeInfo{NodeEpoch: "e1"})
	next := newPeerConn(hub, "mac", "", nil, domain.NodeInfo{NodeEpoch: "e2"})
	next.handshaking, next.previous = true, old
	hub.peers["mac"] = next
	old.handleIncoming(Envelope{Type: FrameShellSnapshot, Payload: json.RawMessage(`{"nodeEpoch":"e1","seq":10}`)})

	entered := make(chan HubEvent, 1)
	release := make(chan struct{})
	hub.SubscribeHubEvents(func(event HubEvent) {
		entered <- event
		<-release
	})
	go old.handleIncoming(Envelope{Type: FrameShellDelta, Payload: json.RawMessage(`{"nodeEpoch":"e1","seq":11,"removedIds":["session"]}`)})
	select {
	case event := <-entered:
		if _, ok := event.RemovedSessionIDs["session"]; !ok {
			close(release)
			t.Fatalf("deletion not recognized: %v", event.RemovedSessionIDs)
		}
	case <-time.After(time.Second):
		close(release)
		t.Fatal("shell removal was not dispatched")
	}

	started, published := make(chan struct{}), make(chan bool, 1)
	go func() {
		close(started)
		ok, _ := hub.finishHandshake(next, nil)
		published <- ok
	}()
	<-started
	select {
	case <-published:
		close(release)
		t.Fatal("replacement became visible during the previous tunnel's removal dispatch")
	case <-time.After(100 * time.Millisecond):
		close(release)
	}
	select {
	case ok := <-published:
		if !ok {
			t.Fatal("replacement not published after dispatch finished")
		}
	case <-time.After(time.Second):
		t.Fatal("replacement blocked after dispatch finished")
	}
	old.handleIncoming(Envelope{Type: FrameShellDelta, Payload: json.RawMessage(`{"nodeEpoch":"e1","seq":12,"removedIds":["session"]}`)})
	if len(entered) != 0 {
		t.Fatal("replaced tunnel delivered a removal")
	}
}

func TestListPeerNodesPreservesSupportsCommandIntakeWhenOffline(t *testing.T) {
	ctx := t.Context()
	st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	authSvc := auth.NewService(auth.Config{Store: st})
	_, token, err := authSvc.CreatePeerInvite(ctx, "Work Mac", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := authSvc.JoinPeer(ctx, token, "inbound-peer", "Work Mac"); err != nil {
		t.Fatal(err)
	}

	hub := NewHub(HubConfig{
		Auth: authSvc,
		OutboundLister: func() []domain.NodeInfo {
			return []domain.NodeInfo{{NodeID: "outbound-hub", Name: "Outbound Hub"}}
		},
	})
	t.Cleanup(func() { _ = hub.Close() })

	hub.mu.Lock()
	hub.lastInfo["inbound-peer"] = domain.NodeInfo{
		NodeID:                "inbound-peer",
		NodeEpoch:             "e-in",
		SupportsCommandIntake: true,
	}
	hub.lastInfo["outbound-hub"] = domain.NodeInfo{
		NodeID:                "outbound-hub",
		NodeEpoch:             "e-out",
		SupportsCommandIntake: true,
	}
	hub.mu.Unlock()

	nodes, err := hub.ListPeerNodes(ctx)
	if err != nil {
		t.Fatalf("ListPeerNodes: %v", err)
	}
	byID := make(map[string]domain.NodeInfo, len(nodes))
	for _, n := range nodes {
		byID[n.NodeID] = n
	}
	for _, id := range []string{"inbound-peer", "outbound-hub"} {
		n, ok := byID[id]
		if !ok {
			t.Fatalf("missing offline peer %q in %+v", id, nodes)
		}
		if n.State != domain.NodeStateOffline || !n.SupportsCommandIntake {
			t.Fatalf("offline peer %q = %+v, want offline with SupportsCommandIntake=true", id, n)
		}
	}
}
