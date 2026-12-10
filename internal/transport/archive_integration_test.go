package transport_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

type controllableArchiveDriver struct {
	name    string
	sinkRef atomic.Pointer[domain.DriverEventSink]
}

func (d *controllableArchiveDriver) Name() string { return d.name }

func (d *controllableArchiveDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{Harness: d.name}, nil
}

func (d *controllableArchiveDriver) Start(
	_ context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	if onSpawned != nil {
		if err := onSpawned(domain.RuntimeLease{
			SessionID:       spec.SessionID,
			LaunchAttemptID: spec.LaunchAttemptID,
			PID:             7001,
			PGID:            7001,
			StartedAt:       time.Now().UTC(),
		}); err != nil {
			return nil, err
		}
	}
	d.sinkRef.Store(&sink)
	return &noopArchiveDriverSession{sessionID: spec.SessionID}, nil
}

type noopArchiveDriverSession struct {
	sessionID string
}

func (s *noopArchiveDriverSession) PID() int                { return 7001 }
func (s *noopArchiveDriverSession) PGID() int               { return 7001 }
func (s *noopArchiveDriverSession) NativeSessionID() string { return "native-" + s.sessionID }
func (s *noopArchiveDriverSession) SendInput(_ context.Context, _ domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "guard_rejected", Err: err}
		}
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (s *noopArchiveDriverSession) Steer(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (s *noopArchiveDriverSession) RespondDialog(context.Context, string, []byte, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (s *noopArchiveDriverSession) StopTurn(context.Context) error { return nil }
func (s *noopArchiveDriverSession) Close(context.Context) error    { return nil }

func openSQLiteArchiveEngine(t *testing.T, drv domain.HarnessDriver) (*store.Store, *engine.Engine) {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "archive.db"), store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	eng, err := engine.New(engine.Config{
		Store:   st,
		Drivers: map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		_ = st.Close()
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = eng.Shutdown(shutdownCtx)
		_ = st.Close()
	})
	return st, eng
}

func sqliteArchiveRevision(t *testing.T, st *store.Store, sessionID string) int64 {
	t.Helper()
	sum, err := st.GetShellSession(context.Background(), "node-1", sessionID)
	if err != nil || sum.Archive == nil {
		t.Fatalf("GetShellSession(%s): sum=%+v err=%v", sessionID, sum, err)
	}
	return sum.Archive.Revision
}

func assertSQLiteUnarchived(t *testing.T, st *store.Store, sessionID string) {
	t.Helper()
	ctx := context.Background()
	sess, err := st.GetSession(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetSession(%s): %v", sessionID, err)
	}
	if sess.ArchivedAt != nil {
		t.Fatalf("GetSession(%s) ended up archived: %+v", sessionID, sess)
	}
	sum, err := st.GetShellSession(ctx, "node-1", sessionID)
	if err != nil {
		t.Fatalf("GetShellSession(%s): %v", sessionID, err)
	}
	if sum.ArchivedAt != nil {
		t.Fatalf("GetShellSession(%s) ended up archived: %+v", sessionID, sum)
	}
}

func TestEngineSQLiteArchiveRacesWithSendAndResume(t *testing.T) {
	ctx := context.Background()
	drv := &controllableArchiveDriver{name: "codex"}
	st, eng := openSQLiteArchiveEngine(t, drv)

	// 1. Concurrent SubmitInput(send) vs PatchSession(guarded hide):
	// Either hide fails with ErrConflict, or hide wins first and SubmitInput atomically unarchives in SQLite.
	for i := 0; i < 6; i++ {
		res, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
			CommandID: fmt.Sprintf("create-race-send-%d", i),
			Title:     fmt.Sprintf("Race Send %d", i),
			Harness:   "codex",
		})
		if err != nil {
			t.Fatalf("iter %d CreateSession: %v", i, err)
		}
		sess := res.Session
		rev := sqliteArchiveRevision(t, st, sess.ID)

		var wg sync.WaitGroup
		wg.Add(2)
		var sendErr, hideErr error
		start := make(chan struct{})
		go func() {
			defer wg.Done()
			<-start
			_, sendErr = eng.SubmitInput(ctx, domain.SubmitInputCmd{
				CommandID: fmt.Sprintf("cmd-race-send-%d", i),
				SessionID: sess.ID,
				Mode:      domain.InputModeSend,
				Text:      "go",
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			_, hideErr = eng.PatchSession(ctx, domain.PatchSessionCmd{
				SessionID: sess.ID,
				GuardedArchive: &domain.GuardedArchiveCmd{
					Action: domain.GuardedArchiveActionHide, ExpectedRevision: rev,
				},
			})
		}()
		close(start)
		wg.Wait()

		if sendErr != nil {
			t.Fatalf("iter %d: SubmitInput err = %v", i, sendErr)
		}
		if hideErr != nil && !errors.Is(hideErr, domain.ErrConflict) {
			t.Fatalf("iter %d: unexpected hideErr = %v", i, hideErr)
		}
		assertSQLiteUnarchived(t, st, sess.ID)
	}

	// 2. Concurrent ResumeQueue vs confirmed PatchSession(guarded hide) with a paused queued item:
	// In both orderings, the session must not end up archived after ResumeQueue succeeds.
	for i := 0; i < 6; i++ {
		res, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
			CommandID: fmt.Sprintf("create-race-resume-%d", i),
			Title:     fmt.Sprintf("Race Resume %d", i),
			Harness:   "codex",
		})
		if err != nil {
			t.Fatalf("iter %d CreateSession: %v", i, err)
		}
		sess := res.Session
		if err := eng.StopSession(ctx, sess.ID); err != nil {
			t.Fatalf("iter %d StopSession: %v", i, err)
		}
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: fmt.Sprintf("cmd-race-q-%d", i),
			SessionID: sess.ID,
			Mode:      domain.InputModeQueue,
			Text:      "work",
		}); err != nil {
			t.Fatalf("iter %d SubmitInput queue: %v", i, err)
		}
		rev := sqliteArchiveRevision(t, st, sess.ID)

		var wg sync.WaitGroup
		wg.Add(2)
		var resumeErr, hideErr error
		start := make(chan struct{})
		go func() {
			defer wg.Done()
			<-start
			resumeErr = eng.ResumeQueue(ctx, sess.ID)
		}()
		go func() {
			defer wg.Done()
			<-start
			_, hideErr = eng.PatchSession(ctx, domain.PatchSessionCmd{
				SessionID: sess.ID,
				GuardedArchive: &domain.GuardedArchiveCmd{
					Action: domain.GuardedArchiveActionHide, ExpectedRevision: rev, Confirm: true,
				},
			})
		}()
		close(start)
		wg.Wait()

		if resumeErr != nil {
			t.Fatalf("iter %d: ResumeQueue err = %v", i, resumeErr)
		}
		if hideErr != nil && !errors.Is(hideErr, domain.ErrConflict) {
			t.Fatalf("iter %d: unexpected hideErr = %v", i, hideErr)
		}
		assertSQLiteUnarchived(t, st, sess.ID)
	}
}

