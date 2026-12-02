package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestWriteAttemptLeavesRuntimeUnlockedAndSerializesWithStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stopStarted := make(chan struct{})
	e, err := New(Config{Store: writeGuardStore{stopStarted: stopStarted}})
	if err != nil {
		t.Fatal(err)
	}
	defer e.baseCancel()

	rt := e.getOrCreateRuntime("session")
	rt.initialized = true
	rt.activeLaunchID = 1
	rt.turnActive = true
	rt.turnID = "turn"
	guard := e.deliveryGuard(rt, 1, "delivery", func() error {
		if !rt.isCurrentTurnLocked(1, 0, "turn") {
			return domain.ErrLaunchSuperseded
		}
		return nil
	})

	writing := make(chan struct{})
	releaseWrite := make(chan struct{})
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- guard.WithWriteAttempt(func() {
			close(writing)
			select {
			case <-releaseWrite:
			case <-ctx.Done():
			}
		})
	}()
	select {
	case <-writing:
	case <-ctx.Done():
		t.Fatal("write attempt did not start")
	}
	if !rt.mu.TryLock() {
		t.Fatal("write attempt held the session runtime lock")
	}
	rt.mu.Unlock()

	stopDone := make(chan error, 1)
	go func() { stopDone <- e.StopSession(ctx, rt.sessionID) }()
	select {
	case <-stopStarted:
	case <-ctx.Done():
		t.Fatal("StopSession did not start")
	}
	select {
	case err := <-stopDone:
		t.Fatalf("StopSession returned before the authorized write finished: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(releaseWrite)
	select {
	case err := <-writeDone:
		if err != nil {
			t.Fatalf("authorized write: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("write attempt did not complete")
	}
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("StopSession: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("StopSession did not complete")
	}

	if err := guard.WithWriteAttempt(func() { t.Error("revoked callback wrote bytes") }); !errors.Is(err, domain.ErrLaunchSuperseded) {
		t.Fatalf("revoked write returned %v, want ErrLaunchSuperseded", err)
	}
}

type writeGuardStore struct {
	domain.Store
	stopStarted chan struct{}
}

func (s writeGuardStore) GetSession(_ context.Context, id string) (domain.Session, error) {
	select {
	case <-s.stopStarted:
	default:
		close(s.stopStarted)
	}
	return domain.Session{ID: id, Status: domain.SessionStatusIdle}, nil
}

func (writeGuardStore) RevokeLaunch(context.Context, string, []string, bool) ([]domain.StreamEvent, error) {
	return nil, nil
}
