package pi

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func collectTurnUntilTerminal(t *testing.T, sink *testSink, turnID string) (evidences []domain.TurnEventPayload, terminal domain.TurnEventPayload) {
	t.Helper()
	for {
		ev := receive(t, sink.events)
		if ev.Kind != domain.StreamEventKindTurn {
			continue
		}
		if ev.TurnID != turnID {
			t.Fatalf("unexpected turnID %q, want %q", ev.TurnID, turnID)
		}
		payload := decode[domain.TurnEventPayload](t, ev.PayloadJSON)
		if payload.DeliveryEvidence != "" {
			evidences = append(evidences, payload)
			continue
		}
		switch payload.Status {
		case domain.TurnStatusCompleted, domain.TurnStatusInterrupted, domain.TurnStatusFailed, domain.TurnStatusUncertain:
			return evidences, payload
		}
	}
}

func waitTurnStarted(t *testing.T, sink *testSink, turnID string) []domain.TurnEventPayload {
	t.Helper()
	var evidences []domain.TurnEventPayload
	for {
		ev := receive(t, sink.events)
		if ev.Kind != domain.StreamEventKindTurn {
			continue
		}
		payload := decode[domain.TurnEventPayload](t, ev.PayloadJSON)
		if payload.DeliveryEvidence != "" {
			evidences = append(evidences, payload)
			continue
		}
		if ev.TurnID == turnID && payload.Status == domain.TurnStatusStarted {
			return evidences
		}
	}
}

func assertNeedsRestart(t *testing.T, s domain.DriverSession, want bool) {
	t.Helper()
	piSess, ok := s.(*Session)
	if !ok {
		t.Fatalf("expected *Session, got %T", s)
	}
	if got := piSess.NeedsRestart(); got != want {
		t.Fatalf("NeedsRestart() = %v, want %v", got, want)
	}
}

func TestParsePendingMessageCountValidation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		raw     string
		want    int
		wantErr bool
	}{
		{name: "zero", raw: `{"pendingMessageCount":0}`, want: 0},
		{name: "positive", raw: `{"pendingMessageCount":2}`, want: 2},
		{name: "missing", raw: `{"sessionFile":"a.jsonl"}`, wantErr: true},
		{name: "null", raw: `{"pendingMessageCount":null}`, wantErr: true},
		{name: "negative", raw: `{"pendingMessageCount":-1}`, wantErr: true},
		{name: "float", raw: `{"pendingMessageCount":1.5}`, wantErr: true},
		{name: "string", raw: `{"pendingMessageCount":"0"}`, wantErr: true},
		{name: "bool", raw: `{"pendingMessageCount":false}`, wantErr: true},
		{name: "invalid-json", raw: `{`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parsePendingMessageCount(json.RawMessage(tc.raw))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %s, got count=%d", tc.raw, got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got (%d, %v), want (%d, nil)", got, err, tc.want)
			}
		})
	}
}

