package agy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)
		primaryDoneIdx := slices.IndexFunc(ev, func(item recordedEvidence) bool {
			return item.attemptID == "att-primary" && item.evidence == domain.DeliveryEvidenceCompleted
		})
		steerDoneIdx := slices.IndexFunc(ev, func(item recordedEvidence) bool {
			return item.attemptID == "att-steer" && item.evidence == domain.DeliveryEvidenceCompleted
		})
		if primaryDoneIdx < 0 || primaryDoneIdx >= steerDoneIdx {
			t.Fatalf("unexpected handoff order (primaryDone=%d steerDone=%d): %+v", primaryDoneIdx, steerDoneIdx, ev)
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
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)
	}
	idx := func(attemptID string, evidence domain.DeliveryEvidence) int {
		return slices.IndexFunc(ev, func(item recordedEvidence) bool {
			return item.attemptID == attemptID && item.evidence == evidence
		})
	}
	pDone := idx("att-primary", domain.DeliveryEvidenceCompleted)
	s1Done := idx("att-steer-1", domain.DeliveryEvidenceCompleted)
	s2Done := idx("att-steer-2", domain.DeliveryEvidenceCompleted)
	if pDone < 0 || pDone >= s1Done || s1Done >= s2Done {
		t.Fatalf("unexpected sequential handoff order (pDone=%d s1Done=%d s2Done=%d): %+v",
			pDone, s1Done, s2Done, ev)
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
		recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
	)
	assertEvidenceSequence(t, allEvidence, "turn-steer-before-primary", "att-steer-hold",
		recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
		recordedEvidence{evidence: domain.DeliveryEvidenceUncertain, errorCode: deliveryErrPromptCancelled},
	)
}

func waitForAssistantMessage(t *testing.T, sink *testSink, wantText string) []domain.NewStreamEvent {
	t.Helper()
	var seen []domain.NewStreamEvent
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ev := receive(t, sink.events)
		seen = append(seen, ev)
		if ev.Kind == domain.StreamEventKindMessage {
			var payload domain.MessageEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Role == "assistant" && payload.Text == wantText {
				return seen
			}
		}
	}
	t.Fatalf("timed out waiting for assistant message %q", wantText)
	return nil
}

func TestSteerStopTurnAndTransportExitEvidence(t *testing.T) {
	t.Run("stop_turn", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-stop", "steer-primary", "att-primary")
		preEvents := waitForAssistantMessage(t, sink, "Primary accepted")
		steerWithAttempt(t, session, "turn-stop", "steer-hold", "att-steer")
		if err := session.StopTurn(t.Context()); err != nil {
			t.Fatal(err)
		}

		end, postEvents := terminal(t, sink, "turn-stop")
		if end.Status != domain.TurnStatusInterrupted {
			t.Fatalf("terminal status = %+v, want interrupted", end)
		}
		ev := extractEvidence(t, append(preEvents, postEvents...))
		assertEvidenceSequence(t, ev, "turn-stop", "att-primary",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
		)
		assertEvidenceSequence(t, ev, "turn-stop", "att-steer",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceUncertain, errorCode: deliveryErrPromptCancelled},
		)
	})

	t.Run("transport_exit", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-exit", "steer-primary", "att-primary")
		preEvents := waitForAssistantMessage(t, sink, "Primary accepted")
		steerWithAttempt(t, session, "turn-exit", "steer-hold", "att-steer")
		if _, err := session.tr.Load().Notify(t.Context(), "test/exit", nil, nil); err != nil {
			t.Fatal(err)
		}

		end, postEvents := terminal(t, sink, "turn-exit")
		if end.Status != domain.TurnStatusFailed {
			t.Fatalf("terminal status = %+v, want failed", end)
		}
		if err := receive(t, sink.exits); err == nil {
			t.Fatal("expected process exit error")
		}
		ev := extractEvidence(t, append(preEvents, postEvents...))
		assertEvidenceSequence(t, ev, "turn-exit", "att-primary",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
		)
		gotSteer := evidenceForAttempt(ev, "att-steer")
		if len(gotSteer) != 2 || gotSteer[0].evidence != domain.DeliveryEvidenceWritten ||
			gotSteer[1].evidence != domain.DeliveryEvidenceUncertain ||
			!slices.Contains([]string{"transport_closed", deliveryErrTransport}, gotSteer[1].errorCode) {
			t.Fatalf("attempt %q exit evidence = %+v", "att-steer", gotSteer)
		}
	})

	t.Run("explicit_close", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-close", "steer-primary", "att-primary")
		preEvents := waitForAssistantMessage(t, sink, "Primary accepted")
		steerWithAttempt(t, session, "turn-close", "steer-hold", "att-steer")
		closeCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := session.Close(closeCtx); err != nil {
			t.Fatalf("Close: %v", err)
		}

		end, postEvents := terminal(t, sink, "turn-close")
		if end.Status != domain.TurnStatusInterrupted || end.ErrorCode != "" || end.ErrorMessage != "" {
			t.Fatalf("terminal status = %+v, want clean interrupted", end)
		}
		ev := extractEvidence(t, append(preEvents, postEvents...))
		assertEvidenceSequence(t, ev, "turn-close", "att-primary",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
		)
		gotSteer := evidenceForAttempt(ev, "att-steer")
		if len(gotSteer) != 2 || gotSteer[0].evidence != domain.DeliveryEvidenceWritten ||
			gotSteer[1].evidence != domain.DeliveryEvidenceUncertain ||
			!slices.Contains([]string{"transport_closed", deliveryErrTransport}, gotSteer[1].errorCode) {
			t.Fatalf("attempt %q close evidence = %+v", "att-steer", gotSteer)
		}
	})
}

