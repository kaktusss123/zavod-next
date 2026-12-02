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

func TestInvalidTurnStartAcknowledgementPersistsUncertainDelivery(t *testing.T) {
	for _, tc := range []struct{ name, response string }{
		{"missing result and error", `{}`},
		{"both result and error", `{"result":{"turn":{"id":"a"}},"error":{"code":1,"message":"contradiction"}}`},
		{"error with missing code", `{"error":{"message":"missing code"}}`},
		{"null result", `{"result":null}`},
		{"empty result", `{"result":{}}`},
		{"non-string turn ID", `{"result":{"turn":{"id":12}}}`},
		{"empty turn ID", `{"result":{"turn":{"id":""}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			drv := fakeDriver("invalid_turn_start_response", map[string]string{
				"ZAVOD_CODEX_RELEASE_FILE":        releasePath,
				"ZAVOD_CODEX_LOG_FILE":            logPath,
				"ZAVOD_CODEX_TURN_START_RESPONSE": tc.response,
			})
			eng, err := engine.New(engine.Config{Store: st, Drivers: map[string]domain.HarnessDriver{"codex": drv}})
			if err != nil {
				t.Fatal(err)
			}
			if err := eng.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = eng.Shutdown(context.Background()) }()
			created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "create", Harness: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			sessionID := created.Session.ID
			cmd := domain.SubmitInputCmd{SessionID: sessionID, CommandID: "first", Mode: domain.InputModeSend, Text: "invalid-ack-turn"}
			type sendResult struct {
				response domain.SubmitInputResult
				err      error
			}
			first := make(chan sendResult, 1)
			go func() {
				response, err := eng.SubmitInput(ctx, cmd)
				first <- sendResult{response, err}
			}()
			rpcLog := func() []byte {
				raw, _ := os.ReadFile(logPath)
				return raw
			}
			waitUntil(t, 3*time.Second, func() bool { return bytes.Contains(rpcLog(), []byte("invalid-ack-turn")) })
			queued, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
				SessionID: sessionID, CommandID: "next", Mode: domain.InputModeQueue, Text: "next-queued-turn",
			})
			if err != nil || queued.QueuedMessage == nil {
				t.Fatalf("queue: %+v (%v)", queued, err)
			}
			if err := os.WriteFile(releasePath, []byte("send acknowledgement"), 0o600); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-first:
				if got.err != nil || !got.response.Accepted || got.response.DeliveryState != domain.DeliveryStateUncertain {
					t.Fatalf("send with invalid acknowledgement: %+v (%v)", got.response, got.err)
				}
			case <-ctx.Done():
				t.Fatal("send did not return after invalid acknowledgement")
			}
			replayed, err := eng.SubmitInput(ctx, cmd)
			if err != nil || !replayed.Replayed || replayed.DeliveryState != domain.DeliveryStateUncertain {
				t.Fatalf("replay should return persisted uncertain delivery: %+v (%v)", replayed, err)
			}
			waitUntil(t, 3*time.Second, func() bool {
				leases, err := st.ListStaleLeases(ctx)
				return err == nil && len(leases) == 0
			})
			if raw := rpcLog(); bytes.Count(raw, []byte(`"method":"turn/start"`)) != 1 {
				t.Fatalf("unknown outcome advanced the queue: %s", raw)
			}
			if err := eng.ResumeQueue(ctx, sessionID); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 3*time.Second, func() bool {
				raw := rpcLog()
				return bytes.Count(raw, []byte(`"method":"initialize"`)) == 2 && bytes.Contains(raw, []byte("next-queued-turn"))
			})
		})
	}
}

func TestCodexAcceptsNullInterruptResult(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	drv := fakeDriver("null_interrupt_result", nil)
	sess, err := drv.Start(ctx, domain.LaunchSpec{SessionID: "session", LaunchAttemptID: 1, WorkspaceDir: t.TempDir()}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close(ctx) }()
	if outcome := sess.SendInput(ctx, domain.TurnInput{TurnID: "local", Text: "turn"}, domain.DeliveryGuard{}); outcome.State != domain.DeliveryStateDelivered {
		t.Fatalf("valid turn/start: %+v", outcome)
	}
	if err := sess.StopTurn(ctx); err != nil {
		t.Fatalf("turn/interrupt with null result: %v", err)
	}
}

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

func (s *gatedLeaseStore) FinalizeRuntime(ctx context.Context, req domain.RuntimeFinalization) ([]domain.StreamEvent, error) {
	if req.ConfirmedLaunch != 0 && s.first.CompareAndSwap(false, true) {
		close(s.clearing)
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return s.Store.FinalizeRuntime(ctx, req)
}
