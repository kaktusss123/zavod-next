package pi

import (
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestRPCCallLateExpiryAndSingleDelivery(t *testing.T) {
	c := &rpcClient{
		calls:       make(map[string]*rpcCall),
		lateTimeout: 30 * time.Millisecond,
	}
	defer c.close()

	turn1 := &rpcTurn{}
	turn2 := &rpcTurn{}
	// Turn ends before the call is registered.
	c.onTurnEnded(turn1)

	var delivered int
	var gotReply rpcReply
	var gotDetached bool
	c.mu.Lock()
	c.calls["1"] = &rpcCall{reply: make(chan rpcReply, 1), turn: turn1, onReply: func(rpcReply, bool) {}}
	c.calls["2"] = &rpcCall{reply: make(chan rpcReply, 1), turn: turn2, onReply: func(reply rpcReply, detached bool) {
		delivered++
		gotReply = reply
		gotDetached = detached
	}}
	// Detach call 1 after turn1 already ended; expiry must arm and reap only call 1.
	c.detachWaiterLocked("1", false)
	c.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		_, exists := c.calls["1"]
		c.mu.Unlock()
		if !exists {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	c.mu.Lock()
	_, exists1 := c.calls["1"]
	_, exists2 := c.calls["2"]
	c.detachWaiterLocked("2", false)
	c.mu.Unlock()
	if exists1 || !exists2 {
		t.Fatalf("after expiry: call1=%v call2=%v, want false, true", exists1, exists2)
	}

	frame := []byte(`{"id":"2","type":"response","command":"prompt","success":true}`)
	if err := c.receive(frame); err != nil {
		t.Fatalf("receive late reply: %v", err)
	}
	if err := c.receive(frame); err != nil {
		t.Fatalf("receive duplicate reply: %v", err)
	}
	if delivered != 1 || !gotDetached || gotReply.Command != "prompt" || gotReply.Success == nil || !*gotReply.Success {
		t.Fatalf("late reply = (delivered=%d, detached=%v, reply=%+v)", delivered, gotDetached, gotReply)
	}
	c.mu.Lock()
	remaining := len(c.calls)
	c.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("remaining calls after reply = %d, want 0", remaining)
	}
}

func TestHandlePromptReplyRejectionUsesTurnRefStarted(t *testing.T) {
	failed := false
	reply := rpcReply{Command: "prompt", Success: &failed, Error: "busy"}

	t.Run("unstarted turn cleared before reply callback", func(t *testing.T) {
		sink := newTestSink()
		s := newSession(Config{}, domain.LaunchSpec{}, sink)
		defer s.closeCancel()

		turnRef := &rpcTurn{}
		// s.turn is nil, matching SendInput clearing it on not_sent before
		// the reader goroutine enters handlePromptReply.
		s.handlePromptReply(turnRef, "turn-unstarted", "att-unstarted", reply, false)

		select {
		case ev := <-sink.events:
			got := decode[domain.TurnEventPayload](t, ev.PayloadJSON)
			if ev.TurnID != "turn-unstarted" ||
				got.DeliveryAttemptID != "att-unstarted" ||
				got.DeliveryEvidence != domain.DeliveryEvidenceRejected ||
				got.ErrorCode != "pi_command_rejected" ||
				got.ErrorMessage != "" {
				t.Fatalf("unexpected rejected evidence: %q %+v", ev.TurnID, got)
			}
		default:
			t.Fatal("expected rejected delivery evidence after s.turn was cleared")
		}
		select {
		case ev := <-sink.events:
			t.Fatalf("unexpected extra event: %+v", ev)
		default:
		}
	})

	t.Run("started turn suppresses contradictory rejection", func(t *testing.T) {
		sink := newTestSink()
		s := newSession(Config{}, domain.LaunchSpec{}, sink)
		defer s.closeCancel()

		turnRef := &rpcTurn{started: true}
		s.handlePromptReply(turnRef, "turn-started", "att-started", reply, false)

		select {
		case ev := <-sink.events:
			t.Fatalf("expected no rejection evidence for started turn, got %+v", ev)
		default:
		}
	})
}
