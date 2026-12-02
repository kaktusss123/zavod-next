package transport_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

func TestLegacyPeerSessionDeletionWithoutShellSubscription(t *testing.T) {
	for _, closeFirst := range []bool{true, false} {
		name := "removal_first"
		if closeFirst {
			name = "close_first"
		}
		t.Run(name, func(t *testing.T) {
			const nodeID, epoch = "peer", "current"
			node := newTestNode(t, "hub", "Hub", domain.NodeRoleHub)
			server, err := transport.NewServer(transport.Config{Engine: node.engine, AuthStore: node.store})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = server.Close() })
			hubHTTP := httptest.NewServer(server)
			t.Cleanup(hubHTTP.Close)
			credential := pairNodeViaHTTP(t, hubHTTP.URL, nodeID, "Legacy Peer")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			tunnel, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(hubHTTP.URL, "http")+"/api/peer/connect", &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer " + credential}},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tunnel.CloseNow() }()
			send := func(kind peer.FrameType, id string, payload any) {
				t.Helper()
				if err := wsjson.Write(ctx, tunnel, map[string]any{"type": kind, "id": id, "payload": payload}); err != nil {
					t.Fatal(err)
				}
			}
			receive := func(want peer.FrameType) string {
				t.Helper()
				var envelope peer.Envelope
				if err := wsjson.Read(ctx, tunnel, &envelope); err != nil || envelope.Type != want {
					t.Fatalf("expected %s, got %s (%v)", want, envelope.Type, err)
				}
				return envelope.ID
			}
			send(peer.FrameHello, "", map[string]any{"nodeInfo": domain.NodeInfo{NodeEpoch: epoch}})
			receive(peer.FrameHelloAck)
			receive(peer.FrameSubShellStart)
			send(peer.FrameShellSnapshot, "", domain.ShellSnapshot{NodeEpoch: epoch, Seq: 10})

			browser := dialBrowserWS(t, hubHTTP)
			read := func(want string) api.WSServerFrame {
				t.Helper()
				kind, frame, err := readWSServerFrame(ctx, browser)
				if err != nil || kind != want {
					t.Fatalf("expected %s, got %s (%v)", want, kind, err)
				}
				return frame
			}
			subscribe := func(subID, sessionID string) string {
				t.Helper()
				var request api.WSClientFrame
				if err := request.FromSubscribeSessionFrame(api.SubscribeSessionFrame{
					Type: api.SubscribeSessionFrameTypeSubscribeSession, SubId: subID, NodeId: nodeID, SessionId: sessionID,
				}); err != nil {
					t.Fatal(err)
				}
				writeWSClientFrame(t, browser, request)
				id := receive(peer.FrameSubSessionStart)
				send(peer.FrameSessionSnapshot, id, domain.SessionSnapshot{
					NodeEpoch: epoch, Seq: 10, Session: domain.Session{ID: sessionID},
				})
				snap, err := read("session.snapshot").AsSessionSnapshotFrame()
				if err != nil || snap.SubId != subID || snap.SessionId != sessionID {
					t.Fatalf("unexpected snapshot %+v (%v)", snap, err)
				}
				return id
			}
			deleted := subscribe("sub-deleted", "deleted")
			kept := subscribe("sub-kept", "kept")
			assertLive := func(seq int64) {
				t.Helper()
				send(peer.FrameSessionEvents, kept, map[string]any{
					"nodeEpoch": epoch,
					"events": []domain.StreamEvent{{
						Seq: seq, SessionID: "kept", Kind: domain.StreamEventKindMessage,
						PayloadJSON: json.RawMessage(`{"kind":"message","role":"assistant","text":"still live"}`),
					}},
				})
				frame, err := read("session.events").AsSessionEventsFrame()
				if err != nil || frame.SubId != "sub-kept" || len(frame.Events) != 1 {
					t.Fatalf("unexpected live events %+v (%v)", frame, err)
				}
			}
			if closeFirst {
				send(peer.FrameSessionClosed, deleted, nil)
			}
			send(peer.FrameShellDelta, "", domain.ShellDelta{NodeEpoch: "old", Seq: 100, RemovedIDs: []string{"deleted"}})
			send(peer.FrameShellDelta, "", domain.ShellDelta{NodeEpoch: epoch, Seq: 10, RemovedIDs: []string{"deleted"}})
			send(peer.FrameShellDelta, "", domain.ShellDelta{
				NodeEpoch: epoch, Seq: 11, RemovedIDs: []string{"kept"}, Upserts: []domain.SessionSummary{{ID: "kept"}},
			})
			assertLive(11)

			send(peer.FrameShellDelta, "", domain.ShellDelta{NodeEpoch: epoch, Seq: 12, RemovedIDs: []string{"deleted"}})
			if !closeFirst {
				send(peer.FrameSessionClosed, deleted, nil)
			}
			failure, err := read("session.subscription_error").AsSessionSubscriptionErrorFrame()
			if err != nil || failure.Code != api.ErrorCodeNotFound || failure.SubId != "sub-deleted" ||
				failure.NodeId != nodeID || failure.SessionId != "deleted" {
				t.Fatalf("unexpected terminal error %+v (%v)", failure, err)
			}
			send(peer.FrameShellDelta, "", domain.ShellDelta{NodeEpoch: epoch, Seq: 13, RemovedIDs: []string{"deleted"}})
			assertLive(13)
		})
	}
}

