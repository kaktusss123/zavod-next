package integration_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func waitForLiveEvent(t *testing.T, sub domain.SessionSubscription, match func(domain.StreamEvent) bool) domain.StreamEvent {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatal("live subscription closed while waiting for event")
			}
			if match(ev) {
				return ev
			}
		case reason := <-sub.Resync():
			t.Fatalf("unexpected resync %q while waiting for live event", reason)
		case <-deadline:
			t.Fatal("timed out waiting for live event")
		}
	}
}

func TestStoreStructuralSecretMarkInvalidatesLiveSubscriberWithoutInfiniteResync(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "engine-live-secret.sqlite")
	const sentinel = "SYNTH_LIVE_STRUCT_SECRET_04"

	st, err := store.Open(ctx, dbPath, store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	drv := newScriptedDriver("agy")
	eng, err := engine.New(engine.Config{
		NodeName: "test", NodeRole: domain.NodeRoleLocal, Store: st,
		Drivers: map[string]domain.HarnessDriver{"agy": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-create-live-struct", Title: "Live Structural Secret", Harness: "agy",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionID := created.Session.ID

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-live-struct-t1", SessionID: sessionID, Mode: domain.InputModeSend, Text: "turn 1",
	}); err != nil {
		t.Fatal(err)
	}
	ds := drv.latestSession(sessionID)
	turn1ID := ds.inputs()[0].TurnID

	toolRaw := func(id, summary, args, output string) json.RawMessage {
		raw, marshalErr := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: id, Name: "run_command",
			Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusRunning,
			Summary: summary, RawArguments: args, Output: output,
		})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		return raw
	}

	sub1, err := eng.SubscribeSession(ctx, sessionID, "epoch-1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer sub1.Close()

	// 1. Emit initial ordinary tool call -> live subscriber receives it.
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: turn1ID, Kind: domain.StreamEventKindToolCall,
		PayloadJSON: toolRaw("tc-live", "Initial "+sentinel, `{"step":1}`, "init "+sentinel),
	}); err != nil {
		t.Fatal(err)
	}
	evBefore := waitForLiveEvent(t, sub1, func(ev domain.StreamEvent) bool {
		return ev.Kind == domain.StreamEventKindToolCall && ev.TurnID == turn1ID
	})
	cursorBefore := evBefore.Seq

	// 2. Emit structural secret marker WITHOUT SecretToolCallID (detected ONLY at Store boundary).
	// Active subscriber MUST be invalidated with ResyncReasonSeqGap and never receive raw sentinel.
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: turn1ID, Kind: domain.StreamEventKindToolCall,
		PayloadJSON: toolRaw("tc-live", "Secret "+sentinel, `{"isSecret":true,"token":"`+sentinel+`"}`, "secret "+sentinel),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case reason, ok := <-sub1.Resync():
		if !ok || reason != domain.ResyncReasonSeqGap {
			t.Fatalf("sub1.Resync() = (%q, %v), want (%q, true)", reason, ok, domain.ResyncReasonSeqGap)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live invalidation after Store-boundary structural secret mark")
	}

	// 3. Reconnecting with old cursor MUST signal ResyncReasonSeqGap, and a fresh
	// baseline subscribe (afterSeq=0) MUST return a redacted snapshot.
	subOld, err := eng.SubscribeSession(ctx, sessionID, "epoch-1", cursorBefore)
	if err != nil {
		t.Fatal(err)
	}
	subOld.Close()
	if subOld.Initial().ResyncReason != domain.ResyncReasonSeqGap {
		t.Fatalf("old cursor reconnect ResyncReason = %q, want %q", subOld.Initial().ResyncReason, domain.ResyncReasonSeqGap)
	}

	subFresh, err := eng.SubscribeSession(ctx, sessionID, "epoch-1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer subFresh.Close()
	if subFresh.Initial().Snapshot == nil {
		t.Fatalf("fresh subscribe did not return snapshot baseline: %+v", subFresh.Initial())
	}
	for _, ev := range subFresh.Initial().Snapshot.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("forced snapshot leaked sentinel: %s", ev.PayloadJSON)
		}
	}

	// 4. Subsequent ordinary update for the already-marked address MUST publish the cleaned event
	// directly to subFresh WITHOUT triggering another resync/invalidation.
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: turn1ID, Kind: domain.StreamEventKindToolCall,
		PayloadJSON: toolRaw("tc-live", "After "+sentinel, `{"step":3}`, "after "+sentinel),
	}); err != nil {
		t.Fatal(err)
	}
	cleanedEv := waitForLiveEvent(t, subFresh, func(ev domain.StreamEvent) bool {
		return ev.Kind == domain.StreamEventKindToolCall && ev.TurnID == turn1ID
	})
	if strings.Contains(string(cleanedEv.PayloadJSON), sentinel) {
		t.Fatalf("subsequent live event leaked sentinel: %s", cleanedEv.PayloadJSON)
	}

	// 5. Neighbor tool call in Turn 2 with the SAME toolCallId must deliver its full details live.
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: toolRaw("tc-live", "Neighbor OK", `{"step":4}`, "neighbor-live-ok"),
	}); err != nil {
		t.Fatal(err)
	}
	neighborEv := waitForLiveEvent(t, subFresh, func(ev domain.StreamEvent) bool {
		return ev.Kind == domain.StreamEventKindToolCall && ev.TurnID == "t2"
	})
	if !strings.Contains(string(neighborEv.PayloadJSON), "neighbor-live-ok") {
		t.Fatalf("neighbor live event = %s, want neighbor-live-ok", neighborEv.PayloadJSON)
	}
}

