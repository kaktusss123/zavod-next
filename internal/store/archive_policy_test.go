package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func boolRef(v bool) *bool    { return &v }
func strRef(v string) *string { return &v }

func mustArchiveRevision(t *testing.T, st *Store, sessionID string) int64 {
	t.Helper()
	sum, err := st.GetShellSession(context.Background(), "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession(%s): %v", sessionID, err)
	}
	if sum.Archive == nil {
		t.Fatalf("session %s missing archive policy", sessionID)
	}
	return sum.Archive.Revision
}

func assertArchiveStateBothProjections(t *testing.T, st *Store, sessionID string, wantArchived bool) {
	t.Helper()
	ctx := context.Background()
	sess, err := st.GetSession(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetSession(%s): %v", sessionID, err)
	}
	if (sess.ArchivedAt != nil) != wantArchived {
		t.Fatalf("GetSession(%s).ArchivedAt=%v, want archived=%v", sessionID, sess.ArchivedAt, wantArchived)
	}
	sum, err := st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession(%s): %v", sessionID, err)
	}
	if (sum.ArchivedAt != nil) != wantArchived {
		t.Fatalf("GetShellSession(%s).ArchivedAt=%v, want archived=%v", sessionID, sum.ArchivedAt, wantArchived)
	}
}

