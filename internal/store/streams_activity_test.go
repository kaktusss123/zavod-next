package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func TestStreamThinkingActivityAndParentToolCallPreservation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	sessRes, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:     "create-parent",
		Title:         "Parent",
		Harness:       "agy",
		ModelID:       "gemini-4-neon",
		ThinkingLevel: "high",
	})
	if err != nil {
		t.Fatal(err)
	}
	parentID := sessRes.Session.ID
	now := time.Now().UTC().Truncate(time.Millisecond)

	// 1. Insert external subagent stream with synthetic fallback ParentToolCallID.
	extID := "ext:child-1"
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:               extID,
		SessionID:        parentID,
		ParentStreamID:   parentID + ":root",
		ParentToolCallID: extID,
		Role:             domain.StreamRoleSubagent,
		Title:            "Arena Worker",
		Harness:          "codex",
		ModelID:          "gpt-5.4",
		ThinkingLevel:    "xhigh",
		Status:           domain.StreamStatusRunning,
		StartedAt:        now,
		TargetNodeID:     "remote-node",
		TargetSessionID:  "child-1",
		ActiveActivity: &domain.StreamActiveActivity{
			Kind:      "tool_call",
			ID:        "child-tc-1",
			Name:      "read_file",
			Category:  domain.ToolCallCategoryRead,
			Summary:   "TurnCard.svelte",
			StartedAt: &now,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Link real ParentToolCallID.
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:               extID,
		SessionID:        parentID,
		ParentStreamID:   parentID + ":root",
		ParentToolCallID: "tc-real-123",
		Role:             domain.StreamRoleSubagent,
		Title:            "Arena Worker",
		Harness:          "codex",
		ModelID:          "gpt-5.4",
		ThinkingLevel:    "xhigh",
		Status:           domain.StreamStatusRunning,
		StartedAt:        now,
		TargetNodeID:     "remote-node",
		TargetSessionID:  "child-1",
		ActiveActivity: &domain.StreamActiveActivity{
			Kind:      "tool_call",
			ID:        "child-tc-1",
			Name:      "read_file",
			Category:  domain.ToolCallCategoryRead,
			Summary:   "TurnCard.svelte",
			StartedAt: &now,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 3. A subsequent stale upsert carrying synthetic fallback ParentToolCallID must
	// preserve the real ParentToolCallID while updating ActiveActivity.
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:               extID,
		SessionID:        parentID,
		ParentStreamID:   parentID + ":root",
		ParentToolCallID: extID,
		Role:             domain.StreamRoleSubagent,
		Title:            "Arena Worker",
		Harness:          "codex",
		ModelID:          "gpt-5.4",
		ThinkingLevel:    "xhigh",
		Status:           domain.StreamStatusRunning,
		StartedAt:        now,
		TargetNodeID:     "remote-node",
		TargetSessionID:  "child-1",
		ActiveActivity: &domain.StreamActiveActivity{
			Kind:     "tool_call",
			ID:       "child-tc-2",
			Name:     "grep",
			Category: domain.ToolCallCategorySearch,
			Summary:  "zavod_create_session",
		},
	}); err != nil {
		t.Fatal(err)
	}

	got, err := st.GetSessionStream(ctx, parentID, extID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ParentToolCallID != "tc-real-123" {
		t.Fatalf("ParentToolCallID = %q, want tc-real-123", got.ParentToolCallID)
	}
	if got.ThinkingLevel != "xhigh" {
		t.Fatalf("ThinkingLevel = %q, want xhigh", got.ThinkingLevel)
	}
	if got.ActiveActivity == nil || got.ActiveActivity.ID != "child-tc-2" || got.ActiveActivity.Summary != "zavod_create_session" {
		t.Fatalf("ActiveActivity = %+v, want child-tc-2", got.ActiveActivity)
	}

	// Verify history snapshot reader scans thinking_level and active_activity_json accurately.
	snap, err := st.ReadSessionSnapshot(ctx, parentID)
	if err != nil {
		t.Fatal(err)
	}
	var snapExt *domain.Stream
	for i := range snap.Streams {
		if snap.Streams[i].ID == extID {
			snapExt = &snap.Streams[i]
			break
		}
	}
	if snapExt == nil || snapExt.ThinkingLevel != "xhigh" || snapExt.ActiveActivity == nil || snapExt.ActiveActivity.ID != "child-tc-2" {
		t.Fatalf("snapshot stream = %+v, want thinkingLevel=xhigh and child-tc-2", snapExt)
	}

	// 4. Transition to completed automatically clears ActiveActivity.
	doneAt := now.Add(time.Minute)
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:               extID,
		SessionID:        parentID,
		ParentStreamID:   parentID + ":root",
		ParentToolCallID: extID,
		Role:             domain.StreamRoleSubagent,
		Title:            "Arena Worker",
		Harness:          "codex",
		ModelID:          "gpt-5.4",
		ThinkingLevel:    "xhigh",
		Status:           domain.StreamStatusCompleted,
		StartedAt:        now,
		FinishedAt:       &doneAt,
		TargetNodeID:     "remote-node",
		TargetSessionID:  "child-1",
		ActiveActivity: &domain.StreamActiveActivity{
			Kind: "tool_call", ID: "stale", Name: "bash", Category: domain.ToolCallCategoryBash,
		},
	}); err != nil {
		t.Fatal(err)
	}

	gotDone, err := st.GetSessionStream(ctx, parentID, extID)
	if err != nil {
		t.Fatal(err)
	}
	if gotDone.ParentToolCallID != "tc-real-123" {
		t.Fatalf("completed ParentToolCallID = %q, want tc-real-123", gotDone.ParentToolCallID)
	}
	if gotDone.ActiveActivity != nil {
		t.Fatalf("completed stream ActiveActivity = %+v, want nil", gotDone.ActiveActivity)
	}
}
