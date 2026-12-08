package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

type sizedQueueDriver struct {
	*scriptedDriver
	sizer *codex.Driver
}

func (d sizedQueueDriver) CheckInputSize(text string, hasAttachments bool, spec domain.LaunchSpec, mode domain.InputMode) (func(domain.AttachmentRef) error, error) {
	return d.sizer.CheckInputSize(text, hasAttachments, spec, mode)
}

func TestResumeQueueSkipsOversizedLegacyInput(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		oversize    string
		attachments bool
		pauseToEdit bool
	}{
		{name: "edit while paused", oversize: strings.Repeat("x", 20<<10), pauseToEdit: true},
		{name: "edit while idle", oversize: strings.Repeat("x", 20<<10)},
		{name: "attachments alone exceed the limit", oversize: "Preserve this text", attachments: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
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
			created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "create", Harness: "codex", Title: "Oversized queue"})
			if err != nil {
				t.Fatal(err)
			}
			sessionID := created.Session.ID
			if err := eng.StopSession(ctx, sessionID); err != nil {
				t.Fatal(err)
			}

			legacy := domain.SubmitInputCmd{
				SessionID: sessionID, CommandID: "legacy", Mode: domain.InputModeQueue, Text: testCase.oversize,
			}
			if testCase.attachments {
				ws := workspace.New(dataDir)
				png := make([]byte, 6<<10)
				copy(png, "\x89PNG\r\n\x1a\n")
				for _, name := range []string{"first.png", "second.png"} {
					attachment, err := ws.SaveUpload(ctx, created.Session.WorkspaceDir, name, "image/png", bytes.NewReader(png))
					if err != nil {
						t.Fatal(err)
					}
					legacy.Attachments = append(legacy.Attachments, attachment)
				}
			}
			hash, err := legacy.RequestBodyHash()
			if err != nil {
				t.Fatal(err)
			}
			// Persist a receipt and queue row as an older node would, before the driver size preflight.
			original, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
				CommandID: legacy.CommandID, BodyHash: hash, SessionID: sessionID, Text: legacy.Text, Attachments: legacy.Attachments,
			})
			if err != nil {
				t.Fatal(err)
			}
			const nextText = "text behind oversized input"
			following, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
				SessionID: sessionID, CommandID: "following", Mode: domain.InputModeQueue, Text: nextText,
			})
			if err != nil || following.QueuedMessage == nil {
				t.Fatalf("enqueue following input: %+v, %v", following, err)
			}
			if err := eng.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			st, eng, _ = newRealNodeStack(t, dataDir, drv, nil)
			if err := eng.ResumeQueue(ctx, sessionID); err != nil {
				t.Fatal(err)
			}
			rejected := waitForQueueRejection(t, st, sessionID, original.ID, domain.QueuedMessageStateOversized, domain.DeliveryErrorPayloadTooLarge)
			if rejected.Text != original.Text || rejected.Version != original.Version ||
				rejected.IntakeCommandID != original.IntakeCommandID || len(rejected.Attachments) != len(original.Attachments) {
				t.Fatalf("oversized input lost saved contents: version=%d, key=%q, text length=%d, attachments=%d",
					rejected.Version, rejected.IntakeCommandID, len(rejected.Text), len(rejected.Attachments))
			}
			waitUntil(t, 3*time.Second, "following input delivered and turn completed", func() bool {
				snap, err := st.ReadSessionSnapshot(ctx, sessionID)
				return err == nil && snap.Session.Status == domain.SessionStatusIdle && len(snap.Queue) == 1
			})
			ds := drv.latestSession(sessionID)
			if ds == nil {
				t.Fatal("following input did not reach the driver")
			}
			if inputs := ds.inputs(); len(inputs) != 1 || inputs[0].Text != nextText {
				t.Fatalf("driver input count = %d, want one delivery of %q", len(inputs), nextText)
			}
			assertColdResumeSessionEvents(t, st, sessionID)

			if testCase.pauseToEdit {
				if err := eng.StopSession(ctx, sessionID); err != nil {
					t.Fatal(err)
				}
			}
			const shorter = "edited short text"
			edited, err := eng.UpdateQueuedMessage(ctx, sessionID, original.ID, shorter)
			if testCase.attachments {
				if !errors.Is(err, domain.ErrPayloadTooLarge) {
					t.Fatalf("attachments alone should still exceed the limit, got %v", err)
				}
				saved, err := st.GetQueuedMessage(ctx, sessionID, original.ID)
				if err != nil || saved.State != domain.QueuedMessageStateOversized || saved.Version != original.Version || saved.Text != original.Text {
					t.Fatalf("failed edit changed the oversized item: %+v, %v", saved, err)
				}
				return
			}
			wantState := domain.QueuedMessageStateQueued
			if testCase.pauseToEdit {
				wantState = domain.QueuedMessageStatePaused
			}
			if err != nil || edited.State != wantState || edited.ID != original.ID || edited.IntakeCommandID != original.IntakeCommandID ||
				edited.Version != original.Version+1 || edited.Text != shorter {
				t.Fatalf("recover oversized message: %+v, %v", edited, err)
			}
			replay, err := eng.SubmitInput(ctx, legacy)
			if err != nil || !replay.Replayed || replay.QueuedMessage == nil ||
				replay.QueuedMessage.ID != original.ID || replay.QueuedMessage.Text != original.Text ||
				replay.QueuedMessage.Version != original.Version {
				t.Fatalf("replay did not preserve original receipt: replayed=%t, has message=%t, err=%v",
					replay.Replayed, replay.QueuedMessage != nil, err)
			}
			if testCase.pauseToEdit {
				if drv.sendCount.Load() != 1 {
					t.Fatal("editing bypassed queue pause")
				}
				if err := eng.ResumeQueue(ctx, sessionID); err != nil {
					t.Fatal(err)
				}
			}
			waitUntil(t, 3*time.Second, "edited item delivered", func() bool {
				_, err := st.GetQueuedMessage(ctx, sessionID, original.ID)
				return errors.Is(err, domain.ErrNotFound)
			})
			ds = drv.latestSession(sessionID)
			if ds == nil {
				t.Fatal("driver session unavailable after edit")
			}
			if inputs := ds.inputs(); len(inputs) == 0 || inputs[len(inputs)-1].Text != shorter || drv.sendCount.Load() != 2 {
				t.Fatalf("after edit driver input count = %d, want original following input and edited text", drv.sendCount.Load())
			}
		})
	}
}

