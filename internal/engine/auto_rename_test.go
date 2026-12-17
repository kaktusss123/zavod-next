package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

type autoRenameMockStore struct {
	*mockStore

	settingsMu       sync.Mutex
	settingsVersion  int64
	settings         domain.NodeSettings
	dialogueOverride map[string][]domain.DialogueMessage
}

func newAutoRenameMockStore(nodeID, epoch string) *autoRenameMockStore {
	return &autoRenameMockStore{
		mockStore: newMockStore(nodeID, epoch),
		settings:  domain.DefaultNodeSettings(),
	}
}

func (s *autoRenameMockStore) GetNodeSettings(context.Context) (domain.NodeSettingsState, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	return domain.NodeSettingsState{
		Version:  s.settingsVersion,
		Settings: s.settings,
	}, nil
}

func (s *autoRenameMockStore) UpdateNodeSettings(_ context.Context, expectedVersion int64, settings domain.NodeSettings) (domain.NodeSettingsState, error) {
	norm, err := domain.ValidateAndNormalizeNodeSettings(settings)
	if err != nil {
		return domain.NodeSettingsState{}, err
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if s.settingsVersion != expectedVersion {
		return domain.NodeSettingsState{}, domain.ErrConflict
	}
	s.settingsVersion++
	s.settings = norm
	now := time.Now().UTC()
	return domain.NodeSettingsState{
		Version:   s.settingsVersion,
		Settings:  norm,
		UpdatedAt: &now,
	}, nil
}

func (s *autoRenameMockStore) ReadSessionDialogue(_ context.Context, sessionID string) ([]domain.DialogueMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok || sess.DeletedAt != nil {
		return nil, domain.ErrNotFound
	}
	if s.dialogueOverride != nil {
		if msgs, has := s.dialogueOverride[sessionID]; has {
			return append([]domain.DialogueMessage(nil), msgs...), nil
		}
	}
	var out []domain.DialogueMessage
	for _, ev := range s.events[sessionID] {
		if ev.Kind != domain.StreamEventKindMessage {
			continue
		}
		var p domain.MessageEventPayload
		if json.Unmarshal(ev.PayloadJSON, &p) != nil {
			continue
		}
		if p.Origin == domain.MessageOriginUpdateResume || p.Delta {
			continue
		}
		if p.Role != "user" && p.Role != "assistant" {
			continue
		}
		out = append(out, domain.DialogueMessage{Role: p.Role, Text: p.Text})
	}
	return out, nil
}

func (s *autoRenameMockStore) UpdateSessionTitleIfMatch(
	_ context.Context,
	sessionID, expectedTitle, newTitle string,
	allowManual bool,
) (domain.Session, *domain.StreamEvent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok || sess.DeletedAt != nil {
		return domain.Session{}, nil, false, domain.ErrNotFound
	}
	if sess.Title != expectedTitle || (!allowManual && sess.TitleManual) {
		return sess, nil, false, nil
	}
	sess.Title = newTitle
	sess.UpdatedAt = time.Now().UTC()
	s.sessions[sessionID] = sess
	raw, _ := json.Marshal(domain.SessionEventPayload{
		Kind:    domain.StreamEventKindSession,
		Action:  domain.SessionMutationUpdated,
		Session: &sess,
	})
	ev := domain.StreamEvent{
		Seq:         s.nextSeqLocked(),
		SessionID:   sessionID,
		StreamID:    "root:" + sessionID,
		Kind:        domain.StreamEventKindSession,
		PayloadJSON: raw,
		CreatedAt:   sess.UpdatedAt,
	}
	s.events[sessionID] = append(s.events[sessionID], ev)
	return sess, &ev, true, nil
}

type oneShotMockDriver struct {
	*mockDriver
	completeFn func(ctx context.Context, req domain.OneShotRequest) (string, error)
}

func (d *oneShotMockDriver) CompleteOnce(ctx context.Context, req domain.OneShotRequest) (string, error) {
	return d.completeFn(ctx, req)
}

func newAutoRenameTestEngine(
	t *testing.T,
	st *autoRenameMockStore,
	completeFn func(ctx context.Context, req domain.OneShotRequest) (string, error),
) *engine.Engine {
	t.Helper()
	drv := &oneShotMockDriver{
		mockDriver: &mockDriver{
			name: "codex",
			caps: domain.Capabilities{Harness: "codex", Availability: domain.HarnessReady},
			onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
				if err := onSpawned(domain.RuntimeLease{SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 100, PGID: 100}); err != nil {
					return nil, err
				}
				ds := newMockDriverSession(100, "native-"+spec.SessionID, sink)
				ds.sendHook = func(ctx context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
					if sink != nil {
						raw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
						_ = sink.OnEvent(ctx, domain.NewStreamEvent{TurnID: input.TurnID, Kind: domain.StreamEventKindTurn, PayloadJSON: raw})
					}
					return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
				}
				return ds, nil
			},
		},
		completeFn: completeFn,
	}
	// Include a non-OneShotCompleter driver to verify NodeIdentity rejects unsupported harnesses.
	plainDrv := &mockDriver{
		name: "plain",
		caps: domain.Capabilities{Harness: "plain", Availability: domain.HarnessReady},
	}

	eng, err := engine.New(engine.Config{
		Store:   st,
		Drivers: map[string]domain.HarnessDriver{"codex": drv, "plain": plainDrv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(t.Context()); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = eng.Shutdown(shutCtx)
	})
	return eng
}

func waitForSessionTitle(t *testing.T, st *autoRenameMockStore, sessionID, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		sess, err := st.GetSession(t.Context(), sessionID)
		if err == nil && sess.Title == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	sess, _ := st.GetSession(t.Context(), sessionID)
	t.Fatalf("session %s title = %q, want %q", sessionID, sess.Title, want)
}

func TestEngineNodeIdentityAutoRenameEnabled(t *testing.T) {
	ctx := t.Context()
	st := newAutoRenameMockStore("node-1", "epoch-1")
	eng := newAutoRenameTestEngine(t, st, func(context.Context, domain.OneShotRequest) (string, error) {
		return "Unused", nil
	})

	id, err := eng.NodeIdentity(ctx)
	if err != nil {
		t.Fatalf("NodeIdentity: %v", err)
	}
	if id.AutoRenameEnabled {
		t.Fatalf("AutoRenameEnabled = true by default, want false")
	}

	// Configured with driver that does NOT implement OneShotCompleter -> still false.
	if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
		ExpectedVersion: 0,
		Settings: domain.NodeSettings{
			AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "plain", ModelID: "m1"},
		},
	}); err != nil {
		t.Fatalf("UpdateNodeSettings(plain): %v", err)
	}
	if id, _ = eng.NodeIdentity(ctx); id.AutoRenameEnabled {
		t.Fatalf("AutoRenameEnabled = true for non-OneShotCompleter driver, want false")
	}

	// Configured with OneShotCompleter driver -> true.
	if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
		ExpectedVersion: 1,
		Settings: domain.NodeSettings{
			AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "codex", ModelID: "gpt-5.4", ThinkingLevel: "low"},
		},
	}); err != nil {
		t.Fatalf("UpdateNodeSettings(codex): %v", err)
	}
	if id, _ = eng.NodeIdentity(ctx); !id.AutoRenameEnabled {
		t.Fatalf("AutoRenameEnabled = false for configured OneShotCompleter driver, want true")
	}

	// Disabling flips it back to false.
	if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
		ExpectedVersion: 2,
		Settings: domain.NodeSettings{
			AutoRename: domain.AutoRenameSettings{Enabled: false, Harness: "codex", ModelID: "gpt-5.4"},
		},
	}); err != nil {
		t.Fatalf("UpdateNodeSettings(disable): %v", err)
	}
	if id, _ = eng.NodeIdentity(ctx); id.AutoRenameEnabled {
		t.Fatalf("AutoRenameEnabled = true after disable, want false")
	}
}