func TestSteerCleanSettleAcknowledgesAndReusesProcess(t *testing.T) {
	cfg, trace := fakeConfig(t, "")
	sink := newTestSink()
	s := startSession(t, New(cfg), launchSpec(t), sink)

	got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t1", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p1"})
	if got.State != domain.DeliveryStateDelivered {
		t.Fatalf("send: %+v", got)
	}
	earlyEv := waitTurnStarted(t, sink, "t1")

	got = s.Steer(t.Context(), domain.TurnInput{TurnID: "t1", Text: "settle-now"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s1"})
	if got.State != domain.DeliveryStateDelivered {
		t.Fatalf("steer: %+v", got)
	}
	lateEv, terminal := collectTurnUntilTerminal(t, sink, "t1")
	if terminal.Status != domain.TurnStatusCompleted {
		t.Fatalf("unexpected terminal: %+v", terminal)
	}
	allEv := make([]domain.TurnEventPayload, 0, len(earlyEv)+len(lateEv))
	allEv = append(allEv, earlyEv...)
	allEv = append(allEv, lateEv...)
	var ackPrompt, ackSteer bool
	for _, ev := range allEv {
		switch {
		case ev.DeliveryAttemptID == "att-p1" && ev.DeliveryEvidence == domain.DeliveryEvidenceAcknowledged:
			ackPrompt = true
		case ev.DeliveryAttemptID == "att-s1" && ev.DeliveryEvidence == domain.DeliveryEvidenceAcknowledged:
			ackSteer = true
		default:
			t.Fatalf("unexpected delivery evidence on clean settle: %+v", ev)
		}
	}
	if !ackPrompt || !ackSteer {
		t.Fatalf("missing acknowledgements: prompt=%v steer=%v", ackPrompt, ackSteer)
	}
	assertNeedsRestart(t, s, false)
	if count := countCommands(readTrace(t, trace), "get_state"); count < 2 {
		t.Fatalf("expected post-steer get_state check, got %d get_state calls", count)
	}

	// Clean process must remain reusable for the next prompt.
	got = s.SendInput(t.Context(), domain.TurnInput{TurnID: "t2", Text: "ordinary"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p2"})
	if got.State != domain.DeliveryStateDelivered {
		t.Fatalf("second prompt on clean process: %+v", got)
	}
	_, term2 := collectTurnUntilTerminal(t, sink, "t2")
	if term2.Status != domain.TurnStatusCompleted {
		t.Fatalf("second turn terminal: %+v", term2)
	}
}

func TestSteerDelayedSettleWaitsForAgentSettled(t *testing.T) {
	cfg, _ := fakeConfig(t, "")
	sink := newTestSink()
	s := startSession(t, New(cfg), launchSpec(t), sink)

	if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-delay", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("send: %+v", got)
	}
	_ = waitTurnStarted(t, sink, "t-delay")
	if got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-delay", Text: "delayed-settle"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("steer: %+v", got)
	}
	_, terminal := collectTurnUntilTerminal(t, sink, "t-delay")
	if terminal.Status != domain.TurnStatusCompleted {
		t.Fatalf("terminal: %+v", terminal)
	}
	assertNeedsRestart(t, s, false)
}

func TestSteerLeftPendingIsolatesProcessAndRejectsReuse(t *testing.T) {
	cfg, trace := fakeConfig(t, "pending-1")
	sink := newTestSink()
	s := startSession(t, New(cfg), launchSpec(t), sink)

	if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-left", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("send: %+v", got)
	}
	_ = waitTurnStarted(t, sink, "t-left")
	if got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-left", Text: "settle-now"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("steer: %+v", got)
	}
	evidences, terminal := collectTurnUntilTerminal(t, sink, "t-left")
	if terminal.Status != domain.TurnStatusCompleted {
		t.Fatalf("main turn result lost: %+v", terminal)
	}
	var gotAck, gotLeft bool
	for _, ev := range evidences {
		if ev.DeliveryAttemptID == "att-s" && ev.DeliveryEvidence == domain.DeliveryEvidenceAcknowledged {
			gotAck = true
		}
		if ev.DeliveryAttemptID == "att-s" && ev.DeliveryEvidence == domain.DeliveryEvidenceLeftPending && ev.ErrorCode == errCodeSteerLeftPending {
			gotLeft = true
		}
	}
	if !gotAck || !gotLeft {
		t.Fatalf("expected ack and left_pending for att-s, got %+v", evidences)
	}
	assertNeedsRestart(t, s, true)

	// Subsequent SendInput must be rejected before writing to Pi.
	reused := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-next", Text: "must not reach pi"}, domain.DeliveryGuard{DeliveryAttemptID: "att-next"})
	if reused.State != domain.DeliveryStateNotSent || reused.ErrorCode != "process_restart_required" || !errors.Is(reused.Err, domain.ErrConflict) {
		t.Fatalf("expected process_restart_required rejection, got %+v", reused)
	}
	if prompts := countCommands(readTrace(t, trace), "prompt"); prompts != 1 {
		t.Fatalf("tainted process received %d prompts, want 1", prompts)
	}
}

