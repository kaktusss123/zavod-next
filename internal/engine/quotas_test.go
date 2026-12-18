package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type stubQuotaDriver struct {
	name      string
	fetchFn   func(ctx context.Context) (domain.HarnessQuota, error)
	calls     atomic.Int32
	onSpawned func(sink domain.DriverEventSink)
}

func (d *stubQuotaDriver) Name() string { return d.name }
func (d *stubQuotaDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{Harness: d.name}, nil
}
func (d *stubQuotaDriver) Start(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
	if onSpawned != nil {
		if err := onSpawned(domain.RuntimeLease{SessionID: spec.SessionID, LaunchAttemptID: spec.LaunchAttemptID, PID: 100, PGID: 100, StartedAt: time.Now().UTC()}); err != nil {
			return nil, err
		}
	}
	if d.onSpawned != nil {
		d.onSpawned(sink)
	}
	return &noopDriverSession{}, nil
}
func (d *stubQuotaDriver) FetchQuota(ctx context.Context) (domain.HarnessQuota, error) {
	d.calls.Add(1)
	if d.fetchFn != nil {
		return d.fetchFn(ctx)
	}
	return domain.HarnessQuota{
		Harness:   d.name,
		Status:    domain.QuotaStatusOK,
		FetchedAt: time.Now().UTC(),
		Pools: []domain.QuotaPool{{
			ID: d.name, Name: d.name, IsPrimary: true,
			Windows: []domain.QuotaWindow{{Kind: domain.QuotaWindowKindWeekly, RemainingPercent: 80, UsedPercent: 20}},
		}},
	}, nil
}

type noopDriverSession struct{}