func TestEngineSQLiteArchiveConflictMonotonicShellAndFreshSubscribe(t *testing.T) {
	ctx := context.Background()
	drv := &controllableArchiveDriver{name: "codex"}
	st, eng := openSQLiteArchiveEngine(t, drv)

	resA, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-sqlite-a", Title: "SQLite A", Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession A: %v", err)
	}
	resB, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-sqlite-b", Title: "SQLite B", Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}
	sessA, sessB := resA.Session, resB.Session

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-sqlite-a-1", SessionID: sessA.ID, Mode: domain.InputModeSend, Text: "hello",
	}); err != nil {
		t.Fatalf("SubmitInput A: %v", err)
	}
	rawDone, _ := json.Marshal(domain.TurnEventPayload{
		Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
	})
	if err := (*drv.sinkRef.Load()).OnEvent(ctx, domain.NewStreamEvent{
		StreamID: sessA.ID + ":root", Kind: domain.StreamEventKindTurn, PayloadJSON: rawDone, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("OnEvent turn completed: %v", err)
	}
	staleRevA := sqliteArchiveRevision(t, st, sessA.ID)

	sub1, err := eng.SubscribeShell(ctx)
	if err != nil {
		t.Fatalf("SubscribeShell 1: %v", err)
	}
	defer sub1.Close()

	// Session-only message advances A's SQLite archive_revision without emitting a shell delta.
	rawNote, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "tail",
	})
	if err := (*drv.sinkRef.Load()).OnEvent(ctx, domain.NewStreamEvent{
		StreamID: sessA.ID + ":root", Kind: domain.StreamEventKindMessage, PayloadJSON: rawNote, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("OnEvent tail: %v", err)
	}
	freshRevA := sqliteArchiveRevision(t, st, sessA.ID)
	if freshRevA <= staleRevA {
		t.Fatalf("expected SQLite archive revision to advance: stale=%d fresh=%d", staleRevA, freshRevA)
	}

	// Mutating session B moves the global shell cursor past A's revision.
	titleB := "SQLite B Updated"
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sessB.ID, Title: &titleB,
	}); err != nil {
		t.Fatalf("PatchSession B: %v", err)
	}

	var cursorB int64
	select {
	case delta := <-sub1.Events():
		cursorB = delta.Seq
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for session B shell delta")
	}
	if cursorB <= freshRevA {
		t.Fatalf("expected session B delta seq > %d, got %d", freshRevA, cursorB)
	}

	// Stale guarded hide on A returns ErrConflict and produces no delta and no new SQLite seq.
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sessA.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: staleRevA,
		},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale hide err = %v, want ErrConflict", err)
	}
	select {
	case unexpected := <-sub1.Events():
		t.Fatalf("conflict must not emit shell delta, got seq=%d", unexpected.Seq)
	case <-time.After(80 * time.Millisecond):
	}

	// Fresh SubscribeShell reads the authoritative SQLite snapshot with cursorB and freshRevA.
	sub2, err := eng.SubscribeShell(ctx)
	if err != nil {
		t.Fatalf("SubscribeShell 2: %v", err)
	}
	defer sub2.Close()

	snap := sub2.Snapshot()
	if snap.Seq != cursorB {
		t.Fatalf("fresh SQLite snapshot seq = %d, want %d", snap.Seq, cursorB)
	}
	var snapRevA int64
	for _, item := range snap.Items {
		if item.ID == sessA.ID && item.Archive != nil {
			snapRevA = item.Archive.Revision
		}
	}
	if snapRevA != freshRevA {
		t.Fatalf("fresh SQLite snapshot session A revision = %d, want %d", snapRevA, freshRevA)
	}

	// Retrying with the fresh snapshot revision succeeds and advances the shell cursor strictly.
	archived, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sessA.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action: domain.GuardedArchiveActionHide, ExpectedRevision: snapRevA,
		},
	})
	if err != nil || archived.ArchivedAt == nil || archived.ArchiveRevision == nil {
		t.Fatalf("hide with fresh snapshot revision failed: sess=%+v err=%v", archived, err)
	}
	if *archived.ArchiveRevision <= cursorB {
		t.Fatalf("expected hide revision > %d, got %d", cursorB, *archived.ArchiveRevision)
	}

	select {
	case delta := <-sub1.Events():
		if delta.Seq != *archived.ArchiveRevision {
			t.Fatalf("sub1 hide delta seq = %d, want %d", delta.Seq, *archived.ArchiveRevision)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("sub1 timed out waiting for hide delta")
	}
}
