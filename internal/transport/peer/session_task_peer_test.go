package peer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestLegacyPeerRejectsSessionTaskWithoutRPCOrPartialCommit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	hub, conn := dialRawPeerWithOpts(t, ctx, "old-node", rawPeerOpts{
		nodeInfo: domain.NodeInfo{
			NodeID:                "old-node",
			NodeEpoch:             "ep-old",
			SupportsCommandIntake: true,
			SupportsSessionTask:   false,
		},
	})

	// 1. Direct CreateSession with a session task fails fast with ErrUnsupportedCapability.
	if _, err := hub.CreateSession(ctx, "old-node", domain.CreateSessionCmd{
		Harness: "codex",
		Task:    &domain.SessionTask{Key: "TEAM-1", Source: domain.SessionTaskSourceJira},
	}); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("Hub.CreateSession(legacy task) err = %v, want ErrUnsupportedCapability", err)
	}

	// 2. Direct PatchSession with both Title and TaskPatch fails fast BEFORE RPC so Title is never partially committed.
	title := "Should not commit"
	if _, err := hub.PatchSession(ctx, "old-node", domain.PatchSessionCmd{
		SessionID: "s-1",
		Title:     &title,
		TaskPatch: &domain.SessionTaskPatch{
			Task: &domain.SessionTask{Key: "TEAM-2", Source: domain.SessionTaskSourceManual},
		},
	}); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("Hub.PatchSession(legacy combined task) err = %v, want ErrUnsupportedCapability", err)
	}

	// 3. Direct PatchSession clearing a task also fails fast.
	if _, err := hub.PatchSession(ctx, "old-node", domain.PatchSessionCmd{
		SessionID: "s-1",
		TaskPatch: &domain.SessionTaskPatch{},
	}); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("Hub.PatchSession(legacy clear task) err = %v, want ErrUnsupportedCapability", err)
	}

	// 4. Command Intake create_session containing task fails fast.
	if _, err := hub.AcceptCommand(ctx, domain.IntakeSubmission{
		Address: domain.IntakeAddress{
			NodeID:    "old-node",
			NodeEpoch: "ep-old",
			CommandID: "cmd-legacy-create-task",
		},
		Request: []byte(`{"operation":"create_session","body":{"harness":"codex","task":{"key":"TEAM-1","source":"jira"}}}`),
	}); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("Hub.AcceptCommand(legacy create task) err = %v, want ErrUnsupportedCapability", err)
	}

	// 5. Command Intake patch_session containing taskPatch (set and clear) fails fast.
	for _, tc := range []struct {
		id   string
		body string
	}{
		{"cmd-legacy-patch-set", `{"operation":"patch_session","sessionId":"s-1","body":{"title":"No partial","taskPatch":{"task":{"key":"TEAM-2","source":"manual"}}}}`},
		{"cmd-legacy-patch-clear", `{"operation":"patch_session","sessionId":"s-1","body":{"taskPatch":{}}}`},
	} {
		if _, err := hub.AcceptCommand(ctx, domain.IntakeSubmission{
			Address: domain.IntakeAddress{
				NodeID:    "old-node",
				NodeEpoch: "ep-old",
				CommandID: tc.id,
			},
			Request: []byte(tc.body),
		}); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("Hub.AcceptCommand(%s) err = %v, want ErrUnsupportedCapability", tc.id, err)
		}
	}

	// Confirm zero RPC frames reached the legacy peer socket.
	readCtx, readCancel := context.WithTimeout(ctx, 80*time.Millisecond)
	defer readCancel()
	if _, raw, err := conn.Read(readCtx); err == nil {
		t.Fatalf("unexpected frame sent to legacy peer: %s", string(raw))
	}
}