func TestEngineInitialAutoRenameLifecycle(t *testing.T) {
	ctx := t.Context()
	st := newAutoRenameMockStore("node-1", "epoch-1")
	var calls atomic.Int32
	eng := newAutoRenameTestEngine(t, st, func(_ context.Context, req domain.OneShotRequest) (string, error) {
		calls.Add(1)
		if req.ModelID != "gpt-5.4" || req.ThinkingLevel != "low" {
			return "", errors.New("unexpected model/thinking")
		}
		return `"Fix OIDC token refresh."`, nil
	})

	if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
		ExpectedVersion: 0,
		Settings: domain.NodeSettings{
			AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "codex", ModelID: "gpt-5.4", ThinkingLevel: "low"},
		},
	}); err != nil {
		t.Fatalf("UpdateNodeSettings: %v", err)
	}

	t.Run("renames once on first user message and never on second turn", func(t *testing.T) {
		calls.Store(0)
		shellSub, err := eng.SubscribeShell(ctx)
		if err != nil {
			t.Fatalf("SubscribeShell: %v", err)
		}
		defer shellSub.Close()

		created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
			Title:   "Placeholder title",
			Harness: "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-turn-1",
			SessionID: created.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "Please fix OIDC token refresh failing after key rotation",
		}); err != nil {
			t.Fatalf("SubmitInput turn 1: %v", err)
		}

		waitForSessionTitle(t, st, created.Session.ID, "Fix OIDC token refresh")

		// Verify a shell delta carried the updated title.
		foundShellTitle := false
		deadline := time.After(2 * time.Second)
		for !foundShellTitle {
			select {
			case delta := <-shellSub.Events():
				for _, u := range delta.Upserts {
					if u.ID == created.Session.ID && u.Title == "Fix OIDC token refresh" {
						foundShellTitle = true
					}
				}
			case <-deadline:
				t.Fatalf("did not observe ShellDelta with auto-renamed title")
			}
		}

		// Turn 2 must NOT trigger auto-rename again.
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-turn-2",
			SessionID: created.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "Now run tests",
		}); err != nil {
			t.Fatalf("SubmitInput turn 2: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
		if got := calls.Load(); got != 1 {
			t.Fatalf("CompleteOnce call count = %d, want 1", got)
		}
	})

	t.Run("skips auto-rename when TitleManual is true", func(t *testing.T) {
		calls.Store(0)
		created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
			Title:       "My Manual Title",
			TitleManual: true,
			Harness:     "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-manual-1",
			SessionID: created.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "First prompt",
		}); err != nil {
			t.Fatalf("SubmitInput: %v", err)
		}
		time.Sleep(60 * time.Millisecond)
		if got := calls.Load(); got != 0 {
			t.Fatalf("CompleteOnce calls = %d for manual title, want 0", got)
		}
		sess, _ := st.GetSession(ctx, created.Session.ID)
		if sess.Title != "My Manual Title" {
			t.Fatalf("title = %q, want %q", sess.Title, "My Manual Title")
		}
	})

	t.Run("skips pre-existing multi-turn session after restart (userCount > 1)", func(t *testing.T) {
		calls.Store(0)
		created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
			Title:   "Old Session Title",
			Harness: "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		// Simulate an older persisted turn already in store before this first post-restart message.
		st.mu.Lock()
		st.dialogueOverride = map[string][]domain.DialogueMessage{
			created.Session.ID: {
				{Role: "user", Text: "Old turn 1"},
				{Role: "assistant", Text: "Old reply 1"},
				{Role: "user", Text: "Post-restart turn 2"},
			},
		}
		st.mu.Unlock()
		t.Cleanup(func() {
			st.mu.Lock()
			delete(st.dialogueOverride, created.Session.ID)
			st.mu.Unlock()
		})

		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-restart-2",
			SessionID: created.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "Post-restart turn 2",
		}); err != nil {
			t.Fatalf("SubmitInput: %v", err)
		}
		time.Sleep(60 * time.Millisecond)
		if got := calls.Load(); got != 0 {
			t.Fatalf("CompleteOnce calls = %d for multi-turn session, want 0", got)
		}
		sess, _ := st.GetSession(ctx, created.Session.ID)
		if sess.Title != "Old Session Title" {
			t.Fatalf("title = %q, want %q", sess.Title, "Old Session Title")
		}
	})
}

