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

	// Validation errors.
	if _, err := mgr1.Connect(ctx, "ftp://bad-scheme", "tok", ""); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for ftp scheme, got %v", err)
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
	if !status.Online || status.HubNodeID != "node-a" || status.Name != "Hub Alpha" || status.LastError != "" {
		t.Fatalf("unexpected Connect status: %+v", status)
	}

	waitForPeerState(t, nodeA.hub, "node-b", true)
	waitForPeerState(t, nodeB.hub, "node-a", true)

	// Verify List() and peers.json file permissions & schema.
	listed := mgr1.List()
	if len(listed) != 1 || listed[0].HubNodeID != "node-a" || !listed[0].Online {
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
	if err := json.Unmarshal(rawPeers, &parsed); err != nil || len(parsed.Peers) != 1 || parsed.Peers[0].HubNodeID != "node-a" {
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

	// Disconnect removes the peer from manager, hub, and peers.json.
	if err := mgr2.Disconnect(ctx, "node-a"); err != nil {
		t.Fatalf("Disconnect node-a: %v", err)
	}
	if got := mgr2.List(); len(got) != 0 {
		t.Fatalf("expected empty List after Disconnect, got %+v", got)
	}
	if got, err := hubB2.ListPeerNodes(ctx); err != nil || len(got) != 0 {
		t.Fatalf("expected empty ListPeerNodes after Disconnect, got %+v (%v)", got, err)
	}
	if err := mgr2.Disconnect(ctx, "node-a"); !errors.Is(err, domain.ErrNotFound) {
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
		Name:       peerRec.Name,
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

	// Disconnect by peerId (verifies matching by peerId as well as hubNodeId).
	if err := mgr.Disconnect(ctx, peerRec.PeerID); err != nil {
		t.Fatalf("Disconnect by peerId: %v", err)
	}
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("expected legacy peer.json to be removed after Disconnect, stat err=%v", err)
	}
}
