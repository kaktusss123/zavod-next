package transport_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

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
		waitHubPeerOnline(t, server.PeerHub, remote.nodeID)
		return stop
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
			kind, frame := read()
			if kind == "node.status" {
				continue
			}
			if kind != "session.history" {
				t.Fatalf("wait for history %s: got %s", subID, kind)
			}
			page, err := frame.AsSessionHistoryFrame()
			if err != nil || page.SubId != subID {
				t.Fatalf("decode history %s: subId=%q, error=%v", subID, page.SubId, err)
			}
			return page
		}
	}

	subscribe("large", sid, nil)
	first := readPage("large")
	if first.Index != 0 || first.Session == nil || !first.Session.QueuePaused || first.BaseSeq != 0 || first.Done {
		t.Fatal("invalid baseline before the large history")
	}

	// Withhold the large page's credit. Output for the fast subscription and
	// a writer RPC must finish while that history still owns its read snapshot.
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
