package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
)

func readTextEnvelope(t *testing.T, ctx context.Context, conn *websocket.Conn) Envelope {
	t.Helper()
	kind, raw, err := conn.Read(ctx)
	if err != nil || kind != websocket.MessageText {
		t.Fatalf("read text envelope: type=%v, error=%v", kind, err)
	}
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	return env
}

func writeTextEnvelope(t *testing.T, ctx context.Context, conn *websocket.Conn, env Envelope, payload any) {
	t.Helper()
	raw, err := marshalPayload(payload)
	if err != nil {
		t.Fatal(err)
	}
	env.Payload = raw
	encoded, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(ctx, websocket.MessageText, encoded); err != nil {
		t.Fatal(err)
	}
}

type rawPeerOpts struct {
	nodeInfo       domain.NodeInfo
	binaryFrames   bool
	maxUploadBytes int64
}

func dialRawPeerWithOpts(t *testing.T, ctx context.Context, nodeID string, opts rawPeerOpts) (*Hub, *websocket.Conn) {
	t.Helper()
	st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	authSvc := auth.NewService(auth.Config{Store: st})
	_, token, err := authSvc.CreatePeerInvite(ctx, nodeID, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, cred, err := authSvc.JoinPeer(ctx, token, nodeID, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub(HubConfig{Auth: authSvc, RPCTimeout: 2 * time.Second, MaxUploadBytes: opts.maxUploadBytes})
	t.Cleanup(func() { _ = hub.Close() })
	srv := httptest.NewServer(http.HandlerFunc(hub.HandlePeerConnect))
	t.Cleanup(srv.Close)

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + cred}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	conn.SetReadLimit(defaultTunnelReadLimit)

	info := opts.nodeInfo
	if info.NodeEpoch == "" {
		info.NodeEpoch = "ep-1"
	}
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameHello}, helloPayload{
		NodeInfo:     info,
		BinaryFrames: opts.binaryFrames,
	})
	if ack := readTextEnvelope(t, ctx, conn); ack.Type != FrameHelloAck {
		t.Fatalf("expected hello.ack, got %v", ack.Type)
	}
	if start := readTextEnvelope(t, ctx, conn); start.Type != FrameSubShellStart {
		t.Fatalf("expected sub.shell.start, got %v", start.Type)
	}
	return hub, conn
}

func TestLegacyNodeKeepsJSONRPCAndOversizeUploadStaysLocal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	authSvc := auth.NewService(auth.Config{Store: st})
	_, token, err := authSvc.CreatePeerInvite(ctx, "Legacy Node", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	const nodeID = "legacy-node"
	_, credential, err := authSvc.JoinPeer(ctx, token, nodeID, "Legacy Node")
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub(HubConfig{Auth: authSvc})
	t.Cleanup(func() { _ = hub.Close() })
	srv := httptest.NewServer(http.HandlerFunc(hub.HandlePeerConnect))
	defer srv.Close()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + credential}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(defaultTunnelReadLimit)
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameHello}, helloPayload{NodeInfo: domain.NodeInfo{NodeEpoch: "old"}})
	ack := readTextEnvelope(t, ctx, conn)
	var capabilities helloAckPayload
	if err := json.Unmarshal(ack.Payload, &capabilities); err != nil || ack.Type != FrameHelloAck || capabilities.BinaryFrames {
		t.Fatalf("legacy hello.ack: %v %+v (%v)", ack.Type, capabilities, err)
	}
	if start := readTextEnvelope(t, ctx, conn); start.Type != FrameSubShellStart {
		t.Fatalf("expected shell start, got %v", start.Type)
	}

	oversize := bytes.Repeat([]byte{0x91}, 24<<20)
	_, err = hub.SaveUpload(ctx, nodeID, "session", "large.bin", "application/octet-stream", bytes.NewReader(oversize))
	if !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("oversize on legacy transport: got %v, want payload_too_large", err)
	}

	done := make(chan error, 1)
	go func() {
		upload, err := hub.SaveUpload(ctx, nodeID, "session", "small.bin", "application/octet-stream", strings.NewReader("old node"))
		if err == nil && upload.ID != "saved" {
			err = errors.New("unexpected legacy upload response")
		}
		done <- err
	}()
	req := readTextEnvelope(t, ctx, conn)
	var upload saveUploadReq
	if err := json.Unmarshal(req.Payload, &upload); err != nil || req.Type != FrameRPCRequest ||
		req.Method != MethodSaveUpload || string(upload.Data) != "old node" {
		t.Fatalf("legacy upload: %v %v %q (%v)", req.Type, req.Method, upload.Data, err)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.AttachmentRef{ID: "saved"})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type legacyHubFixture struct {
	domain.EngineService
}

