package agy

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

type recordedEvidence struct {
	streamID  string
	turnID    string
	attemptID string
	evidence  domain.DeliveryEvidence
	errorCode string
}

func extractEvidence(t *testing.T, events []domain.NewStreamEvent) []recordedEvidence {
	t.Helper()
	var out []recordedEvidence
	for _, ev := range events {
		if ev.Kind != domain.StreamEventKindTurn {
			continue
		}
		var payload domain.TurnEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.DeliveryEvidence == "" {
			continue
		}
		if payload.Status != domain.TurnStatusStarted {
			t.Fatalf("delivery evidence must use started status, got %+v", payload)
		}
		if payload.DeliveryState != "" {
			t.Fatalf("delivery evidence must omit deliveryState, got %+v", payload)
		}
		if !domain.IsSafeDeliveryErrorCode(payload.ErrorCode) {
			t.Fatalf("unsafe delivery evidence errorCode %q", payload.ErrorCode)
		}
		out = append(out, recordedEvidence{
			streamID:  ev.StreamID,
			turnID:    ev.TurnID,
			attemptID: payload.DeliveryAttemptID,
			evidence:  payload.DeliveryEvidence,
			errorCode: payload.ErrorCode,
		})
	}
	return out
}

func evidenceForAttempt(items []recordedEvidence, attemptID string) []recordedEvidence {
	var out []recordedEvidence
	for _, item := range items {
		if item.attemptID == attemptID {
			out = append(out, item)
		}
	}
	return out
}

func assertEvidenceSequence(t *testing.T, items []recordedEvidence, turnID, attemptID string, want ...recordedEvidence) {
	t.Helper()
	got := evidenceForAttempt(items, attemptID)
	if len(got) != len(want) {
		t.Fatalf("attempt %q evidence = %+v, want %+v", attemptID, got, want)
	}
	for i := range want {
		w := want[i]
		if w.turnID == "" {
			w.turnID = turnID
		}
		if w.attemptID == "" {
			w.attemptID = attemptID
		}
		if got[i] != w {
			t.Fatalf("attempt %q evidence[%d] = %+v, want %+v", attemptID, i, got[i], w)
		}
	}
}

func sendWithAttempt(t *testing.T, session domain.DriverSession, turnID, text, attemptID string) {
	t.Helper()
	outcome := session.SendInput(t.Context(), domain.TurnInput{TurnID: turnID, Text: text}, domain.DeliveryGuard{
		DeliveryAttemptID: attemptID,
	})
	if outcome.State != domain.DeliveryStateDelivered || outcome.Err != nil {
		t.Fatalf("send %q (%s): %+v", text, attemptID, outcome)
	}
}

func steerWithAttempt(t *testing.T, session domain.DriverSession, turnID, text, attemptID string) {
	t.Helper()
	outcome := session.Steer(t.Context(), domain.TurnInput{TurnID: turnID, Text: text}, domain.DeliveryGuard{
		DeliveryAttemptID: attemptID,
	})
	if outcome.State != domain.DeliveryStateDelivered || outcome.Err != nil {
		t.Fatalf("steer %q (%s): %+v", text, attemptID, outcome)
	}
}