func TestSteerMissingInvalidOrFailedGetStateMarksUncertain(t *testing.T) {
	for _, behavior := range []string{"missing-pending", "invalid-pending", "reject-state-after-open"} {
		t.Run(behavior, func(t *testing.T) {
			cfg, trace := fakeConfig(t, behavior)
			sink := newTestSink()
			s := startSession(t, New(cfg), launchSpec(t), sink)

			if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-unk", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
				t.Fatalf("send: %+v", got)
			}
			_ = waitTurnStarted(t, sink, "t-unk")
			if got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-unk", Text: "settle-now"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"}); got.State != domain.DeliveryStateDelivered {
				t.Fatalf("steer: %+v", got)
			}
			evidences, terminal := collectTurnUntilTerminal(t, sink, "t-unk")
			if terminal.Status != domain.TurnStatusCompleted {
				t.Fatalf("terminal: %+v", terminal)
			}
			var gotUncertain bool
			for _, ev := range evidences {
				if ev.DeliveryAttemptID == "att-s" && ev.DeliveryEvidence == domain.DeliveryEvidenceUncertain && ev.ErrorCode == errCodeSteerUncertain {
					gotUncertain = true
				}
				if ev.DeliveryEvidence == domain.DeliveryEvidenceLeftPending {
					t.Fatalf("unexpected left_pending when count is unknown: %+v", ev)
				}
			}
			if !gotUncertain {
				t.Fatalf("expected uncertain evidence, got %+v", evidences)
			}
			assertNeedsRestart(t, s, true)
			reused := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-next", Text: "blocked"}, domain.DeliveryGuard{})
			if reused.State != domain.DeliveryStateNotSent || !errors.Is(reused.Err, domain.ErrConflict) || countCommands(readTrace(t, trace), "prompt") != 1 {
				t.Fatalf("expected reuse refusal, got %+v", reused)
			}
		})
	}
}

func TestMultipleIdenticalSteersEmitUncertainWithoutFalseAttribution(t *testing.T) {
	cfg, _ := fakeConfig(t, "two-identical-steers-pending")
	sink := newTestSink()
	s := startSession(t, New(cfg), launchSpec(t), sink)

	if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-multi", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("send: %+v", got)
	}
	_ = waitTurnStarted(t, sink, "t-multi")
	for _, attID := range []string{"att-s1", "att-s2"} {
		if got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-multi", Text: "same"}, domain.DeliveryGuard{DeliveryAttemptID: attID}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("steer %s: %+v", attID, got)
		}
	}
	evidences, terminal := collectTurnUntilTerminal(t, sink, "t-multi")
	if terminal.Status != domain.TurnStatusCompleted {
		t.Fatalf("terminal: %+v", terminal)
	}
	uncertain := make(map[string]bool)
	for _, ev := range evidences {
		if ev.DeliveryEvidence == domain.DeliveryEvidenceLeftPending {
			t.Fatalf("must not attribute left_pending among multiple steers: %+v", ev)
		}
		if ev.DeliveryEvidence == domain.DeliveryEvidenceUncertain && ev.ErrorCode == errCodeSteerUncertain {
			uncertain[ev.DeliveryAttemptID] = true
		}
	}
	if !uncertain["att-s1"] || !uncertain["att-s2"] {
		t.Fatalf("expected uncertain for both identical steers, got %+v (all=%+v)", uncertain, evidences)
	}
	assertNeedsRestart(t, s, true)
}

func TestLegacyAgentEndProtocolWithAndWithoutPendingCount(t *testing.T) {
	t.Run("clean", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-leg", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		_ = waitTurnStarted(t, sink, "t-leg")
		if got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-leg", Text: "legacy-settle"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("steer: %+v", got)
		}
		_, terminal := collectTurnUntilTerminal(t, sink, "t-leg")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}
		assertNeedsRestart(t, s, false)
	})

	t.Run("missing-count", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "legacy-missing-pending")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-leg2", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		_ = waitTurnStarted(t, sink, "t-leg2")
		if got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-leg2", Text: "legacy-settle"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("steer: %+v", got)
		}
		evidences, terminal := collectTurnUntilTerminal(t, sink, "t-leg2")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}
		var gotUncertain bool
		for _, ev := range evidences {
			if ev.DeliveryAttemptID == "att-s" && ev.DeliveryEvidence == domain.DeliveryEvidenceUncertain {
				gotUncertain = true
			}
		}
		if !gotUncertain {
			t.Fatalf("expected uncertain on legacy missing pendingMessageCount, got %+v", evidences)
		}
		assertNeedsRestart(t, s, true)
	})
}

