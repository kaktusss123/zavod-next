package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/atlassian"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

type runningNode struct {
	dataDir string
	name    string
	role    domain.NodeRole
	addr    string
	baseURL string

	atlassian *atlassian.Service
	store     *store.Store
	engine    *engine.Engine
	driver    *scriptedDriver
	srv       *transport.Server
	httpSrv   *http.Server
	ln        net.Listener
	doneCh    chan struct{}
}

func startRealServerNode(t *testing.T, dataDir, name string, role domain.NodeRole, listenAddr string, atlasTransport ...http.RoundTripper) *runningNode {
	t.Helper()
	ctx := context.Background()

	st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.sqlite"))
	if err != nil {
		t.Fatalf("store.OpenSeeded(%s): %v", name, err)
	}

	drv := newScriptedDriver("codex")
	var rt http.RoundTripper
	if len(atlasTransport) > 0 {
		rt = atlasTransport[0]
	}
	atlas := atlassian.New(dataDir, rt)
	eng, err := engine.New(engine.Config{
		Atlassian:     atlas,
		NodeName:      name,
		NodeRole:      role,
		Store:         st,
		Workspace:     workspace.New(dataDir),
		Drivers:       map[string]domain.HarnessDriver{drv.Name(): drv},
		ProcessKiller: &recordingKiller{},
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("engine.New(%s): %v", name, err)
	}
	if err := eng.Start(ctx); err != nil {
		_ = st.Close()
		t.Fatalf("engine.Start(%s): %v", name, err)
	}

	srv, err := transport.NewServer(transport.Config{
		Engine:           eng,
		AuthStore:        st,
		PeerPingInterval: 5 * time.Second,
	})
	if err != nil {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
		t.Fatalf("transport.NewServer(%s): %v", name, err)
	}

	var ln net.Listener
	for range 20 {
		ln, err = net.Listen("tcp", listenAddr)
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		_ = srv.Close()
		_ = eng.Shutdown(ctx)
		_ = st.Close()
		t.Fatalf("net.Listen(%s, %s): %v", name, listenAddr, err)
	}

	httpSrv := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: 5 * time.Second,
	}
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		_ = httpSrv.Serve(ln)
	}()

	return &runningNode{
		atlassian: atlas,
		dataDir:   dataDir,
		name:      name,
		role:      role,
		addr:      ln.Addr().String(),
		baseURL:   "http://" + ln.Addr().String(),
		store:     st,
		engine:    eng,
		driver:    drv,
		srv:       srv,
		httpSrv:   httpSrv,
		ln:        ln,
		doneCh:    doneCh,
	}
}

func (n *runningNode) stop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_ = n.httpSrv.Shutdown(ctx)
	_ = n.srv.Close()
	_ = n.engine.Shutdown(ctx)
	_ = n.store.Close()
	<-n.doneCh
}

type nodeCursor struct {
	epoch string
	seq   int64
}

type wsObserver struct {
	conn   *websocket.Conn
	cancel context.CancelFunc
	done   chan struct{}

	mu              sync.Mutex
	nodeStates      map[string]api.NodeState
	shellCursors    map[string]nodeCursor
	shellItems      map[string]map[string]api.SessionSummary
	shellDeltaCount int
	sessionCursors  map[string]nodeCursor
	sessionSnapCnt  int
	sessionEvents   map[int64]api.StreamEvent
	sessionOrder    []int64
	duplicateSeqs   []int64
	latestSnapshot  *api.SessionSnapshotState
}

func dialWSObserver(t *testing.T, baseURL string) *wsObserver {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	wsURL := "ws" + baseURL[len("http"):] + "/api/ws"
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		cancel()
		t.Fatalf("dial ws %s: %v", wsURL, err)
	}
	conn.SetReadLimit(16 << 20)

	obs := &wsObserver{
		conn:           conn,
		cancel:         cancel,
		done:           make(chan struct{}),
		nodeStates:     make(map[string]api.NodeState),
		shellCursors:   make(map[string]nodeCursor),
		shellItems:     make(map[string]map[string]api.SessionSummary),
		sessionCursors: make(map[string]nodeCursor),
		sessionEvents:  make(map[int64]api.StreamEvent),
	}
	go obs.readLoop(ctx)
	return obs
}

func (o *wsObserver) send(t *testing.T, frame any) {
	t.Helper()
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("marshal ws frame: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := o.conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatalf("write ws frame: %v", err)
	}
}

