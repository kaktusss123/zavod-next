package integration_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestArchiveReleasesProcessWithoutInvalidatingUndo(t *testing.T) {
	ctx := context.Background()
	drv := newScriptedDriver("codex")
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() { _ = eng.Shutdown(ctx); _ = st.Close() }()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	send := func(command string) {
		t.Helper()
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: command, SessionID: id, Mode: domain.InputModeSend, Text: command}); err != nil {
			t.Fatal(err)
		}
	}
	send("first")
	old := drv.latestSession(id)
	if err := old.completeLatestTurn(ctx, "ok"); err != nil {
		t.Fatal(err)
	}
	hide := true
	archived, err := eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, Archived: &hide})
	if err != nil || archived.ArchiveRevision == nil {
		t.Fatalf("archive failed: %v", err)
	}
	waitUntil(t, 3*time.Second, "archive release", func() bool {
		leases, err := st.ListStaleLeases(ctx)
		return err == nil && len(leases) == 0
	})
	current, err := st.GetSession(ctx, id)
	if err != nil || current.QueuePaused || current.Status != domain.SessionStatusIdle ||
		!current.UpdatedAt.Equal(archived.UpdatedAt) || current.NativeSessionID != old.nativeID {
		t.Fatalf("release changed session: %+v, %v", current, err)
	}
	if _, err = eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, GuardedArchive: &domain.GuardedArchiveCmd{
		Action: domain.GuardedArchiveActionRestore, ExpectedRevision: *archived.ArchiveRevision,
	}}); err != nil {
		t.Fatal(err)
	}
	send("next")
	currentDS := drv.latestSession(id)
	if currentDS == old || currentDS.nativeID != old.nativeID || drv.sendCount.Load() != 2 {
		t.Fatal("incorrect resume or duplicate delivery")
	}
}

type observedReleaseStore struct {
	*store.Store
	finalized chan domain.RuntimeFinalization
}

func (s *observedReleaseStore) FinalizeRuntime(ctx context.Context, req domain.RuntimeFinalization) ([]domain.StreamEvent, error) {
	events, err := s.Store.FinalizeRuntime(ctx, req)
	s.finalized <- req
	return events, err
}

func TestLateReleasePreservesArchiveAndNotifiesOpenWorkspace(t *testing.T) {
	for _, archiving := range []bool{true, false} {
		t.Run(map[bool]string{true: "archive", false: "timeout"}[archiving], func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			db, err := store.OpenSeeded(ctx, filepath.Join(dir, "test.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			st := &observedReleaseStore{db, make(chan domain.RuntimeFinalization, 4)}
			drv := newScriptedDriver("codex")
			drv.onClose = func(*scriptedSession, context.Context) error { return context.DeadlineExceeded }
			timeout := 80 * time.Millisecond
			if archiving {
				// Allow a sweep to retry a transient summary read failure. Expiry
				// itself must remain beyond the assertion deadline.
				timeout = 6 * time.Second
			}
			eng, err := engine.New(engine.Config{Store: st, Workspace: workspace.New(dir), Drivers: map[string]domain.HarnessDriver{"codex": drv}, HarnessIdleTimeout: timeout})
			if err != nil {
				t.Fatal(err)
			}
			if err = eng.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = eng.Shutdown(ctx) }()
			created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			id := created.Session.ID
			if _, err = eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, Mode: domain.InputModeSend, CommandID: "turn", Text: "prompt"}); err != nil {
				t.Fatal(err)
			}
			ds := drv.latestSession(id)
			if _, err = eng.AttachProject(ctx, id, t.TempDir()); err != nil {
				t.Fatal(err)
			}
			if err = ds.completeLatestTurn(ctx, "done"); err != nil {
				t.Fatal(err)
			}
			var archived domain.Session
			if archiving {
				archived, err = eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, Archived: &archiving})
				if err != nil {
					t.Fatal(err)
				}
			}
			select {
			case req := <-st.finalized:
				if req.ConfirmedLaunch != 0 || req.Status != "" {
					t.Fatalf("premature release: %+v", req)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("release not attempted")
			}
			before, err := st.ReadSessionSnapshot(ctx, id)
			if err != nil || !before.Session.SandboxRestartRequired {
				t.Fatalf("missing restart before exit: %+v %v", before.Session, err)
			}
			ds.sink.OnProcessExit(ctx, ds.launchID, nil)
			after, err := st.ReadSessionSnapshot(ctx, id)
			if err != nil || after.Session.SandboxRestartRequired || !after.Session.UpdatedAt.Equal(before.Session.UpdatedAt) || after.Session.Status != domain.SessionStatusIdle {
				t.Fatalf("late release: %+v %v", after.Session, err)
			}
			if archiving {
				if _, err = eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, GuardedArchive: &domain.GuardedArchiveCmd{Action: domain.GuardedArchiveActionRestore, ExpectedRevision: *archived.ArchiveRevision}}); err != nil {
					t.Fatal(err)
				}
			} else {
				last := after.Events[len(after.Events)-1]
				var update domain.SessionEventPayload
				if len(after.Events) != len(before.Events)+1 || json.Unmarshal(last.PayloadJSON, &update) != nil || update.Session == nil || update.Session.SandboxRestartRequired {
					t.Fatal("missing workspace reset event")
				}
			}
		})
	}
}
