package codex_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const fakeCodexStartSecret = "fake-secret-codex-start-7b2c"

type deliveryHarness struct {
	ctx         context.Context
	sess        domain.DriverSession
	sink        *recordingSink
	logPath     string
	markerPath  string
	releasePath string
}

func startDeliveryHarness(t *testing.T, scenario string) deliveryHarness {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)

	dir := t.TempDir()
	logPath := filepath.Join(dir, "stdin.log")
	markerPath := filepath.Join(dir, "received.marker")
	releasePath := filepath.Join(dir, "release.go")
	sink := newRecordingSink()

	sess, err := deliveryFakeDriver(scenario, map[string]string{
		"ZAVOD_CODEX_LOG_FILE":     logPath,
		"ZAVOD_CODEX_MARKER_FILE":  markerPath,
		"ZAVOD_CODEX_RELEASE_FILE": releasePath,
	}, 0).Start(ctx, domain.LaunchSpec{
		SessionID:       "s-" + scenario,
		LaunchAttemptID: 1,
		WorkspaceDir:    dir,
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start(%s): %v", scenario, err)
	}
	t.Cleanup(func() { _ = sess.Close(context.Background()) })

	return deliveryHarness{
		ctx:         ctx,
		sess:        sess,
		sink:        sink,
		logPath:     logPath,
		markerPath:  markerPath,
		releasePath: releasePath,
	}
}

func (h deliveryHarness) release(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(h.releasePath, []byte("go"), 0o600); err != nil {
		t.Fatalf("write release: %v", err)
	}
}

func (h deliveryHarness) runCanceledCall(
	t *testing.T,
	beforeCancel func(),
	call func(context.Context) domain.DeliveryOutcome,
) domain.DeliveryOutcome {
	t.Helper()
	callCtx, cancelCall := context.WithCancel(h.ctx)
	defer cancelCall()
	done := make(chan domain.DeliveryOutcome, 1)
	go func() { done <- call(callCtx) }()

	waitForFile(t, h.markerPath, 2*time.Second)
	if beforeCancel != nil {
		beforeCancel()
	}
	cancelCall()
	select {
	case out := <-done:
		return out
	case <-time.After(2 * time.Second):
		t.Fatal("call did not return timely after context cancellation")
		return domain.DeliveryOutcome{}
	}
}

func evidenceForAttempt(t *testing.T, sink *recordingSink, attemptID string) []recordedEvidence {
	t.Helper()
	var matched []recordedEvidence
	for _, ev := range collectDeliveryEvidence(t, sink) {
		if ev.attemptID == attemptID {
			matched = append(matched, ev)
		}
	}
	return matched
}

func waitForTurnStatus(t *testing.T, sink *recordingSink, turnID string, status domain.TurnStatus) domain.NewStreamEvent {
	t.Helper()
	want := `"status":"` + string(status) + `"`
	var matched domain.NewStreamEvent
	waitUntil(t, 2*time.Second, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		for _, ev := range sink.events {
			if ev.Kind == domain.StreamEventKindTurn &&
				ev.TurnID == turnID &&
				strings.Contains(string(ev.PayloadJSON), want) {
				matched = ev
				return true
			}
		}
		return false
	})
	return matched
}

func assertSingleEvidence(
	t *testing.T,
	got []recordedEvidence,
	turnID string,
	want domain.DeliveryEvidence,
	wantCode string,
	forbiddenText string,
) {
	t.Helper()
	if len(got) != 1 ||
		got[0].turnID != turnID ||
		got[0].evidence != want ||
		got[0].errorCode != wantCode ||
		got[0].errorMessage != "" ||
		(forbiddenText != "" && strings.Contains(got[0].rawPayload, forbiddenText)) {
		t.Fatalf("unexpected delivery evidence: got %+v, want turn=%q evidence=%q code=%q",
			got, turnID, want, wantCode)
	}
}

