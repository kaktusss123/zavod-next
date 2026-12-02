package transport_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

func httpJSON(t *testing.T, method, url string, headers map[string]string, body any) (int, []byte) {
	t.Helper()
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	rawResp, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, rawResp
}

func pairNodeViaHTTP(t *testing.T, hubBaseURL, nodeID, name string) string {
	t.Helper()
	status, invRaw := httpJSON(t, http.MethodPost, hubBaseURL+"/api/peer/invites", nil, auth.CreatePeerInviteRequest{
		Name:       name,
		TTLSeconds: 300,
	})
	if status != http.StatusCreated {
		t.Fatalf("create invite: status=%d body=%s", status, string(invRaw))
	}
	var inv auth.CreatePeerInviteResponse
	if err := json.Unmarshal(invRaw, &inv); err != nil {
		t.Fatalf("decode invite: %v", err)
	}

	status, joinRaw := httpJSON(t, http.MethodPost, hubBaseURL+"/api/peer/join", nil, auth.PeerJoinRequest{
		Token:  inv.Token,
		NodeID: nodeID,
		Name:   name,
	})
	if status != http.StatusCreated {
		t.Fatalf("peer join: status=%d body=%s", status, string(joinRaw))
	}
	var joined auth.PeerJoinResponse
	if err := json.Unmarshal(joinRaw, &joined); err != nil {
		t.Fatalf("decode join: %v", err)
	}
	if joined.PeerID != nodeID || joined.Credential == "" {
		t.Fatalf("unexpected join response: %+v", joined)
	}
	return joined.Credential
}

