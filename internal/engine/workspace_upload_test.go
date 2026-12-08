package engine_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type uploadDirSpyWorkspace struct {
	*mockWorkspace
	calls []string
}

func (w *uploadDirSpyWorkspace) EnsureSessionDir(sessionID string) (string, error) {
	w.calls = append(w.calls, "ensure:"+sessionID)
	return "/tmp/zavod-ensured/" + sessionID, nil
}

func (w *uploadDirSpyWorkspace) SaveUpload(_ context.Context, sessionDir, filename, _ string, _ io.Reader) (domain.AttachmentRef, error) {
	w.calls = append(w.calls, "save:"+sessionDir+"|"+filename)
	return domain.AttachmentRef{}, nil
}

func (w *uploadDirSpyWorkspace) PutUpload(_ context.Context, sessionDir, _, _, _ string, _ io.Reader) (domain.AttachmentRef, error) {
	w.calls = append(w.calls, "put:"+sessionDir)
	return domain.AttachmentRef{}, nil
}

func (w *uploadDirSpyWorkspace) GetUpload(_ context.Context, sessionDir, _ string) (domain.AttachmentRef, error) {
	w.calls = append(w.calls, "get:"+sessionDir)
	return domain.AttachmentRef{}, nil
}

func TestEngineUploadWorkspaceDirHandling(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node-1", "epoch-1")
	ws := &uploadDirSpyWorkspace{mockWorkspace: &mockWorkspace{}}

	eng, err := engine.New(engine.Config{Store: st, Workspace: ws})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	const rawDir = " /tmp/zavod-test/spaced "
	const attID = "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f8a9b"
	for _, cmd := range []domain.CreateSessionCmd{
		{SessionID: "sess-spaced", CommandID: "cmd-spaced", Title: "Spaced", Harness: "codex", WorkspaceDir: rawDir},
		{SessionID: "sess-empty", CommandID: "cmd-empty", Title: "Empty", Harness: "codex"},
	} {
		if _, err := st.CreateSession(ctx, cmd); err != nil {
			t.Fatalf("CreateSession(%s): %v", cmd.SessionID, err)
		}
	}

	// Exact WorkspaceDir is forwarded verbatim without EnsureSessionDir.
	if _, err := eng.SaveUpload(ctx, "sess-spaced", " ", "text/plain", strings.NewReader("a")); err != nil {
		t.Fatalf("SaveUpload(spaced): %v", err)
	}
	if _, err := eng.PutUpload(ctx, "sess-spaced", attID, "doc.txt", "text/plain", strings.NewReader("b")); err != nil {
		t.Fatalf("PutUpload(spaced): %v", err)
	}
	if _, err := eng.GetUpload(ctx, "sess-spaced", attID); err != nil {
		t.Fatalf("GetUpload(spaced): %v", err)
	}

	// Empty WorkspaceDir: PutUpload fails, GetUpload returns ErrNotFound without writes,
	// and legacy SaveUpload ensures the session directory.
	if _, err := eng.PutUpload(ctx, "sess-empty", attID, "doc.txt", "text/plain", strings.NewReader("x")); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("PutUpload(empty dir) err = %v, want ErrForbidden", err)
	}
	if _, err := eng.GetUpload(ctx, "sess-empty", attID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetUpload(empty dir) err = %v, want ErrNotFound", err)
	}
	if _, err := eng.SaveUpload(ctx, "sess-empty", "legacy.txt", "text/plain", strings.NewReader("ok")); err != nil {
		t.Fatalf("SaveUpload(empty dir): %v", err)
	}

	wantCalls := []string{
		"save:" + rawDir + "| ", "put:" + rawDir, "get:" + rawDir,
		"ensure:sess-empty", "save:/tmp/zavod-ensured/sess-empty|legacy.txt",
	}
	if !slices.Equal(ws.calls, wantCalls) {
		t.Fatalf("workspace calls = %v, want %v", ws.calls, wantCalls)
	}
}

