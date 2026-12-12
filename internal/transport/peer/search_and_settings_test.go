package peer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestPeerSearchAndNodeSettingsAndLegacyRejection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	t.Run("proxies FTS5 search and versioned node settings across capable peer tunnel", func(t *testing.T) {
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
		if err != nil || len(peers) != 1 || !peers[0].SupportsServerSearch || !peers[0].SupportsNodeSettings {
			t.Fatalf("ListPeerNodes = %+v (%v), want search+settings flags true", peers, err)
		}

		created, err := nodeA.hub.CreateSession(ctx, "node-b", domain.CreateSessionCmd{
			Title:   "PeerFtsNeedle session",
			Harness: "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}

		searchRes, err := nodeA.hub.SearchSessions(ctx, "node-b", "PeerFtsNeedle", 10, true)
		if err != nil {
			t.Fatalf("SearchSessions: %v", err)
		}
		if len(searchRes.Hits) != 1 || searchRes.Hits[0].SessionID != created.Session.ID || searchRes.Hits[0].NodeID != "node-b" {
			t.Fatalf("SearchSessions hits = %+v, want session %s on node-b", searchRes.Hits, created.Session.ID)
		}

		initial, err := nodeA.hub.GetNodeSettings(ctx, "node-b")
		if err != nil {
			t.Fatalf("GetNodeSettings: %v", err)
		}
		if initial.Version != 0 {
			t.Fatalf("initial.Version = %d, want 0", initial.Version)
		}

		updated, err := nodeA.hub.UpdateNodeSettings(ctx, "node-b", domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings: domain.NodeSettings{
				FeedColumnWidth:      "wide",
				NotificationsEnabled: true,
				PermissionRules: map[string]domain.HarnessPermissionRules{
					"codex": {Allow: []string{"git status*"}, Deny: []string{"rm -rf*"}},
				},
			},
		})
		if err != nil {
			t.Fatalf("UpdateNodeSettings: %v", err)
		}
		if updated.Version != 1 || updated.Settings.FeedColumnWidth != "wide" || !updated.Settings.NotificationsEnabled {
			t.Fatalf("updated = %+v, want version=1 wide notifications=true", updated)
		}

		if _, err := nodeA.hub.UpdateNodeSettings(ctx, "node-b", domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings:        domain.NodeSettings{FeedColumnWidth: "narrow"},
		}); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("stale UpdateNodeSettings err = %v, want ErrConflict", err)
		}
	})

	t.Run("rejects search and node settings on legacy peer without capability flags", func(t *testing.T) {
		hub, _ := dialRawPeerWithOpts(t, ctx, "legacy-peer", rawPeerOpts{
			nodeInfo: domain.NodeInfo{
				SupportsFirstSendRecovery: true,
				SupportsServerSearch:      false,
				SupportsNodeSettings:      false,
			},
		})
		if _, err := hub.SearchSessions(ctx, "legacy-peer", "needle", 10, true); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("SearchSessions(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
		if _, err := hub.GetNodeSettings(ctx, "legacy-peer"); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("GetNodeSettings(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
		if _, err := hub.UpdateNodeSettings(ctx, "legacy-peer", domain.UpdateNodeSettingsRequest{}); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("UpdateNodeSettings(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
	})
}
