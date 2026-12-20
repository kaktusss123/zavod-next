package transport_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

func TestSessionHistoryDoesNotWaitForOtherBrowsers(t *testing.T) {
	for _, route := range []string{"local", "peer"} {
		t.Run(route, func(t *testing.T) {
			hubNode := newTestNode(t, "history-hub", "Hub", domain.NodeRoleHub)
			server, err := transport.NewServer(transport.Config{Engine: hubNode.engine, AuthStore: hubNode.store})
			if err != nil {
				t.Fatal(err)
			}
			hubHTTP := httptest.NewServer(server)
			t.Cleanup(func() {
				hubHTTP.Close()
				_ = server.Close()
			})
			node := hubNode
			if route == "peer" {
				node = newTestNode(t, "history-peer", "Peer", domain.NodeRoleNode)
				tunnel, err := peer.NewClient(peer.ClientConfig{
					HubURL: hubHTTP.URL, Credential: pairNodeViaHTTP(t, hubHTTP.URL, node.nodeID, "History Peer"), Engine: node.engine,
				})
				if err != nil {
					t.Fatal(err)
				}
				startHistoryTunnel(t, tunnel, server.PeerHub, node.nodeID)
			}

			ctx := context.Background()
			create := func(title string) string {
				t.Helper()
				result, err := node.engine.CreateSession(ctx, domain.CreateSessionCmd{CommandID: title, Harness: "codex", Title: title})
				if err != nil {
					t.Fatal(err)
				}
				return result.Session.ID
			}
			fastID := create("Independent history")
			if err := node.engine.StopSession(ctx, fastID); err != nil {
				t.Fatal(err)
			}
			const message = "independent history message"
			queued, err := node.engine.SubmitInput(ctx, domain.SubmitInputCmd{
				CommandID: "queue message", SessionID: fastID, Mode: domain.InputModeQueue, Text: message,
			})
			if err != nil || queued.QueuedMessage == nil {
				t.Fatalf("queue independent message: %v", err)
			}
			expected, err := node.store.ReadSessionSnapshot(ctx, fastID)
			if err != nil {
				t.Fatal(err)
			}
			openHistory := func(id string) *websocket.Conn {
				t.Helper()
				ws := dialBrowserWS(t, hubHTTP)
				paged := true
				var frame api.WSClientFrame
				if err := frame.FromSubscribeSessionFrame(api.SubscribeSessionFrame{
					Type: api.SubscribeSessionFrameTypeSubscribeSession, SubId: id, NodeId: node.nodeID, SessionId: id, HistoryPages: &paged,
				}); err != nil {
					t.Fatal(err)
				}
				writeWSClientFrame(t, ws, frame)
				return ws
			}
			readPage := func(ctx context.Context, ws *websocket.Conn, id string) api.SessionHistoryFrame {
				t.Helper()
				for {
					kind, frame, err := readWSServerFrame(ctx, ws)
					if err != nil {
						t.Fatalf("read history for %s: %v", id, err)
					}
					if kind == "node.status" {
						continue
					}
					if kind != "session.history" {
						t.Fatalf("expected history for %s, got %s", id, kind)
					}
					page, err := frame.AsSessionHistoryFrame()
					if err != nil || page.SubId != id || page.SessionId != id || page.NodeId != node.nodeID {
						t.Fatalf("invalid history for %s: %+v, %v", id, page, err)
					}
					return page
				}
			}

			// Use separate browser connections and leave both their first ACKs unsent.
			// The fast snapshot must finish before either slow ACK can time out.
			slowCtx, cancelSlow := context.WithTimeout(ctx, 3*time.Second)
			defer cancelSlow()
			for _, title := range []string{"Slow history A", "Slow history B"} {
				id := create(title)
				if first := readPage(slowCtx, openHistory(id), id); first.Index != 0 || first.Session == nil || first.Done {
					t.Fatalf("invalid slow history baseline for %s", title)
				}
			}
			fastCtx, cancelFast := context.WithTimeout(ctx, 3*time.Second)
			defer cancelFast()
			fastWS := openHistory(fastID)
			// An independent mutation must also finish while the slow tabs wait.
			write := domain.CreateSessionCmd{CommandID: "independent write", Harness: "codex", Title: "Independent write"}
			if route == "peer" {
				_, err = server.PeerHub.CreateSession(fastCtx, node.nodeID, write)
			} else {
				_, err = node.engine.CreateSession(fastCtx, write)
			}
			if err != nil {
				t.Fatalf("independent mutation: %v", err)
			}
			var streams, queue int
			var eventSeqs []int64
			var cut int64
			for index := int64(0); ; index++ {
				page := readPage(fastCtx, fastWS, fastID)
				if index == 0 {
					cut = page.Seq
					if page.Session == nil || page.Session.Id != fastID || !page.Session.QueuePaused || cut < expected.Seq {
						t.Fatalf("invalid independent history session: %+v", page)
					}
				}
				if page.Index != index || page.Seq != cut || page.BaseSeq != 0 || page.NodeEpoch != expected.NodeEpoch {
					t.Fatalf("inconsistent independent history page: %+v", page)
				}
				streams += len(page.Streams)
				queue += len(page.Queue)
				for _, item := range page.Queue {
					if item.Id != queued.QueuedMessage.ID || item.Text != message {
						t.Fatalf("unexpected queue item: %+v", item)
					}
				}
				for _, event := range page.Events {
					eventSeqs = append(eventSeqs, event.Seq)
				}
				var ack api.WSClientFrame
				if err := ack.FromSessionHistoryAckFrame(api.SessionHistoryAckFrame{
					Type: api.SessionHistoryAckFrameTypeSessionHistoryAck, SubId: fastID, Index: index,
				}); err != nil {
					t.Fatal(err)
				}
				writeWSClientFrame(t, fastWS, ack)
				if page.Done {
					break
				}
			}
			if streams != len(expected.Streams) || queue != len(expected.Queue) || len(eventSeqs) != len(expected.Events) {
				t.Fatalf("incomplete independent history: %d streams, %d queue items, %d events", streams, queue, len(eventSeqs))
			}
			for i, event := range expected.Events {
				if eventSeqs[i] != event.Seq {
					t.Fatalf("independent history event %d: seq %d, want %d", i, eventSeqs[i], event.Seq)
				}
			}
		})
	}
}

