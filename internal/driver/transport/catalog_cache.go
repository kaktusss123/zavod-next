package transport

import (
	"context"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	defaultCatalogTTL             = 5 * time.Minute
	defaultCatalogFailureCooldown = 15 * time.Second
	defaultCatalogProbeTimeout    = 15 * time.Second
)

// LiveUpdateAction controls how UpdateIfGeneration applies an observation from
// an active driver session to the cached catalog.
type LiveUpdateAction uint8

const (
	// LiveUpdateNoop leaves the cache untouched.
	LiveUpdateNoop LiveUpdateAction = iota
	// LiveUpdateReplace replaces current and lastGood with the observed catalog.
	LiveUpdateReplace
	// LiveUpdateClearCooldown discards a degraded entry so the next read probes fresh.
	LiveUpdateClearCooldown
)

// CatalogCacheConfig configures a shared flake-resistant SWR catalog cache.
type CatalogCacheConfig[T any] struct {
	TTL                time.Duration
	FailureCooldown    time.Duration
	MaxRecoveryBackoff time.Duration
	ProbeTimeout       time.Duration
	EnableRecovery     bool

	Probe         func(ctx context.Context) (T, error)
	Clone         func(T) T
	Equal         func(a, b T) bool
	Empty         func(availability string) T
	ClassifyError func(error) string
}

type inflightCatalogProbe[T any] struct {
	done           chan struct{}
	result         T
	callerCanceled bool
	staleGen       bool
}

// CatalogCache caches harness capability catalogs with singleflight probe
// deduplication, stale-while-revalidate reads, a 2-failure transient flake
// filter, bounded recovery backoff, and change notifications.
type CatalogCache[T any] struct {
	cfg CatalogCacheConfig[T]

	mu                  sync.Mutex
	closed              bool
	bgCtx               context.Context
	bgCancel            context.CancelFunc
	wg                  sync.WaitGroup
	generation          uint64
	hasValue            bool
	current             T
	hasLastGood         bool
	lastGood            T
	expires             time.Time
	consecutiveFailures int
	inflight            *inflightCatalogProbe[T]
	recoveryTimer       *time.Timer
	recoveryBackoff     time.Duration
	recoveryEnabled     bool
	onChange            func()
}

// NewCatalogCache constructs a CatalogCache with sensible defaults.
func NewCatalogCache[T any](cfg CatalogCacheConfig[T]) *CatalogCache[T] {
	if cfg.TTL <= 0 {
		cfg.TTL = defaultCatalogTTL
	}
	if cfg.FailureCooldown <= 0 {
		cfg.FailureCooldown = defaultCatalogFailureCooldown
	}
	if cfg.MaxRecoveryBackoff <= 0 {
		cfg.MaxRecoveryBackoff = cfg.FailureCooldown * 4
	}
	if cfg.MaxRecoveryBackoff < cfg.FailureCooldown {
		cfg.MaxRecoveryBackoff = cfg.FailureCooldown
	}
	if cfg.ProbeTimeout <= 0 {
		cfg.ProbeTimeout = defaultCatalogProbeTimeout
	}
	if cfg.ClassifyError == nil {
		cfg.ClassifyError = ProbeFailure
	}
	if cfg.Clone == nil {
		cfg.Clone = func(v T) T { return v }
	}
	if cfg.Equal == nil {
		cfg.Equal = func(_, _ T) bool { return false }
	}
	if cfg.Empty == nil {
		cfg.Empty = func(string) T {
			var zero T
			return zero
		}
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &CatalogCache[T]{
		cfg:             cfg,
		bgCtx:           bgCtx,
		bgCancel:        bgCancel,
		recoveryEnabled: cfg.EnableRecovery,
	}
}

// SetOnChange registers a callback fired whenever visible cached capabilities
// change. Attaching a non-nil observer also enables background recovery timers
// until detached or Close is called.
func (c *CatalogCache[T]) SetOnChange(fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.onChange = fn
	c.recoveryEnabled = c.cfg.EnableRecovery || fn != nil
	if !c.recoveryEnabled {
		c.stopRecoveryTimerLocked()
		return
	}
	if c.inflight == nil {
		c.rearmRecoveryLocked()
	}
}

// Generation returns the current cache invalidation generation.
func (c *CatalogCache[T]) Generation() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}

