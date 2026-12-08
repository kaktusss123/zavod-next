package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestBeginDirectInputQueuedPromotionAtomicInvariants(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	for _, id := range []string{"sess-a", "sess-b"} {
		if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: id,
			Title:     "Session " + id,
			Harness:   "codex",
		}); err != nil {
			t.Fatalf("CreateSession(%s): %v", id, err)
		}
	}

	att := domain.AttachmentRef{
		ID:           "att-1",
		Name:         "spec.txt",
		RelativePath: "uploads/att-1-spec.txt",
		MimeType:     "text/plain",
		SizeBytes:    12,
		CreatedAt:    time.Now().UTC().Truncate(time.Second),
	}
	enqCmd := domain.EnqueueCmd{
		CommandID:   "cmd-enq-1",
		BodyHash:    "input-v2:enq-1",
		SessionID:   "sess-a",
		Text:        "queued body",
		Attachments: []domain.AttachmentRef{att},
	}
	msg, _, _, err := s.EnqueueMessage(ctx, enqCmd)
	if err != nil {
		t.Fatalf("EnqueueMessage: %v", err)
	}

	// Pause queue so we verify pause is preserved and paused waiting items are eligible.
	if _, err := s.SetQueuePaused(ctx, "sess-a", true); err != nil {
		t.Fatalf("SetQueuePaused: %v", err)
	}

	// Cross-session promotion returns ErrNotFound without mutating sess-a's row.
	if _, err := s.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID:     "cmd-steer-cross",
		BodyHash:      "steer-v1:cross",
		SessionID:     "sess-b",
		StreamID:      "sess-b:root",
		TurnID:        "turn-b",
		AttemptID:     "att-cross",
		Mode:          domain.InputModeSteer,
		QueuedMessage: &domain.SteerQueuedMessageRef{ID: msg.ID, Version: 1},
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-session promotion err = %v, want ErrNotFound", err)
	}

	// Stale version returns ErrConflict without mutating the row.
	if _, err := s.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID:     "cmd-steer-stale",
		BodyHash:      "steer-v1:stale",
		SessionID:     "sess-a",
		StreamID:      "sess-a:root",
		TurnID:        "turn-1",
		AttemptID:     "att-stale",
		Mode:          domain.InputModeSteer,
		QueuedMessage: &domain.SteerQueuedMessageRef{ID: msg.ID, Version: 2},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale version promotion err = %v, want ErrConflict", err)
	}

	// Non-waiting states (dispatching, uncertain, blocked, oversized) are rejected with ErrConflict.
	for _, st := range []domain.QueuedMessageState{
		domain.QueuedMessageStateDispatching,
		domain.QueuedMessageStateUncertain,
		domain.QueuedMessageStateBlocked,
		domain.QueuedMessageStateOversized,
	} {
		if _, err := s.writer.ExecContext(ctx, "UPDATE queued_messages SET state = ? WHERE id = ?", string(st), msg.ID); err != nil {
			t.Fatalf("set state %s: %v", st, err)
		}
		if _, err := s.BeginDirectInput(ctx, domain.BeginDirectInputReq{
			CommandID:     "cmd-steer-state-" + string(st),
			BodyHash:      "steer-v1:state-" + string(st),
			SessionID:     "sess-a",
			StreamID:      "sess-a:root",
			TurnID:        "turn-1",
			AttemptID:     "att-state-" + string(st),
			Mode:          domain.InputModeSteer,
			QueuedMessage: &domain.SteerQueuedMessageRef{ID: msg.ID, Version: 1},
		}); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("promotion in state %q err = %v, want ErrConflict", st, err)
		}
	}

	// Restore waiting paused state, but attach an ambiguous queue delivery attempt -> ErrConflict.
	if _, err := s.writer.ExecContext(ctx, "UPDATE queued_messages SET state = 'paused' WHERE id = ?", msg.ID); err != nil {
		t.Fatalf("restore paused: %v", err)
	}
	if _, err := s.writer.ExecContext(ctx, `
		INSERT INTO delivery_attempts (attempt_id, session_id, source_kind, source_id, source_version, state, error_code, created_at)
		VALUES ('ambig-1', 'sess-a', 'queue', ?, 1, 'uncertain', 'crash', ?)
	`, msg.ID, formatTime(time.Now().UTC())); err != nil {
		t.Fatalf("insert ambiguous attempt: %v", err)
	}
	if _, err := s.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID:     "cmd-steer-ambig",
		BodyHash:      "steer-v1:ambig",
		SessionID:     "sess-a",
		StreamID:      "sess-a:root",
		TurnID:        "turn-1",
		AttemptID:     "att-ambig",
		Mode:          domain.InputModeSteer,
		QueuedMessage: &domain.SteerQueuedMessageRef{ID: msg.ID, Version: 1},
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("promotion with ambiguous attempt err = %v, want ErrConflict", err)
	}
	if _, err := s.writer.ExecContext(ctx, "DELETE FROM delivery_attempts WHERE attempt_id = 'ambig-1'"); err != nil {
		t.Fatalf("cleanup ambiguous attempt: %v", err)
	}

	// Successful atomic promotion: takes text/attachments strictly from queue row, ignores caller text/attachments.
	lease, err := s.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID:     "cmd-steer-ok",
		BodyHash:      "steer-v1:ok",
		SessionID:     "sess-a",
		StreamID:      "sess-a:root",
		TurnID:        "turn-1",
		AttemptID:     "att-ok",
		Mode:          domain.InputModeSteer,
		Text:          "ignored caller text",
		QueuedMessage: &domain.SteerQueuedMessageRef{ID: msg.ID, Version: 1},
	})
	if err != nil {
		t.Fatalf("BeginDirectInput promote: %v", err)
	}
	if lease.Replayed || lease.QueueEvent == nil || lease.Event == nil {
		t.Fatalf("unexpected lease: %+v", lease)
	}
	if lease.QueueEvent.Seq >= lease.Event.Seq {
		t.Fatalf("expected queue.deleted seq (%d) < message seq (%d)", lease.QueueEvent.Seq, lease.Event.Seq)
	}

	var qPayload domain.QueueEventPayload
	if err := json.Unmarshal(lease.QueueEvent.PayloadJSON, &qPayload); err != nil {
		t.Fatalf("unmarshal queue event: %v", err)
	}
	if qPayload.Action != domain.QueueActionDeleted || qPayload.MessageID != msg.ID || !qPayload.QueuePaused {
		t.Fatalf("unexpected queue.deleted payload: %+v", qPayload)
	}

	var mPayload domain.MessageEventPayload
	if err := json.Unmarshal(lease.Event.PayloadJSON, &mPayload); err != nil {
		t.Fatalf("unmarshal message event: %v", err)
	}
	if mPayload.Role != "user" || mPayload.Text != "queued body" || len(mPayload.Attachments) != 1 || mPayload.Attachments[0].ID != att.ID ||
		mPayload.InputMode != domain.InputModeSteer || mPayload.CommandID != "cmd-steer-ok" ||
		mPayload.QueueMessageID != msg.ID || mPayload.DeliveryAttemptID != "att-ok" ||
		mPayload.DeliveryState != domain.DeliveryStateDispatching {
		t.Fatalf("unexpected message payload: %+v", mPayload)
	}

	// Queue row is deleted and session remains paused.
	if _, err := s.GetQueuedMessage(ctx, "sess-a", msg.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("promoted row still exists: %v", err)
	}
	sessAfter, err := s.GetSession(ctx, "sess-a")
	if err != nil || !sessAfter.QueuePaused {
		t.Fatalf("queuePaused must be preserved: sess=%+v err=%v", sessAfter, err)
	}

	// Replaying the original enqueue does not recreate the deleted queued item.
	replayMsg, replayReceipt, replayEv, err := s.EnqueueMessage(ctx, enqCmd)
	if err != nil || replayReceipt == nil || replayEv != nil || replayMsg.ID != msg.ID {
		t.Fatalf("enqueue replay = (%+v, %v, %v, %v)", replayMsg, replayReceipt, replayEv, err)
	}
	if _, err := s.GetQueuedMessage(ctx, "sess-a", msg.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("enqueue replay must not recreate deleted row: %v", err)
	}

	// LookupInputReceipt finds the promoted steer command.
	rec, err := s.LookupInputReceipt(ctx, "sess-a", "cmd-steer-ok")
	if err != nil || rec.SessionID != "sess-a" || rec.DeliveryAttemptID != "att-ok" || rec.DeliveryState != domain.DeliveryStateDispatching {
		t.Fatalf("LookupInputReceipt = %+v (%v)", rec, err)
	}

	// Finishing delivery as not_sent keeps the message in history and does not restore it to the queue.
	if _, err := s.FinishDelivery(ctx, "att-ok", domain.DeliveryStateNotSent, "stopped"); err != nil {
		t.Fatalf("FinishDelivery(not_sent): %v", err)
	}
	if _, err := s.GetQueuedMessage(ctx, "sess-a", msg.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("not_sent steer must not return item to queue: %v", err)
	}
	recAfter, err := s.LookupInputReceipt(ctx, "sess-a", "cmd-steer-ok")
	if err != nil || recAfter.DeliveryState != domain.DeliveryStateNotSent {
		t.Fatalf("LookupInputReceipt after finish = %+v (%v)", recAfter, err)
	}

	// Replay with same key and bodyHash succeeds; same key with different bodyHash or legacy /input conflicts.
	replay, err := s.LookupInputReplay(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-steer-ok", SessionID: "sess-a", Mode: domain.InputModeSteer,
	}, "steer-v1:ok")
	if err != nil || replay == nil || !replay.Replayed || replay.DeliveryAttemptID != "att-ok" || replay.DeliveryState != domain.DeliveryStateNotSent {
		t.Fatalf("LookupInputReplay = %+v (%v)", replay, err)
	}
	if _, err := s.LookupInputReplay(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-steer-ok", SessionID: "sess-a", Mode: domain.InputModeSteer,
	}, "steer-v1:different"); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonIdempotencyKeyConflict {
		t.Fatalf("conflicting steer replay err = %v, want idempotency_key_conflict", err)
	}
	if _, err := s.LookupInputReplay(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-steer-ok", SessionID: "sess-a", Mode: domain.InputModeSteer, Text: "queued body",
	}, "input-v2:other"); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonIdempotencyKeyConflict {
		t.Fatalf("cross-endpoint replay err = %v, want idempotency_key_conflict", err)
	}
}

