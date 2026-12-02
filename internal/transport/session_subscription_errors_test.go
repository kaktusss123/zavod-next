package transport_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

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
