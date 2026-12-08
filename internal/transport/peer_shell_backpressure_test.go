package transport_test

import (
	"context"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

// Hold the first live shell consumer after the snapshot has been sent.
// The engine's broker still receives real committed updates.
type pausedShellEngine struct {
	domain.EngineService
	once    sync.Once
	started chan (<-chan domain.ShellDelta)
	release chan struct{}
}

func (e *pausedShellEngine) SubscribeShell(ctx context.Context) (domain.ShellSubscription, error) {
	sub, err := e.EngineService.SubscribeShell(ctx)
	if err != nil {
		return nil, err
	}
	e.once.Do(func() {
		sub = &pausedShellSubscription{ShellSubscription: sub, ctx: ctx, engine: e}
	})
	return sub, nil
}

type pausedShellSubscription struct {
	domain.ShellSubscription
	ctx    context.Context
	engine *pausedShellEngine
	once   sync.Once
}

func (s *pausedShellSubscription) Events() <-chan domain.ShellDelta {
	events := s.ShellSubscription.Events()
	s.once.Do(func() {
		s.engine.started <- events
		select {
		case <-s.engine.release:
		case <-s.ctx.Done():
		}
	})
	return events
}

func sessionEventTitles(frame api.WSServerFrame, subID string) []string {
	session, err := frame.AsSessionEventsFrame()
	if err != nil || session.SubId != subID {
		return nil
	}
	var titles []string
	for _, ev := range session.Events {
		payload, err := ev.Payload.AsSessionEventPayload()
		if err == nil && payload.Session != nil {
			titles = append(titles, payload.Session.Title)
		}
	}
	return titles
}

func TestPeerShellBackpressureRecoversOpenBrowserFeed(t *testing.T) {
	const nodeID, subID = "work-mac", "sub-shell-backpressure"
	hubNode := newTestNode(t, "home-vm", "Home VM", domain.NodeRoleHub)
	workNode := newTestNodeWithShellBuffer(t, nodeID, "Work Mac", domain.NodeRoleNode, 1)
	workEngine := &pausedShellEngine{
		EngineService: workNode.engine,
		started:       make(chan (<-chan domain.ShellDelta), 1),
		release:       make(chan struct{}),
	}

	hub, err := transport.NewServer(transport.Config{Engine: hubNode.engine, AuthStore: hubNode.store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Close() })
	server := httptest.NewServer(hub)
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	created, err := workNode.engine.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create", Harness: "codex", Title: "Original",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionID := created.Session.ID
	client, err := peer.NewClient(peer.ClientConfig{
		HubURL: server.URL, Credential: pairNodeViaHTTP(t, server.URL, nodeID, "Work Mac"),
		Engine: workEngine, BaseBackoff: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = client.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// No browser exists yet, so the first subscription is the tunnel's live
	// subscription rather than a snapshot requested by the browser.
	var buffered <-chan domain.ShellDelta
	select {
	case buffered = <-workEngine.started:
	case <-ctx.Done():
		t.Fatal("peer shell subscription never started")
	}
	browser := dialBrowserWS(t, server)
	var shellFrame, sessionFrame api.WSClientFrame
	_ = shellFrame.FromSubscribeShellFrame(api.SubscribeShellFrame{
		Type: api.SubscribeShellFrameTypeSubscribeShell, Cursors: map[string]api.NodeCursor{},
	})
	_ = sessionFrame.FromSubscribeSessionFrame(api.SubscribeSessionFrame{
		Type: api.SubscribeSessionFrameTypeSubscribeSession, SubId: subID, NodeId: nodeID, SessionId: sessionID,
	})
	writeWSClientFrame(t, browser, shellFrame)
	writeWSClientFrame(t, browser, sessionFrame)

	var initialShell, initialSession bool
	for !initialShell || !initialSession {
		kind, frame, err := readWSServerFrame(ctx, browser)
		if err != nil {
			t.Fatalf("read initial frames (shell=%t session=%t): %v", initialShell, initialSession, err)
		}
		switch kind {
		case "shell.snapshot":
			shell, _ := frame.AsShellSnapshotFrame()
			initialShell = initialShell || shell.NodeId == nodeID && len(shell.Items) == 1 && shell.Items[0].Title == "Original"
		case "session.snapshot":
			session, _ := frame.AsSessionSnapshotFrame()
			initialSession = initialSession || session.SubId == subID && session.State.Session.Title == "Original"
		}
	}

	patch := func(title string) {
		t.Helper()
		if _, err := workNode.engine.PatchSession(ctx, domain.PatchSessionCmd{SessionID: sessionID, Title: &title}); err != nil {
			t.Fatalf("patch session to %q: %v", title, err)
		}
	}
	patch("Buffered")
	if len(buffered) != 1 {
		t.Fatalf("peer shell buffer contains %d updates, want 1", len(buffered))
	}
	patch("Missed during overflow")
	fresh, err := hub.PeerHub.FetchShellSnapshot(ctx, nodeID)
	if err != nil || len(fresh.Items) != 1 || fresh.Items[0].Title != "Missed during overflow" {
		t.Fatalf("snapshot RPC on the still-connected peer: items=%+v err=%v", fresh.Items, err)
	}
	recoveredSnapshot := make(chan struct{})
	var recoveredOnce sync.Once
	unsubHub := hub.PeerHub.SubscribeHubEvents(func(ev peer.HubEvent) {
		if ev.Type != peer.HubEventShellSnapshot || ev.NodeID != nodeID || ev.ShellSnapshot == nil {
			return
		}
		if ev.NodeEpoch != fresh.NodeEpoch || ev.ShellSnapshot.Seq != fresh.Seq {
			return
		}
		if len(ev.ShellSnapshot.Items) == 1 && ev.ShellSnapshot.Items[0].Title == "Missed during overflow" {
			recoveredOnce.Do(func() { close(recoveredSnapshot) })
		}
	})
	defer unsubHub()
	close(workEngine.release)

	var recoveredShell bool
	var recoveredTitles []string
	for !recoveredShell || len(recoveredTitles) < 2 {
		kind, frame, err := readWSServerFrame(ctx, browser)
		if err != nil {
			t.Fatalf("read recovery (shell=%t titles=%q): %v", recoveredShell, recoveredTitles, err)
		}
		switch kind {
		case "node.status":
			node, _ := frame.AsNodeStatusFrame()
			if node.NodeId == nodeID && node.State == api.NodeStateOffline {
				t.Fatalf("unexpected offline node.status for %q during shell resync", nodeID)
			}
		case "shell.snapshot":
			shell, _ := frame.AsShellSnapshotFrame()
			recoveredShell = recoveredShell || shell.NodeId == nodeID && len(shell.Items) == 1 && shell.Items[0].Title == "Missed during overflow"
		case "session.snapshot":
			session, _ := frame.AsSessionSnapshotFrame()
			if session.SubId == subID {
				t.Fatalf("unexpected session.snapshot reset for %q during shell resync", subID)
			}
		case "session.events":
			recoveredTitles = append(recoveredTitles, sessionEventTitles(frame, subID)...)
		}
	}
	if len(recoveredTitles) != 2 || recoveredTitles[0] != "Buffered" || recoveredTitles[1] != "Missed during overflow" {
		t.Fatalf("session.events titles during shell resync = %q, want [\"Buffered\" \"Missed during overflow\"]", recoveredTitles)
	}

	// Wait for the tunnel's own recovered shell.snapshot before patching again;
	// the browser may have observed an earlier snapshot RPC while the overflowed
	// tunnel subscription was still restarting.
	select {
	case <-recoveredSnapshot:
	case <-ctx.Done():
		t.Fatalf("tunnel shell snapshot recovery not observed (epoch=%q seq=%d): %v", fresh.NodeEpoch, fresh.Seq, ctx.Err())
	}

	// Shell feed resumed on the same tunnel while the session subscription stayed live.
	patch("Live after recovery")
	var liveShell bool
	var liveTitles []string
	for !liveShell || len(liveTitles) == 0 {
		kind, frame, err := readWSServerFrame(ctx, browser)
		if err != nil {
			t.Fatalf("read live updates (shell=%t titles=%q): %v", liveShell, liveTitles, err)
		}
		switch kind {
		case "node.status":
			node, _ := frame.AsNodeStatusFrame()
			if node.NodeId == nodeID && node.State == api.NodeStateOffline {
				t.Fatalf("unexpected offline node.status for %q after shell resync", nodeID)
			}
		case "session.snapshot":
			session, _ := frame.AsSessionSnapshotFrame()
			if session.SubId == subID {
				t.Fatalf("unexpected session.snapshot reset for %q after shell resync", subID)
			}
		case "shell.delta":
			shell, _ := frame.AsShellDeltaFrame()
			liveShell = liveShell || shell.NodeId == nodeID && len(shell.Upserts) == 1 && shell.Upserts[0].Title == "Live after recovery"
		case "session.events":
			liveTitles = append(liveTitles, sessionEventTitles(frame, subID)...)
		}
	}
	if len(liveTitles) != 1 || liveTitles[0] != "Live after recovery" {
		t.Fatalf("live session.events titles after shell resync = %q, want [\"Live after recovery\"]", liveTitles)
	}
}
