package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

type secretCaptureDriver struct {
	mu       sync.Mutex
	inputs   []domain.TurnInput
	fileRead []string
}

func (d *secretCaptureDriver) Name() string { return "codex" }

func (d *secretCaptureDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{Harness: "codex", SupportsSteer: true}, nil
}

func (d *secretCaptureDriver) Start(
	_ context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	if err := onSpawned(domain.RuntimeLease{
		SessionID:       spec.SessionID,
		LaunchAttemptID: spec.LaunchAttemptID,
		PID:             os.Getpid(),
		PGID:            os.Getpid(),
	}); err != nil {
		return nil, err
	}
	return &secretCaptureSession{drv: d, sink: sink}, nil
}

type secretCaptureSession struct {
	drv  *secretCaptureDriver
	sink domain.DriverEventSink
}

func (s *secretCaptureSession) PID() int                { return os.Getpid() }
func (s *secretCaptureSession) PGID() int               { return os.Getpid() }
func (s *secretCaptureSession) NativeSessionID() string { return "native-secret-test" }
func (s *secretCaptureSession) StopTurn(context.Context) error {
	return nil
}
func (s *secretCaptureSession) Close(context.Context) error { return nil }
func (s *secretCaptureSession) RespondDialog(context.Context, string, []byte, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *secretCaptureSession) SendInput(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	var readVal string
	for _, line := range strings.Split(input.Text, "\n") {
		if idx := strings.LastIndex(line, ": "); idx >= 0 && strings.Contains(line, "Secret file ") {
			p := strings.TrimSpace(line[idx+2:])
			if data, err := os.ReadFile(p); err == nil {
				readVal = string(data)
			}
		}
	}
	s.drv.mu.Lock()
	s.drv.inputs = append(s.drv.inputs, input)
	s.drv.fileRead = append(s.drv.fileRead, readVal)
	s.drv.mu.Unlock()

	if s.sink != nil {
		raw, _ := json.Marshal(domain.TurnEventPayload{
			Kind:   domain.StreamEventKindTurn,
			Status: domain.TurnStatusCompleted,
		})
		_ = s.sink.OnEvent(ctx, domain.NewStreamEvent{
			StreamID:    "root",
			TurnID:      input.TurnID,
			Kind:        domain.StreamEventKindTurn,
			PayloadJSON: raw,
		})
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *secretCaptureSession) Steer(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	return s.SendInput(ctx, input, guard)
}

func newSecretTestEnv(t *testing.T, offset *atomic.Int64) (*engine.Engine, *store.Store, *workspace.Inspector, *secretCaptureDriver, string) {
	t.Helper()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "zavod.db")
	// Queue dispatch and idle cleanup can still read the clock after delivery.
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return base.Add(time.Duration(offset.Load())) }
	st, err := store.OpenSeeded(context.Background(), dbPath, store.WithClock(clock))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ins := workspace.New(dataDir, workspace.WithClock(clock))
	drv := &secretCaptureDriver{}
	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ins,
		Drivers:   map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	return eng, st, ins, drv, dataDir
}

func submitSecretIntake(t *testing.T, eng *engine.Engine, meta domain.NodeMeta, cmdID string, req any) (domain.IntakeReceipt, error) {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal intake req: %v", err)
	}
	return eng.AcceptCommand(context.Background(), domain.IntakeSubmission{
		Address: domain.IntakeAddress{
			NodeID:    meta.NodeID,
			NodeEpoch: meta.NodeEpoch,
			CommandID: cmdID,
		},
		Request: raw,
	})
}

