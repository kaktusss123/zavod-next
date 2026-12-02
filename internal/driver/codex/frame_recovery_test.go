package codex_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func TestUnreadableCodexFramePreservesQueueUntilProcessExit(t *testing.T) {
	for _, scenario := range []string{"malformed_frame", "oversized_frame"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			dir := t.TempDir()
			st, err := store.Open(ctx, filepath.Join(dir, "test.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close() }()
			releasePath := filepath.Join(dir, "release")
			logPath := filepath.Join(dir, "rpc.log")
			drv := fakeDriver(scenario, map[string]string{
				"ZAVOD_CODEX_RELEASE_FILE": releasePath,
				"ZAVOD_CODEX_LOG_FILE":     logPath,
			})
			eng, err := engine.New(engine.Config{Store: st, Drivers: map[string]domain.HarnessDriver{"codex": drv}})
			if err != nil {
				t.Fatal(err)
			}
			if err := eng.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = eng.Shutdown(context.Background()) }()
			session, err := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "create", Harness: "codex", Title: "Frame test"})
			if err != nil {
				t.Fatal(err)
			}
			submit := func(mode domain.InputMode, id string) domain.SubmitInputResult {
				t.Helper()
				res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
					SessionID: session.Session.ID, CommandID: id, Mode: mode, Text: id,
				})
				if err != nil || !res.Accepted {
					t.Fatalf("submit %s: %+v, %v", id, res, err)
				}
				return res
			}
			if res := submit(domain.InputModeSend, "active-turn"); res.DeliveryState != domain.DeliveryStateDelivered {
				t.Fatalf("active turn never reached the process: %+v", res)
			}
			queued := submit(domain.InputModeQueue, "queued-turn")
			if queued.QueuedMessage == nil {
				t.Fatalf("queue command did not persist: %+v", queued)
			}
			if err := os.WriteFile(releasePath, []byte("emit bad frame"), 0o600); err != nil {
				t.Fatal(err)
			}
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			waitUntil := func(reason string, ready func() bool) {
				t.Helper()
				for !ready() {
					select {
					case <-ctx.Done():
						t.Fatal(reason)
					case <-ticker.C:
					}
				}
			}
			waitUntil("unreadable frame did not settle the launch", func() bool {
				session, err := st.GetSession(ctx, session.Session.ID)
				return err == nil && session.Status == domain.SessionStatusError
			})
			leases, err := st.ListStaleLeases(ctx)
			if err != nil || len(leases) != 0 {
				t.Errorf("engine released the active turn before confirming process exit: %+v, %v", leases, err)
			}
			message, err := st.GetQueuedMessage(ctx, session.Session.ID, queued.QueuedMessage.ID)
			if err != nil || message.State != domain.QueuedMessageStateQueued {
				t.Fatalf("unreadable frame advanced queued work: %+v, %v", message, err)
			}
			log, err := os.ReadFile(logPath)
			if err != nil || bytes.Count(log, []byte(`"method":"turn/start"`)) != 1 {
				t.Fatalf("unexpected turn starts before resume: %s (%v)", log, err)
			}

			if err := eng.ResumeQueue(ctx, session.Session.ID); err != nil {
				t.Fatal(err)
			}
			waitUntil("queued turn did not reach the replacement process", func() bool {
				log, err := os.ReadFile(logPath)
				return err == nil && bytes.Count(log, []byte(`"method":"initialize"`)) == 2 &&
					bytes.Count(log, []byte(`"method":"turn/start"`)) == 2 && bytes.Contains(log, []byte("queued-turn"))
			})
			waitUntil("replacement turn did not complete", func() bool {
				saved, err := st.GetSession(ctx, session.Session.ID)
				return err == nil && saved.Status == domain.SessionStatusIdle
			})
		})
	}
}
