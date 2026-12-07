package codex_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
)

type gatedDeliverySink struct {
	*recordingSink
	orderMu       sync.Mutex
	order         []string
	exitCh        chan struct{}
	gateAttemptID string
	enteredGate   chan struct{}
	enteredOnce   sync.Once
	releaseGate   chan struct{}
	releaseOnce   sync.Once
}

func newGatedDeliverySink(gateAttemptID string) *gatedDeliverySink {
	return &gatedDeliverySink{
		recordingSink: newRecordingSink(),
		exitCh:        make(chan struct{}, 1),
		gateAttemptID: gateAttemptID,
		enteredGate:   make(chan struct{}),
		releaseGate:   make(chan struct{}),
	}
}

func (s *gatedDeliverySink) release() {
	s.releaseOnce.Do(func() { close(s.releaseGate) })
}

func (s *gatedDeliverySink) snapshotOrder() []string {
	s.orderMu.Lock()
	defer s.orderMu.Unlock()
	return append([]string(nil), s.order...)
}

func (s *gatedDeliverySink) OnEvent(ctx context.Context, ev domain.NewStreamEvent) error {
	var p domain.TurnEventPayload
	if ev.Kind == domain.StreamEventKindTurn && json.Unmarshal(ev.PayloadJSON, &p) == nil {
		if s.gateAttemptID != "" && p.DeliveryAttemptID == s.gateAttemptID && p.DeliveryEvidence != "" {
			s.enteredOnce.Do(func() { close(s.enteredGate) })
			<-s.releaseGate
		}
		if p.DeliveryEvidence != "" {
			s.orderMu.Lock()
			s.order = append(s.order, "evidence:"+p.DeliveryAttemptID+":"+string(p.DeliveryEvidence))
			s.orderMu.Unlock()
		} else if p.Status != "" {
			s.orderMu.Lock()
			s.order = append(s.order, "turn:"+ev.TurnID+":"+string(p.Status))
			s.orderMu.Unlock()
		}
	}
	return s.recordingSink.OnEvent(ctx, ev)
}

func (s *gatedDeliverySink) OnProcessExit(ctx context.Context, launchAttemptID int64, err error) {
	s.orderMu.Lock()
	s.order = append(s.order, "process_exit")
	s.orderMu.Unlock()
	select {
	case s.exitCh <- struct{}{}:
	default:
	}
	s.recordingSink.OnProcessExit(ctx, launchAttemptID, err)
}

func startGatedDeliverySession(
	t *testing.T,
	scenario string,
	gateAttemptID string,
	lateTimeout time.Duration,
) (context.Context, domain.DriverSession, *gatedDeliverySink, string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)

	dir := t.TempDir()
	markerPath := filepath.Join(dir, "received.marker")
	releasePath := filepath.Join(dir, "release.go")
	sink := newGatedDeliverySink(gateAttemptID)
	t.Cleanup(sink.release)

	drv := codex.New(codex.Config{
		BinaryPath: os.Args[0],
		BaseArgs:   []string{"-test.run=^TestHelperCodexDeliveryProcess$"},
		ExtraEnv: map[string]string{
			"ZAVOD_CODEX_DELIVERY_SCENARIO": scenario,
			"ZAVOD_CODEX_MARKER_FILE":       markerPath,
			"ZAVOD_CODEX_RELEASE_FILE":      releasePath,
		},
		CloseGrace:          100 * time.Millisecond,
		InitTimeout:         5 * time.Second,
		InterruptTimeout:    250 * time.Millisecond,
		LateResponseTimeout: lateTimeout,
		Models:              codex.DefaultModels(),
	})

	sess, err := drv.Start(ctx, domain.LaunchSpec{
		SessionID:       "s-" + scenario,
		LaunchAttemptID: 1,
		WorkspaceDir:    dir,
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start(%s): %v", scenario, err)
	}
	t.Cleanup(func() {
		sink.release()
		_ = sess.Close(context.Background())
	})
	return ctx, sess, sink, markerPath, releasePath
}

