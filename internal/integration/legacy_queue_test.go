package integration_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestResumeQueueSkipsLegacyAttachmentWithoutDroppingMessage(t *testing.T) {
	ctx := context.Background()
	drv := newScriptedDriver("codex")
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	t.Cleanup(func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	})

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "legacy-queue-create", Title: "Legacy queue", Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	sess := created.Session
	if err := eng.StopSession(ctx, sess.ID); err != nil {
		t.Fatalf("pause queue: %v", err)
	}

	// Older nodes kept upload bytes only inside the session directory and
	// persisted the attachment reference directly in the queued message.
	const attachmentID = "d8f07d03-85fb-4b9b-aaffa-3de49737f872"
	const legacyBytes = "legacy upload contents"
	ref := domain.AttachmentRef{
		ID: attachmentID, Name: "legacy.txt", RelativePath: "uploads/" + attachmentID + "-legacy.txt",
		MimeType: "text/plain", SizeBytes: int64(len(legacyBytes)), CreatedAt: sess.CreatedAt,
	}
	if err := os.WriteFile(filepath.Join(sess.WorkspaceDir, ref.RelativePath), []byte(legacyBytes), 0o600); err != nil {
		t.Fatalf("write legacy upload: %v", err)
	}
	legacy, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "legacy-queue-intake", SessionID: sess.ID, MessageID: "legacy-message",
		Text: "original text", Attachments: []domain.AttachmentRef{ref},
	})
	if err != nil {
		t.Fatalf("enqueue legacy message: %v", err)
	}
	legacy, _, err = st.UpdateQueuedMessage(ctx, sess.ID, legacy.ID, "keep this edited text")
	if err != nil {
		t.Fatalf("edit legacy message: %v", err)
	}

	const nextText = "deliver the text behind the legacy message"
	next, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "next-queue-intake", SessionID: sess.ID, Mode: domain.InputModeQueue, Text: nextText,
	})
	if err != nil || next.QueuedMessage == nil || next.QueuedMessage.State != domain.QueuedMessageStatePaused {
		t.Fatalf("enqueue text while paused: %+v, %v", next, err)
	}
	if err := eng.ResumeQueue(ctx, sess.ID); err != nil {
		t.Fatalf("resume queue: %v", err)
	}

	var blocked domain.QueuedMessage
	waitUntil(t, 3*time.Second, "legacy attachment rejected before delivery", func() bool {
		snap, err := st.ReadSessionSnapshot(ctx, sess.ID)
		if err != nil || len(snap.Queue) == 0 {
			return false
		}
		for _, ev := range snap.Events {
			if ev.Kind != domain.StreamEventKindTurn {
				continue
			}
			var turn domain.TurnEventPayload
			if json.Unmarshal(ev.PayloadJSON, &turn) == nil &&
				turn.DeliveryState == domain.DeliveryStateNotSent && turn.ErrorCode == "attachment_verification_failed" {
				blocked = snap.Queue[0]
				return true
			}
		}
		return false
	})
	if blocked.State != domain.QueuedMessageStateBlocked || blocked.ID != legacy.ID || blocked.IntakeCommandID != legacy.IntakeCommandID ||
		blocked.Version != legacy.Version || blocked.Text != legacy.Text ||
		len(blocked.Attachments) != 1 || blocked.Attachments[0].ID != ref.ID {
		t.Fatalf("legacy message should remain blocked with its saved contents: %+v", blocked)
	}

	waitUntil(t, 3*time.Second, "following text delivered without another resume", func() bool {
		snap, err := st.ReadSessionSnapshot(ctx, sess.ID)
		return err == nil && len(snap.Queue) == 1 && snap.Queue[0].ID == legacy.ID
	})
	ds := drv.latestSession(sess.ID)
	if ds == nil {
		t.Fatal("following text did not reach the driver")
	}
	if inputs := ds.inputs(); len(inputs) != 1 || inputs[0].Text != nextText || len(inputs[0].Attachments) != 0 {
		t.Fatalf("driver input = %+v, want only %q", inputs, nextText)
	}
	if err := eng.DeleteQueuedMessage(ctx, sess.ID, legacy.ID); err != nil {
		t.Fatalf("delete blocked message: %v", err)
	}
}
