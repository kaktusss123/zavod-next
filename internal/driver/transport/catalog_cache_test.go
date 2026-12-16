package transport_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

type testCatalog struct {
	availability string
	models       []string
	modes        []string
}

func cloneTestCatalog(c testCatalog) testCatalog {
	return testCatalog{
		availability: c.availability,
		models:       slices.Clone(c.models),
		modes:        slices.Clone(c.modes),
	}
}

func equalTestCatalog(a, b testCatalog) bool {
	return a.availability == b.availability &&
		slices.Equal(a.models, b.models) &&
		slices.Equal(a.modes, b.modes)
}

func emptyTestCatalog(avail string) testCatalog {
	return testCatalog{availability: avail}
}

func waitFor(t *testing.T, timeout time.Duration, pred func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pred() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}

func TestCatalogCacheTwoFailureFlakeFilterAndRecovery(t *testing.T) {
	var (
		mu       sync.Mutex
		nextCat  = testCatalog{availability: domain.HarnessReady, models: []string{"m1"}, modes: []string{"on-request"}}
		nextErr  error
		probes   atomic.Int32
		changes  atomic.Int32
		probeC   = make(chan int32, 32)
		changeCh = make(chan struct{}, 32)
	)

	cache := transport.NewCatalogCache(transport.CatalogCacheConfig[testCatalog]{
		TTL:                60 * time.Millisecond,
		FailureCooldown:    40 * time.Millisecond,
		MaxRecoveryBackoff: 160 * time.Millisecond,
		ProbeTimeout:       time.Second,
		Probe: func(context.Context) (testCatalog, error) {
			n := probes.Add(1)
			mu.Lock()
			c, err := nextCat, nextErr
			mu.Unlock()
			select {
			case probeC <- n:
			default:
			}
			return c, err
		},
		Clone: cloneTestCatalog,
		Equal: equalTestCatalog,
		Empty: emptyTestCatalog,
	})
	defer cache.Close()

	cache.SetOnChange(func() {
		changes.Add(1)
		select {
		case changeCh <- struct{}{}:
		default:
		}
	})

	// 1. Cold start populates cache and emits initial change.
	got1 := cache.Get(t.Context())
	if got1.availability != domain.HarnessReady || !slices.Equal(got1.models, []string{"m1"}) {
		t.Fatalf("cold start = %+v, want ready + [m1]", got1)
	}
	if changes.Load() != 1 {
		t.Fatalf("changes after cold start = %d, want 1", changes.Load())
	}

	// 2. First transient failure via explicit Refresh preserves lastGood briefly and does NOT fire onChange.
	mu.Lock()
	nextErr = errors.New("temporary hiccup")
	mu.Unlock()

	got2 := cache.Refresh(t.Context())
	if got2.availability != domain.HarnessReady || !slices.Equal(got2.models, []string{"m1"}) || !slices.Equal(got2.modes, []string{"on-request"}) {
		t.Fatalf("1st transient failure must preserve lastGood, got %+v", got2)
	}
	if changes.Load() != 1 {
		t.Fatalf("1st transient failure must not fire onChange, got %d", changes.Load())
	}

	// 3. Background confirmation probe runs after FailureCooldown; 2nd consecutive transient failure clears honestly and fires onChange.
	waitFor(t, 2*time.Second, func() bool {
		c := cache.Get(t.Context())
		return c.availability == domain.HarnessUnavailable && len(c.models) == 0 && len(c.modes) == 0
	})
	if changes.Load() != 2 {
		t.Fatalf("2nd consecutive transient failure must fire onChange once, got %d", changes.Load())
	}

	// 4. Recovery succeeds automatically on background recovery backoff and restores real models/modes + fires onChange.
	mu.Lock()
	nextErr = nil
	nextCat = testCatalog{availability: domain.HarnessReady, models: []string{"m2"}, modes: []string{"on-request", "auto"}}
	mu.Unlock()

	waitFor(t, 2*time.Second, func() bool {
		c := cache.Get(t.Context())
		return c.availability == domain.HarnessReady && slices.Equal(c.models, []string{"m2"}) && slices.Equal(c.modes, []string{"on-request", "auto"})
	})
	if changes.Load() != 3 {
		t.Fatalf("recovery must fire onChange, got %d", changes.Load())
	}

	// 5. Re-probing with identical visible catalog must NOT fire onChange.
	gotSame := cache.Refresh(t.Context())
	if gotSame.availability != domain.HarnessReady || !slices.Equal(gotSame.models, []string{"m2"}) {
		t.Fatalf("refresh same = %+v", gotSame)
	}
	if changes.Load() != 3 {
		t.Fatalf("unchanged refresh must not fire onChange, got %d", changes.Load())
	}
}

