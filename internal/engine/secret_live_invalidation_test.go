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
