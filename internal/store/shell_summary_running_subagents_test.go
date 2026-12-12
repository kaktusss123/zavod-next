package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestShellSummaryRunningSubagentCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	const sessionID = "sess-subagents"
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Subagent session", Harness: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Root stream is running by default; confirmed runningSubagentCount must be 0 (not nil).
	summary, err := st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession(initial): %v", err)
	}
	if summary.RunningSubagentCount == nil || *summary.RunningSubagentCount != 0 {
		t.Fatalf("initial RunningSubagentCount = %v, want confirmed 0", summary.RunningSubagentCount)
	}

	now := time.Now().UTC()
	for _, childID := range []string{"child-a", "child-b"} {
		if _, err := st.UpsertStream(ctx, domain.Stream{
			ID:             childID,
			SessionID:      sessionID,
			ParentStreamID: "root",
			Role:           domain.StreamRoleSubagent,
			Title:          childID,
			Harness:        "codex",
			Status:         domain.StreamStatusRunning,
			StartedAt:      now,
		}); err != nil {
			t.Fatalf("UpsertStream(%s): %v", childID, err)
		}
	}

	summary, err = st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession(two running): %v", err)
	}
	if summary.RunningSubagentCount == nil || *summary.RunningSubagentCount != 2 {
		t.Fatalf("RunningSubagentCount = %v, want 2", summary.RunningSubagentCount)
	}
	if summary.Archive == nil || summary.Archive.BlockedBy != domain.ArchiveBlockReasonRunning {
		t.Fatalf("Archive policy with running subagents = %+v, want blockedBy=running", summary.Archive)
	}

	snap, err := st.ListShellSnapshot(ctx)
	if err != nil {
		t.Fatalf("ListShellSnapshot: %v", err)
	}
	if len(snap.Items) != 1 || snap.Items[0].RunningSubagentCount == nil || *snap.Items[0].RunningSubagentCount != 2 {
		t.Fatalf("ListShellSnapshot items = %+v, want RunningSubagentCount=2", snap.Items)
	}

	// Complete one child; count must drop to 1.
	finished := now.Add(time.Second)
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:             "child-a",
		SessionID:      sessionID,
		ParentStreamID: "root",
		Role:           domain.StreamRoleSubagent,
		Title:          "child-a",
		Harness:        "codex",
		Status:         domain.StreamStatusCompleted,
		StartedAt:      now,
		FinishedAt:     &finished,
	}); err != nil {
		t.Fatalf("UpsertStream(complete child-a): %v", err)
	}
	summary, err = st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession(one running): %v", err)
	}
	if summary.RunningSubagentCount == nil || *summary.RunningSubagentCount != 1 {
		t.Fatalf("RunningSubagentCount after completion = %v, want 1", summary.RunningSubagentCount)
	}

	// FinalizeRuntime interrupts remaining child; count must return to confirmed 0.
	if _, err := st.FinalizeRuntime(ctx, domain.RuntimeFinalization{
		SessionID:       sessionID,
		ConfirmedLaunch: 1,
		ChildStreamIDs:  []string{"child-b"},
		Status:          domain.SessionStatusIdle,
	}); err != nil {
		t.Fatalf("FinalizeRuntime: %v", err)
	}
	summary, err = st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession(after finalize): %v", err)
	}
	if summary.RunningSubagentCount == nil || *summary.RunningSubagentCount != 0 {
		t.Fatalf("RunningSubagentCount after finalize = %v, want 0", summary.RunningSubagentCount)
	}
	if summary.Archive == nil || summary.Archive.BlockedBy != "" {
		t.Fatalf("Archive policy after subagent finalize = %+v, want unblocked", summary.Archive)
	}

	// InterruptSessionRunningSubagents clears any remaining running subagents and unblocks archive.
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:             "child-orphan",
		SessionID:      sessionID,
		ParentStreamID: "root",
		Role:           domain.StreamRoleSubagent,
		Title:          "child-orphan",
		Harness:        "codex",
		Status:         domain.StreamStatusRunning,
		StartedAt:      now,
	}); err != nil {
		t.Fatalf("UpsertStream(child-orphan): %v", err)
	}
	intEvs, err := st.InterruptSessionRunningSubagents(ctx, sessionID)
	if err != nil || len(intEvs) == 0 {
		t.Fatalf("InterruptSessionRunningSubagents = (%d evs, %v), want >= 1 event", len(intEvs), err)
	}
	summary, err = st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil || summary.RunningSubagentCount == nil || *summary.RunningSubagentCount != 0 || summary.Archive == nil || summary.Archive.BlockedBy != "" {
		t.Fatalf("summary after InterruptSessionRunningSubagents = %+v (err=%v), want 0 running and unblocked", summary, err)
	}

	// Verify SQLite uses the covering index idx_streams_session_role_status for the subagent count.
	rows, err := st.readers.QueryContext(ctx, "EXPLAIN QUERY PLAN SELECT * FROM shell_session_summaries WHERE id = ?", sessionID)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var details []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		details = append(details, detail)
	}
	joined := strings.Join(details, "\n")
	if !strings.Contains(joined, "idx_streams_session_role_status") {
		t.Fatalf("expected query plan to use idx_streams_session_role_status, got:\n%s", joined)
	}
}
