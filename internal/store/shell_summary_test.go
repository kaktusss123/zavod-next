package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func TestGetShellSessionMatchesSnapshot(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, WithNodeID("summary-node"))
	for _, id := range []string{"target", "other", "deleted"} {
		if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{SessionID: id, Harness: "codex", Title: id}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"target", "other"} {
		if _, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{SessionID: id, Text: id}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.OpenDialog(ctx, domain.Dialog{RequestID: id, SessionID: id, Kind: "confirm"}); err != nil {
			t.Fatal(err)
		}
	}
	attempt, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		AttemptID: "uncertain", SessionID: "target", TurnID: "turn", Mode: domain.InputModeSend, Text: "input",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishDelivery(ctx, attempt.Attempt.AttemptID, domain.DeliveryStateUncertain, "write_unconfirmed"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.writer.ExecContext(ctx, "UPDATE sessions SET archived_at = updated_at WHERE id = 'target'"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetQueuePaused(ctx, "target", true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.writer.ExecContext(ctx, "UPDATE sessions SET deleted_at = updated_at WHERE id = 'deleted'"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := st.ListShellSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 2 {
		t.Fatalf("snapshot items = %+v", snapshot.Items)
	}
	for _, want := range snapshot.Items {
		got, err := st.GetShellSession(ctx, snapshot.NodeID, want.ID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("summary %q = %+v, %v; want %+v", want.ID, got, err, want)
		}
		if got.Archive == nil || got.ProjectCount == nil || *got.ProjectCount != 0 || got.FirstProjectName != nil {
			t.Fatalf("summary %q missing enriched baseline fields: %+v", want.ID, got)
		}
		if got.Result != nil {
			t.Fatalf("summary %q without confirmed root turn should not have result: %+v", want.ID, got.Result)
		}
		if want.ID == "target" {
			if got.PendingDialogsCount != 1 || got.QueuedCount != 1 || !got.HasUncertain ||
				!got.QueuePaused || got.ArchivedAt == nil || got.NodeID != "summary-node" {
				t.Fatalf("target summary lost populated fields: %+v", got)
			}
			if got.Archive.BlockedBy != domain.ArchiveBlockReasonDialog || !got.Archive.RequiresConfirmation || got.Archive.Revision <= 0 {
				t.Fatalf("target archive policy = %+v", got.Archive)
			}
		}
	}
	for _, id := range []string{"deleted", "missing"} {
		if _, err := st.GetShellSession(ctx, snapshot.NodeID, id); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("summary for %q: %v, want not found", id, err)
		}
	}
}

func TestShellUpsertsIncludeOnlyLiveOwner(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	owner, child, _ := reserveInbox(t, s)

	check := func(ids ...string) {
		t.Helper()
		snapshot, err := s.ListShellSnapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cards, err := s.ListShellUpserts(ctx, snapshot.NodeID, child.SessionID)
		if err != nil || len(cards) != len(ids) {
			t.Fatalf("got %d cards for %v: %v", len(cards), ids, err)
		}
		byID := make(map[string]domain.SessionSummary)
		for _, item := range snapshot.Items {
			byID[item.ID] = item
		}
		for i, id := range ids {
			want := byID[id]
			if !reflect.DeepEqual(cards[i], want) {
				t.Fatalf("card %d = %+v, snapshot = %+v", i, cards[i], want)
			}
		}
	}
	check(child.SessionID, owner.SessionID)
	if _, err := s.DeleteSession(ctx, owner.SessionID); err != nil {
		t.Fatal(err)
	}
	check(child.SessionID)
}

func TestShellSummaryArchivePolicyAndProjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t, WithNodeID("policy-node"))

	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "s-proj", Harness: "codex", Title: "Projects",
	}); err != nil {
		t.Fatal(err)
	}

	// Empty project list must report explicit 0 and nil firstProjectName.
	sum, err := st.GetShellSession(ctx, "policy-node", "s-proj")
	if err != nil {
		t.Fatal(err)
	}
	if sum.ProjectCount == nil || *sum.ProjectCount != 0 || sum.FirstProjectName != nil {
		t.Fatalf("empty projects summary: count=%v first=%v", sum.ProjectCount, sum.FirstProjectName)
	}
	if sum.Archive == nil || sum.Archive.Revision != 1 || sum.Archive.BlockedBy != "" || sum.Archive.RequiresConfirmation {
		t.Fatalf("clean session archive policy = %+v", sum.Archive)
	}

	// Attach projects with explicit AddedAt ordering matching ListSessionProjects (added_at ASC, name ASC).
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if _, _, err := st.AttachProject(ctx, "s-proj", domain.ProjectRef{
		Name: "zeta", CanonicalPath: "/tmp/zeta", Kind: domain.ProjectKindRepo, AddedAt: t0,
	}, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AttachProject(ctx, "s-proj", domain.ProjectRef{
		Name: "alpha", CanonicalPath: "/tmp/alpha", Kind: domain.ProjectKindRepo, AddedAt: t0,
	}, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AttachProject(ctx, "s-proj", domain.ProjectRef{
		Name: "earlier", CanonicalPath: "/tmp/earlier", Kind: domain.ProjectKindDir, AddedAt: t0.Add(-time.Minute),
	}, false); err != nil {
		t.Fatal(err)
	}

	projects, err := st.ListProjects(ctx, "s-proj")
	if err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "policy-node", "s-proj")
	if err != nil {
		t.Fatal(err)
	}
	if sum.ProjectCount == nil || *sum.ProjectCount != 3 || sum.FirstProjectName == nil || *sum.FirstProjectName != projects[0].Name || *sum.FirstProjectName != "earlier" {
		t.Fatalf("projects summary: count=%v first=%v listFirst=%q", sum.ProjectCount, sum.FirstProjectName, projects[0].Name)
	}

	// Enqueue runnable message -> blocked by queue, no confirmation warning.
	msg, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{SessionID: "s-proj", Text: "queued"})
	if err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "policy-node", "s-proj")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Archive.BlockedBy != domain.ArchiveBlockReasonQueue || sum.Archive.RequiresConfirmation {
		t.Fatalf("runnable queue policy = %+v", sum.Archive)
	}

	// Pause queue -> no longer blocked, but requires confirmation due to remaining non-runnable message.
	if _, err := st.SetQueuePaused(ctx, "s-proj", true); err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "policy-node", "s-proj")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Archive.BlockedBy != "" || !sum.Archive.RequiresConfirmation {
		t.Fatalf("paused queue policy = %+v", sum.Archive)
	}

	// Unpause and mark item oversized -> non-runnable item does not block, still requires confirmation.
	if _, err := st.SetQueuePaused(ctx, "s-proj", false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.writer.ExecContext(ctx, "UPDATE queued_messages SET state = 'oversized' WHERE id = ?", msg.ID); err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "policy-node", "s-proj")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Archive.BlockedBy != "" || !sum.Archive.RequiresConfirmation {
		t.Fatalf("oversized queue policy = %+v", sum.Archive)
	}

	// Active running status blocks with running.
	if _, _, err := st.UpdateSessionRuntime(ctx, "s-proj", domain.SessionStatusRunning, nil); err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "policy-node", "s-proj")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Archive.BlockedBy != domain.ArchiveBlockReasonRunning {
		t.Fatalf("running policy = %+v", sum.Archive)
	}

	// Active dispatching attempt beats running.
	lease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		AttemptID: "att-dispatch", SessionID: "s-proj", TurnID: "t-1", Mode: domain.InputModeSend, Text: "hi",
	})
	if err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "policy-node", "s-proj")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Archive.BlockedBy != domain.ArchiveBlockReasonDelivery {
		t.Fatalf("dispatching policy = %+v", sum.Archive)
	}

	// Live dialog beats delivery (both pending and answering).
	if _, err := st.OpenDialog(ctx, domain.Dialog{
		RequestID: "dlg-live", SessionID: "s-proj", Kind: "confirm",
	}); err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "policy-node", "s-proj")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Archive.BlockedBy != domain.ArchiveBlockReasonDialog {
		t.Fatalf("pending dialog policy = %+v", sum.Archive)
	}
	if _, err := st.writer.ExecContext(ctx, "UPDATE dialogs SET state = 'answering' WHERE request_id = 'dlg-live'"); err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "policy-node", "s-proj")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Archive.BlockedBy != domain.ArchiveBlockReasonDialog {
		t.Fatalf("answering dialog policy = %+v", sum.Archive)
	}

	// Verify reusable transaction helper matches GetShellSession.
	var txPolicy domain.ArchivePolicy
	if err := st.withReaderTx(ctx, func(q *db.Queries) error {
		var err error
		txPolicy, err = getArchivePolicyTx(ctx, q, "s-proj")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if txPolicy != *sum.Archive {
		t.Fatalf("getArchivePolicyTx = %+v, want %+v", txPolicy, *sum.Archive)
	}

	// Clean up delivery attempt and verify zero-event session gets revision 0.
	if _, err := st.FinishDelivery(ctx, lease.Attempt.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.writer.ExecContext(ctx, `
		INSERT INTO sessions (id, title, harness, status, created_at, updated_at)
		VALUES ('s-zero-seq', 'No Events', 'pi', 'idle', '2026-12-05T10:00:00Z', '2026-12-05T10:00:00Z')
	`); err != nil {
		t.Fatal(err)
	}
	zeroSum, err := st.GetShellSession(ctx, "policy-node", "s-zero-seq")
	if err != nil {
		t.Fatal(err)
	}
	if zeroSum.Archive == nil || zeroSum.Archive.Revision != 0 {
		t.Fatalf("zero-event session archive policy = %+v, want revision 0", zeroSum.Archive)
	}
	if zeroSum.StatusChangedAt == nil || !zeroSum.StatusChangedAt.Equal(zeroSum.UpdatedAt) {
		t.Fatalf("zero-event session statusChangedAt = %v, want fallback to updatedAt %v", zeroSum.StatusChangedAt, zeroSum.UpdatedAt)
	}
}

func TestShellSummaryStatusChangedAt(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	st := openTestStore(t, WithNodeID("age-node"), WithClock(func() time.Time { return now }))

	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "s-age",
		Harness:   "codex",
		Title:     "Initial",
	}); err != nil {
		t.Fatal(err)
	}
	createdAt := now

	sum, err := st.GetShellSession(ctx, "age-node", "s-age")
	if err != nil {
		t.Fatal(err)
	}
	if sum.StatusChangedAt == nil || !sum.StatusChangedAt.Equal(createdAt) {
		t.Fatalf("initial StatusChangedAt = %v, want %v", sum.StatusChangedAt, createdAt)
	}

	// Transition idle -> running updates StatusChangedAt.
	now = now.Add(5 * time.Minute)
	runningAt := now
	if _, _, err := st.UpdateSessionRuntime(ctx, "s-age", domain.SessionStatusRunning, nil); err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "age-node", "s-age")
	if err != nil {
		t.Fatal(err)
	}
	if sum.StatusChangedAt == nil || !sum.StatusChangedAt.Equal(runningAt) {
		t.Fatalf("running StatusChangedAt = %v, want %v", sum.StatusChangedAt, runningAt)
	}

	// Transition running -> idle updates StatusChangedAt to completion time.
	now = now.Add(10 * time.Minute)
	completedAt := now
	if _, _, err := st.UpdateSessionRuntime(ctx, "s-age", domain.SessionStatusIdle, nil); err != nil {
		t.Fatal(err)
	}

	// Non-status updates (rename, snooze, same-status nativeSessionID write) advance UpdatedAt
	// without overwriting StatusChangedAt.
	now = now.Add(2 * time.Hour)
	renamed := "Renamed after completion"
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-age",
		Title:     &renamed,
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Minute)
	nativeID := "native-1"
	if _, _, err := st.UpdateSessionRuntime(ctx, "s-age", domain.SessionStatusIdle, &nativeID); err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "age-node", "s-age")
	if err != nil {
		t.Fatal(err)
	}
	if !sum.UpdatedAt.Equal(now) {
		t.Fatalf("UpdatedAt = %v, want %v", sum.UpdatedAt, now)
	}
	if sum.StatusChangedAt == nil || !sum.StatusChangedAt.Equal(completedAt) {
		t.Fatalf("StatusChangedAt after metadata/same-status updates = %v, want preserved %v", sum.StatusChangedAt, completedAt)
	}

	// RevokeLaunchCommand on running transitions to stopping and advances StatusChangedAt;
	// repeating it while already stopping preserves the stopping timestamp.
	now = now.Add(15 * time.Minute)
	if _, _, err := st.UpdateSessionRuntime(ctx, "s-age", domain.SessionStatusRunning, nil); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Minute)
	stoppingAt := now
	if _, err := st.RevokeLaunchCommand(ctx, "s-age", nil, true, nil); err != nil {
		t.Fatal(err)
	}
	now = now.Add(4 * time.Minute)
	if _, err := st.RevokeLaunchCommand(ctx, "s-age", nil, true, nil); err != nil {
		t.Fatal(err)
	}
	sum, err = st.GetShellSession(ctx, "age-node", "s-age")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Status != domain.SessionStatusStopping {
		t.Fatalf("status = %q, want stopping", sum.Status)
	}
	if sum.StatusChangedAt == nil || !sum.StatusChangedAt.Equal(stoppingAt) {
		t.Fatalf("StatusChangedAt after repeated stop = %v, want %v", sum.StatusChangedAt, stoppingAt)
	}

	// Startup recovery marks active sessions interrupted and advances StatusChangedAt.
	now = now.Add(20 * time.Minute)
	interruptedAt := now
	if _, err := st.MarkInflightUncertain(ctx); err != nil {
		t.Fatal(err)
	}
	snap, err := st.ListShellSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Items) != 1 || snap.Items[0].Status != domain.SessionStatusInterrupted {
		t.Fatalf("snapshot items after recovery = %+v", snap.Items)
	}
	if snap.Items[0].StatusChangedAt == nil || !snap.Items[0].StatusChangedAt.Equal(interruptedAt) {
		t.Fatalf("recovered StatusChangedAt = %v, want %v", snap.Items[0].StatusChangedAt, interruptedAt)
	}
}
