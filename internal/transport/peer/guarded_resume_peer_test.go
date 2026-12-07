package peer

import (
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

func dialRawGuardedResumePeer(t *testing.T, ctx context.Context, nodeID string, supportsGuardedResume bool) (*Hub, *websocket.Conn) {
	t.Helper()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "hub.db"))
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
	hub := NewHub(HubConfig{Auth: authSvc, RPCTimeout: 2 * time.Second})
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

	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameHello}, helloPayload{
		NodeInfo:     domain.NodeInfo{NodeEpoch: "ep-1", SupportsGuardedResume: supportsGuardedResume},
		BinaryFrames: true,
	})
	if ack := readTextEnvelope(t, ctx, conn); ack.Type != FrameHelloAck {
		t.Fatalf("expected hello.ack, got %v", ack.Type)
	}
	if start := readTextEnvelope(t, ctx, conn); start.Type != FrameSubShellStart {
		t.Fatalf("expected sub.shell.start, got %v", start.Type)
	}
	return hub, conn
}

func TestGuardedResumePeerCompatibilityNoFallbackAndErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	// 1. Old peer does not advertise SupportsGuardedResume: hub rejects locally without falling back to MethodResumeQueue.
	oldHub, oldConn := dialRawGuardedResumePeer(t, ctx, "old-resume-node", false)
	peers, err := oldHub.ListPeerNodes(ctx)
	if err != nil || len(peers) != 1 || peers[0].SupportsGuardedResume {
		t.Fatalf("old peer ListPeerNodes = %+v (%v), want SupportsGuardedResume=false", peers, err)
	}

	// Invalid arguments are rejected locally before checking peer capability.
	for _, bad := range []domain.ResumeQueueGuardedCmd{
		{SessionID: "", NodeEpoch: "ep-1", Seq: 1},
		{SessionID: "s-1", NodeEpoch: "", Seq: 1},
		{SessionID: "s-1", NodeEpoch: " ep-1 ", Seq: 1},
		{SessionID: "s-1", NodeEpoch: "ep-1", Seq: 0},
		{SessionID: "s-1", NodeEpoch: "ep-1", Seq: -3},
	} {
		if err := oldHub.ResumeQueueGuarded(ctx, "old-resume-node", bad); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("ResumeQueueGuarded(%+v) err = %v, want ErrBadRequest", bad, err)
		}
	}

	if err := oldHub.ResumeQueueGuarded(ctx, "old-resume-node", domain.ResumeQueueGuardedCmd{
		SessionID: "s-1", NodeEpoch: "ep-1", Seq: 3,
	}); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("old peer ResumeQueueGuarded err = %v, want ErrUnsupportedCapability", err)
	}

	// Legacy ResumeQueue still uses MethodResumeQueue on old peer.
	done := make(chan error, 1)
	go func() {
		done <- oldHub.ResumeQueue(ctx, "old-resume-node", "s-1")
	}()
	req := readTextEnvelope(t, ctx, oldConn)
	if req.Type != FrameRPCRequest || req.Method != MethodResumeQueue {
		t.Fatalf("legacy ResumeQueue sent type=%v method=%q, want %q", req.Type, req.Method, MethodResumeQueue)
	}
	writeTextEnvelope(t, ctx, oldConn, Envelope{Type: FrameRPCResponse, ID: req.ID}, nil)
	if err := <-done; err != nil {
		t.Fatalf("legacy ResumeQueue over old peer: %v", err)
	}

	// 2. Capable peer receives MethodResumeQueueGuarded (never MethodResumeQueue),
	// propagates restart_required conflict reason, and classifies dropped tunnel as ErrPeerUncertain.
	newHub, newConn := dialRawGuardedResumePeer(t, ctx, "new-resume-node", true)
	peers, err = newHub.ListPeerNodes(ctx)
	if err != nil || len(peers) != 1 || !peers[0].SupportsGuardedResume {
		t.Fatalf("new peer ListPeerNodes = %+v (%v), want SupportsGuardedResume=true", peers, err)
	}

	done = make(chan error, 1)
	go func() {
		done <- newHub.ResumeQueueGuarded(ctx, "new-resume-node", domain.ResumeQueueGuardedCmd{
			SessionID: "s-2", NodeEpoch: "ep-1", Seq: 7,
		})
	}()
	req = readTextEnvelope(t, ctx, newConn)
	if req.Type != FrameRPCRequest || req.Method != MethodResumeQueueGuarded {
		t.Fatalf("guarded resume sent type=%v method=%q, want %q", req.Type, req.Method, MethodResumeQueueGuarded)
	}
	var sentCmd domain.ResumeQueueGuardedCmd
	if err := json.Unmarshal(req.Payload, &sentCmd); err != nil {
		t.Fatalf("unmarshal guarded resume payload: %v", err)
	}
	if sentCmd.SessionID != "s-2" || sentCmd.NodeEpoch != "ep-1" || sentCmd.Seq != 7 {
		t.Fatalf("unexpected guarded resume payload: %+v", sentCmd)
	}
	writeTextEnvelope(t, ctx, newConn, Envelope{
		Type: FrameRPCResponse,
		ID:   req.ID,
		Error: encodeRPCError(&domain.ConflictError{
			Reason:  domain.ConflictReasonRestartRequired,
			Message: "session process requires restart before accepting new input",
		}),
	}, nil)
	err = <-done
	if !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonRestartRequired {
		t.Fatalf("restart_required over peer err = %v (reason=%q), want ConflictReasonRestartRequired", err, domain.ConflictReasonOf(err))
	}

	// Dropped tunnel after forwarding returns ErrPeerUncertain (502).
	done = make(chan error, 1)
	go func() {
		done <- newHub.ResumeQueueGuarded(ctx, "new-resume-node", domain.ResumeQueueGuardedCmd{
			SessionID: "s-2", NodeEpoch: "ep-1", Seq: 7,
		})
	}()
	_ = readTextEnvelope(t, ctx, newConn)
	_ = newConn.CloseNow()
	if err := <-done; !errors.Is(err, domain.ErrPeerUncertain) {
		t.Fatalf("dropped tunnel guarded resume err = %v, want ErrPeerUncertain", err)
	}
}