func TestCatalogCacheDeterministicFailuresClearImmediately(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		wantAvail string
	}{
		{"auth_required", transport.ErrAuthRequired, domain.HarnessAuthRequired},
		{"missing", errors.New("missing"), domain.HarnessMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu      sync.Mutex
				nextErr error
				probes  atomic.Int32
				changes atomic.Int32
			)
			cache := transport.NewCatalogCache(transport.CatalogCacheConfig[testCatalog]{
				TTL:             time.Minute,
				FailureCooldown: 40 * time.Millisecond,
				ProbeTimeout:    time.Second,
				Probe: func(context.Context) (testCatalog, error) {
					probes.Add(1)
					mu.Lock()
					err := nextErr
					mu.Unlock()
					if err != nil {
						return testCatalog{}, err
					}
					return testCatalog{availability: domain.HarnessReady, models: []string{"m1"}, modes: []string{"on-request"}}, nil
				},
				Clone: cloneTestCatalog,
				Equal: equalTestCatalog,
				Empty: emptyTestCatalog,
				ClassifyError: func(err error) string {
					if errors.Is(err, transport.ErrAuthRequired) {
						return domain.HarnessAuthRequired
					}
					return domain.HarnessMissing
				},
			})
			defer cache.Close()
			cache.SetOnChange(func() { changes.Add(1) })

			if got := cache.Get(t.Context()); got.availability != domain.HarnessReady {
				t.Fatalf("initial = %+v", got)
			}

			mu.Lock()
			nextErr = tc.err
			mu.Unlock()

			// Deterministic failure clears on the FIRST failure (no 2-failure grace) and emits onChange.
			got := cache.Refresh(t.Context())
			if got.availability != tc.wantAvail || len(got.models) != 0 || len(got.modes) != 0 {
				t.Fatalf("deterministic failure = %+v, want avail=%q empty models/modes", got, tc.wantAvail)
			}
			if changes.Load() != 2 {
				t.Fatalf("changes = %d, want 2", changes.Load())
			}

			// Deterministic failures must NOT spin recovery timers.
			before := probes.Load()
			time.Sleep(120 * time.Millisecond)
			if after := probes.Load(); after != before {
				t.Fatalf("deterministic failure unexpectedly ran background recovery probes (%d -> %d)", before, after)
			}
		})
	}
}

