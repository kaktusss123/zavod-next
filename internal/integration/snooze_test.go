package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func TestEngineSnoozeWakeLoopPublishesShellDelta(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	eng, err := engine.New(engine.Config{Store: st})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = eng.Shutdown(shutdownCtx)
	}()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Wake loop test",
		Harness: "pi",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := created.Session.ID

	sub, err := eng.SubscribeShell(ctx)
	if err != nil {
		t.Fatalf("SubscribeShell: %v", err)
	}
	defer sub.Close()

	// Schedule a timed snooze 150ms in the future.
	until := time.Now().UTC().Add(150 * time.Millisecond)
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sid,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeTimed, Until: &until},
	}); err != nil {
		t.Fatalf("PatchSession(timed snooze): %v", err)
	}

	var wokenUpdatedAt time.Time
	sawSnoozed := false
	sawWoken := false
	deadline := time.After(3 * time.Second)
	for !sawWoken {
		select {
		case delta := <-sub.Events():
			for _, u := range delta.Upserts {
				if u.ID != sid {
					continue
				}
				if u.SnoozedUntil != nil {
					sawSnoozed = true
				} else if sawSnoozed && u.SnoozeWokenAt != nil && u.SnoozeWokenAt.UnixMilli() == until.UnixMilli() {
					sawWoken = true
					wokenUpdatedAt = u.UpdatedAt
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for server snooze wake delta (sawSnoozed=%v)", sawSnoozed)
		}
	}

	sess, err := st.GetSession(ctx, sid)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if sess.SnoozedUntil != nil || sess.SnoozeIndefinite {
		t.Fatalf("expected persisted session to be woken, got %+v", sess)
	}

	// Acknowledging the wake reminder publishes a shell.delta that clears
	// SnoozeWokenAt while keeping UpdatedAt unchanged.
	time.Sleep(15 * time.Millisecond)
	ackUntil := until.Truncate(time.Millisecond)
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sid,
		Snooze:    &domain.SessionSnoozePatch{Mode: domain.SessionSnoozeModeAck, Until: &ackUntil},
	}); err != nil {
		t.Fatalf("PatchSession(ack): %v", err)
	}
	sawAck := false
	ackDeadline := time.After(3 * time.Second)
	for !sawAck {
		select {
		case delta := <-sub.Events():
			for _, u := range delta.Upserts {
				if u.ID == sid && u.SnoozeWokenAt == nil {
					if !u.UpdatedAt.Equal(wokenUpdatedAt) {
						t.Fatalf("ack shell.delta UpdatedAt = %v, want preserved %v", u.UpdatedAt, wokenUpdatedAt)
					}
					sawAck = true
				}
			}
		case <-ackDeadline:
			t.Fatalf("timed out waiting for shell.delta acknowledging snooze wake")
		}
	}

	// Verify IntakePatch command applies indefinite snooze and unsnooze via AcceptCommand.
	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}
	if _, err := eng.AcceptCommand(ctx, domain.IntakeSubmission{
		Address: domain.IntakeAddress{
			NodeID:    meta.NodeID,
			NodeEpoch: meta.NodeEpoch,
			CommandID: "11111111-1111-4111-8111-111111111111",
		},
		Request: []byte(`{"operation":"patch_session","sessionId":"` + sid + `","body":{"snooze":{"mode":"forever"}}}`),
	}); err != nil {
		t.Fatalf("AcceptCommand(patch_session snooze forever): %v", err)
	}
	sess, err = st.GetSession(ctx, sid)
	if err != nil {
		t.Fatalf("GetSession after intake snooze: %v", err)
	}
	if !sess.SnoozeIndefinite || sess.SnoozedUntil != nil {
		t.Fatalf("expected intake snooze forever, got %+v", sess)
	}

	// Submitting a queued message to the snoozed session clears snooze atomically
	// and broadcasts a shell.delta without snooze flags.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: sid,
		Mode:      domain.InputModeQueue,
		Text:      "wake via message",
		CommandID: "22222222-2222-4222-8222-222222222222",
	}); err != nil {
		t.Fatalf("SubmitInput(queue): %v", err)
	}
	sawWokenByInput := false
	deadline2 := time.After(3 * time.Second)
	for !sawWokenByInput {
		select {
		case delta := <-sub.Events():
			for _, u := range delta.Upserts {
				if u.ID == sid && !u.SnoozeIndefinite && u.SnoozedUntil == nil && u.QueuedCount > 0 {
					sawWokenByInput = true
				}
			}
		case <-deadline2:
			t.Fatalf("timed out waiting for shell.delta clearing snooze after SubmitInput")
		}
	}
	sess, err = st.GetSession(ctx, sid)
	if err != nil {
		t.Fatalf("GetSession after SubmitInput: %v", err)
	}
	if sess.SnoozeIndefinite || sess.SnoozedUntil != nil {
		t.Fatalf("expected SubmitInput to clear snooze, got %+v", sess)
	}
}