func TestEnginePublicUploadVerificationDirectQueueAndReplay(t *testing.T) {
	ctx := context.Background()
	st := newMockStore("node-1", "epoch-1")
	var verifyErr atomic.Pointer[error]
	ws := &mockWorkspace{
		uploads: map[string]mockUploadRecord{
			"att-txt": {
				ref:  domain.AttachmentRef{ID: "att-txt", Name: "notes.txt", RelativePath: "uploads/att-txt-notes.txt", MimeType: "text/plain", SizeBytes: 5},
				data: []byte("hello"),
			},
			"att-png": {
				ref:  domain.AttachmentRef{ID: "att-png", Name: "pic.png", RelativePath: "uploads/att-png-pic.png", MimeType: "image/png", SizeBytes: 8},
				data: []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'},
			},
		},
		verifyPublicHook: func(_ context.Context, _, _ string) error {
			if p := verifyErr.Load(); p != nil {
				return *p
			}
			return nil
		},
	}

	var sendCalls atomic.Int32
	var activeSink domain.DriverEventSink
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(7701, "native-7701", sink)
			if err := onSpawned(domain.RuntimeLease{SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: ds.PID(), PGID: ds.PGID(), StartedAt: time.Now().UTC()}); err != nil {
				return nil, err
			}
			activeSink = sink
			ds.sendHook = func(_ context.Context, _ domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				sendCalls.Add(1)
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{Store: st, Workspace: ws, Drivers: map[string]domain.HarnessDriver{"codex": drv}, ProcessKiller: &mockKiller{}})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	sess := createTestSession(t, eng, "codex")

	// 1. Tampered public non-image fails before direct send without invoking driver.
	forbidErr := domain.ErrForbidden
	verifyErr.Store(&forbidErr)
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-direct-fail", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "send",
		Attachments: []domain.AttachmentRef{{ID: "att-txt"}},
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("SubmitInput(tampered txt) err = %v, want ErrForbidden", err)
	}
	if sendCalls.Load() != 0 {
		t.Fatalf("driver called %d times on rejected attachment, want 0", sendCalls.Load())
	}

	// 2. Valid direct send succeeds; subsequent replay with the same CommandID still returns
	// the accepted receipt even if the public copy later becomes invalid.
	verifyErr.Store(nil)
	sendCmd := domain.SubmitInputCmd{
		CommandID: "cmd-direct-ok", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "send ok",
		Attachments: []domain.AttachmentRef{{ID: "att-txt"}},
	}
	firstRes, err := eng.SubmitInput(ctx, sendCmd)
	if err != nil || firstRes.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SubmitInput(ok) = (%+v, %v)", firstRes, err)
	}
	verifyCallsBeforeReplay := ws.verifyPublicCalls.Load()
	verifyErr.Store(&forbidErr)
	replayRes, err := eng.SubmitInput(ctx, sendCmd)
	if err != nil || !replayRes.Replayed || replayRes.DeliveryAttemptID != firstRes.DeliveryAttemptID {
		t.Fatalf("SubmitInput(replay after tamper) = (%+v, %v), want replayed receipt", replayRes, err)
	}
	if ws.verifyPublicCalls.Load() != verifyCallsBeforeReplay || sendCalls.Load() != 1 {
		t.Fatalf("replay re-verified or re-sent: verifyCalls=%d->%d sendCalls=%d", verifyCallsBeforeReplay, ws.verifyPublicCalls.Load(), sendCalls.Load())
	}

	// 3. Queue accepts valid non-image, then blocks it on dispatch if public copy is tampered later.
	verifyErr.Store(nil)
	qRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-queue-ok", SessionID: sess.ID, Mode: domain.InputModeQueue, Text: "queued txt",
		Attachments: []domain.AttachmentRef{{ID: "att-txt"}},
	})
	if err != nil || qRes.QueuedMessage == nil {
		t.Fatalf("SubmitInput(queue) = (%+v, %v)", qRes, err)
	}
	verifyErr.Store(&forbidErr)
	emitTurnCompleted(t, activeSink, sess.ID)
	waitCondition(t, 2*time.Second, "queued message becomes blocked after public copy tamper", func() bool {
		msg, err := st.GetQueuedMessage(ctx, sess.ID, qRes.QueuedMessage.ID)
		return err == nil && msg.State == domain.QueuedMessageStateBlocked
	})
	if sendCalls.Load() != 1 {
		t.Fatalf("driver called for tampered queued non-image: sendCalls=%d, want 1", sendCalls.Load())
	}

	// 4. Image attachment does not require public copy verification.
	beforePNGVerify := ws.verifyPublicCalls.Load()
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-png-ok", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "send png",
		Attachments: []domain.AttachmentRef{{ID: "att-png"}},
	}); err != nil {
		t.Fatalf("SubmitInput(png) err = %v, want nil", err)
	}
	if ws.verifyPublicCalls.Load() != beforePNGVerify {
		t.Fatalf("VerifyPublicUpload called for image attachment")
	}
}
