package store

import (
	"context"
	"encoding/json"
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

func TestShellSummarySuppressesResultAndProjectsSubagentDialogs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	const sessionID = "sess-ext-subagent"
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Parent session", Harness: "agy",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, _, err := st.UpdateSessionRuntime(ctx, sessionID, domain.SessionStatusRunning, nil); err != nil {
		t.Fatalf("UpdateSessionRuntime(running): %v", err)
	}
	mustJSON := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		return raw
	}
	if _, err := st.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root",
		TurnID:   "turn-1",
		Kind:     domain.StreamEventKindMessage,
		PayloadJSON: mustJSON(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage,
			Role: "assistant",
			Text: "Waiting for subagent report",
		}),
	}}); err != nil {
		t.Fatalf("AppendEvents(assistant): %v", err)
	}
	if _, _, err := st.CompleteRootTurn(ctx, sessionID, domain.NewStreamEvent{
		StreamID: "root",
		TurnID:   "turn-1",
		Kind:     domain.StreamEventKindTurn,
		PayloadJSON: mustJSON(domain.TurnEventPayload{
			Kind:   domain.StreamEventKindTurn,
			Status: domain.TurnStatusCompleted,
		}),
	}, domain.SessionStatusIdle, false); err != nil {
		t.Fatalf("CompleteRootTurn: %v", err)
	}

	// Without running subagents, idle parent exposes confirmed result.
	beforeSub, err := st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession(before subagent): %v", err)
	}
	if beforeSub.Status != domain.SessionStatusIdle || beforeSub.Result == nil || beforeSub.Result.TurnID != "turn-1" {
		t.Fatalf("summary before subagent = %+v, want idle with turn-1 result", beforeSub)
	}

	// Starting a running subagent suppresses Result on the idle parent summary.
	now := time.Now().UTC()
	subStream := domain.Stream{
		ID:              "ext:child-1",
		SessionID:       sessionID,
		ParentStreamID:  rootStreamID(sessionID),
		Role:            domain.StreamRoleSubagent,
		Title:           "Astra review",
		Harness:         "codex",
		Status:          domain.StreamStatusRunning,
		StartedAt:       now,
		TargetNodeID:    "node-1",
		TargetSessionID: "child-1",
	}
	if _, err := st.UpsertStream(ctx, subStream); err != nil {
		t.Fatalf("UpsertStream(start): %v", err)
	}
	whileRunning, err := st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession(while subagent running): %v", err)
	}
	if whileRunning.Status != domain.SessionStatusIdle {
		t.Fatalf("Status = %q, want idle", whileRunning.Status)
	}
	if whileRunning.RunningSubagentCount == nil || *whileRunning.RunningSubagentCount != 1 {
		t.Fatalf("RunningSubagentCount = %v, want 1", whileRunning.RunningSubagentCount)
	}
	if whileRunning.Result != nil {
		t.Fatalf("Result = %+v, want nil while subagent is running", whileRunning.Result)
	}
	if whileRunning.Archive == nil || whileRunning.Archive.BlockedBy != domain.ArchiveBlockReasonRunning {
		t.Fatalf("Archive = %+v, want blockedBy=running", whileRunning.Archive)
	}

	// Snooze parent, then mirror a pending dialog on the running subagent:
	// parent summary must surface PendingDialogsCount=1, blockedBy=dialog, and auto-wake snooze.
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sessionID,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
	}); err != nil {
		t.Fatalf("PatchSession(snooze): %v", err)
	}
	subStream.HasPendingDialog = true
	if _, err := st.UpsertStream(ctx, subStream); err != nil {
		t.Fatalf("UpsertStream(pending dialog): %v", err)
	}
	withDialog, err := st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession(pending dialog): %v", err)
	}
	if withDialog.PendingDialogsCount != 1 {
		t.Fatalf("PendingDialogsCount = %d, want 1", withDialog.PendingDialogsCount)
	}
	if withDialog.Archive == nil || withDialog.Archive.BlockedBy != domain.ArchiveBlockReasonDialog {
		t.Fatalf("Archive = %+v, want blockedBy=dialog", withDialog.Archive)
	}
	if withDialog.SnoozeIndefinite || withDialog.SnoozedUntil != nil {
		t.Fatalf("expected subagent pending dialog transition to wake snooze, got %+v", withDialog)
	}

	// Manual re-snooze while the same dialog stays pending must not be cleared by an unrelated stream title update.
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sessionID,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeForever},
	}); err != nil {
		t.Fatalf("PatchSession(re-snooze): %v", err)
	}
	subStream.Title = "Astra review updated"
	if _, err := st.UpsertStream(ctx, subStream); err != nil {
		t.Fatalf("UpsertStream(title only): %v", err)
	}
	stillSnoozed, err := st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession(still snoozed): %v", err)
	}
	if !stillSnoozed.SnoozeIndefinite {
		t.Fatalf("expected manual snooze to persist across unrelated stream update")
	}

	// Clearing the dialog returns PendingDialogsCount to 0 and blockedBy to running; Result stays suppressed.
	subStream.HasPendingDialog = false
	if _, err := st.UpsertStream(ctx, subStream); err != nil {
		t.Fatalf("UpsertStream(clear dialog): %v", err)
	}
	dialogCleared, err := st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession(dialog cleared): %v", err)
	}
	if dialogCleared.PendingDialogsCount != 0 || dialogCleared.Result != nil || dialogCleared.Archive == nil || dialogCleared.Archive.BlockedBy != domain.ArchiveBlockReasonRunning {
		t.Fatalf("summary after dialog cleared = %+v, want pending=0, result=nil, blockedBy=running", dialogCleared)
	}

	// Completing the subagent restores Result visibility and unblocks archive.
	finished := now.Add(time.Second)
	subStream.Status = domain.StreamStatusCompleted
	subStream.FinishedAt = &finished
	if _, err := st.UpsertStream(ctx, subStream); err != nil {
		t.Fatalf("UpsertStream(complete): %v", err)
	}
	afterSub, err := st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession(after subagent complete): %v", err)
	}
	if afterSub.RunningSubagentCount == nil || *afterSub.RunningSubagentCount != 0 {
		t.Fatalf("RunningSubagentCount = %v, want 0", afterSub.RunningSubagentCount)
	}
	if afterSub.Result == nil || afterSub.Result.TurnID != "turn-1" {
		t.Fatalf("Result = %+v, want restored turn-1 result", afterSub.Result)
	}
	if afterSub.Archive == nil || afterSub.Archive.BlockedBy != "" {
		t.Fatalf("Archive = %+v, want unblocked", afterSub.Archive)
	}
}
