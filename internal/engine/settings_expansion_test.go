package engine_test

import (
	"context"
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

type settingsExpansionMockStore struct {
	*autoRenameMockStore
	storageStats domain.NodeStorageStats
}

func newSettingsExpansionMockStore(nodeID, epoch string) *settingsExpansionMockStore {
	return &settingsExpansionMockStore{
		autoRenameMockStore: newAutoRenameMockStore(nodeID, epoch),
		storageStats: domain.NodeStorageStats{
			DBBytes:       128 * 1024,
			FreelistBytes: 8 * 1024,
			AutoVacuum:    2,
		},
	}
}

func (s *settingsExpansionMockStore) NodeStorageStats(context.Context) (domain.NodeStorageStats, error) {
	return s.storageStats, nil
}

func (s *settingsExpansionMockStore) CountUpdateActivity(ctx context.Context) (domain.UpdateActivity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var act domain.UpdateActivity
	for _, sess := range s.sessions {
		if sess.DeletedAt != nil {
			continue
		}
		if sess.Status == domain.SessionStatusRunning {
			act.RunningSessions++
		}
	}
	return act, nil
}

func (s *settingsExpansionMockStore) SessionHasPendingOrUncertainDelivery(context.Context, string) (bool, error) {
	return false, nil
}

type capturingOneShotDriver struct {
	*mockDriver
	mu   sync.Mutex
	reqs []domain.OneShotRequest
}

func (d *capturingOneShotDriver) CompleteOnce(_ context.Context, req domain.OneShotRequest) (string, error) {
	d.mu.Lock()
	d.reqs = append(d.reqs, req)
	d.mu.Unlock()
	return "Исправление WAL checkpoint", nil
}

func (d *capturingOneShotDriver) lastRequest() (domain.OneShotRequest, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.reqs) == 0 {
		return domain.OneShotRequest{}, false
	}
	return d.reqs[len(d.reqs)-1], true
}

func TestEngineNodeSettingsHookMetadataAndWorkspaceIdentityProjection(t *testing.T) {
	ctx := context.Background()
	st := newSettingsExpansionMockStore("node-1", "epoch-1")

	var (
		mu      sync.Mutex
		applied []domain.NodeSettings
	)
	eng, err := engine.New(engine.Config{
		Store:                      st,
		Workspace:                  &mockWorkspace{},
		ProcessKiller:              &mockKiller{},
		Drivers:                    map[string]domain.HarnessDriver{"codex": newBasicMockDriver("codex")},
		HarnessIdleTimeout:         20 * time.Minute,
		DefaultShareCodexAppServer: true,
		DefaultColdArchiveAge:      14 * 24 * time.Hour,
		DefaultColdArchiveAgeSet:   true,
		OnNodeSettingsApplied: func(s domain.NodeSettings) {
			mu.Lock()
			applied = append(applied, s)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	// Start must apply loaded settings exactly once.
	mu.Lock()
	if len(applied) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 startup apply call, got %d", len(applied))
	}
	mu.Unlock()

	// GetNodeSettings populates EffectiveDefaults and StorageStats without re-triggering hook.
	got, err := eng.GetNodeSettings(ctx)
	if err != nil {
		t.Fatalf("GetNodeSettings: %v", err)
	}
	if got.EffectiveDefaults == nil ||
		got.EffectiveDefaults.HarnessIdleTimeoutMinutes != 20 ||
		!got.EffectiveDefaults.ShareCodexAppServer ||
		got.EffectiveDefaults.ColdArchiveAgeDays != 14 {
		t.Fatalf("EffectiveDefaults = %+v", got.EffectiveDefaults)
	}
	if got.StorageStats == nil || got.StorageStats.DBBytes != 128*1024 || got.StorageStats.AutoVacuum != 2 {
		t.Fatalf("StorageStats = %+v", got.StorageStats)
	}
	mu.Lock()
	if len(applied) != 1 {
		mu.Unlock()
		t.Fatalf("unchanged GetNodeSettings triggered hook (count=%d)", len(applied))
	}
	mu.Unlock()

	// UpdateNodeSettings fires hook, updates live MCPSessionAccessMode, and projects Workspace onto NodeIdentity.
	tr, fl := true, false
	updated, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
		ExpectedVersion: 0,
		Settings: domain.NodeSettings{
			MCP: &domain.MCPSettings{AccessMode: "read_only", SubagentWakeMode: "queue"},
			Workspace: &domain.WorkspaceSettings{
				ProjectRoots:      []string{"~/code"},
				CloneTargetDir:    "~/clones",
				DefaultGitMode:    "worktree",
				SyncReposCheckout: &fl,
				SyncReposWorktree: &tr,
			},
		},
	})
	if err != nil {
		t.Fatalf("UpdateNodeSettings: %v", err)
	}
	if updated.Version != 1 || updated.StorageStats == nil || updated.EffectiveDefaults == nil {
		t.Fatalf("updated state missing metadata: %+v", updated)
	}
	if eng.MCPSessionAccessMode() != domain.MCPSessionAccessReadOnly {
		t.Fatalf("MCPSessionAccessMode = %q, want read_only", eng.MCPSessionAccessMode())
	}
	mu.Lock()
	if len(applied) != 2 || applied[1].Workspace == nil || applied[1].Workspace.CloneTargetDir != "~/clones" {
		mu.Unlock()
		t.Fatalf("unexpected applied history: %+v", applied)
	}
	mu.Unlock()

	id, err := eng.NodeIdentity(ctx)
	if err != nil {
		t.Fatalf("NodeIdentity: %v", err)
	}
	if id.Workspace == nil || id.Workspace.DefaultGitMode != "worktree" ||
		id.Workspace.SyncReposWorktree == nil || !*id.Workspace.SyncReposWorktree ||
		id.Workspace.SyncReposCheckout == nil || *id.Workspace.SyncReposCheckout {
		t.Fatalf("NodeIdentity.Workspace = %+v", id.Workspace)
	}
}

