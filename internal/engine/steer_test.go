package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func steerTextPtr(s string) *string { return &s }

func TestEngineSteerSessionReceiptFirstTurnGuardAndEarlyEvidence(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		mu         sync.Mutex
		sinks      []domain.DriverEventSink
		activeTurn string
		steerCalls atomic.Int32
		steered    []domain.TurnInput
		resolveErr error
	)

	ws := &mockWorkspace{
		resolveHook: func(_ context.Context, _, id string) (domain.AttachmentRef, []byte, error) {
			mu.Lock()
			err := resolveErr
			mu.Unlock()
			if err != nil {
				return domain.AttachmentRef{}, nil, err
			}
			return domain.AttachmentRef{
				ID: id, Name: "a.txt", RelativePath: "uploads/" + id + "-a.txt", MimeType: "text/plain", SizeBytes: 3,
			}, nil, nil
		},
	}

	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex", SupportsSteer: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(5101, "native-steer", sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 5101, PGID: 5101,
			}); err != nil {
				return nil, err
			}
			mu.Lock()
			sinks = append(sinks, sink)
			mu.Unlock()
			ds.sendHook = func(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				if err := guard.BeforeWrite(); err != nil {
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
				}
				mu.Lock()
				activeTurn = input.TurnID
				mu.Unlock()
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			ds.steerHook = func(steerCtx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				steerCalls.Add(1)
				if err := guard.BeforeWrite(); err != nil {
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "guard_rejected", Err: err}
				}
				// Emit early delivery evidence before FinishDelivery commits.
				ev, err := domain.NewDeliveryEvidenceEvent(input.TurnID, guard.DeliveryAttemptID, domain.DeliveryEvidenceWritten, "")
				if err != nil {
					t.Errorf("NewDeliveryEvidenceEvent: %v", err)
					return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain}
				}
				if err := sink.OnEvent(steerCtx, ev); err != nil {
					t.Errorf("sink.OnEvent: %v", err)
				}
				mu.Lock()
				steered = append(steered, input)
				mu.Unlock()
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			return ds, nil
		},
	}

	st := newMockStore("node-steer", "epoch-steer")
	eng, err := engine.New(engine.Config{
		Store: st, Workspace: ws, Drivers: map[string]domain.HarnessDriver{"codex": drv}, ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	// NodeInfo advertises SupportsGuardedDelivery independently of harness capabilities.
	info, err := eng.NodeInfo(ctx)
	if err != nil || !info.SupportsGuardedDelivery {
		t.Fatalf("NodeInfo = %+v (%v), want SupportsGuardedDelivery=true", info, err)
	}

	sess := createUniqueTestSession(t, eng, "codex", "create-steer-1", "Steer Session")

	// No active turn -> 409 Conflict; does not start a turn or call driver.
	if _, err := eng.SteerSession(ctx, domain.SteerSessionCmd{
		CommandID: "steer-no-turn", SessionID: sess.ID, ExpectedTurnID: "turn-missing", Text: steerTextPtr("nope"),
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("steer without active turn err = %v, want ErrConflict", err)
	}
	if steerCalls.Load() != 0 {
		t.Fatalf("steerCalls = %d, want 0", steerCalls.Load())
	}

	// Start turn-1 via direct send.
	sendRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "send-1", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "start work",
	})
	if err != nil || sendRes.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SubmitInput(send): %+v (%v)", sendRes, err)
	}
	mu.Lock()
	turn1 := activeTurn
	sink1 := sinks[0]
	mu.Unlock()
	if turn1 == "" {
		t.Fatal("expected active turn ID")
	}

	// Wrong expectedTurnId -> 409 Conflict, 0 driver steer calls.
	if _, err := eng.SteerSession(ctx, domain.SteerSessionCmd{
		CommandID: "steer-wrong-turn", SessionID: sess.ID, ExpectedTurnID: "other-turn", Text: steerTextPtr("wrong"),
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("steer wrong turn err = %v, want ErrConflict", err)
	}
	// Empty or whitespace-only text without attachments -> 400 Bad Request, 0 driver steer calls.
	for i, blank := range []string{"", "   \t\n "} {
		if _, err := eng.SteerSession(ctx, domain.SteerSessionCmd{
			CommandID: "steer-blank-" + string(rune('a'+i)), SessionID: sess.ID, ExpectedTurnID: turn1, Text: steerTextPtr(blank),
		}); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("steer blank text %q err = %v, want ErrBadRequest", blank, err)
		}
	}
	// Promoting an empty legacy queued message without attachments -> 400 Bad Request, row not consumed, 0 driver calls.
	emptyEnq, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "enq-empty-legacy", SessionID: sess.ID, Mode: domain.InputModeQueue, Text: "   ",
	})
	if err != nil || emptyEnq.QueuedMessage == nil {
		t.Fatalf("enqueue empty legacy: %+v (%v)", emptyEnq, err)
	}
	if _, err := eng.SteerSession(ctx, domain.SteerSessionCmd{
		CommandID:      "steer-promote-empty",
		SessionID:      sess.ID,
		ExpectedTurnID: turn1,
		QueuedMessage:  &domain.SteerQueuedMessageRef{ID: emptyEnq.QueuedMessage.ID, Version: 1},
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("promote empty queued message err = %v, want ErrBadRequest", err)
	}
	if _, err := st.GetQueuedMessage(ctx, sess.ID, emptyEnq.QueuedMessage.ID); err != nil {
		t.Fatalf("empty queued message must not be consumed: %v", err)
	}
	if err := eng.DeleteQueuedMessageVersion(ctx, sess.ID, emptyEnq.QueuedMessage.ID, 1); err != nil {
		t.Fatalf("cleanup empty queued message: %v", err)
	}
	if steerCalls.Load() != 0 {
		t.Fatalf("steerCalls = %d, want 0", steerCalls.Load())
	}

	// Attachment-only direct steer (no text) succeeds and delivers to driver.
	attOnlyRes, err := eng.SteerSession(ctx, domain.SteerSessionCmd{
		CommandID:      "steer-att-only",
		SessionID:      sess.ID,
		ExpectedTurnID: turn1,
		Attachments:    []domain.AttachmentRef{{ID: "att-direct-only"}},
	})
	if err != nil || !attOnlyRes.Accepted || attOnlyRes.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SteerSession(attachment-only) = %+v (%v)", attOnlyRes, err)
	}
	if steerCalls.Load() != 1 {
		t.Fatalf("steerCalls after attachment-only = %d, want 1", steerCalls.Load())
	}
	mu.Lock()
	if len(steered) != 1 || steered[0].Text != "" || len(steered[0].Attachments) != 1 || steered[0].Attachments[0].ID != "att-direct-only" {
		mu.Unlock()
		t.Fatalf("unexpected attachment-only steer input: %+v", steered)
	}
	steered = nil
	mu.Unlock()
	steerCalls.Store(0)

	// Subscribe before promoting a queued message so we verify strict seq order of queue.deleted -> message -> evidence -> finish.
	sub, err := eng.SubscribeSession(ctx, sess.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	// Enqueue an item with an attachment and promote it into turn1.
	enqRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID:   "enq-1",
		SessionID:   sess.ID,
		Mode:        domain.InputModeQueue,
		Text:        "promoted steer text",
		Attachments: []domain.AttachmentRef{{ID: "att-1"}},
	})
	if err != nil || enqRes.QueuedMessage == nil {
		t.Fatalf("enqueue: %+v (%v)", enqRes, err)
	}
	promoteCmd := domain.SteerSessionCmd{
		CommandID:      "steer-promote-1",
		SessionID:      sess.ID,
		ExpectedTurnID: turn1,
		QueuedMessage:  &domain.SteerQueuedMessageRef{ID: enqRes.QueuedMessage.ID, Version: 1},
	}
	promoteRes, err := eng.SteerSession(ctx, promoteCmd)
	if err != nil || !promoteRes.Accepted || promoteRes.Replayed || promoteRes.Mode != domain.InputModeSteer ||
		promoteRes.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("SteerSession(promote) = %+v (%v)", promoteRes, err)
	}
	if steerCalls.Load() != 1 {
		t.Fatalf("steerCalls = %d, want 1", steerCalls.Load())
	}
	mu.Lock()
	gotSteered := append([]domain.TurnInput(nil), steered...)
	mu.Unlock()
	if len(gotSteered) != 1 || gotSteered[0].TurnID != turn1 || gotSteered[0].Text != "promoted steer text" ||
		len(gotSteered[0].Attachments) != 1 || gotSteered[0].Attachments[0].ID != "att-1" {
		t.Fatalf("unexpected driver steer input: %+v", gotSteered)
	}

	// Verify live event ordering: queue(enqueued) -> queue(deleted) -> message(steer) -> turn(written evidence) -> turn(delivered).
	var got []domain.StreamEvent
	deadline := time.After(2 * time.Second)
	for len(got) < 5 {
		select {
		case ev := <-sub.Events():
			got = append(got, ev)
		case <-deadline:
			t.Fatalf("timed out waiting for 5 events, got %d", len(got))
		}
	}
	for i := 1; i < len(got); i++ {
		if got[i].Seq <= got[i-1].Seq {
			t.Fatalf("events out of seq order: %d then %d", got[i-1].Seq, got[i].Seq)
		}
	}
	if got[1].Kind != domain.StreamEventKindQueue || got[2].Kind != domain.StreamEventKindMessage ||
		got[3].Kind != domain.StreamEventKindTurn || got[4].Kind != domain.StreamEventKindTurn {
		t.Fatalf("unexpected event kinds: %v %v %v %v", got[1].Kind, got[2].Kind, got[3].Kind, got[4].Kind)
	}
	var msgEv domain.MessageEventPayload
	if err := json.Unmarshal(got[2].PayloadJSON, &msgEv); err != nil {
		t.Fatal(err)
	}
	if msgEv.InputMode != domain.InputModeSteer || msgEv.CommandID != "steer-promote-1" || msgEv.QueueMessageID != enqRes.QueuedMessage.ID {
		t.Fatalf("unexpected promoted message event: %+v", msgEv)
	}

	// Complete turn1 and break attachment resolution: receipt replay MUST still succeed (receipt checked before turn/queue/file/driver).
	emitTurnCompleted(t, sink1, sess.ID)
	mu.Lock()
	resolveErr = domain.ErrForbidden
	mu.Unlock()

	replay, err := eng.SteerSession(ctx, promoteCmd)
	if err != nil || !replay.Replayed || replay.DeliveryAttemptID != promoteRes.DeliveryAttemptID || replay.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("replay after turn completion and missing attachment = %+v (%v)", replay, err)
	}
	if steerCalls.Load() != 1 {
		t.Fatalf("replay must not call driver again: steerCalls=%d", steerCalls.Load())
	}

	// Same Idempotency-Key with different expectedTurnId conflicts even after turn changed.
	conflictCmd := promoteCmd
	conflictCmd.ExpectedTurnID = "turn-2"
	if _, err := eng.SteerSession(ctx, conflictCmd); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonIdempotencyKeyConflict {
		t.Fatalf("conflict after turn change err = %v, want idempotency_key_conflict", err)
	}
}