func startDeliveryCall(
	t *testing.T,
	ctx context.Context,
	sess domain.DriverSession,
	turnID, attemptID string,
	isSteer bool,
) (<-chan domain.DeliveryOutcome, context.CancelFunc) {
	t.Helper()
	if isSteer {
		if out := sess.SendInput(ctx, domain.TurnInput{TurnID: turnID, Text: "start"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
			t.Fatalf("SendInput: %+v", out)
		}
	}

	callCtx, cancelCall := context.WithCancel(ctx)
	t.Cleanup(cancelCall)
	callDone := make(chan domain.DeliveryOutcome, 1)
	go func() {
		input := domain.TurnInput{TurnID: turnID, Text: "payload"}
		guard := domain.DeliveryGuard{DeliveryAttemptID: attemptID}
		if isSteer {
			callDone <- sess.Steer(callCtx, input, guard)
			return
		}
		callDone <- sess.SendInput(callCtx, input, guard)
	}()
	return callDone, cancelCall
}

func cancelAndAwaitOutcome(
	t *testing.T,
	cancelCall context.CancelFunc,
	callDone <-chan domain.DeliveryOutcome,
	wantState domain.DeliveryState,
) {
	t.Helper()
	cancelCall()
	select {
	case out := <-callDone:
		if out.State != wantState || out.ErrorCode != "context_canceled" {
			t.Fatalf("canceled call outcome=%+v, want state=%s code=context_canceled", out, wantState)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled call did not return timely")
	}
}

func TestCodexDeliveryEvidenceCompletesBeforeOnProcessExit(t *testing.T) {
	cases := []struct {
		name           string
		scenario       string
		isSteer        bool
		late           bool
		wantState      domain.DeliveryState
		wantEvidence   domain.DeliveryEvidence
		wantErrorCode  string
		wantTurnFailed bool
	}{
		{
			name:         "NormalStartAck",
			scenario:     "start_ack_then_exit",
			wantState:    domain.DeliveryStateDelivered,
			wantEvidence: domain.DeliveryEvidenceAcknowledged,
		},
		{
			name:          "NormalStartReject",
			scenario:      "start_reject_then_exit",
			wantState:     domain.DeliveryStateNotSent,
			wantEvidence:  domain.DeliveryEvidenceRejected,
			wantErrorCode: "rpc_error_-32602",
		},
		{
			name:         "NormalSteerAck",
			scenario:     "steer_ack_then_exit",
			isSteer:      true,
			wantState:    domain.DeliveryStateDelivered,
			wantEvidence: domain.DeliveryEvidenceAcknowledged,
		},
		{
			name:         "LateStartAck",
			scenario:     "late_start_ack_then_exit",
			late:         true,
			wantState:    domain.DeliveryStateUncertain,
			wantEvidence: domain.DeliveryEvidenceAcknowledged,
		},
		{
			name:           "LateStartReject",
			scenario:       "late_start_reject_then_exit",
			late:           true,
			wantState:      domain.DeliveryStateUncertain,
			wantEvidence:   domain.DeliveryEvidenceRejected,
			wantErrorCode:  "rpc_error_-32602",
			wantTurnFailed: true,
		},
		{
			name:         "LateSteerAck",
			scenario:     "late_steer_ack_then_exit",
			isSteer:      true,
			late:         true,
			wantState:    domain.DeliveryStateUncertain,
			wantEvidence: domain.DeliveryEvidenceAcknowledged,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const turnID = "local-exit-turn-1"
			const attemptID = "att-exit-order-1"

			ctx, sess, sink, markerPath, releasePath := startGatedDeliverySession(t, tc.scenario, attemptID, 0)
			callDone, cancelCall := startDeliveryCall(t, ctx, sess, turnID, attemptID, tc.isSteer)

			if tc.late {
				waitForFile(t, markerPath, 2*time.Second)
				cancelAndAwaitOutcome(t, cancelCall, callDone, tc.wantState)
				if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
					t.Fatalf("write release: %v", err)
				}
			}

			select {
			case <-sink.enteredGate:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for delivery evidence OnEvent to enter gate")
			}

			// The fake CLI exited right after writing the RPC response. Calling Close
			// while OnEvent is held proves both that transport close is never blocked
			// by sink processing and that waitLoop has reached handleProcessExit.
			closeCtx, cancelClose := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancelClose()
			if err := sess.Close(closeCtx); err != nil {
				t.Fatalf("Close blocked or failed while sink was held: %v", err)
			}

			select {
			case <-sink.exitCh:
				t.Fatal("OnProcessExit overtook held delivery evidence OnEvent")
			case <-time.After(50 * time.Millisecond):
			}

			sink.release()

			select {
			case <-sink.exitCh:
			case <-time.After(2 * time.Second):
				t.Fatal("OnProcessExit did not fire after releasing sink")
			}

			if !tc.late {
				select {
				case out := <-callDone:
					if out.State != tc.wantState {
						t.Fatalf("call outcome=%+v, want state=%s", out, tc.wantState)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("call did not return after releasing sink")
				}
			}

			assertSingleEvidence(t, evidenceForAttempt(t, sink.recordingSink, attemptID), turnID, tc.wantEvidence, tc.wantErrorCode, "")

			order := sink.snapshotOrder()
			evTag := "evidence:" + attemptID + ":" + string(tc.wantEvidence)
			evIdx := slices.Index(order, evTag)
			exitIdx := slices.Index(order, "process_exit")
			if evIdx < 0 || exitIdx < 0 || evIdx >= exitIdx {
				t.Fatalf("expected %q before process_exit, got order=%v", evTag, order)
			}
			if tc.wantTurnFailed {
				failTag := "turn:" + turnID + ":failed"
				failIdx := slices.Index(order, failTag)
				if failIdx < 0 || failIdx >= exitIdx {
					t.Fatalf("expected %q before process_exit, got order=%v", failTag, order)
				}
			}
		})
	}
}

func TestCodexSilentExitWithoutResponseCompletesPromptly(t *testing.T) {
	cases := []struct {
		name     string
		scenario string
		isSteer  bool
		late     bool
	}{
		{name: "StartNormal", scenario: "start_silent_exit"},
		{name: "StartLate", scenario: "start_silent_exit", late: true},
		{name: "SteerNormal", scenario: "steer_silent_exit", isSteer: true},
		{name: "SteerLate", scenario: "steer_silent_exit", isSteer: true, late: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const turnID = "local-silent-1"
			const attemptID = "att-silent-1"

			ctx, sess, sink, markerPath, releasePath := startGatedDeliverySession(t, tc.scenario, "", 0)
			callDone, cancelCall := startDeliveryCall(t, ctx, sess, turnID, attemptID, tc.isSteer)

			waitForFile(t, markerPath, 2*time.Second)
			if tc.late {
				cancelAndAwaitOutcome(t, cancelCall, callDone, domain.DeliveryStateUncertain)
			}

			if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
				t.Fatalf("write release: %v", err)
			}

			// Under -race, both the helper and watchdog run the instrumented test binary
			// and exit sequentially with ~1s race-runtime teardown each. Default
			// LateResponseTimeout is 5m (>10s), so this bound still distinguishes exit
			// handling from late-observation timeout expiry.
			select {
			case <-sink.exitCh:
			case <-time.After(10 * time.Second):
				t.Fatal("OnProcessExit did not fire promptly on silent exit without response")
			}

			if !tc.late {
				select {
				case out := <-callDone:
					if out.State != domain.DeliveryStateUncertain {
						t.Fatalf("normal call outcome=%+v, want Uncertain", out)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("normal call did not return on silent exit")
				}
			}

			if got := evidenceForAttempt(t, sink.recordingSink, attemptID); len(got) != 0 {
				t.Fatalf("silent exit without response must not publish delivery evidence, got %+v", got)
			}
		})
	}
}

