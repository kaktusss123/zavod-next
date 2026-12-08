package store

import (
	"context"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestClaimedAddressedQueueRetainsOneAttemptAcrossRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	const sessionID = "addressed-queue"
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{SessionID: sessionID, Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	meta, err := s.NodeMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	address := domain.IntakeAddress{NodeID: meta.NodeID, NodeEpoch: meta.NodeEpoch, CommandID: "addressed-input"}
	first, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		Intake:    &domain.IntakeIdentity{Address: address, Operation: domain.IntakeInput, Fingerprint: "stable"},
		CommandID: address.CommandID, BodyHash: "legacy", SessionID: sessionID, Text: "first",
	})
	if err != nil {
		t.Fatal(err)
	}

	original, err := s.ClaimNextQueuedForDispatch(ctx, sessionID)
	if err != nil || original == nil || original.Intake == nil || original.Message.ID != first.ID {
		t.Fatalf("claim: %+v, %v", original, err)
	}
	if extra, err := s.ClaimNextQueuedForDispatch(ctx, sessionID); err != nil || extra != nil {
		t.Fatalf("ordinary claim reused an in-flight attempt: %+v, %v", extra, err)
	}
	if _, err := s.MarkInflightUncertain(ctx); err != nil {
		t.Fatal(err)
	}
	runnable, err := s.ListRunnableIntakeQueues(ctx)
	if err != nil || len(runnable) != 1 || runnable[0] != sessionID {
		t.Fatalf("eligible startup FIFO: %v, %v", runnable, err)
	}
	recovered, err := s.GetUnwrittenQueuedLease(ctx, sessionID)
	if err != nil || recovered == nil || recovered.AttemptID != original.AttemptID || recovered.TurnID != original.TurnID ||
		recovered.Message.ID != first.ID || recovered.Event.Seq != 0 || recovered.MessageEvent != nil {
		t.Fatalf("queue recovered with a changed attempt or another publication: %+v, %v", recovered, err)
	}

	marked, err := s.MarkIntakeWritePossible(ctx, address)
	if err != nil || !marked {
		t.Fatalf("write boundary: marked=%t, %v", marked, err)
	}
	if _, err := s.MarkInflightUncertain(ctx); err != nil {
		t.Fatal(err)
	}
	if extra, err := s.GetUnwrittenQueuedLease(ctx, sessionID); err != nil || extra != nil {
		t.Fatalf("could recover after a possible write: %+v, %v", extra, err)
	}
	receipt, _, err := s.GetIntakeReceipt(ctx, address)
	if err != nil || receipt.State != domain.IntakeApplied || receipt.AttemptID != original.AttemptID ||
		receipt.DeliveryState != domain.DeliveryStateUncertain {
		t.Fatalf("queue admission and subsequent delivery were conflated: %+v, %v", receipt, err)
	}
}
