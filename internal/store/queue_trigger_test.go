package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestEditOversizedMessageUpdatesExactlyOneQueueRowAmong500Rows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	_, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-500",
		Title:     "Trigger Test",
		Harness:   "pi",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	const totalRows = 500
	var targetID string
	for i := range totalRows {
		msg, receipt, ev, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
			CommandID: fmt.Sprintf("cmd-%03d", i),
			BodyHash:  fmt.Sprintf("hash-%03d", i),
			SessionID: "sess-500",
			Text:      fmt.Sprintf("message-%03d", i),
		})
		if err != nil {
			t.Fatalf("EnqueueMessage %d: %v", i, err)
		}
		if receipt != nil || ev == nil {
			t.Fatalf("expected fresh enqueue result for %d: receipt=%v ev=%v", i, receipt, ev)
		}
		if i == 250 {
			targetID = msg.ID
		}
	}

	if _, err := s.writer.ExecContext(ctx, "UPDATE queued_messages SET state = 'oversized' WHERE id = ?", targetID); err != nil {
		t.Fatalf("seed oversized message: %v", err)
	}

	// Install SQLite AFTER UPDATE trigger on queued_messages.
	if _, err := s.writer.ExecContext(ctx, `
		CREATE TABLE _test_queue_update_audit (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			msg_id TEXT NOT NULL
		);
		CREATE TRIGGER _trg_queued_messages_after_update
		AFTER UPDATE ON queued_messages
		BEGIN
			INSERT INTO _test_queue_update_audit(msg_id) VALUES (NEW.id);
		END;
	`); err != nil {
		t.Fatalf("create audit trigger: %v", err)
	}

	updated, ev, err := s.UpdateQueuedMessage(ctx, "sess-500", targetID, "edited-250")
	if err != nil {
		t.Fatalf("UpdateQueuedMessage: %v", err)
	}
	if updated.Text != "edited-250" || updated.Version != 2 || updated.IntakeCommandID != "cmd-250" ||
		updated.State != domain.QueuedMessageStateQueued {
		t.Fatalf("unexpected updated queued message: %+v", updated)
	}
	if ev.Kind != domain.StreamEventKindQueue {
		t.Fatalf("expected queue StreamEvent, got %+v", ev)
	}

	var triggerCount int
	if err := s.readers.QueryRowContext(ctx, "SELECT COUNT(*) FROM _test_queue_update_audit").Scan(&triggerCount); err != nil {
		t.Fatalf("query trigger audit count: %v", err)
	}
	if triggerCount != 1 {
		t.Fatalf("expected EXACTLY 1 AFTER UPDATE trigger firing among %d rows, got %d", totalRows, triggerCount)
	}

	var updatedRowID string
	if err := s.readers.QueryRowContext(ctx, "SELECT msg_id FROM _test_queue_update_audit LIMIT 1").Scan(&updatedRowID); err != nil {
		t.Fatalf("query audited msg_id: %v", err)
	}
	if updatedRowID != targetID {
		t.Fatalf("expected audited msg_id=%q, got %q", targetID, updatedRowID)
	}
}

