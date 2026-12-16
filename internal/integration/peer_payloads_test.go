package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

func startPeerPayloadNodes(t *testing.T, atlasTransport ...http.RoundTripper) (*runningNode, *runningNode, string, *faultyTCPProxy) {
	t.Helper()
	hub := startRealServerNode(t, t.TempDir(), "payload-hub", domain.NodeRoleHub, "127.0.0.1:0")
	t.Cleanup(func() { hub.stop(t) })
	node := startRealServerNode(t, t.TempDir(), "payload-node", domain.NodeRoleNode, "127.0.0.1:0", atlasTransport...)
	t.Cleanup(func() { node.stop(t) })
	meta, err := node.store.NodeMeta(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	status, raw := httpJSON(t, http.MethodPost, hub.baseURL+"/api/peer/invites", "",
		auth.CreatePeerInviteRequest{Name: node.name, TTLSeconds: 300})
	var invite auth.CreatePeerInviteResponse
	if err := json.Unmarshal(raw, &invite); err != nil || status != http.StatusCreated {
		t.Fatalf("invite: %d %s (%v)", status, raw, err)
	}
	status, raw = httpJSON(t, http.MethodPost, hub.baseURL+"/api/peer/join", "",
		auth.PeerJoinRequest{Token: invite.Token, NodeID: meta.NodeID, Name: node.name})
	var join auth.PeerJoinResponse
	if err := json.Unmarshal(raw, &join); err != nil || status != http.StatusCreated {
		t.Fatalf("join: %d %s (%v)", status, raw, err)
	}
	proxy := startFaultyTCPProxy(t, hub.addr)
	_, stopTunnel := startPeerTunnel(t, proxy.baseURL, join.Credential, node.engine)
	t.Cleanup(stopTunnel)
	return hub, node, meta.NodeID, proxy
}

func createPeerPayloadSession(t *testing.T, node *runningNode, title string) string {
	t.Helper()
	session, err := node.engine.CreateSession(t.Context(), domain.CreateSessionCmd{
		CommandID: "create-" + title,
		Title:     title,
		Harness:   "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	return session.Session.ID
}

func TestTwoNodePeerUploadAtFileLimit(t *testing.T) {
	hub, node, nodeID, _ := startPeerPayloadNodes(t)
	sessionID := createPeerPayloadSession(t, node, "upload")
	var offline atomic.Int32
	t.Cleanup(hub.srv.PeerHub.SubscribeHubEvents(func(event peer.HubEvent) {
		if event.NodeID == nodeID && event.Type == peer.HubEventPeerOffline {
			offline.Add(1)
		}
	}))

	// 40 MiB exceeds the 32 MiB single WebSocket tunnel read limit, proving
	// unbounded chunked streaming in both directions over the peer tunnel.
	data := bytes.Repeat([]byte{0x00, 0x0a, 0xff, 0x0d}, (40<<20)/4)
	post := func() (int, []byte) {
		t.Helper()
		pr, pw := io.Pipe()
		writer := multipart.NewWriter(pw)
		go func() {
			part, err := writer.CreateFormFile("file", "large-attachment.bin")
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			if _, err := io.Copy(part, bytes.NewReader(data)); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			_ = pw.CloseWithError(writer.Close())
		}()
		url := fmt.Sprintf("%s/api/nodes/%s/sessions/%s/uploads", hub.baseURL, nodeID, sessionID)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, pr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", writer.FormDataContentType())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, raw
	}

	status, raw := post()
	var uploaded api.AttachmentRef
	if err := json.Unmarshal(raw, &uploaded); err != nil || status != http.StatusCreated ||
		uploaded.Name != "large-attachment.bin" || uploaded.SizeBytes != int64(len(data)) {
		t.Fatalf("streaming upload > 32 MiB: %d %s (%v)", status, raw, err)
	}
	storedPath := filepath.Join(node.dataDir, "sessions", sessionID, filepath.FromSlash(uploaded.RelativePath))
	stored, err := os.ReadFile(storedPath)
	if err != nil || !bytes.Equal(stored, data) {
		t.Fatalf("persisted upload: got %d bytes (%v), want original %d bytes", len(stored), err, len(data))
	}

	// Stream the same 40 MiB file back over the peer tunnel via /file/content.
	downloadURL := fmt.Sprintf("%s/api/nodes/%s/sessions/%s/file/content?path=%s&mode=download", hub.baseURL, nodeID, sessionID, storedPath)
	dlResp, err := http.Get(downloadURL)
	if err != nil {
		t.Fatalf("streaming download > 32 MiB: %v", err)
	}
	defer func() { _ = dlResp.Body.Close() }()
	dlBytes, err := io.ReadAll(dlResp.Body)
	if err != nil || dlResp.StatusCode != http.StatusOK || !bytes.Equal(dlBytes, data) {
		t.Fatalf("downloaded file mismatch: status=%d got=%d want=%d err=%v", dlResp.StatusCode, len(dlBytes), len(data), err)
	}

	// Stream upload content back via /uploads/{id}/content.
	uploadContentURL := fmt.Sprintf("%s/api/nodes/%s/sessions/%s/uploads/%s/content", hub.baseURL, nodeID, sessionID, uploaded.Id)
	upResp, err := http.Get(uploadContentURL)
	if err != nil {
		t.Fatalf("streaming upload content > 32 MiB: %v", err)
	}
	defer func() { _ = upResp.Body.Close() }()
	upBytes, err := io.ReadAll(upResp.Body)
	if err != nil || upResp.StatusCode != http.StatusOK || !bytes.Equal(upBytes, data) {
		t.Fatalf("upload content mismatch: status=%d got=%d want=%d err=%v", upResp.StatusCode, len(upBytes), len(data), err)
	}

	// Preview an HTML report across the peer tunnel with strict sandbox CSP.
	reportBytes := []byte("<!doctype html><html><body><h1>Remote VM Report</h1></body></html>")
	reportPath := filepath.Join(node.dataDir, "sessions", sessionID, "report.html")
	if err := os.WriteFile(reportPath, reportBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	prevURL := fmt.Sprintf("%s/api/nodes/%s/sessions/%s/file/content?path=%s&mode=preview", hub.baseURL, nodeID, sessionID, reportPath)
	prevResp, err := http.Get(prevURL)
	if err != nil {
		t.Fatalf("remote HTML preview: %v", err)
	}
	defer func() { _ = prevResp.Body.Close() }()
	prevBody, err := io.ReadAll(prevResp.Body)
	if err != nil || prevResp.StatusCode != http.StatusOK ||
		prevResp.Header.Get("Content-Type") != "text/html; charset=utf-8" ||
		!strings.Contains(prevResp.Header.Get("Content-Security-Policy"), "sandbox allow-scripts") ||
		!bytes.Equal(prevBody, reportBytes) {
		t.Fatalf("remote HTML preview failed: status=%d ct=%q csp=%q body=%q err=%v",
			prevResp.StatusCode, prevResp.Header.Get("Content-Type"), prevResp.Header.Get("Content-Security-Policy"), string(prevBody), err)
	}

	if _, err := hub.srv.PeerHub.FetchShellSnapshot(t.Context(), nodeID); err != nil || offline.Load() != 0 {
		t.Fatalf("same tunnel after unlimited streams: offline transitions=%d, shell RPC error=%v", offline.Load(), err)
	}
}

func TestTwoNodePeerLargeSessionHistory(t *testing.T) {
	hub, node, nodeID, proxy := startPeerPayloadNodes(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	sessionID := createPeerPayloadSession(t, node, "long history")
	otherID := createPeerPayloadSession(t, node, "independent session")
	if _, _, err := node.store.AttachProject(ctx, sessionID, domain.ProjectRef{
		Name: "project", CanonicalPath: t.TempDir(),
	}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := node.store.OpenDialog(ctx, domain.Dialog{
		RequestID: "pending-dialog", SessionID: sessionID, Kind: "custom",
	}); err != nil {
		t.Fatal(err)
	}
	_, _, queued, err := node.store.EnqueueMessage(ctx, domain.EnqueueCmd{
		SessionID: sessionID, MessageID: "queued-message", Text: "draft",
	})
	if err != nil {
		t.Fatal(err)
	}

	baseline, err := node.store.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}

	// Escaping makes this text much larger on the wire. Include distinct
	// markers to show that every event arrives intact and in order.
	largeText := strings.Repeat("<", 768<<10)
	batch := make([]domain.NewStreamEvent, 8)
	wireBytes := 0
	for i := range batch {
		text := fmt.Sprintf("%d:%s:%d", i, largeText, i)
		raw, err := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Text: text,
		})
		if err != nil {
			t.Fatal(err)
		}
		batch[i] = domain.NewStreamEvent{Kind: domain.StreamEventKindMessage, PayloadJSON: raw}
		wireBytes += len(raw)
	}
	if wireBytes <= 32<<20 {
		t.Fatalf("fixture wire size = %d, want greater than 32 MiB", wireBytes)
	}
	events, err := node.store.AppendEvents(ctx, sessionID, batch)
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := node.store.NodeMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantLastSeq := events[len(events)-1].Seq

	var offline atomic.Int32
	t.Cleanup(hub.srv.PeerHub.SubscribeHubEvents(func(event peer.HubEvent) {
		if event.NodeID == nodeID && event.Type == peer.HubEventPeerOffline {
			offline.Add(1)
		}
	}))
	wsURL := "ws" + strings.TrimPrefix(hub.baseURL, "http") + "/api/ws"
	browser, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = browser.CloseNow() }()
	browser.SetReadLimit(64 << 20)
	subscribe := func(afterSeq int64) {
		t.Helper()
		req := api.SubscribeSessionFrame{
			Type: api.SubscribeSessionFrameTypeSubscribeSession, SubId: "history",
			NodeId: nodeID, SessionId: sessionID,
		}
		if afterSeq > 0 {
			req.AfterEpoch = &epoch.NodeEpoch
			req.AfterSeq = &afterSeq
		}
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		if err := browser.Write(ctx, websocket.MessageText, raw); err != nil {
			t.Fatal(err)
		}
	}
	read := func(wantType string, frame any) {
		t.Helper()
		for {
			_, raw, err := browser.Read(ctx)
			if err != nil {
				t.Fatalf("read %s: %v", wantType, err)
			}
			var typ struct{ Type string }
			if err := json.Unmarshal(raw, &typ); err != nil {
				t.Fatal(err)
			}
			if typ.Type == "session.resync_required" || typ.Type == "session.subscription_error" {
				t.Fatalf("unexpected subscription failure waiting for %s: %s", wantType, raw)
			}
			if typ.Type == wantType {
				if err := json.Unmarshal(raw, frame); err != nil {
					t.Fatalf("decode %s: %v", wantType, err)
				}
				return
			}
		}
	}
	checkEvents := func(got []api.StreamEvent) {
		t.Helper()
		if len(got) != len(events) {
			t.Fatalf("event count = %d, want %d", len(got), len(events))
		}
		for i, event := range got {
			msg, err := event.Payload.AsMessageEventPayload()
			if err != nil || event.Seq != events[i].Seq || event.SessionId != sessionID ||
				msg.Text != fmt.Sprintf("%d:%s:%d", i, largeText, i) {
				t.Fatalf("event %d: seq=%d, text bytes=%d, decode error=%v", i, event.Seq, len(msg.Text), err)
			}
		}
	}
	checkSnapshot := func(minSeq, maxSeq int64) int64 {
		t.Helper()
		var frame api.SessionSnapshotFrame
		read("session.snapshot", &frame)
		state := frame.State
		if frame.SessionId != sessionID || frame.NodeId != nodeID || frame.SubId != "history" ||
			frame.NodeEpoch != epoch.NodeEpoch || frame.Seq < minSeq || frame.Seq > maxSeq ||
			len(state.Streams) != 1 || len(state.Projects) != 1 || state.Projects[0].Name != "project" ||
			len(state.Queue) != 1 || state.Queue[0].Id != "queued-message" ||
			len(state.Dialogs) != 1 || state.Dialogs[0].RequestId != "pending-dialog" {
			t.Fatalf("incomplete snapshot: node=%q epoch=%q seq=%d (want %d–%d), streams/projects/queue/dialogs=%d/%d/%d/%d",
				frame.NodeId, frame.NodeEpoch, frame.Seq, minSeq, maxSeq, len(state.Streams), len(state.Projects), len(state.Queue), len(state.Dialogs))
		}
		if len(state.Events) != len(baseline.Events)+len(events) {
			t.Fatalf("snapshot returned %d events, want %d", len(state.Events), len(baseline.Events)+len(events))
		}
		for i, event := range baseline.Events {
			if state.Events[i].Seq != event.Seq {
				t.Fatalf("snapshot event %d has seq=%d, want %d", i, state.Events[i].Seq, event.Seq)
			}
		}
		checkEvents(state.Events[len(baseline.Events):])
		return frame.Seq
	}
	subscribe(0)
	if _, err := hub.srv.PeerHub.PatchSession(ctx, nodeID, domain.PatchSessionCmd{
		SessionID: otherID, Title: strPtr("updated while reading history"),
	}); err != nil {
		t.Fatalf("independent peer RPC: %v", err)
	}
	checkSnapshot(wantLastSeq, wantLastSeq+1)

	subscribe(queued.Seq)
	var catchup api.SessionEventsFrame
	read("session.events", &catchup)
	if catchup.NodeEpoch != epoch.NodeEpoch || catchup.NodeId != nodeID || catchup.SessionId != sessionID || catchup.SubId != "history" {
		t.Fatal("catch-up returned the wrong subscription coordinates")
	}
	checkEvents(catchup.Events)
	catchup = api.SessionEventsFrame{}
	if count := offline.Load(); count != 0 {
		t.Fatalf("initial snapshot and catch-up caused %d tunnel drops", count)
	}

	proxy.Cut()
	waitUntil(t, 5*time.Second, "peer offline", func() bool { return offline.Load() == 1 })
	proxy.Restore()
	reconnectSeq := checkSnapshot(wantLastSeq+1, wantLastSeq+1)
	if count := offline.Load(); count != 1 {
		t.Fatalf("reconnect snapshot: offline transitions=%d, want one intentional drop", count)
	}

	if _, err := node.engine.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sessionID, Title: strPtr("live after snapshot"),
	}); err != nil {
		t.Fatal(err)
	}
	var live api.SessionEventsFrame
	read("session.events", &live)
	if len(live.Events) != 1 || live.Events[0].Seq <= reconnectSeq || live.NodeEpoch != epoch.NodeEpoch {
		t.Fatalf("live event after snapshot: got %+v, want seq beyond %d at epoch=%q", live, reconnectSeq, epoch.NodeEpoch)
	}
	patch, err := live.Events[0].Payload.AsSessionEventPayload()
	if err != nil || patch.Session == nil || patch.Session.Title != "live after snapshot" {
		t.Fatalf("live session patch: %+v (%v)", patch, err)
	}
}