func TestCatalogCacheStaleWhileRevalidateAndExplicitRefresh(t *testing.T) {
	var (
		mu      sync.Mutex
		version int
		blockCh = make(chan struct{})
		started = make(chan struct{}, 4)
		changes atomic.Int32
	)
	cache := transport.NewCatalogCache(transport.CatalogCacheConfig[testCatalog]{
		TTL:             40 * time.Millisecond,
		FailureCooldown: time.Minute,
		ProbeTimeout:    2 * time.Second,
		Probe: func(ctx context.Context) (testCatalog, error) {
			mu.Lock()
			version++
			v := version
			mu.Unlock()
			if v == 2 {
				started <- struct{}{}
				select {
				case <-blockCh:
				case <-ctx.Done():
					return testCatalog{}, ctx.Err()
				}
			}
			return testCatalog{availability: domain.HarnessReady, models: []string{fmt.Sprintf("m%d", v)}}, nil
		},
		Clone: cloneTestCatalog,
		Equal: equalTestCatalog,
		Empty: emptyTestCatalog,
	})
	defer cache.Close()
	cache.SetOnChange(func() { changes.Add(1) })

	// Cold start blocks and returns m1.
	got1 := cache.Get(t.Context())
	if !slices.Equal(got1.models, []string{"m1"}) {
		t.Fatalf("got1 = %+v, want m1", got1)
	}

	// Expire TTL. Calling Get with a very short caller ctx must return stale m1 immediately
	// AND keep the detached background probe alive until released.
	time.Sleep(60 * time.Millisecond)
	shortCtx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
	gotStale := cache.Get(shortCtx)
	cancel()
	if !slices.Equal(gotStale.models, []string{"m1"}) {
		t.Fatalf("SWR Get = %+v, want stale m1 immediately", gotStale)
	}

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("SWR background probe did not start")
	}

	// Explicit Refresh joins the inflight SWR probe and waits for completion.
	refreshDone := make(chan testCatalog, 1)
	go func() {
		refreshDone <- cache.Refresh(t.Context())
	}()

	time.Sleep(15 * time.Millisecond)
	close(blockCh)

	select {
	case gotFresh := <-refreshDone:
		if !slices.Equal(gotFresh.models, []string{"m2"}) {
			t.Fatalf("Refresh = %+v, want m2", gotFresh)
		}
	case <-time.After(time.Second):
		t.Fatal("Refresh did not complete")
	}
	if changes.Load() != 2 {
		t.Fatalf("changes = %d, want 2", changes.Load())
	}
}

func TestCatalogCacheInvalidateAndCloseAreClean(t *testing.T) {
	var (
		mu      sync.Mutex
		fail    = true
		changes atomic.Int32
		probes  atomic.Int32
	)
	cache := transport.NewCatalogCache(transport.CatalogCacheConfig[testCatalog]{
		TTL:                time.Minute,
		FailureCooldown:    30 * time.Millisecond,
		MaxRecoveryBackoff: 120 * time.Millisecond,
		ProbeTimeout:       time.Second,
		Probe: func(context.Context) (testCatalog, error) {
			probes.Add(1)
			mu.Lock()
			shouldFail := fail
			mu.Unlock()
			if shouldFail {
				return testCatalog{}, errors.New("boom")
			}
			return testCatalog{availability: domain.HarnessReady, models: []string{"m1"}}, nil
		},
		Clone: cloneTestCatalog,
		Equal: equalTestCatalog,
		Empty: emptyTestCatalog,
	})
	cache.SetOnChange(func() { changes.Add(1) })

	// Cold start transient failure -> empty immediately, schedules recovery.
	got := cache.Get(t.Context())
	if got.availability != domain.HarnessUnavailable || len(got.models) != 0 {
		t.Fatalf("cold failure = %+v", got)
	}

	// Flip to success and wait for recovery.
	mu.Lock()
	fail = false
	mu.Unlock()
	waitFor(t, 2*time.Second, func() bool {
		return cache.Get(t.Context()).availability == domain.HarnessReady
	})

	// Invalidate clears immediately and emits onChange.
	beforeChanges := changes.Load()
	cache.Invalidate()
	if changes.Load() != beforeChanges+1 {
		t.Fatalf("Invalidate did not fire onChange (%d -> %d)", beforeChanges, changes.Load())
	}

	// Close stops any further probes cleanly without leaks.
	cache.Close()
	afterClose := probes.Load()
	time.Sleep(100 * time.Millisecond)
	if probes.Load() != afterClose {
		t.Fatalf("probes continued after Close (%d -> %d)", afterClose, probes.Load())
	}
}

