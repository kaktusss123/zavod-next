package store_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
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

func TestSecretChildStreamRedactsActiveActivityOnWriteAndRead(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "secret-activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	sessRes, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-parent-secret",
		Title:     "Parent Secret",
		Harness:   "agy",
	})
	if err != nil {
		t.Fatal(err)
	}
	parentID := sessRes.Session.ID
	now := time.Now().UTC().Truncate(time.Millisecond)
	const (
		writeSentinel = "SECRET_WRITE_ACTIVITY_PATH.env"
		readSentinel  = "SECRET_READ_ACTIVITY_PATH.pem"
	)

	// Case A (write boundary): parent tool call is marked secret BEFORE UpsertStream
	// carries ActiveActivity. Neither the returned lifecycle event nor persisted reads may expose it.
	linkRawA, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:          domain.StreamEventKindToolCall,
		ToolCallID:    "tc-secret-a",
		Name:          "zavod_create_session",
		Category:      domain.ToolCallCategorySubagent,
		Status:        domain.ToolCallStatusCompleted,
		ChildStreamID: "ext:secret-a",
	})
	if _, err := st.AppendEvents(ctx, parentID, []domain.NewStreamEvent{{
		StreamID:         "root",
		TurnID:           "turn-a",
		Kind:             domain.StreamEventKindToolCall,
		PayloadJSON:      linkRawA,
		SecretToolCallID: "tc-secret-a",
	}}); err != nil {
		t.Fatal(err)
	}
	evA, err := st.UpsertStream(ctx, domain.Stream{
		ID:               "ext:secret-a",
		SessionID:        parentID,
		ParentStreamID:   parentID + ":root",
		ParentToolCallID: "tc-secret-a",
		Role:             domain.StreamRoleSubagent,
		Title:            "Inspect secret A",
		Harness:          "codex",
		Status:           domain.StreamStatusRunning,
		StartedAt:        now,
		TargetNodeID:     "local",
		TargetSessionID:  "secret-a",
		ActiveActivity: &domain.StreamActiveActivity{
			Kind:      "tool_call",
			ID:        "child-tc-a",
			Name:      "read_file",
			Category:  domain.ToolCallCategoryRead,
			Summary:   writeSentinel,
			StartedAt: &now,
		},
	})
	if err != nil || evA == nil {
		t.Fatalf("UpsertStream(ext:secret-a) = (%+v, %v)", evA, err)
	}
	if strings.Contains(string(evA.PayloadJSON), writeSentinel) {
		t.Fatalf("returned lifecycle event leaked writeSentinel: %s", evA.PayloadJSON)
	}
	gotA, err := st.GetSessionStream(ctx, parentID, "ext:secret-a")
	if err != nil {
		t.Fatal(err)
	}
	if gotA.ActiveActivity != nil {
		t.Fatalf("GetSessionStream(ext:secret-a).ActiveActivity = %+v, want nil", gotA.ActiveActivity)
	}

	// Case B (read boundary / retroactive mark): UpsertStream persists ActiveActivity BEFORE
	// the parent tool call is marked secret. Once marked, ReadSessionSnapshot (streams and
	// lifecycle events) and ReadEventsAfter must redact ActiveActivity, and any subsequent
	// UpsertStream must scrub ActiveActivity at the write boundary as well.
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:               "ext:secret-b",
		SessionID:        parentID,
		ParentStreamID:   parentID + ":root",
		ParentToolCallID: "tc-secret-b",
		Role:             domain.StreamRoleSubagent,
		Title:            "Inspect secret B",
		Harness:          "codex",
		Status:           domain.StreamStatusRunning,
		StartedAt:        now,
		TargetNodeID:     "local",
		TargetSessionID:  "secret-b",
		ActiveActivity: &domain.StreamActiveActivity{
			Kind:      "tool_call",
			ID:        "child-tc-b",
			Name:      "read_file",
			Category:  domain.ToolCallCategoryRead,
			Summary:   readSentinel,
			StartedAt: &now,
		},
	}); err != nil {
		t.Fatal(err)
	}
	linkRawB, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:          domain.StreamEventKindToolCall,
		ToolCallID:    "tc-secret-b",
		Name:          "zavod_create_session",
		Category:      domain.ToolCallCategorySubagent,
		Status:        domain.ToolCallStatusCompleted,
		ChildStreamID: "ext:secret-b",
	})
	if _, err := st.AppendEvents(ctx, parentID, []domain.NewStreamEvent{{
		StreamID:         "root",
		TurnID:           "turn-b",
		Kind:             domain.StreamEventKindToolCall,
		PayloadJSON:      linkRawB,
		SecretToolCallID: "tc-secret-b",
	}}); err != nil {
		t.Fatal(err)
	}

	snap, err := st.ReadSessionSnapshot(ctx, parentID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range snap.Streams {
		if (s.ID == "ext:secret-a" || s.ID == "ext:secret-b") && s.ActiveActivity != nil {
			t.Fatalf("snapshot stream %s ActiveActivity = %+v, want nil", s.ID, s.ActiveActivity)
		}
	}
	for _, ev := range snap.Events {
		raw := string(ev.PayloadJSON)
		if strings.Contains(raw, writeSentinel) || strings.Contains(raw, readSentinel) {
			t.Fatalf("snapshot event seq=%d kind=%s leaked secret activity: %s", ev.Seq, ev.Kind, raw)
		}
	}
	replayed, _, err := st.ReadEventsAfter(ctx, parentID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range replayed {
		raw := string(ev.PayloadJSON)
		if strings.Contains(raw, writeSentinel) || strings.Contains(raw, readSentinel) {
			t.Fatalf("replayed event seq=%d kind=%s leaked secret activity: %s", ev.Seq, ev.Kind, raw)
		}
	}

	// Subsequent UpsertStream on ext:secret-b after the mark must scrub ActiveActivity at write time.
	const followUpSentinel = "SECRET_FOLLOWUP_ACTIVITY.key"
	evB2, err := st.UpsertStream(ctx, domain.Stream{
		ID:               "ext:secret-b",
		SessionID:        parentID,
		ParentStreamID:   parentID + ":root",
		ParentToolCallID: "tc-secret-b",
		Role:             domain.StreamRoleSubagent,
		Title:            "Inspect secret B",
		Harness:          "codex",
		Status:           domain.StreamStatusRunning,
		StartedAt:        now,
		TargetNodeID:     "local",
		TargetSessionID:  "secret-b",
		ActiveActivity: &domain.StreamActiveActivity{
			Kind:      "tool_call",
			ID:        "child-tc-b2",
			Name:      "read_file",
			Category:  domain.ToolCallCategoryRead,
			Summary:   followUpSentinel,
			StartedAt: &now,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if evB2 != nil && strings.Contains(string(evB2.PayloadJSON), followUpSentinel) {
		t.Fatalf("post-mark lifecycle event leaked followUpSentinel: %s", evB2.PayloadJSON)
	}
	gotB2, err := st.GetSessionStream(ctx, parentID, "ext:secret-b")
	if err != nil {
		t.Fatal(err)
	}
	if gotB2.ActiveActivity != nil {
		t.Fatalf("post-mark GetSessionStream(ext:secret-b).ActiveActivity = %+v, want nil", gotB2.ActiveActivity)
	}
}