func TestPromptDeliveryEvidenceBothSettlementOrders(t *testing.T) {
	t.Run("primary_then_steer", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-order-1", "steer-primary", "att-primary")
		steerWithAttempt(t, session, "turn-order-1", "steer-settle-primary", "att-steer")
		waitForPrimarySettlement(t, session)
		if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
			t.Fatal(err)
		}

		end, events := terminal(t, sink, "turn-order-1")
		if end.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal status = %+v, want completed", end)
		}
		ev := extractEvidence(t, events)
		assertEvidenceSequence(t, ev, "turn-order-1", "att-primary",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)
		assertEvidenceSequence(t, ev, "turn-order-1", "att-steer",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)
		primaryDoneIdx := slices.IndexFunc(ev, func(item recordedEvidence) bool {
			return item.attemptID == "att-primary" && item.evidence == domain.DeliveryEvidenceCompleted
		})
		steerRegIdx := slices.IndexFunc(ev, func(item recordedEvidence) bool {
			return item.attemptID == "att-steer" && item.evidence == domain.DeliveryEvidenceRegistered
		})
		steerDoneIdx := slices.IndexFunc(ev, func(item recordedEvidence) bool {
			return item.attemptID == "att-steer" && item.evidence == domain.DeliveryEvidenceCompleted
		})
		if !(primaryDoneIdx >= 0 && primaryDoneIdx < steerRegIdx && steerRegIdx < steerDoneIdx) {
			t.Fatalf("unexpected handoff order (primaryDone=%d steerReg=%d steerDone=%d): %+v", primaryDoneIdx, steerRegIdx, steerDoneIdx, ev)
		}
	})

	t.Run("steer_then_primary", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-order-2", "steer-primary", "att-primary")
		steerWithAttempt(t, session, "turn-order-2", "steer-settle-self", "att-steer")

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			session.mu.Lock()
			inFlight := 0
			if session.turn != nil {
				inFlight = session.turn.promptsInFlight
			}
			session.mu.Unlock()
			if inFlight == 1 {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
			t.Fatal(err)
		}

		end, events := terminal(t, sink, "turn-order-2")
		if end.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal status = %+v, want completed", end)
		}
		ev := extractEvidence(t, events)
		assertEvidenceSequence(t, ev, "turn-order-2", "att-primary",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)
		assertEvidenceSequence(t, ev, "turn-order-2", "att-steer",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)
	})
}

func TestPromptDeliveryEvidenceEmptyAttemptIDOmitted(t *testing.T) {
	cfg, _ := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

	send(t, session, t.Context(), "turn-no-id", "steer-primary")
	if outcome := session.Steer(t.Context(), domain.TurnInput{TurnID: "turn-no-id", Text: "steer-settle-primary"}, domain.DeliveryGuard{}); outcome.State != domain.DeliveryStateDelivered {
		t.Fatalf("steer: %+v", outcome)
	}
	waitForPrimarySettlement(t, session)
	if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
		t.Fatal(err)
	}
	end, events := terminal(t, sink, "turn-no-id")
	if end.Status != domain.TurnStatusCompleted {
		t.Fatalf("terminal status = %+v, want completed", end)
	}
	if got := extractEvidence(t, events); len(got) != 0 {
		t.Fatalf("expected no delivery evidence when DeliveryAttemptID is empty, got %+v", got)
	}
}

func TestSteerProvenWaitingDialogRejectionPreservesTurn(t *testing.T) {
	cfg, _ := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

	sendWithAttempt(t, session, "turn-perm-race", "permission-delayed", "att-primary")
	steerWithAttempt(t, session, "turn-perm-race", "steer-reject-waiting-dialog", "att-steer-rejected")

	// Wait until the rejected steer has settled while the primary remains active.
	var preEvents []domain.NewStreamEvent
	for {
		ev := receive(t, sink.events)
		preEvents = append(preEvents, ev)
		if ev.Kind == domain.StreamEventKindTurn {
			var payload domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Status != domain.TurnStatusStarted {
				t.Fatalf("proven steer rejection terminated turn early: %+v", payload)
			}
			if payload.DeliveryAttemptID == "att-steer-rejected" && payload.DeliveryEvidence == domain.DeliveryEvidenceRejected {
				break
			}
		}
	}

	if _, err := session.tr.Load().Notify(t.Context(), "test/open-permission", nil, nil); err != nil {
		t.Fatal(err)
	}
	dialog := receive(t, sink.dialogs)
	answer := session.RespondDialog(t.Context(), dialog.RequestID, []byte(`{"decision":"approved"}`), domain.DeliveryGuard{})
	if answer.State != domain.DeliveryStateDelivered {
		t.Fatalf("dialog answer: %+v", answer)
	}

	end, postEvents := terminal(t, sink, "turn-perm-race")
	if end.Status != domain.TurnStatusCompleted {
		t.Fatalf("terminal status = %+v, want completed after proven steer rejection", end)
	}
	allEvidence := extractEvidence(t, append(preEvents, postEvents...))
	assertEvidenceSequence(t, allEvidence, "turn-perm-race", "att-steer-rejected",
		recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
		recordedEvidence{evidence: domain.DeliveryEvidenceRejected, errorCode: deliveryErrWaitingDialog},
	)
	assertEvidenceSequence(t, allEvidence, "turn-perm-race", "att-primary",
		recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
		recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
	)
}

