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

	st, err := store.OpenSeeded(ctx, dbPath, store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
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
