package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

const (
	testBuildCommitV1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testBuildCommitV2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// intakeCapableMockStore wraps mockStore to expose runnable queues during Engine.Start
// so tests verify update-resume runs strictly before recoverIntakeOnStart dispatches queues.
type intakeCapableMockStore struct {
	*mockStore
}

func (s *intakeCapableMockStore) GetIntakeReceipt(context.Context, domain.IntakeAddress) (domain.IntakeReceipt, string, error) {
	return domain.IntakeReceipt{}, "", domain.ErrNotFound
}

func (s *intakeCapableMockStore) AttachProjectCommand(ctx context.Context, sid string, p domain.ProjectRef, prep bool, _ *domain.IntakeIdentity) (domain.ProjectRef, domain.StreamEvent, error) {
	return s.AttachProject(ctx, sid, p, prep)
}

func (s *intakeCapableMockStore) DetachProjectCommand(ctx context.Context, sid, name string, prep bool, _ *domain.IntakeIdentity) (domain.StreamEvent, error) {
	return s.DetachProject(ctx, sid, name, prep)
}

func (s *intakeCapableMockStore) DeleteSessionCommand(ctx context.Context, sid string, _ *domain.IntakeIdentity) (domain.DeleteResult, error) {
	return s.DeleteSession(ctx, sid)
}

func (s *intakeCapableMockStore) UpdateQueuedMessageCommand(ctx context.Context, sid, id string, v int64, text string, _ *domain.IntakeIdentity) (domain.QueuedMessage, domain.StreamEvent, error) {
	return s.UpdateQueuedMessageVersion(ctx, sid, id, v, text)
}

func (s *intakeCapableMockStore) DeleteQueuedMessageCommand(ctx context.Context, sid, id string, v int64, _ *domain.IntakeIdentity) (domain.StreamEvent, error) {
	return s.DeleteQueuedMessageVersion(ctx, sid, id, v)
}

func (s *intakeCapableMockStore) RevokeLaunchCommand(ctx context.Context, sid string, dialogs []string, pause bool, _ *domain.IntakeIdentity) ([]domain.StreamEvent, error) {
	return s.RevokeLaunch(ctx, sid, dialogs, pause)
}

func (s *intakeCapableMockStore) BeginIntakeUpload(context.Context, domain.IntakeIdentity, string, string) error {
	return nil
}

func (s *intakeCapableMockStore) CompleteStandaloneIntake(context.Context, domain.IntakeAddress, domain.IntakeState, string) error {
	return nil
}

func (s *intakeCapableMockStore) MarkIntakeWritePossible(context.Context, domain.IntakeAddress) (bool, error) {
	return true, nil
}

func (s *intakeCapableMockStore) PendingIntakeWork(context.Context) ([]domain.PendingIntake, error) {
	return nil, nil
}

func (s *intakeCapableMockStore) GetAcceptedInput(context.Context, string, string) (domain.AcceptedInput, error) {
	return domain.AcceptedInput{}, domain.ErrNotFound
}

func (s *intakeCapableMockStore) GetUnwrittenQueuedLease(context.Context, string) (*domain.QueuedDispatchLease, error) {
	return nil, nil
}

func (s *intakeCapableMockStore) PauseRestoredIntakeQueues(context.Context) error {
	return nil
}

func (s *intakeCapableMockStore) ListRunnableIntakeQueues(context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for sid, items := range s.queue {
		sess, ok := s.sessions[sid]
		if !ok || sess.DeletedAt != nil || sess.QueuePaused {
			continue
		}
		for _, m := range items {
			if m.State == domain.QueuedMessageStateQueued {
				ids = append(ids, sid)
				break
			}
		}
	}
	return ids, nil
}

type stubUpdater struct {
	status domain.NodeUpdateStatus
}

func (u *stubUpdater) GetUpdateStatus(context.Context) (domain.NodeUpdateStatus, error) {
	return u.status, nil
}
func (u *stubUpdater) CheckForUpdates(context.Context) (domain.NodeUpdateStatus, error) {
	return u.status, nil
}
func (u *stubUpdater) SetUpdateChannel(_ context.Context, ch domain.UpdateChannel) (domain.NodeUpdateStatus, error) {
	u.status.Channel = ch
	return u.status, nil
}
func (u *stubUpdater) ApplyUpdate(context.Context, domain.ApplyUpdateOptions) (domain.NodeUpdateStatus, error) {
	return u.status, nil
}
func (u *stubUpdater) SubscribeUpdates(context.Context) (domain.UpdateSubscription, error) {
	return nil, domain.ErrUnsupportedCapability
}

func TestEngineSupportsUpdatesWiring(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	stNoUpd := newMockStore("node-1", "ep-1")
	engNoUpd, err := engine.New(engine.Config{Store: stNoUpd})
	if err != nil {
		t.Fatal(err)
	}
	info, err := engNoUpd.NodeIdentity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.SupportsUpdates {
		t.Fatalf("expected SupportsUpdates=false without Updater")
	}
	if _, err := engNoUpd.GetUpdateStatus(ctx); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("GetUpdateStatus without updater err = %v, want ErrUnsupportedCapability", err)
	}

	upd := &stubUpdater{status: domain.NodeUpdateStatus{Channel: domain.UpdateChannelEdge, State: domain.UpdateStateAvailable}}
	engUpd, err := engine.New(engine.Config{Store: newMockStore("node-2", "ep-2"), Updater: upd})
	if err != nil {
		t.Fatal(err)
	}
	info2, err := engUpd.NodeIdentity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !info2.SupportsUpdates {
		t.Fatalf("expected SupportsUpdates=true with Updater")
	}
	got, err := engUpd.GetUpdateStatus(ctx)
	if err != nil || got.State != domain.UpdateStateAvailable {
		t.Fatalf("GetUpdateStatus = (%+v, %v), want available", got, err)
	}
}

