package peer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestLegacyPeerRejectsSnoozeViaPatchAndIntake(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	hub, _ := dialRawPeerWithOpts(t, ctx, "old-node", rawPeerOpts{
		nodeInfo: domain.NodeInfo{
			NodeID:                "old-node",
			NodeEpoch:             "ep-old",
			SupportsCommandIntake: true,
			SupportsServerSnooze:  false,
		},
	})

	// 1. Direct PatchSession with snooze fails fast with ErrUnsupportedCapability.
	if _, err := hub.PatchSession(ctx, "old-node", domain.PatchSessionCmd{
		SessionID: "s-1",
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
	}); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("Hub.PatchSession(legacy snooze) err = %v, want ErrUnsupportedCapability", err)
	}

	// 2. Command Intake patch_session containing snooze also fails fast with ErrUnsupportedCapability.
	if _, err := hub.AcceptCommand(ctx, domain.IntakeSubmission{
		Address: domain.IntakeAddress{
			NodeID:    "old-node",
			NodeEpoch: "ep-old",
			CommandID: "cmd-legacy-snooze",
		},
		Request: []byte(`{"operation":"patch_session","sessionId":"s-1","body":{"snooze":{"mode":"forever"}}}`),
	}); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("Hub.AcceptCommand(legacy snooze) err = %v, want ErrUnsupportedCapability", err)
	}
}
