package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func TestDirectInputReplayBypassesStoppedOrUnconfirmedRuntime(t *testing.T) {
	for _, closeFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("closeFails=%t", closeFails), func(t *testing.T) {
			ctx := context.Background()
			dataDir := t.TempDir()
			driver := newScriptedDriver("codex")
			wantStatus := domain.SessionStatusInterrupted
			if closeFails {
				wantStatus = domain.SessionStatusError
				driver.onClose = func(*scriptedSession, context.Context) error {
					return errors.New("process exit unconfirmed")
				}
			}
			st, eng, _ := newRealNodeStack(t, dataDir, driver, nil)
			t.Cleanup(func() {
				_ = eng.Shutdown(ctx)
				_ = st.Close()
			})
			sessionID := createInputSession(t, ctx, eng)
			ref, err := eng.SaveUpload(ctx, sessionID, "picture.png", "image/png", bytes.NewReader(pngWithPadding(64)))
			if err != nil {
				t.Fatal(err)
			}
			cmd := domain.SubmitInputCmd{
				CommandID: "original", SessionID: sessionID, Mode: domain.InputModeSend,
				Text: "send image", Attachments: []domain.AttachmentRef{{ID: ref.ID}},
			}
			first, err := eng.SubmitInput(ctx, cmd)
			if err != nil || first.DeliveryState != domain.DeliveryStateDelivered {
				t.Fatalf("first delivery: %+v, %v", first, err)
			}
			if err := eng.StopSession(ctx, sessionID); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 3*time.Second, "Stop finalization", func() bool {
				session, err := st.GetSession(ctx, sessionID)
				return err == nil && session.Status == wantStatus
			})
			if err := os.Remove(filepath.Join(dataDir, "sessions", sessionID, filepath.FromSlash(ref.RelativePath))); err != nil {
				t.Fatal(err)
			}

			before, err := st.ListShellSnapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			replay, err := eng.SubmitInput(ctx, cmd)
			if err != nil || !replay.Accepted || !replay.Replayed ||
				replay.DeliveryAttemptID != first.DeliveryAttemptID || replay.DeliveryState != domain.DeliveryStateDelivered {
				t.Fatalf("delivery replay: %+v, %v", replay, err)
			}
			cmd.Text = "change request"
			if _, err := eng.SubmitInput(ctx, cmd); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("changed body should conflict before resolving upload or checking runtime: %v", err)
			}
			assertReplaySideEffects(t, ctx, st, driver, before.Seq, 1, 1)
		})
	}
}

func TestLegacyInputReplayUsesSavedAttachmentsAndDeliveryState(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	driver := newScriptedDriver("codex")
	st, eng, _ := newRealNodeStack(t, dataDir, driver, nil)
	t.Cleanup(func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	})
	sessionID := createInputSession(t, ctx, eng)
	if err := eng.StopSession(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	// The upload has vanished. Its verified reference remains in the legacy
	// message event and in the original queue receipt, even after an edit.
	ref := domain.AttachmentRef{
		ID: "old-upload", Name: "old.png", RelativePath: "uploads/old.png",
		MimeType: "image/png", SizeBytes: domain.MaxInlineImageBytes + 900_000, CreatedAt: time.Now().UTC(),
	}
	attachments := []domain.AttachmentRef{ref}
	send := domain.SubmitInputCmd{
		CommandID: "old-send", SessionID: sessionID, Mode: domain.InputModeSend,
		Text: "old send", Attachments: []domain.AttachmentRef{{ID: ref.ID}},
	}
	direct, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: send.CommandID, SessionID: sessionID, Mode: send.Mode, Text: send.Text,
		BodyHash: legacyInputHash(t, send, attachments), Attachments: attachments, StreamID: sessionID + ":root",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkInflightUncertain(ctx); err != nil {
		t.Fatal(err)
	}

	queue := domain.SubmitInputCmd{
		CommandID: "old-queue", SessionID: sessionID, Mode: domain.InputModeQueue,
		Text: "before edit", Attachments: send.Attachments,
	}
	message, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: queue.CommandID, SessionID: sessionID, Text: queue.Text,
		BodyHash: legacyInputHash(t, queue, attachments), Attachments: attachments,
	})
	if err != nil {
		t.Fatal(err)
	}
	edited, err := eng.UpdateQueuedMessage(ctx, sessionID, message.ID, "after edit")
	if err != nil || edited.Version <= message.Version {
		t.Fatalf("queue edit: %+v, %v", edited, err)
	}

	before, err := st.ListShellSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result, err := eng.SubmitInput(ctx, send)
	if err != nil || !result.Replayed || result.DeliveryState != domain.DeliveryStateUncertain || result.DeliveryAttemptID != direct.Attempt.AttemptID {
		t.Fatalf("legacy delivery replay: %+v, %v", result, err)
	}
	result, err = eng.SubmitInput(ctx, queue)
	if err != nil || !result.Replayed || result.QueuedMessage == nil ||
		result.QueuedMessage.ID != message.ID || result.QueuedMessage.Text != message.Text || result.QueuedMessage.Version != message.Version {
		t.Fatalf("legacy enqueue replay: %+v, %v", result, err)
	}
	queue.Mode = domain.InputModeSend
	if _, err := eng.SubmitInput(ctx, queue); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("key reused across input modes: %v", err)
	}
	send.Attachments = []domain.AttachmentRef{{ID: "different-upload"}}
	if _, err := eng.SubmitInput(ctx, send); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("legacy key reused with a different upload: %v", err)
	}
	assertReplaySideEffects(t, ctx, st, driver, before.Seq, 0, 0)
}