func TestCatalogCacheCanceledRefreshRearmsRecovery(t *testing.T) {
	var (
		mu      sync.Mutex
		mode    = "ready" // "ready" | "fail" | "block" | "recovered"
		entered chan struct{}
		changes atomic.Int32
	)
	cache := transport.NewCatalogCache(transport.CatalogCacheConfig[testCatalog]{
		TTL:                time.Minute,
		FailureCooldown:    40 * time.Millisecond,
		MaxRecoveryBackoff: 80 * time.Millisecond,
		ProbeTimeout:       time.Second,
		Probe: func(ctx context.Context) (testCatalog, error) {
			mu.Lock()
			curMode := mode
			ch := entered
			mu.Unlock()
			switch curMode {
			case "ready":
				return testCatalog{availability: domain.HarnessReady, models: []string{"m1"}}, nil
			case "recovered":
				return testCatalog{availability: domain.HarnessReady, models: []string{"m2"}}, nil
			case "block":
				if ch != nil {
					select {
					case ch <- struct{}{}:
					default:
					}
				}
				<-ctx.Done()
				return testCatalog{}, ctx.Err()
			default:
				return testCatalog{}, errors.New("transient failure")
			}
		},
		Clone: cloneTestCatalog,
		Equal: equalTestCatalog,
		Empty: emptyTestCatalog,
	})
	defer cache.Close()
	cache.SetOnChange(func() { changes.Add(1) })

	// 1. Seed verified catalog.
	if got := cache.Get(t.Context()); got.availability != domain.HarnessReady || !slices.Equal(got.models, []string{"m1"}) {
		t.Fatalf("initial = %+v, want ready m1", got)
	}

	// 2. 1st transient failure keeps lastGood and arms confirmation timer.
	mu.Lock()
	mode = "fail"
	mu.Unlock()
	if got := cache.Refresh(t.Context()); got.availability != domain.HarnessReady || !slices.Equal(got.models, []string{"m1"}) {
		t.Fatalf("after 1st failure = %+v, want preserved m1", got)
	}

	// 3. A caller-canceled Refresh stops the timer while inflight; canceling it MUST re-arm
	//    the confirmation probe so the 2nd failure still clears lastGood automatically.
	blockEntered := make(chan struct{}, 1)
	mu.Lock()
	mode = "block"
	entered = blockEntered
	mu.Unlock()

	cancelCtx, cancel := context.WithCancel(t.Context())
	refreshDone := make(chan testCatalog, 1)
	go func() {
		refreshDone <- cache.Refresh(cancelCtx)
	}()
	select {
	case <-blockEntered:
	case <-time.After(time.Second):
		t.Fatal("Refresh did not enter probe")
	}
	mu.Lock()
	mode = "fail"
	entered = nil
	mu.Unlock()
	cancel()
	<-refreshDone

	waitFor(t, 2*time.Second, func() bool {
		got := cache.Get(t.Context())
		return got.availability == domain.HarnessUnavailable && len(got.models) == 0
	})

	// 4. Another caller-canceled Refresh during unavailable recovery MUST re-arm the recovery loop
	//    so the catalog still recovers automatically once the harness returns.
	blockEntered2 := make(chan struct{}, 1)
	mu.Lock()
	mode = "block"
	entered = blockEntered2
	mu.Unlock()

	cancelCtx2, cancel2 := context.WithCancel(t.Context())
	refreshDone2 := make(chan testCatalog, 1)
	go func() {
		refreshDone2 <- cache.Refresh(cancelCtx2)
	}()
	select {
	case <-blockEntered2:
	case <-time.After(time.Second):
		t.Fatal("2nd Refresh did not enter probe")
	}
	mu.Lock()
	mode = "recovered"
	entered = nil
	mu.Unlock()
	cancel2()
	<-refreshDone2

	waitFor(t, 2*time.Second, func() bool {
		got := cache.Get(t.Context())
		return got.availability == domain.HarnessReady && slices.Equal(got.models, []string{"m2"})
	})
	if changes.Load() < 3 {
		t.Fatalf("expected onChange on initial, 2nd-failure clear, and recovery; got %d", changes.Load())
	}
}