func TestSteerReplyAfterAgentSettledOrder(t *testing.T) {
	cfg, _ := fakeConfig(t, "settled-before-steer-reply")
	sink := newTestSink()
	s := startSession(t, New(cfg), launchSpec(t), sink)

	if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-ord", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("send: %+v", got)
	}
	_ = waitTurnStarted(t, sink, "t-ord")
	if got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-ord", Text: "settle-before-reply"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("steer: %+v", got)
	}
	evidences, terminal := collectTurnUntilTerminal(t, sink, "t-ord")
	if terminal.Status != domain.TurnStatusCompleted {
		t.Fatalf("terminal: %+v", terminal)
	}
	ackIdx, leftIdx := -1, -1
	for i, ev := range evidences {
		if ev.DeliveryAttemptID == "att-s" && ev.DeliveryEvidence == domain.DeliveryEvidenceAcknowledged {
			ackIdx = i
		}
		if ev.DeliveryAttemptID == "att-s" && ev.DeliveryEvidence == domain.DeliveryEvidenceLeftPending {
			leftIdx = i
		}
	}
	if ackIdx < 0 || leftIdx < 0 || ackIdx >= leftIdx {
		t.Fatalf("expected acknowledged before left_pending, got %+v", evidences)
	}
	assertNeedsRestart(t, s, true)
}

func TestLateSteerReplyAfterCallerCancelEmitsAcknowledged(t *testing.T) {
	cfg, _ := fakeConfig(t, "pending-1")
	sink := newTestSink()
	s := startSession(t, New(cfg), launchSpec(t), sink)

	if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-late", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("send: %+v", got)
	}
	_ = waitTurnStarted(t, sink, "t-late")

	steerCtx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
	defer cancel()
	got := s.Steer(steerCtx, domain.TurnInput{TurnID: "t-late", Text: "late-reply-settle"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"})
	if got.State != domain.DeliveryStateUncertain {
		t.Fatalf("expected uncertain deliveryState on timed-out steer, got %+v", got)
	}

	evidences, terminal := collectTurnUntilTerminal(t, sink, "t-late")
	if terminal.Status != domain.TurnStatusCompleted {
		t.Fatalf("terminal: %+v", terminal)
	}
	var gotAck, gotLeft bool
	for _, ev := range evidences {
		if ev.DeliveryAttemptID == "att-s" && ev.DeliveryEvidence == domain.DeliveryEvidenceAcknowledged {
			gotAck = true
		}
		if ev.DeliveryAttemptID == "att-s" && ev.DeliveryEvidence == domain.DeliveryEvidenceLeftPending {
			gotLeft = true
		}
	}
	if !gotAck || !gotLeft {
		t.Fatalf("expected late ack and left_pending, got %+v", evidences)
	}
	assertNeedsRestart(t, s, true)
}

func TestStopExitAndHangDuringSettlement(t *testing.T) {
	t.Run("stop-with-pending", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "pending-1")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-stop", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		_ = waitTurnStarted(t, sink, "t-stop")
		if got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-stop", Text: "normal"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("steer: %+v", got)
		}
		if err := s.StopTurn(t.Context()); err != nil {
			t.Fatalf("StopTurn: %v", err)
		}
		evidences, terminal := collectTurnUntilTerminal(t, sink, "t-stop")
		if terminal.Status != domain.TurnStatusInterrupted {
			t.Fatalf("terminal: %+v", terminal)
		}
		var gotLeft bool
		for _, ev := range evidences {
			if ev.DeliveryAttemptID == "att-s" && ev.DeliveryEvidence == domain.DeliveryEvidenceLeftPending {
				gotLeft = true
			}
		}
		if !gotLeft {
			t.Fatalf("expected left_pending on stop with pending steer, got %+v", evidences)
		}
		assertNeedsRestart(t, s, true)
	})

	t.Run("exit-during-get-state", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "exit-on-get-state")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-exit", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		_ = waitTurnStarted(t, sink, "t-exit")
		if got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-exit", Text: "settle-now"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("steer: %+v", got)
		}
		evidences, terminal := collectTurnUntilTerminal(t, sink, "t-exit")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}
		var gotUncertain bool
		for _, ev := range evidences {
			if ev.DeliveryAttemptID == "att-s" && ev.DeliveryEvidence == domain.DeliveryEvidenceUncertain {
				gotUncertain = true
			}
		}
		if !gotUncertain {
			t.Fatalf("expected uncertain when Pi exited during get_state, got %+v", evidences)
		}
		_ = receive(t, sink.exits)
		assertNeedsRestart(t, s, true)
	})

	t.Run("hang-get-state-close", func(t *testing.T) {
		cfg, trace := fakeConfig(t, "hang-get-state")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-hang", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		_ = waitTurnStarted(t, sink, "t-hang")
		if got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-hang", Text: "settle-now"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("steer: %+v", got)
		}
		awaitTrace(t, trace, func(row fakeTrace) bool {
			return row.Request.Type == "get_state" && countCommands(readTrace(t, trace), "get_state") >= 2
		})

		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := s.Close(closeCtx); err != nil {
			t.Fatalf("Close hung or failed while get_state was blocked: %v", err)
		}
		// Close waits for the process. OnProcessExit also waits for settlement.
		_ = receive(t, sink.exits)
		assertNeedsRestart(t, s, true)
	})
}

