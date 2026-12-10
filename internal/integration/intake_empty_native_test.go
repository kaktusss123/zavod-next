package integration_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

type emptyNativeReplaceDriver struct {
	allowSeen atomic.Bool
	startCnt  atomic.Int32
	sendCount atomic.Int32
}

func (*emptyNativeReplaceDriver) Name() string { return "codex" }

func (*emptyNativeReplaceDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{Harness: "codex"}, nil
}

func (d *emptyNativeReplaceDriver) Start(
	_ context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	_ domain.DriverEventSink,
) (domain.DriverSession, error) {
	d.startCnt.Add(1)
	d.allowSeen.Store(spec.AllowMissingNativeSession)
	if spec.NativeSessionID == "missing-native" && !spec.AllowMissingNativeSession {
		return nil, domain.ErrNotFound
	}
	if onSpawned != nil {
		if err := onSpawned(domain.RuntimeLease{PID: 4242, PGID: 4242, StartedAt: time.Now().UTC()}); err != nil {
			return nil, err
		}
	}
	return &emptyNativeReplaceSession{nativeID: "replaced-native", driver: d}, nil
}

type emptyNativeReplaceSession struct {
	nativeID string
	driver   *emptyNativeReplaceDriver
}

func (*emptyNativeReplaceSession) PID() int                       { return 4242 }
func (*emptyNativeReplaceSession) PGID() int                      { return 4242 }
func (s *emptyNativeReplaceSession) NativeSessionID() string      { return s.nativeID }
func (*emptyNativeReplaceSession) StopTurn(context.Context) error { return nil }
func (*emptyNativeReplaceSession) Close(context.Context) error    { return nil }
func (s *emptyNativeReplaceSession) SendInput(_ context.Context, _ domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "guarded"}
		}
	}
	s.driver.sendCount.Add(1)
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (*emptyNativeReplaceSession) Steer(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent}
}
func (*emptyNativeReplaceSession) RespondDialog(context.Context, string, []byte, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent}
}

func TestAcceptCommandDirectInputReplacesMissingEmptyNativeSessionOnce(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "zavod.sqlite"), store.WithNodeID("node-f5"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	drv := &emptyNativeReplaceDriver{}
	eng, err := engine.New(engine.Config{
		Store:   st,
		Drivers: map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: uuid.NewString(),
		Harness:   "codex",
		Title:     "Empty Native",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionID := created.Session.ID
	if _, _, err := st.RecordOpenedNativeSession(ctx, sessionID, domain.SessionStatusIdle, "missing-native"); err != nil {
		t.Fatal(err)
	}

	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	addr := domain.IntakeAddress{
		NodeID:    meta.NodeID,
		NodeEpoch: meta.NodeEpoch,
		CommandID: uuid.NewString(),
	}
	raw, _ := json.Marshal(map[string]any{
		"operation": "submit_input",
		"sessionId": sessionID,
		"body":      map[string]any{"mode": "send", "text": "hello after missing empty native"},
	})
	if _, err := eng.AcceptCommand(ctx, domain.IntakeSubmission{Address: addr, Request: raw}); err != nil {
		t.Fatalf("AcceptCommand submit_input: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		receipt, err := eng.GetCommandReceipt(ctx, addr)
		if err != nil {
			t.Fatalf("GetCommandReceipt: %v", err)
		}
		if receipt.State == domain.IntakeApplied && receipt.DeliveryState == domain.DeliveryStateDelivered {
			break
		}
		if receipt.State == domain.IntakeFailed {
			t.Fatalf("direct input failed instead of replacing missing empty native session: %+v", receipt)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for delivery, last receipt: %+v", receipt)
		}
		time.Sleep(15 * time.Millisecond)
	}

	if !drv.allowSeen.Load() {
		t.Fatal("expected AllowMissingNativeSession=true on Start for pre-write addressed input")
	}
	if got := drv.sendCount.Load(); got != 1 {
		t.Fatalf("driver SendInput count = %d, want 1", got)
	}
	sess, err := st.GetSession(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if sess.NativeSessionID != "replaced-native" {
		t.Fatalf("NativeSessionID = %q, want %q", sess.NativeSessionID, "replaced-native")
	}
}

func TestAcceptCommandDirectInputBlockedAfterWriteBoundaryOnMissingNative(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "zavod.sqlite"), store.WithNodeID("node-f5-neg"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	drv := &emptyNativeReplaceDriver{}
	eng, err := engine.New(engine.Config{
		Store:   st,
		Drivers: map[string]domain.HarnessDriver{"codex": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: uuid.NewString(),
		Harness:   "codex",
		Title:     "Post-Write Boundary",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionID := created.Session.ID
	if _, _, err := st.RecordOpenedNativeSession(ctx, sessionID, domain.SessionStatusIdle, "missing-native"); err != nil {
		t.Fatal(err)
	}

	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an earlier addressed input that crossed write_possible=1 and ended uncertain.
	priorAddr := domain.IntakeAddress{NodeID: meta.NodeID, NodeEpoch: meta.NodeEpoch, CommandID: uuid.NewString()}
	priorLease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		Intake:    &domain.IntakeIdentity{Address: priorAddr, Operation: domain.IntakeInput, Fingerprint: "fp-prior"},
		SessionID: sessionID, CommandID: priorAddr.CommandID, Mode: domain.InputModeSend, Text: "prior",
	})
	if err != nil {
		t.Fatal(err)
	}
	if marked, err := st.MarkIntakeWritePossible(ctx, priorAddr); err != nil || !marked {
		t.Fatalf("MarkIntakeWritePossible: %t %v", marked, err)
	}
	if _, err := st.FinishDelivery(ctx, priorLease.Attempt.AttemptID, domain.DeliveryStateUncertain, "process_restarted"); err != nil {
		t.Fatal(err)
	}

	nextAddr := domain.IntakeAddress{NodeID: meta.NodeID, NodeEpoch: meta.NodeEpoch, CommandID: uuid.NewString()}
	raw, _ := json.Marshal(map[string]any{
		"operation": "submit_input",
		"sessionId": sessionID,
		"body":      map[string]any{"mode": "send", "text": "must not replace after write boundary"},
	})
	if _, err := eng.AcceptCommand(ctx, domain.IntakeSubmission{Address: nextAddr, Request: raw}); err != nil {
		t.Fatalf("AcceptCommand submit_input: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		receipt, err := eng.GetCommandReceipt(ctx, nextAddr)
		if err != nil {
			t.Fatalf("GetCommandReceipt: %v", err)
		}
		if receipt.State == domain.IntakeFailed {
			break
		}
		if receipt.State == domain.IntakeApplied {
			t.Fatalf("unexpectedly replaced missing native session after write boundary: %+v", receipt)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for failure, last receipt: %+v", receipt)
		}
		time.Sleep(15 * time.Millisecond)
	}

	if drv.allowSeen.Load() {
		t.Fatal("expected AllowMissingNativeSession=false after write boundary")
	}
	if got := drv.sendCount.Load(); got != 0 {
		t.Fatalf("driver SendInput count = %d, want 0", got)
	}
}
