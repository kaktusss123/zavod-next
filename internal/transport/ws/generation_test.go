package ws

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

type scriptedPeerRouter struct {
	fetch   func(context.Context, string) (domain.ShellSnapshot, error)
	session func(context.Context) (domain.SessionSubscription, error)
}

func (*scriptedPeerRouter) ListPeerNodes(context.Context) ([]domain.NodeInfo, error) {
	return []domain.NodeInfo{{NodeID: "mac", NodeEpoch: "e1", State: domain.NodeStateOnline}}, nil
}

func (r *scriptedPeerRouter) FetchShellSnapshot(ctx context.Context, id string) (domain.ShellSnapshot, error) {
	return r.fetch(ctx, id)
}

func (r *scriptedPeerRouter) SubscribeSession(ctx context.Context, _, _, _ string, _ int64) (domain.SessionSubscription, error) {
	return r.session(ctx)
}

func (*scriptedPeerRouter) SubscribeHubEvents(peer.HubEventListener) func() {
	return func() {}
}

func readQueuedFrame(t *testing.T, c *client) api.WSServerFrame {
	t.Helper()
	select {
	case out := <-c.sendCh:
		var frame api.WSServerFrame
		if err := json.Unmarshal(out.raw, &frame); err != nil {
			t.Fatal(err)
		}
		return frame
	default:
		t.Fatal("expected browser frame in the send queue")
		return api.WSServerFrame{}
	}
}

func TestLateShellSnapshotCannotReplaceReconnectedEpoch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		router := &scriptedPeerRouter{
			fetch: func(context.Context, string) (domain.ShellSnapshot, error) {
				<-release
				return domain.ShellSnapshot{NodeID: "mac", NodeEpoch: "e1", Seq: 20}, nil
			},
		}
		c := newClient(NewHandler(Config{Peers: router}), nil)
		defer c.cancel()
		c.handleSubscribeShell()
		synctest.Wait()

		c.handleHubEvent(peer.HubEvent{Type: peer.HubEventPeerOnline, NodeID: "mac", NodeEpoch: "e2"})
		c.handleHubEvent(peer.HubEvent{
			Type: peer.HubEventShellSnapshot, NodeID: "mac", NodeEpoch: "e2",
			ShellSnapshot: &domain.ShellSnapshot{NodeID: "mac", NodeEpoch: "e2", Seq: 1},
		})
		close(release)
		c.wg.Wait()
		c.handleHubEvent(peer.HubEvent{
			Type: peer.HubEventShellSnapshot, NodeID: "mac", NodeEpoch: "e1",
			ShellSnapshot: &domain.ShellSnapshot{NodeID: "mac", NodeEpoch: "e1", Seq: 21},
		})
		c.handleHubEvent(peer.HubEvent{
			Type: peer.HubEventShellDelta, NodeID: "mac", NodeEpoch: "e2",
			ShellDelta: &domain.ShellDelta{NodeID: "mac", NodeEpoch: "e2", Seq: 2},
		})

		status, err := readQueuedFrame(t, c).AsNodeStatusFrame()
		if err != nil || status.NodeEpoch == nil || *status.NodeEpoch != "e2" {
			t.Fatalf("reconnect status = %+v, %v", status, err)
		}
		snap, err := readQueuedFrame(t, c).AsShellSnapshotFrame()
		if err != nil || snap.NodeEpoch != "e2" || snap.Seq != 1 {
			t.Fatalf("reconnect snapshot = %+v, %v", snap, err)
		}
		delta, err := readQueuedFrame(t, c).AsShellDeltaFrame()
		if err != nil || delta.NodeEpoch != "e2" || delta.Seq != 2 || len(c.sendCh) != 0 {
			t.Fatalf("next frame = %+v, %v; queued=%d", delta, err, len(c.sendCh))
		}
	})
}