func TestNarrowUncertainSecretTargetsInvalidateLiveSubscriberAndRetryIdempotently(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "engine-live-uncertain.sqlite")
	const (
		candidate = "SYNTH_LIVE_UNCERTAIN_CANDIDATE"
		neighbor  = "SYNTH_LIVE_UNCERTAIN_NEIGHBOR"
	)

	st, err := store.Open(ctx, dbPath, store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	drv := newScriptedDriver("agy")
	eng, err := engine.New(engine.Config{
		NodeName: "test", NodeRole: domain.NodeRoleLocal, Store: st,
		Drivers: map[string]domain.HarnessDriver{"agy": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-create-live-uncertain", Title: "Live Uncertain Targets", Harness: "agy",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionID := created.Session.ID

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-live-uncertain-t1", SessionID: sessionID, Mode: domain.InputModeSend, Text: "turn 1",
	}); err != nil {
		t.Fatal(err)
	}
	ds := drv.latestSession(sessionID)
	turn1ID := ds.inputs()[0].TurnID

	toolRaw := func(id, output string) json.RawMessage {
		raw, marshalErr := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: id, Name: "run_command",
			Status: domain.ToolCallStatusCompleted, Output: output,
		})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		return raw
	}

	sub1, err := eng.SubscribeSession(ctx, sessionID, "epoch-1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer sub1.Close()

	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: turn1ID, Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-shared", candidate),
	}); err != nil {
		t.Fatal(err)
	}
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: turn1ID, Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-neighbor", neighbor),
	}); err != nil {
		t.Fatal(err)
	}
	neighborBefore := waitForLiveEvent(t, sub1, func(ev domain.StreamEvent) bool {
		return ev.Kind == domain.StreamEventKindToolCall && strings.Contains(string(ev.PayloadJSON), neighbor)
	})
	cursorBefore := neighborBefore.Seq

	targets := []domain.SecretToolCallAddress{
		{StreamID: "root", TurnID: turn1ID, ToolCallID: "tc-shared"},
	}
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", Kind: domain.StreamEventKindSession, SecretUncertainTargets: targets,
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case reason, ok := <-sub1.Resync():
		if !ok || reason != domain.ResyncReasonSeqGap {
			t.Fatalf("sub1.Resync() = (%q, %v), want (%q, true)", reason, ok, domain.ResyncReasonSeqGap)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live invalidation after uncertain target mark")
	}

	// Old cursor must resync.
	subOld, err := eng.SubscribeSession(ctx, sessionID, "epoch-1", cursorBefore)
	if err != nil {
		t.Fatal(err)
	}
	subOld.Close()
	if subOld.Initial().ResyncReason != domain.ResyncReasonSeqGap {
		t.Fatalf("old cursor ResyncReason = %q, want %q", subOld.Initial().ResyncReason, domain.ResyncReasonSeqGap)
	}

	// Fresh baseline snapshot hides candidate and preserves neighbor.
	subFresh, err := eng.SubscribeSession(ctx, sessionID, "epoch-1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer subFresh.Close()
	var sawNeighbor bool
	for _, ev := range subFresh.Initial().Snapshot.Events {
		if strings.Contains(string(ev.PayloadJSON), candidate) {
			t.Fatalf("fresh snapshot leaked uncertain candidate: %s", ev.PayloadJSON)
		}
		if strings.Contains(string(ev.PayloadJSON), neighbor) {
			sawNeighbor = true
		}
	}
	if !sawNeighbor {
		t.Fatal("fresh snapshot lost ordinary neighbor")
	}

	// Repeating the same uncertain target mark is idempotent and must NOT invalidate subFresh.
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", Kind: domain.StreamEventKindSession, SecretUncertainTargets: targets,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-new", "new-turn-ok"),
	}); err != nil {
		t.Fatal(err)
	}
	newEv := waitForLiveEvent(t, subFresh, func(ev domain.StreamEvent) bool {
		return ev.Kind == domain.StreamEventKindToolCall && ev.TurnID == "t2"
	})
	if !strings.Contains(string(newEv.PayloadJSON), "new-turn-ok") {
		t.Fatalf("new turn live event = %s, want new-turn-ok", newEv.PayloadJSON)
	}
}

