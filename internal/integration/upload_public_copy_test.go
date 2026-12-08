package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

type uploadTestDriver struct {
	sendCalls atomic.Int32
	lastTurn  atomic.Pointer[string]
	sinkCh    chan domain.DriverEventSink
}

func (d *uploadTestDriver) Name() string { return "codex" }

func (d *uploadTestDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{Harness: "codex"}, nil
}

func (d *uploadTestDriver) Start(
	_ context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	if err := onSpawned(domain.RuntimeLease{
		SessionID:       spec.SessionID,
		LaunchAttemptID: spec.LaunchAttemptID,
		PID:             9101,
		PGID:            9101,
		StartedAt:       time.Now().UTC(),
	}); err != nil {
		return nil, err
	}
	select {
	case d.sinkCh <- sink:
	default:
	}
	return &uploadTestDriverSession{drv: d}, nil
}

type uploadTestDriverSession struct {
	drv *uploadTestDriver
}

func (s *uploadTestDriverSession) PID() int                { return 9101 }
func (s *uploadTestDriverSession) PGID() int               { return 9101 }
func (s *uploadTestDriverSession) NativeSessionID() string { return "native-int" }
func (s *uploadTestDriverSession) StopTurn(context.Context) error {
	return nil
}
func (s *uploadTestDriverSession) Close(context.Context) error { return nil }
func (s *uploadTestDriverSession) Steer(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (s *uploadTestDriverSession) RespondDialog(context.Context, string, []byte, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (s *uploadTestDriverSession) SendInput(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	s.drv.sendCalls.Add(1)
	turnID := input.TurnID
	s.drv.lastTurn.Store(&turnID)
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func TestPublicNonImageUploadTamperBlocksSendAndQueueDispatch(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "int.db"), store.WithNodeID("node-int"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	drv := &uploadTestDriver{sinkCh: make(chan domain.DriverEventSink, 1)}
	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: workspace.New(dir),
		Drivers:   map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-create-int",
		Title:     "Upload Integrity",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sess := created.Session

	// 1. Replacing public file with same-size bytes rejects direct send before driver call.
	attTampered, err := eng.PutUpload(ctx, sess.ID, uuid.NewString(), "a.txt", "text/plain", bytes.NewReader([]byte("alpha-123")))
	if err != nil {
		t.Fatalf("PutUpload(a): %v", err)
	}
	pubA := filepath.Join(sess.WorkspaceDir, filepath.FromSlash(attTampered.RelativePath))
	if err := os.WriteFile(pubA, []byte("ALPHA-999"), 0o600); err != nil {
		t.Fatalf("tamper a.txt: %v", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:   "cmd-send-tampered",
		SessionID:   sess.ID,
		Mode:        domain.InputModeSend,
		Text:        "use a.txt",
		Attachments: []domain.AttachmentRef{{ID: attTampered.ID}},
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("SubmitInput(tampered a.txt) err = %v, want ErrForbidden", err)
	}
	if drv.sendCalls.Load() != 0 {
		t.Fatalf("driver sendCalls = %d, want 0", drv.sendCalls.Load())
	}

	// 2. Valid send succeeds and its idempotent replay still succeeds after later public tamper.
	attValid, err := eng.PutUpload(ctx, sess.ID, uuid.NewString(), "b.txt", "text/plain", bytes.NewReader([]byte("bravo")))
	if err != nil {
		t.Fatalf("PutUpload(b): %v", err)
	}
	sendCmd := domain.SubmitInputCmd{
		CommandID:   "cmd-send-valid",
		SessionID:   sess.ID,
		Mode:        domain.InputModeSend,
		Text:        "use b.txt",
		Attachments: []domain.AttachmentRef{{ID: attValid.ID}},
	}
	res, err := eng.SubmitInput(ctx, sendCmd)
	if err != nil || res.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SubmitInput(b.txt) = (%+v, %v)", res, err)
	}
	pubB := filepath.Join(sess.WorkspaceDir, filepath.FromSlash(attValid.RelativePath))
	if err := os.WriteFile(pubB, []byte("BRAVX"), 0o600); err != nil {
		t.Fatalf("tamper b.txt: %v", err)
	}
	replay, err := eng.SubmitInput(ctx, sendCmd)
	if err != nil || !replay.Replayed || replay.DeliveryAttemptID != res.DeliveryAttemptID {
		t.Fatalf("SubmitInput replay after tamper = (%+v, %v), want replayed receipt", replay, err)
	}
	if drv.sendCalls.Load() != 1 {
		t.Fatalf("driver sendCalls after replay = %d, want 1", drv.sendCalls.Load())
	}

	// 3. Queued message whose public copy is removed before dispatch becomes blocked without driver send.
	attQueued, err := eng.PutUpload(ctx, sess.ID, uuid.NewString(), "c.txt", "text/plain", bytes.NewReader([]byte("charlie")))
	if err != nil {
		t.Fatalf("PutUpload(c): %v", err)
	}
	qRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:   "cmd-queue-c",
		SessionID:   sess.ID,
		Mode:        domain.InputModeQueue,
		Text:        "queued c.txt",
		Attachments: []domain.AttachmentRef{{ID: attQueued.ID}},
	})
	if err != nil || qRes.QueuedMessage == nil {
		t.Fatalf("SubmitInput(queue c.txt) = (%+v, %v)", qRes, err)
	}
	if err := os.Remove(filepath.Join(sess.WorkspaceDir, filepath.FromSlash(attQueued.RelativePath))); err != nil {
		t.Fatalf("remove c.txt: %v", err)
	}

	sink := <-drv.sinkCh
	turnPayload, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID:    sess.ID + ":root",
		TurnID:      *drv.lastTurn.Load(),
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: turnPayload,
		CreatedAt:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("OnEvent turn completed: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		msg, err := st.GetQueuedMessage(ctx, sess.ID, qRes.QueuedMessage.ID)
		if err == nil && msg.State == domain.QueuedMessageStateBlocked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for queued message to become blocked (last=%+v err=%v)", msg, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if drv.sendCalls.Load() != 1 {
		t.Fatalf("driver sendCalls after blocked queued message = %d, want 1", drv.sendCalls.Load())
	}
}
