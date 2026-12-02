package history

import (
	"context"
	"sync"
	"time"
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