func TestEngineAutoRenamePassesLanguageAndStyleHint(t *testing.T) {
	ctx := context.Background()
	st := newSettingsExpansionMockStore("node-1", "epoch-1")
	drv := &capturingOneShotDriver{mockDriver: newBasicMockDriver("codex")}

	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     &mockWorkspace{},
		ProcessKiller: &mockKiller{},
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
		ExpectedVersion: 0,
		Settings: domain.NodeSettings{
			AutoRename: domain.AutoRenameSettings{
				Enabled:   true,
				Harness:   "codex",
				ModelID:   "gpt-5.4",
				Language:  "ru",
				StyleHint: "Include area prefix when obvious",
			},
		},
	}); err != nil {
		t.Fatalf("UpdateNodeSettings: %v", err)
	}

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-rename-create",
		Harness:   "codex",
		Title:     "New session",
	})
	if err != nil {
		t.Fatal(err)
	}
	st.dialogueOverride = map[string][]domain.DialogueMessage{
		created.Session.ID: {{Role: "user", Text: "Fix SQLite WAL checkpoint race"}},
	}

	sess, err := eng.RegenerateSessionTitle(ctx, created.Session.ID)
	if err != nil {
		t.Fatalf("RegenerateSessionTitle: %v", err)
	}
	if sess.Title != "Исправление WAL checkpoint" {
		t.Fatalf("regenerated title = %q", sess.Title)
	}
	req, ok := drv.lastRequest()
	if !ok {
		t.Fatal("expected CompleteOnce call")
	}
	if !strings.Contains(req.SystemPrompt, "Always write the title in Russian") ||
		!strings.Contains(req.SystemPrompt, "Include area prefix when obvious") {
		t.Fatalf("system prompt missing language/styleHint:\n%s", req.SystemPrompt)
	}
}