func TestCodexSynchronousRPCRejectionEmitsRejectedEvidence(t *testing.T) {
	cases := []struct {
		name          string
		scenario      string
		isSteer       bool
		turnID        string
		attemptID     string
		forbiddenText string
	}{
		{
			name:          "TurnStart",
			scenario:      "reject_turn_start",
			turnID:        "local-start-rej",
			attemptID:     "att-start-rej",
			forbiddenText: "turn start rejected",
		},
		{
			name:          "TurnSteer",
			scenario:      "reject_steer_then_bogus_item",
			isSteer:       true,
			turnID:        "local-steer-rej",
			attemptID:     "att-steer-rej",
			forbiddenText: "steer rejected",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := startDeliveryHarness(t, tc.scenario)
			if tc.isSteer {
				if out := h.sess.SendInput(h.ctx, domain.TurnInput{TurnID: tc.turnID, Text: "start"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
					t.Fatalf("SendInput: %+v", out)
				}
			}

			input := domain.TurnInput{TurnID: tc.turnID, Text: "payload"}
			guard := domain.DeliveryGuard{DeliveryAttemptID: tc.attemptID}
			var out domain.DeliveryOutcome
			if tc.isSteer {
				out = h.sess.Steer(h.ctx, input, guard)
			} else {
				out = h.sess.SendInput(h.ctx, input, guard)
			}
			if out.State != domain.DeliveryStateNotSent || out.ErrorCode != "rpc_error_-32602" {
				t.Fatalf("expected NotSent rpc_error_-32602, got %+v", out)
			}

			waitUntil(t, 2*time.Second, func() bool {
				return len(evidenceForAttempt(t, h.sink, tc.attemptID)) > 0
			})
			assertSingleEvidence(t, evidenceForAttempt(t, h.sink, tc.attemptID), tc.turnID, domain.DeliveryEvidenceRejected, "rpc_error_-32602", tc.forbiddenText)
		})
	}
}

func TestCodexLateRPCResponseAfterCallerCancel(t *testing.T) {
	cases := []struct {
		name          string
		scenario      string
		method        string
		isSteer       bool
		waitClosed    bool
		wantEvidence  domain.DeliveryEvidence
		wantErrorCode string
		forbiddenText string
	}{
		{
			name:          "SteerLateRejectAfterTurnClosed",
			scenario:      "late_steer_reject",
			method:        "turn/steer",
			isSteer:       true,
			waitClosed:    true,
			wantEvidence:  domain.DeliveryEvidenceRejected,
			wantErrorCode: "rpc_error_-32602",
			forbiddenText: "late steer rejected",
		},
		{
			name:         "SteerLateAckAfterTurnClosed",
			scenario:     "late_steer_ack",
			method:       "turn/steer",
			isSteer:      true,
			waitClosed:   true,
			wantEvidence: domain.DeliveryEvidenceAcknowledged,
		},
		{
			name:          "StartLateReject",
			scenario:      "late_turn_start_reject",
			method:        "turn/start",
			wantEvidence:  domain.DeliveryEvidenceRejected,
			wantErrorCode: "rpc_error_-32602",
			forbiddenText: fakeCodexStartSecret,
		},
		{
			name:         "StartLateAckAfterTurnClosed",
			scenario:     "late_turn_start_ack",
			method:       "turn/start",
			waitClosed:   true,
			wantEvidence: domain.DeliveryEvidenceAcknowledged,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := startDeliveryHarness(t, tc.scenario)

			const turnID = "local-turn-1"
			const attemptID = "att-late-1"
			if tc.isSteer {
				if out := h.sess.SendInput(h.ctx, domain.TurnInput{TurnID: turnID, Text: "start"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
					t.Fatalf("SendInput: %+v", out)
				}
			}

			var beforeCancel func()
			if tc.waitClosed {
				beforeCancel = func() { waitForTurnStatus(t, h.sink, turnID, domain.TurnStatusCompleted) }
			}
			out := h.runCanceledCall(t, beforeCancel, func(callCtx context.Context) domain.DeliveryOutcome {
				input := domain.TurnInput{TurnID: turnID, Text: "payload"}
				guard := domain.DeliveryGuard{DeliveryAttemptID: attemptID}
				if tc.isSteer {
					return h.sess.Steer(callCtx, input, guard)
				}
				return h.sess.SendInput(callCtx, input, guard)
			})
			if out.State != domain.DeliveryStateUncertain || out.ErrorCode != "context_canceled" {
				t.Fatalf("expected Uncertain context_canceled after full write, got %+v", out)
			}

			h.release(t)
			waitUntil(t, 2*time.Second, func() bool {
				return len(evidenceForAttempt(t, h.sink, attemptID)) > 0
			})
			assertSingleEvidence(t, evidenceForAttempt(t, h.sink, attemptID), turnID, tc.wantEvidence, tc.wantErrorCode, tc.forbiddenText)

			raw, err := os.ReadFile(h.logPath)
			if err != nil {
				t.Fatalf("read log: %v", err)
			}
			if count := strings.Count(string(raw), `"method":"`+tc.method+`"`); count != 1 {
				t.Fatalf("expected exactly 1 %s request without retransmission, got %d", tc.method, count)
			}
		})
	}
}