func TestSecretFiles_TwoConsecutiveTurnsAcrossRestartAndNoLeaks(t *testing.T) {
	t.Parallel()

	var offset atomic.Int64
	eng, st, ins, drv, dataDir := newSecretTestEnv(t, &offset)
	ctx := context.Background()

	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}
	s1, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Secret task"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	secretVal := "TOP-SECRET-KEY-987654321"
	secretID := uuid.NewString()
	createCmdID := uuid.NewString()
	createReq := map[string]any{
		"operation": domain.IntakeCreateSecretFile,
		"sessionId": s1.Session.ID,
		"body": map[string]any{
			"secretId":         secretID,
			"name":             "deploy-token",
			"value":            secretVal,
			"keepUntilDeleted": false,
		},
	}
	receipt, err := submitSecretIntake(t, eng, meta, createCmdID, createReq)
	if err != nil {
		t.Fatalf("create secret: %v", err)
	}
	if receipt.State != domain.IntakeApplied || receipt.ResultID != secretID {
		t.Fatalf("create receipt = %+v", receipt)
	}

	// Verify command_intake fingerprint is keyed HMAC (never raw unsalted SHA-256 of secret body).
	rawCreateJSON, _ := json.Marshal(createReq)
	rawSHA := fmt.Sprintf("%x", sha256.Sum256(rawCreateJSON))
	_, storedFP, err := st.GetIntakeReceipt(ctx, receipt.Address)
	if err != nil {
		t.Fatalf("GetIntakeReceipt: %v", err)
	}
	if storedFP == rawSHA || strings.Contains(storedFP, secretVal) {
		t.Fatalf("stored fingerprint leaked unsalted hash or secret value")
	}

	// Idempotent retry with same commandId must replay without creating a second file.
	replay, err := submitSecretIntake(t, eng, meta, createCmdID, createReq)
	if err != nil || !replay.Replayed || replay.ResultID != secretID {
		t.Fatalf("idempotent retry = (%+v, %v), want replayed with same secretId", replay, err)
	}
	onDisk, err := ins.ListSecretStorageNames()
	if err != nil || len(onDisk) != 1 {
		t.Fatalf("on-disk secret files after retry = %v (%v), want exactly 1", onDisk, err)
	}

	// Turn 1: send message referencing secretID.
	res1, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:     uuid.NewString(),
		SessionID:     s1.Session.ID,
		Mode:          domain.InputModeSend,
		Text:          "Run turn 1",
		SecretFileIDs: []string{secretID},
	})
	if err != nil || res1.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("turn 1 SubmitInput = (%+v, %v)", res1, err)
	}

	// Advance clock by +2h: reuse must NOT extend TTL.
	offset.Add(int64(2 * time.Hour))
	listBefore, err := eng.ListSecretFiles(ctx, s1.Session.ID)
	if err != nil || len(listBefore) != 1 {
		t.Fatalf("ListSecretFiles = (%+v, %v)", listBefore, err)
	}
	origExpiry := *listBefore[0].ExpiresAt

	// Simulate owner restart: shut down eng and start a fresh Engine over the same SQLite + disk.
	if err := eng.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	drv2 := &secretCaptureDriver{}
	eng2, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ins,
		Drivers:   map[string]domain.HarnessDriver{"codex": drv2},
	})
	if err != nil {
		t.Fatalf("engine.New restart: %v", err)
	}
	if err := eng2.Start(ctx); err != nil {
		t.Fatalf("eng2.Start: %v", err)
	}
	defer func() { _ = eng2.Shutdown(ctx) }()

	// Turn 2 after restart: reuse the exact same secretID.
	res2, err := eng2.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:     uuid.NewString(),
		SessionID:     s1.Session.ID,
		Mode:          domain.InputModeSend,
		Text:          "Run turn 2",
		SecretFileIDs: []string{secretID},
	})
	if err != nil || res2.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("turn 2 SubmitInput = (%+v, %v)", res2, err)
	}

	if len(drv.fileRead) != 1 || drv.fileRead[0] != secretVal {
		t.Fatalf("turn 1 driver read = %v, want [%q]", drv.fileRead, secretVal)
	}
	if len(drv2.fileRead) != 1 || drv2.fileRead[0] != secretVal {
		t.Fatalf("turn 2 driver read = %v, want [%q]", drv2.fileRead, secretVal)
	}
	// Secret bytes must never appear in driver prompt text itself (only the verified 0600 path).
	if strings.Contains(drv.inputs[0].Text, secretVal) || strings.Contains(drv2.inputs[0].Text, secretVal) {
		t.Fatalf("driver prompt text embedded raw secret bytes")
	}

	// Verify TTL was NOT extended by reuse.
	listAfter, err := eng2.ListSecretFiles(ctx, s1.Session.ID)
	if err != nil || len(listAfter) != 1 || !listAfter[0].ExpiresAt.Equal(origExpiry) {
		t.Fatalf("TTL changed after reuse: got %+v, want %v", listAfter, origExpiry)
	}

	// Verify secret bytes NEVER appear in stream_events or ListSecretFiles JSON.
	snap, err := st.ReadSessionSnapshot(ctx, s1.Session.ID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	snapRaw, _ := json.Marshal(snap)
	if strings.Contains(string(snapRaw), secretVal) {
		t.Fatalf("session snapshot leaked secret bytes!")
	}
	if strings.Contains(string(snapRaw), filepath.Join(dataDir, "secret-files")) {
		t.Fatalf("session snapshot leaked internal secret storage path!")
	}
	listRaw, _ := json.Marshal(listAfter)
	if strings.Contains(string(listRaw), secretVal) || strings.Contains(string(listRaw), onDisk[0]) {
		t.Fatalf("ListSecretFiles leaked secret bytes or storage filename!")
	}
}

