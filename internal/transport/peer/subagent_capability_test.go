package peer

import (
	"context"
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestPeerSupportsSubagentSessionsCapability(t *testing.T) {
	t.Run("updateNodeInfo propagates SupportsSubagentSessions", func(t *testing.T) {
		pc := newPeerConn(nil, "peer-sub", "cred", nil, domain.NodeInfo{
			NodeID:                   "peer-sub",
			SupportsSubagentSessions: false,
			SupportsLiveTurnSettings: false,
		})
		updated := pc.updateNodeInfo(domain.NodeInfo{
			NodeID:                   "peer-sub",
			SupportsSubagentSessions: true,
			SupportsLiveTurnSettings: true,
		})
		if !updated.SupportsSubagentSessions || !pc.nodeInfoSnapshot().SupportsSubagentSessions ||
			!updated.SupportsLiveTurnSettings || !pc.nodeInfoSnapshot().SupportsLiveTurnSettings {
			t.Fatalf("updateNodeInfo did not propagate capabilities: %+v", updated)
		}
	})

	t.Run("Hub.CreateSession rejects subagent kind on legacy peer without capability", func(t *testing.T) {
		hub := NewHub(HubConfig{})
		pc := newPeerConn(hub, "legacy-peer", "cred", nil, domain.NodeInfo{
			NodeID:                   "legacy-peer",
			State:                    domain.NodeStateOnline,
			SupportsSubagentSessions: false,
		})
		hub.mu.Lock()
		hub.peers["legacy-peer"] = pc
		hub.mu.Unlock()

		_, err := hub.CreateSession(context.Background(), "legacy-peer", domain.CreateSessionCmd{
			CommandID:       "sub-legacy-1",
			Title:           "Legacy Subagent",
			Kind:            domain.SessionKindSubagent,
			ParentNodeID:    "hub",
			ParentSessionID: "parent-1",
			SubagentDepth:   1,
			Harness:         "codex",
		})
		if !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("CreateSession subagent on legacy peer err = %v, want ErrUnsupportedCapability", err)
		}
	})
}
