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
	"github.com/kaktusss123/zavod-next/internal/transport/ws"
)

type stubShellSub struct {
	snap        domain.ShellSnapshot
	events      chan domain.ShellDelta
	needsResync bool
	closeOnce   sync.Once
}

func (s *stubShellSub) Snapshot() domain.ShellSnapshot   { return s.snap }
func (s *stubShellSub) Events() <-chan domain.ShellDelta { return s.events }
func (s *stubShellSub) NeedsResync() bool                { return s.needsResync }
func (s *stubShellSub) Close()                           { s.closeOnce.Do(func() { close(s.events) }) }

type stubLocalShellEngine struct {
	domain.EngineService
	onSubscribe func(ctx context.Context) (domain.ShellSubscription, error)
}

func (e *stubLocalShellEngine) NodeInfo(context.Context) (domain.NodeInfo, error) {
	return domain.NodeInfo{NodeID: "local-1", NodeEpoch: "epoch-1", State: domain.NodeStateOnline}, nil
}

func (e *stubLocalShellEngine) SubscribeShell(ctx context.Context) (domain.ShellSubscription, error) {
	return e.onSubscribe(ctx)
}

func dialLocalShellWS(t *testing.T, ctx context.Context, onSubscribe func(context.Context) (domain.ShellSubscription, error)) (*ws.Handler, *websocket.Conn) {
	t.Helper()
	h := ws.NewHandler(ws.Config{Engine: &stubLocalShellEngine{onSubscribe: onSubscribe}})
	srv := httptest.NewServer(h)
	t.Cleanup(func() {
		_ = h.Close()
		srv.Close()
	})
	conn, _, err := websocket.Dial(ctx, "ws"+srv.URL[len("http"):], nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return h, conn
}

func sendSubscribeShell(t *testing.T, ctx context.Context, conn *websocket.Conn) {
	t.Helper()
	var frame api.WSClientFrame
	if err := frame.FromSubscribeShellFrame(api.SubscribeShellFrame{
		Type:    api.SubscribeShellFrameTypeSubscribeShell,
		Cursors: map[string]api.NodeCursor{},
	}); err != nil {
		t.Fatalf("build subscribe.shell: %v", err)
	}
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("marshal subscribe.shell: %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatalf("write subscribe.shell: %v", err)
	}
}

func waitClosed(t *testing.T, ctx context.Context, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for %s: %v", label, ctx.Err())
	}
}

func readWSFrame(t *testing.T, ctx context.Context, conn *websocket.Conn) (string, api.WSServerFrame) {
	t.Helper()
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read ws frame: %v", err)
	}
	var frame api.WSServerFrame
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatalf("unmarshal ws frame: %v", err)
	}
	disc, err := frame.Discriminator()
	if err != nil {
		t.Fatalf("frame discriminator: %v", err)
	}
	return disc, frame
}

func expectCloseFrame(t *testing.T, ctx context.Context, conn *websocket.Conn, wantCode websocket.StatusCode, wantReason string) {
	t.Helper()
	_, _, err := conn.Read(ctx)
	if err == nil {
		t.Fatalf("expected WS close frame (%v, %q), but Read succeeded", wantCode, wantReason)
	}
	var closeErr websocket.CloseError
	if !errors.As(err, &closeErr) {
		t.Fatalf("expected WS close frame (%v, %q), got err=%v", wantCode, wantReason, err)
	}
	if closeErr.Code != wantCode || closeErr.Reason != wantReason {
		t.Fatalf("expected close frame (%v, %q), got (%v, %q)", wantCode, wantReason, closeErr.Code, closeErr.Reason)
	}
}