func TestSecretFiles_CrossSessionSameNameExpiryDeleteAndOrphanCleanup(t *testing.T) {
	t.Parallel()

	var offset atomic.Int64
	eng, st, ins, drv, _ := newSecretTestEnv(t, &offset)
	ctx := context.Background()
	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}

	sA, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Session A"})
	if err != nil {
		t.Fatalf("CreateSession A: %v", err)
	}
	sB, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Session B"})
	if err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}

	// Create secret #1 in session A.
	sec1ID := uuid.NewString()
	create1Cmd := uuid.NewString()
	create1Req := map[string]any{
		"operation": domain.IntakeCreateSecretFile,
		"sessionId": sA.Session.ID,
		"body": map[string]any{
			"secretId":         sec1ID,
			"name":             "shared-name",
			"value":            "value-one",
			"keepUntilDeleted": false,
		},
	}
	if _, err := submitSecretIntake(t, eng, meta, create1Cmd, create1Req); err != nil {
		t.Fatalf("create sec1: %v", err)
	}

	// Cross-session denial: session B cannot use session A's secret.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:     uuid.NewString(),
		SessionID:     sB.Session.ID,
		Mode:          domain.InputModeSend,
		Text:          "steal secret",
		SecretFileIDs: []string{sec1ID},
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-session SubmitInput err = %v, want ErrNotFound", err)
	}
	if len(drv.inputs) != 0 {
		t.Fatalf("driver received input on denied cross-session secret")
	}

	// Explicit delete sec1, then create sec2 with the EXACT SAME NAME.
	if _, err := submitSecretIntake(t, eng, meta, uuid.NewString(), map[string]any{
		"operation": domain.IntakeDeleteSecretFile,
		"sessionId": sA.Session.ID,
		"body":      map[string]any{"secretId": sec1ID},
	}); err != nil {
		t.Fatalf("delete sec1: %v", err)
	}
	// Retrying old create1Cmd MUST replay without resurrecting sec1 or creating a file!
	if r, err := submitSecretIntake(t, eng, meta, create1Cmd, create1Req); err != nil || !r.Replayed {
		t.Fatalf("retry deleted create cmd = (%+v, %v), want replayed without error", r, err)
	}
	if _, err := st.GetSecretFile(ctx, sA.Session.ID, sec1ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("deleted secret was resurrected by create replay!")
	}

	sec2ID := uuid.NewString()
	if _, err := submitSecretIntake(t, eng, meta, uuid.NewString(), map[string]any{
		"operation": domain.IntakeCreateSecretFile,
		"sessionId": sA.Session.ID,
		"body": map[string]any{
			"secretId":         sec2ID,
			"name":             "shared-name",
			"value":            "value-two",
			"keepUntilDeleted": false,
		},
	}); err != nil {
		t.Fatalf("create sec2: %v", err)
	}

	// Using old sec1ID must fail clearly and NEVER substitute same-named sec2ID!
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:     uuid.NewString(),
		SessionID:     sA.Session.ID,
		Mode:          domain.InputModeSend,
		Text:          "use old id",
		SecretFileIDs: []string{sec1ID},
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("old secret ID err = %v, want ErrNotFound (must never substitute same-named secret)", err)
	}

	// Keep-until-deleted secret + queued message expiry check.
	secKeepID := uuid.NewString()
	if _, err := submitSecretIntake(t, eng, meta, uuid.NewString(), map[string]any{
		"operation": domain.IntakeCreateSecretFile,
		"sessionId": sA.Session.ID,
		"body": map[string]any{
			"secretId":         secKeepID,
			"name":             "permanent-key",
			"value":            "value-permanent",
			"keepUntilDeleted": true,
		},
	}); err != nil {
		t.Fatalf("create secKeep: %v", err)
	}

	// Pause queue on sA, enqueue a message referencing sec2ID, then expire sec2ID!
	if _, err := st.SetQueuePaused(ctx, sA.Session.ID, true); err != nil {
		t.Fatalf("SetQueuePaused: %v", err)
	}
	qRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:     uuid.NewString(),
		SessionID:     sA.Session.ID,
		Mode:          domain.InputModeQueue,
		Text:          "queued with ttl secret",
		SecretFileIDs: []string{sec2ID},
	})
	if err != nil || qRes.QueuedMessage == nil {
		t.Fatalf("enqueue with secret = (%+v, %v)", qRes, err)
	}

	// Archiving preserves normal TTL (does NOT delete active secrets).
	snapBeforeArchive, err := st.ReadSessionSnapshot(ctx, sA.Session.ID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot before archive: %v", err)
	}
	if _, err := eng.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sA.Session.ID,
		GuardedArchive: &domain.GuardedArchiveCmd{
			Action:           domain.GuardedArchiveActionHide,
			ExpectedRevision: snapBeforeArchive.Seq,
			Confirm:          true,
		},
	}); err != nil {
		t.Fatalf("archive session: %v", err)
	}
	listArchived, err := eng.ListSecretFiles(ctx, sA.Session.ID)
	if err != nil || len(listArchived) != 2 {
		t.Fatalf("archived session secrets = %+v (%v), want 2 preserved", listArchived, err)
	}

	// Advance clock to exact +24h: sec2 expires, secKeep survives.
	offset.Add(int64(24 * time.Hour))

	// Resume queue: queued message referencing expired sec2 must become blocked and NEVER dispatch to driver.
	if err := eng.ResumeQueue(ctx, sA.Session.ID); err != nil {
		t.Fatalf("ResumeQueue: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		qm, qErr := st.GetQueuedMessage(ctx, sA.Session.ID, qRes.QueuedMessage.ID)
		if qErr == nil && qm.State == domain.QueuedMessageStateBlocked {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	qm, err := st.GetQueuedMessage(ctx, sA.Session.ID, qRes.QueuedMessage.ID)
	if err != nil || qm.State != domain.QueuedMessageStateBlocked {
		t.Fatalf("queued message state after expiry = (%+v, %v), want blocked", qm, err)
	}
	if len(drv.inputs) != 0 {
		t.Fatalf("expired queued secret was dispatched to driver!")
	}

	// Keep-until-deleted secret still works at +24h.
	keepRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:     uuid.NewString(),
		SessionID:     sA.Session.ID,
		Mode:          domain.InputModeSend,
		Text:          "use permanent",
		SecretFileIDs: []string{secKeepID},
	})
	if err != nil || keepRes.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("keepUntilDeleted send = (%+v, %v)", keepRes, err)
	}

	// Simulate orphan file left on disk after crash between file write and SQLite commit.
	if err := ins.WriteSecretFile(ctx, "orphan0123456789.secret", []byte("orphan-bytes")); err != nil {
		t.Fatalf("WriteSecretFile orphan: %v", err)
	}
	if err := eng.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	engRestart, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ins,
		Drivers:   map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatalf("engine.New restart: %v", err)
	}
	if err := engRestart.Start(ctx); err != nil {
		t.Fatalf("engRestart.Start: %v", err)
	}
	defer func() { _ = engRestart.Shutdown(ctx) }()

	// Orphan must be cleaned up on startup while secKeep survives.
	namesAfterStart, err := ins.ListSecretStorageNames()
	if err != nil {
		t.Fatalf("ListSecretStorageNames: %v", err)
	}
	if len(namesAfterStart) != 1 {
		t.Fatalf("names after startup orphan cleanup = %v, want only secKeep (1 file)", namesAfterStart)
	}

	// Session delete must immediately unlink secKeep from disk.
	if err := engRestart.DeleteSession(ctx, sA.Session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	namesAfterDelete, err := ins.ListSecretStorageNames()
	if err != nil {
		t.Fatalf("ListSecretStorageNames after session delete: %v", err)
	}
	if len(namesAfterDelete) != 0 {
		t.Fatalf("names after session delete = %v, want empty", namesAfterDelete)
	}
}

