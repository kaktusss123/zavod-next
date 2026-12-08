package peer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type blockedSubscriptions struct {
	domain.EngineService
	shellStarted   chan context.Context
	sessionStarted chan context.Context
}

func (e blockedSubscriptions) SubscribeShell(ctx context.Context) (domain.ShellSubscription, error) {
	e.shellStarted <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

func (e blockedSubscriptions) SubscribeSession(ctx context.Context, _, _ string, _ int64) (domain.SessionSubscription, error) {
	e.sessionStarted <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestNodeRegistersSubscriptionsBeforeHandlingStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		engine := blockedSubscriptions{
			shellStarted:   make(chan context.Context, 1),
			sessionStarted: make(chan context.Context, 1),
		}
		sess := newLocalResponder(ctx, engine, nil, nil, 0, false, false)
		var workers sync.WaitGroup

		sess.startShellSub(ctx, &workers)
		sess.startSessionSub(ctx, Envelope{ID: "sub", Payload: []byte(`{"sessionId":"s"}`)}, &workers)
		sess.stopShellSub()
		sess.stopSessionSub("sub")

		synctest.Wait()
		sess.subMu.Lock()
		hasShell, sessionCount := sess.shellSub != nil, len(sess.sessionSubs)
		sess.subMu.Unlock()
		if hasShell || sessionCount != 0 {
			t.Fatalf("stop left subscriptions registered: shell=%t session count=%d", hasShell, sessionCount)
		}
		if len(engine.shellStarted) != 0 && (<-engine.shellStarted).Err() == nil {
			t.Fatal("shell subscription was never canceled")
		}
		if len(engine.sessionStarted) != 0 && (<-engine.sessionStarted).Err() == nil {
			t.Fatal("session subscription was never canceled")
		}
		workers.Wait()
	})
}

type guardedPeerSub struct {
	init        domain.SessionSyncInit
	events      chan domain.StreamEvent
	resync      chan domain.ResyncReason
	invalidated chan struct{}
}

func (s *guardedPeerSub) Initial() domain.SessionSyncInit    { return s.init }
func (s *guardedPeerSub) Events() <-chan domain.StreamEvent  { return s.events }
func (s *guardedPeerSub) Resync() <-chan domain.ResyncReason { return s.resync }
func (s *guardedPeerSub) Invalidated() <-chan struct{}       { return s.invalidated }
func (*guardedPeerSub) Err() error                           { return nil }
func (*guardedPeerSub) Close()                               {}

type guardedPeerEngine struct {
	domain.EngineService
	sub        domain.SessionSubscription
	subscribed chan struct{}
}

func (e guardedPeerEngine) NodeInfo(context.Context) (domain.NodeInfo, error) {
	return domain.NodeInfo{NodeID: "n1", NodeEpoch: "e1"}, nil
}

func (e guardedPeerEngine) SubscribeSession(context.Context, string, string, int64) (domain.SessionSubscription, error) {
	if e.subscribed != nil {
		close(e.subscribed)
	}
	return e.sub, nil
}

func TestLocalResponderDropsStaleFrameWaitingForWriteSlotAndSendsSeqGap(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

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

	clientConn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = clientConn.CloseNow() }()
	serverConn := <-accepted
	defer func() { _ = serverConn.CloseNow() }()

	sub := &guardedPeerSub{
		init: domain.SessionSyncInit{
			NodeID:    "n1",
			NodeEpoch: "e1",
			Snapshot: &domain.SessionSnapshot{
				NodeID: "n1", NodeEpoch: "e1", Session: domain.Session{ID: "s1"},
			},
		},
		events:      make(chan domain.StreamEvent, 1),
		resync:      make(chan domain.ResyncReason, 1),
		invalidated: make(chan struct{}),
	}

	hub := NewHub(HubConfig{})
	pc := newPeerConnWithContext(ctx, hub, "n1", "", serverConn, domain.NodeInfo{NodeID: "n1", NodeEpoch: "e1"})
	subscribed := make(chan struct{})
	pc.attachResponder(guardedPeerEngine{sub: sub, subscribed: subscribed}, false, false)

	var workers sync.WaitGroup
	// Hold the real peerConn write lock to exercise writeFrameGated / writeRawLocked.
	pc.writeMu.Lock()
	pc.responder.startSessionSub(ctx, Envelope{ID: "sub-1", Payload: []byte(`{"sessionId":"s1"}`)}, &workers)
	<-subscribed

	// Invalidate before releasing the real write lock.
	sub.resync <- domain.ResyncReasonSeqGap
	close(sub.invalidated)
	close(sub.events)
	close(sub.resync)
	pc.writeMu.Unlock()

	// Direct check on peerConn.writeFrameGated -> writeRawLocked ensures the final write gate itself drops closed generations.
	if sent, wErr := pc.writeFrameGated(ctx, sub.invalidated, websocket.MessageText, []byte(`{"type":"session.events"}`)); sent || !errors.Is(wErr, errDeliveryInvalidated) {
		t.Fatalf("writeFrameGated(closed gate) = (sent=%t, err=%v); want (false, errDeliveryInvalidated)", sent, wErr)
	}

	// An unrelated RPC on the same responder must continue working.
	pc.responder.handleFrame(ctx, Envelope{Type: FrameRPCRequest, ID: "rpc-1", Method: MethodNodeInfo}, &workers)
	workers.Wait()

	var sawResync, sawRPC bool
	for range 2 {
		_, raw, err := clientConn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var env Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatal(err)
		}
		switch env.Type {
		case FrameSessionSnapshot, FrameSessionEvents, FrameSessionError:
			t.Fatalf("unexpected stale/error frame written: %+v", env)
		case FrameSessionResync:
			var p sessionResyncPayload
			if err := json.Unmarshal(env.Payload, &p); err != nil || env.ID != "sub-1" || p.Reason != domain.ResyncReasonSeqGap {
				t.Fatalf("resync frame = %+v (%+v, %v)", env, p, err)
			}
			sawResync = true
		case FrameRPCResponse:
			if env.ID == "rpc-1" && env.Error == nil {
				sawRPC = true
			}
		}
	}
	if !sawResync || !sawRPC {
		t.Fatalf("sawResync=%t sawRPC=%t", sawResync, sawRPC)
	}
}