type failingEventSink struct {
	*testSink
	failEvidence bool
}

func (f *failingEventSink) OnEvent(ctx context.Context, ev domain.NewStreamEvent) error {
	if f.failEvidence && ev.Kind == domain.StreamEventKindTurn {
		var p domain.TurnEventPayload
		if json.Unmarshal(ev.PayloadJSON, &p) == nil && p.DeliveryEvidence != "" {
			return errors.New("sink rejected evidence")
		}
	}
	return f.testSink.OnEvent(ctx, ev)
}

func TestEvidencePublicationFailureStillIsolatesProcess(t *testing.T) {
	cfg, trace := fakeConfig(t, "pending-1")
	base := newTestSink()
	sink := &failingEventSink{testSink: base, failEvidence: true}
	s := startSession(t, New(cfg), launchSpec(t), sink)

	if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-sink", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("send: %+v", got)
	}
	_ = waitTurnStarted(t, base, "t-sink")
	if got := s.Steer(t.Context(), domain.TurnInput{TurnID: "t-sink", Text: "settle-now"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("steer: %+v", got)
	}
	_, terminal := collectTurnUntilTerminal(t, base, "t-sink")
	if terminal.Status != domain.TurnStatusCompleted {
		t.Fatalf("terminal: %+v", terminal)
	}
	assertNeedsRestart(t, s, true)

	reused := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-next", Text: "blocked"}, domain.DeliveryGuard{})
	if reused.State != domain.DeliveryStateNotSent || !errors.Is(reused.Err, domain.ErrConflict) || countCommands(readTrace(t, trace), "prompt") != 1 {
		t.Fatalf("expected reuse refusal despite sink error, got %+v", reused)
	}
}

