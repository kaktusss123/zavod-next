package history

import (
	"context"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// Ack tracks the one in-flight page for a session subscription.
type Ack struct {
	mu    sync.Mutex
	index int64
	done  chan struct{}
}

func (a *Ack) Wait(ctx context.Context, index int64, timeout time.Duration, send func() error) error {
	done := make(chan struct{})
	a.mu.Lock()
	a.index, a.done = index, done
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.done = nil
		a.mu.Unlock()
	}()

	if err := send(); err != nil {
		return err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return context.DeadlineExceeded
	}
}

func (a *Ack) Receive(index int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.done != nil && a.index == index {
		close(a.done)
		a.done = nil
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
