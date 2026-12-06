package integration_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
)

func TestIntegrationVersionedQueueOversizedSizeCheckAndReplay(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	drv := sizedQueueDriver{
		scriptedDriver: newScriptedDriver("codex"),
		sizer:          codex.New(codex.Config{MaxFrameBytes: 16 << 10}),
	}
	drv.autoComplete = true
	st, eng, _ := newRealNodeStack(t, dataDir, drv, nil)
	t.Cleanup(func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	})

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create-qv-oversized",
		Harness:   "codex",
		Title:     "Versioned Oversized Queue",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionID := created.Session.ID
	if err := eng.StopSession(ctx, sessionID); err != nil {
		t.Fatal(err)
	}

	oversizeText := strings.Repeat("z", 20<<10)
	legacy := domain.SubmitInputCmd{
		SessionID: sessionID,
		CommandID: "qv-oversized-intake",
		Mode:      domain.InputModeQueue,
		Text:      oversizeText,
	}
	hash, err := legacy.RequestBodyHash()
	if err != nil {
		t.Fatal(err)
	}
	original, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: legacy.CommandID,
		BodyHash:  hash,
		SessionID: sessionID,
		Text:      legacy.Text,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.ResumeQueue(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	rejected := waitForQueueRejection(t, st, sessionID, original.ID, domain.QueuedMessageStateOversized, domain.DeliveryErrorPayloadTooLarge)
	if rejected.Version != 1 {
		t.Fatalf("oversized version = %d, want 1", rejected.Version)
	}

	// Oversized edit with text still exceeding driver limit fails with ErrPayloadTooLarge and leaves row untouched.
	if _, err := eng.UpdateQueuedMessageVersion(ctx, sessionID, original.ID, 1, strings.Repeat("y", 20<<10)); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("oversized versioned edit err = %v, want ErrPayloadTooLarge", err)
	}
	saved, err := st.GetQueuedMessage(ctx, sessionID, original.ID)
	if err != nil || saved.Version != 1 || saved.State != domain.QueuedMessageStateOversized {
		t.Fatalf("failed oversized edit mutated row: %+v, err=%v", saved, err)
	}

	// Stale version fails with ErrConflict and leaves row untouched.
	if _, err := eng.UpdateQueuedMessageVersion(ctx, sessionID, original.ID, 2, "short text"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale versioned edit err = %v, want ErrConflict", err)
	}

	// Matching version with short text recovers oversized -> queued, increments version, and dispatches.
	const recoveredText = "short recovered text"
	edited, err := eng.UpdateQueuedMessageVersion(ctx, sessionID, original.ID, 1, recoveredText)
	if err != nil {
		t.Fatalf("matching versioned oversized edit: %v", err)
	}
	if edited.Version != 2 || edited.State != domain.QueuedMessageStateQueued || edited.Text != recoveredText || edited.IntakeCommandID != legacy.CommandID {
		t.Fatalf("unexpected edited oversized message: %+v", edited)
	}

	// Replaying the original enqueue command returns the original acceptance receipt and does not roll back.
	replay, err := eng.SubmitInput(ctx, legacy)
	if err != nil || !replay.Replayed || replay.QueuedMessage == nil || replay.QueuedMessage.Version != 1 || replay.QueuedMessage.Text != oversizeText {
		t.Fatalf("replay did not preserve original receipt: %+v, err=%v", replay, err)
	}

	waitUntil(t, 3*time.Second, "recovered versioned message delivered", func() bool {
		_, err := st.GetQueuedMessage(ctx, sessionID, original.ID)
		return errors.Is(err, domain.ErrNotFound)
	})
	ds := drv.latestSession(sessionID)
	if ds == nil {
		t.Fatal("driver session unavailable after versioned oversized recovery")
	}
	if inputs := ds.inputs(); len(inputs) != 1 || inputs[0].Text != recoveredText {
		t.Fatalf("driver inputs = %+v, want single delivery of %q", inputs, recoveredText)
	}
}
