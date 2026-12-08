package peer

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSessionInitPartsRespectSharedBudgetAndSubscriptionLifetime(t *testing.T) {
	hub := NewHub(HubConfig{})
	first := newPeerConn(hub, "first", "", nil, domain.NodeInfo{})
	second := newPeerConn(hub, "second", "", nil, domain.NodeInfo{})
	sub := newRemoteSessionSub("sub", "first", first, 1)
	other := newRemoteSessionSub("other", "second", second, 1)

	// Account for other in-flight subscriptions without allocating them.
	const reserved = maxHubSessionInitBytes - 16
	if !hub.reserveSessionInit(reserved) {
		t.Fatal("reserve initial test budget")
	}
	header := binaryHeader{Envelope: Envelope{Type: FrameSessionSnapshot, ID: "sub"}, Total: 16}
	if got, err := sub.appendInitialPart(header, []byte(`{"Node`)); got != nil || err != nil {
		t.Fatalf("first part returned %q (%v)", got, err)
	}
	if got := hub.sessionInitBytes.Load(); got != maxHubSessionInitBytes {
		t.Fatalf("reserved bytes = %d, want %d", got, maxHubSessionInitBytes)
	}
	if _, err := other.appendInitialPart(header, []byte(`{"Node`)); err == nil {
		t.Fatal("initial data exceeded the shared budget")
	}
	header.Offset = 4
	if _, err := sub.appendInitialPart(header, []byte("out of order")); err == nil {
		t.Fatal("accepted out-of-order part")
	}

	sub.closeLocal(domain.ErrNodeOffline)
	if got := hub.sessionInitBytes.Load(); got != reserved {
		t.Fatalf("closing the subscription left %d bytes reserved, want %d", got, reserved)
	}
	header.Offset = 0
	header.Total = maxSessionInitBytes + 1
	if _, err := other.appendInitialPart(header, []byte(`{"Node`)); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("oversized history error = %v, want payload_too_large", err)
	}

	raw := []byte(`{"NodeEpoch":"e"}`)
	hub.sessionInitBytes.Add(-reserved)
	header.ID, header.Total = other.id, len(raw)
	if !second.registerSessionSub(other) {
		t.Fatal("register second subscription")
	}
	part, err := encodeBinaryFrame(header, raw[:6])
	if err != nil {
		t.Fatal(err)
	}
	second.handleSessionPart(part)
	select {
	case <-other.initCh:
		t.Fatal("published incomplete history")
	default:
	}
	header.Offset = 6
	part, err = encodeBinaryFrame(header, raw[6:])
	if err != nil {
		t.Fatal(err)
	}
	second.handleSessionPart(part)
	select {
	case result := <-other.initCh:
		if result.err != nil || result.init.Snapshot == nil || result.init.NodeID != "second" || result.init.NodeEpoch != "e" {
			t.Fatalf("assembled snapshot: %+v", result)
		}
	default:
		t.Fatal("missing assembled history")
	}
	if got := hub.sessionInitBytes.Load(); got != 0 {
		t.Fatalf("completed history kept %d bytes reserved", got)
	}
}

func TestHubResyncSeqGapDrainsBufferedEventsAndClosesGuard(t *testing.T) {
	hub := NewHub(HubConfig{})
	pc := newPeerConn(hub, "n1", "", nil, domain.NodeInfo{NodeID: "n1", NodeEpoch: "e1"})
	sub := newRemoteSessionSub("sub-1", "n1", pc, 4)
	if !pc.registerSessionSub(sub) {
		t.Fatal("register subscription")
	}
	if !sub.deliverInit(domain.SessionSyncInit{NodeID: "n1", NodeEpoch: "e1"}, nil) {
		t.Fatal("deliver init")
	}
	sub.deliverEvents([]domain.StreamEvent{{Seq: 1, SessionID: "s1"}, {Seq: 2, SessionID: "s1"}})

	payload, err := marshalPayload(sessionResyncPayload{
		NodeID:    "n1",
		NodeEpoch: "e1",
		Reason:    domain.ResyncReasonSeqGap,
	})
	if err != nil {
		t.Fatal(err)
	}
	pc.handleIncoming(Envelope{Type: FrameSessionResync, ID: "sub-1", Payload: payload})

	select {
	case <-sub.Invalidated():
	default:
		t.Fatal("expected remote subscription guard to close synchronously")
	}
	if ev, ok := <-sub.Events(); ok {
		t.Fatalf("expected buffered Hub events to be drained, got seq=%d", ev.Seq)
	}
	if reason, ok := <-sub.Resync(); !ok || reason != domain.ResyncReasonSeqGap {
		t.Fatalf("resync = %q, %v; want %q", reason, ok, domain.ResyncReasonSeqGap)
	}
}

