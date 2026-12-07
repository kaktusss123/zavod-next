package pi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type blockingTerminalSink struct {
	*testSink
	mu           sync.Mutex
	armed        bool
	terminalHit  chan struct{}
	releaseTerm  chan struct{}
	terminalOnce sync.Once
	releaseOnce  sync.Once
}

func newBlockingTerminalSink() *blockingTerminalSink {
	return &blockingTerminalSink{
		testSink:    newTestSink(),
		terminalHit: make(chan struct{}),
		releaseTerm: make(chan struct{}),
	}
}

func (b *blockingTerminalSink) arm() {
	b.mu.Lock()
	b.armed = true
	b.mu.Unlock()
}

func (b *blockingTerminalSink) release() {
	b.releaseOnce.Do(func() { close(b.releaseTerm) })
}

func (b *blockingTerminalSink) OnEvent(ctx context.Context, ev domain.NewStreamEvent) error {
	if ev.Kind == domain.StreamEventKindTurn {
		var p domain.TurnEventPayload
		if json.Unmarshal(ev.PayloadJSON, &p) == nil && p.DeliveryEvidence == "" && p.Status == domain.TurnStatusCompleted {
			b.mu.Lock()
			armed := b.armed
			b.mu.Unlock()
			if armed {
				b.terminalOnce.Do(func() { close(b.terminalHit) })
				<-b.releaseTerm
			}
		}
	}
	return b.testSink.OnEvent(ctx, ev)
}

func TestBeginTurnFinishClosesSteerAcceptanceAtomically(t *testing.T) {
	for _, tc := range []struct {
		name           string
		promptText     string
		sendRejectPeer bool
	}{
		{name: "without-steer", promptText: "ordinary"},
		{name: "after-rejected-steer", promptText: "hold", sendRejectPeer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, trace := fakeConfig(t, "")
			sink := newBlockingTerminalSink()
			t.Cleanup(sink.release)
			sink.arm()
			s := startSession(t, New(cfg), launchSpec(t), sink)

			if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-close", Text: tc.promptText}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
				t.Fatalf("send: %+v", got)
			}
			_ = waitTurnStarted(t, sink.testSink, "t-close")
			if tc.sendRejectPeer {
				rej := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-close", Text: "reject-steer-and-finish"}, domain.DeliveryGuard{DeliveryAttemptID: "att-rej"})
				if rej.State != domain.DeliveryStateNotSent || rej.ErrorCode != "pi_command_rejected" {
					t.Fatalf("expected rejected steer, got %+v", rej)
				}
			}

			select {
			case <-sink.terminalHit:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for terminal emission")
			}

			// While beginTurnFinish is emitting the terminal event outside s.mu,
			// steer acceptance must already be closed so no late steer can bypass get_state.
			late := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-close", Text: "late-race"}, domain.DeliveryGuard{DeliveryAttemptID: "att-late"})
			sink.release()
			if late.State != domain.DeliveryStateNotSent || !errors.Is(late.Err, domain.ErrConflict) {
				t.Fatalf("expected late steer rejected while finishing, got %+v", late)
			}
			_, terminal := collectTurnUntilTerminal(t, sink.testSink, "t-close")
			if terminal.Status != domain.TurnStatusCompleted {
				t.Fatalf("terminal: %+v", terminal)
			}
			wantSteers := 0
			if tc.sendRejectPeer {
				wantSteers = 1
			}
			if got := countCommands(readTrace(t, trace), "steer"); got != wantSteers {
				t.Fatalf("steer commands written = %d, want %d", got, wantSteers)
			}
			assertNeedsRestart(t, s, false)
		})
	}
}