func TestQueueEditReplayClaimAndAllFinishDeliveryBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	_, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-q",
		Title:     "Queue Lifecycle",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. Enqueue A, edit A -> B, replay original Enqueue A -> returns acceptance receipt for A.
	msgA, receipt, ev, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "intake-A",
		BodyHash:  "hash-A",
		SessionID: "sess-q",
		Text:      "A",
	})
	if err != nil || receipt != nil || ev == nil {
		t.Fatalf("Enqueue A: msg=%+v receipt=%v ev=%v err=%v", msgA, receipt, ev, err)
	}

	msgB, _, err := s.UpdateQueuedMessage(ctx, "sess-q", msgA.ID, "B")
	if err != nil {
		t.Fatalf("UpdateQueuedMessage A->B: %v", err)
	}
	if msgB.Version != 2 || msgB.IntakeCommandID != "intake-A" || msgB.Text != "B" {
		t.Fatalf("unexpected msgB: %+v", msgB)
	}

	replayedMsg, replayedReceipt, replayedEv, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "intake-A",
		BodyHash:  "hash-A",
		SessionID: "sess-q",
		Text:      "A",
	})
	if err != nil {
		t.Fatalf("Enqueue A replay: %v", err)
	}
	if replayedReceipt == nil || replayedEv != nil || replayedMsg.Text != "A" || replayedMsg.Version != 1 {
		t.Fatalf("expected original A acceptance receipt on replay, got msg=%+v receipt=%+v ev=%+v", replayedMsg, replayedReceipt, replayedEv)
	}

	if _, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "intake-A",
		BodyHash:  "hash-other",
		SessionID: "sess-q",
		Text:      "X",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on intake body_hash mismatch, got %v", err)
	}

	// 2. Paused queue returns nil from ClaimNextQueuedForDispatch.
	if _, err := s.SetQueuePaused(ctx, "sess-q", true); err != nil {
		t.Fatalf("SetQueuePaused(true): %v", err)
	}
	lease, err := s.ClaimNextQueuedForDispatch(ctx, "sess-q")
	if err != nil || lease != nil {
		t.Fatalf("expected nil lease when paused, got lease=%+v err=%v", lease, err)
	}

	// 3. Unpause -> claims version B, cannot claim same row twice.
	if _, err := s.SetQueuePaused(ctx, "sess-q", false); err != nil {
		t.Fatalf("SetQueuePaused(false): %v", err)
	}
	lease, err = s.ClaimNextQueuedForDispatch(ctx, "sess-q")
	if err != nil || lease == nil {
		t.Fatalf("ClaimNextQueuedForDispatch: lease=%+v err=%v", lease, err)
	}
	if lease.Message.ID != msgA.ID || lease.Message.Text != "B" || lease.Message.Version != 2 || lease.Message.State != domain.QueuedMessageStateDispatching {
		t.Fatalf("unexpected claimed lease: %+v", lease)
	}

	secondClaim, err := s.ClaimNextQueuedForDispatch(ctx, "sess-q")
	if err != nil || secondClaim != nil {
		t.Fatalf("expected nil on second claim of same dispatching row, got %+v err=%v", secondClaim, err)
	}

	// Updating or deleting a dispatching row must return ErrConflict.
	if _, _, err := s.UpdateQueuedMessage(ctx, "sess-q", msgA.ID, "C"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict updating dispatching row, got %v", err)
	}
	if _, err := s.DeleteQueuedMessage(ctx, "sess-q", msgA.ID); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict deleting dispatching row, got %v", err)
	}

	// 4a. FinishDelivery(not_sent) while unpaused -> returns to 'queued'.
	if _, err := s.FinishDelivery(ctx, lease.AttemptID, domain.DeliveryStateNotSent, "aborted"); err != nil {
		t.Fatalf("FinishDelivery(not_sent unpaused): %v", err)
	}
	snap, err := s.ReadSessionSnapshot(ctx, "sess-q")
	if err != nil || len(snap.Queue) != 1 || snap.Queue[0].State != domain.QueuedMessageStateQueued {
		t.Fatalf("expected queued after not_sent while unpaused, got %+v err=%v", snap.Queue, err)
	}

	// 4b. Claim again, pause session, then FinishDelivery(not_sent) -> returns to 'paused'.
	lease2, err := s.ClaimNextQueuedForDispatch(ctx, "sess-q")
	if err != nil || lease2 == nil {
		t.Fatalf("Claim #2: lease=%+v err=%v", lease2, err)
	}
	if _, err := s.SetQueuePaused(ctx, "sess-q", true); err != nil {
		t.Fatalf("SetQueuePaused(true): %v", err)
	}
	if _, err := s.FinishDelivery(ctx, lease2.AttemptID, domain.DeliveryStateNotSent, "stopped"); err != nil {
		t.Fatalf("FinishDelivery(not_sent paused): %v", err)
	}
	snap, err = s.ReadSessionSnapshot(ctx, "sess-q")
	if err != nil || len(snap.Queue) != 1 || snap.Queue[0].State != domain.QueuedMessageStatePaused {
		t.Fatalf("expected paused after not_sent while paused, got %+v err=%v", snap.Queue, err)
	}

	// Resume queue transitions paused -> queued so Claim succeeds again.
	if _, err := s.SetQueuePaused(ctx, "sess-q", false); err != nil {
		t.Fatalf("SetQueuePaused(false): %v", err)
	}
	lease3, err := s.ClaimNextQueuedForDispatch(ctx, "sess-q")
	if err != nil || lease3 == nil {
		t.Fatalf("Claim #3 after resume: lease=%+v err=%v", lease3, err)
	}

	// 4c. FinishDelivery(delivered) -> deletes row from queued_messages.
	if _, err := s.FinishDelivery(ctx, lease3.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatalf("FinishDelivery(delivered): %v", err)
	}
	snap, err = s.ReadSessionSnapshot(ctx, "sess-q")
	if err != nil || len(snap.Queue) != 0 {
		t.Fatalf("expected empty queue after delivered, got %+v err=%v", snap.Queue, err)
	}

	// 4d. FinishDelivery(uncertain) -> transitions queued message to 'uncertain' and sets HasUncertain.
	msgU, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "intake-U",
		BodyHash:  "hash-U",
		SessionID: "sess-q",
		Text:      "uncertain-msg",
	})
	if err != nil {
		t.Fatalf("Enqueue U: %v", err)
	}
	leaseU, err := s.ClaimNextQueuedForDispatch(ctx, "sess-q")
	if err != nil || leaseU == nil || leaseU.Message.ID != msgU.ID {
		t.Fatalf("Claim U: lease=%+v err=%v", leaseU, err)
	}
	if _, err := s.FinishDelivery(ctx, leaseU.AttemptID, domain.DeliveryStateUncertain, "eof"); err != nil {
		t.Fatalf("FinishDelivery(uncertain): %v", err)
	}
	snap, err = s.ReadSessionSnapshot(ctx, "sess-q")
	if err != nil || len(snap.Queue) != 1 || snap.Queue[0].State != domain.QueuedMessageStateUncertain || !snap.Session.HasUncertain {
		t.Fatalf("expected uncertain queue row and HasUncertain=true, got queue=%+v sess=%+v err=%v", snap.Queue, snap.Session, err)
	}
	// Uncertain row must NOT be auto-claimed.
	if noLease, err := s.ClaimNextQueuedForDispatch(ctx, "sess-q"); err != nil || noLease != nil {
		t.Fatalf("uncertain row must never be auto-claimed: lease=%+v err=%v", noLease, err)
	}
	// Operator can explicitly delete an uncertain row.
	if _, err := s.DeleteQueuedMessage(ctx, "sess-q", msgU.ID); err != nil {
		t.Fatalf("DeleteQueuedMessage uncertain: %v", err)
	}
}

