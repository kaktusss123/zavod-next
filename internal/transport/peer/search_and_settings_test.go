package peer

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type peerOneShotDriver struct {
	name       string
	completeFn func(ctx context.Context, req domain.OneShotRequest) (string, error)
}

func (d *peerOneShotDriver) Name() string { return d.name }
func (d *peerOneShotDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{Harness: d.name, Availability: domain.HarnessReady}, nil
}
func (d *peerOneShotDriver) Start(
	context.Context,
	domain.LaunchSpec,
	func(domain.RuntimeLease) error,
	domain.DriverEventSink,
) (domain.DriverSession, error) {
	return nil, domain.ErrBadRequest
}
func (d *peerOneShotDriver) CompleteOnce(ctx context.Context, req domain.OneShotRequest) (string, error) {
	return d.completeFn(ctx, req)
}

func TestPeerSearchAndNodeSettingsAndLegacyRejection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	t.Run("proxies FTS5 search, versioned node settings, AutoRenameEnabled refresh, and title regeneration", func(t *testing.T) {
		oneShot := &peerOneShotDriver{
			name: "codex",
			completeFn: func(context.Context, domain.OneShotRequest) (string, error) {
				return "Peer regenerated title", nil
			},
		}
		nodeA := newBidirTestNode(t, "node-a", "Node A", domain.NodeRoleHub)
		nodeB := newBidirTestNode(t, "node-b", "Node B", domain.NodeRoleNode, oneShot)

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
		if err != nil || len(peers) != 1 || !peers[0].SupportsServerSearch || !peers[0].SupportsNodeSettings || peers[0].AutoRenameEnabled {
			t.Fatalf("ListPeerNodes = %+v (%v), want search+settings true and AutoRenameEnabled false", peers, err)
		}

		shell := make(chan []domain.SessionSummary, 4)
		unsubShell := nodeA.hub.SubscribeHubEvents(func(ev HubEvent) {
			if ev.NodeID != "node-b" {
				return
			}
			if ev.ShellSnapshot != nil {
				shell <- ev.ShellSnapshot.Items
			} else if ev.ShellDelta != nil {
				shell <- ev.ShellDelta.Upserts
			}
		})

		created, err := nodeA.hub.CreateSession(ctx, "node-b", domain.CreateSessionCmd{
			Title:   "PeerFtsNeedle session",
			Harness: "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}

		// Creation can force a shell resync. Wait for the live subscription
		// before triggering the ephemeral title events this test observes.
		for seen := false; !seen; {
			select {
			case rows := <-shell:
				seen = slices.ContainsFunc(rows, func(row domain.SessionSummary) bool { return row.ID == created.Session.ID })
			case <-ctx.Done():
				t.Fatal("peer shell did not publish the created session")
			}
		}
		unsubShell()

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
				ReadingFontSize:      16,
				NodeDisplayName:      "Build Box",
				NodeIcon:             "cpu",
				NodeColor:            "green",
				NotificationsEnabled: true,
				PermissionRules: map[string]domain.HarnessPermissionRules{
					"codex": {Allow: []string{"git status*"}, Deny: []string{"rm -rf*"}},
				},
				AutoRename: domain.AutoRenameSettings{
					Enabled:       true,
					Harness:       "codex",
					ModelID:       "gpt-5.4",
					ThinkingLevel: "low",
				},
				NewSessionDefaults: &domain.NewSessionDefaults{Harness: "codex", ModelID: "gpt-5.4"},
			},
		})
		if err != nil {
			t.Fatalf("UpdateNodeSettings: %v", err)
		}
		if updated.Version != 1 || updated.Settings.FeedColumnWidth != "wide" || !updated.Settings.NotificationsEnabled || !updated.Settings.AutoRename.IsConfigured() {
			t.Fatalf("updated = %+v, want version=1 wide notifications=true autoRename configured", updated)
		}

		// UpdateNodeSettings must have refreshed peer NodeInfo so AutoRenameEnabled and node identity propagate.
		peers, err = nodeA.hub.ListPeerNodes(ctx)
		if err != nil || len(peers) != 1 || !peers[0].AutoRenameEnabled ||
			peers[0].DisplayName != "Build Box" || peers[0].Icon != "cpu" || peers[0].Platform == "" ||
			peers[0].Color != "green" || peers[0].NewSessionDefaults == nil ||
			*peers[0].NewSessionDefaults != (domain.NewSessionDefaults{Harness: "codex", ModelID: "gpt-5.4"}) {
			t.Fatalf("ListPeerNodes after enable = %+v (%v), want AutoRenameEnabled=true DisplayName=Build Box Icon=cpu Color=green NewSessionDefaults=codex/gpt-5.4 Platform!=empty", peers, err)
		}

		// Append a user message on nodeB and regenerate the title over peer RPC.
		titleStates := make(chan domain.SessionTitleState, 8)
		unsubTitle := nodeA.hub.SubscribeHubEvents(func(ev HubEvent) {
			if ev.Type == HubEventSessionTitleState && ev.NodeID == "node-b" && ev.TitleState != nil {
				titleStates <- *ev.TitleState
			}
		})
		defer unsubTitle()

		rawMsg, _ := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage,
			Role: "user",
			Text: "Optimize peer RPC tunnel buffering",
		})
		if _, err := nodeB.store.AppendEvents(ctx, created.Session.ID, []domain.NewStreamEvent{{
			StreamID:    "root",
			TurnID:      "turn-1",
			Kind:        domain.StreamEventKindMessage,
			PayloadJSON: rawMsg,
		}}); err != nil {
			t.Fatalf("AppendEvents on nodeB: %v", err)
		}
		regen, err := nodeA.hub.RegenerateSessionTitle(ctx, "node-b", created.Session.ID)
		if err != nil {
			t.Fatalf("RegenerateSessionTitle: %v", err)
		}
		if regen.Title != "Peer regenerated title" {
			t.Fatalf("regen.Title = %q, want %q", regen.Title, "Peer regenerated title")
		}

		// Peer tunnel must have relayed title-generation start and stop states.
		var sawStart, sawStop bool
		deadline := time.After(3 * time.Second)
		for !sawStart || !sawStop {
			select {
			case st := <-titleStates:
				if st.SessionID != created.Session.ID {
					continue
				}
				if st.Generating {
					sawStart = true
				} else if sawStart {
					sawStop = true
				}
			case <-deadline:
				t.Fatalf("peer HubEventSessionTitleState incomplete: sawStart=%v sawStop=%v", sawStart, sawStop)
			}
		}

		// Disabling autoRename must refresh AutoRenameEnabled back to false.
		if _, err := nodeA.hub.UpdateNodeSettings(ctx, "node-b", domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 1,
			Settings: domain.NodeSettings{
				AutoRename: domain.AutoRenameSettings{Enabled: false, Harness: "codex", ModelID: "gpt-5.4"},
			},
		}); err != nil {
			t.Fatalf("UpdateNodeSettings(disable): %v", err)
		}
		peers, err = nodeA.hub.ListPeerNodes(ctx)
		if err != nil || len(peers) != 1 || peers[0].AutoRenameEnabled || peers[0].DisplayName != "" || peers[0].Icon != "" ||
			peers[0].Color != "" || peers[0].NewSessionDefaults != nil {
			t.Fatalf("ListPeerNodes after disable = %+v (%v), want AutoRenameEnabled=false and cleared identity", peers, err)
		}

		if _, err := nodeA.hub.UpdateNodeSettings(ctx, "node-b", domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings:        domain.NodeSettings{FeedColumnWidth: "narrow"},
		}); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("stale UpdateNodeSettings err = %v, want ErrConflict", err)
		}
	})

	t.Run("rejects search, node settings, and regenerate title on legacy peer without capability flags", func(t *testing.T) {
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
		if _, err := hub.RegenerateSessionTitle(ctx, "legacy-peer", "sess-1"); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("RegenerateSessionTitle(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
	})

	t.Run("propagates extended settings, storage stats, effective defaults, and workspace on NodeInfo", func(t *testing.T) {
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

		tr, fl := true, false
		idleMins, coldDays := 45, 7

		got, err := nodeA.hub.UpdateNodeSettings(ctx, "node-b", domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings: domain.NodeSettings{
				MCP: &domain.MCPSettings{
					AccessMode:       "read_only",
					SubagentWakeMode: "queue",
				},
				Workspace: &domain.WorkspaceSettings{
					ProjectRoots:      []string{"~/code"},
					CloneTargetDir:    "~/code",
					DefaultGitMode:    "worktree",
					SyncReposCheckout: &fl,
					SyncReposWorktree: &tr,
				},
				Runtime: &domain.NodeRuntimeSettings{
					HarnessIdleTimeoutMinutes: &idleMins,
					ShareCodexAppServer:       &tr,
					ColdArchiveAgeDays:        &coldDays,
				},
				Updates: &domain.NodeUpdateSettings{
					AutoCheck:          &fl,
					AutoResumeOnUpdate: &fl,
				},
			},
		})
		if err != nil {
			t.Fatalf("UpdateNodeSettings extended: %v", err)
		}
		if got.EffectiveDefaults == nil || got.StorageStats == nil || got.StorageStats.DBBytes <= 0 {
			t.Fatalf("missing read-only metadata on peer response: defaults=%+v stats=%+v", got.EffectiveDefaults, got.StorageStats)
		}
		if got.Settings.MCP == nil || got.Settings.MCP.AccessMode != "read_only" || got.Settings.MCP.SubagentWakeMode != "queue" {
			t.Fatalf("peer MCP = %+v", got.Settings.MCP)
		}
		if got.Settings.Runtime == nil || *got.Settings.Runtime.HarnessIdleTimeoutMinutes != 45 || *got.Settings.Runtime.ColdArchiveAgeDays != 7 {
			t.Fatalf("peer Runtime = %+v", got.Settings.Runtime)
		}
		if got.Settings.Updates == nil || *got.Settings.Updates.AutoCheck || *got.Settings.Updates.AutoResumeOnUpdate {
			t.Fatalf("peer Updates = %+v", got.Settings.Updates)
		}
		if nodeB.engine.MCPSessionAccessMode() != domain.MCPSessionAccessReadOnly {
			t.Fatalf("remote engine MCP access mode = %q, want read_only", nodeB.engine.MCPSessionAccessMode())
		}

		peers, err := nodeA.hub.ListPeerNodes(ctx)
		if err != nil || len(peers) != 1 || peers[0].Workspace == nil ||
			peers[0].Workspace.DefaultGitMode != "worktree" ||
			peers[0].Workspace.SyncReposWorktree == nil || !*peers[0].Workspace.SyncReposWorktree {
			t.Fatalf("ListPeerNodes workspace projection = %+v (err=%v)", peers, err)
		}
	})
}