func TestCodexLateStartRejectionReleasesUnstartedTurnAndEmitsFailed(t *testing.T) {
	h := startDeliveryHarness(t, "late_turn_start_reject")

	out := h.runCanceledCall(t, nil, func(callCtx context.Context) domain.DeliveryOutcome {
		return h.sess.SendInput(callCtx, domain.TurnInput{TurnID: "local-fail-1", Text: "first"}, domain.DeliveryGuard{
			DeliveryAttemptID: "att-fail-1",
		})
	})
	if out.State != domain.DeliveryStateUncertain {
		t.Fatalf("expected Uncertain after cancel, got %+v", out)
	}
	h.release(t)

	failedEv := waitForTurnStatus(t, h.sink, "local-fail-1", domain.TurnStatusFailed)
	if strings.Contains(string(failedEv.PayloadJSON), fakeCodexStartSecret) {
		t.Fatalf("late turn/start failure event leaked raw RPC error: %s", failedEv.PayloadJSON)
	}
	var payload domain.TurnEventPayload
	if err := json.Unmarshal(failedEv.PayloadJSON, &payload); err != nil {
		t.Fatalf("unmarshal failed turn payload: %v", err)
	}
	if payload.ErrorCode != "rpc_error_-32602" || payload.ErrorMessage != "Codex rejected turn/start" {
		t.Fatalf("unexpected failed turn payload: %+v", payload)
	}

	assertSingleEvidence(t, evidenceForAttempt(t, h.sink, "att-fail-1"), "local-fail-1", domain.DeliveryEvidenceRejected, "rpc_error_-32602", fakeCodexStartSecret)

	// Unstarted turn was released, so a subsequent turn must start cleanly.
	if out := h.sess.SendInput(h.ctx, domain.TurnInput{TurnID: "local-next-2", Text: "second"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected next SendInput Delivered after late rejection release, got %+v", out)
	}
}

func TestCodexLateRPCRejectionAfterTurnStartedKeepsLiveTurn(t *testing.T) {
	h := startDeliveryHarness(t, "late_turn_start_reject_after_started")

	out := h.runCanceledCall(t, func() {
		waitForTurnStatus(t, h.sink, "local-live-1", domain.TurnStatusStarted)
	}, func(callCtx context.Context) domain.DeliveryOutcome {
		return h.sess.SendInput(callCtx, domain.TurnInput{TurnID: "local-live-1", Text: "first"}, domain.DeliveryGuard{
			DeliveryAttemptID: "att-live-1",
		})
	})
	if out.State != domain.DeliveryStateUncertain {
		t.Fatalf("expected Uncertain after cancel, got %+v", out)
	}
	h.release(t)

	// Drive a follow-up steer on the still-live turn to drain stdout past the late RPC error.
	if out := h.sess.Steer(h.ctx, domain.TurnInput{TurnID: "local-live-1", Text: "still-alive"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
		t.Fatalf("expected live turn to remain steerable after contradictory RPC error, got %+v", out)
	}
	if got := evidenceForAttempt(t, h.sink, "att-live-1"); len(got) != 0 {
		t.Fatalf("contradictory RPC error after turn/started must not emit rejected evidence, got %+v", got)
	}
	h.sink.mu.Lock()
	for _, ev := range h.sink.events {
		if ev.Kind == domain.StreamEventKindTurn && ev.TurnID == "local-live-1" && strings.Contains(string(ev.PayloadJSON), `"status":"failed"`) {
			h.sink.mu.Unlock()
			t.Fatalf("contradictory RPC error must not emit terminal failed for live turn: %s", ev.PayloadJSON)
		}
	}
	h.sink.mu.Unlock()
}

func TestCodexLateMismatchedTurnIDsRemainUncertain(t *testing.T) {
	cases := []struct {
		name      string
		scenario  string
		isSteer   bool
		attemptID string
	}{
		{name: "StartMismatchedTurnID", scenario: "late_turn_start_mismatched_ack", attemptID: "att-start-mismatch"},
		{name: "SteerMismatchedTurnID", scenario: "late_steer_mismatched_ack", isSteer: true, attemptID: "att-steer-mismatch"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := startDeliveryHarness(t, tc.scenario)
			if tc.isSteer {
				if out := h.sess.SendInput(h.ctx, domain.TurnInput{TurnID: "local-1", Text: "start"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
					t.Fatalf("SendInput: %+v", out)
				}
			}

			out := h.runCanceledCall(t, func() {
				waitForTurnStatus(t, h.sink, "local-1", domain.TurnStatusCompleted)
			}, func(callCtx context.Context) domain.DeliveryOutcome {
				input := domain.TurnInput{TurnID: "local-1", Text: "payload"}
				guard := domain.DeliveryGuard{DeliveryAttemptID: tc.attemptID}
				if tc.isSteer {
					return h.sess.Steer(callCtx, input, guard)
				}
				return h.sess.SendInput(callCtx, input, guard)
			})
			if out.State != domain.DeliveryStateUncertain {
				t.Fatalf("expected Uncertain after cancel, got %+v", out)
			}
			h.release(t)

			// Start a second turn to drain stdout past the mismatched late response and verify it is unaffected.
			if out := h.sess.SendInput(h.ctx, domain.TurnInput{TurnID: "local-2", Text: "second"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
				t.Fatalf("second SendInput: %+v", out)
			}
			if got := evidenceForAttempt(t, h.sink, tc.attemptID); len(got) != 0 {
				t.Fatalf("mismatched late ID must not emit evidence, got %+v", got)
			}
		})
	}
}

func TestCodexLateStartResponseAfterNextTurn(t *testing.T) {
	cases := []struct {
		name     string
		scenario string
		wantAck  bool
	}{
		{name: "ConfirmedOldTurn", scenario: "late_start_after_next_turn_ack", wantAck: true},
		{name: "ConflictingTurnID", scenario: "late_start_after_next_turn_conflict"},
		{name: "BadFrameDoesNotCloseNewTurn", scenario: "late_start_after_next_turn_bad_frame"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := startDeliveryHarness(t, tc.scenario)

			out := h.runCanceledCall(t, func() {
				waitForTurnStatus(t, h.sink, "local-1", domain.TurnStatusCompleted)
			}, func(callCtx context.Context) domain.DeliveryOutcome {
				return h.sess.SendInput(callCtx, domain.TurnInput{TurnID: "local-1", Text: "first"}, domain.DeliveryGuard{
					DeliveryAttemptID: "att-old-1",
				})
			})
			if out.State != domain.DeliveryStateUncertain {
				t.Fatalf("expected Uncertain after cancel, got %+v", out)
			}

			// Transition to a new turn; the fake server emits turn 1's deferred response
			// right after turn 2 starts.
			if out := h.sess.SendInput(h.ctx, domain.TurnInput{TurnID: "local-2", Text: "second"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
				t.Fatalf("second SendInput: %+v", out)
			}
			// Steering turn 2 drains stdout past turn 1's deferred frame and proves turn 2 stayed live.
			if out := h.sess.Steer(h.ctx, domain.TurnInput{TurnID: "local-2", Text: "steer-new"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
				t.Fatalf("new turn must remain steerable after old turn's late response, got %+v", out)
			}

			if tc.wantAck {
				waitUntil(t, 2*time.Second, func() bool {
					return len(evidenceForAttempt(t, h.sink, "att-old-1")) > 0
				})
				assertSingleEvidence(t, evidenceForAttempt(t, h.sink, "att-old-1"), "local-1", domain.DeliveryEvidenceAcknowledged, "", "")
				return
			}
			if got := evidenceForAttempt(t, h.sink, "att-old-1"); len(got) != 0 {
				t.Fatalf("invalid late response for old turn must not emit evidence, got %+v", got)
			}
		})
	}
}

func TestCodexTurnStartWithoutLocalIDCorrelatesNativeTurn(t *testing.T) {
	t.Run("SyncAck", func(t *testing.T) {
		h := startDeliveryHarness(t, "early_and_dup_steer")
		out := h.sess.SendInput(h.ctx, domain.TurnInput{Text: "no-local-id"}, domain.DeliveryGuard{
			DeliveryAttemptID: "att-no-local-sync",
		})
		if out.State != domain.DeliveryStateDelivered {
			t.Fatalf("SendInput without local ID: %+v", out)
		}
		assertSingleEvidence(t, evidenceForAttempt(t, h.sink, "att-no-local-sync"), "native-turn-1", domain.DeliveryEvidenceAcknowledged, "", "")
	})

	t.Run("LateAckAfterTurnClosed", func(t *testing.T) {
		h := startDeliveryHarness(t, "late_turn_start_ack")
		out := h.runCanceledCall(t, func() {
			waitForTurnStatus(t, h.sink, "native-turn-1", domain.TurnStatusCompleted)
		}, func(callCtx context.Context) domain.DeliveryOutcome {
			return h.sess.SendInput(callCtx, domain.TurnInput{Text: "no-local-id-late"}, domain.DeliveryGuard{
				DeliveryAttemptID: "att-no-local-late",
			})
		})
		if out.State != domain.DeliveryStateUncertain {
			t.Fatalf("expected Uncertain after cancel, got %+v", out)
		}
		h.release(t)
		waitUntil(t, 2*time.Second, func() bool {
			return len(evidenceForAttempt(t, h.sink, "att-no-local-late")) > 0
		})
		assertSingleEvidence(t, evidenceForAttempt(t, h.sink, "att-no-local-late"), "native-turn-1", domain.DeliveryEvidenceAcknowledged, "", "")
	})
}
