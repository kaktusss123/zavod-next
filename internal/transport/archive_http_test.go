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

func TestHTTPAndPeerGuardedArchiveEndToEnd(t *testing.T) {
	hubNode := newTestNode(t, "hub-arch", "Hub", domain.NodeRoleHub)
	workNode := newTestNode(t, "work-arch", "Work", domain.NodeRoleNode)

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

	cred := pairNodeViaHTTP(t, hubHTTP.URL, "work-arch", "Work")
	peerClient, err := peer.NewClient(peer.ClientConfig{
		HubURL:      hubHTTP.URL,
		Credential:  cred,
		Engine:      workNode.engine,
		BaseBackoff: 50 * time.Millisecond,
		MaxBackoff:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("peer.NewClient: %v", err)
	}
	peerCtx, cancelPeer := context.WithCancel(context.Background())
	peerDone := make(chan struct{})
	go func() {
		defer close(peerDone)
		_ = peerClient.Run(peerCtx)
	}()
	t.Cleanup(func() {
		cancelPeer()
		<-peerDone
	})
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWait()
	if err := peerClient.WaitConnected(waitCtx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}
	waitHubPeerOnline(t, hubSrv.PeerHub, "work-arch")

	// Create session on remote peer work-arch through Hub HTTP.
	status, createRaw := httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/work-arch/sessions", map[string]string{
		"Idempotency-Key": "cmd-create-arch",
	}, map[string]any{"title": "Archive Task", "harness": "codex"})
	if status != http.StatusCreated {
		t.Fatalf("create session: %d %s", status, createRaw)
	}
	var created api.CreateSessionResponse
	if err := json.Unmarshal(createRaw, &created); err != nil {
		t.Fatal(err)
	}
	sessionID := created.Session.Id
	patchURL := hubHTTP.URL + "/api/nodes/work-arch/sessions/" + sessionID

	// 1. Invalid guardedArchive combinations return 400 Bad Request.
	for _, body := range []map[string]any{
		{"archived": true, "guardedArchive": map[string]any{"action": "hide", "expectedRevision": 1}},
		{"title": "Nope", "guardedArchive": map[string]any{"action": "hide", "expectedRevision": 1}},
		{"guardedArchive": map[string]any{"action": "restore", "expectedRevision": 1, "confirm": true}},
		{"guardedArchive": map[string]any{"action": "hide", "expectedRevision": 0}},
	} {
		code, raw := httpJSON(t, http.MethodPatch, patchURL, nil, body)
		if code != http.StatusBadRequest {
			t.Fatalf("invalid patch %v: status=%d body=%s, want 400", body, code, raw)
		}
	}

	// 2. Guarded hide over Hub -> Peer returns 200 with exact archiveRevision and archivedAt.
	sum, err := workNode.store.GetShellSession(context.Background(), "work-arch", sessionID)
	if err != nil || sum.Archive == nil {
		t.Fatalf("GetShellSession: sum=%+v err=%v", sum, err)
	}
	code, hideRaw := httpJSON(t, http.MethodPatch, patchURL, nil, map[string]any{
		"guardedArchive": map[string]any{"action": "hide", "expectedRevision": sum.Archive.Revision},
	})
	if code != http.StatusOK {
		t.Fatalf("guarded hide: %d %s", code, hideRaw)
	}
	var hidden api.Session
	if err := json.Unmarshal(hideRaw, &hidden); err != nil {
		t.Fatal(err)
	}
	if hidden.ArchivedAt == nil || hidden.ArchiveRevision == nil || *hidden.ArchiveRevision < 1 {
		t.Fatalf("guarded hide missing archivedAt/archiveRevision: %+v", hidden)
	}

	// 3. Stale undo returns 409 Conflict; exact undo returns 200 with new archiveRevision.
	code, _ = httpJSON(t, http.MethodPatch, patchURL, nil, map[string]any{
		"guardedArchive": map[string]any{"action": "restore", "expectedRevision": sum.Archive.Revision},
	})
	if code != http.StatusConflict {
		t.Fatalf("stale restore status = %d, want 409", code)
	}
	code, undoRaw := httpJSON(t, http.MethodPatch, patchURL, nil, map[string]any{
		"guardedArchive": map[string]any{"action": "restore", "expectedRevision": *hidden.ArchiveRevision},
	})
	if code != http.StatusOK {
		t.Fatalf("exact restore: %d %s", code, undoRaw)
	}
	var restored api.Session
	if err := json.Unmarshal(undoRaw, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.ArchivedAt != nil || restored.ArchiveRevision == nil || *restored.ArchiveRevision <= *hidden.ArchiveRevision {
		t.Fatalf("exact restore unexpected session: %+v", restored)
	}

	// 4. Pause queue + enqueue -> legacy archived=true gets 409, confirmed guardedArchive gets 200.
	code, _ = httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/work-arch/sessions/"+sessionID+"/stop", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("stop: %d", code)
	}
	code, _ = httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/work-arch/sessions/"+sessionID+"/input", map[string]string{
		"Idempotency-Key": "cmd-q-warn",
	}, map[string]any{"mode": "queue", "text": "paused item"})
	if code != http.StatusOK {
		t.Fatalf("enqueue: %d", code)
	}
	code, _ = httpJSON(t, http.MethodPatch, patchURL, nil, map[string]any{"archived": true})
	if code != http.StatusConflict {
		t.Fatalf("legacy archived=true with warning status = %d, want 409", code)
	}
	sum, err = workNode.store.GetShellSession(context.Background(), "work-arch", sessionID)
	if err != nil || sum.Archive == nil {
		t.Fatal(err)
	}
	code, hideWarnRaw := httpJSON(t, http.MethodPatch, patchURL, nil, map[string]any{
		"guardedArchive": map[string]any{"action": "hide", "expectedRevision": sum.Archive.Revision, "confirm": true},
	})
	if code != http.StatusOK {
		t.Fatalf("confirmed hide: %d %s", code, hideWarnRaw)
	}

	// 5. Subscribe to session over WS, then enqueue a new message -> atomic unarchive
	// delivers restoredFromArchive=true in session.events over Hub -> Peer -> Browser WS.
	browserWS := dialBrowserWS(t, hubHTTP)
	var subFrame api.WSClientFrame
	_ = subFrame.FromSubscribeSessionFrame(api.SubscribeSessionFrame{
		Type:      api.SubscribeSessionFrameTypeSubscribeSession,
		SubId:     "sub-arch",
		NodeId:    "work-arch",
		SessionId: sessionID,
	})
	writeWSClientFrame(t, browserWS, subFrame)

	wsCtx, cancelWS := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWS()
	for {
		disc, _, err := readWSServerFrame(wsCtx, browserWS)
		if err != nil {
			t.Fatalf("read initial snapshot: %v", err)
		}
		if disc == "session.snapshot" {
			break
		}
	}

	code, _ = httpJSON(t, http.MethodPost, hubHTTP.URL+"/api/nodes/work-arch/sessions/"+sessionID+"/input", map[string]string{
		"Idempotency-Key": "cmd-q-wake",
	}, map[string]any{"mode": "queue", "text": "wake from archive"})
	if code != http.StatusOK {
		t.Fatalf("wake enqueue: %d", code)
	}

	var sawRestored bool
	for !sawRestored {
		disc, frame, err := readWSServerFrame(wsCtx, browserWS)
		if err != nil {
			t.Fatalf("wait restoredFromArchive event: %v", err)
		}
		if disc != "session.events" {
			continue
		}
		ef, _ := frame.AsSessionEventsFrame()
		for _, ev := range ef.Events {
			if d, _ := ev.Payload.Discriminator(); d == "queue" {
				qp, err := ev.Payload.AsQueueEventPayload()
				if err == nil && qp.Action == api.QueueActionEnqueued && qp.RestoredFromArchive != nil && *qp.RestoredFromArchive {
					sawRestored = true
				}
			}
		}
	}
}