func TestPrimaryInterruptedAfterObservedActivityEmitsRegisteredNotUncertain(t *testing.T) {
	t.Run("stop_turn_before_any_activity_stays_uncertain", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-silent-stop", "hold-silent", "att-primary")
		if err := session.StopTurn(t.Context()); err != nil {
			t.Fatal(err)
		}

		end, events := terminal(t, sink, "turn-silent-stop")
		if end.Status != domain.TurnStatusInterrupted {
			t.Fatalf("terminal status = %+v, want interrupted", end)
		}
		assertEvidenceSequence(t, extractEvidence(t, events), "turn-silent-stop", "att-primary",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceUncertain, errorCode: deliveryErrPromptCancelled},
		)
	})

	t.Run("explicit_close_before_any_activity_stays_uncertain", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-silent-close", "hold-silent", "att-primary")
		closeCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := session.Close(closeCtx); err != nil {
			t.Fatalf("Close: %v", err)
		}

		end, events := terminal(t, sink, "turn-silent-close")
		if end.Status != domain.TurnStatusInterrupted {
			t.Fatalf("terminal status = %+v, want interrupted", end)
		}
		got := evidenceForAttempt(extractEvidence(t, events), "att-primary")
		if len(got) != 2 || got[0].evidence != domain.DeliveryEvidenceWritten ||
			got[1].evidence != domain.DeliveryEvidenceUncertain ||
			!slices.Contains([]string{"transport_closed", deliveryErrTransport}, got[1].errorCode) {
			t.Fatalf("attempt %q close evidence = %+v", "att-primary", got)
		}
	})

	t.Run("stop_turn_after_agent_message_chunk", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-obs-msg", "hold-silent", "att-primary")
		session.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Working..."}}}`))
		if err := session.StopTurn(t.Context()); err != nil {
			t.Fatal(err)
		}

		end, events := terminal(t, sink, "turn-obs-msg")
		if end.Status != domain.TurnStatusInterrupted {
			t.Fatalf("terminal status = %+v, want interrupted", end)
		}
		assertEvidenceSequence(t, extractEvidence(t, events), "turn-obs-msg", "att-primary",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
		)
	})

	t.Run("explicit_close_after_tool_call", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-obs-tool", "hold-silent", "att-primary")
		session.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"tool_call","toolCallId":"tc-1","title":"Run tests","status":"in_progress"}}`))
		closeCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := session.Close(closeCtx); err != nil {
			t.Fatalf("Close: %v", err)
		}

		end, events := terminal(t, sink, "turn-obs-tool")
		if end.Status != domain.TurnStatusInterrupted {
			t.Fatalf("terminal status = %+v, want interrupted", end)
		}
		assertEvidenceSequence(t, extractEvidence(t, events), "turn-obs-tool", "att-primary",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
		)
	})

	t.Run("stop_turn_after_parent_journal_user_input", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		dir := filepath.Join(cfg.AppDataDir, "brain", "native-1", ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		journalPath := filepath.Join(dir, "transcript.jsonl")
		if err := os.WriteFile(journalPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-obs-journal", "hold-silent", "att-primary")
		if err := os.WriteFile(journalPath, []byte(`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"primary"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := session.StopTurn(t.Context()); err != nil {
			t.Fatal(err)
		}

		end, events := terminal(t, sink, "turn-obs-journal")
		if end.Status != domain.TurnStatusInterrupted {
			t.Fatalf("terminal status = %+v, want interrupted", end)
		}
		assertEvidenceSequence(t, extractEvidence(t, events), "turn-obs-journal", "att-primary",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
		)
	})

	t.Run("stop_turn_after_dialog_request", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-obs-dialog", "hold-silent", "att-primary")
		if _, err := session.tr.Load().Notify(t.Context(), "test/open-permission", nil, nil); err != nil {
			t.Fatal(err)
		}
		_ = receive(t, sink.dialogs)
		if err := session.StopTurn(t.Context()); err != nil {
			t.Fatal(err)
		}

		end, events := terminal(t, sink, "turn-obs-dialog")
		if end.Status != domain.TurnStatusInterrupted {
			t.Fatalf("terminal status = %+v, want interrupted", end)
		}
		assertEvidenceSequence(t, extractEvidence(t, events), "turn-obs-dialog", "att-primary",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
		)
	})

	t.Run("stop_turn_after_usage_update_only_stays_uncertain", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-meta-only", "hold-silent", "att-primary")
		session.handleNotification("session/update", json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"usage_update","used":100,"size":1000}}`))
		if err := session.StopTurn(t.Context()); err != nil {
			t.Fatal(err)
		}

		end, events := terminal(t, sink, "turn-meta-only")
		if end.Status != domain.TurnStatusInterrupted {
			t.Fatalf("terminal status = %+v, want interrupted", end)
		}
		assertEvidenceSequence(t, extractEvidence(t, events), "turn-meta-only", "att-primary",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceUncertain, errorCode: deliveryErrPromptCancelled},
		)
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

func TestParentJournalDelaysSteerRegistrationUntilUserInputAppears(t *testing.T) {
	writeJournal := func(t *testing.T, appDir, content string) string {
		t.Helper()
		dir := filepath.Join(appDir, "brain", "native-1", ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "transcript.jsonl")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	appendJournal := func(t *testing.T, path, line string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(line); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("steer_settles_early_stays_pending_until_journal_user_input", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		// Pre-create empty parent transcript so baseline activates journal tracking on turn start.
		journalPath := writeJournal(t, cfg.AppDataDir, "")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-j1", "steer-primary", "att-primary")
		appendJournal(t, journalPath, `{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"primary"}`+"\n")

		steerWithAttempt(t, session, "turn-j1", "steer-settle-self", "att-steer")

		// Wait for steer's early RPC settlement to emit Acknowledged (NOT Registered/Completed).
		var preEvents []domain.NewStreamEvent
		deadline := time.Now().Add(3 * time.Second)
		gotAck := false
		for !gotAck && time.Now().Before(deadline) {
			select {
			case ev := <-sink.events:
				preEvents = append(preEvents, ev)
				if ev.Kind == domain.StreamEventKindTurn {
					var p domain.TurnEventPayload
					if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
						t.Fatal(err)
					}
					if p.DeliveryAttemptID == "att-steer" {
						if p.DeliveryEvidence == domain.DeliveryEvidenceRegistered || p.DeliveryEvidence == domain.DeliveryEvidenceCompleted {
							t.Fatalf("steer registered/completed prematurely before USER_INPUT: %+v", p)
						}
						if p.DeliveryEvidence == domain.DeliveryEvidenceAcknowledged {
							gotAck = true
						}
					}
				}
			case <-time.After(10 * time.Millisecond):
			}
		}
		if !gotAck {
			t.Fatalf("expected DeliveryEvidenceAcknowledged on early steer settlement, got %+v", extractEvidence(t, preEvents))
		}

		// Stream Answer 1 while steer is still queued -> must NOT register steer yet.
		answer1Frame := json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Answer 1"}}}`)
		session.handleNotification("session/update", answer1Frame)

		// Now agy finishes Answer 1 and appends steer USER_INPUT to transcript.jsonl.
		appendJournal(t, journalPath,
			`{"type":"PLANNER_RESPONSE","source":"MODEL","content":"Answer 1"}`+"\n"+
				`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"steer text"}`+"\n",
		)

		// First chunk of Answer 2 arrives -> syncParentJournalLocked MUST emit
		// DeliveryEvidenceRegistered strictly BEFORE emitting Answer 2's chunk.
		answer2Frame := json.RawMessage(`{"sessionId":"native-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Answer 2"}}}`)
		session.handleNotification("session/update", answer2Frame)

		if _, err := session.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
			t.Fatal(err)
		}
		end, postEvents := terminal(t, sink, "turn-j1")
		if end.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal status = %+v, want completed", end)
		}
		all := slices.Concat(preEvents, postEvents)
		ev := extractEvidence(t, all)
		assertEvidenceSequence(t, ev, "turn-j1", "att-steer",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceAcknowledged},
			recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)

		// Verify strict event ordering: Answer 1 < Registered(att-steer) < Answer 2.
		var idxAns1, idxReg, idxAns2 = -1, -1, -1
		for i, item := range all {
			switch item.Kind {
			case domain.StreamEventKindMessage:
				var mp domain.MessageEventPayload
				if json.Unmarshal(item.PayloadJSON, &mp) == nil {
					if mp.Text == "Answer 1" && idxAns1 < 0 {
						idxAns1 = i
					}
					if mp.Text == "Answer 2" && idxAns2 < 0 {
						idxAns2 = i
					}
				}
			case domain.StreamEventKindTurn:
				var tp domain.TurnEventPayload
				if json.Unmarshal(item.PayloadJSON, &tp) == nil &&
					tp.DeliveryAttemptID == "att-steer" &&
					tp.DeliveryEvidence == domain.DeliveryEvidenceRegistered && idxReg < 0 {
					idxReg = i
				}
			}
		}
		if idxAns1 < 0 || idxReg < 0 || idxAns2 < 0 || idxAns1 >= idxReg || idxReg >= idxAns2 {
			t.Fatalf("expected Answer1 (%d) < Registered (%d) < Answer2 (%d)", idxAns1, idxReg, idxAns2)
		}
	})

	t.Run("stop_after_early_steer_ack_marks_uncertain_not_completed", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		journalPath := writeJournal(t, cfg.AppDataDir, "")
		sink := recordingSink()
		session := startSession(t, New(cfg), domain.LaunchSpec{}, sink).(*Session)

		sendWithAttempt(t, session, "turn-j2", "steer-primary", "att-primary")
		appendJournal(t, journalPath, `{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"primary"}`+"\n")
		steerWithAttempt(t, session, "turn-j2", "steer-settle-self", "att-steer")

		var preEvents []domain.NewStreamEvent
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			ev := receive(t, sink.events)
			preEvents = append(preEvents, ev)
			if ev.Kind == domain.StreamEventKindTurn {
				var p domain.TurnEventPayload
				if json.Unmarshal(ev.PayloadJSON, &p) == nil &&
					p.DeliveryAttemptID == "att-steer" &&
					p.DeliveryEvidence == domain.DeliveryEvidenceAcknowledged {
					break
				}
			}
		}
		if err := session.StopTurn(t.Context()); err != nil {
			t.Fatal(err)
		}
		end, postEvents := terminal(t, sink, "turn-j2")
		if end.Status != domain.TurnStatusInterrupted {
			t.Fatalf("terminal status = %+v, want interrupted", end)
		}
		ev := extractEvidence(t, append(preEvents, postEvents...))
		assertEvidenceSequence(t, ev, "turn-j2", "att-steer",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceAcknowledged},
			recordedEvidence{evidence: domain.DeliveryEvidenceUncertain, errorCode: deliveryErrPromptCancelled},
		)
	})

	t.Run("terminal_early_steer_after_primary_cancel_marks_uncertain_not_completed", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		writeJournal(t, cfg.AppDataDir, `{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"primary"}`+"\n")
		sink := recordingSink()
		s := newSession(cfg, domain.LaunchSpec{SessionID: "sess-cancel-steer"}, sink, cfg.AppDataDir)
		s.nativeID = "native-1"
		waitCtx, cancelWait := context.WithCancel(context.Background())
		defer cancelWait()
		steer := &steerEntry{attemptID: "att-steer", writtenEmitted: true}
		turn := &activeTurn{
			id:                 "turn-cancel-steer",
			promptsInFlight:    1,
			writes:             make(map[*promptWrite]struct{}),
			steers:             []*steerEntry{steer},
			waitCtx:            waitCtx,
			cancelWait:         cancelWait,
			primaryWritten:     true,
			primarySettled:     true,
			primaryJournalSeen: false,
			stopping:           true,
			result:             domain.TurnEventPayload{Status: domain.TurnStatusInterrupted},
			tools:              make(map[string]toolSnapshot),
		}
		s.turn = turn
		s.turnWG.Add(1)

		// Steer RPC returns end_turn as the final in-flight prompt AFTER primary was cancelled
		// and without any steer USER_INPUT in transcript.jsonl -> must emit Uncertain, NOT Completed.
		s.finishPrompt(turn, nil, false, "att-steer", steer, transport.CallResult{
			Written: true,
			Result:  json.RawMessage(`{"stopReason":"end_turn"}`),
		})
		end, events := terminal(t, sink, "turn-cancel-steer")
		if end.Status != domain.TurnStatusInterrupted {
			t.Fatalf("terminal status = %+v, want interrupted", end)
		}
		ev := extractEvidence(t, events)
		assertEvidenceSequence(t, ev, "turn-cancel-steer", "att-steer",
			recordedEvidence{evidence: domain.DeliveryEvidenceUncertain, errorCode: deliveryErrPromptCancelled},
		)
	})

	t.Run("registered_early_steer_while_primary_running_defers_completed_until_terminal", func(t *testing.T) {
		for _, tc := range []struct {
			name             string
			cancelPrimary    bool
			wantFinalEv      domain.DeliveryEvidence
			wantFinalErrCode string
			wantStatus       domain.TurnStatus
		}{
			{
				name:             "cancelled_primary_marks_uncertain",
				cancelPrimary:    true,
				wantFinalEv:      domain.DeliveryEvidenceUncertain,
				wantFinalErrCode: deliveryErrPromptCancelled,
				wantStatus:       domain.TurnStatusInterrupted,
			},
			{
				name:          "completed_primary_marks_completed",
				cancelPrimary: false,
				wantFinalEv:   domain.DeliveryEvidenceCompleted,
				wantStatus:    domain.TurnStatusCompleted,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg, _ := fakeConfig(t, "normal")
				writeJournal(t, cfg.AppDataDir,
					`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"primary"}`+"\n"+
						`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"steer"}`+"\n",
				)
				sink := recordingSink()
				s := newSession(cfg, domain.LaunchSpec{SessionID: "sess-reg-early-" + tc.name}, sink, cfg.AppDataDir)
				s.nativeID = "native-1"
				waitCtx, cancelWait := context.WithCancel(context.Background())
				defer cancelWait()
				steer := &steerEntry{attemptID: "att-steer", writtenEmitted: true}
				turn := &activeTurn{
					id:              "turn-reg-early",
					promptsInFlight: 2, // primary + steer both in flight
					writes:          make(map[*promptWrite]struct{}),
					steers:          []*steerEntry{steer},
					waitCtx:         waitCtx,
					cancelWait:      cancelWait,
					primaryWritten:  true,
					primarySettled:  false,
					tools:           make(map[string]toolSnapshot),
				}
				s.turn = turn
				s.turnWG.Add(2)

				// Steer RPC returns end_turn while primary is still running, and transcript.jsonl
				// already contains both primary and steer USER_INPUT records.
				// Must emit Registered (from journal sync), must NOT emit Completed yet.
				s.finishPrompt(turn, nil, false, "att-steer", steer, transport.CallResult{
					Written: true,
					Result:  json.RawMessage(`{"stopReason":"end_turn"}`),
				})
				var midEvents []domain.NewStreamEvent
				for draining := true; draining; {
					select {
					case ev := <-sink.events:
						midEvents = append(midEvents, ev)
					default:
						draining = false
					}
				}
				midEv := extractEvidence(t, midEvents)
				assertEvidenceSequence(t, midEv, "turn-reg-early", "att-steer",
					recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
				)

				// Now settle the primary prompt.
				var primaryRes transport.CallResult
				if tc.cancelPrimary {
					s.mu.Lock()
					turn.stopping = true
					s.mu.Unlock()
					primaryRes = transport.CallResult{
						Written: true,
						Result:  json.RawMessage(`{"stopReason":"cancelled"}`),
					}
				} else {
					primaryRes = transport.CallResult{
						Written: true,
						Result:  json.RawMessage(`{"stopReason":"end_turn"}`),
					}
				}
				s.finishPrompt(turn, nil, true, "att-primary", nil, primaryRes)
				end, postEvents := terminal(t, sink, "turn-reg-early")
				if end.Status != tc.wantStatus {
					t.Fatalf("terminal status = %+v, want %s", end, tc.wantStatus)
				}
				postEv := extractEvidence(t, postEvents)
				assertEvidenceSequence(t, postEv, "turn-reg-early", "att-steer",
					recordedEvidence{evidence: tc.wantFinalEv, errorCode: tc.wantFinalErrCode},
				)
			})
		}
	})

	t.Run("registered_terminal_steer_after_primary_cancel_or_fail_marks_uncertain", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			stopping    bool
			priorStatus domain.TurnStatus
			wantErrCode string
		}{
			{
				name:        "after_stop_turn",
				stopping:    true,
				priorStatus: domain.TurnStatusInterrupted,
				wantErrCode: deliveryErrPromptCancelled,
			},
			{
				name:        "after_external_cancel",
				stopping:    false,
				priorStatus: domain.TurnStatusInterrupted,
				wantErrCode: deliveryErrPromptCancelled,
			},
			{
				name:        "after_primary_failure",
				stopping:    false,
				priorStatus: domain.TurnStatusFailed,
				wantErrCode: deliveryErrPromptRPC,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg, _ := fakeConfig(t, "normal")
				writeJournal(t, cfg.AppDataDir,
					`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"primary"}`+"\n"+
						`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"steer"}`+"\n",
				)
				sink := recordingSink()
				s := newSession(cfg, domain.LaunchSpec{SessionID: "sess-reg-term-" + tc.name}, sink, cfg.AppDataDir)
				s.nativeID = "native-1"
				waitCtx, cancelWait := context.WithCancel(context.Background())
				defer cancelWait()
				steer := &steerEntry{attemptID: "att-steer", writtenEmitted: true}
				turn := &activeTurn{
					id:              "turn-reg-term",
					promptsInFlight: 1,
					writes:          make(map[*promptWrite]struct{}),
					steers:          []*steerEntry{steer},
					waitCtx:         waitCtx,
					cancelWait:      cancelWait,
					primaryWritten:  true,
					primarySettled:  true,
					stopping:        tc.stopping,
					result:          domain.TurnEventPayload{Status: tc.priorStatus},
					tools:           make(map[string]toolSnapshot),
				}
				s.turn = turn
				s.turnWG.Add(1)

				s.finishPrompt(turn, nil, false, "att-steer", steer, transport.CallResult{
					Written: true,
					Result:  json.RawMessage(`{"stopReason":"end_turn"}`),
				})
				end, events := terminal(t, sink, "turn-reg-term")
				if end.Status != tc.priorStatus {
					t.Fatalf("terminal status = %+v, want %s", end, tc.priorStatus)
				}
				ev := extractEvidence(t, events)
				assertEvidenceSequence(t, ev, "turn-reg-term", "att-steer",
					recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
					recordedEvidence{evidence: domain.DeliveryEvidenceUncertain, errorCode: tc.wantErrCode},
				)
			})
		}
	})

	t.Run("oversized_line_advances_and_huge_journal_falls_back", func(t *testing.T) {
		appDir := t.TempDir()
		journalPath := writeJournal(t, appDir, "")
		var tracker parentJournalTracker
		tracker.baseline(appDir, "native-1")

		// Write a >1 MiB non-user record followed by a steer USER_INPUT record.
		bigPad := make([]byte, maxJournalRecord+4096)
		for i := range bigPad {
			bigPad[i] = 'a'
		}
		bigLine := `{"type":"GENERIC","content":"` + string(bigPad) + `"}` + "\n"
		appendJournal(t, journalPath, bigLine+`{"type":"USER_INPUT","content":"after huge tool"}`+"\n")

		count, checkpoints, active := tracker.advance(appDir, "native-1")
		if !active || count != 1 || checkpoints != 0 {
			t.Fatalf("advance after >1MiB line = (%d, %d, %v), want (1, 0, true)", count, checkpoints, active)
		}
		// Subsequent call with no new bytes must not re-read or wedge.
		count2, checkpoints2, active2 := tracker.advance(appDir, "native-1")
		if !active2 || count2 != 0 || checkpoints2 != 0 {
			t.Fatalf("second advance = (%d, %d, %v), want (0, 0, true)", count2, checkpoints2, active2)
		}

		// Exceed maxJournalBytes (16 MiB) -> active must flip to false so fallback triggers.
		if err := os.Truncate(journalPath, maxJournalBytes+1); err != nil {
			t.Fatal(err)
		}
		count3, checkpoints3, active3 := tracker.advance(appDir, "native-1")
		if active3 || count3 != 0 || checkpoints3 != 0 {
			t.Fatalf("advance over 16MiB = (%d, %d, %v), want (0, 0, false)", count3, checkpoints3, active3)
		}
	})

	t.Run("non_explicit_user_input_sources_are_ignored", func(t *testing.T) {
		appDir := t.TempDir()
		journalPath := writeJournal(t, appDir, "")
		var tracker parentJournalTracker
		tracker.baseline(appDir, "native-1")

		appendJournal(t, journalPath,
			`{"type":"USER_INPUT","source":"SYSTEM","content":"background task finished"}`+"\n"+
				`{"type":"USER_INPUT","source":"SUBAGENT","content":"child reply"}`+"\n"+
				`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"actual steer"}`+"\n"+
				`{"type":"USER_MESSAGE","content":"legacy steer without source"}`+"\n",
		)

		count, checkpoints, active := tracker.advance(appDir, "native-1")
		if !active || count != 2 || checkpoints != 0 {
			t.Fatalf("advance with mixed sources = (%d, %d, %v), want (2, 0, true)", count, checkpoints, active)
		}
	})
}

