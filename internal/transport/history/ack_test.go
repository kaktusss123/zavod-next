package history

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAckSlidingWindowBoundsInFlightAndIgnoresFutureAck(t *testing.T) {
	t.Parallel()

	var ack Ack
	ctx := context.Background()

	// Future ACK before any page is sent must be ignored.
	ack.Receive(0)
	ack.Receive(10)

	// Page 0 blocks until ACK(0) arrives.
	page0Done := make(chan error, 1)
	go func() {
		page0Done <- ack.SendAndWait(ctx, 0, 0, time.Second, func() error { return nil })
	}()
	select {
	case err := <-page0Done:
		t.Fatalf("page 0 returned before ACK: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	ack.Receive(0)
	if err := <-page0Done; err != nil {
		t.Fatalf("page 0 failed after ACK: %v", err)
	}

	// Pages 1..3 with window=4 only require ACK(0), which already arrived.
	for idx := int64(1); idx <= 3; idx++ {
		if err := ack.SendAndWait(ctx, idx, 0, time.Second, func() error { return nil }); err != nil {
			t.Fatalf("page %d unexpectedly blocked: %v", idx, err)
		}
	}

	// Page 4 requires ACK(1). A bogus future ACK(99) must not unblock it.
	page4Done := make(chan error, 1)
	go func() {
		page4Done <- ack.SendAndWait(ctx, 4, 1, time.Second, func() error { return nil })
	}()
	ack.Receive(99)
	select {
	case err := <-page4Done:
		t.Fatalf("page 4 unblocked by future ACK: %v", err)
	case <-time.After(25 * time.Millisecond):
	}

	ack.Receive(1)
	if err := <-page4Done; err != nil {
		t.Fatalf("page 4 failed after ACK(1): %v", err)
	}

	// Timeout returns DeadlineExceeded cleanly.
	err := ack.SendAndWait(ctx, 5, 5, 20*time.Millisecond, func() error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout err = %v, want DeadlineExceeded", err)
	}
}