func assertColdResumeSessionEvents(t *testing.T, st *store.Store, sessionID string) {
	t.Helper()
	snap, err := st.ReadSessionSnapshot(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	foundNative := false
	for _, ev := range snap.Events {
		if ev.Kind != domain.StreamEventKindSession {
			continue
		}
		var payload domain.SessionEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Session == nil {
			continue
		}
		if payload.Session.Status == "" {
			t.Fatalf("session event seq=%d after cold Resume has empty status", ev.Seq)
		}
		foundNative = foundNative || payload.Session.NativeSessionID != ""
	}
	if !foundNative {
		t.Fatal("cold Resume did not record an opened native session")
	}
}

func TestResumeQueueRetriesUnreadablePrivateAttachment(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	drv := newScriptedDriver("codex")
	st, eng, _ := newRealNodeStack(t, dataDir, drv, nil)
	t.Cleanup(func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	})
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "create", Harness: "codex", Title: "Unreadable upload"})
	if err != nil {
		t.Fatal(err)
	}
	sess := created.Session
	if err := eng.StopSession(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	ws := workspace.New(dataDir)
	png := []byte("\x89PNG\r\n\x1a\noriginal image")
	attachment, err := ws.SaveUpload(ctx, sess.WorkspaceDir, "image.png", "image/png", bytes.NewReader(png))
	if err != nil {
		t.Fatal(err)
	}
	result, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: sess.ID, CommandID: "with-attachment", Mode: domain.InputModeQueue, Text: "read image",
		Attachments: []domain.AttachmentRef{{ID: attachment.ID}},
	})
	if err != nil || result.QueuedMessage == nil {
		t.Fatalf("enqueue input with attachment: %+v, %v", result, err)
	}
	blob := filepath.Join(sess.WorkspaceDir, filepath.FromSlash(attachment.RelativePath))
	if err := os.Chmod(blob, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blob, 0o600) })
	if f, err := os.Open(blob); err == nil {
		_ = f.Close()
		t.Skip("process can read files regardless of permission bits")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	if _, data, err := ws.ResolveUpload(ctx, sess.WorkspaceDir, attachment.ID, nil); !errors.Is(err, os.ErrPermission) ||
		errors.Is(err, domain.ErrForbidden) || data != nil {
		t.Fatalf("private upload read lost the permission error: data=%d bytes, err=%v", len(data), err)
	}
	if err := eng.ResumeQueue(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	msg := result.QueuedMessage
	rejected := waitForQueueRejection(t, st, sess.ID, msg.ID, domain.QueuedMessageStateQueued, "input_preparation_failed")
	if rejected.Text != msg.Text || rejected.Version != msg.Version || drv.sendCount.Load() != 0 {
		t.Fatalf("failed read changed the message or reached the driver: %+v, sends=%d", rejected, drv.sendCount.Load())
	}
	if err := os.Chmod(blob, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := eng.ResumeQueue(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, "verified attachment delivered after permissions restored", func() bool {
		_, err := st.GetQueuedMessage(ctx, sess.ID, msg.ID)
		return errors.Is(err, domain.ErrNotFound)
	})
	ds := drv.latestSession(sess.ID)
	if ds == nil {
		t.Fatal("driver session unavailable after retry")
	}
	inputs := ds.inputs()
	if len(inputs) != 1 || drv.sendCount.Load() != 1 || len(inputs[0].Attachments) != 1 ||
		!bytes.Equal(inputs[0].Attachments[0].Data, png) {
		t.Fatalf("retry should deliver the verified image once: %+v", inputs)
	}
}

func waitForQueueRejection(t *testing.T, st *store.Store, sessionID, messageID string, wantState domain.QueuedMessageState, code string) domain.QueuedMessage {
	t.Helper()
	var message domain.QueuedMessage
	ctx := context.Background()
	waitUntil(t, 3*time.Second, "queue rejection recorded as "+code, func() bool {
		snap, err := st.ReadSessionSnapshot(ctx, sessionID)
		if err != nil {
			return false
		}
		for _, item := range snap.Queue {
			if item.ID == messageID {
				message = item
				break
			}
		}
		for _, ev := range snap.Events {
			var turn domain.TurnEventPayload
			if ev.Kind == domain.StreamEventKindTurn && json.Unmarshal(ev.PayloadJSON, &turn) == nil &&
				turn.DeliveryState == domain.DeliveryStateNotSent && turn.ErrorCode == code {
				return true
			}
		}
		return false
	})
	if message.State != wantState {
		t.Fatalf("queue rejected state = %s, want %s", message.State, wantState)
	}
	return message
}