func TestSteerAmbiguousContinuationErrorsFailTurn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prompt string
	}{
		{"generic_internal_error", "steer-internal-error"},
		{"wrong_session_id", "steer-reject-wrong-session"},
		{"other_rpc_error", "steer-rpc-error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := fakeConfig(t, "normal")
			sink := recordingSink()
			session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

			sendWithAttempt(t, session, "turn-ambig", "steer-primary", "att-primary")
			steerWithAttempt(t, session, "turn-ambig", tc.prompt, "att-steer-err")

			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				session.mu.Lock()
				inFlight := 0
				if session.turn != nil {
					inFlight = session.turn.promptsInFlight
				}
				session.mu.Unlock()
				if inFlight == 1 {
					break
				}
				time.Sleep(time.Millisecond)
			}
			if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
				t.Fatal(err)
			}

			end, events := terminal(t, sink, "turn-ambig")
			if end.Status != domain.TurnStatusFailed {
				t.Fatalf("ambiguous steer error produced false success: %+v", end)
			}
			ev := extractEvidence(t, events)
			assertEvidenceSequence(t, ev, "turn-ambig", "att-steer-err",
				recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
				recordedEvidence{evidence: domain.DeliveryEvidenceFailed, errorCode: deliveryErrPromptRPC},
			)
			assertEvidenceSequence(t, ev, "turn-ambig", "att-primary",
				recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
				recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
			)
		})
	}
}

func TestSteerMultipleFollowupsAfterEarlyEndTurn(t *testing.T) {
	cfg, _ := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

	sendWithAttempt(t, session, "turn-multi", "steer-primary", "att-primary")
	steerWithAttempt(t, session, "turn-multi", "steer-settle-primary", "att-steer-1")
	waitForPrimarySettlement(t, session)

	// Subsequent steers remain valid after primary settled early with end_turn.
	steerWithAttempt(t, session, "turn-multi", "steer-followup", "att-steer-2")
	steerWithAttempt(t, session, "turn-multi", "steer-followup", "att-steer-3")

	if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
		t.Fatal(err)
	}
	end, events := terminal(t, sink, "turn-multi")
	if end.Status != domain.TurnStatusCompleted {
		t.Fatalf("terminal status = %+v, want completed", end)
	}
	ev := extractEvidence(t, events)
	assertEvidenceSequence(t, ev, "turn-multi", "att-primary",
		recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
		recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
	)
	for _, attemptID := range []string{"att-steer-1", "att-steer-2", "att-steer-3"} {
		assertEvidenceSequence(t, ev, "turn-multi", attemptID,
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)
	}
}

func TestSteerSequentialHandoffsRegisterInOrder(t *testing.T) {
	cfg, _ := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

	sendWithAttempt(t, session, "turn-seq", "steer-primary", "att-primary")
	steerWithAttempt(t, session, "turn-seq", "steer-settle-primary", "att-steer-1")
	waitForPrimarySettlement(t, session)

	steerWithAttempt(t, session, "turn-seq", "steer-settle-previous", "att-steer-2")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		session.mu.Lock()
		inFlight := 0
		if session.turn != nil {
			inFlight = session.turn.promptsInFlight
		}
		session.mu.Unlock()
		if inFlight == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}

	if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
		t.Fatal(err)
	}
	end, events := terminal(t, sink, "turn-seq")
	if end.Status != domain.TurnStatusCompleted {
		t.Fatalf("terminal status = %+v, want completed", end)
	}
	ev := extractEvidence(t, events)
	assertEvidenceSequence(t, ev, "turn-seq", "att-primary",
		recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
		recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
	)
	for _, attemptID := range []string{"att-steer-1", "att-steer-2"} {
		assertEvidenceSequence(t, ev, "turn-seq", attemptID,
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)
	}
	idx := func(attemptID string, evidence domain.DeliveryEvidence) int {
		return slices.IndexFunc(ev, func(item recordedEvidence) bool {
			return item.attemptID == attemptID && item.evidence == evidence
		})
	}
	pDone := idx("att-primary", domain.DeliveryEvidenceCompleted)
	s1Reg := idx("att-steer-1", domain.DeliveryEvidenceRegistered)
	s1Done := idx("att-steer-1", domain.DeliveryEvidenceCompleted)
	s2Reg := idx("att-steer-2", domain.DeliveryEvidenceRegistered)
	s2Done := idx("att-steer-2", domain.DeliveryEvidenceCompleted)
	if !(pDone >= 0 && pDone < s1Reg && s1Reg < s1Done && s1Done < s2Reg && s2Reg < s2Done) {
		t.Fatalf("unexpected sequential handoff order (pDone=%d s1Reg=%d s1Done=%d s2Reg=%d s2Done=%d): %+v",
			pDone, s1Reg, s1Done, s2Reg, s2Done, ev)
	}
}