func TestEngineRegenerateCancelsInFlightAutoRenameAndEnforcesSingleFlight(t *testing.T) {
	ctx := t.Context()
	st := newAutoRenameMockStore("node-1", "epoch-1")

	autoStarted := make(chan struct{})
	autoCancelled := make(chan struct{})
	manualStarted := make(chan struct{})
	releaseManual := make(chan struct{})
	var callNum atomic.Int32

	eng := newAutoRenameTestEngine(t, st, func(callCtx context.Context, req domain.OneShotRequest) (string, error) {
		n := callNum.Add(1)
		if n == 1 {
			// First call is automatic initial rename; block until cancelled by manual RegenerateSessionTitle.
			close(autoStarted)
			<-callCtx.Done()
			close(autoCancelled)
			return "", callCtx.Err()
		}
		// Second call is manual RegenerateSessionTitle; hold to test concurrent single-flight conflict.
		close(manualStarted)
		<-releaseManual
		if !strings.Contains(req.Prompt, "Build search UI") {
			return "", errors.New("prompt missing conversation")
		}
		return "Build FTS5 search interface", nil
	})

	if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
		ExpectedVersion: 0,
		Settings: domain.NodeSettings{
			AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "codex", ModelID: "gpt-5.4"},
		},
	}); err != nil {
		t.Fatalf("UpdateNodeSettings: %v", err)
	}

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Placeholder",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Empty session fails manual regeneration with ErrBadRequest.
	if _, err := eng.RegenerateSessionTitle(ctx, created.Session.ID); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("RegenerateSessionTitle(empty) err = %v, want ErrBadRequest", err)
	}
	// Unknown session returns ErrNotFound.
	if _, err := eng.RegenerateSessionTitle(ctx, "missing-session"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("RegenerateSessionTitle(missing) err = %v, want ErrNotFound", err)
	}

	// Send first user input so initial auto-rename starts and parks.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-race-1",
		SessionID: created.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "Build search UI with SQLite FTS5",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	<-autoStarted

	// Launch manual RegenerateSessionTitle; it must cancel the in-flight auto-rename.
	type regenResult struct {
		sess domain.Session
		err  error
	}
	manualDone := make(chan regenResult, 1)
	go func() {
		sess, err := eng.RegenerateSessionTitle(ctx, created.Session.ID)
		manualDone <- regenResult{sess: sess, err: err}
	}()

	select {
	case <-autoCancelled:
	case <-time.After(2 * time.Second):
		t.Fatalf("in-flight auto-rename was not cancelled when manual RegenerateSessionTitle started")
	}
	<-manualStarted

	// A concurrent manual RegenerateSessionTitle on the same session must fail with ErrConflict.
	if _, err := eng.RegenerateSessionTitle(ctx, created.Session.ID); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("concurrent RegenerateSessionTitle err = %v, want ErrConflict", err)
	}

	close(releaseManual)
	res := <-manualDone
	if res.err != nil {
		t.Fatalf("RegenerateSessionTitle: %v", res.err)
	}
	if res.sess.Title != "Build FTS5 search interface" {
		t.Fatalf("regenerated title = %q, want %q", res.sess.Title, "Build FTS5 search interface")
	}
}

func TestEngineAutoRenameDoesNotOverwriteManualPatch(t *testing.T) {
	ctx := t.Context()
	st := newAutoRenameMockStore("node-1", "epoch-1")

	autoStarted := make(chan struct{})
	releaseAuto := make(chan struct{})
	eng := newAutoRenameTestEngine(t, st, func(_ context.Context, _ domain.OneShotRequest) (string, error) {
		close(autoStarted)
		<-releaseAuto
		return "Stale Auto Title", nil
	})

	if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
		ExpectedVersion: 0,
		Settings: domain.NodeSettings{
			AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "codex", ModelID: "gpt-5.4"},
		},
	}); err != nil {
		t.Fatalf("UpdateNodeSettings: %v", err)
	}

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Initial Placeholder",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-patch-race",
		SessionID: created.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "Investigate memory leak",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	<-autoStarted

	// User renames manually while auto-rename is in flight.
	manual := "Custom User Title"
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: created.Session.ID,
		Title:     &manual,
	}); err != nil {
		t.Fatalf("PatchSession: %v", err)
	}
	close(releaseAuto)
	time.Sleep(50 * time.Millisecond)

	sess, err := st.GetSession(ctx, created.Session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if sess.Title != manual {
		t.Fatalf("title = %q, want manual title %q preserved", sess.Title, manual)
	}
}