func TestBeginDirectInputEmptyLegacyQueueAndLegacyReceiptConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-legacy",
		Title:     "Legacy Steer Edge Cases",
		Harness:   "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. Empty / whitespace-only legacy queued items without attachments must return ErrBadRequest
	// without consuming the queue row.
	for i, text := range []string{"", "   \t\n "} {
		emptyMsg, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
			CommandID: "enq-empty-" + string(rune('a'+i)),
			BodyHash:  "input-v2:empty-" + string(rune('a'+i)),
			SessionID: "sess-legacy",
			Text:      text,
		})
		if err != nil {
			t.Fatalf("EnqueueMessage(empty %d): %v", i, err)
		}
		if _, err := s.BeginDirectInput(ctx, domain.BeginDirectInputReq{
			CommandID:     "steer-empty-" + string(rune('a'+i)),
			BodyHash:      "steer-v1:empty-" + string(rune('a'+i)),
			SessionID:     "sess-legacy",
			StreamID:      "sess-legacy:root",
			TurnID:        "turn-1",
			AttemptID:     "att-empty-" + string(rune('a'+i)),
			Mode:          domain.InputModeSteer,
			QueuedMessage: &domain.SteerQueuedMessageRef{ID: emptyMsg.ID, Version: 1},
		}); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("promote empty queue item %d err = %v, want ErrBadRequest", i, err)
		}
		if saved, err := s.GetQueuedMessage(ctx, "sess-legacy", emptyMsg.ID); err != nil || saved.Version != 1 {
			t.Fatalf("empty queue item %d must not be consumed: saved=%+v err=%v", i, saved, err)
		}
	}

	// 2. Attachment-only queued item (empty text + attachment) promotes cleanly.
	att := domain.AttachmentRef{
		ID:           "att-only",
		Name:         "img.png",
		RelativePath: "uploads/att-only-img.png",
		MimeType:     "image/png",
		SizeBytes:    16,
		CreatedAt:    time.Now().UTC().Truncate(time.Second),
	}
	attMsg, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID:   "enq-att-only",
		BodyHash:    "input-v2:att-only",
		SessionID:   "sess-legacy",
		Text:        "",
		Attachments: []domain.AttachmentRef{att},
	})
	if err != nil {
		t.Fatalf("EnqueueMessage(att-only): %v", err)
	}
	attLease, err := s.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID:     "steer-att-only",
		BodyHash:      "steer-v1:att-only",
		SessionID:     "sess-legacy",
		StreamID:      "sess-legacy:root",
		TurnID:        "turn-1",
		AttemptID:     "att-promote-only",
		Mode:          domain.InputModeSteer,
		QueuedMessage: &domain.SteerQueuedMessageRef{ID: attMsg.ID, Version: 1},
	})
	if err != nil || attLease.Event == nil || attLease.QueueEvent == nil {
		t.Fatalf("promote attachment-only queue item = %+v (%v)", attLease, err)
	}
	var attPayload domain.MessageEventPayload
	if err := json.Unmarshal(attLease.Event.PayloadJSON, &attPayload); err != nil {
		t.Fatal(err)
	}
	if attPayload.Text != "" || len(attPayload.Attachments) != 1 || attPayload.Attachments[0].ID != att.ID {
		t.Fatalf("unexpected attachment-only promoted payload: %+v", attPayload)
	}

	// 3. A real legacy receipt (without input-v2: prefix) hashing an empty steer request
	// MUST conflict with a new steer-v1: request reusing the same CommandID (never compare
	// the legacy hash against SteerSession's empty placeholder SubmitInputCmd), while a
	// genuine legacy SubmitInputCmd retry still replays.
	rawLegacy, err := json.Marshal(struct {
		Mode        domain.InputMode
		Text        string
		Attachments []domain.AttachmentRef
	}{
		Mode: domain.InputModeSteer, Text: "", Attachments: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacySum := sha256.Sum256(rawLegacy)
	legacyHash := hex.EncodeToString(legacySum[:])
	nowStr := formatTime(time.Now().UTC())
	if _, err := s.writer.ExecContext(ctx, `
		INSERT INTO delivery_attempts (attempt_id, session_id, source_kind, source_id, source_version, state, error_code, created_at)
		VALUES ('att-legacy-empty', 'sess-legacy', 'input', 'cmd-legacy-empty', 1, 'delivered', '', ?)
	`, nowStr); err != nil {
		t.Fatalf("insert legacy attempt: %v", err)
	}
	if _, err := s.writer.ExecContext(ctx, `
		INSERT INTO command_receipts (command_id, session_id, operation, target_id, body_hash, result_json, created_at)
		VALUES ('cmd-legacy-empty', 'sess-legacy', 'submit_input', 'sess-legacy', ?, '{"AttemptID":"att-legacy-empty"}', ?)
	`, legacyHash, nowStr); err != nil {
		t.Fatalf("insert legacy receipt: %v", err)
	}

	if _, err := s.LookupInputReplay(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-legacy-empty",
		SessionID: "sess-legacy",
		Mode:      domain.InputModeSteer,
	}, "steer-v1:different-new-request"); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonIdempotencyKeyConflict {
		t.Fatalf("steer-v1 replay against real legacy receipt err = %v, want idempotency_key_conflict", err)
	}

	legacyRetryCmd := domain.SubmitInputCmd{
		CommandID: "cmd-legacy-empty",
		SessionID: "sess-legacy",
		Mode:      domain.InputModeSteer,
		Text:      "",
	}
	legacyRetryHash, err := legacyRetryCmd.RequestBodyHash()
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.LookupInputReplay(ctx, legacyRetryCmd, legacyRetryHash)
	if err != nil || replay == nil || !replay.Replayed || replay.DeliveryAttemptID != "att-legacy-empty" {
		t.Fatalf("valid legacy retry = %+v (%v), want replay of att-legacy-empty", replay, err)
	}
}
