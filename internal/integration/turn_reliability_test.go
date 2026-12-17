package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

type failingReceiptStore struct {
	*store.Store
	failPostCommitOnce atomic.Bool
	readErr            error
}

func (s *failingReceiptStore) GetIntakeReceipt(ctx context.Context, addr domain.IntakeAddress) (domain.IntakeReceipt, string, error) {
	rec, fp, err := s.Store.GetIntakeReceipt(ctx, addr)
	if err == nil && s.failPostCommitOnce.Swap(false) {
		return domain.IntakeReceipt{}, "", s.readErr
	}
	return rec, fp, err
}

func TestAcceptCommandSQLiteSingleRowReplayAfterPostCommitReceiptReadFailure(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()

	realStore, err := store.Open(ctx, filepath.Join(base, "zavod.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = realStore.Close() })

	readErr := errors.New("transient post-commit receipt read failure")
	wrapped := &failingReceiptStore{Store: realStore, readErr: readErr}
	wrapped.failPostCommitOnce.Store(true)

	eng, err := engine.New(engine.Config{
		Store:         wrapped,
		Workspace:     workspace.New(filepath.Join(base, "data")),
		Drivers:       map[string]domain.HarnessDriver{"codex": newScriptedDriver("codex")},
		ProcessKiller: &recordingKiller{},
		NodeName:      "ReceiptReplayNode",
		NodeRole:      domain.NodeRoleLocal,
		DataDir:       filepath.Join(base, "data"),
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	meta, err := realStore.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Receipt replay", Harness: "codex"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID
	if _, err := realStore.SetQueuePaused(ctx, sessID, true); err != nil {
		t.Fatalf("SetQueuePaused: %v", err)
	}

	cmdID := "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f1001"
	reqRaw, err := json.Marshal(map[string]any{
		"operation": domain.IntakeInput,
		"sessionId": sessID,
		"body": map[string]any{
			"mode": domain.InputModeQueue,
			"text": "queued once",
		},
	})
	if err != nil {
		t.Fatalf("marshal intake request: %v", err)
	}
	addr := domain.IntakeAddress{NodeID: meta.NodeID, NodeEpoch: meta.NodeEpoch, CommandID: cmdID}

	if _, err := eng.AcceptCommand(ctx, domain.IntakeSubmission{Address: addr, Request: reqRaw}); !errors.Is(err, readErr) {
		t.Fatalf("first AcceptCommand err = %v, want %v", err, readErr)
	}

	// GET receipt confirms the committed row without sending another POST.
	gotRec, err := eng.GetCommandReceipt(ctx, addr)
	if err != nil || !gotRec.Replayed || gotRec.ResultID == "" {
		t.Fatalf("GetCommandReceipt = (%+v, %v), want replayed receipt with ResultID", gotRec, err)
	}

	// Replaying AcceptCommand with the same key and body returns the same receipt and keeps 1 SQLite row.
	replayed, err := eng.AcceptCommand(ctx, domain.IntakeSubmission{Address: addr, Request: reqRaw})
	if err != nil || !replayed.Replayed || replayed.ResultID != gotRec.ResultID {
		t.Fatalf("replayed AcceptCommand = (%+v, %v), want same ResultID %q", replayed, err, gotRec.ResultID)
	}

	snap, err := realStore.ReadSessionSnapshot(ctx, sessID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	if len(snap.Queue) != 1 || snap.Queue[0].IntakeCommandID != cmdID || snap.Queue[0].Text != "queued once" {
		t.Fatalf("expected exactly 1 SQLite queued row with commandId=%q, got %+v", cmdID, snap.Queue)
	}

	// A deliberate second action with a new key and identical text creates a second row.
	cmdID2 := "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f1002"
	addr2 := domain.IntakeAddress{NodeID: meta.NodeID, NodeEpoch: meta.NodeEpoch, CommandID: cmdID2}
	if _, err := eng.AcceptCommand(ctx, domain.IntakeSubmission{Address: addr2, Request: reqRaw}); err != nil {
		t.Fatalf("second deliberate AcceptCommand: %v", err)
	}
	snap2, err := realStore.ReadSessionSnapshot(ctx, sessID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot #2: %v", err)
	}
	if len(snap2.Queue) != 2 {
		t.Fatalf("expected 2 queued rows for two distinct commandIds, got %d", len(snap2.Queue))
	}
}

func TestAtomicRootTurnCompletionSurvivesCrashRestartWithoutInterruption(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	dbPath := filepath.Join(base, "zavod.sqlite")
	dataDir := filepath.Join(base, "data")

	st1, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("store.Open #1: %v", err)
	}
	drv1 := newScriptedDriver("codex")
	var turnIDMu sync.Mutex
	var activeTurnID string
	drv1.onSend = func(_ *scriptedSession, _ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
		turnIDMu.Lock()
		activeTurnID = input.TurnID
		turnIDMu.Unlock()
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}
	eng1, err := engine.New(engine.Config{
		Store:         st1,
		Workspace:     workspace.New(dataDir),
		Drivers:       map[string]domain.HarnessDriver{"codex": drv1},
		ProcessKiller: &recordingKiller{},
		NodeName:      "AtomicRestartNode",
		NodeRole:      domain.NodeRoleLocal,
		DataDir:       dataDir,
	})
	if err != nil {
		t.Fatalf("engine.New #1: %v", err)
	}
	if err := eng1.Start(ctx); err != nil {
		t.Fatalf("eng1.Start: %v", err)
	}

	created, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{Title: "Atomic turn", Harness: "codex"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID

	if _, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-atomic-send", SessionID: sessID, Mode: domain.InputModeSend, Text: "run",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	waitUntil(t, 3*time.Second, "driver session started", func() bool {
		drv1.mu.Lock()
		defer drv1.mu.Unlock()
		return len(drv1.sessions[sessID]) > 0
	})
	drv1.mu.Lock()
	ds := drv1.sessions[sessID][0]
	drv1.mu.Unlock()
	turnIDMu.Lock()
	turnID := activeTurnID
	turnIDMu.Unlock()

	msgRaw, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "Done cleanly",
	})
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: turnID, Kind: domain.StreamEventKindMessage, PayloadJSON: msgRaw,
	}); err != nil {
		t.Fatalf("OnEvent(message): %v", err)
	}
	doneRaw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: turnID, Kind: domain.StreamEventKindTurn, PayloadJSON: doneRaw,
	}); err != nil {
		t.Fatalf("OnEvent(completed): %v", err)
	}

	// Simulate an ungraceful server crash immediately after atomic commit by closing SQLite
	// directly without graceful Engine.Shutdown, then restarting a fresh Engine over the same DB.
	if err := st1.Close(); err != nil {
		t.Fatalf("st1.Close: %v", err)
	}
	_ = eng1.Shutdown(ctx)

	st2, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("store.Open #2: %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	eng2, err := engine.New(engine.Config{
		Store:         st2,
		Workspace:     workspace.New(dataDir),
		Drivers:       map[string]domain.HarnessDriver{"codex": newScriptedDriver("codex")},
		ProcessKiller: &recordingKiller{},
		NodeName:      "AtomicRestartNode",
		NodeRole:      domain.NodeRoleLocal,
		DataDir:       dataDir,
	})
	if err != nil {
		t.Fatalf("engine.New #2: %v", err)
	}
	if err := eng2.Start(ctx); err != nil {
		t.Fatalf("eng2.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng2.Shutdown(ctx) })

	meta, err := st2.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}
	snap, err := st2.ReadSessionSnapshot(ctx, sessID)
	if err != nil {
		t.Fatalf("ReadSessionSnapshot after restart: %v", err)
	}
	if snap.Session.Status != domain.SessionStatusIdle {
		t.Fatalf("session status after crash restart = %s, want idle", snap.Session.Status)
	}
	for _, ev := range snap.Events {
		if ev.Kind == domain.StreamEventKindTurn {
			var p domain.TurnEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil && p.Status == domain.TurnStatusInterrupted {
				t.Fatalf("crash recovery unexpectedly appended interrupted turn event after completed turn: %+v", ev)
			}
		}
	}
	sum, err := st2.GetShellSession(ctx, meta.NodeID, sessID)
	if err != nil {
		t.Fatalf("GetShellSession: %v", err)
	}
	if sum.Status != domain.SessionStatusIdle || sum.Result == nil || sum.Result.Status != domain.SessionResultStatusCompleted {
		t.Fatalf("shell summary after crash restart = %+v, want idle + completed result", sum)
	}
}