type spyPeerResumeEngine struct {
	domain.EngineService
	legacyCalls  int
	guardedCalls int
	lastGuarded  domain.ResumeQueueGuardedCmd
}

func (e *spyPeerResumeEngine) ResumeQueue(_ context.Context, _ string) error {
	e.legacyCalls++
	return nil
}

func (e *spyPeerResumeEngine) ResumeQueueGuarded(_ context.Context, cmd domain.ResumeQueueGuardedCmd) error {
	e.guardedCalls++
	e.lastGuarded = cmd
	return nil
}

func TestPeerDirectGuardedResumeRPCRejectsMissingOrZeroFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	spy := &spyPeerResumeEngine{}
	responder := newLocalResponder(ctx, spy, nil, nil, 0, false, false)

	for _, raw := range []string{
		`null`,
		`{}`,
		`{"sessionId":"s1"}`,
		`{"sessionId":"s1","nodeEpoch":"ep-1"}`,
		`{"sessionId":"s1","nodeEpoch":"","seq":1}`,
		`{"sessionId":"s1","nodeEpoch":"ep-1","seq":0}`,
		`{"sessionId":"s1","nodeEpoch":"ep-1","seq":-2}`,
		`{"sessionId":"","nodeEpoch":"ep-1","seq":1}`,
	} {
		if _, err := responder.dispatchRPC(ctx, MethodResumeQueueGuarded, json.RawMessage(raw), nil); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("dispatchRPC(%s, %s) err = %v, want ErrBadRequest", MethodResumeQueueGuarded, raw, err)
		}
	}
	if spy.legacyCalls != 0 || spy.guardedCalls != 0 {
		t.Fatalf("rejected guarded resume invoked engine: legacy=%d guarded=%d, want 0/0", spy.legacyCalls, spy.guardedCalls)
	}

	if _, err := responder.dispatchRPC(ctx, MethodResumeQueueGuarded, json.RawMessage(
		`{"sessionId":"s1","nodeEpoch":"ep-1","seq":5}`,
	), nil); err != nil {
		t.Fatalf("valid dispatchRPC(%s) err = %v", MethodResumeQueueGuarded, err)
	}
	if spy.legacyCalls != 0 || spy.guardedCalls != 1 || spy.lastGuarded != (domain.ResumeQueueGuardedCmd{
		SessionID: "s1", NodeEpoch: "ep-1", Seq: 5,
	}) {
		t.Fatalf("unexpected guarded resume dispatch: legacy=%d guarded=%d cmd=%+v", spy.legacyCalls, spy.guardedCalls, spy.lastGuarded)
	}
}

func TestBidirectionalSupportsGuardedResume(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	nodeA := newBidirTestNode(t, "node-gr-a", "Node A", domain.NodeRoleHub)
	nodeB := newBidirTestNode(t, "node-gr-b", "Node B", domain.NodeRoleNode)

	_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, "Node B", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, cred, err := nodeA.authSvc.JoinPeer(ctx, token, "node-gr-b", "Node B")
	if err != nil {
		t.Fatal(err)
	}

	clientCtx, cancelClient := context.WithCancel(ctx)
	client, err := NewClient(ClientConfig{
		HubURL: nodeA.server.URL, Credential: cred, Engine: nodeB.engine, Hub: nodeB.hub,
		BaseBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = client.Run(clientCtx) }()
	t.Cleanup(func() { cancelClient(); <-done })

	if err := client.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	waitForPeerState(t, nodeA.hub, "node-gr-b", true)
	waitForPeerState(t, nodeB.hub, "node-gr-a", true)

	for _, dir := range []struct {
		name   string
		caller *Hub
	}{{"A->B", nodeA.hub}, {"B->A", nodeB.hub}} {
		peers, err := dir.caller.ListPeerNodes(ctx)
		if err != nil || len(peers) != 1 || !peers[0].SupportsGuardedResume {
			t.Fatalf("%s ListPeerNodes = %+v (%v), want SupportsGuardedResume=true", dir.name, peers, err)
		}
	}
}