// TestTwoNodeOpenFeedRecovery verifies end-to-end open-feed recovery across peer tunnel drops:
// One open browser WS on Hub subscribed to shell + session(work-mac, S) ->
// ONLY work-mac peer tunnel drops -> offline turn + queue edit execute locally on work-mac ->
// work-mac peer tunnel reconnects -> the SAME browser WS WITHOUT reconnecting receives
// updated shell.snapshot AND updated session.snapshot containing both the new turn and edited queue.
func TestTwoNodeOpenFeedRecovery(t *testing.T) {
	hubNode := newTestNode(t, "home-vm", "Home VM", domain.NodeRoleHub)
	workNode := newTestNode(t, "work-mac", "Work Mac", domain.NodeRoleNode)

	hubSrv, err := transport.NewServer(transport.Config{
		Engine:    hubNode.engine,
		AuthStore: hubNode.store,
	})
	if err != nil {
		t.Fatalf("NewServer hub: %v", err)
	}
	t.Cleanup(func() { _ = hubSrv.Close() })

	hubHTTP := httptest.NewServer(hubSrv)
	t.Cleanup(hubHTTP.Close)

	cred := pairNodeViaHTTP(t, hubHTTP.URL, "work-mac", "Work Mac")

	// Start peer tunnel #1 from work-mac to Hub.
	peerClient1, err := peer.NewClient(peer.ClientConfig{
		HubURL:      hubHTTP.URL,
		Credential:  cred,
		Engine:      workNode.engine,
		BaseBackoff: 50 * time.Millisecond,
		MaxBackoff:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	tunnel1Ctx, cancelTunnel1 := context.WithCancel(context.Background())
	tunnel1Done := make(chan struct{})
	go func() {
		defer close(tunnel1Done)
		_ = peerClient1.Run(tunnel1Ctx)
	}()
	t.Cleanup(func() {
		cancelTunnel1()
		<-tunnel1Done
	})

	waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWait()
	if err := peerClient1.WaitConnected(waitCtx); err != nil {
		t.Fatalf("wait peer tunnel1 connected: %v", err)
	}
	waitHubPeerOnline(t, hubSrv.PeerHub, "work-mac")

	// Verify GET /api/nodes lists both home-vm and work-mac online.
	status, nodesRaw := httpJSON(t, http.MethodGet, hubHTTP.URL+"/api/nodes", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/nodes: %d %s", status, string(nodesRaw))
	}
	var nodesResp api.ListNodesResponse
	if err := json.Unmarshal(nodesRaw, &nodesResp); err != nil {
		t.Fatalf("decode nodes: %v", err)
	}
	if nodesResp.LocalNodeId != "home-vm" || len(nodesResp.Nodes) != 2 {
		t.Fatalf("unexpected nodes response: %+v", nodesResp)
	}

	// Create session S on work-mac through Hub HTTP.
	status, createRaw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/work-mac/sessions", map[string]string{
		"Idempotency-Key": "cmd-create-s1",
	}, map[string]any{
		"title":   "Office Task",
		"harness": "codex",
	})
	if status != http.StatusCreated {
		t.Fatalf("create remote session: %d %s", status, string(createRaw))
	}
	var created api.CreateSessionResponse
	if err := json.Unmarshal(createRaw, &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	sessionID := created.Session.Id

	// Hub MUST NOT persist remote sessions into its own local SQLite.
	if _, err := hubNode.store.GetSession(context.Background(), sessionID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected hub local SQLite NOT to contain remote session, got err=%v", err)
	}

	// Run an initial turn on work-mac via Hub HTTP so the driver process is active,
	// then call Stop (which pauses the queue and transitions stopping -> interrupted) and enqueue message M.
	status, send1Raw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/work-mac/sessions/"+sessionID+"/input", map[string]string{
		"Idempotency-Key": "cmd-initial-turn",
	}, map[string]any{
		"mode": "send",
		"text": "initial turn",
	})
	if status != http.StatusOK {
		t.Fatalf("initial remote input: %d %s", status, string(send1Raw))
	}

	status, _ = httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/work-mac/sessions/"+sessionID+"/stop", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("stop remote session: %d", status)
	}
	stopDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(stopDeadline) {
		sess, sErr := workNode.store.GetSession(context.Background(), sessionID)
		if sErr == nil && sess.Status != domain.SessionStatusStopping {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	status, enqRaw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/work-mac/sessions/"+sessionID+"/input", map[string]string{
		"Idempotency-Key": "cmd-enq-1",
	}, map[string]any{
		"mode": "queue",
		"text": "draft A",
	})
	if status != http.StatusOK {
		t.Fatalf("enqueue remote input: %d %s", status, string(enqRaw))
	}
	var enqResp api.SubmitInputResponse
	if err := json.Unmarshal(enqRaw, &enqResp); err != nil || enqResp.QueuedMessage == nil {
		t.Fatalf("decode enqueue resp: err=%v resp=%+v", err, enqResp)
	}
	queuedMsgID := enqResp.QueuedMessage.Id

	// Open ONE browser WS on Hub and subscribe to shell + session(work-mac, S).
	browserWS := dialBrowserWS(t, hubHTTP)

	var subShellFrame api.WSClientFrame
	_ = subShellFrame.FromSubscribeShellFrame(api.SubscribeShellFrame{
		Type:    api.SubscribeShellFrameTypeSubscribeShell,
		Cursors: map[string]api.NodeCursor{},
	})
	writeWSClientFrame(t, browserWS, subShellFrame)

	var subSessFrame api.WSClientFrame
	_ = subSessFrame.FromSubscribeSessionFrame(api.SubscribeSessionFrame{
		Type:      api.SubscribeSessionFrameTypeSubscribeSession,
		SubId:     "sub-recovery",
		NodeId:    "work-mac",
		SessionId: sessionID,
	})
	writeWSClientFrame(t, browserWS, subSessFrame)

	// Wait for initial shell.snapshot(work-mac) and session.snapshot(sub-recovery).
	var initialShellSeq int64
	var gotInitialShell, gotInitialSession bool
	deadlineCtx, cancelDeadline := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelDeadline()

	for !gotInitialShell || !gotInitialSession {
		disc, frame, err := readWSServerFrame(deadlineCtx, browserWS)
		if err != nil {
			t.Fatalf("read initial ws frames: %v", err)
		}
		switch disc {
		case "shell.snapshot":
			sf, _ := frame.AsShellSnapshotFrame()
			if sf.NodeId == "work-mac" {
				gotInitialShell = true
				initialShellSeq = sf.Seq
			}
		case "session.snapshot":
			sf, _ := frame.AsSessionSnapshotFrame()
			if sf.SubId == "sub-recovery" && sf.NodeId == "work-mac" && sf.SessionId == sessionID {
				gotInitialSession = true
				if len(sf.State.Queue) != 1 || sf.State.Queue[0].Text != "draft A" {
					t.Fatalf("unexpected initial queue: %+v", sf.State.Queue)
				}
			}
		}
	}

	// Drop ONLY work-mac peer tunnel while browser WS stays open!
	cancelTunnel1()
	<-tunnel1Done

	// Browser WS must observe node.status(work-mac, offline).
	offlineCtx, cancelOffline := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelOffline()
	for {
		disc, frame, err := readWSServerFrame(offlineCtx, browserWS)
		if err != nil {
			t.Fatalf("wait node offline frame: %v", err)
		}
		if disc == "node.status" {
			nf, _ := frame.AsNodeStatusFrame()
			if nf.NodeId == "work-mac" && nf.State == api.NodeStateOffline {
				break
			}
		}
	}

	// Execute offline work directly on work-mac local engine:
	// (1) run a new turn ("office turn prompt" -> "reply:office turn prompt"),
	// (2) edit the queued message ("draft A" -> "edited B in office").
	if _, err := workNode.engine.SubmitInput(context.Background(), domain.SubmitInputCmd{
		CommandID: "cmd-office-turn",
		SessionID: sessionID,
		Mode:      domain.InputModeSend,
		Text:      "office turn prompt",
	}); err != nil {
		t.Fatalf("offline local SubmitInput: %v", err)
	}

	// Wait briefly for the fake driver to emit assistant reply + turn completed into SQLite.
	pollDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(pollDeadline) {
		snap, err := workNode.store.ReadSessionSnapshot(context.Background(), sessionID)
		if err == nil && snap.Session.Status == domain.SessionStatusIdle {
			hasAssistant := false
			for _, ev := range snap.Events {
				if ev.Kind == domain.StreamEventKindMessage && strings.Contains(string(ev.PayloadJSON), "reply:office turn prompt") {
					hasAssistant = true
					break
				}
			}
			if hasAssistant {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}

	updatedQ, err := workNode.engine.UpdateQueuedMessage(context.Background(), sessionID, queuedMsgID, "edited B in office")
	if err != nil {
		t.Fatalf("offline local UpdateQueuedMessage: %v", err)
	}
	if updatedQ.Version != 2 || updatedQ.Text != "edited B in office" {
		t.Fatalf("unexpected updated queued message: %+v", updatedQ)
	}

	// Reconnect ONLY work-mac peer tunnel to Hub (browser WS stays open without reconnecting!).
	peerClient2, err := peer.NewClient(peer.ClientConfig{
		HubURL:      hubHTTP.URL,
		Credential:  cred,
		Engine:      workNode.engine,
		BaseBackoff: 50 * time.Millisecond,
		MaxBackoff:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient 2: %v", err)
	}
	tunnel2Ctx, cancelTunnel2 := context.WithCancel(context.Background())
	tunnel2Done := make(chan struct{})
	go func() {
		defer close(tunnel2Done)
		_ = peerClient2.Run(tunnel2Ctx)
	}()
	t.Cleanup(func() {
		cancelTunnel2()
		<-tunnel2Done
	})

	// On the SAME browser WS WITHOUT reconnecting or resending subscribe frames, we must receive:
	// 1. node.status(work-mac, online)
	// 2. refreshed shell.snapshot(work-mac) with seq > initialShellSeq
	// 3. refreshed session.snapshot(sub-recovery, work-mac, S) with office turn + edited queued message!
	var gotOnline, gotRefreshedShell, gotRefreshedSession bool
	recoverCtx, cancelRecover := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelRecover()

	for !gotOnline || !gotRefreshedShell || !gotRefreshedSession {
		disc, frame, err := readWSServerFrame(recoverCtx, browserWS)
		if err != nil {
			t.Fatalf("wait recovery frames (online=%v shell=%v session=%v): %v", gotOnline, gotRefreshedShell, gotRefreshedSession, err)
		}
		switch disc {
		case "node.status":
			nf, _ := frame.AsNodeStatusFrame()
			if nf.NodeId == "work-mac" && nf.State == api.NodeStateOnline {
				gotOnline = true
			}
		case "shell.snapshot":
			sf, _ := frame.AsShellSnapshotFrame()
			if sf.NodeId == "work-mac" && sf.Seq > initialShellSeq && len(sf.Items) == 1 {
				gotRefreshedShell = true
			}
		case "session.snapshot":
			sf, _ := frame.AsSessionSnapshotFrame()
			if sf.SubId != "sub-recovery" || sf.NodeId != "work-mac" || sf.SessionId != sessionID {
				continue
			}
			hasOfficeUser := false
			hasOfficeAssistant := false
			for _, ev := range sf.State.Events {
				if mp, err := ev.Payload.AsMessageEventPayload(); err == nil {
					if mp.Text == "office turn prompt" {
						hasOfficeUser = true
					}
					if mp.Text == "reply:office turn prompt" {
						hasOfficeAssistant = true
					}
				}
			}
			hasEditedQueue := len(sf.State.Queue) == 1 &&
				sf.State.Queue[0].Id == queuedMsgID &&
				sf.State.Queue[0].Text == "edited B in office" &&
				sf.State.Queue[0].Version == 2

			if hasOfficeUser && hasOfficeAssistant && hasEditedQueue {
				gotRefreshedSession = true
			}
		}
	}

	// Verify live streaming continues on the SAME sub-recovery after recovery!
	newTitle := "Post-Reconnect Title"
	if _, err := workNode.engine.PatchSession(context.Background(), domain.PatchSessionCmd{
		SessionID: sessionID,
		Title:     &newTitle,
	}); err != nil {
		t.Fatalf("post-reconnect PatchSession: %v", err)
	}

	liveCtx, cancelLive := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelLive()
	for {
		disc, frame, err := readWSServerFrame(liveCtx, browserWS)
		if err != nil {
			t.Fatalf("wait post-reconnect live event: %v", err)
		}
		if disc == "session.events" {
			ef, _ := frame.AsSessionEventsFrame()
			if ef.SubId == "sub-recovery" && len(ef.Events) > 0 {
				if sp, err := ef.Events[0].Payload.AsSessionEventPayload(); err == nil && sp.Session != nil && sp.Session.Title == newTitle {
					break
				}
			}
		}
	}
}

// TestHubToPeerErrorSemantics503Vs502 verifies exact separation:
// - peer offline BEFORE forwarding -> HTTP 503 node_offline (never reaches peer)
// - peer tunnel drops AFTER forwarding while RPC is in flight -> HTTP 502 peer_outcome_uncertain.
func TestHubToPeerErrorSemantics503Vs502(t *testing.T) {
	hubNode := newTestNode(t, "home-vm", "Home VM", domain.NodeRoleHub)
	workNode := newTestNode(t, "work-mac", "Work Mac", domain.NodeRoleNode)

	enteredCh := make(chan struct{}, 1)
	releaseCh := make(chan struct{})
	t.Cleanup(func() { close(releaseCh) })

	wrappedWork := &blockingInputEngine{
		EngineService: workNode.engine,
		enteredCh:     enteredCh,
		releaseCh:     releaseCh,
	}

	hubSrv, err := transport.NewServer(transport.Config{
		Engine:    hubNode.engine,
		AuthStore: hubNode.store,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = hubSrv.Close() })

	hubHTTP := httptest.NewServer(hubSrv)
	t.Cleanup(hubHTTP.Close)

	cred := pairNodeViaHTTP(t, hubHTTP.URL, "work-mac", "Work Mac")

	// 1. Peer is offline BEFORE forwarding -> 503 Service Unavailable (node_offline).
	status, raw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/work-mac/sessions/s-1/input", map[string]string{
		"Idempotency-Key": "cmd-offline-1",
	}, map[string]any{
		"mode": "send",
		"text": "should not forward",
	})
	if status != http.StatusServiceUnavailable {
		t.Fatalf("offline peer status: got %d, want 503 (%s)", status, string(raw))
	}
	var offlineErr api.ErrorResponse
	if err := json.Unmarshal(raw, &offlineErr); err != nil {
		t.Fatalf("decode 503 body: %v", err)
	}
	if offlineErr.Code != api.ErrorCodeNodeOffline {
		t.Fatalf("503 error code: got %q, want %q", offlineErr.Code, api.ErrorCodeNodeOffline)
	}
	if wrappedWork.callCount() != 0 {
		t.Fatalf("expected remote engine not to be called when offline, got %d calls", wrappedWork.callCount())
	}

	// 2. Connect peer tunnel, send command, drop tunnel mid-flight -> 502 Bad Gateway (peer_outcome_uncertain).
	pc, err := peer.NewClient(peer.ClientConfig{
		HubURL:      hubHTTP.URL,
		Credential:  cred,
		Engine:      wrappedWork,
		BaseBackoff: 5 * time.Second, // don't auto-reconnect immediately during assertion
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	pcCtx, cancelPC := context.WithCancel(context.Background())
	pcDone := make(chan struct{})
	go func() {
		defer close(pcDone)
		_ = pc.Run(pcCtx)
	}()
	t.Cleanup(func() {
		cancelPC()
		<-pcDone
	})

	waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWait()
	if err := pc.WaitConnected(waitCtx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}
	waitHubPeerOnline(t, hubSrv.PeerHub, "work-mac")

	type httpRes struct {
		status int
		body   []byte
	}
	resCh := make(chan httpRes, 1)
	go func() {
		st, b := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/work-mac/sessions/s-1/input", map[string]string{
			"Idempotency-Key": "cmd-inflight-1",
		}, map[string]any{
			"mode": "send",
			"text": "forwarded before drop",
		})
		resCh <- httpRes{status: st, body: b}
	}()

	// Wait until remote node actually received the RPC frame over the tunnel.
	select {
	case <-enteredCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for RPC to reach remote node")
	}

	// Drop tunnel while RPC is in flight!
	cancelPC()
	<-pcDone

	select {
	case res := <-resCh:
		if res.status != http.StatusBadGateway {
			t.Fatalf("in-flight drop status: got %d, want 502 (%s)", res.status, string(res.body))
		}
		var errResp api.ErrorResponse
		if err := json.Unmarshal(res.body, &errResp); err != nil {
			t.Fatalf("decode 502 body: %v", err)
		}
		if errResp.Code != api.ErrorCodePeerOutcomeUncertain {
			t.Fatalf("502 error code: got %q, want %q", errResp.Code, api.ErrorCodePeerOutcomeUncertain)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for 502 response")
	}
}

// TestSlowBrowserWSBackpressureDoesNotBlockFastClient verifies bounded WS send buffers:
// a stalled slow client is closed by backpressure without blocking or stalling a fast client.
func TestSlowBrowserWSBackpressureDoesNotBlockFastClient(t *testing.T) {
	node := newTestNode(t, "local-node", "Local", domain.NodeRoleLocal)
	engine := &observedSessionEngine{EngineService: node.engine, closed: make(chan struct{})}

	srv, err := transport.NewServer(transport.Config{
		Engine:           engine,
		AuthStore:        node.store,
		WSSendBufferSize: 4,
		WSWriteTimeout:   5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	httpSrv := httptest.NewUnstartedServer(srv)
	listener := &observedWSListener{Listener: httpSrv.Listener, accepted: make(chan *observedWSConn, 2)}
	httpSrv.Listener = listener
	httpSrv.Start()
	t.Cleanup(httpSrv.Close)

	created, err := node.engine.CreateSession(context.Background(), domain.CreateSessionCmd{
		CommandID: "cmd-bp-sess",
		Title:     "Backpressure Test",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessionID := created.Session.ID

	// Pause queue so enqueued messages accumulate as events without invoking driver turns.
	if err := node.engine.StopSession(context.Background(), sessionID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}

	fastWS := dialBrowserWS(t, httpSrv)
	<-listener.accepted
	slowWS := dialBrowserWS(t, httpSrv)
	slowConn := <-listener.accepted

	var subFast, subSlow api.WSClientFrame
	_ = subFast.FromSubscribeSessionFrame(api.SubscribeSessionFrame{
		Type:      api.SubscribeSessionFrameTypeSubscribeSession,
		SubId:     "sub-fast",
		NodeId:    "local",
		SessionId: sessionID,
	})
	_ = subSlow.FromSubscribeSessionFrame(api.SubscribeSessionFrame{
		Type:      api.SubscribeSessionFrameTypeSubscribeSession,
		SubId:     "sub-slow",
		NodeId:    "local",
		SessionId: sessionID,
	})
	// Subscribe in order so the recorder observes the slow subscription's Close.
	initCtx, cancelInit := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelInit()
	writeWSClientFrame(t, fastWS, subFast)
	if disc, _, err := readWSServerFrame(initCtx, fastWS); err != nil || disc != "session.snapshot" {
		t.Fatalf("fast initial snapshot: disc=%q err=%v", disc, err)
	}
	writeWSClientFrame(t, slowWS, subSlow)
	if disc, _, err := readWSServerFrame(initCtx, slowWS); err != nil || disc != "session.snapshot" {
		t.Fatalf("slow initial snapshot: disc=%q err=%v", disc, err)
	}

	// Fast client continuously reads frames.
	const burstSize = 8
	fastGotBurst := make(chan struct{}, burstSize)
	fastGotMarker := make(chan struct{})
	fastErrCh := make(chan error, 1)
	fastCtx, cancelFast := context.WithCancel(context.Background())
	defer cancelFast()
	go func() {
		for {
			disc, frame, err := readWSServerFrame(fastCtx, fastWS)
			if err != nil {
				fastErrCh <- err
				return
			}
			if disc == "session.events" {
				ef, _ := frame.AsSessionEventsFrame()
				for _, ev := range ef.Events {
					qp, err := ev.Payload.AsQueueEventPayload()
					if err != nil || qp.Message == nil {
						continue
					}
					switch qp.Message.Text {
					case "queued input":
						fastGotBurst <- struct{}{}
					case "FINAL_MARKER":
						close(fastGotMarker)
						return
					}
				}
			}
		}
	}()

	// Keep one write blocked until the slow client's queue overflows and the fast
	// client receives its marker. This does not depend on filling TCP buffers.
	burstCtx, cancelBurst := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancelBurst()
	gate := heldWSWrite{ctx: burstCtx, started: make(chan struct{}), release: make(chan struct{})}
	slowConn.hold <- gate
	for i := range burstSize {
		_, err := node.engine.SubmitInput(burstCtx, domain.SubmitInputCmd{
			CommandID: "cmd-burst-" + string(rune('a'+i)),
			SessionID: sessionID,
			Mode:      domain.InputModeQueue,
			Text:      "queued input",
		})
		if err != nil {
			t.Fatalf("burst SubmitInput %d: %v", i, err)
		}
		if i == 0 {
			select {
			case <-gate.started:
			case <-burstCtx.Done():
				t.Fatalf("wait for slow client's blocked write: %v", burstCtx.Err())
			}
		}
		select {
		case <-fastGotBurst:
		case err := <-fastErrCh:
			t.Fatalf("fast client failed during burst: %v", err)
		case <-burstCtx.Done():
			t.Fatalf("fast client stalled during burst: %v", burstCtx.Err())
		}
	}

	// Publish final marker after burst -> fast client MUST receive it without blocking.
	if _, err := node.engine.SubmitInput(burstCtx, domain.SubmitInputCmd{
		CommandID: "cmd-final-marker",
		SessionID: sessionID,
		Mode:      domain.InputModeQueue,
		Text:      "FINAL_MARKER",
	}); err != nil {
		t.Fatalf("final marker SubmitInput: %v", err)
	}

	select {
	case <-fastGotMarker:
	case err := <-fastErrCh:
		t.Fatalf("fast client unexpectedly failed: %v", err)
	case <-burstCtx.Done():
		t.Fatalf("fast client stalled or missed final marker: %v", burstCtx.Err())
	}
	select {
	case <-engine.closed:
	case <-burstCtx.Done():
		t.Fatalf("slow subscription did not hit backpressure: %v", burstCtx.Err())
	}
	close(gate.release)

	// Slow client MUST receive explicit backpressure notification and server-side
	// StatusPolicyViolation close frame with reason "backpressure" (NOT test context timeout).
	slowCtx, cancelSlow := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelSlow()
	var (
		gotBackpressureResync bool
		closeErr              error
	)
	for {
		disc, frame, err := readWSServerFrame(slowCtx, slowWS)
		if err != nil {
			closeErr = err
			break
		}
		if disc == "session.resync_required" {
			if rf, rErr := frame.AsSessionResyncRequiredFrame(); rErr == nil && rf.Reason == api.ResyncReasonBackpressure {
				gotBackpressureResync = true
			}
		}
	}
	if errors.Is(closeErr, context.DeadlineExceeded) {
		t.Fatalf("slow WS client timed out instead of being closed by server: %v", closeErr)
	}
	if status := websocket.CloseStatus(closeErr); status != websocket.StatusPolicyViolation || !strings.Contains(closeErr.Error(), "backpressure") {
		t.Fatalf("expected server close with StatusPolicyViolation and reason backpressure, got status=%v err=%v (gotBackpressureResync=%v)", status, closeErr, gotBackpressureResync)
	}
	if !gotBackpressureResync {
		t.Fatalf("expected slow WS client to receive session.resync_required(reason=backpressure) before close, closeErr=%v", closeErr)
	}
}

// TestPairingInviteJoinConnectRevoke401 verifies full E2E pairing:
// invite -> join -> connect -> revoke -> immediate disconnect + 401 on reconnect.
func TestPairingInviteJoinConnectRevoke401(t *testing.T) {
	hubNode := newTestNode(t, "home-vm", "Home VM", domain.NodeRoleHub)
	workNode := newTestNode(t, "work-mac", "Work Mac", domain.NodeRoleNode)

	hubSrv, err := transport.NewServer(transport.Config{
		Engine:    hubNode.engine,
		AuthStore: hubNode.store,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = hubSrv.Close() })

	hubHTTP := httptest.NewServer(hubSrv)
	t.Cleanup(hubHTTP.Close)

	// 1. Invite
	status, invRaw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/peer/invites", nil, auth.CreatePeerInviteRequest{
		Name:       "Work Mac",
		TTLSeconds: 300,
	})
	if status != http.StatusCreated {
		t.Fatalf("create invite: %d %s", status, string(invRaw))
	}
	var inv auth.CreatePeerInviteResponse
	if err := json.Unmarshal(invRaw, &inv); err != nil {
		t.Fatalf("decode invite: %v", err)
	}

	// 2. Join
	status, joinRaw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/peer/join", nil, auth.PeerJoinRequest{
		Token:  inv.Token,
		NodeID: "work-mac",
		Name:   "Work Mac",
	})
	if status != http.StatusCreated {
		t.Fatalf("join: %d %s", status, string(joinRaw))
	}
	var joined auth.PeerJoinResponse
	if err := json.Unmarshal(joinRaw, &joined); err != nil {
		t.Fatalf("decode join: %v", err)
	}

	// Re-using consumed invite must fail with 401.
	replayStatus, _ := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/peer/join", nil, auth.PeerJoinRequest{
		Token:  inv.Token,
		NodeID: "work-mac-2",
	})
	if replayStatus != http.StatusUnauthorized {
		t.Fatalf("consumed invite replay: got %d, want 401", replayStatus)
	}

	// 3. Connect
	pc, err := peer.NewClient(peer.ClientConfig{
		HubURL:      hubHTTP.URL,
		Credential:  joined.Credential,
		Engine:      workNode.engine,
		BaseBackoff: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	pcCtx, cancelPC := context.WithCancel(context.Background())
	pcDone := make(chan struct{})
	go func() {
		defer close(pcDone)
		_ = pc.Run(pcCtx)
	}()
	t.Cleanup(func() {
		cancelPC()
		<-pcDone
	})

	waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWait()
	if err := pc.WaitConnected(waitCtx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}
	waitHubPeerOnline(t, hubSrv.PeerHub, "work-mac")
	workInfo, err := workNode.engine.NodeInfo(t.Context())
	if err != nil {
		t.Fatalf("read work-mac epoch: %v", err)
	}

	// Wait for the browser to subscribe before revoking the peer. The WebSocket
	// upgrade alone does not mean the browser will receive the offline event.
	browserWS := dialBrowserWS(t, hubHTTP)
	var subShellFrame api.WSClientFrame
	if err := subShellFrame.FromSubscribeShellFrame(api.SubscribeShellFrame{
		Type:    api.SubscribeShellFrameTypeSubscribeShell,
		Cursors: map[string]api.NodeCursor{},
	}); err != nil {
		t.Fatalf("encode shell subscription: %v", err)
	}
	writeWSClientFrame(t, browserWS, subShellFrame)
	shellCtx, cancelShell := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelShell()
	for {
		disc, frame, err := readWSServerFrame(shellCtx, browserWS)
		if err != nil {
			t.Fatalf("wait for work-mac shell in epoch %q: %v", workInfo.NodeEpoch, err)
		}
		if disc != "shell.snapshot" {
			continue
		}
		snapshot, err := frame.AsShellSnapshotFrame()
		if err != nil {
			t.Fatalf("decode shell snapshot: %v", err)
		}
		if snapshot.NodeId == "work-mac" && snapshot.NodeEpoch == workInfo.NodeEpoch {
			break
		}
	}

	// 4. Revoke via HTTP DELETE /api/peers/work-mac -> drops active tunnel immediately!
	revStatus, revRaw := httpJSON(t, http.MethodDelete, hubHTTP.URL+"/api/peers/work-mac", nil, nil)
	if revStatus != http.StatusOK {
		t.Fatalf("revoke peer: %d %s", revStatus, string(revRaw))
	}

	offCtx, cancelOff := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelOff()
	for {
		disc, frame, err := readWSServerFrame(offCtx, browserWS)
		if err != nil {
			t.Fatalf("wait offline after revoke: %v", err)
		}
		if disc == "node.status" {
			nf, _ := frame.AsNodeStatusFrame()
			if nf.NodeId == "work-mac" && nf.State == api.NodeStateOffline {
				break
			}
		}
	}

	// 5. Reconnecting with revoked credential MUST fail with HTTP 401 Unauthorized.
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelDial()
	conn, resp, err := pc.DialOnce(dialCtx)
	if err == nil {
		_ = conn.Close(websocket.StatusNormalClosure, "unexpected")
		t.Fatal("expected revoked peer dial to fail with 401")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected HTTP 401 on revoked peer reconnect, got resp=%v err=%v", resp, err)
	}
}

// TestHTTPRestLocalAliasAndSPAFallback verifies local/nodeId routing, JSON error responses, and SPA fallback.
func TestHTTPRestLocalAliasAndSPAFallback(t *testing.T) {
	node := newTestNode(t, "my-laptop", "My Laptop", domain.NodeRoleLocal)

	staticFS := fstest.MapFS{
		"index.html":    &fstest.MapFile{Data: []byte("<!doctype html><div id=app>zavod</div>")},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log('ok');")},
	}

	srv, err := transport.NewServer(transport.Config{
		Engine:    node.engine,
		AuthStore: node.store,
		StaticFS:  staticFS,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	httpSrv := httptest.NewServer(srv)
	t.Cleanup(httpSrv.Close)

	// Create session via "local" alias.
	status, raw := httpJSON(t, http.MethodPost, httpSrv.URL+"/api/nodes/local/sessions", map[string]string{
		"Idempotency-Key": "cmd-local-1",
	}, map[string]any{
		"title":   "Local Task",
		"harness": "codex",
	})
	if status != http.StatusCreated {
		t.Fatalf("create via local alias: %d %s", status, string(raw))
	}
	var created api.CreateSessionResponse
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}

	// Replay with same Idempotency-Key via real nodeId ("my-laptop") -> 200 OK, created=false.
	status, replayRaw := httpJSON(t, http.MethodPost, httpSrv.URL+"/api/nodes/my-laptop/sessions", map[string]string{
		"Idempotency-Key": "cmd-local-1",
	}, map[string]any{
		"title":   "Local Task",
		"harness": "codex",
	})
	if status != http.StatusOK {
		t.Fatalf("idempotent replay: %d %s", status, string(replayRaw))
	}
	var replayed api.CreateSessionResponse
	if err := json.Unmarshal(replayRaw, &replayed); err != nil || replayed.Created || replayed.Session.Id != created.Session.Id {
		t.Fatalf("unexpected replay response: %+v err=%v", replayed, err)
	}

	// Missing Idempotency-Key -> JSON 400 bad_request.
	status, badRaw := httpJSON(t, http.MethodPost, httpSrv.URL+"/api/nodes/local/sessions", nil, map[string]any{"harness": "codex"})
	if status != http.StatusBadRequest {
		t.Fatalf("missing Idempotency-Key: got %d, want 400 (%s)", status, string(badRaw))
	}
	var badErr api.ErrorResponse
	if err := json.Unmarshal(badRaw, &badErr); err != nil || badErr.Code != api.ErrorCodeBadRequest {
		t.Fatalf("expected bad_request JSON, got %s", string(badRaw))
	}

	// SPA static asset & client-side route fallback.
	status, idxRaw := httpJSON(t, http.MethodGet, httpSrv.URL+"/sessions/123", nil, nil)
	if status != http.StatusOK || !strings.Contains(string(idxRaw), "zavod") {
		t.Fatalf("SPA fallback: status=%d body=%s", status, string(idxRaw))
	}
	status, jsRaw := httpJSON(t, http.MethodGet, httpSrv.URL+"/assets/app.js", nil, nil)
	if status != http.StatusOK || !strings.Contains(string(jsRaw), "console.log") {
		t.Fatalf("static asset: status=%d body=%s", status, string(jsRaw))
	}
	// Unknown /api/* path must return JSON 404, NOT index.html!
	status, api404Raw := httpJSON(t, http.MethodGet, httpSrv.URL+"/api/does-not-exist", nil, nil)
	if status != http.StatusNotFound {
		t.Fatalf("unknown /api path: status=%d body=%s", status, string(api404Raw))
	}
	var api404 api.ErrorResponse
	if err := json.Unmarshal(api404Raw, &api404); err != nil || api404.Code != api.ErrorCodeNotFound {
		t.Fatalf("expected not_found JSON on /api/*, got %s", string(api404Raw))
	}
}

// TestPeerClientAutoReconnectWithIdleSessionSub verifies that a single running
// peer.Client.Run(ctx) with an active idle session subscription (0 new events)
// does NOT deadlock in connectAndServe when the Hub drops the tunnel; the SAME Client.Run
// automatically reconnects and restores event delivery on the same open browser WS.
func TestPeerClientAutoReconnectWithIdleSessionSub(t *testing.T) {
	hubNode := newTestNode(t, "home-vm", "Home VM", domain.NodeRoleHub)
	workNode := newTestNode(t, "work-mac", "Work Mac", domain.NodeRoleNode)

	hubSrv, err := transport.NewServer(transport.Config{
		Engine:    hubNode.engine,
		AuthStore: hubNode.store,
	})
	if err != nil {
		t.Fatalf("NewServer hub: %v", err)
	}
	t.Cleanup(func() { _ = hubSrv.Close() })

	hubHTTP := httptest.NewServer(hubSrv)
	t.Cleanup(hubHTTP.Close)

	cred := pairNodeViaHTTP(t, hubHTTP.URL, "work-mac", "Work Mac")

	// Start ONE peer.Client that stays running across the drop and must auto-reconnect on its own.
	pc, err := peer.NewClient(peer.ClientConfig{
		HubURL:      hubHTTP.URL,
		Credential:  cred,
		Engine:      workNode.engine,
		BaseBackoff: 50 * time.Millisecond,
		MaxBackoff:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	pcCtx, cancelPC := context.WithCancel(context.Background())
	pcDone := make(chan struct{})
	go func() {
		defer close(pcDone)
		_ = pc.Run(pcCtx)
	}()
	t.Cleanup(func() {
		cancelPC()
		<-pcDone
	})

	waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWait()
	if err := pc.WaitConnected(waitCtx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}
	waitHubPeerOnline(t, hubSrv.PeerHub, "work-mac")

	// Create session S on work-mac.
	status, createRaw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/work-mac/sessions", map[string]string{
		"Idempotency-Key": "cmd-idle-sub-create",
	}, map[string]any{
		"title":   "Idle Sub Session",
		"harness": "codex",
	})
	if status != http.StatusCreated {
		t.Fatalf("create remote session: %d %s", status, string(createRaw))
	}
	var created api.CreateSessionResponse
	if err := json.Unmarshal(createRaw, &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	sessionID := created.Session.Id

	// Open browser WS and subscribe to the IDLE session S (no events will be emitted before drop!).
	browserWS := dialBrowserWS(t, hubHTTP)
	var subSessFrame api.WSClientFrame
	_ = subSessFrame.FromSubscribeSessionFrame(api.SubscribeSessionFrame{
		Type:      api.SubscribeSessionFrameTypeSubscribeSession,
		SubId:     "sub-idle",
		NodeId:    "work-mac",
		SessionId: sessionID,
	})
	writeWSClientFrame(t, browserWS, subSessFrame)

	initCtx, cancelInit := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelInit()
	for {
		disc, frame, err := readWSServerFrame(initCtx, browserWS)
		if err != nil {
			t.Fatalf("wait initial session.snapshot: %v", err)
		}
		if disc == "session.snapshot" {
			sf, _ := frame.AsSessionSnapshotFrame()
			if sf.SubId == "sub-idle" && sf.SessionId == sessionID {
				break
			}
		}
	}

	// Forcefully break the tunnel from the Hub side while the session subscription is completely idle (0 events).
	hubSrv.PeerHub.DisconnectPeer("work-mac")

	// The SAME browser WS must observe offline -> online -> refreshed session.snapshot
	// as the SAME peer.Client.Run(ctx) automatically reconnects without deadlocking.
	var sawOffline, sawOnline, sawRefreshedSnap bool
	recoverCtx, cancelRecover := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelRecover()
	for !sawOffline || !sawOnline || !sawRefreshedSnap {
		disc, frame, err := readWSServerFrame(recoverCtx, browserWS)
		if err != nil {
			t.Fatalf("wait auto-reconnect recovery (offline=%v online=%v snap=%v): %v", sawOffline, sawOnline, sawRefreshedSnap, err)
		}
		switch disc {
		case "node.status":
			nf, _ := frame.AsNodeStatusFrame()
			if nf.NodeId != "work-mac" {
				continue
			}
			if nf.State == api.NodeStateOffline {
				sawOffline = true
			} else if sawOffline && nf.State == api.NodeStateOnline {
				sawOnline = true
			}
		case "session.snapshot":
			sf, _ := frame.AsSessionSnapshotFrame()
			if sawOnline && sf.SubId == "sub-idle" && sf.SessionId == sessionID {
				sawRefreshedSnap = true
			}
		}
	}

	// Emit a new event on work-mac and verify the SAME open browser WS receives it on sub-idle.
	updatedTitle := "Recovered Idle Sub Title"
	if _, err := workNode.engine.PatchSession(context.Background(), domain.PatchSessionCmd{
		SessionID: sessionID,
		Title:     &updatedTitle,
	}); err != nil {
		t.Fatalf("PatchSession after reconnect: %v", err)
	}

	evCtx, cancelEv := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelEv()
	for {
		disc, frame, err := readWSServerFrame(evCtx, browserWS)
		if err != nil {
			t.Fatalf("wait post-reconnect live event: %v", err)
		}
		if disc == "session.events" {
			ef, _ := frame.AsSessionEventsFrame()
			if ef.SubId == "sub-idle" && len(ef.Events) > 0 {
				if sp, err := ef.Events[0].Payload.AsSessionEventPayload(); err == nil && sp.Session != nil && sp.Session.Title == updatedTitle {
					break
				}
			}
		}
	}
}

// TestRemoteShellDeltaBufferedDuringSnapshotFetch verifies end-to-end two-phase shell buffering:
// A remote node's shell.delta arriving while Hub is executing FetchShellSnapshot
// is NOT lost and arrives on the browser WS strictly AFTER shell.snapshot.
func TestRemoteShellDeltaBufferedDuringSnapshotFetch(t *testing.T) {
	hubNode := newTestNode(t, "home-vm", "Home VM", domain.NodeRoleHub)
	workNode := newTestNode(t, "work-mac", "Work Mac", domain.NodeRoleNode)

	enteredCh := make(chan struct{}, 1)
	releaseCh := make(chan struct{})
	released := false
	releaseOnce := func() {
		if !released {
			released = true
			close(releaseCh)
		}
	}
	t.Cleanup(releaseOnce)

	// Call #1 to SubscribeShell is the peer tunnel's live FrameSubShellStart stream.
	// Call #2 is the RPC MethodShellSnapshot triggered by browser subscribe.shell.
	wrappedWork := &delayedShellSnapshotEngine{
		EngineService: workNode.engine,
		pauseOnCall:   2,
		enteredCh:     enteredCh,
		releaseCh:     releaseCh,
	}

	hubSrv, err := transport.NewServer(transport.Config{
		Engine:    hubNode.engine,
		AuthStore: hubNode.store,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = hubSrv.Close() })

	hubHTTP := httptest.NewServer(hubSrv)
	t.Cleanup(hubHTTP.Close)

	cred := pairNodeViaHTTP(t, hubHTTP.URL, "work-mac", "Work Mac")

	pc, err := peer.NewClient(peer.ClientConfig{
		HubURL:      hubHTTP.URL,
		Credential:  cred,
		Engine:      wrappedWork,
		BaseBackoff: 50 * time.Millisecond,
		MaxBackoff:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	pcCtx, cancelPC := context.WithCancel(context.Background())
	pcDone := make(chan struct{})
	go func() {
		defer close(pcDone)
		_ = pc.Run(pcCtx)
	}()
	t.Cleanup(func() {
		cancelPC()
		<-pcDone
	})

	waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWait()
	if err := pc.WaitConnected(waitCtx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}
	waitHubPeerOnline(t, hubSrv.PeerHub, "work-mac")

	// Wait until the peer's live shell stream (call #1) is active on workNode.
	liveSubDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(liveSubDeadline) {
		wrappedWork.mu.Lock()
		n := wrappedWork.subCalls
		wrappedWork.mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Track when Hub actually receives the remote shell delta produced during FetchShellSnapshot.
	deltaSeenOnHub := make(chan domain.ShellDelta, 4)
	unsubHub := hubSrv.PeerHub.SubscribeHubEvents(func(ev peer.HubEvent) {
		if ev.Type == peer.HubEventShellDelta && ev.NodeID == "work-mac" && ev.ShellDelta != nil {
			select {
			case deltaSeenOnHub <- *ev.ShellDelta:
			default:
			}
		}
	})
	t.Cleanup(unsubHub)

	// Browser connects and sends subscribe.shell -> Hub starts FetchShellSnapshot (call #2, which pauses).
	browserWS := dialBrowserWS(t, hubHTTP)
	var subShellFrame api.WSClientFrame
	_ = subShellFrame.FromSubscribeShellFrame(api.SubscribeShellFrame{
		Type:    api.SubscribeShellFrameTypeSubscribeShell,
		Cursors: map[string]api.NodeCursor{},
	})
	writeWSClientFrame(t, browserWS, subShellFrame)

	select {
	case <-enteredCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for FetchShellSnapshot RPC to reach remote node")
	}

	// While FetchShellSnapshot is paused, create a session on work-mac so a live shell.delta arrives at Hub!
	created, err := workNode.engine.CreateSession(context.Background(), domain.CreateSessionCmd{
		CommandID: "cmd-mid-fetch-delta",
		Title:     "Mid-Fetch Delta Session",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession during FetchShellSnapshot: %v", err)
	}

	var midFetchDelta domain.ShellDelta
	select {
	case midFetchDelta = <-deltaSeenOnHub:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Hub to receive live shell.delta during FetchShellSnapshot")
	}

	// Release FetchShellSnapshot so Hub receives the older snapshot and must flush the buffered delta strictly after it.
	releaseOnce()

	var (
		gotSnap  bool
		snapSeq  int64
		gotDelta bool
	)
	readCtx, cancelRead := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelRead()
	for !gotDelta {
		disc, frame, err := readWSServerFrame(readCtx, browserWS)
		if err != nil {
			t.Fatalf("read browser WS frames (gotSnap=%v gotDelta=%v): %v", gotSnap, gotDelta, err)
		}
		switch disc {
		case "shell.snapshot":
			sf, _ := frame.AsShellSnapshotFrame()
			if sf.NodeId == "work-mac" {
				gotSnap = true
				snapSeq = sf.Seq
			}
		case "shell.delta":
			df, _ := frame.AsShellDeltaFrame()
			if df.NodeId != "work-mac" {
				continue
			}
			if !gotSnap {
				t.Fatalf("received remote shell.delta (seq=%d) BEFORE shell.snapshot!", df.Seq)
			}
			if df.Seq <= snapSeq {
				t.Fatalf("received stale shell.delta seq=%d <= snapshot seq=%d", df.Seq, snapSeq)
			}
			if df.Seq == midFetchDelta.Seq {
				for _, item := range df.Upserts {
					if item.Id == created.Session.ID {
						gotDelta = true
						break
					}
				}
			}
		}
	}
}

// TestBrowserWSOriginCheck verifies WebSocket Origin enforcement:
// /api/ws rejects cross-origin browser requests with HTTP 403 even on 127.0.0.1 and --trusted-lan,
// while permitting same-origin, non-browser (empty Origin), and explicitly configured AllowedOrigins.
func TestBrowserWSOriginCheck(t *testing.T) {
	dialWithOrigin := func(t *testing.T, baseURL, origin string) (*websocket.Conn, *http.Response, error) {
		t.Helper()
		wsURL := "ws" + baseURL[len("http"):] + "/api/ws"
		headers := http.Header{}
		if origin != "" {
			headers.Set("Origin", origin)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
	}

	t.Run("default loopback rejects evil origin and allows same-origin and empty origin", func(t *testing.T) {
		node := newTestNode(t, "local-origin-a", "Local", domain.NodeRoleLocal)
		srv, err := transport.NewServer(transport.Config{
			Engine:    node.engine,
			AuthStore: node.store,
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		t.Cleanup(func() { _ = srv.Close() })
		httpSrv := httptest.NewServer(srv)
		t.Cleanup(httpSrv.Close)

		// Foreign Origin on 127.0.0.1 -> MUST be 403 Forbidden.
		conn, resp, err := dialWithOrigin(t, httpSrv.URL, "https://evil.example")
		if err == nil {
			_ = conn.Close(websocket.StatusNormalClosure, "unexpected")
			t.Fatal("expected foreign Origin on loopback to be rejected")
		}
		if resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Fatalf("foreign Origin status: got resp=%v err=%v, want 403", resp, err)
		}

		// Same-origin -> MUST succeed.
		conn, _, err = dialWithOrigin(t, httpSrv.URL, httpSrv.URL)
		if err != nil {
			t.Fatalf("same-origin WS dial failed: %v", err)
		}
		_ = conn.Close(websocket.StatusNormalClosure, "ok")

		// Non-browser client (no Origin header) -> MUST succeed.
		conn, _, err = dialWithOrigin(t, httpSrv.URL, "")
		if err != nil {
			t.Fatalf("no-origin WS dial failed: %v", err)
		}
		_ = conn.Close(websocket.StatusNormalClosure, "ok")
	})

	t.Run("trusted-lan still rejects evil origin with 403", func(t *testing.T) {
		node := newTestNode(t, "local-origin-b", "Local", domain.NodeRoleLocal)
		srv, err := transport.NewServer(transport.Config{
			Engine:     node.engine,
			AuthStore:  node.store,
			TrustedLAN: true,
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		t.Cleanup(func() { _ = srv.Close() })
		httpSrv := httptest.NewServer(srv)
		t.Cleanup(httpSrv.Close)

		conn, resp, err := dialWithOrigin(t, httpSrv.URL, "https://evil.example")
		if err == nil {
			_ = conn.Close(websocket.StatusNormalClosure, "unexpected")
			t.Fatal("expected foreign Origin on --trusted-lan to be rejected")
		}
		if resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Fatalf("foreign Origin on trusted-lan: got resp=%v err=%v, want 403", resp, err)
		}
	})

	t.Run("AllowedOrigins permits configured origin and still rejects others", func(t *testing.T) {
		node := newTestNode(t, "local-origin-c", "Local", domain.NodeRoleLocal)
		srv, err := transport.NewServer(transport.Config{
			Engine:         node.engine,
			AuthStore:      node.store,
			AllowedOrigins: []string{"https://app.zavod.example"},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		t.Cleanup(func() { _ = srv.Close() })
		httpSrv := httptest.NewServer(srv)
		t.Cleanup(httpSrv.Close)

		conn, _, err := dialWithOrigin(t, httpSrv.URL, "https://app.zavod.example")
		if err != nil {
			t.Fatalf("allowed Origin WS dial failed: %v", err)
		}
		_ = conn.Close(websocket.StatusNormalClosure, "ok")

		conn, resp, err := dialWithOrigin(t, httpSrv.URL, "https://evil.example")
		if err == nil {
			_ = conn.Close(websocket.StatusNormalClosure, "unexpected")
			t.Fatal("expected unconfigured Origin to be rejected")
		}
		if resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Fatalf("unconfigured Origin status: got resp=%v err=%v, want 403", resp, err)
		}
	})
}

// TestPeerRevokeRaceAndHelloAckOrdering verifies peer registration and revocation invariants:
// 1. RevokePeer between HTTP upgrade and hello prevents peer publication and closes connection with StatusPolicyViolation.
// 2. hello.ack always arrives before any RPC frame on the tunnel.
// 3. Out-of-band SQLite peer revocation disconnects an active tunnel on the next keepalive tick.
func TestPeerRevokeRaceAndHelloAckOrdering(t *testing.T) {
	t.Run("revoke between HTTP upgrade and hello prevents registration", func(t *testing.T) {
		hubNode := newTestNode(t, "home-revoke-a", "Home VM", domain.NodeRoleHub)
		hubSrv, err := transport.NewServer(transport.Config{
			Engine:    hubNode.engine,
			AuthStore: hubNode.store,
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		t.Cleanup(func() { _ = hubSrv.Close() })
		hubHTTP := httptest.NewServer(hubSrv)
		t.Cleanup(hubHTTP.Close)

		cred := pairNodeViaHTTP(t, hubHTTP.URL, "work-race", "Work Race")

		// Dial /api/peer/connect so HTTP upgrade succeeds, BEFORE sending hello.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		wsURL := "ws" + hubHTTP.URL[len("http"):] + "/api/peer/connect"
		headers := http.Header{"Authorization": {"Bearer " + cred}}
		conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
		if err != nil {
			t.Fatalf("dial peer connect: %v", err)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })

		// Revoke peer BEFORE sending hello!
		revStatus, revRaw := httpJSON(t, http.MethodDelete, hubHTTP.URL+"/api/peers/work-race", nil, nil)
		if revStatus != http.StatusOK {
			t.Fatalf("revoke peer: %d %s", revStatus, string(revRaw))
		}

		// Now send FrameHello on the already-upgraded WebSocket.
		helloFrame, err := json.Marshal(peer.Envelope{
			Type:    peer.FrameHello,
			Payload: json.RawMessage(`{"nodeInfo":{"nodeId":"work-race","nodeEpoch":"e1","name":"Work Race","role":"node"}}`),
		})
		if err != nil {
			t.Fatalf("marshal hello: %v", err)
		}
		_ = conn.Write(ctx, websocket.MessageText, helloFrame)

		// Connection MUST be closed by Hub with StatusPolicyViolation (no hello.ack accepted).
		_, raw, readErr := conn.Read(ctx)
		if readErr == nil {
			t.Fatalf("expected revoked peer connection to be closed, but read frame: %s", string(raw))
		}
		if code := websocket.CloseStatus(readErr); code != websocket.StatusPolicyViolation {
			t.Fatalf("expected StatusPolicyViolation on revoked peer hello, got code=%v err=%v", code, readErr)
		}

		// Peer MUST NOT be published in Hub.
		for _, info := range hubSrv.PeerHub.OnlineNodeIDs() {
			if info.NodeID == "work-race" {
				t.Fatalf("revoked peer %q was unexpectedly published in Hub", info.NodeID)
			}
		}
		st, _ := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/work-race/sessions", map[string]string{
			"Idempotency-Key": "cmd-revoked-peer",
		}, map[string]any{"harness": "codex"})
		if st != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 node_offline for revoked peer, got %d", st)
		}
	})

	t.Run("hello.ack arrives before any RPC frame", func(t *testing.T) {
		hubNode := newTestNode(t, "home-revoke-b", "Home VM", domain.NodeRoleHub)
		hubSrv, err := transport.NewServer(transport.Config{
			Engine:    hubNode.engine,
			AuthStore: hubNode.store,
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		t.Cleanup(func() { _ = hubSrv.Close() })
		hubHTTP := httptest.NewServer(hubSrv)
		t.Cleanup(hubHTTP.Close)

		cred := pairNodeViaHTTP(t, hubHTTP.URL, "work-order", "Work Order")

		// Hammer Hub with concurrent RPC calls for work-order while it completes hello.
		rpcCtx, stopRPCs := context.WithCancel(context.Background())
		defer stopRPCs()
		rpcDone := make(chan struct{})
		go func() {
			defer close(rpcDone)
			for rpcCtx.Err() == nil {
				callCtx, cancelCall := context.WithTimeout(rpcCtx, 100*time.Millisecond)
				_, _ = hubSrv.PeerHub.FetchShellSnapshot(callCtx, "work-order")
				cancelCall()
			}
		}()
		t.Cleanup(func() {
			stopRPCs()
			<-rpcDone
		})

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		wsURL := "ws" + hubHTTP.URL[len("http"):] + "/api/peer/connect"
		headers := http.Header{"Authorization": {"Bearer " + cred}}
		conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
		if err != nil {
			t.Fatalf("dial peer connect: %v", err)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })

		helloFrame, _ := json.Marshal(peer.Envelope{
			Type:    peer.FrameHello,
			Payload: json.RawMessage(`{"nodeInfo":{"nodeId":"work-order","nodeEpoch":"e1","name":"Work Order","role":"node"}}`),
		})
		if err := conn.Write(ctx, websocket.MessageText, helloFrame); err != nil {
			t.Fatalf("write hello: %v", err)
		}

		// The VERY FIRST frame received from Hub MUST be hello.ack, NEVER rpc.req or sub.shell.start.
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read first frame: %v", err)
		}
		var first peer.Envelope
		if err := json.Unmarshal(raw, &first); err != nil {
			t.Fatalf("unmarshal first frame: %v", err)
		}
		if first.Type != peer.FrameHelloAck {
			t.Fatalf("first frame from Hub: got %q, want %q", first.Type, peer.FrameHelloAck)
		}
	})

	t.Run("out-of-band SQLite revocation drops active tunnel on keepalive", func(t *testing.T) {
		hubNode := newTestNode(t, "home-revoke-c", "Home VM", domain.NodeRoleHub)
		hubSrv, err := transport.NewServer(transport.Config{
			Engine:           hubNode.engine,
			AuthStore:        hubNode.store,
			PeerPingInterval: 50 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		t.Cleanup(func() { _ = hubSrv.Close() })
		hubHTTP := httptest.NewServer(hubSrv)
		t.Cleanup(hubHTTP.Close)

		cred := pairNodeViaHTTP(t, hubHTTP.URL, "work-oob", "Work OOB")

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		wsURL := "ws" + hubHTTP.URL[len("http"):] + "/api/peer/connect"
		headers := http.Header{"Authorization": {"Bearer " + cred}}
		conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
		if err != nil {
			t.Fatalf("dial peer connect: %v", err)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })

		helloFrame, _ := json.Marshal(peer.Envelope{
			Type:    peer.FrameHello,
			Payload: json.RawMessage(`{"nodeInfo":{"nodeId":"work-oob","nodeEpoch":"e1","name":"Work OOB","role":"node"}}`),
		})
		if err := conn.Write(ctx, websocket.MessageText, helloFrame); err != nil {
			t.Fatalf("write hello: %v", err)
		}
		// Consume hello.ack.
		_, rawAck, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read hello.ack: %v", err)
		}
		var ack peer.Envelope
		if err := json.Unmarshal(rawAck, &ack); err != nil || ack.Type != peer.FrameHelloAck {
			t.Fatalf("expected hello.ack, got %s (err=%v)", string(rawAck), err)
		}
		waitHubPeerOnline(t, hubSrv.PeerHub, "work-oob")

		// Revoke directly in SQLite (simulating out-of-band CLI/SQLite revocation bypassing Hub.DisconnectPeer).
		if err := hubNode.store.RevokePeer(ctx, "work-oob"); err != nil {
			t.Fatalf("store.RevokePeer: %v", err)
		}

		// Read until keepalive loop detects revocation and closes the tunnel with StatusPolicyViolation.
		var closeErr error
		for {
			_, _, err := conn.Read(ctx)
			if err != nil {
				closeErr = err
				break
			}
		}
		if code := websocket.CloseStatus(closeErr); code != websocket.StatusPolicyViolation {
			t.Fatalf("expected StatusPolicyViolation on out-of-band revoke, got code=%v err=%v", code, closeErr)
		}
	})
}
