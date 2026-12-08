package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestInvalidateSessionDrainsBufferedEventsAndClosesGuard(t *testing.T) {
	b := NewEventBroker(4, 4)

	s1 := b.prepareSessionSub("s1", nil)
	s2 := b.prepareSessionSub("s2", nil)
	b.activateSessionSub(s1, 1, domain.SessionSyncInit{NodeID: "n1", NodeEpoch: "e1"})
	b.activateSessionSub(s2, 1, domain.SessionSyncInit{NodeID: "n1", NodeEpoch: "e1"})

	b.PublishSessionEvent(domain.StreamEvent{Seq: 2, SessionID: "s1"})
	b.PublishSessionEvent(domain.StreamEvent{Seq: 3, SessionID: "s1"})
	b.PublishSessionEvent(domain.StreamEvent{Seq: 4, SessionID: "s2"})

	b.InvalidateSession("s1", domain.ResyncReasonSeqGap)

	select {
	case <-s1.Invalidated():
	default:
		t.Fatal("expected invalidated guard to close synchronously")
	}
	if ev, ok := <-s1.Events(); ok {
		t.Fatalf("expected buffered events to be drained, got seq=%d", ev.Seq)
	}
	if reason, ok := <-s1.Resync(); !ok || reason != domain.ResyncReasonSeqGap {
		t.Fatalf("resync = %q, %v; want %q", reason, ok, domain.ResyncReasonSeqGap)
	}

	select {
	case <-s2.Invalidated():
		t.Fatal("unrelated session guard should remain open")
	default:
	}
	if ev, ok := <-s2.Events(); !ok || ev.Seq != 4 {
		t.Fatalf("unrelated session event = %+v, %v; want seq=4", ev, ok)
	}

	// Resubscribing after invalidation must work cleanly.
	s1Next := b.prepareSessionSub("s1", nil)
	b.activateSessionSub(s1Next, 4, domain.SessionSyncInit{NodeID: "n1", NodeEpoch: "e1"})
	b.PublishSessionEvent(domain.StreamEvent{Seq: 5, SessionID: "s1"})
	if ev, ok := <-s1Next.Events(); !ok || ev.Seq != 5 {
		t.Fatalf("resubscribed event = %+v, %v; want seq=5", ev, ok)
	}
}

func TestInvalidateActivatingSessionCancelsHistoryAndKeepsBackpressureSeparate(t *testing.T) {
	b := NewEventBroker(4, 1)

	historyCtx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s1 := b.prepareSessionSub("s1", cancel)
	b.InvalidateSession("s1", domain.ResyncReasonSeqGap)

	if !errors.Is(context.Cause(historyCtx), errHistoryResync) {
		t.Fatalf("history cause = %v; want errHistoryResync", context.Cause(historyCtx))
	}
	select {
	case <-s1.Invalidated():
	default:
		t.Fatal("expected activating subscription guard to close synchronously")
	}

	b.activateSessionSub(s1, 5, domain.SessionSyncInit{
		NodeID:    "n1",
		NodeEpoch: "e1",
		Snapshot:  &domain.SessionSnapshot{Seq: 5},
	})
	if init := s1.Initial(); init.ResyncReason != domain.ResyncReasonSeqGap || init.Snapshot != nil {
		t.Fatalf("activated invalidated init = %+v; want seq_gap without snapshot", init)
	}

	// Terminal backpressure closes the emission guard (because overflow detaches
	// the subscription from the broker) while preserving ResyncReasonBackpressure.
	s3 := b.prepareSessionSub("s3", nil)
	b.activateSessionSub(s3, 1, domain.SessionSyncInit{NodeID: "n1", NodeEpoch: "e1"})
	b.PublishSessionEvent(domain.StreamEvent{Seq: 2, SessionID: "s3"})
	b.PublishSessionEvent(domain.StreamEvent{Seq: 3, SessionID: "s3"})

	select {
	case <-s3.Invalidated():
	default:
		t.Fatal("terminal backpressure should close the emission guard")
	}
	if reason, ok := <-s3.Resync(); !ok || reason != domain.ResyncReasonBackpressure {
		t.Fatalf("backpressure resync = %q, %v; want %q", reason, ok, domain.ResyncReasonBackpressure)
	}
	if ev, ok := <-s3.Events(); !ok || ev.Seq != 2 {
		t.Fatalf("backpressure buffered event = %+v, %v; want seq=2", ev, ok)
	}

	// Overflow during activating history cancels the blocked history ACK wait with backpressure.
	ovCtx, ovCancel := context.WithCancelCause(context.Background())
	defer ovCancel(nil)
	s4 := b.prepareSessionSub("s4", ovCancel)
	b.PublishSessionEvent(domain.StreamEvent{Seq: 2, SessionID: "s4"})
	b.PublishSessionEvent(domain.StreamEvent{Seq: 3, SessionID: "s4"})
	if !errors.Is(context.Cause(ovCtx), errHistoryResync) {
		t.Fatalf("activating overflow history cause = %v; want errHistoryResync", context.Cause(ovCtx))
	}
	if reason := s4.resyncReason(); reason != domain.ResyncReasonBackpressure {
		t.Fatalf("activating overflow reason = %q; want %q", reason, domain.ResyncReasonBackpressure)
	}
	select {
	case <-s4.Invalidated():
	default:
		t.Fatal("activating overflow should close the emission guard")
	}
}