func TestEngineSubagentWakeQueueModeSkipsSteerOnBusyParent(t *testing.T) {
	ctx := context.Background()
	st := newSettingsExpansionMockStore("node-1", "epoch-1")
	var (
		dsMu       sync.Mutex
		lastDS     *mockDriverSession
		steerCount atomic.Int32
	)
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex", SupportsSteer: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, spawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			if err := spawned(domain.RuntimeLease{PID: 5101, PGID: 5101}); err != nil {
				return nil, err
			}
			ds := newMockDriverSession(5101, "native-"+spec.SessionID, sink)
			ds.steerHook = func(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
				steerCount.Add(1)
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			dsMu.Lock()
			lastDS = ds
			dsMu.Unlock()
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     &mockWorkspace{},
		ProcessKiller: &mockKiller{},
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
		ExpectedVersion: 0,
		Settings: domain.NodeSettings{
			MCP: &domain.MCPSettings{SubagentWakeMode: "queue"},
		},
	}); err != nil {
		t.Fatalf("UpdateNodeSettings: %v", err)
	}

	parent, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "wake-parent",
		Harness:   "codex",
		Title:     "Parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "parent-turn-1",
		SessionID: parent.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "Long running parent work",
	}); err != nil {
		t.Fatal(err)
	}
	waitCondition(t, 2*time.Second, "parent turn running", func() bool {
		dsMu.Lock()
		defer dsMu.Unlock()
		return lastDS != nil
	})

	// While parent is running and subagentWakeMode=queue, wake must queue instead of steering.
	res, err := eng.DeliverSubagentWake(ctx, domain.SubagentWakeRequest{
		ParentSessionID: parent.Session.ID,
		StreamID:        parent.Session.ID + ":sub-1",
		WakeToken:       "tok-1",
		Text:            "Subagent finished task",
	})
	if err != nil {
		t.Fatalf("DeliverSubagentWake: %v", err)
	}
	if res.DeliveredDirect || res.QueuedMessage == nil {
		t.Fatalf("expected queued wake in queue mode, got %+v", res)
	}
	if steerCount.Load() != 0 {
		t.Fatalf("expected 0 steer calls in queue mode, got %d", steerCount.Load())
	}
}

func TestEngineUpdateAutoResumeDisabled(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st := newSettingsExpansionMockStore("node-1", "epoch-1")
	var (
		dsMu   sync.Mutex
		liveDS *mockDriverSession
	)
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, spawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			if err := spawned(domain.RuntimeLease{PID: 6101, PGID: 6101}); err != nil {
				return nil, err
			}
			ds := newMockDriverSession(6101, "native-"+spec.SessionID, sink)
			dsMu.Lock()
			liveDS = ds
			dsMu.Unlock()
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		DataDir:       dataDir,
		Store:         st,
		Workspace:     &mockWorkspace{},
		ProcessKiller: &mockKiller{},
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	fl := false
	if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
		ExpectedVersion: 0,
		Settings: domain.NodeSettings{
			Updates: &domain.NodeUpdateSettings{AutoResumeOnUpdate: &fl},
		},
	}); err != nil {
		t.Fatalf("UpdateNodeSettings: %v", err)
	}

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "upd-sess",
		Harness:   "codex",
		Title:     "Active Work",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "upd-turn-1",
		SessionID: created.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "Working...",
	}); err != nil {
		t.Fatal(err)
	}
	waitCondition(t, 2*time.Second, "active turn launched", func() bool {
		dsMu.Lock()
		defer dsMu.Unlock()
		return liveDS != nil
	})

	// CountUpdateActivity must report 0 resumable sessions with auto_resume_disabled.
	act, err := eng.CountUpdateActivity(ctx)
	if err != nil {
		t.Fatalf("CountUpdateActivity: %v", err)
	}
	if act.RunningSessions != 1 || act.ResumableSessions == nil || *act.ResumableSessions != 0 ||
		act.NonResumableReasons["auto_resume_disabled"] != 1 {
		t.Fatalf("CountUpdateActivity = %+v, want Running=1 Resumable=0 auto_resume_disabled=1", act)
	}

	// Seed a stale update-resume.json to verify PrepareUpdateRestart removes it instead of writing a plan.
	stalePlan := filepath.Join(dataDir, "update-resume.json")
	if err := os.WriteFile(stalePlan, []byte(`{"sessionIds":["stale"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := eng.PrepareUpdateRestart(ctx, "0123456789abcdef0123456789abcdef01234567"); err != nil {
		t.Fatalf("PrepareUpdateRestart: %v", err)
	}
	if _, err := os.Stat(stalePlan); !os.IsNotExist(err) {
		t.Fatalf("expected update-resume.json to be removed when autoResumeOnUpdate=false, stat err=%v", err)
	}
	dsMu.Lock()
	stops := liveDS.stopCalls.Load()
	dsMu.Unlock()
	if stops == 0 {
		t.Fatal("expected active driver turn to receive graceful StopTurn even when autoResumeOnUpdate=false")
	}
}