func TestShellRetryExhaustionStopsBufferingAndAcceptsNextSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		router := &scriptedPeerRouter{
			fetch: func(context.Context, string) (domain.ShellSnapshot, error) {
				attempts++
				return domain.ShellSnapshot{}, errors.New("snapshot unavailable")
			},
		}
		c := newClient(NewHandler(Config{Peers: router}), nil)
		defer c.cancel()
		c.handleSubscribeShell()
		c.wg.Wait()
		if attempts != 1+peerShellRetryMaxAttempts {
			t.Fatalf("fetch attempts = %d", attempts)
		}
		for seq := int64(1); seq <= maxBufferedShellDeltas+1; seq++ {
			c.handleHubEvent(peer.HubEvent{
				Type: peer.HubEventShellDelta, NodeID: "mac", NodeEpoch: "e1",
				ShellDelta: &domain.ShellDelta{NodeID: "mac", NodeEpoch: "e1", Seq: seq},
			})
		}
		c.handleHubEvent(peer.HubEvent{
			Type: peer.HubEventShellSnapshot, NodeID: "mac", NodeEpoch: "e1",
			ShellSnapshot: &domain.ShellSnapshot{NodeID: "mac", NodeEpoch: "e1", Seq: maxBufferedShellDeltas + 1},
		})
		snap, err := readQueuedFrame(t, c).AsShellSnapshotFrame()
		if err != nil || snap.Seq != maxBufferedShellDeltas+1 {
			t.Fatalf("recovery snapshot = %+v, %v", snap, err)
		}
	})
}

type sessionSnapshot struct {
	init func() domain.SessionSyncInit
}

func (s sessionSnapshot) Initial() domain.SessionSyncInit  { return s.init() }
func (sessionSnapshot) Events() <-chan domain.StreamEvent  { return nil }
func (sessionSnapshot) Resync() <-chan domain.ResyncReason { return nil }
func (sessionSnapshot) Err() error                         { return nil }
func (sessionSnapshot) Close()                             {}

func TestReissueDiscardsLateSessionSnapshotForSameBrowserSubID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		started := make(chan struct{})
		router := &scriptedPeerRouter{
			session: func(context.Context) (domain.SessionSubscription, error) {
				epoch := "e2"
				select {
				case <-started:
				default:
					close(started)
					epoch = "e1"
				}
				return sessionSnapshot{init: func() domain.SessionSyncInit {
					if epoch == "e1" {
						<-release
					}
					return domain.SessionSyncInit{Snapshot: &domain.SessionSnapshot{
						NodeID: "mac", NodeEpoch: epoch, Session: domain.Session{ID: "session"},
					}}
				}}, nil
			},
		}
		c := newClient(NewHandler(Config{Peers: router}), nil)
		defer c.wg.Wait()
		defer c.cancel()
		c.handleSubscribeSession(api.SubscribeSessionFrame{SubId: "sub", NodeId: "mac", SessionId: "session"})
		<-started
		c.handleHubEvent(peer.HubEvent{Type: peer.HubEventPeerOnline, NodeID: "mac", NodeEpoch: "e2"})
		close(release)
		synctest.Wait()

		if _, err := readQueuedFrame(t, c).AsNodeStatusFrame(); err != nil {
			t.Fatal(err)
		}
		snap, err := readQueuedFrame(t, c).AsSessionSnapshotFrame()
		if err != nil || snap.SubId != "sub" || snap.NodeEpoch != "e2" || len(c.sendCh) != 0 {
			t.Fatalf("reissued snapshot = %+v, %v; queued=%d", snap, err, len(c.sendCh))
		}
	})
}

type guardedSessionSub struct {
	init        domain.SessionSyncInit
	events      chan domain.StreamEvent
	resync      chan domain.ResyncReason
	invalidated chan struct{}
}

func (s *guardedSessionSub) Initial() domain.SessionSyncInit    { return s.init }
func (s *guardedSessionSub) Events() <-chan domain.StreamEvent  { return s.events }
func (s *guardedSessionSub) Resync() <-chan domain.ResyncReason { return s.resync }
func (s *guardedSessionSub) Invalidated() <-chan struct{}       { return s.invalidated }
func (*guardedSessionSub) Err() error                           { return nil }
func (*guardedSessionSub) Close()                               {}

