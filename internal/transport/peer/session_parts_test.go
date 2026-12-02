package peer

import (
	"errors"
	"testing"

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
