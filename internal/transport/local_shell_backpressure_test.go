package transport_test

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport"
)

func TestLocalShellBackpressureRecoversOpenBrowserFeed(t *testing.T) {
	const nodeID = "home-vm"
	node := newTestNodeWithShellBuffer(t, nodeID, "Home VM", domain.NodeRoleHub, 1)
	eng := &pausedShellEngine{
		EngineService: node.engine,
		started:       make(chan (<-chan domain.ShellDelta), 1),
		release:       make(chan struct{}),
	}
	hub, err := transport.NewServer(transport.Config{Engine: eng, AuthStore: node.store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Close() })
	server := httptest.NewServer(hub)
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	created, err := node.engine.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create", Harness: "codex", Title: "Original",
	})
	if err != nil {
		t.Fatal(err)
	}

	browser := dialBrowserWS(t, server)
	var subscribe api.WSClientFrame
	_ = subscribe.FromSubscribeShellFrame(api.SubscribeShellFrame{Type: api.SubscribeShellFrameTypeSubscribeShell})
	writeWSClientFrame(t, browser, subscribe)

	read := func(want string) api.WSServerFrame {
		t.Helper()
		for {
			kind, frame, err := readWSServerFrame(ctx, browser)
			if err != nil {
				t.Fatalf("read %s: %v", want, err)
			}
			if kind == want {
				return frame
			}
		}
	}
	readSnapshot := func(title string) api.ShellSnapshotFrame {
		t.Helper()
		snapshot, err := read("shell.snapshot").AsShellSnapshotFrame()
		if err != nil || snapshot.NodeId != nodeID || len(snapshot.Items) != 1 ||
			snapshot.Items[0].Id != created.Session.ID || snapshot.Items[0].Title != title {
			t.Fatalf("shell snapshot for title %q: %+v, %v", title, snapshot, err)
		}
		return snapshot
	}
	initial := readSnapshot("Original")
	var buffered <-chan domain.ShellDelta
	select {
	case buffered = <-eng.started:
	case <-ctx.Done():
		t.Fatal("local shell subscription never started")
	}
	patch := func(title string) {
		t.Helper()
		if _, err := node.engine.PatchSession(ctx, domain.PatchSessionCmd{SessionID: created.Session.ID, Title: &title}); err != nil {
			t.Fatalf("patch session to %q: %v", title, err)
		}
	}
	patch("Buffered")
	if len(buffered) != 1 {
		t.Fatalf("local shell buffer contains %d updates, want 1", len(buffered))
	}
	patch("Missed during overflow")
	close(eng.release)

	recovered := readSnapshot("Missed during overflow")
	if recovered.NodeEpoch != initial.NodeEpoch || recovered.Seq <= initial.Seq {
		t.Fatalf("recovered shell cursor: (%q, %d), initial: (%q, %d)",
			recovered.NodeEpoch, recovered.Seq, initial.NodeEpoch, initial.Seq)
	}
	patch("Live after recovery")
	delta, err := read("shell.delta").AsShellDeltaFrame()
	if err != nil || delta.NodeId != nodeID || delta.NodeEpoch != recovered.NodeEpoch ||
		delta.Seq <= recovered.Seq || len(delta.Upserts) != 1 ||
		delta.Upserts[0].Id != created.Session.ID || delta.Upserts[0].Title != "Live after recovery" {
		t.Fatalf("live shell delta after recovery: %+v, %v", delta, err)
	}
}
