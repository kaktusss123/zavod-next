package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func TestStoreStructuralSecretMarkInvalidatesLiveSubscriberWithoutInfiniteResync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "engine-live-secret.sqlite")
	const (
		sessionID = "sess-live-struct-secret"
		sentinel  = "SYNTH_LIVE_STRUCT_SECRET_04"
	)

	st, err := store.Open(ctx, dbPath, store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	eng, err := New(Config{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Live Structural Secret", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}
	rt := eng.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	rt.activeLaunchID = 1
	rt.mu.Unlock()
	sink := newDriverSink(eng, rt, 1)

	toolRaw := func(id, summary, args, output string) json.RawMessage {
		raw, err := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: id, Name: "run_command",
			Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusRunning,
			Summary: summary, RawArguments: args, Output: output,
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	// Open active live subscriber.
	sub1, err := eng.SubscribeSession(ctx, sessionID, "epoch-1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer sub1.Close()

	// 1. Emit initial ordinary tool call -> live subscriber receives it.
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: toolRaw("tc-live", "Initial "+sentinel, `{"step":1}`, "init "+sentinel),
	}); err != nil {
		t.Fatal(err)
	}
	var cursorBefore int64
	select {
	case ev := <-sub1.Events():
		cursorBefore = ev.Seq
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial live event")
	}

	// 2. Emit structural secret marker WITHOUT SecretToolCallID (detected ONLY at Store boundary).
	// Active subscriber MUST be invalidated with ResyncReasonSeqGap and never receive raw sentinel.
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall,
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
	// directly to subFresh WITHOUT triggering another resync/invalidation!
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: toolRaw("tc-live", "After "+sentinel, `{"step":3}`, "after "+sentinel),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev, ok := <-subFresh.Events():
		if !ok {
			t.Fatal("subFresh closed unexpectedly on subsequent update (infinite invalidation)")
		}
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("subsequent live event leaked sentinel: %s", ev.PayloadJSON)
		}
	case reason := <-subFresh.Resync():
		t.Fatalf("unexpected resync %q on already-marked subsequent update", reason)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cleaned subsequent live event")
	}

	// 5. Neighbor tool call in Turn 2 with the SAME toolCallId must deliver its full details live.
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: toolRaw("tc-live", "Neighbor OK", `{"step":4}`, "neighbor-live-ok"),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev, ok := <-subFresh.Events():
		if !ok || !strings.Contains(string(ev.PayloadJSON), "neighbor-live-ok") {
			t.Fatalf("neighbor live event = (%+v, %v), want neighbor-live-ok", ev, ok)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for neighbor live event")
	}
}

func TestNarrowUncertainSecretTargetsInvalidateLiveSubscriberAndRetryIdempotently(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "engine-live-uncertain.sqlite")
	const (
		sessionID = "sess-live-uncertain"
		candidate = "SYNTH_LIVE_UNCERTAIN_CANDIDATE"
		neighbor  = "SYNTH_LIVE_UNCERTAIN_NEIGHBOR"
	)

	st, err := store.Open(ctx, dbPath, store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	eng, err := New(Config{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Live Uncertain Targets", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}
	rt := eng.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	rt.activeLaunchID = 1
	rt.mu.Unlock()
	sink := newDriverSink(eng, rt, 1)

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

	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-shared", candidate),
	}); err != nil {
		t.Fatal(err)
	}
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-neighbor", neighbor),
	}); err != nil {
		t.Fatal(err)
	}
	var cursorBefore int64
	for range 2 {
		select {
		case ev := <-sub1.Events():
			cursorBefore = ev.Seq
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for initial live events")
		}
	}

	targets := []domain.SecretToolCallAddress{
		{StreamID: "root", TurnID: "t1", ToolCallID: "tc-shared"},
	}
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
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
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", Kind: domain.StreamEventKindSession, SecretUncertainTargets: targets,
	}); err != nil {
		t.Fatal(err)
	}
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw("tc-new", "new-turn-ok"),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev, ok := <-subFresh.Events():
		if !ok || !strings.Contains(string(ev.PayloadJSON), "new-turn-ok") {
			t.Fatalf("new turn live event = (%+v, %v), want new-turn-ok", ev, ok)
		}
	case reason := <-subFresh.Resync():
		t.Fatalf("duplicate uncertain target mark triggered redundant resync %q", reason)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for new turn live event")
	}
}