func TestEngineSteerSessionStopSupersedesDuringUploadResolution(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resolving := make(chan struct{})
	unblock := make(chan struct{})
	release := sync.OnceFunc(func() { close(unblock) })
	defer release()

	ws := &mockWorkspace{
		resolveHook: func(rCtx context.Context, _, id string) (domain.AttachmentRef, []byte, error) {
			select {
			case <-resolving:
			default:
				close(resolving)
			}
			select {
			case <-unblock:
				return domain.AttachmentRef{ID: id, RelativePath: "uploads/" + id + "-f.txt", SizeBytes: 2}, nil, nil
			case <-rCtx.Done():
				return domain.AttachmentRef{}, nil, rCtx.Err()
			}
		},
	}

	var activeTurn string
	var mu sync.Mutex
	var steerCalls atomic.Int32
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex", SupportsSteer: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(5201+int(spec.LaunchAttemptID), "native-stop", sink)
			if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
				return nil, err
			}
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				mu.Lock()
				activeTurn = input.TurnID
				mu.Unlock()
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			ds.steerHook = func(_ context.Context, _ domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				steerCalls.Add(1)
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			return ds, nil
		},
	}

	st := newMockStore("node-stop", "epoch-stop")
	eng, err := engine.New(engine.Config{
		Store: st, Workspace: ws, Drivers: map[string]domain.HarnessDriver{"codex": drv}, ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createUniqueTestSession(t, eng, "codex", "create-steer-stop", "Steer Stop")
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "send-1", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "go",
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	turn1 := activeTurn
	mu.Unlock()

	errCh := make(chan error, 1)
	go func() {
		_, err := eng.SteerSession(ctx, domain.SteerSessionCmd{
			CommandID:      "steer-stop-1",
			SessionID:      sess.ID,
			ExpectedTurnID: turn1,
			Text:           steerTextPtr("late steer"),
			Attachments:    []domain.AttachmentRef{{ID: "att-slow"}},
		})
		errCh <- err
	}()

	select {
	case <-resolving:
	case <-ctx.Done():
		t.Fatal("timed out waiting for upload resolution")
	}
	if err := eng.StopSession(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	release()

	if err := <-errCh; !errors.Is(err, domain.ErrLaunchSuperseded) {
		t.Fatalf("steer superseded by Stop err = %v, want ErrLaunchSuperseded", err)
	}
	if steerCalls.Load() != 0 {
		t.Fatalf("steerCalls = %d, want 0", steerCalls.Load())
	}
}

func TestEngineSteerSessionRejectsAnalysisOnlyBeforeDelivery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		mu         sync.Mutex
		activeTurn string
		steerCalls atomic.Int32
	)
	drv := &mockDriver{
		name: "pi",
		caps: domain.Capabilities{Harness: "pi", SupportsSteer: true},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(5301, "native-analysis-steer", sink)
			if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
				return nil, err
			}
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				mu.Lock()
				activeTurn = input.TurnID
				mu.Unlock()
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			ds.steerHook = func(_ context.Context, _ domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				steerCalls.Add(1)
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			return ds, nil
		},
	}

	st := newMockStore("node-analysis-steer", "epoch-analysis-steer")
	eng, err := engine.New(engine.Config{
		Store: st, Workspace: &mockWorkspace{}, Drivers: map[string]domain.HarnessDriver{"pi": drv}, ProcessKiller: &mockKiller{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess := createUniqueTestSession(t, eng, "pi", "create-analysis-steer", "Analysis Steer")
	st.mu.Lock()
	restricted := st.sessions[sess.ID]
	restricted.Analysis = &domain.AnalysisTarget{ModelID: "local/model", ThinkingLevel: "off"}
	st.sessions[sess.ID] = restricted
	st.mu.Unlock()

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "send-analysis-1", SessionID: sess.ID, Mode: domain.InputModeSend, Text: "manual start",
	}); err != nil {
		t.Fatal(err)
	}
	enq, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "queue-analysis-1", SessionID: sess.ID, Mode: domain.InputModeQueue, Text: "follow-up",
	})
	if err != nil || enq.QueuedMessage == nil {
		t.Fatalf("enqueue while running: %+v (%v)", enq, err)
	}
	mu.Lock()
	turnID := activeTurn
	mu.Unlock()

	st.mu.Lock()
	attemptsBefore := len(st.attempts)
	eventsBefore := len(st.events[sess.ID])
	receiptsBefore := len(st.receipts)
	st.mu.Unlock()

	if _, err := eng.SteerSession(ctx, domain.SteerSessionCmd{
		CommandID:      "steer-analysis-direct",
		SessionID:      sess.ID,
		ExpectedTurnID: turnID,
		Text:           steerTextPtr("direct steer"),
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("direct steer on analysis-only session err = %v, want ErrForbidden", err)
	}

	if _, err := eng.SteerSession(ctx, domain.SteerSessionCmd{
		CommandID:      "steer-analysis-promote",
		SessionID:      sess.ID,
		ExpectedTurnID: turnID,
		QueuedMessage:  &domain.SteerQueuedMessageRef{ID: enq.QueuedMessage.ID, Version: enq.QueuedMessage.Version},
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("queued promote steer on analysis-only session err = %v, want ErrForbidden", err)
	}

	if steerCalls.Load() != 0 {
		t.Fatalf("steerCalls = %d, want 0", steerCalls.Load())
	}
	st.mu.Lock()
	attemptsAfter := len(st.attempts)
	eventsAfter := len(st.events[sess.ID])
	receiptsAfter := len(st.receipts)
	st.mu.Unlock()
	if attemptsAfter != attemptsBefore || eventsAfter != eventsBefore || receiptsAfter != receiptsBefore {
		t.Fatalf("forbidden steer mutated state: attempts %d->%d, events %d->%d, receipts %d->%d",
			attemptsBefore, attemptsAfter, eventsBefore, eventsAfter, receiptsBefore, receiptsAfter)
	}
	if _, err := st.GetQueuedMessage(ctx, sess.ID, enq.QueuedMessage.ID); err != nil {
		t.Fatalf("queued message was consumed by forbidden steer: %v", err)
	}
}