type capturingPreloadDriver struct {
	*scriptedDriver
	mu    sync.Mutex
	specs []domain.LaunchSpec
}

func (d *capturingPreloadDriver) Start(
	ctx context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	d.mu.Lock()
	d.specs = append(d.specs, spec)
	d.mu.Unlock()
	return d.scriptedDriver.Start(ctx, spec, onSpawned, sink)
}

func (d *capturingPreloadDriver) lastSpec() domain.LaunchSpec {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.specs) == 0 {
		return domain.LaunchSpec{}
	}
	return d.specs[len(d.specs)-1]
}

type optInPreloadDriver struct {
	*capturingPreloadDriver
}

func (*optInPreloadDriver) NeedsPriorRootToolCallHistory() bool { return true }

func TestLaunchPreloadsPriorRootToolCallHistoryOnlyForOptInDriverOnResume(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "engine-preload-scope.sqlite")

	st, err := store.Open(ctx, dbPath, store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	agyDrv := &optInPreloadDriver{capturingPreloadDriver: &capturingPreloadDriver{scriptedDriver: newScriptedDriver("agy")}}
	otherDrv := &capturingPreloadDriver{scriptedDriver: newScriptedDriver("codex")}

	eng, err := engine.New(engine.Config{
		NodeName: "test", NodeRole: domain.NodeRoleLocal, Store: st,
		Drivers: map[string]domain.HarnessDriver{"agy": agyDrv, "codex": otherDrv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	seedResumableSession := func(cmdID, harness, nativeID string) string {
		created, cErr := eng.CreateSession(ctx, domain.CreateSessionCmd{
			CommandID: cmdID, Title: harness + "-preload", Harness: harness,
		})
		if cErr != nil {
			t.Fatal(cErr)
		}
		id := created.Session.ID
		if _, _, rErr := st.RecordOpenedNativeSession(ctx, id, domain.SessionStatusIdle, nativeID); rErr != nil {
			t.Fatal(rErr)
		}
		rawTC, _ := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-1", Name: "run_command", Status: domain.ToolCallStatusCompleted,
		})
		if _, aErr := st.AppendEvents(ctx, id, []domain.NewStreamEvent{{
			StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: rawTC,
		}}); aErr != nil {
			t.Fatal(aErr)
		}
		return id
	}

	agySessID := seedResumableSession("cmd-create-agy-preload", "agy", "native-agy-1")
	otherSessID := seedResumableSession("cmd-create-codex-preload", "codex", "native-codex-1")

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-resume-agy", SessionID: agySessID, Mode: domain.InputModeSend, Text: "resume agy",
	}); err != nil {
		t.Fatalf("SubmitInput agy: %v", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-resume-codex", SessionID: otherSessID, Mode: domain.InputModeSend, Text: "resume codex",
	}); err != nil {
		t.Fatalf("SubmitInput codex: %v", err)
	}

	agySpec := agyDrv.lastSpec()
	otherSpec := otherDrv.lastSpec()
	if len(agySpec.PriorToolCallTurns["tc-1"]) != 1 || agySpec.PriorToolCallTurns["tc-1"][0] != "t1" {
		t.Fatalf("opt-in driver did not receive PriorToolCallTurns on resume: %+v", agySpec.PriorToolCallTurns)
	}
	if len(otherSpec.PriorToolCallTurns) != 0 || len(otherSpec.PriorSecretToolCallIDs) != 0 {
		t.Fatalf("non-opt-in driver unexpectedly received prior tool history: %+v", otherSpec.PriorToolCallTurns)
	}
}
