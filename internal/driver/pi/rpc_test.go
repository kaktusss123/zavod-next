package pi

import (
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestRPCObserverExpiryDeletesOnlyOwnEntry(t *testing.T) {
	c := &rpcClient{
		pending:     make(map[string]chan rpcReply),
		observers:   make(map[string]*rpcObserver),
		lateTimeout: 30 * time.Millisecond,
	}
	defer c.close()

	turn1 := &activeTurn{id: "turn-1"}
	turn2 := &activeTurn{id: "turn-2"}
	turn3 := &activeTurn{id: "turn-3"}

	var gotReply rpcReply
	var gotDetached bool
	c.mu.Lock()
	c.observers["1"] = &rpcObserver{turn: turn1, fn: func(rpcReply, bool) {}}
	c.observers["2"] = &rpcObserver{turn: turn2, fn: func(rpcReply, bool) {}}
	c.observers["3"] = &rpcObserver{turn: turn3, fn: func(reply rpcReply, detached bool) {
		gotReply = reply
		gotDetached = detached
	}}
	c.mu.Unlock()

	c.onTurnEnded(turn1)

	c.mu.Lock()
	obs1 := c.observers["1"]
	obs2 := c.observers["2"]
	if obs1 == nil || obs1.timer == nil || obs1.turn != nil || !obs1.ended {
		c.mu.Unlock()
		t.Fatalf("ended orphaned observer = %+v, want armed timer and nil turn", obs1)
	}
	if obs2 == nil || obs2.timer != nil || obs2.turn != turn2 || obs2.ended {
		c.mu.Unlock()
		t.Fatalf("active observer = %+v, want unarmed timer and turn2", obs2)
	}
	c.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		_, exists := c.observers["1"]
		c.mu.Unlock()
		if !exists {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	c.mu.Lock()
	if _, exists := c.observers["1"]; exists {
		c.mu.Unlock()
		t.Fatal("expired observer 1 was not removed")
	}
	if c.observers["2"] == nil || c.observers["3"] == nil {
		c.mu.Unlock()
		t.Fatalf("unrelated observers were affected: %v", c.observers)
	}
	c.lateTimeout = time.Minute
	c.mu.Unlock()

	// Arm observer 3 with a long timeout, then deliver a late reply and verify
	// the timer is stopped and the observer is invoked as detached.
	c.onTurnEnded(turn3)
	c.mu.Lock()
	obs3 := c.observers["3"]
	if obs3 == nil || obs3.timer == nil {
		c.mu.Unlock()
		t.Fatalf("observer 3 = %+v, want armed timer", obs3)
	}
	c.mu.Unlock()

	if err := c.receive([]byte(`{"id":"3","type":"response","command":"prompt","success":true}`)); err != nil {
		t.Fatalf("receive late reply: %v", err)
	}
	if !gotDetached || gotReply.Command != "prompt" || gotReply.Success == nil || !*gotReply.Success {
		t.Fatalf("late reply callback = (%+v, detached=%v)", gotReply, gotDetached)
	}
	c.mu.Lock()
	if obs3.timer != nil {
		c.mu.Unlock()
		t.Fatal("receive did not clear observer 3 timer")
	}
	if _, exists := c.observers["3"]; exists {
		c.mu.Unlock()
		t.Fatal("receive did not remove observer 3")
	}
	c.mu.Unlock()

	// Arm observer 2 and verify close() stops its timer and clears all entries immediately.
	c.onTurnEnded(turn2)
	c.close()
	c.mu.Lock()
	if len(c.observers) != 0 || obs2.timer != nil {
		c.mu.Unlock()
		t.Fatalf("after close: observers=%d obs2.timer=%v", len(c.observers), obs2.timer)
	}
	c.mu.Unlock()
}

func TestFinishedTurnReleasesAccumulatedData(t *testing.T) {
	s := newSession(Config{}.withDefaults(), domain.LaunchSpec{}, nil)
	s.rpc = &rpcClient{
		pending:     make(map[string]chan rpcReply),
		observers:   make(map[string]*rpcObserver),
		lateTimeout: time.Minute,
	}
	defer s.rpc.close()

	turn := &activeTurn{
		id:      "turn-release",
		started: true,
		writes:  map[*turnWrite]struct{}{{cancel: func() {}}: {}},
		steers:  []*steerAttempt{newSteerAttempt("turn-release", "att-steer", func() {})},
		usage:   &domain.TokenUsage{TotalTokens: 42},
		result:  turnResult{stopReason: "stop", message: "retained result"},
		attempt: turnResult{stopReason: "error", message: "retained attempt"},
		message: messageState{finished: map[int]bool{0: true}},
		tools: map[string]domain.ToolCallEventPayload{
			"call-1": {ToolCallID: "call-1", RawArguments: "large-args", Output: "large-output"},
		},
	}
	s.mu.Lock()
	s.turn = turn
	s.mu.Unlock()

	s.rpc.mu.Lock()
	s.rpc.observers["1"] = &rpcObserver{turn: turn, fn: func(rpcReply, bool) {}}
	s.rpc.mu.Unlock()

	s.finishTurn(turn, turnResult{})

	if turn.usage != nil || turn.tools != nil || turn.message.finished != nil ||
		turn.result != (turnResult{}) || turn.attempt != (turnResult{}) ||
		turn.writes != nil || turn.steers != nil {
		t.Fatalf("finished turn retained accumulated data: %+v", turn)
	}

	s.rpc.mu.Lock()
	obs := s.rpc.observers["1"]
	if obs == nil || obs.turn != nil || !obs.ended || obs.timer == nil {
		s.rpc.mu.Unlock()
		t.Fatalf("orphaned observer after finishTurn = %+v", obs)
	}
	s.rpc.mu.Unlock()
}