func TestPrepareUpdateRestartAndAutoResumeBeforeQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dataDir := t.TempDir()

	baseStore := newMockStore("node-1", "ep-1")
	st := &intakeCapableMockStore{mockStore: baseStore}

	var (
		mu             sync.Mutex
		driversBySess  = make(map[string]*mockDriverSession)
		sentOrderBySid = make(map[string][]string)
	)
	drv1 := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex", SupportsNativeResume: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			nativeID := "native-" + spec.SessionID
			if strings.HasPrefix(spec.SessionID, "no-native") {
				nativeID = ""
			}
			ds := newMockDriverSession(100, nativeID, sink)
			if err := onSpawned(domain.RuntimeLease{SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 100, PGID: 100}); err != nil {
				return nil, err
			}
			mu.Lock()
			driversBySess[spec.SessionID] = ds
			mu.Unlock()
			return ds, nil
		},
	}

	eng1, err := engine.New(engine.Config{
		DataDir:     dataDir,
		Store:       st,
		Drivers:     map[string]domain.HarnessDriver{"codex": drv1},
		BuildCommit: testBuildCommitV1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng1.Start(ctx); err != nil {
		t.Fatal(err)
	}

	// Create sessions representing every eligibility boundary:
	// 1. runningEligible: running + native_session_id + queued follow-up message
	// 2. waitingSession: waiting_input (open dialog) -> must NOT resume
	// 3. pausedSession: running with queue_paused -> must NOT resume
	// 4. noNativeSession: running with empty native_session_id -> must NOT resume
	createSess := func(id, title string) string {
		res, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{
			CommandID: "create-" + id,
			SessionID: id,
			Title:     title,
			Harness:   "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession(%s): %v", id, err)
		}
		return res.Session.ID
	}

	runningID := createSess("run-eligible", "Eligible running")
	waitingID := createSess("wait-dialog", "Waiting dialog")
	pausedID := createSess("queue-paused", "Paused queue")
	noNativeID := createSess("no-native-1", "No native ID")

	// Start active turns on all 4 sessions.
	for _, sid := range []string{runningID, waitingID, pausedID, noNativeID} {
		if _, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "start-" + sid,
			SessionID: sid,
			Mode:      domain.InputModeSend,
			Text:      "initial task",
		}); err != nil {
			t.Fatalf("SubmitInput(%s): %v", sid, err)
		}
	}

	// Enqueue a follow-up message on runningID while it's running!
	if _, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "queue-follow-1",
		SessionID: runningID,
		Mode:      domain.InputModeQueue,
		Text:      "queued follow-up message",
	}); err != nil {
		t.Fatalf("SubmitInput(queue): %v", err)
	}

	// Open a pending dialog on waitingID -> moves it to waiting_input.
	mu.Lock()
	waitDS := driversBySess[waitingID]
	runDS := driversBySess[runningID]
	mu.Unlock()
	if err := waitDS.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID: "dlg-1",
		Kind:      "confirm",
	}); err != nil {
		t.Fatalf("OnDialogOpen: %v", err)
	}

	// Mark pausedID queue_paused = true in store and runtime.
	if _, err := st.SetQueuePaused(ctx, pausedID, true); err != nil {
		t.Fatalf("SetQueuePaused: %v", err)
	}
	// Trigger runtime queuePaused sync via Stop+Submit or direct store status — simulate paused via store:
	// Note: PrepareUpdateRestart checks BOTH rt.queuePaused AND sess.QueuePaused in store!

	// Call PrepareUpdateRestart -> writes update-resume.json and invokes StopTurn.
	if err := eng1.PrepareUpdateRestart(ctx, testBuildCommitV2); err != nil {
		t.Fatalf("PrepareUpdateRestart: %v", err)
	}
	if runDS.stopCalls.Load() < 1 {
		t.Fatalf("expected StopTurn called on running driver session")
	}
	if waitDS.stopCalls.Load() < 1 {
		t.Fatalf("expected StopTurn called on waiting driver session")
	}

	// Verify update-resume.json contents before Shutdown.
	planPath := filepath.Join(dataDir, "update-resume.json")
	rawPlan, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatalf("expected update-resume.json to exist: %v", err)
	}
	var plan struct {
		TargetCommit string   `json:"targetCommit"`
		SessionIDs   []string `json:"sessionIds"`
	}
	if err := json.Unmarshal(rawPlan, &plan); err != nil {
		t.Fatalf("unmarshal update-resume.json: %v", err)
	}
	if plan.TargetCommit != testBuildCommitV2 {
		t.Fatalf("plan.TargetCommit = %q, want %q", plan.TargetCommit, testBuildCommitV2)
	}
	if len(plan.SessionIDs) != 1 || plan.SessionIDs[0] != runningID {
		t.Fatalf("plan.SessionIDs = %v, want [%s]", plan.SessionIDs, runningID)
	}

	// Cleanly shut down Engine 1.
	if err := eng1.Shutdown(ctx); err != nil {
		t.Fatalf("eng1.Shutdown: %v", err)
	}

	// Boot Engine 2 on the new BuildCommit!
	resumeDelivered := make(chan domain.TurnInput, 2)
	var eng2RunDS *mockDriverSession
	drv2 := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex", SupportsNativeResume: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(200, spec.NativeSessionID, sink)
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				mu.Lock()
				sentOrderBySid[spec.SessionID] = append(sentOrderBySid[spec.SessionID], input.Text)
				mu.Unlock()
				resumeDelivered <- input
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			if err := onSpawned(domain.RuntimeLease{SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 200, PGID: 200}); err != nil {
				return nil, err
			}
			mu.Lock()
			if spec.SessionID == runningID {
				eng2RunDS = ds
			}
			mu.Unlock()
			return ds, nil
		},
	}

	eng2, err := engine.New(engine.Config{
		DataDir:     dataDir,
		Store:       st,
		Drivers:     map[string]domain.HarnessDriver{"codex": drv2},
		BuildCommit: testBuildCommitV2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng2.Start(ctx); err != nil {
		t.Fatalf("eng2.Start: %v", err)
	}
	defer func() { _ = eng2.Shutdown(ctx) }()

	// update-resume.json MUST be deleted immediately (one-shot).
	if _, err := os.Stat(planPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected update-resume.json deleted after Start, stat err = %v", err)
	}

	// First delivered turn on eng2 MUST be the update-resume prompt (NOT the queued message!).
	var firstTurn domain.TurnInput
	select {
	case firstTurn = <-resumeDelivered:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for auto-resume delivery")
	}
	if !strings.Contains(firstTurn.Text, "ZAVOD server restarted to apply an update") {
		t.Fatalf("first delivered input = %q, want update-resume prompt", firstTurn.Text)
	}

	// Verify persisted message event carries origin="update_resume".
	snap, err := st.ReadSessionSnapshot(ctx, runningID)
	if err != nil {
		t.Fatal(err)
	}
	foundOrigin := false
	for _, ev := range snap.Events {
		if ev.Kind != domain.StreamEventKindMessage {
			continue
		}
		var payload domain.MessageEventPayload
		if json.Unmarshal(ev.PayloadJSON, &payload) == nil && payload.Origin == domain.MessageOriginUpdateResume {
			foundOrigin = true
			break
		}
	}
	if !foundOrigin {
		t.Fatalf("expected persisted message event with origin=update_resume")
	}

	// Complete the resumed turn -> queued follow-up message MUST now dispatch second!
	rawDone, _ := json.Marshal(domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusCompleted,
	})
	mu.Lock()
	ds := eng2RunDS
	mu.Unlock()
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		TurnID:      firstTurn.TurnID,
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: rawDone,
	}); err != nil {
		t.Fatalf("complete resumed turn: %v", err)
	}

	var secondTurn domain.TurnInput
	select {
	case secondTurn = <-resumeDelivered:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for queued message after resumed turn completed")
	}
	if secondTurn.Text != "queued follow-up message" {
		t.Fatalf("second delivered input = %q, want queued follow-up message", secondTurn.Text)
	}

	// Verify ineligible sessions were never resumed.
	mu.Lock()
	if len(sentOrderBySid[waitingID]) != 0 || len(sentOrderBySid[pausedID]) != 0 || len(sentOrderBySid[noNativeID]) != 0 {
		t.Fatalf("ineligible sessions were unexpectedly resumed: %+v", sentOrderBySid)
	}
	mu.Unlock()
}

