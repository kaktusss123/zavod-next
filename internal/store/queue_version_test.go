package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestQueuedMessageVersionedUpdateAndDeleteRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	for _, id := range []string{"sess-a", "sess-b"} {
		if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: id,
			Title:     "Session " + id,
			Harness:   "codex",
		}); err != nil {
			t.Fatalf("CreateSession(%s): %v", id, err)
		}
	}

	msgA, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-a-1",
		BodyHash:  "hash-a-1",
		SessionID: "sess-a",
		Text:      "initial text",
	})
	if err != nil {
		t.Fatalf("EnqueueMessage: %v", err)
	}

	// Invalid versions return ErrBadRequest.
	for _, badVersion := range []int64{0, -1, -42} {
		if _, _, err := s.UpdateQueuedMessageVersion(ctx, "sess-a", msgA.ID, badVersion, "nope"); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("UpdateQueuedMessageVersion(%d) err = %v, want ErrBadRequest", badVersion, err)
		}
		if _, err := s.DeleteQueuedMessageVersion(ctx, "sess-a", msgA.ID, badVersion); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("DeleteQueuedMessageVersion(%d) err = %v, want ErrBadRequest", badVersion, err)
		}
	}

	// Wrong session and missing objects return ErrNotFound without touching sess-a's row.
	if _, _, err := s.UpdateQueuedMessageVersion(ctx, "sess-b", msgA.ID, 1, "cross-session"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-session update err = %v, want ErrNotFound", err)
	}
	if _, err := s.DeleteQueuedMessageVersion(ctx, "sess-b", msgA.ID, 1); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-session delete err = %v, want ErrNotFound", err)
	}
	if _, _, err := s.UpdateQueuedMessageVersion(ctx, "sess-a", "missing-msg", 1, "x"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing message update err = %v, want ErrNotFound", err)
	}
	if _, err := s.DeleteQueuedMessageVersion(ctx, "sess-a", "missing-msg", 1); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing message delete err = %v, want ErrNotFound", err)
	}

	// Same-text edit with matching version still increments version and invalidates old version.
	sameEdit, ev, err := s.UpdateQueuedMessageVersion(ctx, "sess-a", msgA.ID, 1, "initial text")
	if err != nil {
		t.Fatalf("same-text versioned update: %v", err)
	}
	if sameEdit.Version != 2 || sameEdit.Text != "initial text" || sameEdit.IntakeCommandID != "cmd-a-1" || ev.Kind != domain.StreamEventKindQueue {
		t.Fatalf("unexpected same-text update result: msg=%+v ev=%+v", sameEdit, ev)
	}
	if _, _, err := s.UpdateQueuedMessageVersion(ctx, "sess-a", msgA.ID, 1, "stale"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale version update err = %v, want ErrConflict", err)
	}
	if _, err := s.DeleteQueuedMessageVersion(ctx, "sess-a", msgA.ID, 1); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale version delete err = %v, want ErrConflict", err)
	}

	// Edit to new text at version 2 -> version 3; replay of original enqueue does not roll back.
	edited, _, err := s.UpdateQueuedMessageVersion(ctx, "sess-a", msgA.ID, 2, "updated text")
	if err != nil {
		t.Fatalf("versioned update v2->v3: %v", err)
	}
	if edited.Version != 3 || edited.Text != "updated text" || edited.IntakeCommandID != "cmd-a-1" {
		t.Fatalf("unexpected v3 message: %+v", edited)
	}
	replayed, receipt, replayEv, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-a-1",
		BodyHash:  "hash-a-1",
		SessionID: "sess-a",
		Text:      "initial text",
	})
	if err != nil || receipt == nil || replayEv != nil || replayed.Version != 1 || replayed.Text != "initial text" {
		t.Fatalf("unexpected replay result: msg=%+v receipt=%v ev=%v err=%v", replayed, receipt, replayEv, err)
	}
	current, err := s.GetQueuedMessage(ctx, "sess-a", msgA.ID)
	if err != nil || current.Version != 3 || current.Text != "updated text" {
		t.Fatalf("replay must not roll back edited row: %+v, err=%v", current, err)
	}

	// Oversized row: archiving requires explicit confirmation; stale version fails with 409,
	// and matching version transitions to queued and restores archive.
	if _, err := s.writer.ExecContext(ctx, "UPDATE queued_messages SET state = 'oversized' WHERE id = ?", msgA.ID); err != nil {
		t.Fatalf("mark oversized: %v", err)
	}
	rev := mustArchiveRevision(t, s, "sess-a")
	if _, _, err := s.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "sess-a",
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action:           domain.GuardedArchiveActionHide,
			ExpectedRevision: rev,
		},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("unconfirmed archive of sess-a with oversized item err = %v, want ErrConflict", err)
	}
	if _, _, err := s.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "sess-a",
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action:           domain.GuardedArchiveActionHide,
			ExpectedRevision: rev,
			Confirm:          true,
		},
	}); err != nil {
		t.Fatalf("confirmed archive sess-a: %v", err)
	}
	if _, _, err := s.UpdateQueuedMessageVersion(ctx, "sess-a", msgA.ID, 2, "too old"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale oversized update err = %v, want ErrConflict", err)
	}
	recovered, _, err := s.UpdateQueuedMessageVersion(ctx, "sess-a", msgA.ID, 3, "fits now")
	if err != nil {
		t.Fatalf("matching oversized update: %v", err)
	}
	if recovered.Version != 4 || recovered.State != domain.QueuedMessageStateQueued || recovered.Text != "fits now" {
		t.Fatalf("unexpected recovered oversized message: %+v", recovered)
	}
	sessAfter, err := s.GetSession(ctx, "sess-a")
	if err != nil || sessAfter.ArchivedAt != nil {
		t.Fatalf("expected sess-a restored from archive when oversized became runnable, got %+v err=%v", sessAfter, err)
	}

	// Blocked row: versioned edit returns ErrConflict; versioned delete requires matching version.
	if _, err := s.writer.ExecContext(ctx, "UPDATE queued_messages SET state = 'blocked' WHERE id = ?", msgA.ID); err != nil {
		t.Fatalf("mark blocked: %v", err)
	}
	if _, _, err := s.UpdateQueuedMessageVersion(ctx, "sess-a", msgA.ID, 4, "blocked edit"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("blocked update err = %v, want ErrConflict", err)
	}
	if _, err := s.DeleteQueuedMessageVersion(ctx, "sess-a", msgA.ID, 3); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("blocked stale delete err = %v, want ErrConflict", err)
	}
	if _, err := s.DeleteQueuedMessageVersion(ctx, "sess-a", msgA.ID, 4); err != nil {
		t.Fatalf("blocked matching delete: %v", err)
	}
	if _, err := s.GetQueuedMessage(ctx, "sess-a", msgA.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected deleted blocked message to be gone, got err=%v", err)
	}

	// Dispatching and uncertain rules with versioned mutations.
	msgD, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-a-2",
		BodyHash:  "hash-a-2",
		SessionID: "sess-a",
		Text:      "dispatch me",
	})
	if err != nil {
		t.Fatalf("EnqueueMessage #2: %v", err)
	}
	lease, err := s.ClaimNextQueuedForDispatch(ctx, "sess-a")
	if err != nil || lease == nil || lease.Message.ID != msgD.ID {
		t.Fatalf("ClaimNextQueuedForDispatch: lease=%+v err=%v", lease, err)
	}
	if _, _, err := s.UpdateQueuedMessageVersion(ctx, "sess-a", msgD.ID, 1, "edit while dispatching"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("dispatching update err = %v, want ErrConflict", err)
	}
	if _, err := s.DeleteQueuedMessageVersion(ctx, "sess-a", msgD.ID, 1); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("dispatching delete err = %v, want ErrConflict", err)
	}
	if _, err := s.FinishDelivery(ctx, lease.AttemptID, domain.DeliveryStateUncertain, "eof"); err != nil {
		t.Fatalf("FinishDelivery(uncertain): %v", err)
	}
	if _, _, err := s.UpdateQueuedMessageVersion(ctx, "sess-a", msgD.ID, 1, "edit uncertain"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("uncertain update err = %v, want ErrConflict", err)
	}
	if _, err := s.DeleteQueuedMessageVersion(ctx, "sess-a", msgD.ID, 2); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("uncertain stale delete err = %v, want ErrConflict", err)
	}
	if _, err := s.DeleteQueuedMessageVersion(ctx, "sess-a", msgD.ID, 1); err != nil {
		t.Fatalf("uncertain matching delete: %v", err)
	}
}