func TestSettleTurnDoesNotTrustGetStateAfterUnresolvedSteer(t *testing.T) {
	t.Run("pending-timeout-skips-get-state", func(t *testing.T) {
		cfg, trace := fakeConfig(t, "")
		cfg.InterruptTimeout = 60 * time.Millisecond
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-pend", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		_ = waitTurnStarted(t, sink, "t-pend")

		steerDone := make(chan domain.DeliveryOutcome, 1)
		go func() {
			steerDone <- s.Steer(t.Context(), domain.TurnInput{TurnID: "t-pend", Text: "hang-steer-settle"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"})
		}()

		evidences, terminal := collectTurnUntilTerminal(t, sink, "t-pend")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}
		var gotUncertain bool
		for _, ev := range evidences {
			if ev.DeliveryAttemptID == "att-s" && ev.DeliveryEvidence == domain.DeliveryEvidenceUncertain && ev.ErrorCode == errCodeSteerUncertain {
				gotUncertain = true
			}
			if ev.DeliveryEvidence == domain.DeliveryEvidenceLeftPending {
				t.Fatalf("unexpected left_pending for timed-out steer: %+v", ev)
			}
		}
		if !gotUncertain {
			t.Fatalf("expected uncertain evidence for timed-out steer, got %+v", evidences)
		}
		assertNeedsRestart(t, s, true)
		_ = receive(t, steerDone)

		// Even after the late steer reply arrives, settleTurn must not have issued
		// a post-turn get_state or cleared NeedsRestart.
		if got := countCommands(readTrace(t, trace), "get_state"); got != 1 {
			t.Fatalf("get_state count = %d, want 1 (startup only)", got)
		}
		assertNeedsRestart(t, s, true)
	})

	t.Run("uncertain-steer-skips-get-state-even-with-late-ack", func(t *testing.T) {
		cfg, trace := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-unc", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		_ = waitTurnStarted(t, sink, "t-unc")

		steerCtx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
		defer cancel()
		got := s.Steer(steerCtx, domain.TurnInput{TurnID: "t-unc", Text: "settle-before-late-ack"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"})
		if got.State != domain.DeliveryStateUncertain {
			t.Fatalf("expected uncertain steer outcome, got %+v", got)
		}

		evidences, terminal := collectTurnUntilTerminal(t, sink, "t-unc")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}
		var gotUncertain bool
		for _, ev := range evidences {
			if ev.DeliveryAttemptID == "att-s" && ev.DeliveryEvidence == domain.DeliveryEvidenceUncertain && ev.ErrorCode == errCodeSteerUncertain {
				gotUncertain = true
			}
		}
		if !gotUncertain {
			t.Fatalf("expected uncertain evidence, got %+v", evidences)
		}
		assertNeedsRestart(t, s, true)
		if count := countCommands(readTrace(t, trace), "get_state"); count != 1 {
			t.Fatalf("get_state count = %d, want 1 (startup only)", count)
		}
	})
}

func TestLateSteerRejectionAfterUncertainOutcomeEmitsRejectedEvidence(t *testing.T) {
	cfg, _ := fakeConfig(t, "")
	sink := newTestSink()
	s := startSession(t, New(cfg), launchSpec(t), sink)

	if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-rej", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("send: %+v", got)
	}
	_ = waitTurnStarted(t, sink, "t-rej")

	steerCtx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
	defer cancel()
	got := s.Steer(steerCtx, domain.TurnInput{TurnID: "t-rej", Text: "late-reject-settle"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"})
	if got.State != domain.DeliveryStateUncertain {
		t.Fatalf("expected uncertain owner outcome on timed-out steer, got %+v", got)
	}

	evidences, terminal := collectTurnUntilTerminal(t, sink, "t-rej")
	if terminal.Status != domain.TurnStatusCompleted {
		t.Fatalf("terminal: %+v", terminal)
	}
	var gotRejected bool
	for _, ev := range evidences {
		if ev.DeliveryAttemptID == "att-s" && ev.DeliveryEvidence == domain.DeliveryEvidenceRejected && ev.ErrorCode == "pi_command_rejected" {
			gotRejected = true
		}
		if ev.DeliveryAttemptID == "att-s" && (ev.DeliveryEvidence == domain.DeliveryEvidenceUncertain || ev.DeliveryEvidence == domain.DeliveryEvidenceLeftPending) {
			t.Fatalf("unexpected uncertain/left_pending after proven rejection: %+v", ev)
		}
	}
	if !gotRejected {
		t.Fatalf("expected rejected delivery evidence after late RPC rejection, got %+v", evidences)
	}
	assertNeedsRestart(t, s, false)
}

func TestSettlingIgnoresLateEventsAndCancelsDialogNatively(t *testing.T) {
	cfg, trace := fakeConfig(t, "settling-events-and-dialog")
	sink := newTestSink()
	s := startSession(t, New(cfg), launchSpec(t), sink)

	if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-settle", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("send: %+v", got)
	}
	_ = waitTurnStarted(t, sink, "t-settle")

	if got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-settle", Text: "settle-now"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("steer: %+v", got)
	}

	for {
		ev := receive(t, sink.events)
		if ev.Kind == domain.StreamEventKindMessage {
			t.Fatalf("late message during settling revived turn: %s", ev.PayloadJSON)
		}
		if ev.Kind != domain.StreamEventKindTurn {
			continue
		}
		p := decode[domain.TurnEventPayload](t, ev.PayloadJSON)
		if p.DeliveryEvidence != "" {
			continue
		}
		if p.Status == domain.TurnStatusStarted {
			t.Fatalf("late agent_start during settling revived turn: %+v", p)
		}
		if p.Status == domain.TurnStatusCompleted {
			break
		}
	}

	select {
	case dlg := <-sink.dialogs:
		t.Fatalf("dialog arriving during settling must not be opened on sink: %+v", dlg)
	default:
	}

	awaitTrace(t, trace, func(row fakeTrace) bool {
		return row.Request.Type == "extension_ui_response" && row.Request.ID == "settling-dlg" && row.Request.Cancelled
	})
	assertNeedsRestart(t, s, false)
}

func TestSynchronousCommandRejectionEmitsRejectedEvidence(t *testing.T) {
	t.Run("prompt", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-prompt-rej", Text: "reject"}, domain.DeliveryGuard{
			DeliveryAttemptID: "att-p-rej",
		})
		if got.State != domain.DeliveryStateNotSent || got.ErrorCode != "pi_command_rejected" {
			t.Fatalf("expected NotSent pi_command_rejected, got %+v", got)
		}

		// Issue a follow-up prompt so stdout drains past the rejected reply deterministically.
		next := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-after-rej", Text: "ordinary"}, domain.DeliveryGuard{})
		if next.State != domain.DeliveryStateDelivered {
			t.Fatalf("follow-up prompt: %+v", next)
		}

		var rejected []domain.TurnEventPayload
		for {
			ev := receive(t, sink.events)
			if ev.Kind != domain.StreamEventKindTurn {
				continue
			}
			p := decode[domain.TurnEventPayload](t, ev.PayloadJSON)
			if ev.TurnID == "t-prompt-rej" && p.DeliveryEvidence != "" {
				if strings.Contains(string(ev.PayloadJSON), "prompt rejected") {
					t.Fatalf("rejected evidence leaked RPC text: %s", ev.PayloadJSON)
				}
				rejected = append(rejected, p)
				continue
			}
			if ev.TurnID == "t-after-rej" && p.DeliveryEvidence == "" && p.Status == domain.TurnStatusCompleted {
				break
			}
		}
		if len(rejected) != 1 ||
			rejected[0].DeliveryAttemptID != "att-p-rej" ||
			rejected[0].DeliveryEvidence != domain.DeliveryEvidenceRejected ||
			rejected[0].ErrorCode != "pi_command_rejected" ||
			rejected[0].ErrorMessage != "" {
			t.Fatalf("expected single rejected evidence for att-p-rej, got %+v", rejected)
		}
		assertNeedsRestart(t, s, false)
	})

	t.Run("steer", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-steer-rej", Text: "hold"}, domain.DeliveryGuard{
			DeliveryAttemptID: "att-p",
		}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		_ = waitTurnStarted(t, sink, "t-steer-rej")

		got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-steer-rej", Text: "reject-steer-and-finish"}, domain.DeliveryGuard{
			DeliveryAttemptID: "att-s-rej",
		})
		if got.State != domain.DeliveryStateNotSent || got.ErrorCode != "pi_command_rejected" {
			t.Fatalf("expected NotSent pi_command_rejected, got %+v", got)
		}

		evidences, terminal := collectTurnUntilTerminal(t, sink, "t-steer-rej")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}
		var rejected []domain.TurnEventPayload
		for _, ev := range evidences {
			if ev.DeliveryAttemptID != "att-s-rej" {
				continue
			}
			if strings.Contains(ev.ErrorMessage, "steer rejected") {
				t.Fatalf("rejected evidence leaked RPC text: %+v", ev)
			}
			rejected = append(rejected, ev)
		}
		if len(rejected) != 1 ||
			rejected[0].DeliveryEvidence != domain.DeliveryEvidenceRejected ||
			rejected[0].ErrorCode != "pi_command_rejected" ||
			rejected[0].ErrorMessage != "" {
			t.Fatalf("expected single rejected evidence for att-s-rej, got %+v (all=%+v)", rejected, evidences)
		}
		assertNeedsRestart(t, s, false)
	})
}