// Invalidate immediately clears cached capabilities and lastGood state,
// cancels any pending recovery timer, and notifies observers if visible
// capabilities changed.
func (c *CatalogCache[T]) Invalidate() {
	c.mu.Lock()
	hadValue := c.hasValue
	prev := c.current
	var zero T
	c.generation++
	c.hasValue = false
	c.hasLastGood = false
	c.current = zero
	c.lastGood = zero
	c.expires = time.Time{}
	c.consecutiveFailures = 0
	c.recoveryBackoff = 0
	c.inflight = nil
	c.stopRecoveryTimerLocked()
	var notify func()
	if hadValue && !c.cfg.Equal(prev, zero) {
		notify = c.onChange
	}
	c.mu.Unlock()

	if notify != nil {
		notify()
	}
}

// Close stops any pending recovery timer, cancels in-flight background probes,
// and waits for background cache goroutines to exit.
func (c *CatalogCache[T]) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.generation++
	c.stopRecoveryTimerLocked()
	c.onChange = nil
	c.recoveryEnabled = false
	cancel := c.bgCancel
	c.mu.Unlock()

	cancel()
	c.wg.Wait()
}

// Get returns cached capabilities using stale-while-revalidate semantics:
//   - Cold start (!hasValue): runs or joins a singleflight probe.
//   - Fresh (hasValue && now < expires): returns immediately.
//   - Stale (hasValue && now >= expires): returns immediately and starts at most
//     one detached background probe bounded by ProbeTimeout.
func (c *CatalogCache[T]) Get(ctx context.Context) T {
	for {
		c.mu.Lock()
		now := time.Now()
		if c.hasValue {
			cur := c.cfg.Clone(c.current)
			if now.Before(c.expires) {
				c.mu.Unlock()
				return cur
			}
			if !c.closed && c.inflight == nil && ctx.Err() == nil {
				c.startBackgroundProbeLocked()
			}
			c.mu.Unlock()
			return cur
		}
		if ctx.Err() != nil {
			c.mu.Unlock()
			return c.cfg.Empty(domain.HarnessUnavailable)
		}
		if call := c.inflight; call != nil {
			c.mu.Unlock()
			select {
			case <-call.done:
				if (call.callerCanceled || call.staleGen) && ctx.Err() == nil {
					continue
				}
				return c.cfg.Clone(call.result)
			case <-ctx.Done():
				c.mu.Lock()
				if c.hasValue {
					cur := c.cfg.Clone(c.current)
					c.mu.Unlock()
					return cur
				}
				c.mu.Unlock()
				return c.cfg.Empty(domain.HarnessUnavailable)
			}
		}
		if c.closed {
			c.mu.Unlock()
			return c.cfg.Empty(domain.HarnessUnavailable)
		}
		call := &inflightCatalogProbe[T]{done: make(chan struct{})}
		fetchGen := c.generation
		c.inflight = call
		bgCtx := c.bgCtx
		c.mu.Unlock()

		return c.runForegroundProbe(ctx, bgCtx, call, fetchGen)
	}
}

// Refresh bypasses TTL, runs or joins a singleflight probe, waits for
// completion (up to ctx / ProbeTimeout), updates the cache, and returns the
// fresh snapshot.
func (c *CatalogCache[T]) Refresh(ctx context.Context) T {
	for {
		if ctx.Err() != nil {
			c.mu.Lock()
			if c.hasValue {
				cur := c.cfg.Clone(c.current)
				c.mu.Unlock()
				return cur
			}
			c.mu.Unlock()
			return c.cfg.Empty(domain.HarnessUnavailable)
		}

		c.mu.Lock()
		if call := c.inflight; call != nil {
			c.mu.Unlock()
			select {
			case <-call.done:
				if (call.callerCanceled || call.staleGen) && ctx.Err() == nil {
					continue
				}
				return c.cfg.Clone(call.result)
			case <-ctx.Done():
				c.mu.Lock()
				if c.hasValue {
					cur := c.cfg.Clone(c.current)
					c.mu.Unlock()
					return cur
				}
				c.mu.Unlock()
				return c.cfg.Empty(domain.HarnessUnavailable)
			}
		}
		if c.closed {
			if c.hasValue {
				cur := c.cfg.Clone(c.current)
				c.mu.Unlock()
				return cur
			}
			c.mu.Unlock()
			return c.cfg.Empty(domain.HarnessUnavailable)
		}
		call := &inflightCatalogProbe[T]{done: make(chan struct{})}
		fetchGen := c.generation
		c.inflight = call
		c.stopRecoveryTimerLocked()
		bgCtx := c.bgCtx
		c.mu.Unlock()

		return c.runForegroundProbe(ctx, bgCtx, call, fetchGen)
	}
}

