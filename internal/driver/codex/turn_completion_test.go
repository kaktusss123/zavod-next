package codex_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func TestCodexProviderErrorWaitsForNativeCompletionBeforeDispatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	releasePath := filepath.Join(dir, "release-completion")
	driver := fakeDriver("provider_error_then_completion", map[string]string{
		"ZAVOD_CODEX_RELEASE_FILE": releasePath,
	})
	eng, err := engine.New(engine.Config{Store: st, Drivers: map[string]domain.HarnessDriver{"codex": driver}})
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
	submit := func(mode domain.InputMode, id string) domain.SubmitInputResult {
		t.Helper()
		res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			SessionID: sessionID, CommandID: id, Mode: mode, Text: id,
		})
		if err != nil || !res.Accepted {
			t.Fatalf("submit %s: %+v, %v", id, res, err)
		}
		return res
	}
	if first := submit(domain.InputModeSend, "active-turn"); first.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("active turn was not delivered: %+v", first)
	}
	if second := submit(domain.InputModeQueue, "queued-turn"); second.QueuedMessage == nil {
		t.Fatalf("second turn was not queued: %+v", second)
	}

	events := func() []domain.StreamEvent {
		t.Helper()
		snapshot, err := st.ReadSessionSnapshot(ctx, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot.Events
	}
	var firstTurn string
	waitUntil(t, 3*time.Second, func() bool {
		for _, ev := range events() {
			if ev.Kind != domain.StreamEventKindMessage {
				continue
			}
			var p domain.MessageEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			if p.Text == "After error" {
				firstTurn = ev.TurnID
				return firstTurn != ""
			}
		}
		return false
	})
	type terminal struct {
		id      string
		payload domain.TurnEventPayload
	}
	terminals := func() (results []terminal) {
		t.Helper()
		for _, ev := range events() {
			if ev.Kind != domain.StreamEventKindTurn {
				continue
			}
			var p domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatal(err)
			}
			if p.DeliveryAttemptID == "" && p.Status != domain.TurnStatusStarted {
				results = append(results, terminal{ev.TurnID, p})
			}
		}
		return results
	}
	if got := terminals(); len(got) != 0 {
		t.Fatalf("terminal recorded before native completion: %+v", got)
	}
	if err := os.WriteFile(releasePath, []byte("emit completion"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, func() bool { return len(terminals()) >= 2 })
	got := terminals()
	if len(got) != 2 || got[0].id != firstTurn || got[0].payload.Status != domain.TurnStatusFailed ||
		got[0].payload.ErrorCode != "other" || got[0].payload.ErrorMessage != "Provider refused request" ||
		got[1].id == "" || got[1].id == firstTurn || got[1].payload.Status != domain.TurnStatusCompleted {
		t.Fatalf("expected one diagnosed failure followed by the queued turn completion: %+v", got)
	}
}