func TestLocalShellSubscribeFailureClosesLiveWS(t *testing.T) {
	var calls atomic.Int32
	sub1 := &stubShellSub{
		snap:        domain.ShellSnapshot{NodeID: "local-1", NodeEpoch: "epoch-1", Seq: 1},
		events:      make(chan domain.ShellDelta),
		needsResync: true,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, conn := dialLocalShellWS(t, ctx, func(context.Context) (domain.ShellSubscription, error) {
		if calls.Add(1) == 1 {
			return sub1, nil
		}
		return nil, errors.New("snapshot unavailable")
	})

	sendSubscribeShell(t, ctx, conn)
	if disc, _ := readWSFrame(t, ctx, conn); disc != "shell.snapshot" {
		t.Fatalf("expected shell.snapshot, got %q", disc)
	}

	// Trigger resync -> 2nd SubscribeShell fails -> live WS must close for reconnect.
	sub1.Close()

	expectCloseFrame(t, ctx, conn, websocket.StatusGoingAway, "local shell subscribe failed")
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected 2 SubscribeShell calls, got %d", got)
	}
}

func TestHandlerCloseCancelsSubBeforeCloseACK(t *testing.T) {
	sub := &stubShellSub{
		snap:   domain.ShellSnapshot{NodeID: "local-1", NodeEpoch: "epoch-1", Seq: 1},
		events: make(chan domain.ShellDelta),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	h, conn := dialLocalShellWS(t, ctx, func(context.Context) (domain.ShellSubscription, error) {
		return sub, nil
	})

	sendSubscribeShell(t, ctx, conn)
	if disc, _ := readWSFrame(t, ctx, conn); disc != "shell.snapshot" {
		t.Fatalf("expected shell.snapshot, got %q", disc)
	}

	// Handler.Close must return without waiting for the client's close ACK,
	// and active subscriptions must stop immediately before the client reads.
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- h.Close()
	}()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Handler.Close: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("Handler.Close blocked waiting for close ACK: %v", ctx.Err())
	}

	select {
	case _, ok := <-sub.events:
		if ok {
			t.Fatal("expected shell subscription to close, received delta instead")
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for shell subscription to stop before close ACK: %v", ctx.Err())
	}

	// Reading later must still observe the server's close frame cleanly.
	expectCloseFrame(t, ctx, conn, websocket.StatusGoingAway, "server shutting down")
}

func TestReplacedLocalShellSubDoesNotCloseLiveWS(t *testing.T) {
	var calls atomic.Int32
	firstEntered := make(chan struct{})
	firstDone := make(chan struct{})
	sub2 := &stubShellSub{
		snap:   domain.ShellSnapshot{NodeID: "local-1", NodeEpoch: "epoch-1", Seq: 2},
		events: make(chan domain.ShellDelta),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, conn := dialLocalShellWS(t, ctx, func(ctx context.Context) (domain.ShellSubscription, error) {
		if calls.Add(1) == 1 {
			close(firstEntered)
			<-ctx.Done()
			close(firstDone)
			return nil, errors.New("stale subscribe error after replacement")
		}
		return sub2, nil
	})

	sendSubscribeShell(t, ctx, conn)
	waitClosed(t, ctx, firstEntered, "first SubscribeShell entry")

	// Replace the shell subscription before the first one finishes.
	sendSubscribeShell(t, ctx, conn)
	waitClosed(t, ctx, firstDone, "first SubscribeShell cancellation")

	disc, frame := readWSFrame(t, ctx, conn)
	if disc != "shell.snapshot" {
		t.Fatalf("expected shell.snapshot, got %q", disc)
	}
	snap, err := frame.AsShellSnapshotFrame()
	if err != nil || snap.Seq != 2 {
		t.Fatalf("expected replacement snapshot seq=2, got %+v (%v)", snap, err)
	}

	// Confirm the replacement subscription stays live after the stale error path finishes.
	select {
	case sub2.events <- domain.ShellDelta{NodeID: "local-1", NodeEpoch: "epoch-1", Seq: 3}:
	case <-ctx.Done():
		t.Fatalf("timed out sending replacement delta: %v", ctx.Err())
	}
	disc, frame = readWSFrame(t, ctx, conn)
	if disc != "shell.delta" {
		t.Fatalf("expected shell.delta on live replacement WS, got %q", disc)
	}
	delta, err := frame.AsShellDeltaFrame()
	if err != nil || delta.Seq != 3 {
		t.Fatalf("expected replacement delta seq=3, got %+v (%v)", delta, err)
	}
}