func TestConcurrentSendRetryReplaysBeforeDriverAcknowledgement(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	launching, allowLaunch := make(chan struct{}), make(chan struct{})
	writing, allowAck := make(chan struct{}), make(chan struct{})
	driver := newScriptedDriver("codex")
	driver.onSend = func(_ *scriptedSession, ctx context.Context, _ domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
		close(writing)
		select {
		case <-allowAck:
			return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
		case <-ctx.Done():
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent}
		}
	}
	st, eng, _ := newRealNodeStack(t, t.TempDir(), driver, func(ctx context.Context, point engine.FailpointPoint, _ string) error {
		if point != engine.FailpointAfterReserveLaunch {
			return nil
		}
		close(launching)
		select {
		case <-allowLaunch:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	t.Cleanup(func() {
		_ = eng.Shutdown(context.Background())
		_ = st.Close()
	})
	defer cancel()
	sessionID := createInputSession(t, ctx, eng)
	cmd := domain.SubmitInputCmd{
		CommandID: "concurrent", SessionID: sessionID, Mode: domain.InputModeSend, Text: "one write",
	}
	type submission struct {
		result domain.SubmitInputResult
		err    error
	}
	submit := func() <-chan submission {
		resultCh := make(chan submission, 1)
		go func() {
			result, err := eng.SubmitInput(ctx, cmd)
			resultCh <- submission{result, err}
		}()
		return resultCh
	}

	firstCh := submit()
	select {
	case <-launching:
	case <-ctx.Done():
		t.Fatal("original request did not reach launch")
	}
	secondCh := submit()
	select {
	case res := <-secondCh:
		t.Fatalf("retry returned before intake committed: %+v", res)
	case <-time.After(25 * time.Millisecond):
	}
	close(allowLaunch)
	select {
	case <-writing:
	case <-ctx.Done():
		t.Fatal("original request did not reach driver")
	}
	var second submission
	select {
	case second = <-secondCh:
	case <-ctx.Done():
		t.Fatal("retry waited for driver acknowledgement")
	}
	close(allowAck)
	first := <-firstCh
	if first.err != nil || first.result.Replayed || first.result.DeliveryState != domain.DeliveryStateDelivered ||
		second.err != nil || !second.result.Replayed || second.result.DeliveryState != domain.DeliveryStateDispatching ||
		second.result.DeliveryAttemptID != first.result.DeliveryAttemptID {
		t.Fatalf("original=%+v retry=%+v", first, second)
	}
	if driver.startCount.Load() != 1 || driver.sendCount.Load() != 1 {
		t.Fatalf("starts=%d writes=%d", driver.startCount.Load(), driver.sendCount.Load())
	}
}

func createInputSession(t *testing.T, ctx context.Context, eng *engine.Engine) string {
	t.Helper()
	session, err := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "create", Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	return session.Session.ID
}

func legacyInputHash(t *testing.T, cmd domain.SubmitInputCmd, attachments []domain.AttachmentRef) string {
	t.Helper()
	body, err := json.Marshal(struct {
		Mode        domain.InputMode
		Text        string
		Attachments []domain.AttachmentRef
	}{Mode: cmd.Mode, Text: cmd.Text, Attachments: attachments})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(body))
}

func assertReplaySideEffects(t *testing.T, ctx context.Context, st *store.Store, driver *scriptedDriver, seq int64, starts, writes int32) {
	t.Helper()
	after, err := st.ListShellSnapshot(ctx)
	if err != nil || after.Seq != seq || driver.startCount.Load() != starts || driver.sendCount.Load() != writes {
		t.Fatalf("replay changed node state: expected seq=%d starts=%d writes=%d, got seq=%d starts=%d writes=%d (%v)",
			seq, starts, writes, after.Seq, driver.startCount.Load(), driver.sendCount.Load(), err)
	}
}
