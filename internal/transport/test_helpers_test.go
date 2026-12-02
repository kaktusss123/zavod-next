package transport_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

type fakeDriver struct {
	name string
}

func (d *fakeDriver) Name() string { return d.name }

func (d *fakeDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{
		Harness:              d.name,
		SupportsSteer:        true,
		SupportsThinking:     true,
		SupportsNativeResume: true,
		SupportsSubagents:    false,
		DialogAnswerMode:     domain.DialogAckModeWrittenToStdin,
		Models:               []domain.ModelInfo{{ID: "test-model", DisplayName: "Test Model"}},
		PermissionModes:      []string{"default"},
	}, nil
}

func (d *fakeDriver) Start(
	_ context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	if onSpawned != nil {
		if err := onSpawned(domain.RuntimeLease{
			SessionID:       spec.SessionID,
			LaunchAttemptID: spec.LaunchAttemptID,
			PID:             1001,
			PGID:            1001,
			StartedAt:       time.Now().UTC(),
		}); err != nil {
			return nil, err
		}
	}
	return &fakeDriverSession{
		sessionID: spec.SessionID,
		sink:      sink,
	}, nil
}

type fakeDriverSession struct {
	sessionID string
	sink      domain.DriverEventSink
}

func (s *fakeDriverSession) PID() int                { return 1001 }
func (s *fakeDriverSession) PGID() int               { return 1001 }
func (s *fakeDriverSession) NativeSessionID() string { return "native-" + s.sessionID }

func (s *fakeDriverSession) SendInput(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "guard_rejected", Err: err}
		}
	}

	// Emit assistant reply and turn completion asynchronously after delivery finishes.
	go func() {
		time.Sleep(15 * time.Millisecond)
		msgPayload, _ := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage,
			Role: "assistant",
			Text: "reply:" + input.Text,
		})
		_ = s.sink.OnEvent(context.Background(), domain.NewStreamEvent{
			StreamID:    s.sessionID + ":root",
			TurnID:      input.TurnID,
			Kind:        domain.StreamEventKindMessage,
			PayloadJSON: msgPayload,
			CreatedAt:   time.Now().UTC(),
		})

		turnPayload, _ := json.Marshal(domain.TurnEventPayload{
			Kind:   domain.StreamEventKindTurn,
			Status: domain.TurnStatusCompleted,
		})
		_ = s.sink.OnEvent(context.Background(), domain.NewStreamEvent{
			StreamID:    s.sessionID + ":root",
			TurnID:      input.TurnID,
			Kind:        domain.StreamEventKindTurn,
			PayloadJSON: turnPayload,
			CreatedAt:   time.Now().UTC(),
		})
	}()

	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *fakeDriverSession) Steer(_ context.Context, _ domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *fakeDriverSession) RespondDialog(_ context.Context, _ string, _ []byte, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *fakeDriverSession) StopTurn(context.Context) error { return nil }
func (s *fakeDriverSession) Close(context.Context) error    { return nil }

type testNode struct {
	store  *store.Store
	engine *engine.Engine
	nodeID string
}

func newTestNode(t *testing.T, nodeID, name string, role domain.NodeRole) *testNode {
	t.Helper()
	return newTestNodeWithShellBuffer(t, nodeID, name, role, 0)
}

func newTestNodeWithShellBuffer(t *testing.T, nodeID, name string, role domain.NodeRole, shellBuffer int) *testNode {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), nodeID+".db"), store.WithNodeID(nodeID))
	if err != nil {
		t.Fatalf("open store %s: %v", nodeID, err)
	}
	eng, err := engine.New(engine.Config{
		Store:                 st,
		NodeName:              name,
		NodeRole:              role,
		ShellSubscriberBuffer: shellBuffer,
		Drivers: map[string]domain.HarnessDriver{
			"codex": &fakeDriver{name: "codex"},
		},
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("new engine %s: %v", nodeID, err)
	}
	if err := eng.Start(context.Background()); err != nil {
		_ = st.Close()
		t.Fatalf("start engine %s: %v", nodeID, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	})
	return &testNode{store: st, engine: eng, nodeID: nodeID}
}

// blockingInputEngine wraps a domain.EngineService to intercept SubmitInput for testing mid-flight 502s.
type blockingInputEngine struct {
	domain.EngineService
	mu        sync.Mutex
	calls     int
	enteredCh chan struct{}
	releaseCh chan struct{}
}

