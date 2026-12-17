package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

type autoRenameRestartDriver struct {
	completeFn func(ctx context.Context, req domain.OneShotRequest) (string, error)
}

func (d *autoRenameRestartDriver) Name() string { return "codex" }

func (d *autoRenameRestartDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{Harness: "codex", Availability: domain.HarnessReady}, nil
}

func (d *autoRenameRestartDriver) Start(
	_ context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	if err := onSpawned(domain.RuntimeLease{
		SessionID:       spec.SessionID,
		LaunchAttemptID: spec.LaunchAttemptID,
		PID:             100,
		PGID:            100,
	}); err != nil {
		return nil, err
	}
	return &autoRenameRestartSession{nativeID: "native-" + spec.SessionID, sink: sink}, nil
}

func (d *autoRenameRestartDriver) CompleteOnce(ctx context.Context, req domain.OneShotRequest) (string, error) {
	if d.completeFn == nil {
		return "", nil
	}
	return d.completeFn(ctx, req)
}

type autoRenameRestartSession struct {
	nativeID string
	sink     domain.DriverEventSink
}

func (s *autoRenameRestartSession) NativeSessionID() string { return s.nativeID }
func (s *autoRenameRestartSession) PID() int                { return 100 }
func (s *autoRenameRestartSession) PGID() int               { return 100 }
func (s *autoRenameRestartSession) NeedsRestart() bool      { return false }
func (s *autoRenameRestartSession) HasBackgroundWork() bool { return false }

func (s *autoRenameRestartSession) SendInput(ctx context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
	if s.sink != nil {
		raw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
		_ = s.sink.OnEvent(ctx, domain.NewStreamEvent{TurnID: input.TurnID, Kind: domain.StreamEventKindTurn, PayloadJSON: raw})
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *autoRenameRestartSession) Steer(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "unsupported"}
}

func (s *autoRenameRestartSession) RespondDialog(context.Context, string, []byte, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "unsupported"}
}

func (s *autoRenameRestartSession) StopTurn(context.Context) error { return nil }
func (s *autoRenameRestartSession) Close(context.Context) error    { return nil }

func newSQLiteAutoRenameTestEngine(
	t *testing.T,
	st *store.Store,
	completeFn func(ctx context.Context, req domain.OneShotRequest) (string, error),
) *engine.Engine {
	t.Helper()
	eng, err := engine.New(engine.Config{
		Store:   st,
		Drivers: map[string]domain.HarnessDriver{"codex": &autoRenameRestartDriver{completeFn: completeFn}},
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