func startHistoryTunnel(t *testing.T, tunnel *peer.Client, hub *peer.Hub, nodeID string) func() {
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
	waitHubPeerOnline(t, hub, nodeID)
	return stop
}

func TestLargeSessionHistoryAndPeerReconnect(t *testing.T) {
	hubNode := newTestNode(t, "history-hub", "Hub", domain.NodeRoleHub)
	remote := newTestNode(t, "history-peer", "Peer", domain.NodeRoleNode)
	server, err := transport.NewServer(transport.Config{Engine: hubNode.engine, AuthStore: hubNode.store})
	if err != nil {
		t.Fatal(err)
	}
	hubHTTP := httptest.NewServer(server)
	t.Cleanup(func() {
		hubHTTP.Close()
		_ = server.Close()
	})
	tunnel, err := peer.NewClient(peer.ClientConfig{
		HubURL: hubHTTP.URL, Credential: pairNodeViaHTTP(t, hubHTTP.URL, remote.nodeID, "History Peer"), Engine: remote.engine,
	})
	if err != nil {
		t.Fatal(err)
	}
	startTunnel := func() func() {
		t.Helper()
		return startHistoryTunnel(t, tunnel, server.PeerHub, remote.nodeID)
	}
	stopTunnel := startTunnel()

	// Race instrumentation scans hundreds of megabytes for this fixture.
	// Keep the total budget separate from the per-frame progress deadline.
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	create := func(title string) string {
		t.Helper()
		result, err := remote.engine.CreateSession(ctx, domain.CreateSessionCmd{CommandID: title, Harness: "codex", Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return result.Session.ID
	}
	sid, fastID := create("Large history"), create("Independent history")
	if err := remote.engine.StopSession(ctx, sid); err != nil {
		t.Fatal(err)
	}

	const queueCount = 65
	text := strings.Repeat("x", 1<<20)
	firstMessageID := ""
	for n := 1; n <= queueCount; n++ {
		prefix := fmt.Sprintf("queue-%02d", n)
		result, err := remote.engine.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: prefix, SessionID: sid, Mode: domain.InputModeQueue, Text: prefix + text,
		})
		if err != nil || !result.Accepted || result.QueuedMessage == nil {
			t.Fatalf("submit queued message %d: %v", n, err)
		}
		if n == 1 {
			firstMessageID = result.QueuedMessage.ID
		}
	}

	ws := dialBrowserWS(t, hubHTTP)
	paged := true
	subscribe := func(subID, id string, cursor *api.NodeCursor) {
		t.Helper()
		req := api.SubscribeSessionFrame{
			Type: api.SubscribeSessionFrameTypeSubscribeSession, SubId: subID, NodeId: remote.nodeID, SessionId: id, HistoryPages: &paged,
		}
		if cursor != nil {
			req.AfterEpoch, req.AfterSeq = &cursor.NodeEpoch, &cursor.Seq
		}
		var frame api.WSClientFrame
		if err := frame.FromSubscribeSessionFrame(req); err != nil {
			t.Fatal(err)
		}
		writeWSClientFrame(t, ws, frame)
	}
	ack := func(page api.SessionHistoryFrame) {
		t.Helper()
		var frame api.WSClientFrame
		if err := frame.FromSessionHistoryAckFrame(api.SessionHistoryAckFrame{
			Type: api.SessionHistoryAckFrameTypeSessionHistoryAck, SubId: page.SubId, Index: page.Index,
		}); err != nil {
			t.Fatal(err)
		}
		writeWSClientFrame(t, ws, frame)
	}
	unsubscribe := func(subID string) {
		t.Helper()
		var frame api.WSClientFrame
		if err := frame.FromUnsubscribeSessionFrame(api.UnsubscribeSessionFrame{
			Type: api.UnsubscribeSessionFrameTypeUnsubscribeSession, SubId: subID,
		}); err != nil {
			t.Fatal(err)
		}
		writeWSClientFrame(t, ws, frame)
	}
	read := func() (string, api.WSServerFrame) {
		t.Helper()
		frameCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		kind, frame, err := readWSServerFrame(frameCtx, ws)
		if err != nil {
			t.Fatal(err)
		}
		if kind == "session.subscription_error" {
			failure, _ := frame.AsSessionSubscriptionErrorFrame()
			t.Fatalf("unexpected subscription error %s for %s", failure.Code, failure.SubId)
		}
		return kind, frame
	}
	readPage := func(subID string) api.SessionHistoryFrame {
		t.Helper()
		for {
			frameCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, raw, err := ws.Read(frameCtx)
			cancel()
			if err != nil {
				t.Fatal(err)
			}
			var decoded struct {
				api.SessionHistoryFrame
				FrameType string `json:"type"`
				Code      string `json:"code"`
			}
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("decode history %s: %v", subID, err)
			}
			if decoded.FrameType == "session.subscription_error" {
				t.Fatalf("unexpected subscription error %s for %s", decoded.Code, decoded.SubId)
			}
			if decoded.FrameType == "node.status" {
				continue
			}
			if decoded.FrameType != "session.history" {
				t.Fatalf("wait for history %s: got %s", subID, decoded.FrameType)
			}
			decoded.Type = api.SessionHistoryFrameTypeSessionHistory
			if decoded.SubId != subID {
				t.Fatalf("decode history %s: subId=%q", subID, decoded.SubId)
			}
			return decoded.SessionHistoryFrame
		}
	}

	subscribe("large", sid, nil)
	first := readPage("large")
	if first.Index != 0 || first.Session == nil || !first.Session.QueuePaused || first.BaseSeq != 0 || first.Done {
		t.Fatal("invalid baseline before the large history")
	}

	// Withhold the large page's credit while an unrelated read and a queue
	// edit finish, then verify the initial baseline predates the edit.
	subscribe("fast", fastID, nil)
	for {
		page := readPage("fast")
		ack(page)
		if page.Done {
			break
		}
	}
	unsubscribe("fast")
	writeCtx, cancelWrite := context.WithTimeout(ctx, 3*time.Second)
	_, err = server.PeerHub.UpdateQueuedMessage(writeCtx, remote.nodeID, sid, firstMessageID, "edited while history awaits credit")
	cancelWrite()
	if err != nil {
		t.Fatalf("remote write while the large subscription was stalled: %v", err)
	}

	ack(first)
	var queueItems, enqueueEvents, textBytes int
	var lastSeq int64
	for index := int64(1); ; index++ {
		page := readPage("large")
		if page.Index != index || page.Seq != first.Seq || page.BaseSeq != 0 || page.NodeEpoch != first.NodeEpoch {
			t.Fatalf("inconsistent large history page at index %d", index)
		}
		for _, message := range page.Queue {
			queueItems++
			if message.Position != int64(queueItems) || !strings.HasPrefix(message.Text, fmt.Sprintf("queue-%02d", queueItems)) ||
				len(message.Text) != len(text)+8 || message.State != api.QueuedMessageStatePaused {
				t.Fatalf("queue row %d differs from the original read snapshot", queueItems)
			}
			textBytes += len(message.Text)
		}
		for _, event := range page.Events {
			if event.Seq <= lastSeq || event.Seq > first.Seq {
				t.Fatalf("invalid event seq %d after %d", event.Seq, lastSeq)
			}
			lastSeq = event.Seq
			queueEvent, err := event.Payload.AsQueueEventPayload()
			if err != nil || queueEvent.Action != api.QueueActionEnqueued {
				continue
			}
			enqueueEvents++
			prefix := fmt.Sprintf("queue-%02d", enqueueEvents)
			if queueEvent.Message == nil || len(queueEvent.Message.Text) != len(text)+len(prefix) ||
				!strings.HasPrefix(queueEvent.Message.Text, prefix) {
				t.Fatalf("missing enqueue data for %s", prefix)
			}
			textBytes += len(queueEvent.Message.Text)
		}
		ack(page)
		if page.Done {
			break
		}
	}
	if queueItems != queueCount || enqueueEvents != queueCount || textBytes <= 128<<20 {
		t.Fatalf("incomplete large history: %d queued, %d enqueue events, %d bytes", queueItems, enqueueEvents, textBytes)
	}

	kind, raw := read()
	live, err := raw.AsSessionEventsFrame()
	if kind != "session.events" || err != nil || live.SubId != "large" || len(live.Events) != 1 || live.Events[0].Seq <= first.Seq {
		t.Fatalf("concurrent edit did not follow the snapshot: type=%s err=%v", kind, err)
	}
	edit, err := live.Events[0].Payload.AsQueueEventPayload()
	if err != nil || edit.Message == nil || edit.Message.Text != "edited while history awaits credit" {
		t.Fatal("concurrent queue edit missing from the live stream")
	}
	cursor := api.NodeCursor{NodeEpoch: first.NodeEpoch, Seq: live.Events[0].Seq}

	stopTunnel()
	for {
		kind, raw := read()
		if kind == "node.status" {
			status, err := raw.AsNodeStatusFrame()
			if err == nil && status.NodeId == remote.nodeID && status.State == api.NodeStateOffline {
				break
			}
		}
	}
	if _, err := remote.engine.UpdateQueuedMessage(ctx, sid, firstMessageID, "edited while offline"); err != nil {
		t.Fatal(err)
	}
	startTunnel()
	for {
		kind, raw := read()
		if kind == "session.resync_required" {
			hint, err := raw.AsSessionResyncRequiredFrame()
			if err == nil && hint.SubId == "large" && hint.Reason == api.ResyncReasonNodeReconnected {
				break
			}
		}
	}

	unsubscribe("large")
	subscribe("recovery", sid, &cursor)
	queueItems = 0
	replayedEvents := 0
	for index := int64(0); ; index++ {
		page := readPage("recovery")
		if page.Index != index || page.BaseSeq != cursor.Seq || page.NodeEpoch != cursor.NodeEpoch || page.Seq <= cursor.Seq {
			t.Fatalf("recovery did not reuse the accepted cursor: index=%d base=%d seq=%d", page.Index, page.BaseSeq, page.Seq)
		}
		for _, message := range page.Queue {
			queueItems++
			if message.Position != int64(queueItems) || (queueItems == 1 && message.Text != "edited while offline") {
				t.Fatalf("recovery queue differs at position %d", queueItems)
			}
		}
		for _, event := range page.Events {
			replayedEvents++
			change, err := event.Payload.AsQueueEventPayload()
			if err != nil || event.Seq <= cursor.Seq || change.Message == nil || change.Message.Text != "edited while offline" {
				t.Fatalf("recovery replayed a prior or unexpected event at seq %d", event.Seq)
			}
		}
		ack(page)
		if page.Done {
			break
		}
	}
	if queueItems != queueCount || replayedEvents != 1 {
		t.Fatalf("recovery loaded %d queue items and %d events", queueItems, replayedEvents)
	}
}