func TestHubResyncSeqGapInterruptsHistoryAckAndInitRace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := NewHub(HubConfig{})
		pc := newPeerConn(hub, "n1", "", nil, domain.NodeInfo{NodeID: "n1", NodeEpoch: "e1"})
		sub := newRemoteSessionSub("sub-hist", "n1", pc, 4)
		historyCtx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		sub.cancelHistory = cancel
		sub.historyCh = make(chan json.RawMessage, 1)
		if !pc.registerSessionSub(sub) {
			t.Fatal("register history subscription")
		}

		pageRaw, err := marshalPayload(domain.SessionHistoryPage{
			NodeEpoch: "e1",
			BaseSeq:   0,
			Seq:       5,
			Index:     0,
			Session:   &domain.Session{ID: "s1"},
		})
		if err != nil {
			t.Fatal(err)
		}
		pc.handleIncoming(Envelope{Type: FrameSessionHistory, ID: "sub-hist", Payload: pageRaw})

		inSend := make(chan struct{})
		errCh := make(chan error, 1)
		go func() {
			errCh <- hub.receiveSessionHistory(historyCtx, sub, func(pageCtx context.Context, _ domain.SessionHistoryPage) error {
				close(inSend)
				<-pageCtx.Done()
				return pageCtx.Err()
			})
		}()
		<-inSend

		resyncRaw, err := marshalPayload(sessionResyncPayload{
			NodeID:    "n1",
			NodeEpoch: "e1",
			Reason:    domain.ResyncReasonSeqGap,
		})
		if err != nil {
			t.Fatal(err)
		}
		pc.handleIncoming(Envelope{Type: FrameSessionResync, ID: "sub-hist", Payload: resyncRaw})

		if err := <-errCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("receiveSessionHistory error = %v, want context.Canceled", err)
		}
		if !errors.Is(context.Cause(historyCtx), errHistoryResync) {
			t.Fatalf("history cause = %v; want errHistoryResync", context.Cause(historyCtx))
		}
		if init := sub.Initial(); init.ResyncReason != domain.ResyncReasonSeqGap {
			t.Fatalf("history init = %+v; want seq_gap", init)
		}
		select {
		case <-sub.Invalidated():
		default:
			t.Fatal("expected history subscription guard to close")
		}
		if got := hub.sessionInitBytes.Load(); got != 0 {
			t.Fatalf("leftover reserved bytes = %d; want 0", got)
		}

		// Init vs seq_gap race: deliverResyncFrame winning before deliverInit cancels historyCtx synchronously.
		raceSub := newRemoteSessionSub("sub-race", "n1", pc, 4)
		raceCtx, raceCancel := context.WithCancelCause(context.Background())
		defer raceCancel(nil)
		raceSub.cancelHistory = raceCancel
		if !pc.registerSessionSub(raceSub) {
			t.Fatal("register race subscription")
		}
		pc.handleIncoming(Envelope{Type: FrameSessionResync, ID: "sub-race", Payload: resyncRaw})
		if raceSub.deliverInit(domain.SessionSyncInit{NodeID: "n1", NodeEpoch: "e1"}, nil) {
			t.Fatal("deliverInit should not overwrite already-received seq_gap")
		}
		if !errors.Is(context.Cause(raceCtx), errHistoryResync) {
			t.Fatalf("race history cause = %v; want errHistoryResync", context.Cause(raceCtx))
		}
		if init := raceSub.Initial(); init.ResyncReason != domain.ResyncReasonSeqGap {
			t.Fatalf("race init = %+v; want seq_gap", init)
		}
	})
}
