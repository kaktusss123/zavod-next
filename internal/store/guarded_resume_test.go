package store

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestResumeQueueGuardedCursorRulesAndNoMutationOnConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	meta, err := s.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}

	for _, id := range []string{"sess-a", "sess-b"} {
		if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: id,
			Title:     "Session " + id,
			Harness:   "codex",
		}); err != nil {
			t.Fatalf("CreateSession(%s): %v", id, err)
		}
	}

	// 1. Validation rejects missing/invalid fields before any DB write.
	for _, bad := range []domain.ResumeQueueGuardedCmd{
		{SessionID: "", NodeEpoch: meta.NodeEpoch, Seq: 1},
		{SessionID: "sess-a", NodeEpoch: "", Seq: 1},
		{SessionID: "sess-a", NodeEpoch: " " + meta.NodeEpoch + " ", Seq: 1},
		{SessionID: "sess-a", NodeEpoch: meta.NodeEpoch, Seq: 0},
		{SessionID: "sess-a", NodeEpoch: meta.NodeEpoch, Seq: -5},
	} {
		if _, err := s.ResumeQueueGuarded(ctx, bad); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("ResumeQueueGuarded(%+v) err = %v, want ErrBadRequest", bad, err)
		}
	}

	// 2. Missing session returns ErrNotFound.
	if _, err := s.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: "missing-session",
		NodeEpoch: meta.NodeEpoch,
		Seq:       1,
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing session err = %v, want ErrNotFound", err)
	}

	// 3. Unpaused session returns ErrConflict.
	snapUnpaused, err := s.ReadSessionSnapshot(ctx, "sess-a")
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	if _, err := s.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: "sess-a",
		NodeEpoch: meta.NodeEpoch,
		Seq:       snapUnpaused.Seq,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("unpaused session err = %v, want ErrConflict", err)
	}

	// Pause sess-a via Stop (RevokeLaunch) and enqueue a paused item, then archive sess-a
	// so we can verify conflicts leave queue, archive, and events untouched.
	if _, err := s.RevokeLaunch(ctx, "sess-a", nil, true); err != nil {
		t.Fatalf("RevokeLaunch #1: %v", err)
	}
	queuedMsg, _, enqEv, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-q-1",
		BodyHash:  "hash-q-1",
		SessionID: "sess-a",
		Text:      "pending while paused",
	})
	if err != nil || enqEv == nil || queuedMsg.State != domain.QueuedMessageStatePaused {
		t.Fatalf("EnqueueMessage paused: msg=%+v ev=%v err=%v", queuedMsg, enqEv, err)
	}
	rev := mustArchiveRevision(t, s, "sess-a")
	archivedSess, archiveEv, err := s.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "sess-a",
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action:           domain.GuardedArchiveActionHide,
			ExpectedRevision: rev,
			Confirm:          true,
		},
	})
	if err != nil || archivedSess.ArchivedAt == nil {
		t.Fatalf("archive sess-a: sess=%+v err=%v", archivedSess, err)
	}

	assertUnchanged := func(t *testing.T, wantSeq int64) {
		t.Helper()
		snap, err := s.ReadSessionSnapshot(ctx, "sess-a")
		if err != nil {
			t.Fatalf("ReadSessionSnapshot: %v", err)
		}
		if !snap.Session.QueuePaused {
			t.Fatalf("conflict mutated queuePaused to false")
		}
		if snap.Session.ArchivedAt == nil {
			t.Fatalf("conflict cleared archivedAt")
		}
		if snap.Seq != wantSeq {
			t.Fatalf("conflict advanced snapshot seq from %d to %d", wantSeq, snap.Seq)
		}
		msg, err := s.GetQueuedMessage(ctx, "sess-a", queuedMsg.ID)
		if err != nil || msg.State != domain.QueuedMessageStatePaused {
			t.Fatalf("conflict mutated queued message: %+v err=%v", msg, err)
		}
	}

	// 4. Wrong nodeEpoch and future seq return ErrConflict without mutations.
	if _, err := s.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: "sess-a",
		NodeEpoch: "wrong-epoch",
		Seq:       archiveEv.Seq,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("wrong epoch err = %v, want ErrConflict", err)
	}
	assertUnchanged(t, archiveEv.Seq)

	if _, err := s.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: "sess-a",
		NodeEpoch: meta.NodeEpoch,
		Seq:       archiveEv.Seq + 1,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("future seq err = %v, want ErrConflict", err)
	}
	assertUnchanged(t, archiveEv.Seq)

	// 5. Repeated RevokeLaunch while already paused with no process appends a session event
	// and invalidates the previous cursor.
	cursorBeforeRepeatStop := archiveEv.Seq
	repeatStopEvs, err := s.RevokeLaunch(ctx, "sess-a", nil, true)
	if err != nil || len(repeatStopEvs) == 0 || repeatStopEvs[len(repeatStopEvs)-1].Kind != domain.StreamEventKindSession {
		t.Fatalf("repeated RevokeLaunch must append session event: evs=%+v err=%v", repeatStopEvs, err)
	}
	seqAfterRepeatStop := repeatStopEvs[len(repeatStopEvs)-1].Seq

	if _, err := s.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: "sess-a",
		NodeEpoch: meta.NodeEpoch,
		Seq:       cursorBeforeRepeatStop,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale cursor before repeated Stop err = %v, want ErrConflict", err)
	}
	assertUnchanged(t, seqAfterRepeatStop)

	// 6. Queue edit while paused appends a queue event and invalidates earlier cursor.
	if _, editEv, err := s.UpdateQueuedMessage(ctx, "sess-a", queuedMsg.ID, "edited while paused"); err != nil {
		t.Fatalf("UpdateQueuedMessage: %v", err)
	} else {
		if _, err := s.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
			SessionID: "sess-a",
			NodeEpoch: meta.NodeEpoch,
			Seq:       seqAfterRepeatStop,
		}); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("stale cursor before queue edit err = %v, want ErrConflict", err)
		}
		assertUnchanged(t, editEv.Seq)
		seqAfterRepeatStop = editEv.Seq
	}

	// 7. Unrelated events (other session events + text/thinking stream events on sess-a)
	// do NOT invalidate the cursor.
	if _, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-b-1",
		BodyHash:  "hash-b-1",
		SessionID: "sess-b",
		Text:      "other session traffic",
	}); err != nil {
		t.Fatalf("EnqueueMessage sess-b: %v", err)
	}
	msgPayload, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "assistant",
		Text: "streaming chunk",
	})
	thinkPayload, _ := json.Marshal(domain.ThinkingEventPayload{
		Kind: domain.StreamEventKindThinking,
		Text: "thinking chunk",
	})
	if _, err := s.AppendEvents(ctx, "sess-a", []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t-1", Kind: domain.StreamEventKindMessage, PayloadJSON: msgPayload, CreatedAt: time.Now().UTC()},
		{StreamID: "root", TurnID: "t-1", Kind: domain.StreamEventKindThinking, PayloadJSON: thinkPayload, CreatedAt: time.Now().UTC()},
	}); err != nil {
		t.Fatalf("AppendEvents sess-a: %v", err)
	}

	// 8. Current cursor succeeds, unpauses queue, restores archive, and transitions paused -> queued.
	resumedEv, err := s.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: "sess-a",
		NodeEpoch: meta.NodeEpoch,
		Seq:       seqAfterRepeatStop,
	})
	if err != nil {
		t.Fatalf("ResumeQueueGuarded with current cursor: %v", err)
	}
	if resumedEv.Kind != domain.StreamEventKindQueue {
		t.Fatalf("resumed event kind = %q, want queue", resumedEv.Kind)
	}
	afterSess, err := s.GetSession(ctx, "sess-a")
	if err != nil || afterSess.QueuePaused || afterSess.ArchivedAt != nil {
		t.Fatalf("unexpected session state after guarded resume: %+v err=%v", afterSess, err)
	}
	afterMsg, err := s.GetQueuedMessage(ctx, "sess-a", queuedMsg.ID)
	if err != nil || afterMsg.State != domain.QueuedMessageStateQueued {
		t.Fatalf("unexpected queued message state after guarded resume: %+v err=%v", afterMsg, err)
	}
}

func TestResumeQueueGuardedConcurrentRaceSingleWinner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	meta, err := s.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-race",
		Title:     "Race",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	for range 10 {
		evs, err := s.RevokeLaunch(ctx, "sess-race", nil, true)
		if err != nil || len(evs) == 0 {
			t.Fatalf("RevokeLaunch: evs=%+v err=%v", evs, err)
		}
		cursorSeq := evs[len(evs)-1].Seq

		start := make(chan struct{})
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				_, errs[idx] = s.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
					SessionID: "sess-race",
					NodeEpoch: meta.NodeEpoch,
					Seq:       cursorSeq,
				})
			}(i)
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
				t.Fatalf("unexpected race error: %v", err)
			}
		}
		if okCount != 1 || conflictCount != 1 {
			t.Fatalf("concurrent guarded resume: ok=%d conflict=%d, want 1 and 1", okCount, conflictCount)
		}
	}
}
