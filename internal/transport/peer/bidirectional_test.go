package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

type bidirFakeDriver struct {
	name string
}

func (d *bidirFakeDriver) Name() string { return d.name }

func (d *bidirFakeDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{
		Harness:              d.name,
		SupportsSteer:        true,
		SupportsThinking:     true,
		SupportsNativeResume: true,
		DialogAnswerMode:     domain.DialogAckModeWrittenToStdin,
		Models:               []domain.ModelInfo{{ID: "test-model", DisplayName: "Test Model"}},
		PermissionModes:      []string{"default"},
	}, nil
}

func (d *bidirFakeDriver) Start(
	_ context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	if onSpawned != nil {
		if err := onSpawned(domain.RuntimeLease{
			SessionID:       spec.SessionID,
			LaunchAttemptID: spec.LaunchAttemptID,
			PID:             2001,
			PGID:            2001,
			StartedAt:       time.Now().UTC(),
		}); err != nil {
			return nil, err
		}
	}
	return &bidirFakeDriverSession{
		sessionID: spec.SessionID,
		sink:      sink,
	}, nil
}

type bidirFakeDriverSession struct {
	sessionID string
	sink      domain.DriverEventSink
}

func (s *bidirFakeDriverSession) PID() int                { return 2001 }
func (s *bidirFakeDriverSession) PGID() int               { return 2001 }
func (s *bidirFakeDriverSession) NativeSessionID() string { return "native-" + s.sessionID }

func (s *bidirFakeDriverSession) SendInput(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "guard_rejected", Err: err}
		}
	}
	go func() {
		time.Sleep(10 * time.Millisecond)
		msgPayload, _ := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage,
			Role: "assistant",
			Text: "echo:" + input.Text,
		})
		_ = s.sink.OnEvent(context.Background(), domain.NewStreamEvent{
			StreamID:    s.sessionID + ":root",
			TurnID:      input.TurnID,
			Kind:        domain.StreamEventKindMessage,
			PayloadJSON: msgPayload,
			CreatedAt:   time.Now().UTC(),
		})
		turnPayload, _ := json.Marshal(domain.TurnEventPayload{
			Kind:   domain.StreamEventKindTurn,
			Status: domain.TurnStatusCompleted,
		})
		_ = s.sink.OnEvent(context.Background(), domain.NewStreamEvent{
			StreamID:    s.sessionID + ":root",
			TurnID:      input.TurnID,
			Kind:        domain.StreamEventKindTurn,
			PayloadJSON: turnPayload,
			CreatedAt:   time.Now().UTC(),
		})
	}()
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *bidirFakeDriverSession) Steer(_ context.Context, _ domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *bidirFakeDriverSession) RespondDialog(_ context.Context, _ string, _ []byte, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *bidirFakeDriverSession) StopTurn(context.Context) error { return nil }
func (s *bidirFakeDriverSession) Close(context.Context) error    { return nil }

type bidirTestNode struct {
	nodeID  string
	name    string
	dataDir string
	store   *store.Store
	engine  *engine.Engine
	authSvc *auth.Service
	hub     *Hub
	server  *httptest.Server
}