func TestSteerWithoutJournalNeverFabricatesRegisteredOnFailureOrSuccess(t *testing.T) {
	t.Run("primary_completion_then_steer_failure_never_emits_registered", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		sink := recordingSink()
		s := newSession(cfg, domain.LaunchSpec{SessionID: "sess-no-journal-fail"}, sink, cfg.AppDataDir)
		s.nativeID = "native-1"
		waitCtx, cancelWait := context.WithCancel(context.Background())
		defer cancelWait()

		steer := &steerEntry{attemptID: "att-steer", writtenEmitted: true}
		turn := &activeTurn{
			id:              "turn-no-journal-fail",
			promptsInFlight: 2,
			writes:          make(map[*promptWrite]struct{}),
			steers:          []*steerEntry{steer},
			waitCtx:         waitCtx,
			cancelWait:      cancelWait,
			primaryWritten:  true,
			tools:           make(map[string]toolSnapshot),
		}
		s.turn = turn
		s.turnWG.Add(2)

		// Primary completes without an active journal; unsettled steer must NOT become registered.
		s.finishPrompt(turn, nil, true, "att-primary", nil, transport.CallResult{
			Written: true,
			Result:  json.RawMessage(`{"stopReason":"end_turn"}`),
		})
		var midEvents []domain.NewStreamEvent
		for draining := true; draining; {
			select {
			case ev := <-sink.events:
				midEvents = append(midEvents, ev)
			default:
				draining = false
			}
		}
		midEv := extractEvidence(t, midEvents)
		assertEvidenceSequence(t, midEv, "turn-no-journal-fail", "att-primary",
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)
		if got := evidenceForAttempt(midEv, "att-steer"); len(got) != 0 {
			t.Fatalf("unsettled steer received premature evidence without journal: %+v", got)
		}

		// Steer then fails with an RPC error -> must emit only Failed, never Registered.
		rpcErr := &transport.RPCError{Code: -32000, Message: "continuation failed"}
		s.finishPrompt(turn, nil, false, "att-steer", steer, transport.CallResult{
			Written:  true,
			RPCError: rpcErr,
			Err:      rpcErr,
		})
		end, postEvents := terminal(t, sink, "turn-no-journal-fail")
		if end.Status != domain.TurnStatusFailed {
			t.Fatalf("terminal status = %+v, want failed", end)
		}
		allEv := extractEvidence(t, slices.Concat(midEvents, postEvents))
		assertEvidenceSequence(t, allEv, "turn-no-journal-fail", "att-steer",
			recordedEvidence{evidence: domain.DeliveryEvidenceFailed, errorCode: deliveryErrPromptRPC},
		)
	})

	t.Run("terminal_completed_without_journal_record_omits_registered", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "normal")
		// Journal exists with only primary USER_INPUT; steer USER_INPUT is never recorded.
		dir := filepath.Join(cfg.AppDataDir, "brain", "native-1", ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"primary"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		sink := recordingSink()
		s := newSession(cfg, domain.LaunchSpec{SessionID: "sess-unseen-steer"}, sink, cfg.AppDataDir)
		s.nativeID = "native-1"
		waitCtx, cancelWait := context.WithCancel(context.Background())
		defer cancelWait()

		steer := &steerEntry{attemptID: "att-steer", writtenEmitted: true}
		turn := &activeTurn{
			id:              "turn-unseen-steer",
			promptsInFlight: 2,
			writes:          make(map[*promptWrite]struct{}),
			steers:          []*steerEntry{steer},
			waitCtx:         waitCtx,
			cancelWait:      cancelWait,
			primaryWritten:  true,
			tools:           make(map[string]toolSnapshot),
		}
		s.turn = turn
		s.turnWG.Add(2)

		s.finishPrompt(turn, nil, false, "att-steer", steer, transport.CallResult{
			Written: true,
			Result:  json.RawMessage(`{"stopReason":"end_turn"}`),
		})
		s.finishPrompt(turn, nil, true, "att-primary", nil, transport.CallResult{
			Written: true,
			Result:  json.RawMessage(`{"stopReason":"end_turn"}`),
		})

		end, events := terminal(t, sink, "turn-unseen-steer")
		if end.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal status = %+v, want completed", end)
		}
		ev := extractEvidence(t, events)
		assertEvidenceSequence(t, ev, "turn-unseen-steer", "att-steer",
			recordedEvidence{evidence: domain.DeliveryEvidenceAcknowledged},
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)
	})
}