func (b *blockingInputEngine) SubmitInput(ctx context.Context, cmd domain.SubmitInputCmd) (domain.SubmitInputResult, error) {
	b.mu.Lock()
	b.calls++
	b.mu.Unlock()
	if b.enteredCh != nil {
		select {
		case b.enteredCh <- struct{}{}:
		default:
		}
	}
	if b.releaseCh != nil {
		select {
		case <-b.releaseCh:
		case <-ctx.Done():
			return domain.SubmitInputResult{}, ctx.Err()
		}
	}
	return b.EngineService.SubmitInput(ctx, cmd)
}

func (b *blockingInputEngine) callCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

func dialBrowserWS(t *testing.T, httpServer *httptest.Server) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + httpServer.URL[len("http"):] + "/api/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial browser ws: %v", err)
	}
	conn.SetReadLimit(16 << 20)
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "test done") })
	return conn
}

type smallWriteBufListener struct {
	net.Listener
	writeBufBytes int
}

func (l *smallWriteBufListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetWriteBuffer(l.writeBufBytes)
	}
	return conn, nil
}

func newSmallWriteBufHTTPServer(t *testing.T, handler http.Handler, writeBufBytes int) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.Listener = &smallWriteBufListener{
		Listener:      srv.Listener,
		writeBufBytes: writeBufBytes,
	}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func dialSlowBrowserWS(t *testing.T, httpServer *httptest.Server) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + httpServer.URL[len("http"):] + "/api/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		DialContext: func(dCtx context.Context, network, addr string) (net.Conn, error) {
			nc, err := dialer.DialContext(dCtx, network, addr)
			if err != nil {
				return nil, err
			}
			if tc, ok := nc.(*net.TCPConn); ok {
				_ = tc.SetReadBuffer(8 * 1024)
			}
			return nc, nil
		},
	}
	t.Cleanup(tr.CloseIdleConnections)

	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: tr},
	})
	if err != nil {
		t.Fatalf("dial slow browser ws: %v", err)
	}
	conn.SetReadLimit(16 << 20)
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "test done") })
	return conn
}

func waitHubPeerOnline(t *testing.T, hub *peer.Hub, nodeID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, info := range hub.OnlineNodeIDs() {
			if info.NodeID == nodeID {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for peer %q to be published online in hub", nodeID)
}

// delayedShellSnapshotEngine pauses the Nth SubscribeShell call AFTER reading its snapshot,
// allowing tests to inject live shell deltas while FetchShellSnapshot is in flight.
type delayedShellSnapshotEngine struct {
	domain.EngineService
	mu           sync.Mutex
	subCalls     int
	pauseOnCall  int
	enteredCh    chan struct{}
	releaseCh    chan struct{}
	capturedSnap domain.ShellSnapshot
}

func (d *delayedShellSnapshotEngine) SubscribeShell(ctx context.Context) (domain.ShellSubscription, error) {
	sub, err := d.EngineService.SubscribeShell(ctx)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.subCalls++
	callNum := d.subCalls
	shouldPause := callNum == d.pauseOnCall
	if shouldPause {
		d.capturedSnap = sub.Snapshot()
	}
	d.mu.Unlock()

	if shouldPause {
		if d.enteredCh != nil {
			select {
			case d.enteredCh <- struct{}{}:
			default:
			}
		}
		if d.releaseCh != nil {
			select {
			case <-d.releaseCh:
			case <-ctx.Done():
				sub.Close()
				return nil, ctx.Err()
			}
		}
	}
	return sub, nil
}

func writeWSClientFrame(t *testing.T, conn *websocket.Conn, frame api.WSClientFrame) {
	t.Helper()
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("marshal client frame: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatalf("write client frame: %v", err)
	}
}

func readWSServerFrame(ctx context.Context, conn *websocket.Conn) (string, api.WSServerFrame, error) {
	_, raw, err := conn.Read(ctx)
	if err != nil {
		return "", api.WSServerFrame{}, err
	}
	var frame api.WSServerFrame
	if err := json.Unmarshal(raw, &frame); err != nil {
		return "", api.WSServerFrame{}, err
	}
	disc, err := frame.Discriminator()
	return disc, frame, err
}