func TestClaimNextQueuedCreatesTurnAndUserMessageEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-q-claim",
		Title:     "Queue Message Event",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	attachments := []domain.AttachmentRef{
		{ID: "att-1", Name: "main.go", RelativePath: "src/main.go", MimeType: "text/plain", SizeBytes: 42},
	}
	msg, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID:   "cmd-q-claim-1",
		BodyHash:    "hash-q-claim-1",
		SessionID:   "sess-q-claim",
		Text:        "run tests please",
		Attachments: attachments,
	})
	if err != nil {
		t.Fatalf("EnqueueMessage: %v", err)
	}

	lease, err := s.ClaimNextQueuedForDispatch(ctx, "sess-q-claim")
	if err != nil || lease == nil {
		t.Fatalf("ClaimNextQueuedForDispatch: lease=%+v err=%v", lease, err)
	}
	if lease.Message.ID != msg.ID {
		t.Fatalf("unexpected claimed message id: got %q want %q", lease.Message.ID, msg.ID)
	}
	if lease.TurnID == "" {
		t.Fatalf("expected non-empty TurnID on QueuedDispatchLease")
	}
	if lease.Event.Kind != domain.StreamEventKindQueue {
		t.Fatalf("expected queue event on lease.Event, got %+v", lease.Event)
	}
	if lease.MessageEvent == nil {
		t.Fatalf("expected non-nil MessageEvent on QueuedDispatchLease")
	}
	if lease.MessageEvent.Kind != domain.StreamEventKindMessage ||
		lease.MessageEvent.TurnID != lease.TurnID ||
		lease.MessageEvent.StreamID != "sess-q-claim:root" ||
		lease.MessageEvent.Seq != lease.Event.Seq+1 {
		t.Fatalf("unexpected MessageEvent metadata: msgEv=%+v queueEv=%+v turnID=%q", lease.MessageEvent, lease.Event, lease.TurnID)
	}

	var payload domain.MessageEventPayload
	if err := json.Unmarshal(lease.MessageEvent.PayloadJSON, &payload); err != nil {
		t.Fatalf("unmarshal MessageEvent payload: %v", err)
	}
	if payload.Kind != domain.StreamEventKindMessage ||
		payload.Role != "user" ||
		payload.Text != "run tests please" ||
		payload.DeliveryAttemptID != lease.AttemptID ||
		payload.DeliveryState != domain.DeliveryStateDispatching ||
		len(payload.Attachments) != 1 ||
		payload.Attachments[0].RelativePath != "src/main.go" ||
		payload.Attachments[0].ID != "att-1" {
		t.Fatalf("unexpected MessageEvent payload: %+v", payload)
	}

	// Verify both events are durably persisted in SQLite.
	events, _, err := s.ReadEventsAfter(ctx, "sess-q-claim", lease.Event.Seq-1, 10)
	if err != nil {
		t.Fatalf("ReadEventsAfter: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 persisted events (queue + message), got %d: %+v", len(events), events)
	}
	if events[0].Seq != lease.Event.Seq || events[0].Kind != domain.StreamEventKindQueue {
		t.Fatalf("unexpected first persisted event: %+v", events[0])
	}
	if events[1].Seq != lease.MessageEvent.Seq || events[1].Kind != domain.StreamEventKindMessage || events[1].TurnID != lease.TurnID {
		t.Fatalf("unexpected second persisted event: %+v", events[1])
	}
}

