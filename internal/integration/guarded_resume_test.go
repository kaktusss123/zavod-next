package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestIntegrationGuardedResumeStopRaceRestartAndNeedsRestart(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	drv := newScriptedDriver("codex")
	drv.autoComplete = true

	st, eng, _ := newRealNodeStack(t, dataDir, drv, nil)
	t.Cleanup(func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	})

	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-gr-int",
		Harness:   "codex",
		Title:     "Guarded Resume Integration",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessionID := created.Session.ID

	// 1. Pause without any live process, enqueue a message, capture cursor.
	if err := eng.StopSession(ctx, sessionID); err != nil {
		t.Fatalf("StopSession #1: %v", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "gr-q-1",
		SessionID: sessionID,
		Mode:      domain.InputModeQueue,
		Text:      "message after stop 1",
	}); err != nil {
		t.Fatalf("SubmitInput queue 1: %v", err)
	}
	snap1, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot 1: %v", err)
	}

	// 2. Repeated Stop while already paused without a live process invalidates snap1 cursor.
	if err := eng.StopSession(ctx, sessionID); err != nil {
		t.Fatalf("StopSession #2 (repeated while paused): %v", err)
	}
	if err := eng.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: sessionID,
		NodeEpoch: meta.NodeEpoch,
		Seq:       snap1.Seq,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale guarded resume after repeated Stop err = %v, want ErrConflict", err)
	}
	if got := drv.sendCount.Load(); got != 0 {
		t.Fatalf("stale guarded resume dispatched %d times, want 0", got)
	}

	// 3. Delayed resume after a newer Stop + foreign queued message must NOT unpause or send.
	snap2, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot 2: %v", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "gr-q-2",
		SessionID: sessionID,
		Mode:      domain.InputModeQueue,
		Text:      "foreign queued message",
	}); err != nil {
		t.Fatalf("SubmitInput queue 2: %v", err)
	}
	if err := eng.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: sessionID,
		NodeEpoch: meta.NodeEpoch,
		Seq:       snap2.Seq,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("delayed guarded resume after new queued message err = %v, want ErrConflict", err)
	}
	if got := drv.sendCount.Load(); got != 0 {
		t.Fatalf("delayed guarded resume dispatched %d times, want 0", got)
	}

	// 4. Two clients racing ResumeQueueGuarded with the same current cursor:
	// exactly one wins, the other gets ErrConflict, and the queue wakes once.
	snapCurrent, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot current: %v", err)
	}
	start := make(chan struct{})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			errs[idx] = eng.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
				SessionID: sessionID,
				NodeEpoch: meta.NodeEpoch,
				Seq:       snapCurrent.Seq,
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
			t.Fatalf("unexpected concurrent guarded resume error: %v", err)
		}
	}
	if okCount != 1 || conflictCount != 1 {
		t.Fatalf("concurrent guarded resume: ok=%d conflict=%d, want 1 and 1", okCount, conflictCount)
	}

	waitUntil(t, 3*time.Second, "both queued messages drained once each", func() bool {
		snap, err := st.ReadSessionSnapshot(ctx, sessionID)
		return err == nil && len(snap.Queue) == 0 && snap.Session.Status == domain.SessionStatusIdle
	})
	if got := drv.sendCount.Load(); got != 2 {
		t.Fatalf("driver sendCount = %d, want 2", got)
	}

	// 5. NeedsRestart live process returns structured ConflictReasonRestartRequired on guarded resume.
	drv.autoComplete = false
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "gr-send-taint",
		SessionID: sessionID,
		Mode:      domain.InputModeSend,
		Text:      "turn before taint",
	}); err != nil {
		t.Fatalf("SubmitInput send: %v", err)
	}
	ds := drv.latestSession(sessionID)
	if ds == nil {
		t.Fatal("expected live driver session")
	}
	ds.needsRestart.Store(true)
	if err := ds.completeLatestTurn(ctx, "done tainted"); err != nil {
		t.Fatalf("completeLatestTurn: %v", err)
	}
	waitUntil(t, 3*time.Second, "queue paused by NeedsRestart", func() bool {
		sess, err := st.GetSession(ctx, sessionID)
		return err == nil && sess.QueuePaused
	})
	snapTainted, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot tainted: %v", err)
	}
	err = eng.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: sessionID,
		NodeEpoch: meta.NodeEpoch,
		Seq:       snapTainted.Seq,
	})
	if !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonRestartRequired {
		t.Fatalf("tainted ResumeQueueGuarded err = %v (reason=%q), want ConflictReasonRestartRequired", err, domain.ConflictReasonOf(err))
	}
	afterTainted, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil || !afterTainted.Session.QueuePaused || afterTainted.Seq != snapTainted.Seq {
		t.Fatalf("tainted guarded resume mutated state: snap=%+v err=%v", afterTainted, err)
	}

	// 6. Legacy ResumeQueue still works after RestartSession.
	if err := eng.RestartSession(ctx, sessionID); err != nil {
		t.Fatalf("RestartSession: %v", err)
	}
	if err := eng.ResumeQueue(ctx, sessionID); err != nil {
		t.Fatalf("legacy ResumeQueue after restart: %v", err)
	}
}

