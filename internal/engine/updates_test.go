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
	// 1. runningEligible: running + native_session_id + queued follow-up message -> resumes, then dispatches queue
	// 2. waitingSession: waiting_input (open dialog) -> must NOT resume
	// 3. pausedSession: running + queue_paused + paused queued message -> resumes active turn while keeping queue paused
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

	// Put pausedID into a real runtime+store queue_paused=true state via StopSession
	// with a queued follow-up, then start a new running turn (queue stays paused).
	if _, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "queue-paused-follow-1",
		SessionID: pausedID,
		Mode:      domain.InputModeQueue,
		Text:      "paused follow-up message",
	}); err != nil {
		t.Fatalf("SubmitInput(paused queue): %v", err)
	}
	if err := eng1.StopSession(ctx, pausedID); err != nil {
		t.Fatalf("StopSession(pausedID): %v", err)
	}
	waitCondition(t, 2*time.Second, "pausedID stopped and queue_paused", func() bool {
		sess, gErr := st.GetSession(ctx, pausedID)
		return gErr == nil && sess.Status == domain.SessionStatusInterrupted && sess.QueuePaused
	})
	if _, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "restart-paused-turn",
		SessionID: pausedID,
		Mode:      domain.InputModeSend,
		Text:      "manual turn while queue paused",
	}); err != nil {
		t.Fatalf("SubmitInput(pausedID after stop): %v", err)
	}

	// Open a pending dialog on waitingID -> moves it to waiting_input.
	mu.Lock()
	waitDS := driversBySess[waitingID]
	runDS := driversBySess[runningID]
	pausedDS := driversBySess[pausedID]
	mu.Unlock()
	if err := waitDS.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID: "dlg-1",
		Kind:      "confirm",
	}); err != nil {
		t.Fatalf("OnDialogOpen: %v", err)
	}

	// Call PrepareUpdateRestart -> writes update-resume.json and invokes StopTurn.
	if err := eng1.PrepareUpdateRestart(ctx, testBuildCommitV2); err != nil {
		t.Fatalf("PrepareUpdateRestart: %v", err)
	}
	if runDS.stopCalls.Load() < 1 {
		t.Fatalf("expected StopTurn called on running driver session")
	}
	if pausedDS.stopCalls.Load() < 1 {
		t.Fatalf("expected StopTurn called on running paused-queue driver session")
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
	if len(plan.SessionIDs) != 2 || plan.SessionIDs[0] != pausedID || plan.SessionIDs[1] != runningID {
		t.Fatalf("plan.SessionIDs = %v, want [%s %s]", plan.SessionIDs, pausedID, runningID)
	}

	// Cleanly shut down Engine 1.
	if err := eng1.Shutdown(ctx); err != nil {
		t.Fatalf("eng1.Shutdown: %v", err)
	}

	// Boot Engine 2 on the new BuildCommit!
	type deliveredTurn struct {
		sessionID string
		input     domain.TurnInput
	}
	resumeDelivered := make(chan deliveredTurn, 4)
	eng2DSBySid := make(map[string]*mockDriverSession)
	drv2 := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex", SupportsNativeResume: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(200, spec.NativeSessionID, sink)
			ds.sendHook = func(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				if guard.BeforeWrite != nil {
					if gErr := guard.BeforeWrite(); gErr != nil {
						return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "guard_rejected", Err: gErr}
					}
				}
				mu.Lock()
				sentOrderBySid[spec.SessionID] = append(sentOrderBySid[spec.SessionID], input.Text)
				mu.Unlock()
				resumeDelivered <- deliveredTurn{sessionID: spec.SessionID, input: input}
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			if err := onSpawned(domain.RuntimeLease{SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 200, PGID: 200}); err != nil {
				return nil, err
			}
			mu.Lock()
			eng2DSBySid[spec.SessionID] = ds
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

	// Both runningID and pausedID MUST receive the update-resume prompt first.
	firstTurnBySid := make(map[string]domain.TurnInput, 2)
	for len(firstTurnBySid) < 2 {
		select {
		case got := <-resumeDelivered:
			if !strings.Contains(got.input.Text, "ZAVOD server restarted to apply an update") {
				t.Fatalf("first delivered input for %s = %q, want update-resume prompt", got.sessionID, got.input.Text)
			}
			firstTurnBySid[got.sessionID] = got.input
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for auto-resume delivery, got=%v", firstTurnBySid)
		}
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

	// Complete the resumed turns on both sessions:
	// - runningID's queued follow-up message MUST dispatch second;
	// - pausedID's queue MUST stay paused so its follow-up does NOT auto-dispatch.
	rawDone, _ := json.Marshal(domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusCompleted,
	})
	mu.Lock()
	runEng2DS := eng2DSBySid[runningID]
	pausedEng2DS := eng2DSBySid[pausedID]
	mu.Unlock()
	if err := pausedEng2DS.sink.OnEvent(ctx, domain.NewStreamEvent{
		TurnID:      firstTurnBySid[pausedID].TurnID,
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: rawDone,
	}); err != nil {
		t.Fatalf("complete pausedID resumed turn: %v", err)
	}
	if err := runEng2DS.sink.OnEvent(ctx, domain.NewStreamEvent{
		TurnID:      firstTurnBySid[runningID].TurnID,
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: rawDone,
	}); err != nil {
		t.Fatalf("complete runningID resumed turn: %v", err)
	}

	var secondTurn deliveredTurn
	select {
	case secondTurn = <-resumeDelivered:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for queued message after resumed turn completed")
	}
	if secondTurn.sessionID != runningID || secondTurn.input.Text != "queued follow-up message" {
		t.Fatalf("second delivered turn = %+v, want (%s, queued follow-up message)", secondTurn, runningID)
	}

	// Verify pausedID stayed paused and did NOT auto-dispatch its queued follow-up.
	select {
	case unexpected := <-resumeDelivered:
		t.Fatalf("unexpected delivery after resumed turns completed: %+v", unexpected)
	case <-time.After(150 * time.Millisecond):
	}
	pausedSess, err := st.GetSession(ctx, pausedID)
	if err != nil || !pausedSess.QueuePaused {
		t.Fatalf("pausedID after update-resume = (%+v, %v), want QueuePaused=true", pausedSess, err)
	}

	// Verify ineligible sessions were never resumed.
	mu.Lock()
	if len(sentOrderBySid[waitingID]) != 0 || len(sentOrderBySid[noNativeID]) != 0 {
		t.Fatalf("ineligible sessions were unexpectedly resumed: %+v", sentOrderBySid)
	}
	if len(sentOrderBySid[pausedID]) != 1 {
		t.Fatalf("pausedID delivered turns = %v, want only the update-resume turn", sentOrderBySid[pausedID])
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

	t.Run("skips uncertain, empty native_session_id, and non-interrupted sessions", func(t *testing.T) {
		dir := t.TempDir()
		base := newMockStore("n1", "e1")
		st := &sqliteRecoveryMockStore{mockStore: base}
		seedInterrupted(base, "s-uncertain", "nat-u", domain.SessionStatusInterrupted, false, true)
		seedInterrupted(base, "s-no-native", "", domain.SessionStatusInterrupted, false, false)
		seedInterrupted(base, "s-idle", "nat-i", domain.SessionStatusIdle, false, false)
		seedInterrupted(base, "s-waiting", "nat-w", domain.SessionStatusWaitingInput, false, false)
		seedInterrupted(base, "s-stopping", "nat-s", domain.SessionStatusStopping, false, false)

		writePlan(dir, testBuildCommitV2, time.Now().UTC().Add(5*time.Minute), []string{
			"s-uncertain", "s-no-native", "s-idle", "s-waiting", "s-stopping",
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

func TestDirectSendAfterStopOnEmptyQueueClearsPause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st := newMockStore("node-1", "ep-1")
	delivered := make(chan domain.TurnInput, 4)
	var (
		mu       sync.Mutex
		latestDS *mockDriverSession
	)
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex", SupportsNativeResume: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(100, "native-"+spec.SessionID, sink)
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				delivered <- input
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			if err := onSpawned(domain.RuntimeLease{SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 100, PGID: 100}); err != nil {
				return nil, err
			}
			mu.Lock()
			latestDS = ds
			mu.Unlock()
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:   st,
		Drivers: map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	res, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-empty-stop",
		SessionID: "sess-empty-stop",
		Title:     "Stop then continue",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	sid := res.Session.ID

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "send-1",
		SessionID: sid,
		Mode:      domain.InputModeSend,
		Text:      "first turn",
	}); err != nil {
		t.Fatal(err)
	}
	<-delivered

	// Stop with an empty queue sets queue_paused=true.
	if err := eng.StopSession(ctx, sid); err != nil {
		t.Fatal(err)
	}
	waitCondition(t, 2*time.Second, "session interrupted and queue_paused", func() bool {
		sess, gErr := st.GetSession(ctx, sid)
		return gErr == nil && sess.Status == domain.SessionStatusInterrupted && sess.QueuePaused
	})

	// Starting a new user direct send with an empty queue clears the stale pause.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "send-2",
		SessionID: sid,
		Mode:      domain.InputModeSend,
		Text:      "second turn",
	}); err != nil {
		t.Fatal(err)
	}
	secondTurn := <-delivered
	sess, err := st.GetSession(ctx, sid)
	if err != nil || sess.QueuePaused {
		t.Fatalf("after user send on empty queue GetSession = (%+v, %v), want QueuePaused=false", sess, err)
	}

	// Enqueueing a follow-up during the second turn must enter as queued and auto-dispatch.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "queue-1",
		SessionID: sid,
		Mode:      domain.InputModeQueue,
		Text:      "follow-up after unpause",
	}); err != nil {
		t.Fatal(err)
	}

	rawDone, _ := json.Marshal(domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusCompleted,
	})
	mu.Lock()
	ds := latestDS
	mu.Unlock()
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		TurnID:      secondTurn.TurnID,
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: rawDone,
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case followUp := <-delivered:
		if followUp.Text != "follow-up after unpause" {
			t.Fatalf("follow-up text = %q, want %q", followUp.Text, "follow-up after unpause")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for queued follow-up message after stale empty pause was cleared")
	}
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