func TestUpdateResumeSkipsExpiredMismatchedUncertainAndIneligibleSessions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	seedInterrupted := func(st *mockStore, id, nativeID string, status domain.SessionStatus, paused, uncertain bool) {
		_, err := st.CreateSession(ctx, domain.CreateSessionCmd{
			CommandID: "c-" + id,
			SessionID: id,
			Title:     id,
			Harness:   "codex",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.UpdateSessionRuntime(ctx, id, status, &nativeID); err != nil {
			t.Fatal(err)
		}
		if paused {
			if _, err := st.SetQueuePaused(ctx, id, true); err != nil {
				t.Fatal(err)
			}
		}
		if uncertain {
			lease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
				CommandID: "u-" + id,
				BodyHash:  "h-" + id,
				SessionID: id,
				TurnID:    "t-" + id,
				AttemptID: "a-" + id,
				Mode:      domain.InputModeSend,
				Text:      "uncertain",
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.FinishDelivery(ctx, lease.Attempt.AttemptID, domain.DeliveryStateUncertain, "broken"); err != nil {
				t.Fatal(err)
			}
		}
	}

	writePlan := func(dir, targetCommit string, expiresAt time.Time, ids []string) {
		raw, err := json.Marshal(map[string]any{
			"targetCommit": targetCommit,
			"createdAt":    time.Now().UTC(),
			"expiresAt":    expiresAt,
			"sessionIds":   ids,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "update-resume.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("ignores expired plan and deletes it", func(t *testing.T) {
		dir := t.TempDir()
		st := newMockStore("n1", "e1")
		seedInterrupted(st, "s1", "nat-1", domain.SessionStatusInterrupted, false, false)
		writePlan(dir, testBuildCommitV2, time.Now().UTC().Add(-1*time.Minute), []string{"s1"})

		var called atomic.Bool
		drv := &mockDriver{
			name: "codex",
			onStart: func(context.Context, domain.LaunchSpec, func(domain.RuntimeLease) error, domain.DriverEventSink) (domain.DriverSession, error) {
				called.Store(true)
				return nil, errors.New("should not start")
			},
		}
		eng, err := engine.New(engine.Config{DataDir: dir, Store: st, Drivers: map[string]domain.HarnessDriver{"codex": drv}, BuildCommit: testBuildCommitV2})
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Start(ctx); err != nil {
			t.Fatal(err)
		}
		if err := eng.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}

		if called.Load() {
			t.Fatalf("expired update-resume.json must not launch driver")
		}
		if _, err := os.Stat(filepath.Join(dir, "update-resume.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expired update-resume.json should still be removed")
		}
	})

	t.Run("ignores commit-mismatched plan and deletes it", func(t *testing.T) {
		dir := t.TempDir()
		st := newMockStore("n1", "e1")
		seedInterrupted(st, "s1", "nat-1", domain.SessionStatusInterrupted, false, false)
		writePlan(dir, testBuildCommitV2, time.Now().UTC().Add(5*time.Minute), []string{"s1"})

		var called atomic.Bool
		drv := &mockDriver{
			name: "codex",
			onStart: func(context.Context, domain.LaunchSpec, func(domain.RuntimeLease) error, domain.DriverEventSink) (domain.DriverSession, error) {
				called.Store(true)
				return nil, errors.New("should not start")
			},
		}
		eng, err := engine.New(engine.Config{DataDir: dir, Store: st, Drivers: map[string]domain.HarnessDriver{"codex": drv}, BuildCommit: testBuildCommitV1})
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Start(ctx); err != nil {
			t.Fatal(err)
		}
		if err := eng.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}

		if called.Load() {
			t.Fatalf("commit-mismatched update-resume.json must not launch driver")
		}
		if _, err := os.Stat(filepath.Join(dir, "update-resume.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("mismatched update-resume.json should still be removed")
		}
	})

	t.Run("skips uncertain, queue_paused, empty native_session_id, and non-interrupted sessions", func(t *testing.T) {
		dir := t.TempDir()
		base := newMockStore("n1", "e1")
		st := &sqliteRecoveryMockStore{mockStore: base}
		seedInterrupted(base, "s-uncertain", "nat-u", domain.SessionStatusInterrupted, false, true)
		seedInterrupted(base, "s-paused", "nat-p", domain.SessionStatusInterrupted, true, false)
		seedInterrupted(base, "s-no-native", "", domain.SessionStatusInterrupted, false, false)
		seedInterrupted(base, "s-idle", "nat-i", domain.SessionStatusIdle, false, false)
		seedInterrupted(base, "s-waiting", "nat-w", domain.SessionStatusWaitingInput, false, false)
		seedInterrupted(base, "s-stopping", "nat-s", domain.SessionStatusStopping, false, false)

		writePlan(dir, testBuildCommitV2, time.Now().UTC().Add(5*time.Minute), []string{
			"s-uncertain", "s-paused", "s-no-native", "s-idle", "s-waiting", "s-stopping",
		})

		var called atomic.Bool
		drv := &mockDriver{
			name: "codex",
			onStart: func(context.Context, domain.LaunchSpec, func(domain.RuntimeLease) error, domain.DriverEventSink) (domain.DriverSession, error) {
				called.Store(true)
				return nil, errors.New("should not start")
			},
		}
		eng, err := engine.New(engine.Config{DataDir: dir, Store: st, Drivers: map[string]domain.HarnessDriver{"codex": drv}, BuildCommit: testBuildCommitV2})
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Start(ctx); err != nil {
			t.Fatal(err)
		}
		if err := eng.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}

		if called.Load() {
			t.Fatalf("ineligible sessions must never be auto-resumed")
		}
	})
}

// sqliteRecoveryMockStore mirrors SQLite MarkActiveSessionsInterrupted, which transitions
// running, stopping, and waiting_input sessions to interrupted during Engine.Start.
type sqliteRecoveryMockStore struct {
	*mockStore
}

func (s *sqliteRecoveryMockStore) MarkInflightUncertain(ctx context.Context) (int64, error) {
	n, err := s.mockStore.MarkInflightUncertain(ctx)
	if err != nil {
		return n, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for sid, sess := range s.sessions {
		if sess.Status == domain.SessionStatusWaitingInput {
			sess.Status = domain.SessionStatusInterrupted
			s.sessions[sid] = sess
		}
	}
	return n, nil
}