// UpdateIfGeneration applies a live session observation if the cache is still
// on gen. It emits onChange outside the lock if visible capabilities changed.
func (c *CatalogCache[T]) UpdateIfGeneration(
	gen uint64,
	fn func(cur T, hasValue bool, expired bool) (next T, action LiveUpdateAction),
) {
	c.mu.Lock()
	if c.closed || c.generation != gen {
		c.mu.Unlock()
		return
	}
	now := time.Now()
	expired := !c.hasValue || !now.Before(c.expires)
	next, action := fn(c.cfg.Clone(c.current), c.hasValue, expired)

	var notify func()
	switch action {
	case LiveUpdateReplace:
		prevHasValue := c.hasValue
		prev := c.current
		cloned := c.cfg.Clone(next)
		c.generation++
		c.current = cloned
		c.hasValue = true
		c.lastGood = c.cfg.Clone(cloned)
		c.hasLastGood = true
		c.consecutiveFailures = 0
		c.recoveryBackoff = 0
		c.expires = now.Add(c.cfg.TTL)
		c.inflight = nil
		c.stopRecoveryTimerLocked()
		if !prevHasValue || !c.cfg.Equal(prev, cloned) {
			notify = c.onChange
		}
	case LiveUpdateClearCooldown:
		var zero T
		c.generation++
		c.hasValue = false
		c.hasLastGood = false
		c.current = zero
		c.lastGood = zero
		c.expires = time.Time{}
		c.consecutiveFailures = 0
		c.recoveryBackoff = 0
		c.inflight = nil
		c.stopRecoveryTimerLocked()
		if c.recoveryEnabled && !c.closed {
			c.startBackgroundProbeLocked()
		}
	}
	c.mu.Unlock()

	if notify != nil {
		notify()
	}
}

func (c *CatalogCache[T]) runForegroundProbe(
	ctx context.Context,
	bgCtx context.Context,
	call *inflightCatalogProbe[T],
	fetchGen uint64,
) T {
	probeCtx, cancel := context.WithTimeout(ctx, c.cfg.ProbeTimeout)
	stopAfter := context.AfterFunc(bgCtx, cancel)
	fetched, err := c.cfg.Probe(probeCtx)
	stopAfter()
	cancel()

	callerCanceled := err != nil && ctx.Err() != nil

	c.mu.Lock()
	result, notify, staleGen := c.commitProbeLocked(fetchGen, fetched, err, callerCanceled)
	call.result = c.cfg.Clone(result)
	call.callerCanceled = callerCanceled
	call.staleGen = staleGen
	if c.inflight == call {
		c.inflight = nil
	}
	close(call.done)
	c.mu.Unlock()

	if notify != nil {
		notify()
	}
	return c.cfg.Clone(result)
}

func (c *CatalogCache[T]) startBackgroundProbeLocked() {
	if c.closed || c.inflight != nil {
		return
	}
	call := &inflightCatalogProbe[T]{done: make(chan struct{})}
	fetchGen := c.generation
	c.inflight = call
	c.stopRecoveryTimerLocked()
	bgCtx := c.bgCtx
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		probeCtx, cancel := context.WithTimeout(bgCtx, c.cfg.ProbeTimeout)
		fetched, err := c.cfg.Probe(probeCtx)
		cancel()

		canceledByClose := err != nil && bgCtx.Err() != nil

		c.mu.Lock()
		result, notify, staleGen := c.commitProbeLocked(fetchGen, fetched, err, canceledByClose)
		call.result = c.cfg.Clone(result)
		call.callerCanceled = canceledByClose
		call.staleGen = staleGen
		if c.inflight == call {
			c.inflight = nil
		}
		close(call.done)
		c.mu.Unlock()

		if notify != nil {
			notify()
		}
	}()
}

