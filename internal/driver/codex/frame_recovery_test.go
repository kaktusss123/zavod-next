package codex_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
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
			withGate := &gatedLeaseStore{Store: st, clearing: make(chan struct{}), release: make(chan struct{})}
			allowLeaseClear := sync.OnceFunc(func() { close(withGate.release) })
			releasePath := filepath.Join(dir, "release")
			logPath := filepath.Join(dir, "rpc.log")
			drv := fakeDriver(scenario, map[string]string{
				"ZAVOD_CODEX_RELEASE_FILE": releasePath,
				"ZAVOD_CODEX_LOG_FILE":     logPath,
			})
			eng, err := engine.New(engine.Config{Store: withGate, Drivers: map[string]domain.HarnessDriver{"codex": drv}})
			if err != nil {
				t.Fatal(err)
			}
			if err := eng.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() {
				allowLeaseClear()
				_ = eng.Shutdown(context.Background())
			}()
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
			rootStream := session.Session.ID + ":root"
			turnHistory := func() (map[string]string, map[string][]domain.TurnStatus) {
				t.Helper()
				snapshot, err := st.ReadSessionSnapshot(ctx, session.Session.ID)
				if err != nil {
					t.Fatal(err)
				}
				turns := make(map[string]string)
				statuses := make(map[string][]domain.TurnStatus)
				for _, event := range snapshot.Events {
					if event.StreamID != rootStream {
						continue
					}
					switch event.Kind {
					case domain.StreamEventKindMessage:
						var payload domain.MessageEventPayload
						if err := json.Unmarshal(event.PayloadJSON, &payload); err != nil {
							t.Fatal(err)
						}
						if payload.Role == "user" {
							turns[payload.Text] = event.TurnID
						}
					case domain.StreamEventKindTurn:
						var payload domain.TurnEventPayload
						if err := json.Unmarshal(event.PayloadJSON, &payload); err != nil {
							t.Fatal(err)
						}
						if payload.DeliveryAttemptID == "" {
							statuses[event.TurnID] = append(statuses[event.TurnID], payload.Status)
						}
					}
				}
				return turns, statuses
			}
			waitUntil("active turn never started", func() bool {
				turns, statuses := turnHistory()
				return slices.Equal(statuses[turns["active-turn"]], []domain.TurnStatus{domain.TurnStatusStarted})
			})
			if err := os.WriteFile(releasePath, []byte("emit bad frame"), 0o600); err != nil {
				t.Fatal(err)
			}
			select {
			case <-withGate.clearing:
			case <-ctx.Done():
				t.Fatal("broken frame did not lead to confirmed process exit")
			}
			turns, statuses := turnHistory()
			activeTurnID := turns["active-turn"]
			if activeTurnID == "" || len(statuses) != 1 || !slices.Equal(statuses[activeTurnID], []domain.TurnStatus{domain.TurnStatusStarted}) {
				t.Fatalf("premature turn finalization while the lease exists: %+v %+v", turns, statuses)
			}
			allowLeaseClear()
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

			_, statuses = turnHistory()
			if len(statuses) != 1 || !slices.Equal(statuses[activeTurnID], []domain.TurnStatus{domain.TurnStatusStarted, domain.TurnStatusFailed}) {
				t.Fatalf("confirmed exit did not finish the active turn: %+v", statuses)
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
			turns, statuses = turnHistory()
			queuedTurnID := turns["queued-turn"]
			if queuedTurnID == "" || queuedTurnID == activeTurnID || len(statuses) != 2 ||
				!slices.Equal(statuses[activeTurnID], []domain.TurnStatus{domain.TurnStatusStarted, domain.TurnStatusFailed}) ||
				!slices.Equal(statuses[queuedTurnID], []domain.TurnStatus{domain.TurnStatusStarted, domain.TurnStatusCompleted}) {
				t.Fatalf("expected separate failed and completed turns after resume: %+v %+v", turns, statuses)
			}
		})
	}
}

type gatedLeaseStore struct {
	*store.Store
	first    atomic.Bool
	clearing chan struct{}
	release  chan struct{}
}

func (s *gatedLeaseStore) ClearRuntimeLease(ctx context.Context, sessionID string, launchID int64) error {
	if s.first.CompareAndSwap(false, true) {
		close(s.clearing)
		select {
		case <-s.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.Store.ClearRuntimeLease(ctx, sessionID, launchID)
}