func TestCodexOutcomeTrackingReleasedOnTimeoutAndWriteFailure(t *testing.T) {
	t.Run("ActiveTurnRetainsLateReplyBeyondWindow", func(t *testing.T) {
		ctx, sess, sink, markerPath, releasePath := startGatedDeliverySession(t, "late_steer_active_ack", "", 60*time.Millisecond)
		done, cancelCall := startDeliveryCall(t, ctx, sess, "local-active-1", "att-active-1", true)

		waitForFile(t, markerPath, 2*time.Second)
		cancelAndAwaitOutcome(t, cancelCall, done, domain.DeliveryStateUncertain)

		// Hold longer than LateResponseTimeout while the turn stays active.
		time.Sleep(120 * time.Millisecond)

		if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
			t.Fatalf("write release: %v", err)
		}
		waitUntil(t, 2*time.Second, func() bool {
			return len(evidenceForAttempt(t, sink.recordingSink, "att-active-1")) > 0
		})
		assertSingleEvidence(t, evidenceForAttempt(t, sink.recordingSink, "att-active-1"), "local-active-1", domain.DeliveryEvidenceAcknowledged, "", "")

		if err := sess.Close(ctx); err != nil {
			t.Fatalf("Close: %v", err)
		}
		select {
		case <-sink.exitCh:
		case <-time.After(2 * time.Second):
			t.Fatal("OnProcessExit did not fire promptly after late active-turn ack")
		}
	})

	t.Run("PostTurnTimeoutReleasesBeforeExit", func(t *testing.T) {
		ctx, sess, sink, markerPath, _ := startGatedDeliverySession(t, "late_steer_never_responds", "", 60*time.Millisecond)
		done, cancelCall := startDeliveryCall(t, ctx, sess, "local-to-1", "att-timeout-1", true)

		waitForFile(t, markerPath, 2*time.Second)
		waitForTurnStatus(t, sink.recordingSink, "local-to-1", domain.TurnStatusCompleted)
		cancelAndAwaitOutcome(t, cancelCall, done, domain.DeliveryStateUncertain)

		// Allow LateResponseTimeout to expire after turn completion while the CLI stays alive.
		time.Sleep(120 * time.Millisecond)

		if err := sess.Close(ctx); err != nil {
			t.Fatalf("Close: %v", err)
		}
		select {
		case <-sink.exitCh:
		case <-time.After(2 * time.Second):
			t.Fatal("OnProcessExit did not fire promptly after post-turn late observation timeout")
		}
		if got := evidenceForAttempt(t, sink.recordingSink, "att-timeout-1"); len(got) != 0 {
			t.Fatalf("timed out late steer must not emit evidence, got %+v", got)
		}
	})

	t.Run("WriteFailureAndPostExitCallsReleaseCleanly", func(t *testing.T) {
		ctx, sess, sink, _, _ := startGatedDeliverySession(t, "early_and_dup_steer", "", 0)

		rejected := sess.SendInput(ctx, domain.TurnInput{TurnID: "local-wf-0", Text: "blocked"}, domain.DeliveryGuard{
			DeliveryAttemptID: "att-wf-start",
			BeforeWrite:       func() error { return domain.ErrQueuePaused },
		})
		if rejected.State != domain.DeliveryStateNotSent || rejected.ErrorCode != "queue_paused" {
			t.Fatalf("rejected SendInput=%+v, want NotSent queue_paused", rejected)
		}

		if out := sess.SendInput(ctx, domain.TurnInput{TurnID: "local-wf-1", Text: "start"}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
			t.Fatalf("SendInput: %+v", out)
		}
		rejectedSteer := sess.Steer(ctx, domain.TurnInput{TurnID: "local-wf-1", Text: "blocked steer"}, domain.DeliveryGuard{
			DeliveryAttemptID: "att-wf-steer",
			BeforeWrite:       func() error { return domain.ErrQueuePaused },
		})
		if rejectedSteer.State != domain.DeliveryStateNotSent || rejectedSteer.ErrorCode != "queue_paused" {
			t.Fatalf("rejected Steer=%+v, want NotSent queue_paused", rejectedSteer)
		}

		if err := sess.Close(ctx); err != nil {
			t.Fatalf("Close: %v", err)
		}
		select {
		case <-sink.exitCh:
		case <-time.After(2 * time.Second):
			t.Fatal("OnProcessExit did not fire promptly after write failures")
		}

		postStart := sess.SendInput(ctx, domain.TurnInput{TurnID: "local-post", Text: "after exit"}, domain.DeliveryGuard{DeliveryAttemptID: "att-post-start"})
		if postStart.State != domain.DeliveryStateNotSent || postStart.ErrorCode != "transport_closed" {
			t.Fatalf("post-exit SendInput=%+v, want NotSent transport_closed", postStart)
		}
		if got := evidenceForAttempt(t, sink.recordingSink, "att-wf-start"); len(got) != 0 {
			t.Fatalf("rejected start must not emit evidence, got %+v", got)
		}
		if got := evidenceForAttempt(t, sink.recordingSink, "att-wf-steer"); len(got) != 0 {
			t.Fatalf("rejected steer must not emit evidence, got %+v", got)
		}
	})
}