func (c *CatalogCache[T]) commitProbeLocked(
	fetchGen uint64,
	fetched T,
	probeErr error,
	callerCanceled bool,
) (result T, notify func(), staleGen bool) {
	if c.closed || c.generation != fetchGen {
		staleGen = c.generation != fetchGen
		if c.hasValue {
			return c.cfg.Clone(c.current), nil, staleGen
		}
		if probeErr == nil {
			return c.cfg.Clone(fetched), nil, staleGen
		}
		return c.cfg.Empty(c.cfg.ClassifyError(probeErr)), nil, staleGen
	}

	if probeErr != nil && callerCanceled {
		c.rearmRecoveryLocked()
		if c.hasValue {
			return c.cfg.Clone(c.current), nil, false
		}
		return c.cfg.Empty(domain.HarnessUnavailable), nil, false
	}

	now := time.Now()
	prevHasValue := c.hasValue
	prevCurrent := c.current

	if probeErr == nil {
		next := c.cfg.Clone(fetched)
		c.current = next
		c.hasValue = true
		c.lastGood = c.cfg.Clone(next)
		c.hasLastGood = true
		c.consecutiveFailures = 0
		c.recoveryBackoff = 0
		c.expires = now.Add(c.cfg.TTL)
		c.stopRecoveryTimerLocked()
		if !prevHasValue || !c.cfg.Equal(prevCurrent, next) {
			notify = c.onChange
		}
		return c.cfg.Clone(next), notify, false
	}

	avail := c.cfg.ClassifyError(probeErr)
	if avail == domain.HarnessMissing || avail == domain.HarnessAuthRequired {
		var zero T
		c.hasLastGood = false
		c.lastGood = zero
		c.consecutiveFailures = 0
		c.recoveryBackoff = 0
		c.stopRecoveryTimerLocked()
		next := c.cfg.Empty(avail)
		c.current = next
		c.hasValue = true
		c.expires = now.Add(c.cfg.FailureCooldown)
		if !prevHasValue || !c.cfg.Equal(prevCurrent, next) {
			notify = c.onChange
		}
		return c.cfg.Clone(next), notify, false
	}

	// Transient failure (HarnessUnavailable).
	c.consecutiveFailures++
	if c.hasLastGood && c.consecutiveFailures == 1 {
		// 1st transient failure preserves previously verified lastGood briefly
		// and schedules a confirmation probe after the short cooldown.
		c.current = c.cfg.Clone(c.lastGood)
		c.hasValue = true
		c.expires = now.Add(c.cfg.FailureCooldown)
		c.recoveryBackoff = c.cfg.FailureCooldown
		c.scheduleRecoveryLocked(c.cfg.FailureCooldown)
		return c.cfg.Clone(c.current), nil, false
	}

	hadLastGood := c.hasLastGood
	var zero T
	c.hasLastGood = false
	c.lastGood = zero
	next := c.cfg.Empty(domain.HarnessUnavailable)
	c.current = next
	c.hasValue = true
	if hadLastGood || c.recoveryBackoff <= 0 {
		c.recoveryBackoff = c.cfg.FailureCooldown
	} else {
		c.recoveryBackoff = min(c.recoveryBackoff*2, c.cfg.MaxRecoveryBackoff)
	}
	c.expires = now.Add(c.recoveryBackoff)
	c.scheduleRecoveryLocked(c.recoveryBackoff)
	if !prevHasValue || !c.cfg.Equal(prevCurrent, next) {
		notify = c.onChange
	}
	return c.cfg.Clone(next), notify, false
}

func (c *CatalogCache[T]) needsRecoveryLocked() bool {
	return c.consecutiveFailures > 0
}

func (c *CatalogCache[T]) rearmRecoveryLocked() {
	if c.closed || !c.recoveryEnabled || !c.needsRecoveryLocked() || c.recoveryTimer != nil {
		return
	}
	delay := time.Until(c.expires)
	if delay <= 0 {
		delay = c.recoveryBackoff
		if delay <= 0 {
			delay = c.cfg.FailureCooldown
		}
	}
	c.scheduleRecoveryLocked(delay)
}

func (c *CatalogCache[T]) scheduleRecoveryLocked(delay time.Duration) {
	c.stopRecoveryTimerLocked()
	if c.closed || !c.recoveryEnabled {
		return
	}
	if delay <= 0 {
		delay = c.cfg.FailureCooldown
	}
	gen := c.generation
	c.recoveryTimer = time.AfterFunc(delay, func() {
		c.mu.Lock()
		if c.closed || c.generation != gen || !c.recoveryEnabled || c.inflight != nil {
			c.mu.Unlock()
			return
		}
		c.recoveryTimer = nil
		c.startBackgroundProbeLocked()
		c.mu.Unlock()
	})
}

func (c *CatalogCache[T]) stopRecoveryTimerLocked() {
	if c.recoveryTimer != nil {
		c.recoveryTimer.Stop()
		c.recoveryTimer = nil
	}
}
