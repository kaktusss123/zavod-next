package peer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestPeerProjectDiscoveryAndLegacyRejection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	t.Run("proxies project catalog and directory listing across capable peer tunnel", func(t *testing.T) {
		nodeA := newBidirTestNode(t, "node-a", "Node A", domain.NodeRoleHub)
		nodeB := newBidirTestNode(t, "node-b", "Node B", domain.NodeRoleNode)

		_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, "Node B", 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		_, cred, err := nodeA.authSvc.JoinPeer(ctx, token, "node-b", "Node B")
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
		waitForPeerState(t, nodeA.hub, "node-b", true)

		peers, err := nodeA.hub.ListPeerNodes(ctx)
		if err != nil || len(peers) != 1 || !peers[0].SupportsProjectDiscovery {
			t.Fatalf("ListPeerNodes = %+v (%v), want SupportsProjectDiscovery=true", peers, err)
		}

		base := t.TempDir()
		proj := filepath.Join(base, "demo-repo")
		if err := os.MkdirAll(filepath.Join(proj, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := nodeA.hub.CreateSession(ctx, "node-b", domain.CreateSessionCmd{
			Title: "Seed recent", Harness: "codex", ProjectPaths: []string{proj},
		}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}

		catalog, err := nodeA.hub.GetProjectCatalog(ctx, "node-b")
		if err != nil {
			t.Fatalf("GetProjectCatalog: %v", err)
		}
		resolvedProj, _ := filepath.EvalSymlinks(proj)
		if len(catalog.Recent) == 0 || catalog.Recent[0].Path != filepath.Clean(resolvedProj) || catalog.Recent[0].Kind != domain.ProjectKindRepo {
			t.Fatalf("catalog.Recent = %+v, want %q", catalog.Recent, resolvedProj)
		}

		listing, err := nodeA.hub.ListDirectories(ctx, "node-b", base, false)
		if err != nil {
			t.Fatalf("ListDirectories: %v", err)
		}
		if len(listing.Entries) != 1 || listing.Entries[0].Name != "demo-repo" || listing.Entries[0].Kind != domain.ProjectKindRepo {
			t.Fatalf("listing.Entries = %+v, want demo-repo", listing.Entries)
		}
	})

	t.Run("rejects project discovery calls on legacy peer without capability flag", func(t *testing.T) {
		hub, _ := dialRawPeerWithOpts(t, ctx, "legacy-peer", rawPeerOpts{
			nodeInfo: domain.NodeInfo{
				SupportsFirstSendRecovery: true,
				SupportsProjectDiscovery:  false,
			},
		})
		if _, err := hub.GetProjectCatalog(ctx, "legacy-peer"); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("GetProjectCatalog(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
		if _, err := hub.ListDirectories(ctx, "legacy-peer", "/", false); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("ListDirectories(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
		if _, err := hub.CloneProject(ctx, "legacy-peer", domain.CloneProjectRequest{URL: "https://github.com/org/repo.git"}); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("CloneProject(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
		if _, err := hub.StartProjectClone(ctx, "legacy-peer", domain.CloneProjectRequest{URL: "https://github.com/org/repo.git"}); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("StartProjectClone(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
		if _, err := hub.ListProjectClones(ctx, "legacy-peer"); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("ListProjectClones(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
		if _, err := hub.CancelProjectClone(ctx, "legacy-peer", "job-1"); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("CancelProjectClone(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
	})
}

func TestPeerProjectCloneJobsPushAndRemoteCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	nodeA := newBidirTestNode(t, "node-a", "Node A", domain.NodeRoleHub)
	nodeB := newBidirTestNode(t, "node-b", "Node B", domain.NodeRoleNode)

	_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, "Node B", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, cred, err := nodeA.authSvc.JoinPeer(ctx, token, "node-b", "Node B")
	if err != nil {
		t.Fatal(err)
	}

	evCh := make(chan HubEvent, 32)
	unsub := nodeA.hub.SubscribeHubEvents(func(ev HubEvent) {
		if ev.Type == HubEventNodeProjectClones {
			evCh <- ev
		}
	})
	defer unsub()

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
	waitForPeerState(t, nodeA.hub, "node-b", true)

	peers, err := nodeA.hub.ListPeerNodes(ctx)
	if err != nil || len(peers) != 1 || !peers[0].SupportsProjectCloneJobs {
		t.Fatalf("ListPeerNodes = %+v (%v), want SupportsProjectCloneJobs=true", peers, err)
	}

	// Start a clone against an unroutable localhost port that fails or stays running long enough to observe push;
	// use a real local bare repo served over HTTP for deterministic completion + remote dismiss!
	targetDir := t.TempDir()
	// Verify ListProjectClones works initially.
	initial, err := nodeA.hub.ListProjectClones(ctx, "node-b")
	if err != nil || len(initial) != 0 {
		t.Fatalf("initial ListProjectClones = %+v (%v), want empty", initial, err)
	}

	// Trigger a fast clone failure (unreachable local port) and observe live HubEventNodeProjectClones pushed across tunnel!
	started, err := nodeA.hub.StartProjectClone(ctx, "node-b", domain.CloneProjectRequest{
		URL:        "http://127.0.0.1:1/nonexistent.git",
		TargetDir:  targetDir,
		FolderName: "probe-repo",
	})
	if err != nil {
		t.Fatalf("StartProjectClone: %v", err)
	}
	if started.ID == "" {
		t.Fatal("expected non-empty job ID")
	}

	var sawFailed bool
	waitDeadline := time.After(10 * time.Second)
	for !sawFailed {
		select {
		case ev := <-evCh:
			if ev.NodeID != "node-b" {
				continue
			}
			for _, job := range ev.ProjectClones {
				if job.ID == started.ID && job.State == domain.ProjectCloneStateFailed {
					sawFailed = true
				}
			}
		case <-waitDeadline:
			t.Fatal("timed out waiting for HubEventNodeProjectClones from peer")
		}
	}

	// Dismissing the remote job via CancelProjectClone pushes empty list over the tunnel.
	if _, err := nodeA.hub.CancelProjectClone(ctx, "node-b", started.ID); err != nil {
		t.Fatalf("CancelProjectClone: %v", err)
	}
	after, err := nodeA.hub.ListProjectClones(ctx, "node-b")
	if err != nil || len(after) != 0 {
		t.Fatalf("ListProjectClones after dismiss = %+v (%v), want empty", after, err)
	}
}
