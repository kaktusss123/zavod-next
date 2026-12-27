package transport_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

func TestSessionReadHTTPEndpointsLocalRemoteAndLegacyPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	hubNode := newTestNode(t, "hub-node", "Hub", domain.NodeRoleHub)
	peerNode := newTestNode(t, "remote-node", "Remote", domain.NodeRoleNode)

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

	cred := pairNodeViaHTTP(t, hubHTTP.URL, "remote-node", "Remote")
	peerClient, err := peer.NewClient(peer.ClientConfig{
		HubURL:      hubHTTP.URL,
		Credential:  cred,
		Engine:      peerNode.engine,
		BaseBackoff: 25 * time.Millisecond,
		MaxBackoff:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	peerCtx, cancelPeer := context.WithCancel(ctx)
	peerDone := make(chan struct{})
	go func() { defer close(peerDone); _ = peerClient.Run(peerCtx) }()
	t.Cleanup(func() { cancelPeer(); <-peerDone })
	if err := peerClient.WaitConnected(ctx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}
	waitHubPeerOnline(t, hubSrv.PeerHub, "remote-node")

	// 1. GET /api/nodes advertises supportsSessionReadApi on both local and remote nodes.
	status, rawNodes := httpJSON(t, http.MethodGet, hubHTTP.URL+"/api/nodes", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/nodes status=%d body=%s", status, rawNodes)
	}
	var nodesResp api.ListNodesResponse
	if err := json.Unmarshal(rawNodes, &nodesResp); err != nil {
		t.Fatal(err)
	}
	if len(nodesResp.Nodes) != 2 {
		t.Fatalf("nodes count = %d, want 2", len(nodesResp.Nodes))
	}
	for _, n := range nodesResp.Nodes {
		if n.SupportsSessionReadApi == nil || !*n.SupportsSessionReadApi {
			t.Fatalf("node %s missing supportsSessionReadApi=true: %+v", n.NodeId, n)
		}
	}

	// Seed a session with messages & a tool call on both local and remote nodes.
	seedSession := func(node *testNode, title, msgText string) string {
		t.Helper()
		created, err := node.engine.CreateSession(ctx, domain.CreateSessionCmd{
			Title:   title,
			Harness: "codex",
		})
		if err != nil {
			t.Fatal(err)
		}
		uRaw, _ := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "user", Text: msgText,
		})
		aRaw, _ := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "ack: " + msgText,
		})
		tcRaw, _ := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-1", Name: "bash",
			Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusCompleted, Summary: "echo ok", Output: "ok",
		})
		if _, err := node.store.AppendEvents(ctx, created.Session.ID, []domain.NewStreamEvent{
			{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: uRaw},
			{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: tcRaw},
			{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: aRaw},
		}); err != nil {
			t.Fatal(err)
		}
		return created.Session.ID
	}

	localSessID := seedSession(hubNode, "Local Session", "hello local")
	remoteSessID := seedSession(peerNode, "Remote Session", "hello remote")

	for _, tc := range []struct {
		name      string
		nodePath  string
		wantNode  string
		sessionID string
		wantTitle string
		wantText  string
	}{
		{"local alias", "local", "hub-node", localSessID, "Local Session", "ack: hello local"},
		{"local explicit id", "hub-node", "hub-node", localSessID, "Local Session", "ack: hello local"},
		{"remote peer", "remote-node", "remote-node", remoteSessID, "Remote Session", "ack: hello remote"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, raw := httpJSON(t, http.MethodGet, hubHTTP.URL+"/api/nodes/"+tc.nodePath+"/sessions?query="+strings.Split(tc.wantTitle, " ")[0], nil, nil)
			if st != http.StatusOK {
				t.Fatalf("GET sessions status=%d body=%s", st, raw)
			}
			var listResp api.ListSessionsResponse
			if err := json.Unmarshal(raw, &listResp); err != nil {
				t.Fatal(err)
			}
			if len(listResp.Sessions) != 1 || listResp.Sessions[0].Id != tc.sessionID || listResp.Sessions[0].NodeId != tc.wantNode {
				t.Fatalf("listResp = %+v, want session %s on %s", listResp, tc.sessionID, tc.wantNode)
			}

			st, raw = httpJSON(t, http.MethodGet, hubHTTP.URL+"/api/nodes/"+tc.nodePath+"/sessions/"+tc.sessionID, nil, nil)
			if st != http.StatusOK {
				t.Fatalf("GET session detail status=%d body=%s", st, raw)
			}
			var detailResp api.SessionDetailResponse
			if err := json.Unmarshal(raw, &detailResp); err != nil {
				t.Fatal(err)
			}
			if detailResp.NodeId != tc.wantNode || detailResp.Session.Id != tc.sessionID || detailResp.Session.Title != tc.wantTitle {
				t.Fatalf("detailResp = %+v", detailResp)
			}

			st, raw = httpJSON(t, http.MethodGet, hubHTTP.URL+"/api/nodes/"+tc.nodePath+"/sessions/"+tc.sessionID+"/messages?tail=10&includeTools=true", nil, nil)
			if st != http.StatusOK {
				t.Fatalf("GET session messages status=%d body=%s", st, raw)
			}
			var msgResp api.SessionMessagesResponse
			if err := json.Unmarshal(raw, &msgResp); err != nil {
				t.Fatal(err)
			}
			if msgResp.SessionId != tc.sessionID || len(msgResp.Messages) != 3 {
				t.Fatalf("msgResp = %+v, want 3 entries", msgResp)
			}
			if msgResp.Messages[1].Kind != api.DialogueEntryKindToolCall || msgResp.Messages[2].Text == nil || *msgResp.Messages[2].Text != tc.wantText {
				t.Fatalf("unexpected projected entries: %+v", msgResp.Messages)
			}
		})
	}

	// 2. NodeRouter resolves local ("", "local", "hub-node") and remote ("remote-node").
	if resolved, isLocal, err := hubSrv.NodeRouter.ResolveNodeID(ctx, ""); err != nil || !isLocal || resolved != "hub-node" {
		t.Fatalf("ResolveNodeID('') = (%q, %v, %v)", resolved, isLocal, err)
	}
	if list, err := hubSrv.NodeRouter.ListSessions(ctx, "remote-node", domain.SessionListFilter{}); err != nil || len(list) != 1 || list[0].ID != remoteSessID {
		t.Fatalf("NodeRouter.ListSessions(remote) = %+v (%v)", list, err)
	}

	// 3. Explicit afterSeq=0 vs omitted afterSeq over HTTP (both local and remote peer).
	appendBatch := func(node *testNode, sessionID string, count int) {
		t.Helper()
		batch := make([]domain.NewStreamEvent, 0, count)
		for i := 1; i <= count; i++ {
			raw, _ := json.Marshal(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "user", Text: fmt.Sprintf("msg-%03d", i),
			})
			batch = append(batch, domain.NewStreamEvent{
				StreamID: "root", TurnID: fmt.Sprintf("t-%03d", i), Kind: domain.StreamEventKindMessage, PayloadJSON: raw,
			})
		}
		if _, err := node.store.AppendEvents(ctx, sessionID, batch); err != nil {
			t.Fatal(err)
		}
	}

	for _, target := range []struct {
		name     string
		nodePath string
		node     *testNode
	}{
		{"local", "local", hubNode},
		{"remote", "remote-node", peerNode},
	} {
		t.Run("afterSeq=0 "+target.name, func(t *testing.T) {
			emptySess, err := target.node.engine.CreateSession(ctx, domain.CreateSessionCmd{
				Title:   "Empty Poll " + target.name,
				Harness: "codex",
			})
			if err != nil {
				t.Fatal(err)
			}
			baseURL := hubHTTP.URL + "/api/nodes/" + target.nodePath + "/sessions/" + emptySess.Session.ID + "/messages"

			// Initial read on newly created session has no dialogue entries yet.
			st, raw := httpJSON(t, http.MethodGet, baseURL, nil, nil)
			if st != http.StatusOK {
				t.Fatalf("empty GET status=%d body=%s", st, raw)
			}
			var initPage api.SessionMessagesResponse
			if err := json.Unmarshal(raw, &initPage); err != nil {
				t.Fatal(err)
			}
			if len(initPage.Messages) != 0 {
				t.Fatalf("empty page = %+v, want 0 messages", initPage)
			}

			// Add 25 entries (> default tail of 20), then poll with afterSeq=0 -> returns all 25 from entry 1 (not tail 20).
			appendBatch(target.node, emptySess.Session.ID, 25)
			st, raw = httpJSON(t, http.MethodGet, baseURL+"?afterSeq=0", nil, nil)
			if st != http.StatusOK {
				t.Fatalf("afterSeq=0 GET status=%d body=%s", st, raw)
			}
			var pollPage api.SessionMessagesResponse
			if err := json.Unmarshal(raw, &pollPage); err != nil {
				t.Fatal(err)
			}
			if len(pollPage.Messages) != 25 || pollPage.HasMore || pollPage.Messages[0].Seq <= 0 ||
				pollPage.Messages[0].Text == nil || *pollPage.Messages[0].Text != "msg-001" ||
				pollPage.Messages[24].Text == nil || *pollPage.Messages[24].Text != "msg-025" {
				t.Fatalf("afterSeq=0 poll = len %d hasMore=%v first=%+v", len(pollPage.Messages), pollPage.HasMore, pollPage.Messages[0])
			}

			st, raw = httpJSON(t, http.MethodGet, fmt.Sprintf("%s?afterSeq=%d", baseURL, pollPage.LastSeq), nil, nil)
			if st != http.StatusOK {
				t.Fatalf("caught-up poll status=%d body=%s", st, raw)
			}
			var caughtUp api.SessionMessagesResponse
			if err := json.Unmarshal(raw, &caughtUp); err != nil {
				t.Fatal(err)
			}
			if caughtUp.SessionId != pollPage.SessionId || caughtUp.NodeEpoch != pollPage.NodeEpoch ||
				caughtUp.LastSeq != pollPage.LastSeq || caughtUp.NextAfterSeq != pollPage.LastSeq ||
				caughtUp.HasMore || caughtUp.Messages == nil || len(caughtUp.Messages) != 0 {
				t.Fatalf("unexpected caught-up page: %+v", caughtUp)
			}

			// >100-entry session read from start with afterSeq=0&limit=50 returns entries 1..50.
			longSess, err := target.node.engine.CreateSession(ctx, domain.CreateSessionCmd{
				Title:   "Long " + target.name,
				Harness: "codex",
			})
			if err != nil {
				t.Fatal(err)
			}
			appendBatch(target.node, longSess.Session.ID, 105)
			longURL := hubHTTP.URL + "/api/nodes/" + target.nodePath + "/sessions/" + longSess.Session.ID + "/messages"
			st, raw = httpJSON(t, http.MethodGet, longURL+"?afterSeq=0&limit=50", nil, nil)
			if st != http.StatusOK {
				t.Fatalf("afterSeq=0&limit=50 GET status=%d body=%s", st, raw)
			}
			var firstPage api.SessionMessagesResponse
			if err := json.Unmarshal(raw, &firstPage); err != nil {
				t.Fatal(err)
			}
			if len(firstPage.Messages) != 50 || !firstPage.HasMore || firstPage.Messages[0].Seq <= 0 ||
				firstPage.Messages[0].Text == nil || *firstPage.Messages[0].Text != "msg-001" ||
				firstPage.Messages[49].Text == nil || *firstPage.Messages[49].Text != "msg-050" {
				t.Fatalf("afterSeq=0&limit=50 = len %d hasMore=%v first=%+v", len(firstPage.Messages), firstPage.HasMore, firstPage.Messages[0])
			}

			// Reject afterSeq=0&tail=5 and afterSeq=-1 with 400 Bad Request.
			st, _ = httpJSON(t, http.MethodGet, longURL+"?afterSeq=0&tail=5", nil, nil)
			if st != http.StatusBadRequest {
				t.Fatalf("afterSeq=0&tail=5 status = %d, want 400", st)
			}
			st, _ = httpJSON(t, http.MethodGet, longURL+"?afterSeq=-1", nil, nil)
			if st != http.StatusBadRequest {
				t.Fatalf("afterSeq=-1 status = %d, want 400", st)
			}
		})
	}

	// 4. Invalid params -> 400; missing session -> 404.
	st, _ := httpJSON(t, http.MethodGet, hubHTTP.URL+"/api/nodes/local/sessions/"+localSessID+"/messages?afterSeq=1&tail=5", nil, nil)
	if st != http.StatusBadRequest {
		t.Fatalf("afterSeq+tail status = %d, want 400", st)
	}
	st, _ = httpJSON(t, http.MethodGet, hubHTTP.URL+"/api/nodes/local/sessions/missing-id", nil, nil)
	if st != http.StatusNotFound {
		t.Fatalf("missing detail status = %d, want 404", st)
	}

	// 5. Legacy peer without SupportsSessionReadAPI returns HTTP 400 (ErrUnsupportedCapability) on all 3 read endpoints.
	legacyCred := pairNodeViaHTTP(t, hubHTTP.URL, "legacy-node", "Legacy")
	wsURL := "ws" + strings.TrimPrefix(hubHTTP.URL, "http") + "/api/peer/connect"
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + legacyCred}},
	})
	if err != nil {
		t.Fatalf("dial legacy peer: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	helloPayload, _ := json.Marshal(map[string]any{
		"nodeInfo": domain.NodeInfo{
			NodeID:                 "legacy-node",
			Name:                   "Legacy",
			NodeEpoch:              "ep-legacy",
			SupportsSessionReadAPI: false,
		},
	})
	helloFrame, _ := json.Marshal(peer.Envelope{Type: peer.FrameHello, Payload: helloPayload})
	if err := conn.Write(ctx, websocket.MessageText, helloFrame); err != nil {
		t.Fatal(err)
	}
	// Read hello.ack so the peer is confirmed online in Hub.
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatal(err)
	}

	for _, ep := range []string{
		"/api/nodes/legacy-node/sessions",
		"/api/nodes/legacy-node/sessions/s-1",
		"/api/nodes/legacy-node/sessions/s-1/messages",
	} {
		st, body := httpJSON(t, http.MethodGet, hubHTTP.URL+ep, nil, nil)
		if st != http.StatusBadRequest {
			t.Fatalf("legacy peer GET %s status = %d, want 400 (body=%s)", ep, st, body)
		}
	}
	if _, err := hubSrv.NodeRouter.ListSessions(ctx, "legacy-node", domain.SessionListFilter{}); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("NodeRouter.ListSessions(legacy) err = %v, want ErrUnsupportedCapability", err)
	}
}