func waitTitleStateEvent(t *testing.T, ch <-chan domain.SessionTitleState, sessionID string, want bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("title state channel closed before receiving session=%s generating=%v", sessionID, want)
			}
			if ev.SessionID == sessionID && ev.Generating == want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for title state session=%s generating=%v", sessionID, want)
		}
	}
}

func TestEngineTitleGeneratingLifecycleAndNotifications(t *testing.T) {
	ctx := t.Context()

	t.Run("initial auto-rename hydrates snapshots, emits start/stop, and clears atomically on commit", func(t *testing.T) {
		st := newAutoRenameMockStore("node-1", "epoch-1")
		started := make(chan struct{})
		release := make(chan struct{})
		eng := newAutoRenameTestEngine(t, st, func(_ context.Context, _ domain.OneShotRequest) (string, error) {
			close(started)
			<-release
			return "Generated Initial Title", nil
		})
		if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings: domain.NodeSettings{
				AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "codex", ModelID: "gpt-5.4"},
			},
		}); err != nil {
			t.Fatalf("UpdateNodeSettings: %v", err)
		}

		titleSub, err := eng.SubscribeTitleState(ctx)
		if err != nil {
			t.Fatalf("SubscribeTitleState: %v", err)
		}
		defer titleSub.Close()

		created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Prompt draft", Harness: "codex"})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-tg-1",
			SessionID: created.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "Please debug title shimmer animation",
		}); err != nil {
			t.Fatalf("SubmitInput: %v", err)
		}

		waitTitleStateEvent(t, titleSub.Events(), created.Session.ID, true)
		<-started

		// Mid-flight shell & session snapshots must report TitleGenerating=true.
		shellSub, err := eng.SubscribeShell(ctx)
		if err != nil {
			t.Fatalf("SubscribeShell: %v", err)
		}
		defer shellSub.Close()
		foundShell := false
		for _, item := range shellSub.Snapshot().Items {
			if item.ID == created.Session.ID {
				foundShell = true
				if !item.TitleGenerating {
					t.Fatalf("SubscribeShell snapshot TitleGenerating = false, want true")
				}
			}
		}
		if !foundShell {
			t.Fatalf("session %s missing from SubscribeShell snapshot", created.Session.ID)
		}

		sessSub, err := eng.SubscribeSession(ctx, created.Session.ID, "", 0)
		if err != nil {
			t.Fatalf("SubscribeSession: %v", err)
		}
		defer sessSub.Close()
		if sessSub.Initial().Snapshot == nil || !sessSub.Initial().Snapshot.Session.TitleGenerating {
			t.Fatalf("SubscribeSession snapshot TitleGenerating = false, want true")
		}

		close(release)

		// ShellDelta committing the new title must already carry TitleGenerating=false.
		deadline := time.After(3 * time.Second)
		gotRenamedDelta := false
		for !gotRenamedDelta {
			select {
			case delta := <-shellSub.Events():
				for _, u := range delta.Upserts {
					if u.ID == created.Session.ID && u.Title == "Generated Initial Title" {
						if u.TitleGenerating {
							t.Fatalf("committed rename ShellDelta still had TitleGenerating=true")
						}
						gotRenamedDelta = true
					}
				}
			case <-deadline:
				t.Fatalf("timed out waiting for renamed ShellDelta")
			}
		}
		waitTitleStateEvent(t, titleSub.Events(), created.Session.ID, false)
	})

	t.Run("initial auto-rename failure and manual rename clear generating state cleanly", func(t *testing.T) {
		st := newAutoRenameMockStore("node-1", "epoch-1")
		var failMode atomic.Bool
		failMode.Store(true)
		started := make(chan struct{}, 2)
		release := make(chan struct{})
		eng := newAutoRenameTestEngine(t, st, func(callCtx context.Context, _ domain.OneShotRequest) (string, error) {
			started <- struct{}{}
			if failMode.Load() {
				return "", errors.New("model failed")
			}
			select {
			case <-release:
				return "Late Auto Title", nil
			case <-callCtx.Done():
				return "", callCtx.Err()
			}
		})
		if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings: domain.NodeSettings{
				AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "codex", ModelID: "gpt-5.4"},
			},
		}); err != nil {
			t.Fatalf("UpdateNodeSettings: %v", err)
		}

		titleSub, err := eng.SubscribeTitleState(ctx)
		if err != nil {
			t.Fatalf("SubscribeTitleState: %v", err)
		}
		defer titleSub.Close()

		// 1. Failing initial auto-rename clears generating immediately.
		s1, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Will fail", Harness: "codex"})
		if err != nil {
			t.Fatalf("CreateSession(1): %v", err)
		}
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-tg-fail",
			SessionID: s1.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "First prompt",
		}); err != nil {
			t.Fatalf("SubmitInput(1): %v", err)
		}
		waitTitleStateEvent(t, titleSub.Events(), s1.Session.ID, true)
		waitTitleStateEvent(t, titleSub.Events(), s1.Session.ID, false)

		// 2. Manual PatchSession(Title) clears generating before publishing ShellDelta.
		failMode.Store(false)
		s2, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Will manual rename", Harness: "codex"})
		if err != nil {
			t.Fatalf("CreateSession(2): %v", err)
		}
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-tg-manual",
			SessionID: s2.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "Another first prompt",
		}); err != nil {
			t.Fatalf("SubmitInput(2): %v", err)
		}
		waitTitleStateEvent(t, titleSub.Events(), s2.Session.ID, true)
		<-started

		manual := "User Custom Title"
		patched, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
			SessionID: s2.Session.ID,
			Title:     &manual,
		})
		if err != nil {
			t.Fatalf("PatchSession: %v", err)
		}
		if patched.TitleGenerating {
			t.Fatalf("PatchSession returned TitleGenerating=true, want false")
		}
		waitTitleStateEvent(t, titleSub.Events(), s2.Session.ID, false)
		close(release)
	})

	t.Run("multi-turn session after restart does not flicker titleGenerating", func(t *testing.T) {
		st := newAutoRenameMockStore("node-1", "epoch-1")
		eng1 := newAutoRenameTestEngine(t, st, func(_ context.Context, _ domain.OneShotRequest) (string, error) {
			return "Should Not Run", nil
		})
		created, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{Title: "Existing multi-turn", Harness: "codex"})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-mt-1",
			SessionID: created.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "Turn 1",
		}); err != nil {
			t.Fatalf("SubmitInput(1): %v", err)
		}

		// Simulate restart with fresh engine instance & auto-rename enabled.
		eng2 := newAutoRenameTestEngine(t, st, func(_ context.Context, _ domain.OneShotRequest) (string, error) {
			t.Errorf("CompleteOnce must not run on multi-turn session")
			return "Unexpected", nil
		})
		if _, err := eng2.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings: domain.NodeSettings{
				AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "codex", ModelID: "gpt-5.4"},
			},
		}); err != nil {
			t.Fatalf("UpdateNodeSettings: %v", err)
		}
		titleSub, err := eng2.SubscribeTitleState(ctx)
		if err != nil {
			t.Fatalf("SubscribeTitleState: %v", err)
		}
		defer titleSub.Close()

		if _, err := eng2.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-mt-2",
			SessionID: created.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "Turn 2",
		}); err != nil {
			t.Fatalf("SubmitInput(2): %v", err)
		}
		select {
		case ev := <-titleSub.Events():
			t.Fatalf("unexpected title state flicker on multi-turn session: %+v", ev)
		case <-time.After(120 * time.Millisecond):
		}
	})

	t.Run("manual RegenerateSessionTitle emits start/stop on success and error", func(t *testing.T) {
		st := newAutoRenameMockStore("node-1", "epoch-1")
		var calls atomic.Int32
		started := make(chan struct{}, 2)
		release := make(chan struct{})
		eng := newAutoRenameTestEngine(t, st, func(_ context.Context, _ domain.OneShotRequest) (string, error) {
			n := calls.Add(1)
			started <- struct{}{}
			if n == 1 {
				<-release
				return "Manual Regenerated Title", nil
			}
			return "", errors.New("boom")
		})
		if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings: domain.NodeSettings{
				AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "codex", ModelID: "gpt-5.4"},
			},
		}); err != nil {
			t.Fatalf("UpdateNodeSettings: %v", err)
		}

		created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
			Title:       "Manual Initial",
			TitleManual: true,
			Harness:     "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-mr-1",
			SessionID: created.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "Regenerate me",
		}); err != nil {
			t.Fatalf("SubmitInput: %v", err)
		}

		titleSub, err := eng.SubscribeTitleState(ctx)
		if err != nil {
			t.Fatalf("SubscribeTitleState: %v", err)
		}
		defer titleSub.Close()
		shellSub, err := eng.SubscribeShell(ctx)
		if err != nil {
			t.Fatalf("SubscribeShell: %v", err)
		}
		defer shellSub.Close()

		done := make(chan domain.Session, 1)
		errCh := make(chan error, 1)
		go func() {
			s, err := eng.RegenerateSessionTitle(ctx, created.Session.ID)
			if err != nil {
				errCh <- err
				return
			}
			done <- s
		}()

		waitTitleStateEvent(t, titleSub.Events(), created.Session.ID, true)
		<-started
		close(release)

		select {
		case err := <-errCh:
			t.Fatalf("RegenerateSessionTitle: %v", err)
		case s := <-done:
			if s.Title != "Manual Regenerated Title" || s.TitleGenerating {
				t.Fatalf("regenerated session = (%q, generating=%v), want (%q, false)", s.Title, s.TitleGenerating, "Manual Regenerated Title")
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for RegenerateSessionTitle")
		}
		waitTitleStateEvent(t, titleSub.Events(), created.Session.ID, false)

		// Verify committed ShellDelta carried TitleGenerating=false alongside new title.
		deadline := time.After(3 * time.Second)
		gotDelta := false
		for !gotDelta {
			select {
			case d := <-shellSub.Events():
				for _, u := range d.Upserts {
					if u.ID == created.Session.ID && u.Title == "Manual Regenerated Title" {
						if u.TitleGenerating {
							t.Fatalf("manual regen ShellDelta had TitleGenerating=true")
						}
						gotDelta = true
					}
				}
			case <-deadline:
				t.Fatalf("timed out waiting for manual regen ShellDelta")
			}
		}

		// Failing manual regeneration must also clear generating state cleanly.
		if _, err := eng.RegenerateSessionTitle(ctx, created.Session.ID); err == nil {
			t.Fatalf("expected second RegenerateSessionTitle to fail")
		}
		waitTitleStateEvent(t, titleSub.Events(), created.Session.ID, true)
		waitTitleStateEvent(t, titleSub.Events(), created.Session.ID, false)
	})

	t.Run("concurrent initial auto-rename, manual rename, and regeneration never strand generating true", func(t *testing.T) {
		st := newAutoRenameMockStore("node-1", "epoch-1")
		var callCount atomic.Int32
		eng := newAutoRenameTestEngine(t, st, func(callCtx context.Context, _ domain.OneShotRequest) (string, error) {
			n := callCount.Add(1)
			select {
			case <-time.After(time.Duration(n%4) * time.Millisecond):
			case <-callCtx.Done():
				return "", callCtx.Err()
			}
			if n%3 == 0 {
				return "", errors.New("transient model failure")
			}
			return fmt.Sprintf("Generated Title %d", n), nil
		})
		if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings: domain.NodeSettings{
				AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "codex", ModelID: "gpt-5.4"},
			},
		}); err != nil {
			t.Fatalf("UpdateNodeSettings: %v", err)
		}

		titleSub, err := eng.SubscribeTitleState(ctx)
		if err != nil {
			t.Fatalf("SubscribeTitleState: %v", err)
		}
		defer titleSub.Close()

		var eventsMu sync.Mutex
		historyBySession := make(map[string][]bool)
		collectDone := make(chan struct{})
		go func() {
			defer close(collectDone)
			for ev := range titleSub.Events() {
				eventsMu.Lock()
				historyBySession[ev.SessionID] = append(historyBySession[ev.SessionID], ev.Generating)
				eventsMu.Unlock()
			}
		}()

		const iterations = 25
		sessionIDs := make([]string, 0, iterations)
		for i := range iterations {
			created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
				Title:   fmt.Sprintf("Draft %d", i),
				Harness: "codex",
			})
			if err != nil {
				t.Fatalf("CreateSession(%d): %v", i, err)
			}
			sessionIDs = append(sessionIDs, created.Session.ID)

			if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
				CommandID: fmt.Sprintf("cmd-conc-%d", i),
				SessionID: created.Session.ID,
				Mode:      domain.InputModeSend,
				Text:      fmt.Sprintf("Investigate concurrency %d", i),
			}); err != nil {
				t.Fatalf("SubmitInput(%d): %v", i, err)
			}

			var wg sync.WaitGroup
			wg.Add(3)
			go func(sid string, idx int) {
				defer wg.Done()
				manual := fmt.Sprintf("Manual %d", idx)
				_, _ = eng.PatchSession(ctx, domain.PatchSessionCmd{
					SessionID: sid,
					Title:     &manual,
				})
			}(created.Session.ID, i)
			go func(sid string) {
				defer wg.Done()
				_, _ = eng.RegenerateSessionTitle(ctx, sid)
			}(created.Session.ID)
			go func(sid string) {
				defer wg.Done()
				_, _ = eng.RegenerateSessionTitle(ctx, sid)
			}(created.Session.ID)
			wg.Wait()
		}

		// Wait until every session settles to TitleGenerating == false in live snapshots.
		deadline := time.Now().Add(5 * time.Second)
		for {
			shellSub, err := eng.SubscribeShell(ctx)
			if err != nil {
				t.Fatalf("SubscribeShell: %v", err)
			}
			snap := shellSub.Snapshot()
			shellSub.Close()
			anyGenerating := false
			for _, item := range snap.Items {
				if item.TitleGenerating {
					anyGenerating = true
					break
				}
			}
			if !anyGenerating {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for all sessions to clear TitleGenerating in shell snapshot")
			}
			time.Sleep(10 * time.Millisecond)
		}

		titleSub.Close()
		<-collectDone

		eventsMu.Lock()
		defer eventsMu.Unlock()
		for _, sid := range sessionIDs {
			seq := historyBySession[sid]
			if len(seq) == 0 {
				continue
			}
			if seq[len(seq)-1] {
				t.Fatalf("session %s ended with stale Generating=true; history=%v", sid, seq)
			}
			for i := 1; i < len(seq); i++ {
				if seq[i] == seq[i-1] {
					t.Fatalf("session %s emitted non-alternating title states: %v", sid, seq)
				}
			}
		}
	})
}