func (legacyHubFixture) NodeActivity(context.Context) (domain.NodeActivity, error) {
	return domain.NodeActivity{}, nil
}

func (legacyHubFixture) NodeInfo(context.Context) (domain.NodeInfo, error) {
	return domain.NodeInfo{NodeID: "node", NodeEpoch: "epoch"}, nil
}

func (legacyHubFixture) SubscribeSession(_ context.Context, id, _ string, _ int64) (domain.SessionSubscription, error) {
	init := domain.SessionSyncInit{
		Snapshot: &domain.SessionSnapshot{NodeID: "node", NodeEpoch: "epoch"},
	}
	if id == "large" {
		raw, err := json.Marshal(domain.MessageEventPayload{Text: strings.Repeat("<", 6<<20)})
		if err != nil {
			return nil, err
		}
		init.Snapshot.Events = []domain.StreamEvent{{PayloadJSON: raw}}
	}
	return fixedPeerInitial{init}, nil
}

type fixedPeerInitial struct {
	init domain.SessionSyncInit
}

func (s fixedPeerInitial) Initial() domain.SessionSyncInit  { return s.init }
func (fixedPeerInitial) Events() <-chan domain.StreamEvent  { return nil }
func (fixedPeerInitial) Resync() <-chan domain.ResyncReason { return nil }
func (fixedPeerInitial) Err() error                         { return nil }
func (fixedPeerInitial) Close()                             {}

func TestLegacyHubKeepsJSONAndOversizeHistoryFailsOneSubscription(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	accepted := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(defaultTunnelReadLimit)
		accepted <- conn
	}))
	defer srv.Close()
	client, err := NewClient(ClientConfig{HubURL: srv.URL, Engine: legacyHubFixture{}})
	if err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- client.connectAndServe(ctx) }()
	var conn *websocket.Conn
	select {
	case conn = <-accepted:
	case err := <-exited:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer func() { _ = conn.CloseNow() }()

	hello := readTextEnvelope(t, ctx, conn)
	if hello.Type != FrameHello {
		t.Fatalf("hello type=%v", hello.Type)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameHelloAck}, helloAckPayload{PeerID: "node"})

	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameSubSessionStart, ID: "large"}, subSessionStartReq{SessionID: "large"})
	if env := readTextEnvelope(t, ctx, conn); env.Type != FrameSessionError || env.ID != "large" || !errors.Is(decodeRPCError(env.Error), domain.ErrPayloadTooLarge) {
		t.Fatalf("oversize legacy snapshot: got type=%v id=%q", env.Type, env.ID)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameSubSessionStart, ID: "small"}, subSessionStartReq{SessionID: "small"})
	if env := readTextEnvelope(t, ctx, conn); env.Type != FrameSessionSnapshot || env.ID != "small" {
		t.Fatalf("ordinary legacy snapshot: got type=%v id=%q", env.Type, env.ID)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCRequest, ID: "rpc", Method: MethodNodeInfo}, nil)
	if env := readTextEnvelope(t, ctx, conn); env.Type != FrameRPCResponse || env.ID != "rpc" || env.Error != nil {
		t.Fatalf("legacy RPC after large snapshot: got %+v", env)
	}
	_ = conn.CloseNow()
	select {
	case err := <-exited:
		if err == nil {
			t.Fatalf("peer did not stop after the test tunnel closed: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