func TestFinishDeliveryForQueueEmitsTerminalTurnEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-q-turn-finish",
		Title:     "Queue FinishDelivery Turn Events",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if _, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-q-turn-1",
		BodyHash:  "hash-q-turn-1",
		SessionID: "sess-q-turn-finish",
		Text:      "retryable queued prompt",
	}); err != nil {
		t.Fatalf("EnqueueMessage #1: %v", err)
	}

	// Failed FinishDelivery for unknown attempt returns no events.
	if missingEvs, err := s.FinishDelivery(ctx, "missing-attempt", domain.DeliveryStateDelivered, ""); !errors.Is(err, domain.ErrNotFound) || len(missingEvs) != 0 {
		t.Fatalf("FinishDelivery missing attempt: evs=%+v err=%v, want (nil, ErrNotFound)", missingEvs, err)
	}

	// Attempt 1: claim -> FinishDelivery(not_sent) -> must emit and return [turn(not_sent), queue(updated)] atomically.
	lease1, err := s.ClaimNextQueuedForDispatch(ctx, "sess-q-turn-finish")
	if err != nil || lease1 == nil {
		t.Fatalf("Claim #1: lease=%+v err=%v", lease1, err)
	}
	fin1, err := s.FinishDelivery(ctx, lease1.AttemptID, domain.DeliveryStateNotSent, "launch_failed")
	if err != nil {
		t.Fatalf("FinishDelivery #1 (not_sent): %v", err)
	}
	if len(fin1) != 2 || fin1[0].Kind != domain.StreamEventKindTurn || fin1[1].Kind != domain.StreamEventKindQueue || fin1[1].Seq != fin1[0].Seq+1 {
		t.Fatalf("expected FinishDelivery #1 to return [turn, queue] in seq order, got %+v", fin1)
	}

	// Attempt 2: claim -> FinishDelivery(delivered) -> must emit and return [turn(delivered), queue(deleted)] atomically.
	lease2, err := s.ClaimNextQueuedForDispatch(ctx, "sess-q-turn-finish")
	if err != nil || lease2 == nil {
		t.Fatalf("Claim #2: lease=%+v err=%v", lease2, err)
	}
	if lease2.AttemptID == lease1.AttemptID || lease2.TurnID == lease1.TurnID {
		t.Fatalf("expected distinct attempt/turn IDs across retry: lease1=%+v lease2=%+v", lease1, lease2)
	}
	fin2, err := s.FinishDelivery(ctx, lease2.AttemptID, domain.DeliveryStateDelivered, "")
	if err != nil {
		t.Fatalf("FinishDelivery #2 (delivered): %v", err)
	}
	if len(fin2) != 2 || fin2[0].Kind != domain.StreamEventKindTurn || fin2[1].Kind != domain.StreamEventKindQueue || fin2[1].Seq != fin2[0].Seq+1 {
		t.Fatalf("expected FinishDelivery #2 to return [turn, queue] in seq order, got %+v", fin2)
	}

	// Attempt 3: enqueue -> claim -> FinishDelivery(uncertain) -> must emit and return [turn(uncertain), queue(uncertain)].
	if _, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-q-turn-2",
		BodyHash:  "hash-q-turn-2",
		SessionID: "sess-q-turn-finish",
		Text:      "uncertain queued prompt",
	}); err != nil {
		t.Fatalf("EnqueueMessage #2: %v", err)
	}
	lease3, err := s.ClaimNextQueuedForDispatch(ctx, "sess-q-turn-finish")
	if err != nil || lease3 == nil {
		t.Fatalf("Claim #3: lease=%+v err=%v", lease3, err)
	}
	fin3, err := s.FinishDelivery(ctx, lease3.AttemptID, domain.DeliveryStateUncertain, "eof_after_write")
	if err != nil {
		t.Fatalf("FinishDelivery #3 (uncertain): %v", err)
	}
	if len(fin3) != 2 || fin3[0].Kind != domain.StreamEventKindTurn || fin3[1].Kind != domain.StreamEventKindQueue || fin3[1].Seq != fin3[0].Seq+1 {
		t.Fatalf("expected FinishDelivery #3 to return [turn, queue] in seq order, got %+v", fin3)
	}

	snap, err := s.ReadSessionSnapshot(ctx, "sess-q-turn-finish")
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}

	type foundTurn struct {
		ev      domain.StreamEvent
		payload domain.TurnEventPayload
	}
	byAttempt := make(map[string]foundTurn)
	for _, ev := range snap.Events {
		if ev.Kind != domain.StreamEventKindTurn {
			continue
		}
		var p domain.TurnEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
			t.Fatalf("unmarshal turn event %d: %v", ev.Seq, err)
		}
		if p.DeliveryAttemptID != "" {
			byAttempt[p.DeliveryAttemptID] = foundTurn{ev: ev, payload: p}
		}
	}

	// Verify attempt-1: not_sent, TurnStatusFailed, exact TurnID, seq == fin1[0].Seq == fin1[1].Seq-1.
	t1, ok := byAttempt[lease1.AttemptID]
	if !ok {
		t.Fatalf("missing terminal turn event for attempt-1 (%s) in events: %+v", lease1.AttemptID, snap.Events)
	}
	if t1.ev.TurnID != lease1.TurnID ||
		t1.ev.StreamID != "sess-q-turn-finish:root" ||
		t1.ev.Seq != fin1[0].Seq ||
		t1.ev.Seq != fin1[1].Seq-1 ||
		t1.payload.DeliveryState != domain.DeliveryStateNotSent ||
		t1.payload.Status != domain.TurnStatusFailed ||
		t1.payload.ErrorCode != "launch_failed" {
		t.Fatalf("unexpected attempt-1 turn event: ev=%+v payload=%+v (want turnID=%s seq=%d)", t1.ev, t1.payload, lease1.TurnID, fin1[0].Seq)
	}

	// Verify attempt-2: delivered, TurnStatusStarted, exact TurnID, seq == fin2[0].Seq == fin2[1].Seq-1.
	t2, ok := byAttempt[lease2.AttemptID]
	if !ok {
		t.Fatalf("missing terminal turn event for attempt-2 (%s) in events: %+v", lease2.AttemptID, snap.Events)
	}
	if t2.ev.TurnID != lease2.TurnID ||
		t2.ev.StreamID != "sess-q-turn-finish:root" ||
		t2.ev.Seq != fin2[0].Seq ||
		t2.ev.Seq != fin2[1].Seq-1 ||
		t2.payload.DeliveryState != domain.DeliveryStateDelivered ||
		t2.payload.Status != domain.TurnStatusStarted ||
		t2.payload.ErrorCode != "" {
		t.Fatalf("unexpected attempt-2 turn event: ev=%+v payload=%+v (want turnID=%s seq=%d)", t2.ev, t2.payload, lease2.TurnID, fin2[0].Seq)
	}

	// Verify attempt-3: uncertain, TurnStatusUncertain, exact TurnID, seq == fin3[0].Seq == fin3[1].Seq-1.
	t3, ok := byAttempt[lease3.AttemptID]
	if !ok {
		t.Fatalf("missing terminal turn event for attempt-3 (%s) in events: %+v", lease3.AttemptID, snap.Events)
	}
	if t3.ev.TurnID != lease3.TurnID ||
		t3.ev.StreamID != "sess-q-turn-finish:root" ||
		t3.ev.Seq != fin3[0].Seq ||
		t3.ev.Seq != fin3[1].Seq-1 ||
		t3.payload.DeliveryState != domain.DeliveryStateUncertain ||
		t3.payload.Status != domain.TurnStatusUncertain ||
		t3.payload.ErrorCode != "eof_after_write" {
		t.Fatalf("unexpected attempt-3 turn event: ev=%+v payload=%+v (want turnID=%s seq=%d)", t3.ev, t3.payload, lease3.TurnID, fin3[0].Seq)
	}

	// Mid-transaction failure after appending turn event must roll back and return nil events.
	if _, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-q-turn-rollback", BodyHash: "hash-q-turn-rollback", SessionID: "sess-q-turn-finish", Text: "rollback prompt",
	}); err != nil {
		t.Fatalf("EnqueueMessage rollback: %v", err)
	}
	leaseRollback, err := s.ClaimNextQueuedForDispatch(ctx, "sess-q-turn-finish")
	if err != nil || leaseRollback == nil {
		t.Fatalf("Claim rollback: lease=%+v err=%v", leaseRollback, err)
	}
	if _, err := s.writer.ExecContext(ctx, `CREATE TRIGGER _trg_fail_finish BEFORE DELETE ON queued_messages BEGIN SELECT RAISE(ABORT, 'injected finish failure'); END;`); err != nil {
		t.Fatalf("create rollback trigger: %v", err)
	}
	if failedEvs, err := s.FinishDelivery(ctx, leaseRollback.AttemptID, domain.DeliveryStateDelivered, ""); err == nil || failedEvs != nil {
		t.Fatalf("FinishDelivery tx failure: evs=%+v err=%v, want (nil, non-nil err)", failedEvs, err)
	}
	if afterEvs, _, err := s.ReadEventsAfter(ctx, "sess-q-turn-finish", leaseRollback.MessageEvent.Seq, 10); err != nil || len(afterEvs) != 0 {
		t.Fatalf("rolled back FinishDelivery leaked events: evs=%+v err=%v", afterEvs, err)
	}
}