func TestQueuedMessageVersionedRacesWithDeleteAndClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-race",
		Title:     "Queue Races",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. Concurrent edit(v1) vs edit(v1): exactly one wins.
	for i := range 10 {
		msg, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
			CommandID: fmt.Sprintf("race-ee-%d", i),
			BodyHash:  fmt.Sprintf("hash-ee-%d", i),
			SessionID: "sess-race",
			Text:      "orig",
		})
		if err != nil {
			t.Fatalf("enqueue ee %d: %v", i, err)
		}
		start := make(chan struct{})
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for j := range 2 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				_, _, errs[idx] = s.UpdateQueuedMessageVersion(ctx, "sess-race", msg.ID, 1, fmt.Sprintf("edit-%d", idx))
			}(j)
		}
		close(start)
		wg.Wait()

		var okCount, conflictCount int
		for _, err := range errs {
			switch {
			case err == nil:
				okCount++
			case errors.Is(err, domain.ErrConflict):
				conflictCount++
			default:
				t.Fatalf("ee iter %d unexpected err: %v", i, err)
			}
		}
		if okCount != 1 || conflictCount != 1 {
			t.Fatalf("ee iter %d: ok=%d conflict=%d, want 1 and 1", i, okCount, conflictCount)
		}
		if _, err := s.DeleteQueuedMessageVersion(ctx, "sess-race", msg.ID, 2); err != nil {
			t.Fatalf("cleanup ee %d: %v", i, err)
		}
	}

	// 2. Concurrent edit(v1) vs delete(v1): exactly one wins with deterministic conflict/not_found outcome.
	for i := range 10 {
		msg, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
			CommandID: fmt.Sprintf("race-ed-%d", i),
			BodyHash:  fmt.Sprintf("hash-ed-%d", i),
			SessionID: "sess-race",
			Text:      "orig",
		})
		if err != nil {
			t.Fatalf("enqueue ed %d: %v", i, err)
		}
		start := make(chan struct{})
		var editErr, delErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, _, editErr = s.UpdateQueuedMessageVersion(ctx, "sess-race", msg.ID, 1, "edited")
		}()
		go func() {
			defer wg.Done()
			<-start
			_, delErr = s.DeleteQueuedMessageVersion(ctx, "sess-race", msg.ID, 1)
		}()
		close(start)
		wg.Wait()

		switch {
		case editErr == nil:
			if !errors.Is(delErr, domain.ErrConflict) {
				t.Fatalf("ed iter %d: edit won, delete err = %v, want ErrConflict", i, delErr)
			}
			saved, err := s.GetQueuedMessage(ctx, "sess-race", msg.ID)
			if err != nil || saved.Version != 2 || saved.Text != "edited" {
				t.Fatalf("ed iter %d: unexpected saved row after edit win: %+v, err=%v", i, saved, err)
			}
			if _, err := s.DeleteQueuedMessageVersion(ctx, "sess-race", msg.ID, 2); err != nil {
				t.Fatalf("cleanup ed %d: %v", i, err)
			}
		case delErr == nil:
			if !errors.Is(editErr, domain.ErrNotFound) {
				t.Fatalf("ed iter %d: delete won, edit err = %v, want ErrNotFound", i, editErr)
			}
		default:
			t.Fatalf("ed iter %d: neither edit nor delete won: editErr=%v delErr=%v", i, editErr, delErr)
		}
	}

	// 3. Concurrent edit(v1) vs ClaimNextQueuedForDispatch.
	for i := range 10 {
		msg, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
			CommandID: fmt.Sprintf("race-ec-%d", i),
			BodyHash:  fmt.Sprintf("hash-ec-%d", i),
			SessionID: "sess-race",
			Text:      "v1-text",
		})
		if err != nil {
			t.Fatalf("enqueue ec %d: %v", i, err)
		}
		start := make(chan struct{})
		var (
			editErr  error
			lease    *domain.QueuedDispatchLease
			claimErr error
			wg       sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, _, editErr = s.UpdateQueuedMessageVersion(ctx, "sess-race", msg.ID, 1, "v2-text")
		}()
		go func() {
			defer wg.Done()
			<-start
			lease, claimErr = s.ClaimNextQueuedForDispatch(ctx, "sess-race")
		}()
		close(start)
		wg.Wait()

		if claimErr != nil || lease == nil {
			t.Fatalf("ec iter %d: claim failed: lease=%+v err=%v", i, lease, claimErr)
		}
		switch {
		case editErr == nil:
			if lease.Message.Version != 2 || lease.Message.Text != "v2-text" {
				t.Fatalf("ec iter %d: edit succeeded before claim, got claimed=%+v", i, lease.Message)
			}
		case errors.Is(editErr, domain.ErrConflict):
			if lease.Message.Version != 1 || lease.Message.Text != "v1-text" {
				t.Fatalf("ec iter %d: claim won before edit, got claimed=%+v", i, lease.Message)
			}
		default:
			t.Fatalf("ec iter %d: unexpected editErr=%v", i, editErr)
		}
		if _, err := s.FinishDelivery(ctx, lease.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
			t.Fatalf("cleanup ec %d: %v", i, err)
		}
	}

	// 4. Concurrent delete(v1) vs ClaimNextQueuedForDispatch.
	for i := range 10 {
		msg, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
			CommandID: fmt.Sprintf("race-dc-%d", i),
			BodyHash:  fmt.Sprintf("hash-dc-%d", i),
			SessionID: "sess-race",
			Text:      "delete-or-claim",
		})
		if err != nil {
			t.Fatalf("enqueue dc %d: %v", i, err)
		}
		start := make(chan struct{})
		var (
			delErr   error
			lease    *domain.QueuedDispatchLease
			claimErr error
			wg       sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, delErr = s.DeleteQueuedMessageVersion(ctx, "sess-race", msg.ID, 1)
		}()
		go func() {
			defer wg.Done()
			<-start
			lease, claimErr = s.ClaimNextQueuedForDispatch(ctx, "sess-race")
		}()
		close(start)
		wg.Wait()

		if claimErr != nil {
			t.Fatalf("dc iter %d: claim err=%v", i, claimErr)
		}
		switch {
		case delErr == nil:
			if lease != nil {
				t.Fatalf("dc iter %d: both delete and claim succeeded: lease=%+v", i, lease)
			}
		case errors.Is(delErr, domain.ErrConflict):
			if lease == nil || lease.Message.ID != msg.ID {
				t.Fatalf("dc iter %d: delete conflicted without claim: lease=%+v", i, lease)
			}
			if _, err := s.FinishDelivery(ctx, lease.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
				t.Fatalf("cleanup dc %d: %v", i, err)
			}
		default:
			t.Fatalf("dc iter %d: unexpected delErr=%v", i, delErr)
		}
	}
}