func (o *wsObserver) close() {
	o.cancel()
	_ = o.conn.Close(websocket.StatusNormalClosure, "test done")
	<-o.done
}

func (o *wsObserver) readLoop(ctx context.Context) {
	defer close(o.done)
	for {
		_, raw, err := o.conn.Read(ctx)
		if err != nil {
			return
		}
		var envelope struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			continue
		}

		o.mu.Lock()
		switch envelope.Type {
		case string(api.NodeStatusFrameTypeNodeStatus):
			var f api.NodeStatusFrame
			if json.Unmarshal(raw, &f) == nil {
				o.nodeStates[f.NodeId] = f.State
			}

		case string(api.ShellSnapshotFrameTypeShellSnapshot):
			var f api.ShellSnapshotFrame
			if json.Unmarshal(raw, &f) == nil {
				o.shellCursors[f.NodeId] = nodeCursor{epoch: f.NodeEpoch, seq: f.Seq}
				items := make(map[string]api.SessionSummary, len(f.Items))
				for _, it := range f.Items {
					items[it.Id] = it
				}
				o.shellItems[f.NodeId] = items
			}

		case string(api.ShellDeltaFrameTypeShellDelta):
			var f api.ShellDeltaFrame
			if json.Unmarshal(raw, &f) == nil {
				cur := o.shellCursors[f.NodeId]
				if cur.epoch == f.NodeEpoch && f.Seq > cur.seq {
					o.shellCursors[f.NodeId] = nodeCursor{epoch: f.NodeEpoch, seq: f.Seq}
					o.shellDeltaCount++
					items := o.shellItems[f.NodeId]
					if items == nil {
						items = make(map[string]api.SessionSummary)
						o.shellItems[f.NodeId] = items
					}
					for _, up := range f.Upserts {
						items[up.Id] = up
					}
					for _, rem := range f.RemovedIds {
						delete(items, rem)
					}
				}
			}

		case string(api.SessionSnapshotFrameTypeSessionSnapshot):
			var f api.SessionSnapshotFrame
			if json.Unmarshal(raw, &f) == nil {
				key := f.NodeId + "/" + f.SessionId
				o.sessionCursors[key] = nodeCursor{epoch: f.NodeEpoch, seq: f.Seq}
				o.sessionSnapCnt++
				stCopy := f.State
				o.latestSnapshot = &stCopy
				o.sessionEvents = make(map[int64]api.StreamEvent, len(f.State.Events))
				o.sessionOrder = o.sessionOrder[:0]
				for _, ev := range f.State.Events {
					if _, dup := o.sessionEvents[ev.Seq]; dup {
						o.duplicateSeqs = append(o.duplicateSeqs, ev.Seq)
					}
					o.sessionEvents[ev.Seq] = ev
					o.sessionOrder = append(o.sessionOrder, ev.Seq)
				}
			}

		case string(api.SessionEventsFrameTypeSessionEvents):
			var f api.SessionEventsFrame
			if json.Unmarshal(raw, &f) == nil {
				key := f.NodeId + "/" + f.SessionId
				cur := o.sessionCursors[key]
				for _, ev := range f.Events {
					if ev.Seq <= cur.seq {
						o.duplicateSeqs = append(o.duplicateSeqs, ev.Seq)
						continue
					}
					cur = nodeCursor{epoch: f.NodeEpoch, seq: ev.Seq}
					o.sessionCursors[key] = cur
					if _, dup := o.sessionEvents[ev.Seq]; dup {
						o.duplicateSeqs = append(o.duplicateSeqs, ev.Seq)
					}
					o.sessionEvents[ev.Seq] = ev
					o.sessionOrder = append(o.sessionOrder, ev.Seq)
				}
			}
		}
		o.mu.Unlock()
	}
}

func (o *wsObserver) userAndAssistantTexts() (users []string, assistants []string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, seq := range o.sessionOrder {
		ev := o.sessionEvents[seq]
		disc, err := ev.Payload.Discriminator()
		if err != nil || disc != string(api.MessageEventPayloadKindMessage) {
			continue
		}
		msg, err := ev.Payload.AsMessageEventPayload()
		if err != nil {
			continue
		}
		switch msg.Role {
		case api.MessageEventPayloadRoleUser:
			users = append(users, msg.Text)
		case api.MessageEventPayloadRoleAssistant:
			assistants = append(assistants, msg.Text)
		}
	}
	return users, assistants
}