func TestWebSocketEndpointsNegotiateCompression(t *testing.T) {
	hubNode := newTestNode(t, "compress-hub", "Hub", domain.NodeRoleHub)
	remote := newTestNode(t, "compress-peer", "Peer", domain.NodeRoleNode)
	server, err := transport.NewServer(transport.Config{Engine: hubNode.engine, AuthStore: hubNode.store})
	if err != nil {
		t.Fatal(err)
	}
	hubHTTP := httptest.NewServer(server)
	t.Cleanup(func() {
		hubHTTP.Close()
		_ = server.Close()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Browser /api/ws negotiates permessage-deflate when offered.
	wsURL := "ws" + strings.TrimPrefix(hubHTTP.URL, "http") + "/api/ws"
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		CompressionMode: websocket.CompressionNoContextTakeover,
	})
	if err != nil {
		t.Fatalf("dial /api/ws: %v", err)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "done") }()
	if ext := resp.Header.Get("Sec-WebSocket-Extensions"); !strings.Contains(ext, "permessage-deflate") {
		t.Fatalf("/api/ws Sec-WebSocket-Extensions = %q, want permessage-deflate", ext)
	}

	// Peer /api/peer/connect negotiates permessage-deflate via peer.Client.DialOnce.
	cred := pairNodeViaHTTP(t, hubHTTP.URL, remote.nodeID, "Compress Peer")
	tunnel, err := peer.NewClient(peer.ClientConfig{
		HubURL:     hubHTTP.URL,
		Credential: cred,
		Engine:     remote.engine,
	})
	if err != nil {
		t.Fatalf("peer.NewClient: %v", err)
	}
	peerConn, peerResp, err := tunnel.DialOnce(ctx)
	if err != nil {
		t.Fatalf("peer DialOnce: %v", err)
	}
	defer func() { _ = peerConn.Close(websocket.StatusNormalClosure, "done") }()
	if peerResp == nil || !strings.Contains(peerResp.Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate") {
		var ext string
		if peerResp != nil {
			ext = peerResp.Header.Get("Sec-WebSocket-Extensions")
		}
		t.Fatalf("/api/peer/connect Sec-WebSocket-Extensions = %q, want permessage-deflate", ext)
	}
}