func TestWriteLoopDropsQueuedStaleSessionFrameAndDeliversSeqGap(t *testing.T) {
	ctx := t.Context()
	srvConnCh := make(chan *websocket.Conn, 1)
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		srvConnCh <- conn
		<-done
	}))
	defer srv.Close()
	defer close(done)

	browserConn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = browserConn.CloseNow() }()

	srvConn := <-srvConnCh
	c := newClient(NewHandler(Config{}), srvConn)
	subCtx, subCancel := context.WithCancel(c.ctx)
	defer subCancel()
	invalidated := make(chan struct{})

	msgPayload, err := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "assistant",
		Text: "ok",
	})
	if err != nil {
		t.Fatal(err)
	}
	staleRaw, err := encodeSessionEvents("sub-1", "local", "s1", "e1", []domain.StreamEvent{{
		Seq: 1, SessionID: "s1", StreamID: "root", Kind: domain.StreamEventKindMessage, PayloadJSON: msgPayload,
	}})
	if err != nil {
		t.Fatal(err)
	}
	resyncRaw, err := encodeSessionResync("sub-1", "local", "s1", domain.ResyncReasonSeqGap)
	if err != nil {
		t.Fatal(err)
	}
	otherRaw, err := encodeSessionEvents("sub-2", "local", "s2", "e1", []domain.StreamEvent{{
		Seq: 2, SessionID: "s2", StreamID: "root", Kind: domain.StreamEventKindMessage, PayloadJSON: msgPayload,
	}})
	if err != nil {
		t.Fatal(err)
	}

	if !c.enqueueSessionData(subCtx, invalidated, staleRaw, nil) {
		t.Fatal("failed to enqueue stale frame")
	}
	close(invalidated)
	if !c.enqueueSubscription(subCtx, resyncRaw, nil) {
		t.Fatal("failed to enqueue resync frame")
	}
	if !c.enqueueSubscription(subCtx, otherRaw, nil) {
		t.Fatal("failed to enqueue unrelated session frame")
	}

	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		c.writeLoop()
	}()
	defer func() {
		c.cancel()
		<-writeDone
	}()

	type wireFrame struct {
		Type   string `json:"type"`
		SubID  string `json:"subId"`
		Reason string `json:"reason"`
	}
	readWire := func() wireFrame {
		t.Helper()
		_, raw, err := browserConn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var wf wireFrame
		if err := json.Unmarshal(raw, &wf); err != nil {
			t.Fatal(err)
		}
		return wf
	}

	first := readWire()
	if first.Type != "session.resync_required" || first.SubID != "sub-1" || first.Reason != string(domain.ResyncReasonSeqGap) {
		t.Fatalf("first frame = %+v; want seq_gap resync", first)
	}
	second := readWire()
	if second.Type != "session.events" || second.SubID != "sub-2" {
		t.Fatalf("second frame = %+v; want healthy sub-2 events", second)
	}
}