func newSQLiteAutoRenameTestEngine(
	t *testing.T,
	st *store.Store,
	completeFn func(ctx context.Context, req domain.OneShotRequest) (string, error),
) *engine.Engine {
	t.Helper()
	drv := &oneShotMockDriver{
		mockDriver: &mockDriver{
			name: "codex",
			caps: domain.Capabilities{Harness: "codex", Availability: domain.HarnessReady},
			onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
				if err := onSpawned(domain.RuntimeLease{SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 100, PGID: 100}); err != nil {
					return nil, err
				}
				ds := newMockDriverSession(100, "native-"+spec.SessionID, sink)
				ds.sendHook = func(ctx context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
					if sink != nil {
						raw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
						_ = sink.OnEvent(ctx, domain.NewStreamEvent{TurnID: input.TurnID, Kind: domain.StreamEventKindTurn, PayloadJSON: raw})
					}
					return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
				}
				return ds, nil
			},
		},
		completeFn: completeFn,
	}
	eng, err := engine.New(engine.Config{
		Store:   st,
		Drivers: map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(t.Context()); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	return eng
}

func TestEngineManualTitleSurvivesRestartBeforeFirstMessage(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "manual_title_restart.sqlite")

	// Phase 1: create three sessions before any messages are sent, then shut down.
	st1, err := store.Open(ctx, dbPath, store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatalf("store.Open(1): %v", err)
	}
	eng1 := newSQLiteAutoRenameTestEngine(t, st1, func(context.Context, domain.OneShotRequest) (string, error) {
		return "Unexpected Phase 1 Title", nil
	})
	if _, err := eng1.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
		ExpectedVersion: 0,
		Settings: domain.NodeSettings{
			AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "codex", ModelID: "gpt-5.4"},
		},
	}); err != nil {
		t.Fatalf("UpdateNodeSettings: %v", err)
	}

	manualOnCreate, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{
		Title:       "Explicit Manual Create Title",
		TitleManual: true,
		Harness:     "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession(manual): %v", err)
	}
	patchedBeforeMsg, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{
		Title:       "Draft Before Patch",
		TitleManual: false,
		Harness:     "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession(patched): %v", err)
	}
	customTitle := "Renamed Before First Message"
	if _, err := eng1.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: patchedBeforeMsg.Session.ID,
		Title:     &customTitle,
	}); err != nil {
		t.Fatalf("PatchSession: %v", err)
	}
	autoEligible, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{
		Title:       "Unedited Draft Title",
		TitleManual: false,
		Harness:     "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession(auto): %v", err)
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := eng1.Shutdown(shutCtx); err != nil {
		t.Fatalf("eng1.Shutdown: %v", err)
	}
	if err := st1.Close(); err != nil {
		t.Fatalf("st1.Close: %v", err)
	}

	// Phase 2: reopen SQLite with a fresh Engine (simulated restart) and send first messages.
	st2, err := store.Open(ctx, dbPath, store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatalf("store.Open(2): %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })

	var calls atomic.Int32
	eng2 := newSQLiteAutoRenameTestEngine(t, st2, func(_ context.Context, _ domain.OneShotRequest) (string, error) {
		calls.Add(1)
		return "Auto Generated After Restart", nil
	})
	t.Cleanup(func() {
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer sCancel()
		_ = eng2.Shutdown(sCtx)
	})

	for i, sid := range []string{manualOnCreate.Session.ID, patchedBeforeMsg.Session.ID} {
		if _, err := eng2.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: fmt.Sprintf("cmd-post-restart-manual-%d", i),
			SessionID: sid,
			Mode:      domain.InputModeSend,
			Text:      "First prompt after restart",
		}); err != nil {
			t.Fatalf("SubmitInput(manual %d): %v", i, err)
		}
	}
	time.Sleep(80 * time.Millisecond)
	if got := calls.Load(); got != 0 {
		t.Fatalf("CompleteOnce called %d times for manual-title sessions after restart, want 0", got)
	}
	if s, err := st2.GetSession(ctx, manualOnCreate.Session.ID); err != nil || s.Title != "Explicit Manual Create Title" {
		t.Fatalf("manualOnCreate after restart = (%q, %v), want %q", s.Title, err, "Explicit Manual Create Title")
	}
	if s, err := st2.GetSession(ctx, patchedBeforeMsg.Session.ID); err != nil || s.Title != customTitle {
		t.Fatalf("patchedBeforeMsg after restart = (%q, %v), want %q", s.Title, err, customTitle)
	}

	// Control: unedited non-manual session still auto-renames on its first message after restart.
	if _, err := eng2.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-post-restart-auto",
		SessionID: autoEligible.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "First prompt for auto-eligible session",
	}); err != nil {
		t.Fatalf("SubmitInput(auto): %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s, err := st2.GetSession(ctx, autoEligible.Session.ID)
		if err == nil && s.Title == "Auto Generated After Restart" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if s, err := st2.GetSession(ctx, autoEligible.Session.ID); err != nil || s.Title != "Auto Generated After Restart" {
		t.Fatalf("autoEligible after restart = (%q, %v), want %q", s.Title, err, "Auto Generated After Restart")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("CompleteOnce call count = %d, want 1", got)
	}
}

func TestEngineManualPatchWinsRaceWithRegenerateSessionTitle(t *testing.T) {
	ctx := t.Context()

	t.Run("cancels in-flight regeneration when user edits title manually", func(t *testing.T) {
		st := newAutoRenameMockStore("node-1", "epoch-1")
		regenStarted := make(chan struct{})
		regenCancelled := make(chan struct{})
		eng := newAutoRenameTestEngine(t, st, func(callCtx context.Context, _ domain.OneShotRequest) (string, error) {
			close(regenStarted)
			<-callCtx.Done()
			close(regenCancelled)
			return "", callCtx.Err()
		})
		if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings: domain.NodeSettings{
				AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "codex", ModelID: "gpt-5.4"},
			},
		}); err != nil {
			t.Fatalf("UpdateNodeSettings: %v", err)
		}

		created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
			Title:       "Original Title",
			TitleManual: true,
			Harness:     "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-regen-cancel-1",
			SessionID: created.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "Discuss title race",
		}); err != nil {
			t.Fatalf("SubmitInput: %v", err)
		}

		titleSub, err := eng.SubscribeTitleState(ctx)
		if err != nil {
			t.Fatalf("SubscribeTitleState: %v", err)
		}
		defer titleSub.Close()

		type regenRes struct {
			sess domain.Session
			err  error
		}
		done := make(chan regenRes, 1)
		go func() {
			s, err := eng.RegenerateSessionTitle(ctx, created.Session.ID)
			done <- regenRes{sess: s, err: err}
		}()

		waitTitleStateEvent(t, titleSub.Events(), created.Session.ID, true)
		<-regenStarted

		manualTitle := "User Edited Mid-Regeneration"
		patched, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
			SessionID: created.Session.ID,
			Title:     &manualTitle,
		})
		if err != nil {
			t.Fatalf("PatchSession: %v", err)
		}
		if patched.Title != manualTitle || patched.TitleGenerating {
			t.Fatalf("PatchSession = (%q, generating=%v), want (%q, false)", patched.Title, patched.TitleGenerating, manualTitle)
		}

		select {
		case <-regenCancelled:
		case <-time.After(2 * time.Second):
			t.Fatalf("RegenerateSessionTitle context was not cancelled by manual PatchSession")
		}
		waitTitleStateEvent(t, titleSub.Events(), created.Session.ID, false)

		res := <-done
		if res.err != nil {
			t.Fatalf("superseded RegenerateSessionTitle returned unexpected error: %v", res.err)
		}
		if res.sess.Title != manualTitle || res.sess.TitleGenerating {
			t.Fatalf("superseded RegenerateSessionTitle = (%q, generating=%v), want (%q, false)",
				res.sess.Title, res.sess.TitleGenerating, manualTitle)
		}
		stored, err := st.GetSession(ctx, created.Session.ID)
		if err != nil || stored.Title != manualTitle {
			t.Fatalf("stored session = (%q, %v), want %q", stored.Title, err, manualTitle)
		}
	})

	t.Run("discards stale regeneration result that completes after manual edit", func(t *testing.T) {
		st := newAutoRenameMockStore("node-1", "epoch-1")
		regenStarted := make(chan struct{})
		releaseStale := make(chan struct{})
		eng := newAutoRenameTestEngine(t, st, func(_ context.Context, _ domain.OneShotRequest) (string, error) {
			close(regenStarted)
			<-releaseStale
			return "Stale Regenerated Title", nil
		})
		if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings: domain.NodeSettings{
				AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "codex", ModelID: "gpt-5.4"},
			},
		}); err != nil {
			t.Fatalf("UpdateNodeSettings: %v", err)
		}

		created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
			Title:       "Original Title",
			TitleManual: true,
			Harness:     "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-regen-stale-1",
			SessionID: created.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "Discuss stale commit race",
		}); err != nil {
			t.Fatalf("SubmitInput: %v", err)
		}

		titleSub, err := eng.SubscribeTitleState(ctx)
		if err != nil {
			t.Fatalf("SubscribeTitleState: %v", err)
		}
		defer titleSub.Close()

		type regenRes struct {
			sess domain.Session
			err  error
		}
		done := make(chan regenRes, 1)
		go func() {
			s, err := eng.RegenerateSessionTitle(ctx, created.Session.ID)
			done <- regenRes{sess: s, err: err}
		}()

		waitTitleStateEvent(t, titleSub.Events(), created.Session.ID, true)
		<-regenStarted

		// User edits title manually while regeneration ignores cancellation and finishes later.
		manualTitle := "Manual Edit Wins"
		if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
			SessionID: created.Session.ID,
			Title:     &manualTitle,
		}); err != nil {
			t.Fatalf("PatchSession: %v", err)
		}
		waitTitleStateEvent(t, titleSub.Events(), created.Session.ID, false)

		close(releaseStale)
		res := <-done
		if res.err != nil {
			t.Fatalf("RegenerateSessionTitle returned unexpected error: %v", res.err)
		}
		if res.sess.Title != manualTitle || res.sess.TitleGenerating {
			t.Fatalf("RegenerateSessionTitle = (%q, generating=%v), want (%q, false)",
				res.sess.Title, res.sess.TitleGenerating, manualTitle)
		}

		stored, err := st.GetSession(ctx, created.Session.ID)
		if err != nil || stored.Title != manualTitle {
			t.Fatalf("stored title = (%q, %v), want %q", stored.Title, err, manualTitle)
		}

		// Shell snapshot and session snapshot both agree on the manual title and TitleGenerating=false.
		shellSub, err := eng.SubscribeShell(ctx)
		if err != nil {
			t.Fatalf("SubscribeShell: %v", err)
		}
		defer shellSub.Close()
		for _, item := range shellSub.Snapshot().Items {
			if item.ID == created.Session.ID && (item.Title != manualTitle || item.TitleGenerating) {
				t.Fatalf("shell snapshot item = (%q, generating=%v), want (%q, false)",
					item.Title, item.TitleGenerating, manualTitle)
			}
		}

		// No duplicate or lingering title-state notifications after settling.
		select {
		case ev := <-titleSub.Events():
			t.Fatalf("unexpected extra title state event after manual win: %+v", ev)
		case <-time.After(80 * time.Millisecond):
		}
	})

	t.Run("deleting session cancels in-flight regeneration and returns ErrNotFound", func(t *testing.T) {
		st := newAutoRenameMockStore("node-1", "epoch-1")
		regenStarted := make(chan struct{})
		regenCancelled := make(chan struct{})
		eng := newAutoRenameTestEngine(t, st, func(callCtx context.Context, _ domain.OneShotRequest) (string, error) {
			close(regenStarted)
			<-callCtx.Done()
			close(regenCancelled)
			return "", callCtx.Err()
		})
		if _, err := eng.UpdateNodeSettings(ctx, domain.UpdateNodeSettingsRequest{
			ExpectedVersion: 0,
			Settings: domain.NodeSettings{
				AutoRename: domain.AutoRenameSettings{Enabled: true, Harness: "codex", ModelID: "gpt-5.4"},
			},
		}); err != nil {
			t.Fatalf("UpdateNodeSettings: %v", err)
		}

		created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
			Title:       "Will Be Deleted",
			TitleManual: true,
			Harness:     "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "cmd-regen-del-1",
			SessionID: created.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      "Prompt before delete",
		}); err != nil {
			t.Fatalf("SubmitInput: %v", err)
		}

		errCh := make(chan error, 1)
		go func() {
			_, err := eng.RegenerateSessionTitle(ctx, created.Session.ID)
			errCh <- err
		}()
		<-regenStarted

		if err := eng.DeleteSession(ctx, created.Session.ID); err != nil {
			t.Fatalf("DeleteSession: %v", err)
		}
		select {
		case <-regenCancelled:
		case <-time.After(2 * time.Second):
			t.Fatalf("RegenerateSessionTitle context was not cancelled by DeleteSession")
		}
		if err := <-errCh; !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("RegenerateSessionTitle after delete err = %v, want ErrNotFound", err)
		}
	})
}
