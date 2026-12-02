package ws

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"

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
