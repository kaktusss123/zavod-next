package integration_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestRestartWaitsForExitAndReadsCurrentSandboxRoots(t *testing.T) {
	for _, outcome := range []string{"replace", "stop_wins", "exit_unconfirmed"} {
		t.Run(outcome, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			drv := newScriptedDriver("codex")
			st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
			defer func() {
				_ = eng.Shutdown(context.Background())
				_ = st.Close()
			}()

			closeEntered := make(chan struct{})
			allowClose := make(chan struct{})
			releaseClose := sync.OnceFunc(func() { close(allowClose) })
			defer releaseClose()
			var closeCalls atomic.Int32
			drv.onClose = func(_ *scriptedSession, _ context.Context) error {
				if closeCalls.Add(1) == 1 {
					close(closeEntered)
					<-allowClose
					if outcome == "exit_unconfirmed" {
						return domain.ErrCloseFailed
					}
				}
				return nil
			}

			oldRoot := t.TempDir()
			created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
				Harness: "codex", ProjectPaths: []string{oldRoot},
			})
			if err != nil {
				t.Fatal(err)
			}
			id := created.Session.ID
			if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
				CommandID: "first-turn", SessionID: id, Mode: domain.InputModeSend, Text: "first",
			}); err != nil {
				t.Fatal(err)
			}
			old := drv.latestSession(id)
			old.mu.Lock()
			firstTurnID := old.sentInputs[0].TurnID
			old.mu.Unlock()
			if err := old.emitAssistantMessageAndComplete(ctx, firstTurnID, "done"); err != nil {
				t.Fatal(err)
			}
			if err := eng.DetachProject(ctx, id, filepath.Base(oldRoot)); err != nil {
				t.Fatal(err)
			}

			restarted := make(chan error, 1)
			go func() { restarted <- eng.RestartSession(ctx, id) }()
			select {
			case <-closeEntered:
			case <-ctx.Done():
				t.Fatal("restart did not attempt to close the old process")
			}
			if drv.startCount.Load() != 1 {
				t.Fatal("replacement launched before exit confirmation")
			}
			select {
			case err := <-restarted:
				t.Fatalf("restart completed while close was blocked: %v", err)
			default:
			}

			newRoot := t.TempDir()
			attached, err := eng.AttachProject(ctx, id, newRoot)
			if err != nil {
				t.Fatal(err)
			}
			if outcome == "stop_wins" {
				if err := eng.StopSession(ctx, id); err != nil {
					t.Fatal(err)
				}
			}
			releaseClose()

			select {
			case err = <-restarted:
			case <-ctx.Done():
				t.Fatal("restart did not finish")
			}
			switch outcome {
			case "stop_wins":
				if !errors.Is(err, domain.ErrLaunchSuperseded) || drv.startCount.Load() != 1 {
					t.Fatalf("a newer Stop was superseded: starts=%d err=%v", drv.startCount.Load(), err)
				}
				saved, err := st.GetSession(ctx, id)
				if err != nil || !saved.QueuePaused {
					t.Fatalf("Stop did not pause the queue: %+v, %v", saved, err)
				}
			case "exit_unconfirmed":
				if !errors.Is(err, domain.ErrConflict) || drv.startCount.Load() != 1 {
					t.Fatalf("unconfirmed exit allowed restart: starts=%d err=%v", drv.startCount.Load(), err)
				}
			case "replace":
				if err != nil {
					t.Fatal(err)
				}
				replacement := drv.latestSession(id)
				if replacement == nil || replacement == old || replacement.nativeID != old.nativeID ||
					len(replacement.projects) != 1 || replacement.projects[0].CanonicalPath != attached.CanonicalPath {
					t.Fatalf("replacement did not resume with current roots: %+v", replacement)
				}
				old.sink.OnProcessExit(ctx, old.launchID, errors.New("late callback"))
				saved, err := st.GetSession(ctx, id)
				if err != nil || saved.Status != domain.SessionStatusIdle || saved.QueuePaused ||
					saved.SandboxRestartRequired || drv.sendCount.Load() != 1 {
					t.Fatalf("unexpected state after restart: session=%+v writes=%d err=%v", saved, drv.sendCount.Load(), err)
				}
				leases, err := st.ListStaleLeases(ctx)
				if err != nil || len(leases) != 1 || leases[0].LaunchAttemptID != replacement.launchID {
					t.Fatalf("late exit affected the replacement lease: %+v, %v", leases, err)
				}
			}
		})
	}
}

func TestRestartPreservesPausedQueue(t *testing.T) {
	ctx := context.Background()
	drv := newScriptedDriver("codex")
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	if err := eng.StopSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "queued", SessionID: id, Mode: domain.InputModeQueue, Text: "wait",
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.RestartSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	snapshot, err := st.ReadSessionSnapshot(ctx, id)
	if err != nil || !snapshot.Session.QueuePaused || len(snapshot.Queue) != 1 ||
		drv.startCount.Load() != 1 || drv.sendCount.Load() != 0 {
		t.Fatalf("paused queue changed on restart: %+v, starts=%d sends=%d err=%v",
			snapshot, drv.startCount.Load(), drv.sendCount.Load(), err)
	}
}