func TestLaunchSpecAppDataDirUnifiesSettingsAndJournalIsolation(t *testing.T) {
	writeParentJournal := func(t *testing.T, appDir, content string) string {
		t.Helper()
		dir := filepath.Join(appDir, "brain", "native-1", ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "transcript.jsonl")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	appendParentJournal := func(t *testing.T, path, line string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(line); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("launch_profile_B_reads_settings_and_journal_from_B_without_affecting_parallel_A", func(t *testing.T) {
		cfgA, _ := fakeConfig(t, "normal")
		dirA := cfgA.AppDataDir
		dirB := t.TempDir()

		if err := os.WriteFile(filepath.Join(dirA, "settings.json"), []byte(`{"agentMode":"accept-edits"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dirB, "settings.json"), []byte(`{"agentMode":"plan"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		// Journal exists ONLY in B, not in A.
		journalB := writeParentJournal(t, dirB, "")

		driverB := New(cfgA)
		driverB.ApplyLaunchSpec(domain.HarnessLaunchSpec{
			Env: map[string]string{"ANTIGRAVITY_APP_DATA_DIR": dirB},
		})
		// Parallel driver on A must remain untouched by driverB's launch spec.
		driverA := New(cfgA)

		capsB, err := driverB.Capabilities(t.Context())
		if err != nil {
			t.Fatalf("driverB.Capabilities: %v", err)
		}
		if capsB.DefaultPermissionMode != "plan" {
			t.Fatalf("driverB DefaultPermissionMode = %q, want plan from B", capsB.DefaultPermissionMode)
		}
		capsA, err := driverA.Capabilities(t.Context())
		if err != nil {
			t.Fatalf("driverA.Capabilities: %v", err)
		}
		if capsA.DefaultPermissionMode != "accept-edits" {
			t.Fatalf("driverA DefaultPermissionMode = %q, want accept-edits from A", capsA.DefaultPermissionMode)
		}

		sinkB := recordingSink()
		sessB := startSession(t, driverB, domain.LaunchSpec{SessionID: "sess-profile-b"}, sinkB).(*Session)
		if sessB.journalDir != dirB {
			t.Fatalf("sessB.journalDir = %q, want %q", sessB.journalDir, dirB)
		}

		sinkA := recordingSink()
		sessA := startSession(t, driverA, domain.LaunchSpec{SessionID: "sess-profile-a"}, sinkA).(*Session)
		if sessA.journalDir != dirA {
			t.Fatalf("sessA.journalDir = %q, want %q", sessA.journalDir, dirA)
		}

		// Session on B observes parent transcript in B and proves steer registration.
		sendWithAttempt(t, sessB, "turn-b", "steer-primary", "att-primary-b")
		appendParentJournal(t, journalB, `{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"primary"}`+"\n")
		steerWithAttempt(t, sessB, "turn-b", "steer-settle-self", "att-steer-b")

		var preEvents []domain.NewStreamEvent
		deadline := time.Now().Add(3 * time.Second)
		gotAck := false
		for !gotAck && time.Now().Before(deadline) {
			ev := receive(t, sinkB.events)
			preEvents = append(preEvents, ev)
			if ev.Kind == domain.StreamEventKindTurn {
				var p domain.TurnEventPayload
				if json.Unmarshal(ev.PayloadJSON, &p) == nil &&
					p.DeliveryAttemptID == "att-steer-b" &&
					p.DeliveryEvidence == domain.DeliveryEvidenceAcknowledged {
					gotAck = true
				}
			}
		}
		if !gotAck {
			t.Fatalf("expected Acknowledged from journal-backed profile B")
		}
		appendParentJournal(t, journalB, `{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"steer"}`+"\n")
		if _, err := sessB.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
			t.Fatal(err)
		}
		endB, postB := terminal(t, sinkB, "turn-b")
		if endB.Status != domain.TurnStatusCompleted {
			t.Fatalf("sessB terminal = %+v, want completed", endB)
		}
		assertEvidenceSequence(t, extractEvidence(t, slices.Concat(preEvents, postB)), "turn-b", "att-steer-b",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceAcknowledged},
			recordedEvidence{evidence: domain.DeliveryEvidenceRegistered},
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)

		// Parallel session on A (no journal in A) completes cleanly without reading B's journal.
		sendWithAttempt(t, sessA, "turn-a", "steer-primary", "att-primary-a")
		steerWithAttempt(t, sessA, "turn-a", "steer-settle-primary", "att-steer-a")
		waitForPrimarySettlement(t, sessA)
		if _, err := sessA.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
			t.Fatal(err)
		}
		endA, postA := terminal(t, sinkA, "turn-a")
		if endA.Status != domain.TurnStatusCompleted {
			t.Fatalf("sessA terminal = %+v, want completed", endA)
		}
		assertEvidenceSequence(t, extractEvidence(t, postA), "turn-a", "att-steer-a",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)
	})

	t.Run("empty_launch_profile_B_never_falls_back_to_profile_A_journal", func(t *testing.T) {
		cfgA, _ := fakeConfig(t, "normal")
		dirA := cfgA.AppDataDir
		dirB := t.TempDir()

		// Populate journal ONLY in A; leave B completely empty.
		writeParentJournal(t, dirA, `{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"primary"}`+"\n"+
			`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"steer"}`+"\n")

		d := New(cfgA)
		d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
			Env: map[string]string{"ANTIGRAVITY_APP_DATA_DIR": dirB},
		})
		sink := recordingSink()
		sess := startSession(t, d, domain.LaunchSpec{SessionID: "sess-empty-b"}, sink).(*Session)
		if sess.journalDir != dirB {
			t.Fatalf("sess.journalDir = %q, want %q", sess.journalDir, dirB)
		}

		sendWithAttempt(t, sess, "turn-empty-b", "steer-primary", "att-primary")
		steerWithAttempt(t, sess, "turn-empty-b", "steer-settle-primary", "att-steer")
		waitForPrimarySettlement(t, sess)
		if _, err := sess.tr.Load().Notify(t.Context(), "test/settle", nil, nil); err != nil {
			t.Fatal(err)
		}
		end, events := terminal(t, sink, "turn-empty-b")
		if end.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal = %+v, want completed", end)
		}
		// B has no journal, so it must NOT read A's journal or emit Registered.
		assertEvidenceSequence(t, extractEvidence(t, events), "turn-empty-b", "att-steer",
			recordedEvidence{evidence: domain.DeliveryEvidenceWritten},
			recordedEvidence{evidence: domain.DeliveryEvidenceCompleted},
		)
	})
}