func TestRejectedSteerDoesNotRegisterOtherSteer(t *testing.T) {
	cfg, _ := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

	sendWithAttempt(t, session, "turn-rej-other", "steer-primary", "att-primary")
	steerWithAttempt(t, session, "turn-rej-other", "steer-hold", "att-steer-hold")
	steerWithAttempt(t, session, "turn-rej-other", "steer-reject-waiting-dialog", "att-steer-rejected")

	var preEvents []domain.NewStreamEvent
	for {
		ev := receive(t, sink.events)
		preEvents = append(preEvents, ev)
		if ev.Kind == domain.StreamEventKindTurn {
			var payload domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.DeliveryAttemptID == "att-steer-rejected" && payload.DeliveryEvidence == domain.DeliveryEvidenceRejected {
				break
			}
		}
	}
	if err := session.StopTurn(t.Context()); err != nil {
		t.Fatal(err)
	}
	end, postEvents := terminal(t, sink, "turn-rej-other")
	if end.Status != domain.TurnStatusInterrupted {
		t.Fatalf("terminal status = %+v, want interrupted", end)
	}
	allEvidence := extractEvidence(t, append(preEvents, postEvents...))
	assertEvidenceSequence(t, allEvidence, "turn-rej-other", "att-steer-rejected",
		recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
		recordedEvidence{evidence: domain.DeliveryEvidenceRejected, errorCode: deliveryErrWaitingDialog},
	)
	assertEvidenceSequence(t, allEvidence, "turn-rej-other", "att-steer-hold",
		recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
		recordedEvidence{evidence: domain.DeliveryEvidenceUncertain, errorCode: deliveryErrPromptCancelled},
	)
}

func TestSteerBeforePrimaryDoesNotRegisterQueuedSteer(t *testing.T) {
	cfg, _ := fakeConfig(t, "normal")
	sink := recordingSink()
	session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

	sendWithAttempt(t, session, "turn-steer-before-primary", "steer-primary", "att-primary")
	steerWithAttempt(t, session, "turn-steer-before-primary", "steer-hold", "att-steer-hold")
	steerWithAttempt(t, session, "turn-steer-before-primary", "steer-settle-self", "att-steer-self")

	var preEvents []domain.NewStreamEvent
	for {
		ev := receive(t, sink.events)
		preEvents = append(preEvents, ev)
		if ev.Kind == domain.StreamEventKindTurn {
			var payload domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.DeliveryAttemptID == "att-steer-self" && payload.DeliveryEvidence == domain.DeliveryEvidenceCompleted {
				break
			}
		}
	}
	if err := session.StopTurn(t.Context()); err != nil {
		t.Fatal(err)
	}
	end, postEvents := terminal(t, sink, "turn-steer-before-primary")
	if end.Status != domain.TurnStatusInterrupted {
		t.Fatalf("terminal status = %+v, want interrupted", end)
	}
	allEvidence := extractEvidence(t, append(preEvents, postEvents...))
	assertEvidenceSequence(t, allEvidence, "turn-steer-before-primary", "att-steer-self",
		recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
		recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
		recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
	)
	assertEvidenceSequence(t, allEvidence, "turn-steer-before-primary", "att-steer-hold",
		recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
		recordedEvidence{evidence: domain.DeliveryEvidenceUncertain, errorCode: deliveryErrPromptCancelled},
	)
}