func (*noopDriverSession) PID() int                { return 100 }
func (*noopDriverSession) PGID() int               { return 100 }
func (*noopDriverSession) NativeSessionID() string { return "native-1" }
func (*noopDriverSession) SendInput(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (*noopDriverSession) Steer(context.Context, domain.TurnInput, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (*noopDriverSession) RespondDialog(context.Context, string, []byte, domain.DeliveryGuard) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}
func (*noopDriverSession) StopTurn(context.Context) error { return nil }
func (*noopDriverSession) Close(context.Context) error    { return nil }

type nonQuotaDriver struct{ name string }

func (d *nonQuotaDriver) Name() string { return d.name }
func (d *nonQuotaDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{Harness: d.name}, nil
}
func (d *nonQuotaDriver) Start(context.Context, domain.LaunchSpec, func(domain.RuntimeLease) error, domain.DriverEventSink) (domain.DriverSession, error) {
	return &noopDriverSession{}, nil
}

func TestGetNodeQuotasParallelSingleflightTTLAndForce(t *testing.T) {
	st := newMockStore("node-1", "ep-1")
	started := make(chan string, 2)
	release := make(chan struct{})

	agyDrv := &stubQuotaDriver{
		name: "agy",
		fetchFn: func(ctx context.Context) (domain.HarnessQuota, error) {
			started <- "agy"
			select {
			case <-release:
			case <-ctx.Done():
				return domain.HarnessQuota{}, ctx.Err()
			}
			return domain.HarnessQuota{
				Harness:   "agy",
				Status:    domain.QuotaStatusOK,
				FetchedAt: time.Now().UTC(),
				Pools: []domain.QuotaPool{{
					ID: "gemini", Name: "Gemini Models", IsPrimary: true,
					Windows: []domain.QuotaWindow{{Kind: domain.QuotaWindowKind5h, RemainingPercent: 75, UsedPercent: 25}},
				}},
			}, nil
		},
	}
	codexDrv := &stubQuotaDriver{
		name: "codex",
		fetchFn: func(ctx context.Context) (domain.HarnessQuota, error) {
			started <- "codex"
			select {
			case <-release:
			case <-ctx.Done():
				return domain.HarnessQuota{}, ctx.Err()
			}
			return domain.HarnessQuota{
				Harness:   "codex",
				Status:    domain.QuotaStatusOK,
				PlanType:  "pro",
				FetchedAt: time.Now().UTC(),
				Pools: []domain.QuotaPool{{
					ID: "codex", Name: "Codex", IsPrimary: true,
					Windows: []domain.QuotaWindow{{Kind: domain.QuotaWindowKindWeekly, RemainingPercent: 90, UsedPercent: 10}},
				}},
			}, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store: st,
		Drivers: map[string]domain.HarnessDriver{
			"agy":   agyDrv,
			"codex": codexDrv,
			"pi":    &nonQuotaDriver{name: "pi"},
		},
		QuotaCacheTTL:      time.Minute,
		QuotaErrorCooldown: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	// 1. Verify NodeIdentity advertises SupportsQuotas without probing drivers.
	idInfo, err := eng.NodeIdentity(t.Context())
	if err != nil || !idInfo.SupportsQuotas {
		t.Fatalf("NodeIdentity = (%+v, %v), want SupportsQuotas=true", idInfo, err)
	}
	if agyDrv.calls.Load() != 0 || codexDrv.calls.Load() != 0 {
		t.Fatal("NodeIdentity must not invoke quota probes")
	}

	// 2. Concurrent callers coalesce via singleflight AND agy + codex run in parallel.
	const callers = 4
	results := make([]domain.NodeQuotas, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = eng.GetNodeQuotas(t.Context(), idx == callers-1)
		}(i)
	}

	seen := map[string]bool{}
	for range 2 {
		select {
		case h := <-started:
			seen[h] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("expected agy and codex probes to start concurrently; seen=%v", seen)
		}
	}
	close(release)
	wg.Wait()

	for i := range callers {
		if errs[i] != nil {
			t.Fatalf("caller %d err = %v", i, errs[i])
		}
		if len(results[i].Harnesses) != 2 || results[i].Harnesses[0].Harness != "agy" || results[i].Harnesses[1].Harness != "codex" {
			t.Fatalf("caller %d unexpected harnesses (pi must be skipped, order agy->codex): %+v", i, results[i].Harnesses)
		}
	}
	if agyDrv.calls.Load() != 1 || codexDrv.calls.Load() != 1 {
		t.Fatalf("singleflight calls agy=%d codex=%d, want 1/1", agyDrv.calls.Load(), codexDrv.calls.Load())
	}

	// 3. Cached call returns defensive copy without re-probing.
	results[0].Harnesses[0].Pools[0].Name = "mutated"
	cached, err := eng.GetNodeQuotas(t.Context(), false)
	if err != nil {
		t.Fatalf("cached GetNodeQuotas: %v", err)
	}
	if cached.Harnesses[0].Pools[0].Name != "Gemini Models" {
		t.Fatalf("cache was mutated by caller: %+v", cached.Harnesses[0].Pools[0])
	}
	if agyDrv.calls.Load() != 1 || codexDrv.calls.Load() != 1 {
		t.Fatalf("cache hit re-probed drivers: agy=%d codex=%d", agyDrv.calls.Load(), codexDrv.calls.Load())
	}

	// 4. force=true bypasses warm TTL cache.
	if _, err := eng.GetNodeQuotas(t.Context(), true); err != nil {
		t.Fatalf("force GetNodeQuotas: %v", err)
	}
	if agyDrv.calls.Load() != 2 || codexDrv.calls.Load() != 2 {
		t.Fatalf("force=true calls agy=%d codex=%d, want 2/2", agyDrv.calls.Load(), codexDrv.calls.Load())
	}
}

func TestGetNodeQuotasErrorCooldownAndInvalidation(t *testing.T) {
	st := newMockStore("node-1", "ep-1")
	var failFirst atomic.Bool
	failFirst.Store(true)

	var sinkCh = make(chan domain.DriverEventSink, 1)
	agyDrv := &stubQuotaDriver{
		name: "agy",
		onSpawned: func(sink domain.DriverEventSink) {
			select {
			case sinkCh <- sink:
			default:
			}
		},
		fetchFn: func(context.Context) (domain.HarnessQuota, error) {
			if failFirst.Load() {
				return domain.HarnessQuota{Harness: "agy", Status: domain.QuotaStatusError, Error: "temp failure", Pools: []domain.QuotaPool{}, FetchedAt: time.Now().UTC()}, nil
			}
			return domain.HarnessQuota{Harness: "agy", Status: domain.QuotaStatusOK, Pools: []domain.QuotaPool{}, FetchedAt: time.Now().UTC()}, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:              st,
		Drivers:            map[string]domain.HarnessDriver{"agy": agyDrv},
		QuotaCacheTTL:      time.Hour,
		QuotaErrorCooldown: 60 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	// First call returns error -> cached for short error cooldown (60ms), not 1h.
	q1, err := eng.GetNodeQuotas(t.Context(), false)
	if err != nil || q1.Harnesses[0].Status != domain.QuotaStatusError {
		t.Fatalf("q1 = (%+v, %v), want error", q1, err)
	}
	failFirst.Store(false)
	// Immediate second call hits cooldown cache.
	q2, err := eng.GetNodeQuotas(t.Context(), false)
	if err != nil || q2.Harnesses[0].Status != domain.QuotaStatusError || agyDrv.calls.Load() != 1 {
		t.Fatalf("cooldown hit failed: q2=%+v calls=%d", q2, agyDrv.calls.Load())
	}
	// After cooldown expires, fresh probe recovers to ok.
	time.Sleep(80 * time.Millisecond)
	q3, err := eng.GetNodeQuotas(t.Context(), false)
	if err != nil || q3.Harnesses[0].Status != domain.QuotaStatusOK || agyDrv.calls.Load() != 2 {
		t.Fatalf("recovery after cooldown failed: q3=%+v calls=%d", q3, agyDrv.calls.Load())
	}

	// Updating harness launch config invalidates the 1h cache.
	if _, err := eng.SetHarnessLaunchConfig(t.Context(), domain.NodeHarnessLaunchConfig{}); err != nil {
		t.Fatalf("SetHarnessLaunchConfig: %v", err)
	}
	if _, err := eng.GetNodeQuotas(t.Context(), false); err != nil {
		t.Fatalf("GetNodeQuotas after SetHarnessLaunchConfig: %v", err)
	}
	if agyDrv.calls.Load() != 3 {
		t.Fatalf("calls after launch config update = %d, want 3", agyDrv.calls.Load())
	}

	// Completing a root turn on a quota-supporting harness invalidates the 1h cache.
	created, err := eng.CreateSession(t.Context(), domain.CreateSessionCmd{Harness: "agy", Title: "quota test"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := eng.SubmitInput(t.Context(), domain.SubmitInputCmd{
		SessionID: created.Session.ID,
		CommandID: "cmd-quota-1",
		Mode:      domain.InputModeSend,
		Text:      "hi",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	var sink domain.DriverEventSink
	select {
	case sink = <-sinkCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for driver sink")
	}
	payload, _ := json.Marshal(domain.TurnEventPayload{Status: domain.TurnStatusCompleted})
	if err := sink.OnEvent(t.Context(), domain.NewStreamEvent{
		StreamID:    "root",
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: payload,
	}); err != nil {
		t.Fatalf("sink.OnEvent(turn completed): %v", err)
	}

	if _, err := eng.GetNodeQuotas(t.Context(), false); err != nil {
		t.Fatalf("GetNodeQuotas after turn completion: %v", err)
	}
	if agyDrv.calls.Load() != 4 {
		t.Fatalf("calls after turn completion = %d, want 4", agyDrv.calls.Load())
	}
}

func newQuotaTestEngine(t *testing.T, drv *stubQuotaDriver) *engine.Engine {
	t.Helper()
	eng, err := engine.New(engine.Config{
		Store:   newMockStore("node-1", "ep-1"),
		Drivers: map[string]domain.HarnessDriver{drv.name: drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	return eng
}

func TestGetNodeQuotasCancelingFirstCallerKeepsSharedProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		drv := &stubQuotaDriver{
			name: "pi",
			fetchFn: func(ctx context.Context) (domain.HarnessQuota, error) {
				select {
				case <-release:
					return domain.HarnessQuota{Status: domain.QuotaStatusOK}, nil
				case <-ctx.Done():
					return domain.HarnessQuota{}, ctx.Err()
				}
			},
		}
		eng := newQuotaTestEngine(t, drv)
		first, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := eng.GetNodeQuotas(first, false)
			done <- err
		}()
		synctest.Wait()
		go func() {
			got, err := eng.GetNodeQuotas(t.Context(), false)
			if err != nil || len(got.Harnesses) != 1 || got.Harnesses[0].Status != domain.QuotaStatusOK {
				t.Errorf("second caller got (%+v, %v), want one successful quota", got, err)
			}
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("first caller got %v, want context.Canceled", err)
			}
		default:
			t.Error("first caller still waiting for the probe")
		}
		close(release)
		synctest.Wait()
		if got := drv.calls.Load(); got != 1 {
			t.Errorf("probes = %d, want 1", got)
		}
	})
}

func TestGetNodeQuotasInvalidationSeparatesOutstandingAndNewRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		drv := &stubQuotaDriver{name: "pi"}
		drv.fetchFn = func(ctx context.Context) (domain.HarnessQuota, error) {
			q := domain.HarnessQuota{Status: domain.QuotaStatusOK, PlanType: "current"}
			if drv.calls.Load() == 1 {
				q.PlanType = "previous"
				select {
				case <-release:
				case <-ctx.Done():
					return domain.HarnessQuota{}, ctx.Err()
				}
			}
			return q, nil
		}
		eng := newQuotaTestEngine(t, drv)
		checkPlan := func(want string) {
			t.Helper()
			got, err := eng.GetNodeQuotas(t.Context(), false)
			if err != nil || len(got.Harnesses) != 1 || got.Harnesses[0].PlanType != want {
				t.Errorf("GetNodeQuotas = (%+v, %v), want plan %q", got, err, want)
			}
		}
		go func() { checkPlan("previous") }()
		synctest.Wait()
		if _, err := eng.SetHarnessLaunchConfig(t.Context(), domain.NodeHarnessLaunchConfig{}); err != nil {
			t.Fatal(err)
		}
		checkPlan("current")
		close(release)
		synctest.Wait()
		checkPlan("current")
		if got := drv.calls.Load(); got != 2 {
			t.Errorf("probes = %d, want one per configuration", got)
		}
	})
}

func TestGetNodeQuotasIsolatesHangingDriverTimeoutAndCachesCooldown(t *testing.T) {
	st := newMockStore("node-1", "ep-1")

	hangingDrv := &stubQuotaDriver{
		name: "agy",
		fetchFn: func(ctx context.Context) (domain.HarnessQuota, error) {
			<-ctx.Done()
			return domain.HarnessQuota{}, ctx.Err()
		},
	}
	healthyDrv := &stubQuotaDriver{
		name: "codex",
		fetchFn: func(context.Context) (domain.HarnessQuota, error) {
			return domain.HarnessQuota{
				Harness:   "codex",
				Status:    domain.QuotaStatusOK,
				PlanType:  "pro",
				FetchedAt: time.Now().UTC(),
				Pools: []domain.QuotaPool{{
					ID: "codex", Name: "Codex", IsPrimary: true,
					Windows: []domain.QuotaWindow{{Kind: domain.QuotaWindowKindWeekly, RemainingPercent: 85, UsedPercent: 15}},
				}},
			}, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store: st,
		Drivers: map[string]domain.HarnessDriver{
			"agy":   hangingDrv,
			"codex": healthyDrv,
		},
		QuotaCacheTTL:      time.Hour,
		QuotaErrorCooldown: 5 * time.Second,
		QuotaProbeTimeout:  80 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	q1, err := eng.GetNodeQuotas(t.Context(), false)
	if err != nil {
		t.Fatalf("GetNodeQuotas returned error when one driver timed out: %v", err)
	}
	if len(q1.Harnesses) != 2 {
		t.Fatalf("harnesses len = %d, want 2: %+v", len(q1.Harnesses), q1.Harnesses)
	}
	if q1.Harnesses[0].Harness != "agy" || q1.Harnesses[0].Status != domain.QuotaStatusError || q1.Harnesses[0].Error != "quota probe timed out" {
		t.Fatalf("hanging driver result = %+v, want error with timeout message", q1.Harnesses[0])
	}
	if q1.Harnesses[1].Harness != "codex" || q1.Harnesses[1].Status != domain.QuotaStatusOK || len(q1.Harnesses[1].Pools) != 1 {
		t.Fatalf("healthy driver result = %+v, want ok with pool", q1.Harnesses[1])
	}

	// Follow-up within QuotaErrorCooldown must hit cache without re-invoking the hanging driver.
	q2, err := eng.GetNodeQuotas(t.Context(), false)
	if err != nil {
		t.Fatalf("cached GetNodeQuotas: %v", err)
	}
	if q2.Harnesses[0].Status != domain.QuotaStatusError || q2.Harnesses[1].Status != domain.QuotaStatusOK {
		t.Fatalf("unexpected cached result: %+v", q2.Harnesses)
	}
	if hangingDrv.calls.Load() != 1 || healthyDrv.calls.Load() != 1 {
		t.Fatalf("cooldown cache should not re-probe drivers: agy=%d codex=%d", hangingDrv.calls.Load(), healthyDrv.calls.Load())
	}
}