func TestMetaJSONAndPlainJSONUploadsDeliverDirectAndQueued(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")

	st, err := store.Open(ctx, filepath.Join(base, "zavod.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	var mu sync.Mutex
	var delivered [][]string
	drv := newScriptedDriver("codex")
	drv.onSend = func(_ *scriptedSession, _ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
		paths := make([]string, 0, len(input.Attachments))
		for _, att := range input.Attachments {
			paths = append(paths, att.RelativePath)
		}
		mu.Lock()
		delivered = append(delivered, paths)
		mu.Unlock()
		return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
	}

	ws := workspace.New(dataDir)
	eng, err := engine.New(engine.Config{
		Store:         st,
		Workspace:     ws,
		Drivers:       map[string]domain.HarnessDriver{"codex": drv},
		ProcessKiller: &recordingKiller{},
		NodeName:      "MetaUploadNode",
		NodeRole:      domain.NodeRoleLocal,
		DataDir:       dataDir,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Title: "Meta upload", Harness: "codex"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID

	payload := []byte(`{"metrics":{"ok":true}}`)
	metaAtt, err := eng.PutUpload(ctx, sessID, "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f2001", "report.meta.json", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("PutUpload(report.meta.json): %v", err)
	}
	plainAtt, err := eng.PutUpload(ctx, sessID, "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f2002", "report.json", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("PutUpload(report.json): %v", err)
	}

	// Direct send delivers both report.meta.json and report.json.
	res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:   "cmd-direct-both",
		SessionID:   sessID,
		Mode:        domain.InputModeSend,
		Text:        "inspect direct",
		Attachments: []domain.AttachmentRef{{ID: metaAtt.ID}, {ID: plainAtt.ID}},
	})
	if err != nil || res.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("direct send = (%+v, %v), want Delivered", res, err)
	}

	// Queued send delivers both once the active turn completes.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:   "cmd-queue-both",
		SessionID:   sessID,
		Mode:        domain.InputModeQueue,
		Text:        "inspect queued",
		Attachments: []domain.AttachmentRef{{ID: metaAtt.ID}, {ID: plainAtt.ID}},
	}); err != nil {
		t.Fatalf("queue submit: %v", err)
	}
	drv.mu.Lock()
	ds := drv.sessions[sessID][0]
	drv.mu.Unlock()
	doneRaw, _ := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted})
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", Kind: domain.StreamEventKindTurn, PayloadJSON: doneRaw,
	}); err != nil {
		t.Fatalf("OnEvent(completed): %v", err)
	}

	waitUntil(t, 3*time.Second, "queued attachment turn delivered", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(delivered) == 2
	})
	mu.Lock()
	gotDelivered := append([][]string(nil), delivered...)
	mu.Unlock()
	for i, batch := range gotDelivered {
		if len(batch) != 2 || batch[0] != metaAtt.RelativePath || batch[1] != plainAtt.RelativePath {
			t.Fatalf("delivery #%d attachments = %+v, want [%q %q]", i, batch, metaAtt.RelativePath, plainAtt.RelativePath)
		}
	}

	// Tampered public file and unknown attachment IDs remain rejected.
	sess, err := st.GetSession(ctx, sessID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sess.WorkspaceDir, filepath.FromSlash(metaAtt.RelativePath)), []byte(`{"tampered":true}`), 0o600); err != nil {
		t.Fatalf("tamper file: %v", err)
	}
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", Kind: domain.StreamEventKindTurn, PayloadJSON: doneRaw,
	}); err != nil {
		t.Fatalf("OnEvent(completed #2): %v", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:   "cmd-tampered-meta",
		SessionID:   sessID,
		Mode:        domain.InputModeSend,
		Text:        "tampered",
		Attachments: []domain.AttachmentRef{{ID: metaAtt.ID}},
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("tampered report.meta.json err = %v, want ErrForbidden", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:   "cmd-unknown-id",
		SessionID:   sessID,
		Mode:        domain.InputModeSend,
		Text:        "unknown",
		Attachments: []domain.AttachmentRef{{ID: "0195a3b0-7c1d-7e2f-8a3b-4c5d6e7f9999"}},
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("unknown attachment id err = %v, want ErrForbidden", err)
	}
}