func TestSteerStopTurnAndTransportExitEvidence(t *testing.T) {
	t.Run("stop_turn", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-stop", "steer-primary", "att-primary")
		steerWithAttempt(t, session, "turn-stop", "steer-hold", "att-steer")
		if err := session.StopTurn(t.Context()); err != nil {
			t.Fatal(err)
		}

		end, events := terminal(t, sink, "turn-stop")
		if end.Status != domain.TurnStatusInterrupted {
			t.Fatalf("terminal status = %+v, want interrupted", end)
		}
		ev := extractEvidence(t, events)
		for _, attemptID := range []string{"att-primary", "att-steer"} {
			assertEvidenceSequence(t, ev, "turn-stop", attemptID,
				recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
				recordedEvidence{evidence: domain.DeliveryEvidenceUncertain, errorCode: deliveryErrPromptCancelled},
			)
		}
	})

	t.Run("transport_exit", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-exit", "steer-primary", "att-primary")
		steerWithAttempt(t, session, "turn-exit", "steer-hold", "att-steer")
		if _, err := session.tr.Load().Notify(t.Context(), "test/exit", nil, nil); err != nil {
			t.Fatal(err)
		}

		end, events := terminal(t, sink, "turn-exit")
		if end.Status != domain.TurnStatusFailed {
			t.Fatalf("terminal status = %+v, want failed", end)
		}
		if err := receive(t, sink.exits); err == nil {
			t.Fatal("expected process exit error")
		}
		ev := extractEvidence(t, events)
		for _, attemptID := range []string{"att-primary", "att-steer"} {
			got := evidenceForAttempt(ev, attemptID)
			if len(got) != 2 || got[0].evidence != domain.DeliveryEvidenceWritten ||
				got[1].evidence != domain.DeliveryEvidenceUncertain ||
				!slices.Contains([]string{"transport_closed", deliveryErrTransport}, got[1].errorCode) {
				t.Fatalf("attempt %q exit evidence = %+v", attemptID, got)
			}
		}
	})
}

func TestClassifyPromptResultSafeErrorCodes(t *testing.T) {
	exactWaiting := &transport.RPCError{
		Code:    -32603,
		Message: "Can't add this prompt to session sess-42: the running prompt is waiting for a permission or question answer; answer it or send session/cancel, then send this prompt again",
	}
	if out := classifyPromptResult(false, "sess-42", transport.CallResult{Written: true, RPCError: exactWaiting, Err: exactWaiting}); !out.provenRejection ||
		out.evidence != domain.DeliveryEvidenceRejected || out.evidenceErrorCode != deliveryErrWaitingDialog {
		t.Fatalf("expected proven rejection for steer, got %+v", out)
	}
	if out := classifyPromptResult(true, "sess-42", transport.CallResult{Written: true, RPCError: exactWaiting, Err: exactWaiting}); out.provenRejection ||
		out.evidence != domain.DeliveryEvidenceFailed || out.evidenceErrorCode != deliveryErrPromptRPC {
		t.Fatalf("primary prompt must never be treated as steer rejection: %+v", out)
	}
	for _, tc := range []struct {
		name         string
		result       transport.CallResult
		wantEvidence domain.DeliveryEvidence
		wantCode     string
	}{
		{"transport_closed", transport.CallResult{Written: true, Err: transport.ErrTransportClosed}, domain.DeliveryEvidenceUncertain, "transport_closed"},
		{"ctx_canceled", transport.CallResult{Written: true, Err: context.Canceled}, domain.DeliveryEvidenceUncertain, "context_canceled"},
		{"ctx_deadline", transport.CallResult{Written: true, Err: context.DeadlineExceeded}, domain.DeliveryEvidenceUncertain, "rpc_timeout"},
		{"generic_transport", transport.CallResult{Written: true, Err: errors.New("raw secret message")}, domain.DeliveryEvidenceUncertain, deliveryErrTransport},
		{"invalid_json", transport.CallResult{Written: true, Result: json.RawMessage("{bad")}, domain.DeliveryEvidenceFailed, "invalid_response"},
		{"response_error", transport.CallResult{Written: true, Result: json.RawMessage(`{"error":"raw secret"}`)}, domain.DeliveryEvidenceFailed, "agy_prompt_failed"},
		{"unexpected_stop", transport.CallResult{Written: true, Result: json.RawMessage(`{"stopReason":"max_tokens"}`)}, domain.DeliveryEvidenceFailed, "agy_prompt_stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := classifyPromptResult(false, "sess-42", tc.result)
			if out.provenRejection || out.evidence != tc.wantEvidence || out.evidenceErrorCode != tc.wantCode {
				t.Fatalf("got %+v, want evidence=%s code=%s", out, tc.wantEvidence, tc.wantCode)
			}
			if !domain.IsSafeDeliveryErrorCode(out.evidenceErrorCode) {
				t.Fatalf("unsafe code %q", out.evidenceErrorCode)
			}
		})
	}
}