type stubPreloadDriverSession struct {
	nativeID string
}

func (*stubPreloadDriverSession) PID() int                       { return 0 }
func (*stubPreloadDriverSession) PGID() int                      { return 0 }
func (s *stubPreloadDriverSession) NativeSessionID() string      { return s.nativeID }
func (*stubPreloadDriverSession) StopTurn(context.Context) error { return nil }
func (*stubPreloadDriverSession) Close(context.Context) error    { return nil }
func (*stubPreloadDriverSession) SendInput(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (*stubPreloadDriverSession) Steer(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (*stubPreloadDriverSession) RespondDialog(context.Context, string, []byte, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

type stubPreloadDriver struct {
	name    string
	onStart func(domain.LaunchSpec)
}

func (d *stubPreloadDriver) Name() string { return d.name }
func (d *stubPreloadDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{Harness: d.name, SupportsNativeResume: true}, nil
}
func (d *stubPreloadDriver) Start(_ context.Context, spec domain.LaunchSpec, _ func(domain.RuntimeLease) error, _ domain.DriverEventSink) (domain.DriverSession, error) {
	if d.onStart != nil {
		d.onStart(spec)
	}
	return &stubPreloadDriverSession{nativeID: spec.NativeSessionID}, nil
}

type priorHistoryAwareDriver struct {
	*stubPreloadDriver
}

func (*priorHistoryAwareDriver) NeedsPriorRootToolCallHistory() bool { return true }

func TestLaunchPreloadsPriorRootToolCallHistoryOnlyForOptInDriverOnResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "engine-preload-scope.sqlite")

	st, err := store.Open(ctx, dbPath, store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	var (
		agySpec   domain.LaunchSpec
		otherSpec domain.LaunchSpec
	)
	agyDrv := &priorHistoryAwareDriver{
		stubPreloadDriver: &stubPreloadDriver{
			name:    "agy",
			onStart: func(spec domain.LaunchSpec) { agySpec = spec },
		},
	}
	otherDrv := &stubPreloadDriver{
		name:    "codex",
		onStart: func(spec domain.LaunchSpec) { otherSpec = spec },
	}

	eng, err := New(Config{
		Store:   st,
		Drivers: map[string]domain.HarnessDriver{"agy": agyDrv, "codex": otherDrv},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	seedSession := func(id, harness, nativeID string) domain.Session {
		if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: id, Title: id, Harness: harness,
		}); err != nil {
			t.Fatal(err)
		}
		sess, _, err := st.RecordOpenedNativeSession(ctx, id, domain.SessionStatusIdle, nativeID)
		if err != nil {
			t.Fatal(err)
		}
		rawTC, _ := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-1", Name: "run_command", Status: domain.ToolCallStatusCompleted,
		})
		if _, err := st.AppendEvents(ctx, id, []domain.NewStreamEvent{{
			StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: rawTC,
		}}); err != nil {
			t.Fatal(err)
		}
		return sess
	}

	agySess := seedSession("sess-agy-preload", "agy", "native-agy-1")
	otherSess := seedSession("sess-other-preload", "codex", "native-codex-1")

	if _, _, err := eng.ensureDriverSession(ctx, eng.getOrCreateRuntime(agySess.ID), agySess, 0, ""); err != nil {
		t.Fatalf("ensureDriverSession agy: %v", err)
	}
	if _, _, err := eng.ensureDriverSession(ctx, eng.getOrCreateRuntime(otherSess.ID), otherSess, 0, ""); err != nil {
		t.Fatalf("ensureDriverSession other: %v", err)
	}

	if len(agySpec.PriorToolCallTurns["tc-1"]) != 1 || agySpec.PriorToolCallTurns["tc-1"][0] != "t1" {
		t.Fatalf("opt-in driver did not receive PriorToolCallTurns on resume: %+v", agySpec.PriorToolCallTurns)
	}
	if len(otherSpec.PriorToolCallTurns) != 0 || len(otherSpec.PriorSecretToolCallIDs) != 0 {
		t.Fatalf("non-opt-in driver unexpectedly received prior tool history: %+v", otherSpec.PriorToolCallTurns)
	}
}