func TestSecretFiles_CaptureToolOutputIdempotent(t *testing.T) {
	t.Parallel()

	var offset atomic.Int64
	eng, _, ins, _, _ := newSecretTestEnv(t, &offset)
	ctx := context.Background()

	s1, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Capture"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	ref1, err := eng.CaptureToolOutputSecret(ctx, s1.Session.ID, "Tool output: read_file", "root/turn-1/call-1", []byte("CAPTURED-TOOL-SECRET-ABC"))
	if err != nil {
		t.Fatalf("CaptureToolOutputSecret 1: %v", err)
	}
	if ref1.ID == "" || ref1.SourceKind != domain.SecretFileSourceToolOutput {
		t.Fatalf("unexpected ref1 = %+v", ref1)
	}
	// Idempotent repeat for the exact same sourceRef returns the same ID and does not create a second file.
	ref2, err := eng.CaptureToolOutputSecret(ctx, s1.Session.ID, "Tool output: read_file", "root/turn-1/call-1", []byte("CAPTURED-TOOL-SECRET-ABC"))
	if err != nil || ref2.ID != ref1.ID {
		t.Fatalf("idempotent capture = (%+v, %v), want same ID %q", ref2, err, ref1.ID)
	}
	names, err := ins.ListSecretStorageNames()
	if err != nil || len(names) != 1 {
		t.Fatalf("storage files = %v (%v), want 1", names, err)
	}
}