func TestSessionHistoryDeferToolBodiesAndHydrateOverHTTP(t *testing.T) {
	for _, route := range []string{"local", "peer"} {
		t.Run(route, func(t *testing.T) {
			hubNode := newTestNode(t, "defer-hub", "Hub", domain.NodeRoleHub)
			server, err := transport.NewServer(transport.Config{Engine: hubNode.engine, AuthStore: hubNode.store})
			if err != nil {
				t.Fatal(err)
			}
			hubHTTP := httptest.NewServer(server)
			t.Cleanup(func() {
				hubHTTP.Close()
				_ = server.Close()
			})

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			owner := hubNode
			var peerTunnel *peer.Client
			if route == "peer" {
				owner = newTestNode(t, "defer-peer", "Peer", domain.NodeRoleNode)
				var tErr error
				peerTunnel, tErr = peer.NewClient(peer.ClientConfig{
					HubURL:     hubHTTP.URL,
					Credential: pairNodeViaHTTP(t, hubHTTP.URL, owner.nodeID, "Defer Peer"),
					Engine:     owner.engine,
				})
				if tErr != nil {
					t.Fatal(tErr)
				}
				startHistoryTunnel(t, peerTunnel, server.PeerHub, owner.nodeID)
			}

			created, err := owner.engine.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			sessionID := created.Session.ID
			rootStream := sessionID + ":root"
			fullCmd := "echo " + strings.Repeat("abc", 400)
			fullArgs := fmt.Sprintf(`{"command":%q,"cwd":"/repo"}`, fullCmd)
			fullOut := "line-1\nline-2\n"

			mustRaw := func(v any) json.RawMessage {
				raw, mErr := json.Marshal(v)
				if mErr != nil {
					t.Fatal(mErr)
				}
				return raw
			}
			if _, err := owner.store.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
				{StreamID: rootStream, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustRaw(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: "call/with/slash", Name: "bash", Category: domain.ToolCallCategoryBash,
					Status: domain.ToolCallStatusRunning, Summary: fullCmd, RawArguments: fullArgs,
				})},
				{StreamID: rootStream, TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: mustRaw(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: "call/with/slash", Name: "bash", Category: domain.ToolCallCategoryBash,
					Status: domain.ToolCallStatusCompleted, Output: fullOut, OutputTruncated: true,
				})},
				{StreamID: rootStream, TurnID: "t1", Kind: domain.StreamEventKindToolCall, SecretToolCallID: "tc-sec", PayloadJSON: mustRaw(domain.ToolCallEventPayload{
					Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-sec", Name: "bash", Category: domain.ToolCallCategoryBash,
					Status: domain.ToolCallStatusCompleted, Summary: "SECRET-CMD", RawArguments: `{"command":"SECRET-CMD"}`, Output: "SECRET-OUT",
				})},
			}); err != nil {
				t.Fatal(err)
			}

			readHistoryTool := func(subID string, deferBodies bool) *api.ToolCallEventPayload {
				t.Helper()
				browser := dialBrowserWS(t, hubHTTP)
				paged := true
				subReq := api.SubscribeSessionFrame{
					Type:         api.SubscribeSessionFrameTypeSubscribeSession,
					SubId:        subID,
					NodeId:       owner.nodeID,
					SessionId:    sessionID,
					HistoryPages: &paged,
				}
				if deferBodies {
					deferFlag := true
					subReq.DeferToolBodies = &deferFlag
				}
				var subFrame api.WSClientFrame
				if err := subFrame.FromSubscribeSessionFrame(subReq); err != nil {
					t.Fatal(err)
				}
				writeWSClientFrame(t, browser, subFrame)

				var found *api.ToolCallEventPayload
				for {
					kind, frame, rErr := readWSServerFrame(ctx, browser)
					if rErr != nil {
						t.Fatalf("read history frame (%s): %v", subID, rErr)
					}
					if kind != "session.history" {
						continue
					}
					hf, aErr := frame.AsSessionHistoryFrame()
					if aErr != nil {
						t.Fatal(aErr)
					}
					if hf.SubId != subID {
						continue
					}
					for _, ev := range hf.Events {
						if tc, tcErr := ev.Payload.AsToolCallEventPayload(); tcErr == nil && tc.ToolCallId == "call/with/slash" {
							cp := tc
							found = &cp
						}
					}
					var ackFrame api.WSClientFrame
					if err := ackFrame.FromSessionHistoryAckFrame(api.SessionHistoryAckFrame{
						Type:  api.SessionHistoryAckFrameTypeSessionHistoryAck,
						SubId: subID,
						Index: hf.Index,
					}); err != nil {
						t.Fatal(err)
					}
					writeWSClientFrame(t, browser, ackFrame)
					if hf.Done {
						break
					}
				}
				return found
			}

			// 1. Subscribe with deferToolBodies=true and verify tool payload is thin and marked detailsDeferred.
			deferredTC := readHistoryTool("sub-defer", true)
			if deferredTC == nil {
				t.Fatal("missing deferred tool_call in session.history")
			}
			if deferredTC.DetailsDeferred == nil || !*deferredTC.DetailsDeferred {
				t.Fatalf("expected detailsDeferred=true, got %+v", deferredTC)
			}
			if deferredTC.Output != nil && *deferredTC.Output != "" {
				t.Fatalf("expected omitted output, got %q", *deferredTC.Output)
			}
			if deferredTC.RawArguments != nil && *deferredTC.RawArguments != "" {
				t.Fatalf("expected omitted rawArguments, got %q", *deferredTC.RawArguments)
			}

			// 2. Hydrate full details via GET /api/nodes/{nodeId}/sessions/{id}/tool-call.
			q := url.Values{}
			q.Set("streamId", rootStream)
			q.Set("turnId", "t1")
			q.Set("toolCallId", "call/with/slash")
			detailURL := fmt.Sprintf("%s/api/nodes/%s/sessions/%s/tool-call?%s", hubHTTP.URL, owner.nodeID, sessionID, q.Encode())
			resp, err := http.Get(detailURL)
			if err != nil {
				t.Fatalf("GET tool-call: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET tool-call status = %d, want 200", resp.StatusCode)
			}
			var details api.ToolCallDetailsResponse
			if err := json.NewDecoder(resp.Body).Decode(&details); err != nil {
				t.Fatal(err)
			}
			if details.Summary == nil || *details.Summary != fullCmd ||
				details.RawArguments == nil || *details.RawArguments != fullArgs ||
				details.Output == nil || *details.Output != fullOut ||
				details.OutputTruncated == nil || !*details.OutputTruncated {
				t.Fatalf("hydrated details mismatch: %+v", details)
			}

			// 3. Secret-marked tool call stays redacted on HTTP hydration.
			q.Set("toolCallId", "tc-sec")
			secResp, err := http.Get(fmt.Sprintf("%s/api/nodes/%s/sessions/%s/tool-call?%s", hubHTTP.URL, owner.nodeID, sessionID, q.Encode()))
			if err != nil {
				t.Fatalf("GET secret tool-call: %v", err)
			}
			defer func() { _ = secResp.Body.Close() }()
			if secResp.StatusCode != http.StatusOK {
				t.Fatalf("GET secret tool-call status = %d, want 200", secResp.StatusCode)
			}
			var secDetails api.ToolCallDetailsResponse
			if err := json.NewDecoder(secResp.Body).Decode(&secDetails); err != nil {
				t.Fatal(err)
			}
			rawSec, _ := json.Marshal(secDetails)
			if strings.Contains(string(rawSec), "SECRET-") {
				t.Fatalf("GET secret tool-call leaked secret: %s", string(rawSec))
			}

			// 4. Legacy subscribe without deferToolBodies still delivers full bodies inline.
			legacyTC := readHistoryTool("sub-legacy", false)
			if legacyTC == nil || (legacyTC.DetailsDeferred != nil && *legacyTC.DetailsDeferred) ||
				legacyTC.Output == nil || *legacyTC.Output != fullOut {
				t.Fatalf("legacy subscribe did not receive full body: %+v", legacyTC)
			}

			// 5. HTTP error-status paths: 400 for missing params, 404 for missing session/toolCallId,
			// and 503 when a remote peer is offline.
			checkStatus := func(rawURL string, want int) {
				t.Helper()
				r, reqErr := http.Get(rawURL)
				if reqErr != nil {
					t.Fatalf("GET %s: %v", rawURL, reqErr)
				}
				defer func() { _ = r.Body.Close() }()
				if r.StatusCode != want {
					t.Fatalf("GET %s status = %d, want %d", rawURL, r.StatusCode, want)
				}
			}
			checkStatus(fmt.Sprintf("%s/api/nodes/%s/sessions/%s/tool-call?toolCallId=x", hubHTTP.URL, owner.nodeID, sessionID), http.StatusBadRequest)
			checkStatus(fmt.Sprintf("%s/api/nodes/%s/sessions/%s/tool-call?streamId=%s", hubHTTP.URL, owner.nodeID, sessionID, url.QueryEscape(rootStream)), http.StatusBadRequest)
			checkStatus(fmt.Sprintf("%s/api/nodes/%s/sessions/%s/tool-call?streamId=%s&turnId=t1&toolCallId=missing", hubHTTP.URL, owner.nodeID, sessionID, url.QueryEscape(rootStream)), http.StatusNotFound)
			checkStatus(fmt.Sprintf("%s/api/nodes/%s/sessions/missing-session/tool-call?streamId=%s&turnId=t1&toolCallId=x", hubHTTP.URL, owner.nodeID, url.QueryEscape(rootStream)), http.StatusNotFound)
			if route == "peer" && peerTunnel != nil {
				checkStatus(fmt.Sprintf("%s/api/nodes/offline-peer-id/sessions/%s/tool-call?streamId=%s&turnId=t1&toolCallId=x", hubHTTP.URL, sessionID, url.QueryEscape(rootStream)), http.StatusServiceUnavailable)
			}
		})
	}
}