func TestSteerEmitsRegisteredOnUserMessageStart(t *testing.T) {
	t.Run("text-and-image-after-primary", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-reg", Text: "hold-with-primary"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		_ = waitTurnStarted(t, sink, "t-reg")

		// Use the same text as the primary prompt to verify primary message_start is never misattributed to steer.
		got := s.Steer(t.Context(), domain.TurnInput{
			TurnID: "t-reg",
			Text:   "hold-with-primary",
			Attachments: []domain.AttachmentRef{{
				Name: "img.png", RelativePath: "uploads/img.png", MimeType: "image/png", SizeBytes: 3, Data: []byte{1, 2, 3},
			}},
		}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"})
		if got.State != domain.DeliveryStateDelivered {
			t.Fatalf("steer: %+v", got)
		}

		var ackIdx, regIdx, msgIdx = -1, -1, -1
		regCount := 0
		for i := 0; ; i++ {
			ev := receive(t, sink.events)
			if ev.Kind == domain.StreamEventKindMessage {
				if msgIdx < 0 {
					msgIdx = i
				}
				continue
			}
			if ev.Kind != domain.StreamEventKindTurn {
				continue
			}
			p := decode[domain.TurnEventPayload](t, ev.PayloadJSON)
			if p.DeliveryAttemptID == "att-s" {
				switch p.DeliveryEvidence {
				case domain.DeliveryEvidenceAcknowledged:
					ackIdx = i
				case domain.DeliveryEvidenceRegistered:
					regCount++
					regIdx = i
				}
			}
			if p.Status == domain.TurnStatusCompleted {
				break
			}
		}
		if regCount != 1 {
			t.Fatalf("registered count = %d, want 1", regCount)
		}
		if ackIdx < 0 || regIdx < 0 || msgIdx < 0 || ackIdx >= regIdx || regIdx >= msgIdx {
			t.Fatalf("expected order acknowledged(%d) < registered(%d) < assistant message(%d)", ackIdx, regIdx, msgIdx)
		}
		assertNeedsRestart(t, s, false)
	})

	t.Run("slash-expansion-rejected-and-identical-fifo", func(t *testing.T) {
		sink := newTestSink()
		s := newSession(Config{}, launchSpec(t), sink)
		t.Cleanup(func() { s.closeCancel() })

		turn := &activeTurn{
			id:              "t-unit",
			primaryUserSeen: true,
			steers: []*steerAttempt{
				{turnID: "t-unit", attemptID: "att-rej", text: "same", writeStarted: true, outcome: steerRejected},
				{turnID: "t-unit", attemptID: "att-1", text: "same", writeStarted: true, outcome: steerAcked},
				{turnID: "t-unit", attemptID: "att-2", text: "same", writeStarted: true, outcome: steerAcked},
			},
		}
		msgSame := json.RawMessage(`{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"same"}]}}`)
		s.onUserMessageStart(turn, msgSame)
		s.onUserMessageStart(turn, msgSame)

		ev1 := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON)
		ev2 := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON)
		if ev1.DeliveryAttemptID != "att-1" || ev1.DeliveryEvidence != domain.DeliveryEvidenceRegistered {
			t.Fatalf("first registered = %+v, want att-1", ev1)
		}
		if ev2.DeliveryAttemptID != "att-2" || ev2.DeliveryEvidence != domain.DeliveryEvidenceRegistered {
			t.Fatalf("second registered = %+v, want att-2", ev2)
		}

		// Single /skill:<name> steer expanded by Pi matches unambiguously.
		slashTurn := &activeTurn{
			id:              "t-slash",
			primaryUserSeen: true,
			steers: []*steerAttempt{
				{turnID: "t-slash", attemptID: "att-skill", text: "/skill:deploy prod", writeStarted: true, outcome: steerAcked},
			},
		}
		expanded := json.RawMessage(`{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"<skill name=\"deploy\">body</skill>\n\nprod"}]}}`)
		s.onUserMessageStart(slashTurn, expanded)
		ev3 := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON)
		if ev3.DeliveryAttemptID != "att-skill" || ev3.DeliveryEvidence != domain.DeliveryEvidenceRegistered {
			t.Fatalf("slash registered = %+v, want att-skill", ev3)
		}
	})

	t.Run("arbitrary_slash_command_never_matches_unrelated_text", func(t *testing.T) {
		sink := newTestSink()
		s := newSession(Config{}, launchSpec(t), sink)
		t.Cleanup(func() { s.closeCancel() })

		turn := &activeTurn{
			id:              "t-list",
			primaryUserSeen: true,
			steers: []*steerAttempt{
				{turnID: "t-list", attemptID: "att-list", text: "/list", imageCount: 0, writeStarted: true, outcome: steerAcked},
			},
		}
		unrelated := json.RawMessage(`{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"unrelated text"}]}}`)
		s.onUserMessageStart(turn, unrelated)

		select {
		case ev := <-sink.events:
			t.Fatalf("unexpected delivery evidence for /list + unrelated text: %+v", ev)
		default:
		}
		if turn.steers[0].registered {
			t.Fatal("/list steer must remain unregistered on unrelated text")
		}
	})

	t.Run("skill_expansion_requires_exact_name_and_isolates_multiple_steers", func(t *testing.T) {
		sink := newTestSink()
		s := newSession(Config{}, launchSpec(t), sink)
		t.Cleanup(func() { s.closeCancel() })

		// Wrong skill name, prefix collision, or unrelated text must not match /skill:deploy.
		mismatchTurn := &activeTurn{
			id:              "t-skill-mismatch",
			primaryUserSeen: true,
			steers: []*steerAttempt{
				{turnID: "t-skill-mismatch", attemptID: "att-deploy", text: "/skill:deploy prod", writeStarted: true, outcome: steerAcked},
			},
		}
		for _, raw := range []string{
			`{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"unrelated text"}]}}`,
			`{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"<skill name=\"other\">body</skill>"}]}}`,
			`{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"<skill name=\"deploy-v2\">body</skill>"}]}}`,
		} {
			s.onUserMessageStart(mismatchTurn, json.RawMessage(raw))
		}
		select {
		case ev := <-sink.events:
			t.Fatalf("unexpected registered evidence on non-matching skill message: %+v", ev)
		default:
		}
		if mismatchTurn.steers[0].registered {
			t.Fatal("deploy steer must remain unregistered on mismatched messages")
		}

		// Multiple pending steers stay isolated: /list stays unregistered while /skill:deploy and exact text match only themselves.
		multiTurn := &activeTurn{
			id:              "t-multi",
			primaryUserSeen: true,
			steers: []*steerAttempt{
				{turnID: "t-multi", attemptID: "att-list", text: "/list", writeStarted: true, outcome: steerAcked},
				{turnID: "t-multi", attemptID: "att-deploy", text: "/skill:deploy prod", writeStarted: true, outcome: steerAcked},
				{turnID: "t-multi", attemptID: "att-plain", text: "plain followup", writeStarted: true, outcome: steerAcked},
			},
		}
		s.onUserMessageStart(multiTurn, json.RawMessage(`{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"<skill name=\"deploy\" location=\"/skills/deploy\">body</skill>\n\nprod"}]}}`))
		evDeploy := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON)
		if evDeploy.DeliveryAttemptID != "att-deploy" || evDeploy.DeliveryEvidence != domain.DeliveryEvidenceRegistered {
			t.Fatalf("got %+v, want att-deploy registered", evDeploy)
		}
		if multiTurn.steers[0].registered || multiTurn.steers[2].registered {
			t.Fatal("unrelated pending steers must remain unregistered")
		}

		s.onUserMessageStart(multiTurn, json.RawMessage(`{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"plain followup"}]}}`))
		evPlain := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON)
		if evPlain.DeliveryAttemptID != "att-plain" || evPlain.DeliveryEvidence != domain.DeliveryEvidenceRegistered {
			t.Fatalf("got %+v, want att-plain registered", evPlain)
		}
		if multiTurn.steers[0].registered {
			t.Fatal("/list must remain unregistered")
		}

		// Two pending steers targeting the same skill name are ambiguous and must not misattribute.
		ambigTurn := &activeTurn{
			id:              "t-ambig-skill",
			primaryUserSeen: true,
			steers: []*steerAttempt{
				{turnID: "t-ambig-skill", attemptID: "att-d1", text: "/skill:deploy a", writeStarted: true, outcome: steerAcked},
				{turnID: "t-ambig-skill", attemptID: "att-d2", text: "/skill:deploy b", writeStarted: true, outcome: steerAcked},
			},
		}
		s.onUserMessageStart(ambigTurn, json.RawMessage(`{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"<skill name=\"deploy\">body</skill>\n\nb"}]}}`))
		select {
		case ev := <-sink.events:
			t.Fatalf("unexpected registered evidence for ambiguous duplicate skill steers: %+v", ev)
		default:
		}
		if ambigTurn.steers[0].registered || ambigTurn.steers[1].registered {
			t.Fatal("ambiguous duplicate skill steers must remain unregistered")
		}
	})
}

func TestSteerWaiterUnblocksWhenTurnEndsWithoutReply(t *testing.T) {
	cfg, _ := fakeConfig(t, "")
	cfg.InterruptTimeout = 50 * time.Millisecond
	sink := newTestSink()
	s := startSession(t, New(cfg), launchSpec(t), sink)

	if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "t-drop", Text: "hold"}, domain.DeliveryGuard{DeliveryAttemptID: "att-p"}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("send: %+v", got)
	}
	_ = waitTurnStarted(t, sink, "t-drop")

	steerDone := make(chan domain.DeliveryOutcome, 1)
	go func() {
		steerDone <- s.Steer(t.Context(), domain.TurnInput{TurnID: "t-drop", Text: "drop-steer-reply-settle"}, domain.DeliveryGuard{DeliveryAttemptID: "att-s"})
	}()

	evidences, terminal := collectTurnUntilTerminal(t, sink, "t-drop")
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
	got := receive(t, steerDone)
	if got.State != domain.DeliveryStateUncertain {
		t.Fatalf("expected Steer to unblock as uncertain when turn ends without reply, got %+v", got)
	}
	assertNeedsRestart(t, s, true)
}