func TestStorePatchSessionGuardedAndLegacyArchivePolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t, WithNodeID("node-1"))

	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "s-clean", Harness: "codex", Title: "Clean",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Guarded hide with stale revision fails with ErrConflict.
	rev := mustArchiveRevision(t, st, "s-clean")
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-clean",
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action:           domain.GuardedArchiveActionHide,
			ExpectedRevision: rev + 10,
		},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale hide err = %v, want ErrConflict", err)
	}
	assertArchiveStateBothProjections(t, st, "s-clean", false)

	// 2. Guarded hide with exact revision succeeds and returns exact ArchiveRevision.
	hidden, hideEv, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-clean",
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action:           domain.GuardedArchiveActionHide,
			ExpectedRevision: rev,
		},
	})
	if err != nil {
		t.Fatalf("guarded hide: %v", err)
	}
	if hidden.ArchivedAt == nil || hidden.ArchiveRevision == nil || *hidden.ArchiveRevision != hideEv.Seq {
		t.Fatalf("hidden session = %+v, ev.Seq=%d", hidden, hideEv.Seq)
	}
	assertArchiveStateBothProjections(t, st, "s-clean", true)

	// 3. Conditional restore with stale revision fails; with exact ArchiveRevision succeeds.
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-clean",
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action:           domain.GuardedArchiveActionRestore,
			ExpectedRevision: rev,
		},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale restore err = %v, want ErrConflict", err)
	}
	restored, resEv, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-clean",
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action:           domain.GuardedArchiveActionRestore,
			ExpectedRevision: *hidden.ArchiveRevision,
		},
	})
	if err != nil {
		t.Fatalf("guarded restore: %v", err)
	}
	if restored.ArchivedAt != nil || restored.ArchiveRevision == nil || *restored.ArchiveRevision != resEv.Seq {
		t.Fatalf("restored session = %+v, ev.Seq=%d", restored, resEv.Seq)
	}
	assertArchiveStateBothProjections(t, st, "s-clean", false)

	// 4. Legacy archived=true + title on clean idle session keeps compatibility.
	legacy, legacyEv, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-clean",
		Title:     strRef("Renamed Legacy"),
		Archived:  boolRef(true),
	})
	if err != nil {
		t.Fatalf("legacy hide with title: %v", err)
	}
	if legacy.Title != "Renamed Legacy" || legacy.ArchivedAt == nil || legacy.ArchiveRevision == nil || *legacy.ArchiveRevision != legacyEv.Seq {
		t.Fatalf("legacy hide result = %+v", legacy)
	}
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-clean",
		Archived:  boolRef(false),
	}); err != nil {
		t.Fatalf("legacy restore: %v", err)
	}

	// 5. Blocked states reject both guarded (even with confirm=true) and legacy archived=true.
	if _, _, err := st.UpdateSessionRuntime(ctx, "s-clean", domain.SessionStatusRunning, nil); err != nil {
		t.Fatal(err)
	}
	runRev := mustArchiveRevision(t, st, "s-clean")
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-clean",
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action:           domain.GuardedArchiveActionHide,
			ExpectedRevision: runRev,
			Confirm:          true,
		},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("running guarded hide err = %v, want ErrConflict", err)
	}
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-clean",
		Title:     strRef("Must Rollback"),
		Archived:  boolRef(true),
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("running legacy hide err = %v, want ErrConflict", err)
	}
	cur, err := st.GetSession(ctx, "s-clean")
	if err != nil || cur.Title != "Renamed Legacy" || cur.ArchivedAt != nil {
		t.Fatalf("rejected legacy hide mutated session: %+v (%v)", cur, err)
	}
	if _, _, err := st.UpdateSessionRuntime(ctx, "s-clean", domain.SessionStatusIdle, nil); err != nil {
		t.Fatal(err)
	}

	// 6. Warning state: paused queue with queued item + historical uncertain.
	// Legacy archived=true and guarded hide without confirm must fail with ErrConflict;
	// guarded hide with confirm=true succeeds without mutating queue, pause, or uncertain state.
	msg, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{SessionID: "s-clean", Text: "hold me"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetQueuePaused(ctx, "s-clean", true); err != nil {
		t.Fatal(err)
	}
	lease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		AttemptID: "att-unc", SessionID: "s-clean", TurnID: "t-unc", Mode: domain.InputModeSend, Text: "maybe",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishDelivery(ctx, lease.Attempt.AttemptID, domain.DeliveryStateUncertain, "drop"); err != nil {
		t.Fatal(err)
	}

	queuedBeforeArchive, err := st.GetQueuedMessage(ctx, "s-clean", msg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if queuedBeforeArchive.State != domain.QueuedMessageStateQueued {
		t.Fatalf("expected queued message state %q under global queue pause, got %q", domain.QueuedMessageStateQueued, queuedBeforeArchive.State)
	}

	warnRev := mustArchiveRevision(t, st, "s-clean")
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-clean",
		Archived:  boolRef(true),
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("warning legacy hide err = %v, want ErrConflict", err)
	}
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-clean",
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action:           domain.GuardedArchiveActionHide,
			ExpectedRevision: warnRev,
		},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("warning unconfirmed guarded hide err = %v, want ErrConflict", err)
	}
	confirmed, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-clean",
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action:           domain.GuardedArchiveActionHide,
			ExpectedRevision: warnRev,
			Confirm:          true,
		},
	})
	if err != nil {
		t.Fatalf("confirmed warning hide: %v", err)
	}
	if confirmed.ArchivedAt == nil || !confirmed.QueuePaused || !confirmed.HasUncertain {
		t.Fatalf("confirmed hide altered flags: %+v", confirmed)
	}
	stillQueued, err := st.GetQueuedMessage(ctx, "s-clean", msg.ID)
	if err != nil {
		t.Fatalf("GetQueuedMessage after archive: %v", err)
	}
	if !reflect.DeepEqual(stillQueued, queuedBeforeArchive) {
		t.Fatalf("confirmed hide altered queued item: got %+v, want %+v", stillQueued, queuedBeforeArchive)
	}
}

