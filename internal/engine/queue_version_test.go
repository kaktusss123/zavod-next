package engine_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestEngineQueuedMessageVersionedEditAndDelete(t *testing.T) {
	ctx := context.Background()
	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(7101, "native-"+spec.SessionID, sink)
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 7101, PGID: 7101,
			}); err != nil {
				return nil, err
			}
			return ds, nil
		},
	}

	_, eng := openEngineWithMockStore(t, drv)
	sessA := createUniqueTestSession(t, eng, "codex", "create-qv-a", "Session A")
	sessB := createUniqueTestSession(t, eng, "codex", "create-qv-b", "Session B")

	// Pause sessA so queued messages remain pending for edit/delete assertions.
	if err := eng.StopSession(ctx, sessA.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "qv-enqueue-1",
		SessionID: sessA.ID,
		Mode:      domain.InputModeQueue,
		Text:      "first",
	})
	if err != nil || res.QueuedMessage == nil {
		t.Fatalf("SubmitInput queue: res=%+v err=%v", res, err)
	}
	msgID := res.QueuedMessage.ID

	// Invalid version returns ErrBadRequest even for nonexistent session.
	for _, badVer := range []int64{0, -1} {
		if _, err := eng.UpdateQueuedMessageVersion(ctx, "missing-session", msgID, badVer, "x"); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("UpdateQueuedMessageVersion(%d) err = %v, want ErrBadRequest", badVer, err)
		}
		if err := eng.DeleteQueuedMessageVersion(ctx, "missing-session", msgID, badVer); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("DeleteQueuedMessageVersion(%d) err = %v, want ErrBadRequest", badVer, err)
		}
	}

	// Cross-session edit/delete returns ErrNotFound.
	if _, err := eng.UpdateQueuedMessageVersion(ctx, sessB.ID, msgID, 1, "wrong session"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-session update err = %v, want ErrNotFound", err)
	}
	if err := eng.DeleteQueuedMessageVersion(ctx, sessB.ID, msgID, 1); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-session delete err = %v, want ErrNotFound", err)
	}

	// Same-text versioned edit increments version from 1 to 2.
	updated, err := eng.UpdateQueuedMessageVersion(ctx, sessA.ID, msgID, 1, "first")
	if err != nil || updated.Version != 2 || updated.Text != "first" {
		t.Fatalf("same-text versioned update: msg=%+v err=%v", updated, err)
	}
	if _, err := eng.UpdateQueuedMessageVersion(ctx, sessA.ID, msgID, 1, "stale"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale update err = %v, want ErrConflict", err)
	}
	if err := eng.DeleteQueuedMessageVersion(ctx, sessA.ID, msgID, 1); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale delete err = %v, want ErrConflict", err)
	}

	// Matching versioned delete removes the message.
	if err := eng.DeleteQueuedMessageVersion(ctx, sessA.ID, msgID, 2); err != nil {
		t.Fatalf("matching versioned delete: %v", err)
	}
	if err := eng.DeleteQueuedMessageVersion(ctx, sessA.ID, msgID, 2); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("second delete err = %v, want ErrNotFound", err)
	}
}

func TestEngineQueuedMessageVersionRacesWithClaimWindow(t *testing.T) {
	ctx := context.Background()
	inClaim := make(chan struct{})
	releaseClaim := make(chan struct{})
	inSend := make(chan struct{})
	releaseSend := make(chan struct{})
	deliveredCh := make(chan string, 1)

	var claimOnce sync.Once
	var unblockClaimOnce sync.Once
	unblockClaim := func() { unblockClaimOnce.Do(func() { close(releaseClaim) }) }
	defer unblockClaim()

	var sendOnce sync.Once
	var unblockSendOnce sync.Once
	unblockSend := func() { unblockSendOnce.Do(func() { close(releaseSend) }) }
	defer unblockSend()

	drv := &mockDriver{
		name: "codex",
		caps: domain.Capabilities{Harness: "codex"},
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(7201, "native-claim", sink)
			ds.sendHook = func(sendCtx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				sendOnce.Do(func() { close(inSend) })
				select {
				case <-releaseSend:
				case <-sendCtx.Done():
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "canceled", Err: sendCtx.Err()}
				}
				if guard.BeforeWrite != nil {
					if err := guard.BeforeWrite(); err != nil {
						return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "before_write_rejected", Err: err}
					}
				}
				deliveredCh <- input.Text
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			if err := onSpawned(domain.RuntimeLease{
				SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 7201, PGID: 7201,
			}); err != nil {
				return nil, err
			}
			return ds, nil
		},
	}

	st, eng := openEngineWithMockStore(t, drv)
	sess := createUniqueTestSession(t, eng, "codex", "create-qv-claim", "Claim Race")
	if err := eng.StopSession(ctx, sess.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "qv-claim-1", SessionID: sess.ID, Mode: domain.InputModeQueue, Text: "queued work",
	})
	if err != nil || res.QueuedMessage == nil {
		t.Fatalf("SubmitInput queue: res=%+v err=%v", res, err)
	}
	msgID := res.QueuedMessage.ID

	st.mu.Lock()
	st.onClaimQueued = func(claimCtx context.Context, sessionID string) {
		if sessionID != sess.ID {
			return
		}
		claimOnce.Do(func() { close(inClaim) })
		select {
		case <-releaseClaim:
		case <-claimCtx.Done():
		}
	}
	st.mu.Unlock()

	if err := eng.ResumeQueue(ctx, sess.ID); err != nil {
		t.Fatalf("ResumeQueue: %v", err)
	}
	waitForSignalOrErr(t, inClaim, nil, 2*time.Second, "ClaimNextQueuedForDispatch entry")

	editErrCh := make(chan error, 1)
	delErrCh := make(chan error, 1)
	go func() {
		_, err := eng.UpdateQueuedMessageVersion(ctx, sess.ID, msgID, 1, "too late")
		editErrCh <- err
	}()
	go func() {
		delErrCh <- eng.DeleteQueuedMessageVersion(ctx, sess.ID, msgID, 1)
	}()

	unblockClaim()
	waitForSignalOrErr(t, inSend, nil, 2*time.Second, "driver SendInput entry")

	if err := waitForErrResult(t, editErrCh, 2*time.Second, "concurrent versioned update"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("versioned update during claim err = %v, want ErrConflict", err)
	}
	if err := waitForErrResult(t, delErrCh, 2*time.Second, "concurrent versioned delete"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("versioned delete during claim err = %v, want ErrConflict", err)
	}

	dispatching, err := st.GetQueuedMessage(ctx, sess.ID, msgID)
	if err != nil || dispatching.State != domain.QueuedMessageStateDispatching || dispatching.Version != 1 || dispatching.Text != "queued work" {
		t.Fatalf("claimed row must remain unmodified while dispatching: msg=%+v err=%v", dispatching, err)
	}

	unblockSend()

	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case gotText := <-deliveredCh:
		if gotText != "queued work" {
			t.Fatalf("delivered text = %q, want %q", gotText, "queued work")
		}
	case <-timer.C:
		t.Fatal("timed out waiting for queued delivery completion")
	}
}
