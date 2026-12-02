package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
)

func TestIntegrationSuite2_TwoNodeGate1Pilot(t *testing.T) {
	ctx := context.Background()
	hubDir := t.TempDir()
	macDir := t.TempDir()

	// Boot home-vm (Hub) and work-mac (autonomous local server + outbound peer).
	hub := startRealServerNode(t, hubDir, "home-vm", domain.NodeRoleHub, "127.0.0.1:0")
	hubStopped := false
	defer func() {
		if !hubStopped {
			hub.stop(t)
		}
	}()

	mac := startRealServerNode(t, macDir, "work-mac", domain.NodeRoleNode, "127.0.0.1:0")
	defer mac.stop(t)

	macMeta, err := mac.store.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("mac NodeMeta: %v", err)
	}
	hubMeta, err := hub.store.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("hub NodeMeta: %v", err)
	}

	// 1. Pairing: invite -> join -> connect.
	status, rawInv := httpJSON(t, http.MethodPost, hub.baseURL+"/api/peer/invites", "", auth.CreatePeerInviteRequest{
		Name:       "work-mac",
		TTLSeconds: 600,
	})
	if status != http.StatusCreated {
		t.Fatalf("create invite status=%d body=%s", status, string(rawInv))
	}
	var invResp auth.CreatePeerInviteResponse
	if err := json.Unmarshal(rawInv, &invResp); err != nil {
		t.Fatalf("decode invite: %v", err)
	}

	status, rawJoin := httpJSON(t, http.MethodPost, hub.baseURL+"/api/peer/join", "", auth.PeerJoinRequest{
		Token:  invResp.Token,
		NodeID: macMeta.NodeID,
		Name:   "work-mac",
	})
	if status != http.StatusCreated {
		t.Fatalf("peer join status=%d body=%s", status, string(rawJoin))
	}
	var joinResp auth.PeerJoinResponse
	if err := json.Unmarshal(rawJoin, &joinResp); err != nil {
		t.Fatalf("decode join: %v", err)
	}
	macID := joinResp.PeerID
	if macID != macMeta.NodeID {
		t.Fatalf("paired peerId = %q, want macMeta.NodeID %q", macID, macMeta.NodeID)
	}

	// Start ONE single peer.Client.Run(ctx) via a controllable TCP proxy so Phase A and Phase B
	// both exercise automatic reconnect of the exact same Client.Run loop.
	proxy := startFaultyTCPProxy(t, hub.addr)
	peerClient, stopTunnel := startPeerTunnel(t, proxy.baseURL, joinResp.Credential, mac.engine)
	defer stopTunnel()

	// 2. Start remote session S on work-mac THROUGH home-vm Hub + local active session L on home-vm.
	status, rawCreateMac := httpJSON(t, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/%s/sessions", hub.baseURL, macID),
		"cmd-create-mac-s",
		api.CreateSessionRequest{Title: strPtr("Office Task"), Harness: "codex"},
	)
	if status != http.StatusCreated {
		t.Fatalf("create remote session status=%d body=%s", status, string(rawCreateMac))
	}
	var createMacResp api.CreateSessionResponse
	if err := json.Unmarshal(rawCreateMac, &createMacResp); err != nil {
		t.Fatalf("decode create remote session: %v", err)
	}
	macSessID := createMacResp.Session.Id

	// Turn 1 on work-mac via Hub.
	status, rawT1 := httpJSON(t, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/%s/sessions/%s/input", hub.baseURL, macID, macSessID),
		"cmd-mac-turn-1",
		api.SubmitInputRequest{Mode: api.InputModeSend, Text: "turn 1 via hub"},
	)
	if status != http.StatusOK {
		t.Fatalf("submit turn 1 status=%d body=%s", status, string(rawT1))
	}
	macDS := mac.driver.latestSession(macSessID)
	if macDS == nil {
		t.Fatalf("expected active driver session on work-mac")
	}
	if err := macDS.emitAssistantMessageAndComplete(ctx, "t1", "reply 1"); err != nil {
		t.Fatalf("complete turn 1: %v", err)
	}
	waitUntil(t, 3*time.Second, "mac session idle after turn 1", func() bool {
		s, err := mac.store.GetSession(ctx, macSessID)
		return err == nil && s.Status == domain.SessionStatusIdle
	})

	// Parallel local active session L on home-vm (intentionally stays running across Hub restart!).
	status, rawCreateHub := httpJSON(t, http.MethodPost,
		hub.baseURL+"/api/nodes/local/sessions",
		"cmd-create-hub-l",
		api.CreateSessionRequest{Title: strPtr("Home Local Task"), Harness: "codex"},
	)
	if status != http.StatusCreated {
		t.Fatalf("create local hub session status=%d body=%s", status, string(rawCreateHub))
	}
	var createHubResp api.CreateSessionResponse
	if err := json.Unmarshal(rawCreateHub, &createHubResp); err != nil {
		t.Fatalf("decode create local hub session: %v", err)
	}
	hubSessID := createHubResp.Session.Id

	status, rawHubIn := httpJSON(t, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", hub.baseURL, hubSessID),
		"cmd-hub-turn-1",
		api.SubmitInputRequest{Mode: api.InputModeSend, Text: "home active turn"},
	)
	if status != http.StatusOK {
		t.Fatalf("submit local hub turn status=%d body=%s", status, string(rawHubIn))
	}

	// 3. Open client WS on home-vm subscribed to shell + session(work-mac, S).
	ws1 := dialWSObserver(t, hub.baseURL)
	defer ws1.close()

	ws1.send(t, map[string]any{"type": "subscribe.shell", "cursors": map[string]any{}})
	ws1.send(t, map[string]any{
		"type":      "subscribe.session",
		"subId":     "sub-work",
		"nodeId":    macID,
		"sessionId": macSessID,
	})

	sessionKey := macID + "/" + macSessID
	waitUntil(t, 3*time.Second, "initial shell + session snapshots on ws1", func() bool {
		ws1.mu.Lock()
		defer ws1.mu.Unlock()
		return ws1.sessionSnapCnt >= 1 && ws1.shellItems[macID][macSessID].Id == macSessID && ws1.shellItems[hubMeta.NodeID][hubSessID].Id == hubSessID
	})

	// =========================================================================
	// PHASE A: Drop ONLY work-mac transport connection (Hub stays up, ws1 stays open,
	// session subscription is completely idle with no new events, SAME Client.Run keeps running).
	// =========================================================================
	proxy.Cut()

	waitUntil(t, 3*time.Second, "ws1 observes work-mac offline", func() bool {
		ws1.mu.Lock()
		defer ws1.mu.Unlock()
		return ws1.nodeStates[macID] == api.NodeStateOffline
	})

	// Verify Hub refuses writes to offline work-mac with 503 node_offline.
	status, _ = httpJSON(t, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/%s/sessions/%s/input", hub.baseURL, macID, macSessID),
		"cmd-while-offline",
		api.SubmitInputRequest{Mode: api.InputModeSend, Text: "should fail 503"},
	)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("write to offline peer status = %d, want 503", status)
	}

	// Autonomous work on work-mac localhost while disconnected from Hub:
	// Turn 2 (completed), Turn 3 (stays running), enqueue draft A -> edit to B.
	status, rawT2 := httpJSON(t, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", mac.baseURL, macSessID),
		"cmd-mac-turn-2",
		api.SubmitInputRequest{Mode: api.InputModeSend, Text: "office turn 2"},
	)
	if status != http.StatusOK {
		t.Fatalf("localhost turn 2 status=%d body=%s", status, string(rawT2))
	}
	if err := macDS.emitAssistantMessageAndComplete(ctx, "t2", "reply 2"); err != nil {
		t.Fatalf("complete turn 2: %v", err)
	}
	waitUntil(t, 3*time.Second, "mac idle after turn 2", func() bool {
		s, err := mac.store.GetSession(ctx, macSessID)
		return err == nil && s.Status == domain.SessionStatusIdle
	})

	status, rawT3 := httpJSON(t, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", mac.baseURL, macSessID),
		"cmd-mac-turn-3",
		api.SubmitInputRequest{Mode: api.InputModeSend, Text: "office turn 3"},
	)
	if status != http.StatusOK {
		t.Fatalf("localhost turn 3 status=%d body=%s", status, string(rawT3))
	}

	status, rawQ := httpJSON(t, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", mac.baseURL, macSessID),
		"cmd-mac-queue-1",
		api.SubmitInputRequest{Mode: api.InputModeQueue, Text: "office queue draft A"},
	)
	if status != http.StatusOK {
		t.Fatalf("localhost enqueue status=%d body=%s", status, string(rawQ))
	}
	var qResp api.SubmitInputResponse
	if err := json.Unmarshal(rawQ, &qResp); err != nil || qResp.QueuedMessage == nil {
		t.Fatalf("decode enqueue resp: err=%v body=%s", err, string(rawQ))
	}

	status, rawEdit := httpJSON(t, http.MethodPatch,
		fmt.Sprintf("%s/api/nodes/local/sessions/%s/queue/%s", mac.baseURL, macSessID, qResp.QueuedMessage.Id),
		"",
		api.UpdateQueuedMessageRequest{Text: "office queue edited B"},
	)
	if status != http.StatusOK {
		t.Fatalf("localhost edit queue status=%d body=%s", status, string(rawEdit))
	}

	// Restore transport -> the SAME peer.Client.Run(ctx) must automatically reconnect and refresh
	// the SAME open ws1 with online + fresh snapshot containing Turn 2, Turn 3 & edited queue B!
	prevSnaps := func() int {
		ws1.mu.Lock()
		defer ws1.mu.Unlock()
		return ws1.sessionSnapCnt
	}()
	proxy.Restore()
	waitConnectCtx, cancelWaitConnect := context.WithTimeout(ctx, 5*time.Second)
	if err := peerClient.WaitConnected(waitConnectCtx); err != nil {
		cancelWaitConnect()
		t.Fatalf("single peerClient did not auto-reconnect in Phase A: %v", err)
	}
	cancelWaitConnect()

	waitUntil(t, 5*time.Second, "ws1 receives refreshed session.snapshot after peer reconnect without page reload", func() bool {
		ws1.mu.Lock()
		defer ws1.mu.Unlock()
		if ws1.nodeStates[macID] != api.NodeStateOnline || ws1.sessionSnapCnt <= prevSnaps || ws1.latestSnapshot == nil {
			return false
		}
		if len(ws1.latestSnapshot.Queue) != 1 || ws1.latestSnapshot.Queue[0].Text != "office queue edited B" {
			return false
		}
		return true
	})

	usersA, repliesA := ws1.userAndAssistantTexts()
	if !containsExact(usersA, "office turn 2") || !containsExact(usersA, "office turn 3") || !containsExact(repliesA, "reply 2") {
		t.Fatalf("phase A missing expected turns on open ws1: users=%v replies=%v", usersA, repliesA)
	}

	// =========================================================================
	// PHASE B: Tunnel drops, work-mac keeps working, home-vm Hub FULL RESTART.
	// The SAME single peer.Client.Run(ctx) remains active and reconnects to hub2.
	// =========================================================================
	ws1.close()
	proxy.Cut()

	hubListenAddr := hub.addr
	hub.stop(t)
	hubStopped = true

	// While home-vm Hub is completely stopped:
	// Turn 3 finishes on work-mac -> automatically dispatches "office queue edited B" (Turn 4) -> finishes -> Turn 5 finishes!
	if err := macDS.emitAssistantMessageAndComplete(ctx, "t3", "reply 3"); err != nil {
		t.Fatalf("complete turn 3 while hub down: %v", err)
	}
	waitUntil(t, 3*time.Second, "queued 'office queue edited B' auto-dispatched while hub down", func() bool {
		snap, err := mac.store.ReadSessionSnapshot(ctx, macSessID)
		return err == nil && len(snap.Queue) == 0 && len(macDS.inputs()) == 4
	})
	turn4Input := macDS.inputs()[3]
	if turn4Input.Text != "office queue edited B" {
		t.Fatalf("dispatched queue text = %q, want 'office queue edited B'", turn4Input.Text)
	}
	if err := macDS.emitAssistantMessageAndComplete(ctx, turn4Input.TurnID, "reply 4"); err != nil {
		t.Fatalf("complete turn 4 while hub down: %v", err)
	}
	waitUntil(t, 3*time.Second, "mac idle after turn 4", func() bool {
		s, err := mac.store.GetSession(ctx, macSessID)
		return err == nil && s.Status == domain.SessionStatusIdle
	})

	// Turn 5 directly on work-mac localhost while Hub is still down.
	status, rawT5 := httpJSON(t, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", mac.baseURL, macSessID),
		"cmd-mac-turn-5",
		api.SubmitInputRequest{Mode: api.InputModeSend, Text: "office turn 5"},
	)
	if status != http.StatusOK {
		t.Fatalf("localhost turn 5 while hub down status=%d body=%s", status, string(rawT5))
	}
	if err := macDS.emitAssistantMessageAndComplete(ctx, "t5", "reply 5"); err != nil {
		t.Fatalf("complete turn 5 while hub down: %v", err)
	}
	waitUntil(t, 3*time.Second, "mac idle after turn 5", func() bool {
		s, err := mac.store.GetSession(ctx, macSessID)
		return err == nil && s.Status == domain.SessionStatusIdle
	})

	// Restart home-vm Hub on the SAME SQLite dataDir and listen address.
	hub2 := startRealServerNode(t, hubDir, "home-vm", domain.NodeRoleHub, hubListenAddr)
	defer hub2.stop(t)

	// Verify home-vm catalog survived AND local active turn became interrupted AND work-mac is offline.
	localAfterRestart, err := hub2.store.GetSession(ctx, hubSessID)
	if err != nil {
		t.Fatalf("local hub session lost after restart: %v", err)
	}
	if localAfterRestart.Status != domain.SessionStatusInterrupted {
		t.Fatalf("local hub session status after restart = %q, want interrupted", localAfterRestart.Status)
	}

	status, rawNodes := httpJSON(t, http.MethodGet, hub2.baseURL+"/api/nodes", "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/nodes after hub restart status=%d", status)
	}
	var nodesResp api.ListNodesResponse
	if err := json.Unmarshal(rawNodes, &nodesResp); err != nil {
		t.Fatalf("decode /api/nodes: %v", err)
	}
	foundOfflineMac := false
	for _, n := range nodesResp.Nodes {
		if n.NodeId == macID && n.State == api.NodeStateOffline {
			foundOfflineMac = true
		}
	}
	if !foundOfflineMac {
		t.Fatalf("expected work-mac offline before reconnect, nodes=%+v", nodesResp.Nodes)
	}

	// work-mac returns to the network -> the SAME single peer.Client.Run(ctx) automatically reconnects to restarted hub2!
	proxy.Restore()
	waitConnectCtx2, cancelWaitConnect2 := context.WithTimeout(ctx, 5*time.Second)
	if err := peerClient.WaitConnected(waitConnectCtx2); err != nil {
		cancelWaitConnect2()
		t.Fatalf("single peerClient did not auto-reconnect to restarted hub2 in Phase B: %v", err)
	}
	cancelWaitConnect2()

	// Connect client WS to restarted Hub and subscribe to shell + session(work-mac, S).
	ws2 := dialWSObserver(t, hub2.baseURL)
	defer ws2.close()

	ws2.send(t, map[string]any{"type": "subscribe.shell", "cursors": map[string]any{}})
	ws2.send(t, map[string]any{
		"type":      "subscribe.session",
		"subId":     "sub-work-2",
		"nodeId":    macID,
		"sessionId": macSessID,
	})

	waitUntil(t, 5*time.Second, "ws2 receives shell + full work-mac session snapshot", func() bool {
		ws2.mu.Lock()
		defer ws2.mu.Unlock()
		return ws2.sessionSnapCnt >= 1 && ws2.shellItems[macID][macSessID].Id == macSessID && ws2.shellItems[hubMeta.NodeID][hubSessID].Id == hubSessID
	})

	// Verify ALL 5 confirmed question-answer pairs (including Turn 4 from edited queue "office queue edited B")
	// are present in exact order without duplicates or gaps.
	usersB, repliesB := ws2.userAndAssistantTexts()
	wantUsers := []string{
		"turn 1 via hub",
		"office turn 2",
		"office turn 3",
		"office queue edited B",
		"office turn 5",
	}
	if len(usersB) != len(wantUsers) {
		t.Fatalf("user messages count = %d (%v), want %d (%v)", len(usersB), usersB, len(wantUsers), wantUsers)
	}
	for i, want := range wantUsers {
		if usersB[i] != want {
			t.Fatalf("user[%d] = %q, want %q (all=%v)", i, usersB[i], want, usersB)
		}
	}

	wantReplies := []string{"reply 1", "reply 2", "reply 3", "reply 4", "reply 5"}
	if len(repliesB) != len(wantReplies) {
		t.Fatalf("assistant replies count = %d (%v), want %d (%v)", len(repliesB), repliesB, len(wantReplies), wantReplies)
	}
	for i, want := range wantReplies {
		if repliesB[i] != want {
			t.Fatalf("reply[%d] = %q, want %q (all=%v)", i, repliesB[i], want, repliesB)
		}
	}

	// Verify shell deltas (on BOTH home-vm and work-mac) NEVER disturb sessionCursor[work-mac][S].
	ws2.mu.Lock()
	sessionCursorBefore := ws2.sessionCursors[sessionKey]
	shellDeltasBefore := ws2.shellDeltaCount
	ws2.mu.Unlock()

	newTitle := "Home Local Task Renamed"
	status, _ = httpJSON(t, http.MethodPatch,
		fmt.Sprintf("%s/api/nodes/local/sessions/%s", hub2.baseURL, hubSessID),
		"",
		api.PatchSessionRequest{Title: &newTitle},
	)
	if status != http.StatusOK {
		t.Fatalf("patch local hub session status=%d", status)
	}

	// Create a second session on work-mac to advance work-mac's shell seq without touching session S.
	status, _ = httpJSON(t, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/%s/sessions", hub2.baseURL, macID),
		"cmd-mac-other-session",
		api.CreateSessionRequest{Title: strPtr("Other Office Task"), Harness: "codex"},
	)
	if status != http.StatusCreated {
		t.Fatalf("create second mac session status=%d", status)
	}

	waitUntil(t, 3*time.Second, "ws2 receives shell deltas from hub and work-mac", func() bool {
		ws2.mu.Lock()
		defer ws2.mu.Unlock()
		return ws2.shellDeltaCount >= shellDeltasBefore+2 && ws2.shellCursors[macID].seq > sessionCursorBefore.seq
	})

	ws2.mu.Lock()
	sessionCursorAfterShell := ws2.sessionCursors[sessionKey]
	ws2.mu.Unlock()
	if sessionCursorAfterShell != sessionCursorBefore {
		t.Fatalf("shell deltas disturbed session cursor: before=%+v after=%+v", sessionCursorBefore, sessionCursorAfterShell)
	}

	// Send Turn 6 on session S -> must arrive live via session.events cleanly with no duplicates!
	status, _ = httpJSON(t, http.MethodPost,
		fmt.Sprintf("%s/api/nodes/%s/sessions/%s/input", hub2.baseURL, macID, macSessID),
		"cmd-mac-turn-6",
		api.SubmitInputRequest{Mode: api.InputModeSend, Text: "turn 6 after hub restart"},
	)
	if status != http.StatusOK {
		t.Fatalf("submit turn 6 status=%d", status)
	}
	if err := macDS.emitAssistantMessageAndComplete(ctx, "t6", "reply 6"); err != nil {
		t.Fatalf("complete turn 6: %v", err)
	}

	waitUntil(t, 3*time.Second, "ws2 receives live turn 6 reply", func() bool {
		_, replies := ws2.userAndAssistantTexts()
		return containsExact(replies, "reply 6")
	})

	ws2.mu.Lock()
	dups := append([]int64(nil), ws2.duplicateSeqs...)
	ws2.mu.Unlock()
	if len(dups) > 0 {
		t.Fatalf("observed duplicate/out-of-order session seqs: %v", dups)
	}
}
