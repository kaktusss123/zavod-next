package integration_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestCrashRecoveryRestrictsUncertainWindowAndPreservesCleanHistory(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "node.sqlite")
	const sentinel = "SYNTHETIC_INT_CRASH_SECRET_4242"

	ws := workspace.New(filepath.Join(tmp, "sessions"))
	newEng := func(st *store.Store, drv *scriptedDriver, killer *recordingKiller) *engine.Engine {
		t.Helper()
		eng, err := engine.New(engine.Config{
			Store:         st,
			Workspace:     ws,
			Drivers:       map[string]domain.HarnessDriver{"agy": drv},
			ProcessKiller: killer,
		})
		if err != nil {
			t.Fatalf("engine.New: %v", err)
		}
		if err := eng.Start(ctx); err != nil {
			t.Fatalf("engine.Start: %v", err)
		}
		return eng
	}

	// Phase 1: Normal launch + tool_call + normal StopSession -> history stays unredacted.
	st1, err := store.Open(ctx, dbPath, store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	drv1 := newScriptedDriver("agy")
	killer1 := &recordingKiller{}
	eng1 := newEng(st1, drv1, killer1)

	created, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-create-1", Title: "Crash Secret Recovery", Harness: "agy",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionID := created.Session.ID

	if _, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-turn-1", SessionID: sessionID, Mode: domain.InputModeSend, Text: "turn 1",
	}); err != nil {
		t.Fatal(err)
	}
	ds1 := drv1.latestSession(sessionID)
	turn1ID := ds1.inputs()[0].TurnID
	t1ToolRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-clean", Name: "run_command",
		Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusCompleted,
		Summary: "Clean turn 1", RawArguments: `{"cmd":"echo clean-turn-1"}`, Output: "clean-turn-1",
	})
	if err := ds1.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: turn1ID, Kind: domain.StreamEventKindToolCall, PayloadJSON: t1ToolRaw,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ds1.completeLatestTurn(ctx, "done 1"); err != nil {
		t.Fatal(err)
	}
	if err := eng1.StopSession(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, "normal stop clears lease", func() bool {
		leases, lErr := st1.ListStaleLeases(ctx)
		return lErr == nil && len(leases) == 0
	})

	// Phase 2: Second launch emits tool_call + subagent stream + pending dialog, then crashes hard.
	if _, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-turn-2", SessionID: sessionID, Mode: domain.InputModeSend, Text: "turn 2",
	}); err != nil {
		t.Fatal(err)
	}
	ds2 := drv1.latestSession(sessionID)
	turn2ID := ds2.inputs()[0].TurnID
	t2ToolRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-crash", Name: "invoke_subagent",
		Category: domain.ToolCallCategorySubagent, Status: domain.ToolCallStatusRunning,
		Summary: "Secret " + sentinel, RawArguments: `{"secret":"` + sentinel + `"}`, ChildStreamID: "agy-child-crash",
	})
	if err := ds2.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: turn2ID, Kind: domain.StreamEventKindToolCall, PayloadJSON: t2ToolRaw,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ds2.sink.OnStreamUpsert(ctx, domain.Stream{
		ID: "agy-child-crash", SessionID: sessionID, ParentStreamID: "root", ParentToolCallID: "tc-crash",
		Role: domain.StreamRoleSubagent, Title: "Secret " + sentinel, Status: domain.StreamStatusRunning,
	}); err != nil {
		t.Fatal(err)
	}
	permSchema, _, err := domain.BuildPermissionDialog(
		domain.PermissionMetadata{TurnID: turn2ID, ToolCallID: "tc-crash", AnswerMode: domain.DialogAckModeWrittenToStdin},
		[]domain.PermissionDecisionOption{
			{Const: "approved", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce}},
			{Const: "cancel", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel}},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds2.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID:   "dlg-crash",
		SessionID:   sessionID,
		StreamID:    "root",
		Kind:        "confirm",
		SchemaJSON:  permSchema,
		PayloadJSON: json.RawMessage(`{"title":"Approve ` + sentinel + `","availableDecisions":["approved","cancel"]}`),
	}); err != nil {
		t.Fatal(err)
	}

	// Hard crash / total write unavailability: close SQLite without shutting down eng1
	// so the runtime lease stays stale and subsequent writes fail.
	if err := st1.Close(); err != nil {
		t.Fatal(err)
	}
	// Make total write unavailability observable: a synthetic protective mark without
	// sensitive payload through the previous sink must fail with a write error, and
	// the persisted runtime lease then restricts exposure on restart.
	markRaw, err := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-crash", Name: "tool",
		Category: domain.ToolCallCategorySubagent, Status: domain.ToolCallStatusFailed,
		ChildStreamID: "agy-child-crash",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ds2.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: turn2ID, Kind: domain.StreamEventKindToolCall,
		PayloadJSON: markRaw, SecretToolCallID: "tc-crash",
	}); err == nil {
		t.Fatal("expected protective secret mark write to fail after store close")
	}

	// Phase 3: Restart with fresh Store + Engine.Start -> kills stale lease, records uncertain window,
	// runs MarkInflightUncertain, and allows a new launch afterward.
	st2, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st2.Close() }()
	drv2 := newScriptedDriver("agy")
	killer2 := &recordingKiller{}
	eng2 := newEng(st2, drv2, killer2)
	defer func() { _ = eng2.Shutdown(ctx) }()

	if killer2.count() != 1 {
		t.Fatalf("stale leases killed = %d, want 1", killer2.count())
	}

	snap, err := st2.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var sawCleanT1, sawRestrictedT2 bool
	for _, ev := range snap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked after crash recovery in event seq=%d kind=%s: %s", ev.Seq, ev.Kind, ev.PayloadJSON)
		}
		if ev.TurnID == turn1ID && strings.Contains(string(ev.PayloadJSON), "clean-turn-1") {
			sawCleanT1 = true
		}
		if ev.TurnID == turn2ID && ev.Kind == domain.StreamEventKindToolCall && strings.Contains(string(ev.PayloadJSON), "аварийно") {
			sawRestrictedT2 = true
		}
	}
	if !sawCleanT1 || !sawRestrictedT2 {
		t.Fatalf("recovery snapshot check failed: sawCleanT1=%v sawRestrictedT2=%v", sawCleanT1, sawRestrictedT2)
	}
	for _, st := range snap.Streams {
		if strings.Contains(st.Title, sentinel) {
			t.Fatalf("sentinel leaked in stream %s title: %q", st.ID, st.Title)
		}
		if st.ID == "agy-child-crash" && !strings.Contains(st.Title, "аварийного") {
			t.Fatalf("crashed subagent stream missing restriction reason: %q", st.Title)
		}
	}
	for _, d := range snap.Dialogs {
		if strings.Contains(string(d.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked in dialog %s: %s", d.RequestID, d.PayloadJSON)
		}
	}

	// A new launch after recovery works normally and is not restricted.
	if _, err := eng2.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-turn-3", SessionID: sessionID, Mode: domain.InputModeSend, Text: "turn 3",
	}); err != nil {
		t.Fatalf("SubmitInput after recovery: %v", err)
	}
	ds3 := drv2.latestSession(sessionID)
	if err := ds3.completeLatestTurn(ctx, "recovered ok"); err != nil {
		t.Fatal(err)
	}
}
