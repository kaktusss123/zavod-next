package peer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type stubPeerShellSub struct {
	snap        domain.ShellSnapshot
	events      chan domain.ShellDelta
	needsResync atomic.Bool
	once        sync.Once
}

func (s *stubPeerShellSub) Snapshot() domain.ShellSnapshot   { return s.snap }
func (s *stubPeerShellSub) Events() <-chan domain.ShellDelta { return s.events }
func (s *stubPeerShellSub) NeedsResync() bool                { return s.needsResync.Load() }
func (s *stubPeerShellSub) Close() {
	s.once.Do(func() { close(s.events) })
}
func (s *stubPeerShellSub) forceResync() {
	s.needsResync.Store(true)
	s.once.Do(func() { close(s.events) })
}

func waitSignal(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

type stubPeerShellEngine struct {
	domain.EngineService
	onSubscribe func(ctx context.Context) (domain.ShellSubscription, error)
}

func (e *stubPeerShellEngine) SubscribeShell(ctx context.Context) (domain.ShellSubscription, error) {
	return e.onSubscribe(ctx)
}

func TestLocalResponderShellFailureClosesLiveTunnelOnlyForActiveSub(t *testing.T) {
	newResponder := func(
		onSub func(context.Context) (domain.ShellSubscription, error),
		onWrite func(context.Context, websocket.MessageType, []byte) error,
	) (*localResponder, *atomic.Int32) {
		var closed atomic.Int32
		if onWrite == nil {
			onWrite = func(context.Context, websocket.MessageType, []byte) error { return nil }
		}
		r := newLocalResponder(
			context.Background(),
			&stubPeerShellEngine{onSubscribe: onSub},
			func(ctx context.Context, _ <-chan struct{}, mt websocket.MessageType, raw []byte) error {
				return onWrite(ctx, mt, raw)
			},
			func() { closed.Add(1) },
			time.Second,
			false,
			false,
		)
		return r, &closed
	}

	t.Run("subscribe_error_closes_tunnel", func(t *testing.T) {
		r, closed := newResponder(func(context.Context) (domain.ShellSubscription, error) {
			return nil, errors.New("snapshot failed")
		}, nil)
		var wg sync.WaitGroup
		r.startShellSub(context.Background(), &wg)
		wg.Wait()
		if closed.Load() != 1 {
			t.Fatalf("closeNowFn calls = %d, want 1", closed.Load())
		}
	})

	t.Run("snapshot_write_error_closes_tunnel", func(t *testing.T) {
		r, closed := newResponder(
			func(context.Context) (domain.ShellSubscription, error) {
				return &stubPeerShellSub{
					snap:   domain.ShellSnapshot{NodeID: "n1", NodeEpoch: "e1", Seq: 1},
					events: make(chan domain.ShellDelta),
				}, nil
			},
			func(context.Context, websocket.MessageType, []byte) error { return domain.ErrPayloadTooLarge },
		)
		var wg sync.WaitGroup
		r.startShellSub(context.Background(), &wg)
		wg.Wait()
		if closed.Load() != 1 {
			t.Fatalf("closeNowFn calls = %d, want 1", closed.Load())
		}
	})

	t.Run("resync_subscribe_error_closes_tunnel", func(t *testing.T) {
		var calls atomic.Int32
		snapSent := make(chan struct{}, 1)
		sub1 := &stubPeerShellSub{
			snap:   domain.ShellSnapshot{NodeID: "n1", NodeEpoch: "e1", Seq: 1},
			events: make(chan domain.ShellDelta),
		}
		r, closed := newResponder(
			func(context.Context) (domain.ShellSubscription, error) {
				if calls.Add(1) == 1 {
					return sub1, nil
				}
				return nil, errors.New("resync snapshot failed")
			},
			func(context.Context, websocket.MessageType, []byte) error {
				select {
				case snapSent <- struct{}{}:
				default:
				}
				return nil
			},
		)
		var wg sync.WaitGroup
		r.startShellSub(context.Background(), &wg)
		waitSignal(t, snapSent, "initial shell snapshot")
		sub1.forceResync()
		wg.Wait()
		if closed.Load() != 1 {
			t.Fatalf("closeNowFn calls = %d, want 1", closed.Load())
		}
	})

	t.Run("unexpected_close_without_resync_closes_tunnel", func(t *testing.T) {
		snapSent := make(chan struct{}, 1)
		sub1 := &stubPeerShellSub{
			snap:   domain.ShellSnapshot{NodeID: "n1", NodeEpoch: "e1", Seq: 1},
			events: make(chan domain.ShellDelta),
		}
		r, closed := newResponder(
			func(context.Context) (domain.ShellSubscription, error) {
				return sub1, nil
			},
			func(context.Context, websocket.MessageType, []byte) error {
				select {
				case snapSent <- struct{}{}:
				default:
				}
				return nil
			},
		)
		var wg sync.WaitGroup
		r.startShellSub(context.Background(), &wg)
		waitSignal(t, snapSent, "initial shell snapshot")
		sub1.Close()
		wg.Wait()
		if closed.Load() != 1 {
			t.Fatalf("closeNowFn calls = %d, want 1", closed.Load())
		}
	})

	t.Run("replaced_sub_error_does_not_close_tunnel", func(t *testing.T) {
		var calls atomic.Int32
		firstEntered := make(chan struct{})
		snapSent := make(chan struct{}, 1)
		sub2 := &stubPeerShellSub{
			snap:   domain.ShellSnapshot{NodeID: "n1", NodeEpoch: "e1", Seq: 2},
			events: make(chan domain.ShellDelta),
		}
		r, closed := newResponder(
			func(ctx context.Context) (domain.ShellSubscription, error) {
				if calls.Add(1) == 1 {
					close(firstEntered)
					<-ctx.Done()
					return nil, errors.New("stale error after replacement")
				}
				return sub2, nil
			},
			func(context.Context, websocket.MessageType, []byte) error {
				select {
				case snapSent <- struct{}{}:
				default:
				}
				return nil
			},
		)
		var wg sync.WaitGroup
		r.startShellSub(context.Background(), &wg)
		waitSignal(t, firstEntered, "first SubscribeShell entry")
		r.startShellSub(context.Background(), &wg)
		waitSignal(t, snapSent, "replacement shell snapshot")
		r.stopAllSubs()
		wg.Wait()
		if closed.Load() != 0 {
			t.Fatalf("replaced shell subscription closed live tunnel: calls = %d", closed.Load())
		}
	})
}

func TestPeerConnClosesOnInvalidShellFrame(t *testing.T) {
	accepted := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		accepted <- c
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	clientConn, _, err := websocket.Dial(ctx, "ws"+srv.URL[len("http"):], nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = clientConn.CloseNow() }()
	var serverConn *websocket.Conn
	select {
	case serverConn = <-accepted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for accepted websocket")
	}
	defer func() { _ = serverConn.CloseNow() }()

	hub := NewHub(HubConfig{})
	pc := newPeerConn(hub, "mac", "", serverConn, domain.NodeInfo{NodeEpoch: "e1"})
	hub.peers["mac"] = pc

	readErr := make(chan error, 1)
	go func() {
		_, _, err := clientConn.Read(ctx)
		readErr <- err
	}()

	pc.handleIncoming(Envelope{Type: FrameShellDelta, Payload: json.RawMessage(`{invalid`)})
	if !pc.isClosed() {
		t.Fatal("expected peerConn to close on invalid shell delta frame")
	}
	if err := <-readErr; err == nil {
		t.Fatal("expected peer client connection to observe close after invalid shell delta")
	}
}
