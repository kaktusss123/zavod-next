package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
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
) (domain.Session, *domain.StreamEvent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok || sess.DeletedAt != nil {
		return domain.Session{}, nil, false, domain.ErrNotFound
	}
	if sess.Title != expectedTitle {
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