func TestLaunchSessionSubSendsSeqGapWhenSnapshotDroppedByGuard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sub := &guardedSessionSub{
			init: domain.SessionSyncInit{
				NodeID:    "mac",
				NodeEpoch: "e1",
				Snapshot: &domain.SessionSnapshot{
					NodeID: "mac", NodeEpoch: "e1", Session: domain.Session{ID: "s1"},
				},
			},
			events:      make(chan domain.StreamEvent),
			resync:      make(chan domain.ResyncReason, 1),
			invalidated: make(chan struct{}),
		}
		sub.resync <- domain.ResyncReasonSeqGap
		close(sub.invalidated)
		close(sub.events)
		close(sub.resync)

		router := &scriptedPeerRouter{
			session: func(context.Context) (domain.SessionSubscription, error) {
				return sub, nil
			},
		}
		c := newClient(NewHandler(Config{Peers: router}), nil)
		defer c.wg.Wait()
		defer c.cancel()

		c.handleSubscribeSession(api.SubscribeSessionFrame{SubId: "sub-1", NodeId: "mac", SessionId: "s1"})
		synctest.Wait()

		select {
		case out := <-c.sendCh:
			var wf struct {
				Type   string `json:"type"`
				SubID  string `json:"subId"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(out.raw, &wf); err != nil {
				t.Fatal(err)
			}
			if wf.Type != "session.resync_required" || wf.SubID != "sub-1" || wf.Reason != string(domain.ResyncReasonSeqGap) {
				t.Fatalf("queued frame = %+v; want seq_gap resync", wf)
			}
		default:
			t.Fatal("expected resync_required frame in sendCh")
		}
		if len(c.sendCh) != 0 {
			t.Fatalf("unexpected extra frames in sendCh: %d", len(c.sendCh))
		}
	})
}

func TestShellRecoveryAfterRetryExhaustionBoundedAndCatchesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		seventhStarted := make(chan struct{})
		releaseSeventh := make(chan struct{})
		router := &scriptedPeerRouter{
			fetch: func(ctx context.Context, _ string) (domain.ShellSnapshot, error) {
				n := attempts.Add(1)
				if n <= int32(1+peerShellRetryMaxAttempts) {
					return domain.ShellSnapshot{}, errors.New("snapshot unavailable")
				}
				if n == int32(2+peerShellRetryMaxAttempts) {
					close(seventhStarted)
					select {
					case <-releaseSeventh:
					case <-ctx.Done():
						return domain.ShellSnapshot{}, ctx.Err()
					}
				}
				return domain.ShellSnapshot{
					NodeID:    "mac",
					NodeEpoch: "e1",
					Seq:       maxBufferedShellDeltas + 1,
				}, nil
			},
		}
		c := newClient(NewHandler(Config{Peers: router}), nil)
		defer c.cancel()
		c.handleSubscribeShell()
		c.wg.Wait()
		if got := attempts.Load(); got != int32(1+peerShellRetryMaxAttempts) {
			t.Fatalf("initial fetch attempts = %d, want %d", got, 1+peerShellRetryMaxAttempts)
		}

		// Send 4,097 deltas and a title-state event while recovery fetch #7 is blocked.
		for seq := int64(1); seq <= maxBufferedShellDeltas+1; seq++ {
			c.handleHubEvent(peer.HubEvent{
				Type:      peer.HubEventShellDelta,
				NodeID:    "mac",
				NodeEpoch: "e1",
				ShellDelta: &domain.ShellDelta{
					NodeID:    "mac",
					NodeEpoch: "e1",
					Seq:       seq,
				},
			})
		}
		c.handleHubEvent(peer.HubEvent{
			Type:       peer.HubEventSessionTitleState,
			NodeID:     "mac",
			NodeEpoch:  "e1",
			TitleState: &domain.SessionTitleState{SessionID: "s1", Generating: true},
		})
		<-seventhStarted
		synctest.Wait()

		select {
		case <-c.bpCh:
			t.Fatal("unexpected backpressure kill while recovering from awaiting phase")
		default:
		}
		if got := attempts.Load(); got != int32(2+peerShellRetryMaxAttempts) {
			t.Fatalf("expected single recovery fetch during delta burst, got %d total attempts", got)
		}
		if len(c.sendCh) != 0 {
			t.Fatalf("expected no frames (including title state) before recovery snapshot, got %d", len(c.sendCh))
		}

		close(releaseSeventh)
		c.wg.Wait()

		status, err := readQueuedFrame(t, c).AsNodeStatusFrame()
		if err != nil || status.State != api.NodeStateOnline {
			t.Fatalf("status frame = %+v, %v", status, err)
		}
		snap, err := readQueuedFrame(t, c).AsShellSnapshotFrame()
		if err != nil || snap.NodeEpoch != "e1" || snap.Seq != maxBufferedShellDeltas+1 {
			t.Fatalf("recovery snapshot = %+v, %v", snap, err)
		}
		if len(c.sendCh) != 0 {
			t.Fatalf("unexpected extra frames after recovery snapshot: %d", len(c.sendCh))
		}

		// Live delta and title-state delivery resumes once snapshot is installed.
		c.handleHubEvent(peer.HubEvent{
			Type:      peer.HubEventShellDelta,
			NodeID:    "mac",
			NodeEpoch: "e1",
			ShellDelta: &domain.ShellDelta{
				NodeID:    "mac",
				NodeEpoch: "e1",
				Seq:       maxBufferedShellDeltas + 2,
			},
		})
		c.handleHubEvent(peer.HubEvent{
			Type:       peer.HubEventSessionTitleState,
			NodeID:     "mac",
			NodeEpoch:  "e1",
			TitleState: &domain.SessionTitleState{SessionID: "s1", Generating: false},
		})
		delta, err := readQueuedFrame(t, c).AsShellDeltaFrame()
		if err != nil || delta.Seq != maxBufferedShellDeltas+2 {
			t.Fatalf("live delta = %+v, %v", delta, err)
		}
		title, err := readQueuedFrame(t, c).AsSessionTitleStateFrame()
		if err != nil || title.SessionId != "s1" || title.Generating {
			t.Fatalf("live title state = %+v, %v", title, err)
		}
	})
}

func TestShellRecoveryFollowUpFetchAndRateLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		eighthStarted := make(chan struct{})
		releaseEighth := make(chan struct{})
		router := &scriptedPeerRouter{
			fetch: func(ctx context.Context, _ string) (domain.ShellSnapshot, error) {
				n := attempts.Add(1)
				switch {
				case n <= int32(2+peerShellRetryMaxAttempts):
					// Fail initial 6 attempts plus the first delta-triggered recovery (#7).
					return domain.ShellSnapshot{}, errors.New("snapshot unavailable")
				case n == int32(3+peerShellRetryMaxAttempts):
					// Recovery attempt #8 returns seq=10 while seq=11 arrives concurrently.
					close(eighthStarted)
					select {
					case <-releaseEighth:
					case <-ctx.Done():
						return domain.ShellSnapshot{}, ctx.Err()
					}
					return domain.ShellSnapshot{NodeID: "mac", NodeEpoch: "e1", Seq: 10}, nil
				default:
					// Follow-up catch-up fetch #9 returns seq=11.
					return domain.ShellSnapshot{NodeID: "mac", NodeEpoch: "e1", Seq: 11}, nil
				}
			},
		}
		c := newClient(NewHandler(Config{Peers: router}), nil)
		defer c.cancel()
		c.handleSubscribeShell()
		c.wg.Wait()

		// Delta 1 triggers attempt #7 which fails.
		c.handleHubEvent(peer.HubEvent{
			Type:       peer.HubEventShellDelta,
			NodeID:     "mac",
			NodeEpoch:  "e1",
			ShellDelta: &domain.ShellDelta{NodeID: "mac", NodeEpoch: "e1", Seq: 1},
		})
		c.wg.Wait()
		if got := attempts.Load(); got != int32(2+peerShellRetryMaxAttempts) {
			t.Fatalf("attempts after failed recovery = %d, want %d", got, 2+peerShellRetryMaxAttempts)
		}

		// Immediate delta 2 must be rate-limited until peerShellRetryMaxDelay elapses.
		c.handleHubEvent(peer.HubEvent{
			Type:       peer.HubEventShellDelta,
			NodeID:     "mac",
			NodeEpoch:  "e1",
			ShellDelta: &domain.ShellDelta{NodeID: "mac", NodeEpoch: "e1", Seq: 2},
		})
		synctest.Wait()
		if got := attempts.Load(); got != int32(2+peerShellRetryMaxAttempts) {
			t.Fatalf("rate-limited delta spawned unexpected fetch: attempts=%d", got)
		}

		// Advance clock past cooldown; delta 10 triggers attempt #8.
		time.Sleep(peerShellRetryMaxDelay)
		c.handleHubEvent(peer.HubEvent{
			Type:       peer.HubEventShellDelta,
			NodeID:     "mac",
			NodeEpoch:  "e1",
			ShellDelta: &domain.ShellDelta{NodeID: "mac", NodeEpoch: "e1", Seq: 10},
		})
		<-eighthStarted

		// Delta 11 arrives while attempt #8 (which will return seq=10) is in flight.
		c.handleHubEvent(peer.HubEvent{
			Type:       peer.HubEventShellDelta,
			NodeID:     "mac",
			NodeEpoch:  "e1",
			ShellDelta: &domain.ShellDelta{NodeID: "mac", NodeEpoch: "e1", Seq: 11},
		})
		close(releaseEighth)
		c.wg.Wait()

		if got := attempts.Load(); got != int32(4+peerShellRetryMaxAttempts) {
			t.Fatalf("expected follow-up catch-up fetch, total attempts = %d, want %d", got, 4+peerShellRetryMaxAttempts)
		}
		if _, err := readQueuedFrame(t, c).AsNodeStatusFrame(); err != nil {
			t.Fatalf("first status frame: %v", err)
		}
		snap10, err := readQueuedFrame(t, c).AsShellSnapshotFrame()
		if err != nil || snap10.Seq != 10 {
			t.Fatalf("first snapshot = %+v, %v", snap10, err)
		}
		if _, err := readQueuedFrame(t, c).AsNodeStatusFrame(); err != nil {
			t.Fatalf("follow-up status frame: %v", err)
		}
		snap11, err := readQueuedFrame(t, c).AsShellSnapshotFrame()
		if err != nil || snap11.Seq != 11 {
			t.Fatalf("follow-up snapshot = %+v, %v", snap11, err)
		}

		// Subsequent delta 12 flows live.
		c.handleHubEvent(peer.HubEvent{
			Type:       peer.HubEventShellDelta,
			NodeID:     "mac",
			NodeEpoch:  "e1",
			ShellDelta: &domain.ShellDelta{NodeID: "mac", NodeEpoch: "e1", Seq: 12},
		})
		d12, err := readQueuedFrame(t, c).AsShellDeltaFrame()
		if err != nil || d12.Seq != 12 {
			t.Fatalf("live delta after catch-up = %+v, %v", d12, err)
		}
	})
}

func TestShellRecoveryRejectsStaleEpochAndStopsOnUnsubscribe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		var failAll atomic.Bool
		failAll.Store(true)
		recoveryStarted := make(chan struct{}, 4)
		releaseRecovery := make(chan struct{})
		fetchCancelled := make(chan struct{}, 4)

		router := &scriptedPeerRouter{
			fetch: func(ctx context.Context, _ string) (domain.ShellSnapshot, error) {
				attempts.Add(1)
				if failAll.Load() {
					return domain.ShellSnapshot{}, errors.New("unavailable")
				}
				recoveryStarted <- struct{}{}
				select {
				case <-releaseRecovery:
					return domain.ShellSnapshot{NodeID: "mac", NodeEpoch: "e2", Seq: 5}, nil
				case <-ctx.Done():
					fetchCancelled <- struct{}{}
					return domain.ShellSnapshot{}, ctx.Err()
				}
			},
		}
		c := newClient(NewHandler(Config{Peers: router}), nil)
		defer c.cancel()
		c.handleSubscribeShell()
		c.wg.Wait()

		// Reconnect announces epoch e2; let its retries exhaust to peerShellAwaiting.
		c.handleHubEvent(peer.HubEvent{Type: peer.HubEventPeerOnline, NodeID: "mac", NodeEpoch: "e2"})
		c.wg.Wait()
		_, _ = readQueuedFrame(t, c).AsNodeStatusFrame()

		failAll.Store(false)
		before := attempts.Load()

		// Wrong epoch delta e1 must not trigger recovery for announced epoch e2.
		c.handleHubEvent(peer.HubEvent{
			Type:       peer.HubEventShellDelta,
			NodeID:     "mac",
			NodeEpoch:  "e1",
			ShellDelta: &domain.ShellDelta{NodeID: "mac", NodeEpoch: "e1", Seq: 99},
		})
		synctest.Wait()
		if got := attempts.Load(); got != before {
			t.Fatalf("stale epoch delta triggered recovery: before=%d after=%d", before, got)
		}

		// Valid e2 delta starts recovery; before it finishes, node switches to e3.
		c.handleHubEvent(peer.HubEvent{
			Type:       peer.HubEventShellDelta,
			NodeID:     "mac",
			NodeEpoch:  "e2",
			ShellDelta: &domain.ShellDelta{NodeID: "mac", NodeEpoch: "e2", Seq: 5},
		})
		<-recoveryStarted

		// Reconnect to e3 cancels the in-flight e2 recovery and ignores its result.
		failAll.Store(true)
		c.handleHubEvent(peer.HubEvent{Type: peer.HubEventPeerOnline, NodeID: "mac", NodeEpoch: "e3"})
		<-fetchCancelled
		c.wg.Wait()

		statusE3, err := readQueuedFrame(t, c).AsNodeStatusFrame()
		if err != nil || statusE3.NodeEpoch == nil || *statusE3.NodeEpoch != "e3" {
			t.Fatalf("expected e3 status frame, got %+v, %v", statusE3, err)
		}
		if len(c.sendCh) != 0 {
			t.Fatalf("stale e2 recovery snapshot leaked after e3 reconnect: queued=%d", len(c.sendCh))
		}

		// Start recovery on e3, then unsubscribe/stop subscriptions and verify cancellation.
		failAll.Store(false)
		c.handleHubEvent(peer.HubEvent{
			Type:       peer.HubEventShellDelta,
			NodeID:     "mac",
			NodeEpoch:  "e3",
			ShellDelta: &domain.ShellDelta{NodeID: "mac", NodeEpoch: "e3", Seq: 1},
		})
		<-recoveryStarted
		c.stopAllSubscriptions()
		<-fetchCancelled
		c.wg.Wait()

		afterStop := attempts.Load()
		c.handleHubEvent(peer.HubEvent{
			Type:       peer.HubEventShellDelta,
			NodeID:     "mac",
			NodeEpoch:  "e3",
			ShellDelta: &domain.ShellDelta{NodeID: "mac", NodeEpoch: "e3", Seq: 2},
		})
		synctest.Wait()
		if attempts.Load() != afterStop {
			t.Fatalf("delta after unsubscribe triggered fetch: before=%d after=%d", afterStop, attempts.Load())
		}
	})
}
