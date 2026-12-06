package transport_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func newWorkspaceTestNode(t *testing.T, nodeID, name string, role domain.NodeRole) *testNode {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(dir, nodeID+".db"), store.WithNodeID(nodeID))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(engine.Config{
		Store: st, Workspace: workspace.New(dir), NodeName: name, NodeRole: role,
		Drivers: map[string]domain.HarnessDriver{"codex": &fakeDriver{name: "codex"}},
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("new engine %s: %v", nodeID, err)
	}
	if err := eng.Start(context.Background()); err != nil {
		_ = st.Close()
		t.Fatalf("start engine %s: %v", nodeID, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	})
	return &testNode{store: st, engine: eng, nodeID: nodeID}
}

func doMultipartRequest(t *testing.T, method, url, filename string, content []byte) (int, []byte) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()
	req, err := http.NewRequest(method, url, &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, raw
}

func httpGetWithHeaders(t *testing.T, url string) (int, http.Header, []byte) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, raw
}

func TestHTTPFirstSendRecoveryLocalRemoteAndLegacyPeer(t *testing.T) {
	hubNode := newWorkspaceTestNode(t, "hub-rec", "Hub", domain.NodeRoleHub)
	peerNode := newWorkspaceTestNode(t, "peer-rec", "Peer", domain.NodeRoleNode)

	hubSrv, err := transport.NewServer(transport.Config{Engine: hubNode.engine, AuthStore: hubNode.store, MaxUploadBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hubSrv.Close() })
	hubHTTP := httptest.NewServer(hubSrv)
	t.Cleanup(hubHTTP.Close)

	waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWait()

	// Connect capable peer-rec.
	peerClient, err := peer.NewClient(peer.ClientConfig{
		HubURL: hubHTTP.URL, Credential: pairNodeViaHTTP(t, hubHTTP.URL, "peer-rec", "Peer"), Engine: peerNode.engine,
		BaseBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	peerCtx, cancelPeer := context.WithCancel(context.Background())
	peerDone := make(chan struct{})
	go func() { defer close(peerDone); _ = peerClient.Run(peerCtx) }()
	t.Cleanup(func() { cancelPeer(); <-peerDone })
	if err := peerClient.WaitConnected(waitCtx); err != nil {
		t.Fatal(err)
	}
	waitHubPeerOnline(t, hubSrv.PeerHub, "peer-rec")

	// Connect legacy peer without supportsFirstSendRecovery.
	legacyConn, _, err := websocket.Dial(waitCtx, "ws"+strings.TrimPrefix(hubHTTP.URL, "http")+"/api/peer/connect", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + pairNodeViaHTTP(t, hubHTTP.URL, "legacy-rec", "Legacy")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = legacyConn.CloseNow() })
	helloRaw, _ := json.Marshal(peer.Envelope{Type: peer.FrameHello, Payload: json.RawMessage(`{"nodeInfo":{"NodeEpoch":"old-ep"}}`)})
	if err := legacyConn.Write(waitCtx, websocket.MessageText, helloRaw); err != nil {
		t.Fatal(err)
	}
	if _, _, err := legacyConn.Read(waitCtx); err != nil {
		t.Fatal(err)
	}
	waitHubPeerOnline(t, hubSrv.PeerHub, "legacy-rec")

	// 1. GET /api/nodes exposes supportsFirstSendRecovery=true only for supporting owners
	// and does not alter unrelated GET Cache-Control headers.
	status, hdr, raw := httpGetWithHeaders(t, hubHTTP.URL+"/api/nodes")
	if status != http.StatusOK || hdr.Get("Cache-Control") != "" {
		t.Fatalf("GET /api/nodes: status=%d cache=%q body=%s", status, hdr.Get("Cache-Control"), raw)
	}
	var nodesResp api.ListNodesResponse
	if err := json.Unmarshal(raw, &nodesResp); err != nil {
		t.Fatal(err)
	}
	gotSupport := map[string]*bool{}
	for _, n := range nodesResp.Nodes {
		gotSupport[n.NodeId] = n.SupportsFirstSendRecovery
	}
	if gotSupport["hub-rec"] == nil || !*gotSupport["hub-rec"] || gotSupport["peer-rec"] == nil || !*gotSupport["peer-rec"] || gotSupport["legacy-rec"] != nil {
		t.Fatalf("unexpected supportsFirstSendRecovery map: %+v", gotSupport)
	}

	// 2. Local and remote parity for all recovery reads/writes and legacy POST upload.
	for _, target := range []string{"local", "peer-rec"} {
		t.Run(target, func(t *testing.T) {
			base := hubHTTP.URL + "/api/nodes/" + target
			projDir := filepath.Join(t.TempDir(), "proj-"+target)
			if err := os.MkdirAll(projDir, 0o755); err != nil {
				t.Fatal(err)
			}
			createCmdID := "cmd-create-" + uuid.NewString()
			if st, h, _ := httpGetWithHeaders(t, base+"/creation-receipts/"+createCmdID); st != http.StatusNotFound || h.Get("Cache-Control") != "no-store" {
				t.Fatalf("missing create receipt: status=%d cache=%q", st, h.Get("Cache-Control"))
			}
			st, createRaw := httpJSON(t, http.MethodPost, base+"/sessions", map[string]string{"Idempotency-Key": createCmdID}, map[string]any{
				"title": "HTTP Recovery", "harness": "codex", "projectPaths": []string{projDir},
			})
			var created api.CreateSessionResponse
			if st != http.StatusCreated || json.Unmarshal(createRaw, &created) != nil {
				t.Fatalf("create session: %d %s", st, createRaw)
			}
			sessID := created.Session.Id

			st, h, recRaw := httpGetWithHeaders(t, base+"/creation-receipts/"+createCmdID)
			var createRec api.CreationReceipt
			if st != http.StatusOK || h.Get("Cache-Control") != "no-store" || json.Unmarshal(recRaw, &createRec) != nil || createRec.SessionId != sessID {
				t.Fatalf("create receipt: status=%d cache=%q body=%s", st, h.Get("Cache-Control"), recRaw)
			}

			st, h, projRaw := httpGetWithHeaders(t, base+"/known-projects")
			var known api.KnownProjectsResponse
			resolvedProj, rErr := filepath.EvalSymlinks(projDir)
			if rErr != nil {
				resolvedProj = projDir
			}
			if st != http.StatusOK || h.Get("Cache-Control") != "no-store" || json.Unmarshal(projRaw, &known) != nil || !slices.Contains(known.Paths, resolvedProj) {
				t.Fatalf("known-projects: status=%d cache=%q body=%s", st, h.Get("Cache-Control"), projRaw)
			}

			attID := uuid.NewString()
			uploadURL := base + "/sessions/" + sessID + "/uploads/" + attID
			if st, h, _ := httpGetWithHeaders(t, uploadURL); st != http.StatusNotFound || h.Get("Cache-Control") != "no-store" {
				t.Fatalf("missing upload: status=%d cache=%q", st, h.Get("Cache-Control"))
			}
			st, putRaw := doMultipartRequest(t, http.MethodPut, uploadURL, "doc.txt", []byte("hello"))
			var att api.AttachmentRef
			if st != http.StatusOK || json.Unmarshal(putRaw, &att) != nil || att.Id != attID || att.SizeBytes != 5 {
				t.Fatalf("PUT upload: %d %s", st, putRaw)
			}
			if st, _ := doMultipartRequest(t, http.MethodPut, uploadURL, "doc.txt", []byte("hello")); st != http.StatusOK {
				t.Fatalf("PUT replay = %d, want 200", st)
			}
			if st, _ := doMultipartRequest(t, http.MethodPut, uploadURL, "doc.txt", []byte("other")); st != http.StatusConflict {
				t.Fatalf("PUT conflict = %d, want 409", st)
			}
			if st, _ := doMultipartRequest(t, http.MethodPut, base+"/sessions/"+sessID+"/uploads/"+uuid.NewString(), "big.bin", bytes.Repeat([]byte("a"), 65)); st != http.StatusRequestEntityTooLarge {
				t.Fatalf("PUT oversize = %d, want 413", st)
			}
			if st, emptyRaw := doMultipartRequest(t, http.MethodPut, base+"/sessions/"+sessID+"/uploads/"+uuid.NewString(), "empty.txt", nil); st != http.StatusOK {
				t.Fatalf("PUT empty = %d %s", st, emptyRaw)
			}
			if st, h, raw := httpGetWithHeaders(t, uploadURL); st != http.StatusOK || h.Get("Cache-Control") != "no-store" {
				t.Fatalf("GET upload: status=%d cache=%q body=%s", st, h.Get("Cache-Control"), raw)
			}
			if st, _ := doMultipartRequest(t, http.MethodPost, base+"/sessions/"+sessID+"/uploads", "legacy.txt", []byte("ok")); st != http.StatusCreated {
				t.Fatalf("legacy POST upload = %d, want 201", st)
			}

			sendCmdID := "cmd-send-" + uuid.NewString()
			if st, raw := httpJSON(t, http.MethodPost, base+"/sessions/"+sessID+"/input", map[string]string{"Idempotency-Key": sendCmdID}, map[string]any{"mode": "send", "text": "hello"}); st != http.StatusOK {
				t.Fatalf("POST input: %d %s", st, raw)
			}
			st, h, inRecRaw := httpGetWithHeaders(t, base+"/sessions/"+sessID+"/input-receipts/"+sendCmdID)
			var inRec api.InputReceipt
			if st != http.StatusOK || h.Get("Cache-Control") != "no-store" || json.Unmarshal(inRecRaw, &inRec) != nil ||
				inRec.SessionId != sessID || inRec.DeliveryAttemptId == "" || !inRec.DeliveryState.Valid() {
				t.Fatalf("GET input receipt: status=%d cache=%q body=%s", st, h.Get("Cache-Control"), inRecRaw)
			}
		})
	}

	// 3. Legacy peer returns 400 bad_request on all 5 new endpoints without touching the tunnel.
	legacyBase := hubHTTP.URL + "/api/nodes/legacy-rec"
	for _, tc := range []struct {
		name, method, url string
		multi             bool
	}{
		{"known-projects", http.MethodGet, legacyBase + "/known-projects", false},
		{"creation-receipt", http.MethodGet, legacyBase + "/creation-receipts/cmd-1", false},
		{"input-receipt", http.MethodGet, legacyBase + "/sessions/s-1/input-receipts/cmd-1", false},
		{"get-upload", http.MethodGet, legacyBase + "/sessions/s-1/uploads/" + uuid.NewString(), false},
		{"put-upload", http.MethodPut, legacyBase + "/sessions/s-1/uploads/" + uuid.NewString(), true},
	} {
		t.Run("legacy/"+tc.name, func(t *testing.T) {
			var code int
			var body []byte
			if tc.multi {
				code, body = doMultipartRequest(t, tc.method, tc.url, "a.txt", []byte("hi"))
			} else {
				code, _, body = httpGetWithHeaders(t, tc.url)
			}
			var errResp api.ErrorResponse
			if code != http.StatusBadRequest || json.Unmarshal(body, &errResp) != nil || errResp.Code != api.ErrorCodeBadRequest {
				t.Fatalf("legacy %s: status=%d body=%s, want 400 bad_request", tc.name, code, body)
			}
		})
	}
}