func newBidirTestNode(t *testing.T, nodeID, name string, role domain.NodeRole, extraDrivers ...domain.HarnessDriver) *bidirTestNode {
	t.Helper()
	dataDir := t.TempDir()
	st, err := store.OpenSeeded(context.Background(), filepath.Join(dataDir, "zavod.sqlite"), store.WithNodeID(nodeID))
	if err != nil {
		t.Fatalf("open store %s: %v", nodeID, err)
	}
	ws := workspace.New(dataDir)
	drivers := map[string]domain.HarnessDriver{"codex": &bidirFakeDriver{name: "codex"}}
	for _, d := range extraDrivers {
		drivers[d.Name()] = d
	}
	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ws,
		NodeName:  name,
		NodeRole:  role,
		Drivers:   drivers,
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("new engine %s: %v", nodeID, err)
	}
	if err := eng.Start(context.Background()); err != nil {
		_ = st.Close()
		t.Fatalf("start engine %s: %v", nodeID, err)
	}
	authSvc := auth.NewService(auth.Config{Store: st})
	hub := NewHub(HubConfig{
		Auth:   authSvc,
		Engine: eng,
		LocalNodeIDFunc: func(ctx context.Context) (string, error) {
			info, err := eng.NodeInfo(ctx)
			if err != nil {
				return "", err
			}
			return info.NodeID, nil
		},
		PingInterval: 500 * time.Millisecond,
	})
	authSvc.SetOnPeerRevoked(hub.DisconnectPeer)

	authHandlers := auth.NewHandlers(authSvc, func(ctx context.Context) (auth.HubInfo, error) {
		info, err := eng.NodeInfo(ctx)
		if err != nil {
			return auth.HubInfo{}, err
		}
		return auth.HubInfo{
			NodeID: info.NodeID,
			Name:   info.Name,
		}, nil
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/api/peer/connect", hub.HandlePeerConnect)
	mux.HandleFunc("/api/peer/join", authHandlers.HandlePeerJoin)
	srv := httptest.NewServer(mux)

	t.Cleanup(func() {
		srv.Close()
		_ = hub.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	})
	return &bidirTestNode{
		nodeID:  nodeID,
		name:    name,
		dataDir: dataDir,
		store:   st,
		engine:  eng,
		authSvc: authSvc,
		hub:     hub,
		server:  srv,
	}
}

func connectBidirTestNodes(t *testing.T, ctx context.Context, nodeA, nodeB *bidirTestNode) {
	t.Helper()
	_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, nodeB.name, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, cred, err := nodeA.authSvc.JoinPeer(ctx, token, nodeB.nodeID, nodeB.name)
	if err != nil {
		t.Fatal(err)
	}

	client, err := NewClient(ClientConfig{
		HubURL: nodeA.server.URL, Credential: cred, Engine: nodeB.engine, Hub: nodeB.hub,
		BaseBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	clientCtx, cancelClient := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = client.Run(clientCtx) }()
	t.Cleanup(func() { cancelClient(); <-done })

	if err := client.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	waitForPeerState(t, nodeA.hub, nodeB.nodeID, true)
}

func initTestGitRepo(t *testing.T, dir string) {
	t.Helper()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init")
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("line1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "hello.txt")
	runGit("commit", "-m", "initial")
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("line1\nline2-changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func waitForPeerState(t *testing.T, hub *Hub, nodeID string, wantOnline bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		online := false
		for _, n := range hub.OnlineNodeIDs() {
			if n.NodeID == nodeID {
				online = true
				break
			}
		}
		if online == wantOnline {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for peer %q online=%t in hub", nodeID, wantOnline)
}

func TestBidirectionalSingleTunnelSymmetricRPCsAndReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	nodeA := newBidirTestNode(t, "node-a", "Node A", domain.NodeRoleHub)
	nodeB := newBidirTestNode(t, "node-b", "Node B", domain.NodeRoleNode)

	_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, "Node B", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite: %v", err)
	}
	_, cred, err := nodeA.authSvc.JoinPeer(ctx, token, "node-b", "Node B")
	if err != nil {
		t.Fatalf("JoinPeer: %v", err)
	}

	var (
		muA       sync.Mutex
		eventsA   []HubEvent
		muB       sync.Mutex
		eventsB   []HubEvent
		deltaASeq atomic.Int64
		deltaBSeq atomic.Int64
	)
	deltaACh := make(chan domain.ShellDelta, 32)
	deltaBCh := make(chan domain.ShellDelta, 32)
	snapACh := make(chan *time.Time, 8)
	snapBCh := make(chan *time.Time, 8)
	offlineACh := make(chan struct{}, 4)
	offlineBCh := make(chan struct{}, 4)

	t.Cleanup(nodeA.hub.SubscribeHubEvents(func(ev HubEvent) {
		muA.Lock()
		eventsA = append(eventsA, ev)
		muA.Unlock()
		switch ev.Type {
		case HubEventPeerOffline:
			if ev.NodeID == "node-b" {
				select {
				case offlineACh <- struct{}{}:
				default:
				}
			}
		case HubEventShellSnapshot:
			if ev.NodeID == "node-b" {
				select {
				case snapACh <- ev.ShellSnapshot.ServerTime:
				default:
				}
			}
		case HubEventShellDelta:
			if ev.NodeID == "node-b" && ev.ShellDelta != nil {
				deltaASeq.Store(ev.ShellDelta.Seq)
				select {
				case deltaACh <- *ev.ShellDelta:
				default:
				}
			}
		}
	}))
	t.Cleanup(nodeB.hub.SubscribeHubEvents(func(ev HubEvent) {
		muB.Lock()
		eventsB = append(eventsB, ev)
		muB.Unlock()
		switch ev.Type {
		case HubEventPeerOffline:
			if ev.NodeID == "node-a" {
				select {
				case offlineBCh <- struct{}{}:
				default:
				}
			}
		case HubEventShellSnapshot:
			if ev.NodeID == "node-a" {
				select {
				case snapBCh <- ev.ShellSnapshot.ServerTime:
				default:
				}
			}
		case HubEventShellDelta:
			if ev.NodeID == "node-a" && ev.ShellDelta != nil {
				deltaBSeq.Store(ev.ShellDelta.Seq)
				select {
				case deltaBCh <- *ev.ShellDelta:
				default:
				}
			}
		}
	}))

	clientCtx, cancelClient := context.WithCancel(ctx)
	client, err := NewClient(ClientConfig{
		HubURL:      nodeA.server.URL,
		Credential:  cred,
		Engine:      nodeB.engine,
		Hub:         nodeB.hub,
		BaseBackoff: 20 * time.Millisecond,
		MaxBackoff:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		_ = client.Run(clientCtx)
	}()
	t.Cleanup(func() {
		cancelClient()
		<-clientDone
	})

	if err := client.WaitConnected(ctx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}
	waitForPeerState(t, nodeA.hub, "node-b", true)
	waitForPeerState(t, nodeB.hub, "node-a", true)

	waitShellSnapshot := func(ch <-chan *time.Time, label string) {
		t.Helper()
		timeout := time.NewTimer(5 * time.Second)
		defer timeout.Stop()
		select {
		case stamp := <-ch:
			if stamp == nil || stamp.IsZero() {
				t.Errorf("missing shell snapshot time (%s)", label)
			}
		case <-timeout.C:
			t.Fatalf("timed out waiting for shell snapshot (%s)", label)
		}
	}
	waitShellSnapshot(snapACh, "node-b -> node-a initial")
	waitShellSnapshot(snapBCh, "node-a -> node-b initial")

	// Verify Node B sees Node A's real name and online state in Hub.ListPeerNodes.
	bPeers, err := nodeB.hub.ListPeerNodes(ctx)
	if err != nil {
		t.Fatalf("nodeB ListPeerNodes: %v", err)
	}
	if len(bPeers) != 1 || bPeers[0].NodeID != "node-a" || bPeers[0].Name != "Node A" || bPeers[0].State != domain.NodeStateOnline {
		t.Fatalf("unexpected nodeB peers: %+v", bPeers)
	}

	// 1. Node A -> Node B: create session, verify ShellDelta on A, submit input, observe live SessionEvents.
	createdOnB, err := nodeA.hub.CreateSession(ctx, "node-b", domain.CreateSessionCmd{
		Title:   "Session on B from A",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("A->B CreateSession: %v", err)
	}
	waitShellDeltaForSession := func(ch <-chan domain.ShellDelta, sessionID string) {
		t.Helper()
		timeout := time.NewTimer(5 * time.Second)
		defer timeout.Stop()
		for {
			select {
			case d := <-ch:
				for _, item := range d.Upserts {
					if item.ID == sessionID {
						return
					}
				}
			case <-timeout.C:
				t.Fatalf("timed out waiting for shell delta for session %q", sessionID)
			}
		}
	}
	waitShellDeltaForSession(deltaACh, createdOnB.Session.ID)

	// 2. Node B -> Node A (reverse over SAME single WebSocket):
	//    Create session on A, attach git repo, LocalDiff, ReadFile, binary SaveUpload, SubmitInput + live SessionEvents.
	createdOnA, err := nodeB.hub.CreateSession(ctx, "node-a", domain.CreateSessionCmd{
		Title:   "Session on A from B",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("B->A CreateSession: %v", err)
	}
	waitShellDeltaForSession(deltaBCh, createdOnA.Session.ID)

	repoDir := filepath.Join(t.TempDir(), "sample-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestGitRepo(t, repoDir)

	projRef, err := nodeB.hub.AttachProject(ctx, "node-a", createdOnA.Session.ID, repoDir)
	if err != nil {
		t.Fatalf("B->A AttachProject: %v", err)
	}
	diff, err := nodeB.hub.LocalDiff(ctx, "node-a", createdOnA.Session.ID, domain.DiffOpts{Project: projRef.Name})
	if err != nil {
		t.Fatalf("B->A LocalDiff: %v", err)
	}
	if len(diff.Files) == 0 {
		t.Fatalf("expected non-empty LocalDiff from A via reverse tunnel, got %+v", diff)
	}

	fileContent, err := nodeB.hub.ReadFile(ctx, "node-a", createdOnA.Session.ID, projRef.Name+"/hello.txt")
	if err != nil {
		t.Fatalf("B->A ReadFile: %v", err)
	}
	if !strings.Contains(fileContent.Content, "line2-changed") {
		t.Fatalf("unexpected ReadFile content from A: %q", fileContent.Content)
	}

	uploadBytes := []byte("binary-upload-payload-\x00\x01\x02-from-B-to-A")
	att, err := nodeB.hub.SaveUpload(ctx, "node-a", createdOnA.Session.ID, "note.bin", "application/octet-stream", bytes.NewReader(uploadBytes))
	if err != nil {
		t.Fatalf("B->A SaveUpload (binary frame): %v", err)
	}
	if att.ID == "" || att.SizeBytes != int64(len(uploadBytes)) {
		t.Fatalf("unexpected SaveUpload attachment: %+v", att)
	}

	// Subscribe to session on A from B (both standard SubscribeSession and paged StreamSessionHistory).
	subOnA, err := nodeB.hub.SubscribeSession(ctx, "node-a", createdOnA.Session.ID, "", 0)
	if err != nil {
		t.Fatalf("B->A SubscribeSession: %v", err)
	}
	defer subOnA.Close()
	if snap := subOnA.Initial().Snapshot; snap == nil || snap.ServerTime == nil || snap.ServerTime.IsZero() {
		t.Error("missing session snapshot time from node A")
	}

	if _, err := nodeB.hub.SubmitInput(ctx, "node-a", domain.SubmitInputCmd{
		CommandID: "cmd-b-to-a-1",
		SessionID: createdOnA.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "ping-from-b",
	}); err != nil {
		t.Fatalf("B->A SubmitInput: %v", err)
	}

	var gotAssistantReply bool
	replyTimeout := time.NewTimer(5 * time.Second)
	defer replyTimeout.Stop()
	for !gotAssistantReply {
		select {
		case ev, ok := <-subOnA.Events():
			if !ok {
				t.Fatalf("session subscription closed before assistant reply")
			}
			if ev.Kind == domain.StreamEventKindMessage {
				var msg domain.MessageEventPayload
				if json.Unmarshal(ev.PayloadJSON, &msg) == nil && msg.Text == "echo:ping-from-b" {
					gotAssistantReply = true
				}
			}
		case <-replyTimeout.C:
			t.Fatalf("timed out waiting for assistant reply event over reverse tunnel")
		}
	}

	// Verify paged history streaming B->A works too.
	var pagedCount int
	pagedSub, err := nodeB.hub.StreamSessionHistory(ctx, "node-a", createdOnA.Session.ID, "", 0, domain.SessionHistoryOpts{}, func(_ context.Context, page domain.SessionHistoryPage) error {
		pagedCount++
		if page.ServerTime == nil || page.ServerTime.IsZero() {
			t.Errorf("missing node time on history page %d (done=%v)", page.Index, page.Done)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("B->A StreamSessionHistory: %v", err)
	}
	pagedSub.Close()
	if pagedCount == 0 {
		t.Fatalf("expected at least 1 history page from A via reverse tunnel")
	}

	// 3. Connection drop -> both sides see offline -> reconnect -> both sides see online and resume live deltas without duplicates.
	for len(snapACh) > 0 {
		<-snapACh
	}
	for len(snapBCh) > 0 {
		<-snapBCh
	}
	client.DropConnection()

	select {
	case <-offlineACh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Node A to observe Node B offline")
	}
	select {
	case <-offlineBCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Node B to observe Node A offline")
	}

	// Wait for automatic reconnect on both sides.
	waitForPeerState(t, nodeA.hub, "node-b", true)
	waitForPeerState(t, nodeB.hub, "node-a", true)
	waitShellSnapshot(snapACh, "node-b -> node-a reconnect")
	waitShellSnapshot(snapBCh, "node-a -> node-b reconnect")

	// Drain any queued deltas from before reconnect.
	for len(deltaACh) > 0 {
		<-deltaACh
	}
	for len(deltaBCh) > 0 {
		<-deltaBCh
	}

	// Create fresh sessions on both sides after reconnect and verify live deltas resume with strictly unique sequences.
	afterOnA, err := nodeB.hub.CreateSession(ctx, "node-a", domain.CreateSessionCmd{
		Title:   "Post-reconnect A",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("post-reconnect B->A CreateSession: %v", err)
	}
	waitShellDeltaForSession(deltaBCh, afterOnA.Session.ID)

	afterOnB, err := nodeA.hub.CreateSession(ctx, "node-b", domain.CreateSessionCmd{
		Title:   "Post-reconnect B",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("post-reconnect A->B CreateSession: %v", err)
	}
	waitShellDeltaForSession(deltaACh, afterOnB.Session.ID)

	// Verify no duplicate shell delta sequence numbers were emitted on either side.
	checkNoDupSeqs := func(name string, events []HubEvent) {
		t.Helper()
		seen := make(map[int64]bool)
		for _, ev := range events {
			if ev.Type == HubEventShellDelta && ev.ShellDelta != nil {
				if seen[ev.ShellDelta.Seq] {
					t.Fatalf("%s received duplicate ShellDelta seq=%d", name, ev.ShellDelta.Seq)
				}
				seen[ev.ShellDelta.Seq] = true
			}
		}
	}
	muA.Lock()
	checkNoDupSeqs("nodeA", eventsA)
	muA.Unlock()
	muB.Lock()
	checkNoDupSeqs("nodeB", eventsB)
	muB.Unlock()
}

func TestBidirectionalSelfConnectionRejected(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Create a fake server that responds with a hello.ack carrying the same nodeId as the client.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_, _, err = conn.Read(r.Context())
		if err != nil {
			return
		}
		ackPayload, _ := marshalPayload(helloAckPayload{
			PeerID:        "same-node",
			HubNodeID:     "same-node",
			Bidirectional: true,
			NodeInfo:      &domain.NodeInfo{NodeID: "same-node", Name: "Self", Role: domain.NodeRoleHub, State: domain.NodeStateOnline},
		})
		raw, _ := json.Marshal(Envelope{Type: FrameHelloAck, Payload: ackPayload})
		_ = conn.Write(r.Context(), websocket.MessageText, raw)
		_, _, _ = conn.Read(r.Context())
	}))
	defer srv.Close()

	node := newBidirTestNode(t, "same-node", "Self", domain.NodeRoleLocal)
	client, err := NewClient(ClientConfig{
		HubURL:     srv.URL,
		Credential: "unused",
		Engine:     node.engine,
		Hub:        node.hub,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	err = client.connectAndServe(ctx)
	if !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest on self-connection, got: %v", err)
	}
	if online := node.hub.OnlineNodeIDs(); len(online) != 0 {
		t.Fatalf("self-connection must not register peer in hub: %+v", online)
	}
}