func TestWebSocketSessionSubscriptionErrorsAndRecovery(t *testing.T) {
	hubNode := newTestNode(t, "hub", "Hub", domain.NodeRoleHub)
	remoteNode := newTestNode(t, "peer", "Peer", domain.NodeRoleNode)
	server, err := transport.NewServer(transport.Config{Engine: hubNode.engine, AuthStore: hubNode.store})
	if err != nil {
		t.Fatal(err)
	}
	hubHTTP := httptest.NewServer(server)
	t.Cleanup(func() {
		hubHTTP.Close()
		_ = server.Close()
	})
	credential := pairNodeViaHTTP(t, hubHTTP.URL, "peer", "Peer")
	tunnel, err := peer.NewClient(peer.ClientConfig{
		HubURL: hubHTTP.URL, Credential: credential, Engine: remoteNode.engine,
	})
	if err != nil {
		t.Fatal(err)
	}
	startTunnel := func() func() {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = tunnel.Run(ctx)
		}()
		stop := func() {
			cancel()
			<-done
		}
		t.Cleanup(stop)
		waitHubPeerOnline(t, server.PeerHub, "peer")
		return stop
	}
	stopTunnel := startTunnel()
	ws := dialBrowserWS(t, hubHTTP)
	create := func(nodeID, title string) string {
		t.Helper()
		status, raw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/"+nodeID+"/sessions",
			map[string]string{"Idempotency-Key": title}, map[string]string{"title": title, "harness": "codex"})
		var response api.CreateSessionResponse
		if err := json.Unmarshal(raw, &response); err != nil || status != http.StatusCreated || response.Session.Id == "" {
			t.Fatalf("create session on %s: status=%d body=%s err=%v", nodeID, status, raw, err)
		}
		return response.Session.Id
	}
	subscribe := func(nodeID, sessionID, subID string, cursor *api.NodeCursor) {
		t.Helper()
		request := api.SubscribeSessionFrame{
			Type: api.SubscribeSessionFrameTypeSubscribeSession, NodeId: nodeID, SessionId: sessionID, SubId: subID,
		}
		if cursor != nil {
			request.AfterEpoch, request.AfterSeq = &cursor.NodeEpoch, &cursor.Seq
		}
		var frame api.WSClientFrame
		if err := frame.FromSubscribeSessionFrame(request); err != nil {
			t.Fatal(err)
		}
		writeWSClientFrame(t, ws, frame)
	}
	read := func(expectedType string) api.WSServerFrame {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for {
			kind, frame, err := readWSServerFrame(ctx, ws)
			if err != nil {
				t.Fatalf("wait for %s: %v", expectedType, err)
			}
			if kind == expectedType {
				return frame
			}
			if kind != "node.status" {
				t.Fatalf("expected %s, got %s", expectedType, kind)
			}
		}
	}
	assertError := func(nodeID, sessionID, subID string, code api.ErrorCode) {
		t.Helper()
		frame := read("session.subscription_error")
		got, err := frame.AsSessionSubscriptionErrorFrame()
		if err != nil || got.SubId != subID || got.NodeId != nodeID || got.SessionId != sessionID || got.Code != code {
			t.Fatalf("unexpected subscription error %+v, decode err=%v", got, err)
		}
	}

	for _, nodeID := range []string{"hub", "peer"} {
		id := create(nodeID, "delete-"+nodeID)
		status, body := httpJSON(t, http.MethodDelete, hubHTTP.URL+"/api/nodes/"+nodeID+"/sessions/"+id, nil, nil)
		if status != http.StatusOK {
			t.Fatalf("delete session: %d %s", status, body)
		}
		subscribe(nodeID, id, "deleted-"+nodeID, nil)
		assertError(nodeID, id, "deleted-"+nodeID, api.ErrorCodeNotFound)
		var unsubscribe api.WSClientFrame
		if err := unsubscribe.FromUnsubscribeSessionFrame(api.UnsubscribeSessionFrame{
			Type: api.UnsubscribeSessionFrameTypeUnsubscribeSession, SubId: "deleted-" + nodeID,
		}); err != nil {
			t.Fatal(err)
		}
		writeWSClientFrame(t, ws, unsubscribe)
	}

	for _, nodeID := range []string{"hub", "peer"} {
		for _, mode := range []string{"snapshot", "live", "awaiting_ack"} {
			t.Run(nodeID+"/"+mode, func(t *testing.T) {
				ws := dialBrowserWS(t, hubHTTP)
				id := create(nodeID, "delete-"+nodeID+"-"+mode)
				paged := mode != "snapshot"
				// Local subscriptions may address the same node by its alias.
				address := nodeID
				if nodeID == "hub" {
					address = "local"
				}
				var request api.WSClientFrame
				if err := request.FromSubscribeSessionFrame(api.SubscribeSessionFrame{
					Type:  api.SubscribeSessionFrameTypeSubscribeSession,
					SubId: mode, NodeId: address, SessionId: id, HistoryPages: &paged,
				}); err != nil {
					t.Fatal(err)
				}
				writeWSClientFrame(t, ws, request)

				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				for {
					kind, frame, err := readWSServerFrame(ctx, ws)
					if err != nil {
						t.Fatalf("wait for initial session state: %v", err)
					}
					if kind == "node.status" {
						continue
					}
					if kind == "session.snapshot" && !paged {
						break
					}
					if kind != "session.history" || !paged {
						t.Fatalf("unexpected initialization frame %s", kind)
					}
					page, err := frame.AsSessionHistoryFrame()
					if err != nil || page.SubId != mode || page.NodeId != address || page.SessionId != id {
						t.Fatalf("unexpected history page %+v, decode err=%v", page, err)
					}
					if mode == "awaiting_ack" {
						if page.Index != 0 || page.Done {
							t.Fatalf("expected first page with no completion, got %+v", page)
						}
						// No ACK is sent, even after successful DELETE.
						break
					}
					var ack api.WSClientFrame
					if err := ack.FromSessionHistoryAckFrame(api.SessionHistoryAckFrame{
						Type: api.SessionHistoryAckFrameTypeSessionHistoryAck, SubId: mode, Index: page.Index,
					}); err != nil {
						t.Fatal(err)
					}
					writeWSClientFrame(t, ws, ack)
					if page.Done {
						break
					}
				}

				status, body := httpJSON(t, http.MethodDelete, hubHTTP.URL+"/api/nodes/"+nodeID+"/sessions/"+id, nil, nil)
				if status != http.StatusOK {
					t.Fatalf("delete session: %d %s", status, body)
				}
				for {
					kind, frame, err := readWSServerFrame(ctx, ws)
					if err != nil {
						t.Fatalf("wait for addressed not_found after DELETE: %v", err)
					}
					if kind == "node.status" {
						continue
					}
					if kind != "session.subscription_error" {
						t.Fatalf("expected terminal subscription error, got %s", kind)
					}
					failure, err := frame.AsSessionSubscriptionErrorFrame()
					if err != nil || failure.Code != api.ErrorCodeNotFound ||
						failure.SubId != mode || failure.NodeId != address || failure.SessionId != id {
						t.Fatalf("unexpected terminal subscription error %+v, decode err=%v", failure, err)
					}
					break
				}
			})
		}
	}

	id := create("peer", "survives-offline")
	stopTunnel()
	statusFrame := read("node.status")
	status, err := statusFrame.AsNodeStatusFrame()
	if err != nil || status.NodeId != "peer" || status.State != api.NodeStateOffline {
		t.Fatalf("expected peer offline before subscribing, got %+v err=%v", status, err)
	}
	subscribe("peer", id, "waiting-offline", nil)
	assertError("peer", id, "waiting-offline", api.ErrorCodeNodeOffline)

	startTunnel()
	frame := read("session.snapshot")
	snapshot, err := frame.AsSessionSnapshotFrame()
	if err != nil || snapshot.NodeId != "peer" || snapshot.SessionId != id || snapshot.SubId != "waiting-offline" {
		t.Fatalf("expected snapshot on original subscription, got %+v err=%v", snapshot, err)
	}

	subscribe("peer", id, "catch-up", &api.NodeCursor{NodeEpoch: snapshot.NodeEpoch, Seq: snapshot.Seq})
	frame = read("session.events")
	events, err := frame.AsSessionEventsFrame()
	if err != nil || events.SubId != "catch-up" || events.NodeId != "peer" ||
		events.SessionId != id || events.NodeEpoch != snapshot.NodeEpoch || events.Events == nil || len(events.Events) != 0 {
		t.Fatalf("expected empty catch-up acknowledgement, got %+v err=%v", events, err)
	}
}
