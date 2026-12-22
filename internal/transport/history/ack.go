package history

import (
	"context"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// Ack tracks acknowledged history page indices for a session subscription.
// Wait enforces strict stop-and-wait on a single page; SendAndWait allows a
// bounded sliding window when requiredAck < index.
type Ack struct {
	mu       sync.Mutex
	hasSent  bool
	maxSent  int64
	hasAck   bool
	maxAcked int64
	changed  chan struct{}
}

func (a *Ack) Wait(ctx context.Context, index int64, timeout time.Duration, send func() error) error {
	return a.SendAndWait(ctx, index, index, timeout, send)
}

func (a *Ack) SendAndWait(ctx context.Context, index, requiredAck int64, timeout time.Duration, send func() error) error {
	a.mu.Lock()
	if !a.hasSent || index > a.maxSent {
		a.maxSent = index
		a.hasSent = true
	}
	a.mu.Unlock()

	if err := send(); err != nil {
		return err
	}

	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	for {
		a.mu.Lock()
		if a.hasAck && a.maxAcked >= requiredAck {
			a.mu.Unlock()
			return nil
		}
		if a.changed == nil {
			a.changed = make(chan struct{})
		}
		ch := a.changed
		a.mu.Unlock()

		if timer == nil {
			timer = time.NewTimer(timeout)
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return context.DeadlineExceeded
		}
	}
}

func (a *Ack) Receive(index int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.hasSent || index < 0 || index > a.maxSent {
		return
	}
	if !a.hasAck || index > a.maxAcked {
		a.maxAcked = index
		a.hasAck = true
		if a.changed != nil {
			close(a.changed)
			a.changed = nil
		}
	}
}

// Invalidated returns the delivery-invalidation channel for sub, or nil if
// the subscription does not expose a delivery guard.
func Invalidated(sub domain.SessionSubscription) <-chan struct{} {
	if guard, ok := sub.(domain.SessionDeliveryGuard); ok {
		return guard.Invalidated()
	}
	return nil
}

// IsInvalidated reports whether a delivery-invalidation channel has closed.
func IsInvalidated(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
