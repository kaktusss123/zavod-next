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

type deleteGuardStore struct {
	domain.Store
	inDeleteTx    chan struct{}
	releaseDelete chan error
}

func (s deleteGuardStore) DeleteSession(ctx context.Context, _ string) (domain.DeleteResult, error) {
	s.inDeleteTx <- struct{}{}
	select {
	case err := <-s.releaseDelete:
		if err != nil {
			return domain.DeleteResult{}, err
		}
		return domain.DeleteResult{Deleted: true, Seq: 1}, nil
	case <-ctx.Done():
		return domain.DeleteResult{}, ctx.Err()
	}
}

func (deleteGuardStore) NodeMeta(context.Context) (domain.NodeMeta, error) {
	return domain.NodeMeta{NodeID: "node-1", NodeEpoch: "epoch-1"}, nil
}

func TestDeleteSessionClosesWriteEligibilityBeforeTxAndRestoresOnRollback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	st := deleteGuardStore{
		inDeleteTx:    make(chan struct{}, 2),
		releaseDelete: make(chan error, 2),
	}
	e, err := New(Config{Store: st})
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

	// 1. Delete fails/rolls back: write attempts are rejected while the tx is active,
	//    then cleanly restored once rollback completes.
	delErr := errors.New("sqlite busy")
	delDone := make(chan error, 1)
	go func() { delDone <- e.DeleteSession(ctx, rt.sessionID) }()

	select {
	case <-st.inDeleteTx:
	case <-ctx.Done():
		t.Fatal("DeleteSession did not enter store transaction")
	}

	if err := guard.WithWriteAttempt(func() { t.Error("write executed during delete transaction") }); !errors.Is(err, domain.ErrLaunchSuperseded) {
		t.Fatalf("write during delete tx = %v, want ErrLaunchSuperseded", err)
	}

	st.releaseDelete <- delErr
	select {
	case err := <-delDone:
		if !errors.Is(err, delErr) {
			t.Fatalf("DeleteSession = %v, want %v", err, delErr)
		}
	case <-ctx.Done():
		t.Fatal("DeleteSession did not return after rollback")
	}

	wroteAfterRollback := false
	if err := guard.WithWriteAttempt(func() { wroteAfterRollback = true }); err != nil || !wroteAfterRollback {
		t.Fatalf("write after delete rollback = (%v, wrote=%v), want (nil, true)", err, wroteAfterRollback)
	}

	// 2. Successful delete permanently closes write eligibility.
	go func() { delDone <- e.DeleteSession(ctx, rt.sessionID) }()
	select {
	case <-st.inDeleteTx:
	case <-ctx.Done():
		t.Fatal("second DeleteSession did not enter store transaction")
	}
	st.releaseDelete <- nil
	select {
	case err := <-delDone:
		if err != nil {
			t.Fatalf("second DeleteSession: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("second DeleteSession did not complete")
	}

	if err := guard.WithWriteAttempt(func() { t.Error("write executed after committed delete") }); !errors.Is(err, domain.ErrLaunchSuperseded) {
		t.Fatalf("write after committed delete = %v, want ErrLaunchSuperseded", err)
	}
}