func TestStoreAtomicUnarchiveAndRestoredFromArchiveFlag(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t, WithNodeID("node-1"))

	createAndArchive := func(id string) {
		t.Helper()
		if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{SessionID: id, Harness: "codex", Title: id}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, Archived: boolRef(true)}); err != nil {
			t.Fatal(err)
		}
		assertArchiveStateBothProjections(t, st, id, true)
	}

	// 1. Fresh BeginDirectInput unarchives and marks MessageEventPayload.RestoredFromArchive=true;
	// replaying the same command after re-archiving does NOT unarchive.
	createAndArchive("s-direct")
	lease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-direct-1", BodyHash: "hash-1", SessionID: "s-direct",
		TurnID: "turn-1", AttemptID: "att-1", Mode: domain.InputModeSend, Text: "hello",
	})
	if err != nil || lease.Replayed || lease.Event == nil {
		t.Fatalf("BeginDirectInput: lease=%+v err=%v", lease, err)
	}
	var msgPayload domain.MessageEventPayload
	if err := json.Unmarshal(lease.Event.PayloadJSON, &msgPayload); err != nil || !msgPayload.RestoredFromArchive {
		t.Fatalf("direct input RestoredFromArchive=%v err=%v", msgPayload.RestoredFromArchive, err)
	}
	assertArchiveStateBothProjections(t, st, "s-direct", false)

	// Finish delivery, archive again, then replay old command -> must stay archived.
	if _, err := st.FinishDelivery(ctx, lease.Attempt.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{SessionID: "s-direct", Archived: boolRef(true)}); err != nil {
		t.Fatal(err)
	}
	replayed, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-direct-1", BodyHash: "hash-1", SessionID: "s-direct",
		TurnID: "turn-2", AttemptID: "att-2", Mode: domain.InputModeSend, Text: "hello",
	})
	if err != nil || !replayed.Replayed {
		t.Fatalf("expected direct replay, got %+v err=%v", replayed, err)
	}
	assertArchiveStateBothProjections(t, st, "s-direct", true)

	// Technical tail (AppendEvents) after archive must NOT unarchive.
	rawTail, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	if _, err := st.AppendEvents(ctx, "s-direct", []domain.NewStreamEvent{{
		TurnID: "turn-1", Kind: domain.StreamEventKindTurn, PayloadJSON: rawTail,
	}}); err != nil {
		t.Fatal(err)
	}
	assertArchiveStateBothProjections(t, st, "s-direct", true)

	// 2. Fresh EnqueueMessage unarchives even when queue is paused; replay does NOT unarchive.
	createAndArchive("s-enq")
	if _, err := st.SetQueuePaused(ctx, "s-enq", true); err != nil {
		t.Fatal(err)
	}
	assertArchiveStateBothProjections(t, st, "s-enq", true)
	_, _, enqEv, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-enq-1", BodyHash: "h-enq", SessionID: "s-enq", Text: "queued while paused",
	})
	if err != nil || enqEv == nil {
		t.Fatalf("EnqueueMessage: ev=%v err=%v", enqEv, err)
	}
	var qPayload domain.QueueEventPayload
	if err := json.Unmarshal(enqEv.PayloadJSON, &qPayload); err != nil || !qPayload.RestoredFromArchive {
		t.Fatalf("enqueue RestoredFromArchive=%v err=%v", qPayload.RestoredFromArchive, err)
	}
	assertArchiveStateBothProjections(t, st, "s-enq", false)

	// Confirm-archive with paused item, then replay old enqueue -> stays archived.
	enqRev := mustArchiveRevision(t, st, "s-enq")
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-enq",
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: enqRev, Confirm: true,
		},
	}); err != nil {
		t.Fatal(err)
	}
	_, receipt, replayEv, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-enq-1", BodyHash: "h-enq", SessionID: "s-enq", Text: "queued while paused",
	})
	if err != nil || receipt == nil || replayEv != nil {
		t.Fatalf("expected enqueue replay, got receipt=%v ev=%v err=%v", receipt, replayEv, err)
	}
	assertArchiveStateBothProjections(t, st, "s-enq", true)

	// 3. Resume runnable queue unarchives; resume empty or non-runnable queue does NOT unarchive.
	resEv, err := st.SetQueuePaused(ctx, "s-enq", false)
	if err != nil {
		t.Fatal(err)
	}
	var resPayload domain.QueueEventPayload
	if err := json.Unmarshal(resEv.PayloadJSON, &resPayload); err != nil || !resPayload.RestoredFromArchive {
		t.Fatalf("resume runnable RestoredFromArchive=%v err=%v", resPayload.RestoredFromArchive, err)
	}
	assertArchiveStateBothProjections(t, st, "s-enq", false)

	createAndArchive("s-empty-resume")
	if _, err := st.SetQueuePaused(ctx, "s-empty-resume", true); err != nil {
		t.Fatal(err)
	}
	emptyResEv, err := st.SetQueuePaused(ctx, "s-empty-resume", false)
	if err != nil {
		t.Fatal(err)
	}
	var emptyResPayload domain.QueueEventPayload
	if err := json.Unmarshal(emptyResEv.PayloadJSON, &emptyResPayload); err != nil || emptyResPayload.RestoredFromArchive {
		t.Fatalf("empty resume RestoredFromArchive=%v err=%v, want false", emptyResPayload.RestoredFromArchive, err)
	}
	assertArchiveStateBothProjections(t, st, "s-empty-resume", true)

	// 4. UpdateQueuedMessage transitioning oversized -> queued unarchives; oversized -> paused does NOT.
	createAndArchive("s-oversized")
	bigMsg, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{SessionID: "s-oversized", Text: "too big"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.writer.ExecContext(ctx, "UPDATE queued_messages SET state = 'oversized' WHERE id = ?", bigMsg.ID); err != nil {
		t.Fatal(err)
	}
	ovRev := mustArchiveRevision(t, st, "s-oversized")
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "s-oversized",
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: ovRev, Confirm: true,
		},
	}); err != nil {
		t.Fatal(err)
	}
	_, updEv, err := st.UpdateQueuedMessage(ctx, "s-oversized", bigMsg.ID, "fits now")
	if err != nil {
		t.Fatal(err)
	}
	var updPayload domain.QueueEventPayload
	if err := json.Unmarshal(updEv.PayloadJSON, &updPayload); err != nil || !updPayload.RestoredFromArchive {
		t.Fatalf("oversized->queued RestoredFromArchive=%v err=%v", updPayload.RestoredFromArchive, err)
	}
	assertArchiveStateBothProjections(t, st, "s-oversized", false)

	// 5. ClaimNextQueuedForDispatch unarchives a legacy-archived session with a queued item.
	if _, err := st.writer.ExecContext(ctx, "UPDATE sessions SET archived_at = updated_at WHERE id = 's-oversized'"); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimNextQueuedForDispatch(ctx, "s-oversized")
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNextQueuedForDispatch: lease=%v err=%v", claimed, err)
	}
	var claimPayload domain.QueueEventPayload
	if err := json.Unmarshal(claimed.Event.PayloadJSON, &claimPayload); err != nil || !claimPayload.RestoredFromArchive {
		t.Fatalf("claim RestoredFromArchive=%v err=%v", claimPayload.RestoredFromArchive, err)
	}
	var claimMsg domain.MessageEventPayload
	if err := json.Unmarshal(claimed.MessageEvent.PayloadJSON, &claimMsg); err != nil || claimMsg.RestoredFromArchive {
		t.Fatalf("claim message must not duplicate RestoredFromArchive: %+v (%v)", claimMsg, err)
	}
	assertArchiveStateBothProjections(t, st, "s-oversized", false)

	// 6. OpenDialog unarchives and sets DialogEventPayload.RestoredFromArchive=true.
	createAndArchive("s-dialog")
	dlgEv, err := st.OpenDialog(ctx, domain.Dialog{RequestID: "req-wake", SessionID: "s-dialog", Kind: "confirm"})
	if err != nil {
		t.Fatal(err)
	}
	var dlgPayload domain.DialogEventPayload
	if err := json.Unmarshal(dlgEv.PayloadJSON, &dlgPayload); err != nil || !dlgPayload.RestoredFromArchive {
		t.Fatalf("dialog RestoredFromArchive=%v err=%v", dlgPayload.RestoredFromArchive, err)
	}
	assertArchiveStateBothProjections(t, st, "s-dialog", false)
}
