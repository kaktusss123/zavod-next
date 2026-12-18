package peer

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestOutboundManagerConnectReloadOfflineAndDisconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	nodeA := newBidirTestNode(t, "node-a", "Hub Alpha", domain.NodeRoleHub)
	nodeB := newBidirTestNode(t, "node-b", "Laptop Beta", domain.NodeRoleLocal)

	_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, "Laptop Beta", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite: %v", err)
	}

	mgr1, err := NewOutboundManager(OutboundManagerConfig{
		DataDir:     nodeB.dataDir,
		Engine:      nodeB.engine,
		Hub:         nodeB.hub,
		BaseBackoff: 20 * time.Millisecond,
		MaxBackoff:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewOutboundManager: %v", err)
	}
	nodeB.hub.SetOutboundLister(mgr1.ListOfflineNodeInfos)
	if err := mgr1.Start(ctx); err != nil {
		t.Fatalf("mgr1.Start: %v", err)
	}

	// Validation errors (scheme, empty token, userinfo, query, fragment).
	for _, badURL := range []string{
		"ftp://bad-scheme",
		"http://user:pass@127.0.0.1:7420",
		"http://127.0.0.1:7420?foo=bar",
		"http://127.0.0.1:7420#frag",
	} {
		if _, err := mgr1.Connect(ctx, badURL, "tok", ""); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("expected ErrBadRequest for %q, got %v", badURL, err)
		}
	}
	if _, err := mgr1.Connect(ctx, nodeA.server.URL, "", ""); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for empty token, got %v", err)
	}

	// Self-connection rejected cleanly.
	_, selfToken, err := nodeB.authSvc.CreatePeerInvite(ctx, "Self", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite self: %v", err)
	}
	if _, err := mgr1.Connect(ctx, nodeB.server.URL, selfToken, ""); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest on self-connect, got %v", err)
	}

	// Hot Connect to Node A.
	status, err := mgr1.Connect(ctx, nodeA.server.URL, token, "")
	if err != nil {
		t.Fatalf("Connect to nodeA: %v", err)
	}
	if status.ID == "" || !status.Online || status.HubNodeID != "node-a" || status.Name != "Hub Alpha" || status.LastError != "" {
		t.Fatalf("unexpected Connect status: %+v", status)
	}

	waitForPeerState(t, nodeA.hub, "node-b", true)
	waitForPeerState(t, nodeB.hub, "node-a", true)

	// Verify List() and peers.json file permissions & schema (including remote hub name, not local name).
	listed := mgr1.List()
	if len(listed) != 1 || listed[0].ID == "" || listed[0].HubNodeID != "node-a" || listed[0].Name != "Hub Alpha" || !listed[0].Online {
		t.Fatalf("unexpected mgr1.List(): %+v", listed)
	}

	peersPath := filepath.Join(nodeB.dataDir, outboundPeersFile)
	stat, err := os.Stat(peersPath)
	if err != nil {
		t.Fatalf("stat peers.json: %v", err)
	}
	if perm := stat.Mode().Perm(); perm != 0o600 {
		t.Fatalf("peers.json perm = %#o, want 0600", perm)
	}
	rawPeers, err := os.ReadFile(peersPath)
	if err != nil {
		t.Fatalf("read peers.json: %v", err)
	}
	var parsed outboundPeersFileData
	if err := json.Unmarshal(rawPeers, &parsed); err != nil || len(parsed.Peers) != 1 || parsed.Peers[0].ID == "" || parsed.Peers[0].HubNodeID != "node-a" || parsed.Peers[0].Name != "Hub Alpha" {
		t.Fatalf("unexpected peers.json content: %s (%v)", string(rawPeers), err)
	}

	// Verify ListPeerNodes on B has no duplicates while online.
	bNodes, err := nodeB.hub.ListPeerNodes(ctx)
	if err != nil {
		t.Fatalf("ListPeerNodes online: %v", err)
	}
	if len(bNodes) != 1 || bNodes[0].NodeID != "node-a" || bNodes[0].State != domain.NodeStateOnline {
		t.Fatalf("unexpected nodeB ListPeerNodes online: %+v", bNodes)
	}

	// Simulate restart: close mgr1, create fresh Hub + OutboundManager on same dataDir.
	if err := mgr1.Close(); err != nil {
		t.Fatalf("mgr1.Close: %v", err)
	}
	waitForPeerState(t, nodeA.hub, "node-b", false)

	hubB2 := NewHub(HubConfig{Engine: nodeB.engine, PingInterval: 500 * time.Millisecond})
	t.Cleanup(func() { _ = hubB2.Close() })
	mgr2, err := NewOutboundManager(OutboundManagerConfig{
		DataDir:     nodeB.dataDir,
		Engine:      nodeB.engine,
		Hub:         hubB2,
		BaseBackoff: 20 * time.Millisecond,
		MaxBackoff:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewOutboundManager #2: %v", err)
	}
	t.Cleanup(func() { _ = mgr2.Close() })
	hubB2.SetOutboundLister(mgr2.ListOfflineNodeInfos)

	if err := mgr2.Start(ctx); err != nil {
		t.Fatalf("mgr2.Start: %v", err)
	}
	waitForPeerState(t, hubB2, "node-a", true)
	waitForPeerState(t, nodeA.hub, "node-b", true)

	// Stop Node A -> Node B must still list Node A as offline via OutboundLister (no duplicates).
	nodeA.server.Close()
	_ = nodeA.hub.Close()
	waitForPeerState(t, hubB2, "node-a", false)

	offlineNodes, err := hubB2.ListPeerNodes(ctx)
	if err != nil {
		t.Fatalf("ListPeerNodes offline: %v", err)
	}
	if len(offlineNodes) != 1 || offlineNodes[0].NodeID != "node-a" || offlineNodes[0].State != domain.NodeStateOffline || offlineNodes[0].Name != "Hub Alpha" {
		t.Fatalf("expected offline node-a in ListPeerNodes, got: %+v", offlineNodes)
	}
	directOffline := mgr2.ListOfflineNodeInfos()
	if len(directOffline) != 1 ||
		!directOffline[0].SupportsCommandIntake ||
		!directOffline[0].SupportsFirstSendRecovery ||
		!directOffline[0].SupportsGuardedDelivery ||
		!directOffline[0].SupportsGuardedResume ||
		!directOffline[0].SupportsProjectDiscovery ||
		!directOffline[0].SupportsServerSnooze ||
		!directOffline[0].SupportsServerSearch ||
		!directOffline[0].SupportsNodeSettings ||
		!directOffline[0].SupportsSessionTask {
		t.Fatalf("ListOfflineNodeInfos dropped remote capability flags: %+v", directOffline)
	}

	// Restart OutboundManager while Node A is OFFLINE (before any WS handshake):
	// List() and ListOfflineNodeInfos() must still report the remote hub's name ("Hub Alpha"),
	// NEVER the local node's name ("Laptop Beta").
	if err := mgr2.Close(); err != nil {
		t.Fatalf("mgr2.Close: %v", err)
	}
	hubB3 := NewHub(HubConfig{Engine: nodeB.engine, PingInterval: 500 * time.Millisecond})
	t.Cleanup(func() { _ = hubB3.Close() })
	mgr3, err := NewOutboundManager(OutboundManagerConfig{
		DataDir:     nodeB.dataDir,
		Engine:      nodeB.engine,
		Hub:         hubB3,
		BaseBackoff: 50 * time.Millisecond,
		MaxBackoff:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewOutboundManager #3: %v", err)
	}
	t.Cleanup(func() { _ = mgr3.Close() })
	hubB3.SetOutboundLister(mgr3.ListOfflineNodeInfos)
	if err := mgr3.Start(ctx); err != nil {
		t.Fatalf("mgr3.Start: %v", err)
	}
	offlineList := mgr3.List()
	if len(offlineList) != 1 || offlineList[0].Name != "Hub Alpha" || offlineList[0].Online {
		t.Fatalf("expected offline restart List() name=Hub Alpha, got %+v", offlineList)
	}
	offlineInfos := mgr3.ListOfflineNodeInfos()
	if len(offlineInfos) != 1 || offlineInfos[0].NodeID != "node-a" || offlineInfos[0].Name != "Hub Alpha" {
		t.Fatalf("expected offline restart ListOfflineNodeInfos() name=Hub Alpha, got %+v", offlineInfos)
	}

	// Disconnect removes the peer from manager, hub, and peers.json.
	if err := mgr3.Disconnect(ctx, offlineList[0].ID); err != nil {
		t.Fatalf("Disconnect node-a: %v", err)
	}
	if got := mgr3.List(); len(got) != 0 {
		t.Fatalf("expected empty List after Disconnect, got %+v", got)
	}
	if got, err := hubB3.ListPeerNodes(ctx); err != nil || len(got) != 0 {
		t.Fatalf("expected empty ListPeerNodes after Disconnect, got %+v (%v)", got, err)
	}
	if err := mgr3.Disconnect(ctx, offlineList[0].ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("second Disconnect expected ErrNotFound, got %v", err)
	}
}

func TestOutboundManagerLegacyPeerJSONMigrationAndRemoval(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	nodeA := newBidirTestNode(t, "legacy-hub", "Legacy Hub", domain.NodeRoleHub)
	nodeB := newBidirTestNode(t, "legacy-node", "Legacy Node", domain.NodeRoleNode)

	_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, "Legacy Node", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite: %v", err)
	}
	peerRec, cred, err := nodeA.authSvc.JoinPeer(ctx, token, "legacy-node", "Legacy Node")
	if err != nil {
		t.Fatalf("JoinPeer: %v", err)
	}

	// Write legacy peer.json (no peers.json).
	legacyRaw, _ := json.Marshal(OutboundPeerConfig{
		PeerID:     peerRec.PeerID,
		HubNodeID:  "legacy-hub",
		HubURL:     nodeA.server.URL,
		Name:       "Legacy Hub",
		Credential: cred,
	})
	legacyPath := filepath.Join(nodeB.dataDir, legacyPeerConfigFile)
	if err := os.WriteFile(legacyPath, legacyRaw, 0o600); err != nil {
		t.Fatalf("write legacy peer.json: %v", err)
	}

	mgr, err := NewOutboundManager(OutboundManagerConfig{
		DataDir:     nodeB.dataDir,
		Engine:      nodeB.engine,
		Hub:         nodeB.hub,
		BaseBackoff: 20 * time.Millisecond,
		MaxBackoff:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewOutboundManager: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	nodeB.hub.SetOutboundLister(mgr.ListOfflineNodeInfos)

	if err := mgr.Start(ctx); err != nil {
		t.Fatalf("mgr.Start: %v", err)
	}

	waitForPeerState(t, nodeA.hub, "legacy-node", true)
	waitForPeerState(t, nodeB.hub, "legacy-hub", true)

	// Disconnect must NOT match local PeerID ("legacy-node").
	if err := mgr.Disconnect(ctx, peerRec.PeerID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Disconnect by local peerId expected ErrNotFound, got %v", err)
	}

	listed := mgr.List()
	if len(listed) != 1 || listed[0].ID == "" {
		t.Fatalf("expected 1 outbound peer with stable ID, got %+v", listed)
	}
	if err := mgr.Disconnect(ctx, listed[0].ID); err != nil {
		t.Fatalf("Disconnect by outbound entry ID: %v", err)
	}
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("expected legacy peer.json to be removed after Disconnect, stat err=%v", err)
	}
}

func TestOutboundManagerMultiPeerIdentityAndCLIOverrideDisconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	hub1 := newBidirTestNode(t, "hub-1", "Hub One", domain.NodeRoleHub)
	hub2 := newBidirTestNode(t, "hub-2", "Hub Two", domain.NodeRoleHub)
	nodeB := newBidirTestNode(t, "node-b", "Laptop B", domain.NodeRoleLocal)

	// Legacy peer.json for hub1 should NOT be deleted when disconnecting hub2 (even though PeerID is "node-b" for both).
	legacyPath := filepath.Join(nodeB.dataDir, legacyPeerConfigFile)
	legacyRaw, _ := json.Marshal(OutboundPeerConfig{
		PeerID:     "node-b",
		HubNodeID:  "hub-1",
		HubURL:     hub1.server.URL,
		Name:       "Hub One",
		Credential: "legacy-cred",
	})
	if err := os.WriteFile(legacyPath, legacyRaw, 0o600); err != nil {
		t.Fatalf("write legacy peer.json: %v", err)
	}

	mgr, err := NewOutboundManager(OutboundManagerConfig{
		DataDir: nodeB.dataDir,
		Engine:  nodeB.engine,
		Hub:     nodeB.hub,
		CLIOverride: &OutboundPeerConfig{
			HubURL:     "http://127.0.0.1:1",
			Credential: "cli-override-cred",
		},
		BaseBackoff: 50 * time.Millisecond,
		MaxBackoff:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewOutboundManager: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if err := mgr.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Connect to hub2; both hub1 and hub2 share local PeerID "node-b".
	_, tok2, err := hub2.authSvc.CreatePeerInvite(ctx, "Laptop B", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite hub2: %v", err)
	}
	st2, err := mgr.Connect(ctx, hub2.server.URL, tok2, "")
	if err != nil {
		t.Fatalf("Connect hub2: %v", err)
	}

	listed := mgr.List()
	if len(listed) != 3 {
		t.Fatalf("expected 3 outbound entries (legacy hub1, cli override, hub2), got %+v", listed)
	}
	// All IDs must be non-empty and unique.
	seen := make(map[string]bool)
	var cliID string
	for _, s := range listed {
		if s.ID == "" {
			t.Fatalf("outbound entry missing ID: %+v", s)
		}
		if seen[s.ID] {
			t.Fatalf("duplicate outbound ID %q in %+v", s.ID, listed)
		}
		seen[s.ID] = true
		if s.HubURL == "http://127.0.0.1:1" {
			cliID = s.ID
		}
	}

	// Disconnect CLI override by its generated ID (even with empty hubNodeId and peerId).
	if err := mgr.Disconnect(ctx, cliID); err != nil {
		t.Fatalf("Disconnect CLI override by ID: %v", err)
	}

	// Disconnect hub2 by its ID; legacy peer.json for hub1 MUST remain untouched!
	if err := mgr.Disconnect(ctx, st2.ID); err != nil {
		t.Fatalf("Disconnect hub2: %v", err)
	}
	if _, err := os.Stat(legacyPath); err != nil {
		t.Fatalf("legacy peer.json for hub1 must not be removed when disconnecting hub2: %v", err)
	}
	remaining := mgr.List()
	if len(remaining) != 1 || remaining[0].HubNodeID != "hub-1" {
		t.Fatalf("expected only hub-1 remaining, got %+v", remaining)
	}
}

func TestOutboundManagerCLIOverridePreservesPersistedCredential(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	hub2 := newBidirTestNode(t, "hub-2", "Hub Two", domain.NodeRoleHub)
	nodeB := newBidirTestNode(t, "node-b", "Laptop B", domain.NodeRoleLocal)

	// Persist Hub 1 in peers.json with saved-cred-1.
	if err := saveOutboundPeersFile(nodeB.dataDir, []OutboundPeerConfig{{
		ID:         "hub-1",
		PeerID:     "node-b",
		HubNodeID:  "hub-1",
		HubURL:     "http://127.0.0.1:1",
		Name:       "Hub One",
		Credential: "saved-cred-1",
	}}); err != nil {
		t.Fatalf("saveOutboundPeersFile: %v", err)
	}

	mgr, err := NewOutboundManager(OutboundManagerConfig{
		DataDir: nodeB.dataDir,
		Engine:  nodeB.engine,
		Hub:     nodeB.hub,
		CLIOverride: &OutboundPeerConfig{
			HubURL:     "http://127.0.0.1:1/",
			Credential: "override-cred-runtime-only",
		},
		BaseBackoff: 50 * time.Millisecond,
		MaxBackoff:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewOutboundManager: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if err := mgr.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Trigger a peers.json rewrite by connecting a second hub.
	_, tok2, err := hub2.authSvc.CreatePeerInvite(ctx, "Laptop B", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite: %v", err)
	}
	if _, err := mgr.Connect(ctx, hub2.server.URL, tok2, ""); err != nil {
		t.Fatalf("Connect hub2: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(nodeB.dataDir, outboundPeersFile))
	if err != nil {
		t.Fatalf("read peers.json: %v", err)
	}
	var parsed outboundPeersFileData
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal peers.json: %v", err)
	}
	var foundHub1 bool
	for _, p := range parsed.Peers {
		if p.HubNodeID == "hub-1" {
			foundHub1 = true
			if p.Credential != "saved-cred-1" {
				t.Fatalf("persisted credential clobbered: got %q, want %q", p.Credential, "saved-cred-1")
			}
		}
	}
	if !foundHub1 {
		t.Fatalf("hub-1 missing from peers.json: %+v", parsed.Peers)
	}
}

func TestOutboundManagerMergesPeersJSONAndLegacyPeerJSON(t *testing.T) {
	nodeB := newBidirTestNode(t, "node-b", "Laptop B", domain.NodeRoleLocal)

	// Case 1: Distinct entries in peers.json and legacy peer.json -> both merged.
	if err := saveOutboundPeersFile(nodeB.dataDir, []OutboundPeerConfig{{
		ID:         "hub-1",
		PeerID:     "node-b",
		HubNodeID:  "hub-1",
		HubURL:     "http://hub1.local:7420",
		Name:       "Hub 1",
		Credential: "cred-1",
	}}); err != nil {
		t.Fatalf("saveOutboundPeersFile: %v", err)
	}
	legacyDistinct, _ := json.Marshal(OutboundPeerConfig{
		PeerID:     "node-b",
		HubNodeID:  "hub-2",
		HubURL:     "http://hub2.local:7420",
		Name:       "Hub 2",
		Credential: "cred-2",
	})
	if err := os.WriteFile(filepath.Join(nodeB.dataDir, legacyPeerConfigFile), legacyDistinct, 0o600); err != nil {
		t.Fatalf("write legacy peer.json: %v", err)
	}

	mgr, err := NewOutboundManager(OutboundManagerConfig{
		DataDir: nodeB.dataDir,
		Engine:  nodeB.engine,
	})
	if err != nil {
		t.Fatalf("NewOutboundManager: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	loaded, err := mgr.loadPersistedConfigs()
	if err != nil {
		t.Fatalf("loadPersistedConfigs (distinct): %v", err)
	}
	if len(loaded) != 2 || loaded[0].HubNodeID != "hub-1" || loaded[1].HubNodeID != "hub-2" || loaded[1].ID == "" {
		t.Fatalf("expected 2 merged entries, got %+v", loaded)
	}

	// Case 2: Duplicate URL (with trailing slash) in peer.json -> deduplicated, peers.json wins.
	legacyDup, _ := json.Marshal(OutboundPeerConfig{
		PeerID:     "node-b",
		HubURL:     "http://hub1.local:7420/",
		Name:       "Old Legacy Name",
		Credential: "old-cred-1",
	})
	if err := os.WriteFile(filepath.Join(nodeB.dataDir, legacyPeerConfigFile), legacyDup, 0o600); err != nil {
		t.Fatalf("write duplicate legacy peer.json: %v", err)
	}
	loadedDup, err := mgr.loadPersistedConfigs()
	if err != nil {
		t.Fatalf("loadPersistedConfigs (dup): %v", err)
	}
	if len(loadedDup) != 1 || loadedDup[0].Credential != "cred-1" {
		t.Fatalf("expected deduplicated entry from peers.json, got %+v", loadedDup)
	}
}

func TestOutboundManagerLearnsAndPersistsRemoteHubName(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	nodeA := newBidirTestNode(t, "node-a", "Hub Alpha", domain.NodeRoleHub)
	nodeB := newBidirTestNode(t, "node-b", "Laptop Beta", domain.NodeRoleLocal)

	_, tok, err := nodeA.authSvc.CreatePeerInvite(ctx, "Laptop Beta", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite: %v", err)
	}
	_, cred, err := nodeA.authSvc.JoinPeer(ctx, tok, "node-b", "Laptop Beta")
	if err != nil {
		t.Fatalf("JoinPeer: %v", err)
	}

	// Simulate an entry saved without a hub name (e.g. older hub that omitted hubName).
	if err := saveOutboundPeersFile(nodeB.dataDir, []OutboundPeerConfig{{
		ID:         "node-a",
		PeerID:     "node-b",
		HubNodeID:  "node-a",
		HubURL:     nodeA.server.URL,
		Name:       "",
		Credential: cred,
	}}); err != nil {
		t.Fatalf("saveOutboundPeersFile: %v", err)
	}

	mgr1, err := NewOutboundManager(OutboundManagerConfig{
		DataDir:     nodeB.dataDir,
		Engine:      nodeB.engine,
		Hub:         nodeB.hub,
		BaseBackoff: 20 * time.Millisecond,
		MaxBackoff:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewOutboundManager #1: %v", err)
	}
	if err := mgr1.Start(ctx); err != nil {
		t.Fatalf("mgr1.Start: %v", err)
	}
	waitForPeerState(t, nodeB.hub, "node-a", true)
	if err := mgr1.Close(); err != nil {
		t.Fatalf("mgr1.Close: %v", err)
	}

	// Stop nodeA, restart OutboundManager while nodeA is offline -> learned name must persist!
	nodeA.server.Close()
	_ = nodeA.hub.Close()

	mgr2, err := NewOutboundManager(OutboundManagerConfig{
		DataDir:     nodeB.dataDir,
		Engine:      nodeB.engine,
		BaseBackoff: 50 * time.Millisecond,
		MaxBackoff:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewOutboundManager #2: %v", err)
	}
	t.Cleanup(func() { _ = mgr2.Close() })
	if err := mgr2.Start(ctx); err != nil {
		t.Fatalf("mgr2.Start: %v", err)
	}

	listed := mgr2.List()
	if len(listed) != 1 || listed[0].Name != "Hub Alpha" {
		t.Fatalf("expected persisted remote hub name Hub Alpha after offline restart, got %+v", listed)
	}
	offlineInfos := mgr2.ListOfflineNodeInfos()
	if len(offlineInfos) != 1 || offlineInfos[0].Name != "Hub Alpha" {
		t.Fatalf("expected offline NodeInfo name Hub Alpha, got %+v", offlineInfos)
	}
}

func TestListOfflineNodeInfosPreservesAllCapabilityFlags(t *testing.T) {
	t.Parallel()

	c := &Client{
		remoteInfo: &domain.NodeInfo{
			NodeID:                       "agent-dev",
			Name:                         "agent-dev",
			Role:                         domain.NodeRoleLocal,
			NodeEpoch:                    "epoch-42",
			SupportsCommandIntake:        true,
			SupportsFirstSendRecovery:    true,
			SupportsGuardedDelivery:      true,
			SupportsGuardedResume:        true,
			SupportsProjectDiscovery:     true,
			SupportsServerSnooze:         true,
			SupportsServerSearch:         true,
			SupportsNodeSettings:         true,
			SupportsAgySharedPermissions: true,
			SupportsUpdates:              true,
			SupportsQuotas:               true,
			SupportsSessionHandoff:       true,
			SupportsSessionTask:          true,
			SupportsLiveTurnSettings:     true,
			AutoRenameEnabled:            true,
			Color:                        "cyan",
			NewSessionDefaults:           &domain.NewSessionDefaults{Harness: "agy", ModelID: "gemini-3-pro"},
			Capabilities:                 []domain.Capabilities{{Harness: "agy"}},
		},
	}
	mgr := &OutboundManager{
		entries: []*outboundEntry{
			{
				cfg:    OutboundPeerConfig{ID: "p1", HubNodeID: "agent-dev", Name: "agent-dev", HubURL: "https://agent-dev.example"},
				client: c,
			},
		},
	}

	got := mgr.ListOfflineNodeInfos()
	if len(got) != 1 {
		t.Fatalf("len(ListOfflineNodeInfos) = %d, want 1", len(got))
	}
	info := got[0]
	if info.NodeID != "agent-dev" ||
		info.Name != "agent-dev" ||
		info.Role != domain.NodeRoleLocal ||
		info.State != domain.NodeStateOffline ||
		info.NodeEpoch != "epoch-42" ||
		!info.SupportsCommandIntake ||
		!info.SupportsFirstSendRecovery ||
		!info.SupportsGuardedDelivery ||
		!info.SupportsGuardedResume ||
		!info.SupportsProjectDiscovery ||
		!info.SupportsServerSnooze ||
		!info.SupportsServerSearch ||
		!info.SupportsNodeSettings ||
		!info.SupportsAgySharedPermissions ||
		!info.SupportsUpdates ||
		!info.SupportsQuotas ||
		!info.SupportsSessionHandoff ||
		!info.SupportsSessionTask ||
		!info.SupportsLiveTurnSettings ||
		!info.AutoRenameEnabled ||
		info.Color != "cyan" ||
		info.NewSessionDefaults == nil || info.NewSessionDefaults.Harness != "agy" ||
		len(info.Capabilities) != 1 {
		t.Fatalf("ListOfflineNodeInfos dropped metadata/flags: %+v", info)
	}
}