func TestIntegrationGuardedResumePersistsProtectionAfterOwnerRestart(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	drv1 := newScriptedDriver("codex")
	st1, eng1, _ := newRealNodeStack(t, dataDir, drv1, nil)
	var close1Once sync.Once
	closeStack1 := func() {
		close1Once.Do(func() {
			_ = eng1.Shutdown(ctx)
			_ = st1.Close()
		})
	}
	t.Cleanup(closeStack1)

	created, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-gr-restart",
		Harness:   "codex",
		Title:     "Persisted Guarded Resume",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessionID := created.Session.ID

	// Pause session, enqueue a message while paused, and capture the client cursor.
	if err := eng1.StopSession(ctx, sessionID); err != nil {
		t.Fatalf("StopSession #1: %v", err)
	}
	enq, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "q-before-restart",
		SessionID: sessionID,
		Mode:      domain.InputModeQueue,
		Text:      "must not auto-send on stale cursor after restart",
	})
	if err != nil || enq.QueuedMessage == nil {
		t.Fatalf("SubmitInput queue: res=%+v err=%v", enq, err)
	}
	staleSnap, err := st1.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot stale: %v", err)
	}
	if !staleSnap.Session.QueuePaused || len(staleSnap.Queue) != 1 {
		t.Fatalf("expected paused session with 1 queued item, got sess=%+v queue=%+v", staleSnap.Session, staleSnap.Queue)
	}

	// Perform a repeated Stop while already paused without changing process or queue contents.
	if err := eng1.StopSession(ctx, sessionID); err != nil {
		t.Fatalf("StopSession #2 while paused: %v", err)
	}
	beforeRestartSnap, err := st1.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot before restart: %v", err)
	}
	if beforeRestartSnap.Seq <= staleSnap.Seq {
		t.Fatalf("repeated Stop while paused did not advance seq: stale=%d after=%d", staleSnap.Seq, beforeRestartSnap.Seq)
	}

	// Shut down and reopen the exact same SQLite database with the same session and nodeEpoch.
	closeStack1()

	drv2 := newScriptedDriver("codex")
	drv2.autoComplete = true
	st2, eng2, _ := newRealNodeStack(t, dataDir, drv2, nil)
	t.Cleanup(func() {
		_ = eng2.Shutdown(ctx)
		_ = st2.Close()
	})

	reopenedSnap, err := st2.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot after restart: %v", err)
	}
	if reopenedSnap.NodeEpoch != staleSnap.NodeEpoch {
		t.Fatalf("reopened NodeEpoch = %q, want %q", reopenedSnap.NodeEpoch, staleSnap.NodeEpoch)
	}
	if reopenedSnap.Seq != beforeRestartSnap.Seq {
		t.Fatalf("reopened Seq = %d, want %d", reopenedSnap.Seq, beforeRestartSnap.Seq)
	}

	assertUnchanged := func(label string, wantSeq int64) {
		t.Helper()
		snap, err := st2.ReadSessionSnapshot(ctx, sessionID)
		if err != nil {
			t.Fatalf("%s: ReadSessionSnapshot: %v", label, err)
		}
		if !snap.Session.QueuePaused {
			t.Fatalf("%s: unpaused queue", label)
		}
		if snap.Seq != wantSeq {
			t.Fatalf("%s: advanced seq from %d to %d", label, wantSeq, snap.Seq)
		}
		if len(snap.Queue) != 1 || snap.Queue[0].ID != enq.QueuedMessage.ID || snap.Queue[0].State != domain.QueuedMessageStatePaused {
			t.Fatalf("%s: mutated queue: %+v", label, snap.Queue)
		}
		if got := drv2.sendCount.Load(); got != 0 {
			t.Fatalf("%s: dispatched %d times, want 0", label, got)
		}
	}

	// Old cursor from before the repeated Stop is rejected after restart without any mutations or sends.
	if err := eng2.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: sessionID,
		NodeEpoch: staleSnap.NodeEpoch,
		Seq:       staleSnap.Seq,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale cursor after restart err = %v, want ErrConflict", err)
	}
	assertUnchanged("stale cursor after restart", reopenedSnap.Seq)

	// Foreign nodeEpoch is also rejected without mutations or sends.
	if err := eng2.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: sessionID,
		NodeEpoch: "foreign-epoch",
		Seq:       reopenedSnap.Seq,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("foreign epoch ResumeQueueGuarded err = %v, want ErrConflict", err)
	}
	assertUnchanged("foreign epoch", reopenedSnap.Seq)

	// Unrelated stream events (message) do not block the fresh cursor after restart.
	msgPayload, err := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "assistant",
		Text: "trailing stream text",
	})
	if err != nil {
		t.Fatalf("marshal message payload: %v", err)
	}
	if _, err := st2.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t-noise", Kind: domain.StreamEventKindMessage, PayloadJSON: msgPayload, CreatedAt: time.Now().UTC()},
	}); err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}

	if err := eng2.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
		SessionID: sessionID,
		NodeEpoch: reopenedSnap.NodeEpoch,
		Seq:       reopenedSnap.Seq,
	}); err != nil {
		t.Fatalf("fresh cursor ResumeQueueGuarded: %v", err)
	}
	waitUntil(t, 3*time.Second, "queued message drained once on fresh cursor", func() bool {
		snap, err := st2.ReadSessionSnapshot(ctx, sessionID)
		return err == nil && !snap.Session.QueuePaused && len(snap.Queue) == 0 && snap.Session.Status == domain.SessionStatusIdle
	})
	if got := drv2.sendCount.Load(); got != 1 {
		t.Fatalf("driver sendCount = %d, want 1", got)
	}
}
