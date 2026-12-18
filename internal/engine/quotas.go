package engine

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.NodeQuotasService = (*Engine)(nil)

type quotaFetch struct {
	done   chan struct{}
	result domain.NodeQuotas
	err    error
}

// A caller waits for its probe, even if a configuration change has replaced
// the cache. Closing done publishes the result to all callers of this probe.
func (f *quotaFetch) wait(ctx context.Context) (domain.NodeQuotas, error) {
	select {
	case <-f.done:
		if f.err != nil {
			return domain.NodeQuotas{}, f.err
		}
		return f.result.Clone(), nil
	case <-ctx.Done():
		return domain.NodeQuotas{}, ctx.Err()
	}
}

type quotaCache struct {
	mu         sync.Mutex
	generation uint64
	cached     *domain.NodeQuotas
	expiresAt  time.Time
	inflight   *quotaFetch
}

// GetNodeQuotas probes subscription quotas across all registered QuotaProvider
// drivers in parallel, backed by a per-node TTL cache and singleflight coalescing.
// When force is true, the cache TTL is bypassed while concurrent callers still
// share a single in-flight probe.
func (e *Engine) GetNodeQuotas(ctx context.Context, force bool) (domain.NodeQuotas, error) {
	if err := ctx.Err(); err != nil {
		return domain.NodeQuotas{}, err
	}

	e.quotaCache.mu.Lock()
	if !force && e.quotaCache.cached != nil && time.Now().Before(e.quotaCache.expiresAt) {
		snap := e.quotaCache.cached.Clone()
		e.quotaCache.mu.Unlock()
		return snap, nil
	}
	if fetch := e.quotaCache.inflight; fetch != nil {
		e.quotaCache.mu.Unlock()
		return fetch.wait(ctx)
	}

	if !e.admitWorker() {
		e.quotaCache.mu.Unlock()
		return domain.NodeQuotas{}, context.Canceled
	}

	fetch := &quotaFetch{done: make(chan struct{})}
	gen := e.quotaCache.generation
	e.quotaCache.inflight = fetch
	e.quotaCache.mu.Unlock()

	go func() {
		defer e.wg.Done()

		res, err := e.probeAllQuotas(e.baseCtx)

		e.quotaCache.mu.Lock()
		if err == nil && e.quotaCache.generation == gen {
			ttl := e.cfg.QuotaCacheTTL
			if hasQuotaError(res) {
				ttl = e.cfg.QuotaErrorCooldown
			}
			stored := res.Clone()
			e.quotaCache.cached = &stored
			e.quotaCache.expiresAt = time.Now().Add(ttl)
		}
		if e.quotaCache.inflight == fetch {
			e.quotaCache.inflight = nil
		}
		fetch.result = res
		fetch.err = err
		close(fetch.done)
		e.quotaCache.mu.Unlock()
	}()

	return fetch.wait(ctx)
}

func (e *Engine) probeAllQuotas(ctx context.Context) (domain.NodeQuotas, error) {
	if err := ctx.Err(); err != nil {
		return domain.NodeQuotas{}, err
	}

	type namedProvider struct {
		name     string
		provider domain.QuotaProvider
	}
	names := e.orderedDriverNames()
	providers := make([]namedProvider, 0, len(names))
	for _, name := range names {
		drv := e.drivers[name]
		if qp, ok := drv.(domain.QuotaProvider); ok {
			providers = append(providers, namedProvider{name: name, provider: qp})
		}
	}

	results := make([]domain.HarnessQuota, len(providers))
	var wg sync.WaitGroup
	for i, np := range providers {
		wg.Add(1)
		go func(idx int, harness string, qp domain.QuotaProvider) {
			defer wg.Done()
			driverCtx, cancel := context.WithTimeout(ctx, e.cfg.QuotaProbeTimeout)
			defer cancel()

			q, err := qp.FetchQuota(driverCtx)
			now := time.Now().UTC()
			if err != nil {
				errMsg := "quota probe failed"
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(driverCtx.Err(), context.DeadlineExceeded) {
					errMsg = "quota probe timed out"
				}
				results[idx] = domain.HarnessQuota{
					Harness:   harness,
					Status:    domain.QuotaStatusError,
					Pools:     []domain.QuotaPool{},
					FetchedAt: now,
					Error:     errMsg,
				}
				return
			}
			if q.Harness == "" {
				q.Harness = harness
			}
			if q.FetchedAt.IsZero() {
				q.FetchedAt = now
			}
			if q.Pools == nil {
				q.Pools = []domain.QuotaPool{}
			}
			for pi := range q.Pools {
				if q.Pools[pi].Windows == nil {
					q.Pools[pi].Windows = []domain.QuotaWindow{}
				}
			}
			results[idx] = q
		}(i, np.name, np.provider)
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return domain.NodeQuotas{}, err
	}
	return domain.NodeQuotas{
		FetchedAt: time.Now().UTC(),
		Harnesses: results,
	}, nil
}

func (e *Engine) invalidateQuotaCache() {
	e.quotaCache.mu.Lock()
	e.quotaCache.generation++
	e.quotaCache.cached = nil
	e.quotaCache.expiresAt = time.Time{}
	e.quotaCache.inflight = nil
	e.quotaCache.mu.Unlock()
}

func (e *Engine) driverSupportsQuotas(harness string) bool {
	drv, ok := e.drivers[harness]
	if !ok {
		return false
	}
	_, supports := drv.(domain.QuotaProvider)
	return supports
}

func hasQuotaError(q domain.NodeQuotas) bool {
	for _, h := range q.Harnesses {
		if h.Status == domain.QuotaStatusError {
			return true
		}
	}
	return false
}