func httpJSON(t *testing.T, method, url string, idempotencyKey string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, url, r)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, url, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response %s %s: %v", method, url, err)
	}
	return resp.StatusCode, out
}

func startPeerTunnel(t *testing.T, hubURL, cred string, eng domain.EngineService) (*peer.Client, func()) {
	t.Helper()
	pc, err := peer.NewClient(peer.ClientConfig{
		HubURL:      hubURL,
		Credential:  cred,
		Engine:      eng,
		BaseBackoff: 30 * time.Millisecond,
		MaxBackoff:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("peer.NewClient: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = pc.Run(ctx)
	}()

	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()
	if err := pc.WaitConnected(waitCtx); err != nil {
		cancel()
		<-done
		t.Fatalf("peer WaitConnected: %v", err)
	}
	return pc, func() {
		cancel()
		<-done
	}
}

func strPtr(s string) *string { return &s }

func containsExact(items []string, target string) bool {
	return countExact(items, target) > 0
}

func countExact(items []string, target string) int {
	n := 0
	for _, it := range items {
		if it == target {
			n++
		}
	}
	return n
}

// faultyTCPProxy forwards TCP connections to targetAddr and allows tests to cleanly
// sever active transport connections and block reconnects during a simulated outage
// while a single peer.Client.Run(ctx) runs continuously.
type faultyTCPProxy struct {
	targetAddr string
	ln         net.Listener
	baseURL    string

	mu      sync.Mutex
	blocked bool
	closed  bool
	conns   map[net.Conn]struct{}
	wg      sync.WaitGroup
}

func startFaultyTCPProxy(t *testing.T, targetAddr string) *faultyTCPProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("proxy net.Listen: %v", err)
	}
	p := &faultyTCPProxy{
		targetAddr: targetAddr,
		ln:         ln,
		baseURL:    "http://" + ln.Addr().String(),
		conns:      make(map[net.Conn]struct{}),
	}
	p.wg.Add(1)
	go p.acceptLoop()
	t.Cleanup(p.Close)
	return p
}

func (p *faultyTCPProxy) Cut() {
	p.mu.Lock()
	p.blocked = true
	active := make([]net.Conn, 0, len(p.conns))
	for c := range p.conns {
		active = append(active, c)
	}
	p.mu.Unlock()

	for _, c := range active {
		_ = c.Close()
	}
}

func (p *faultyTCPProxy) Restore() {
	p.mu.Lock()
	p.blocked = false
	p.mu.Unlock()
}

func (p *faultyTCPProxy) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.blocked = true
	active := make([]net.Conn, 0, len(p.conns))
	for c := range p.conns {
		active = append(active, c)
	}
	p.mu.Unlock()

	_ = p.ln.Close()
	for _, c := range active {
		_ = c.Close()
	}
	p.wg.Wait()
}

func (p *faultyTCPProxy) acceptLoop() {
	defer p.wg.Done()
	for {
		clientConn, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		if p.closed || p.blocked {
			p.mu.Unlock()
			_ = clientConn.Close()
			continue
		}
		p.wg.Add(1)
		p.mu.Unlock()

		go p.proxyConn(clientConn)
	}
}

func (p *faultyTCPProxy) proxyConn(clientConn net.Conn) {
	defer p.wg.Done()

	upstreamConn, err := net.DialTimeout("tcp", p.targetAddr, 2*time.Second)
	if err != nil {
		_ = clientConn.Close()
		return
	}

	p.mu.Lock()
	if p.closed || p.blocked {
		p.mu.Unlock()
		_ = clientConn.Close()
		_ = upstreamConn.Close()
		return
	}
	p.conns[clientConn] = struct{}{}
	p.conns[upstreamConn] = struct{}{}
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		delete(p.conns, clientConn)
		delete(p.conns, upstreamConn)
		p.mu.Unlock()
		_ = clientConn.Close()
		_ = upstreamConn.Close()
	}()

	var copyWG sync.WaitGroup
	copyWG.Add(2)
	go func() {
		defer copyWG.Done()
		_, _ = io.Copy(upstreamConn, clientConn)
		_ = upstreamConn.Close()
	}()
	go func() {
		defer copyWG.Done()
		_, _ = io.Copy(clientConn, upstreamConn)
		_ = clientConn.Close()
	}()
	copyWG.Wait()
}
