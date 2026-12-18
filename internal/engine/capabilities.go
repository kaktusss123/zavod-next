package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.NodeCapabilitiesService = (*Engine)(nil)

type capabilitiesSub struct {
	engine *Engine
	id     uint64
	ch     chan []domain.Capabilities
	closed bool
}

func (s *capabilitiesSub) Events() <-chan []domain.Capabilities {
	return s.ch
}

func (s *capabilitiesSub) Close() {
	s.engine.capsMu.Lock()
	defer s.engine.capsMu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	delete(s.engine.capsSubs, s.id)
	if len(s.engine.capsSubs) == 0 {
		s.engine.lastBroadcastCaps = nil
	}
	close(s.ch)
}

func (e *Engine) wireCapabilitiesObservers() {
	e.capsMu.Lock()
	if e.capsClosed || e.capsObserversWired {
		e.capsMu.Unlock()
		return
	}
	e.capsObserversWired = true
	e.capsMu.Unlock()

	for _, drv := range e.drivers {
		if live, ok := drv.(domain.LiveCapabilitiesDriver); ok {
			live.SetCapabilitiesObserver(e.onDriverCapabilitiesChanged)
		}
	}
}

func (e *Engine) closeCapabilities() {
	e.capsMu.Lock()
	e.capsClosed = true
	e.capsBroadcastPending = false
	for id, sub := range e.capsSubs {
		if !sub.closed {
			sub.closed = true
			close(sub.ch)
		}
		delete(e.capsSubs, id)
	}
	e.capsMu.Unlock()

	for _, drv := range e.drivers {
		if live, ok := drv.(domain.LiveCapabilitiesDriver); ok {
			live.Close()
		}
	}
}

// SubscribeCapabilities registers a live listener receiving full []domain.Capabilities
// snapshots whenever any local driver's visible capabilities change.
func (e *Engine) SubscribeCapabilities(ctx context.Context) (domain.CapabilitiesSubscription, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.wireCapabilitiesObservers()

	e.capsMu.Lock()
	defer e.capsMu.Unlock()
	if e.capsClosed {
		return nil, domain.ErrConflict
	}
	e.nextCapsSubID++
	sub := &capabilitiesSub{
		engine: e,
		id:     e.nextCapsSubID,
		ch:     make(chan []domain.Capabilities, 1),
	}
	e.capsSubs[sub.id] = sub
	return sub, nil
}

// RefreshNodeInfo probes all registered local drivers live (bypassing cache TTL),
// broadcasts if visible capabilities changed, and returns the fresh NodeInfo.
func (e *Engine) RefreshNodeInfo(ctx context.Context) (domain.NodeInfo, error) {
	info, err := e.nodeInfo(ctx, true)
	if err != nil {
		return domain.NodeInfo{}, err
	}
	e.publishCapabilitiesSnapshot(info.Capabilities)
	return info, nil
}

func (e *Engine) nodeInfo(ctx context.Context, refresh bool) (domain.NodeInfo, error) {
	info, err := e.NodeIdentity(ctx)
	if err != nil {
		return domain.NodeInfo{}, err
	}
	caps, err := e.collectCapabilities(ctx, refresh)
	if err != nil {
		return domain.NodeInfo{}, err
	}
	info.Capabilities = caps
	return info, nil
}

func (e *Engine) collectCapabilities(ctx context.Context, refresh bool) ([]domain.Capabilities, error) {
	names := make([]string, 0, len(e.drivers))
	for name := range e.drivers {
		names = append(names, name)
	}
	sort.Strings(names)

	caps := make([]domain.Capabilities, len(names))
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		drv := e.drivers[name]
		wg.Add(1)
		go func(idx int, harness string, d domain.HarnessDriver) {
			defer wg.Done()
			var (
				c    domain.Capabilities
				cErr error
			)
			if refresh {
				if live, ok := d.(domain.LiveCapabilitiesDriver); ok {
					c, cErr = live.RefreshCapabilities(ctx)
				} else {
					c, cErr = d.Capabilities(ctx)
				}
			} else {
				c, cErr = d.Capabilities(ctx)
			}
			if cErr != nil {
				errs[idx] = fmt.Errorf("driver %s capabilities: %w", harness, cErr)
				return
			}
			if c.Harness == "" {
				c.Harness = harness
			}
			caps[idx] = c
		}(i, name, drv)
	}
	wg.Wait()
	for _, cErr := range errs {
		if cErr != nil {
			return nil, cErr
		}
	}
	return caps, nil
}

func (e *Engine) onDriverCapabilitiesChanged() {
	e.capsMu.Lock()
	if e.capsClosed || len(e.capsSubs) == 0 {
		if len(e.capsSubs) == 0 {
			e.lastBroadcastCaps = nil
		}
		e.capsMu.Unlock()
		return
	}
	if e.capsBroadcastRunning {
		e.capsBroadcastPending = true
		e.capsMu.Unlock()
		return
	}
	e.capsBroadcastRunning = true
	e.capsMu.Unlock()

	if !e.admitWorker() {
		e.capsMu.Lock()
		e.capsBroadcastRunning = false
		e.capsMu.Unlock()
		return
	}

	go func() {
		defer e.wg.Done()
		for {
			caps, err := e.collectCapabilities(e.baseCtx, false)
			if err == nil {
				e.publishCapabilitiesSnapshot(caps)
			}
			e.capsMu.Lock()
			if e.capsBroadcastPending && !e.capsClosed && len(e.capsSubs) > 0 {
				e.capsBroadcastPending = false
				e.capsMu.Unlock()
				continue
			}
			e.capsBroadcastRunning = false
			e.capsMu.Unlock()
			return
		}
	}()
}

func (e *Engine) publishCapabilitiesSnapshot(caps []domain.Capabilities) {
	e.capsMu.Lock()
	defer e.capsMu.Unlock()
	if e.capsClosed {
		return
	}
	if len(e.capsSubs) == 0 {
		e.lastBroadcastCaps = nil
		return
	}
	if e.lastBroadcastCaps != nil && capabilitiesSliceEqual(e.lastBroadcastCaps, caps) {
		return
	}
	e.lastBroadcastCaps = cloneCapabilitiesSlice(caps)
	for _, sub := range e.capsSubs {
		if sub.closed {
			continue
		}
		select {
		case <-sub.ch:
		default:
		}
		select {
		case sub.ch <- cloneCapabilitiesSlice(caps):
		default:
		}
	}
}

func cloneCapabilitiesSlice(caps []domain.Capabilities) []domain.Capabilities {
	if caps == nil {
		return []domain.Capabilities{}
	}
	out := make([]domain.Capabilities, len(caps))
	for i, c := range caps {
		models := make([]domain.ModelInfo, len(c.Models))
		for j, m := range c.Models {
			models[j] = domain.ModelInfo{
				ID:                 m.ID,
				DisplayName:        m.DisplayName,
				Provider:           m.Provider,
				ThinkingLevels:     slices.Clone(m.ThinkingLevels),
				ServiceTiers:       slices.Clone(m.ServiceTiers),
				DefaultServiceTier: m.DefaultServiceTier,
				IsDefault:          m.IsDefault,
			}
		}
		c.Models = models
		c.PermissionModes = slices.Clone(c.PermissionModes)
		c.PermissionModeKinds = maps.Clone(c.PermissionModeKinds)
		out[i] = c
	}
	return out
}

func capabilitiesSliceEqual(a, b []domain.Capabilities) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Availability != b[i].Availability ||
			a[i].Harness != b[i].Harness ||
			a[i].SupportsSteer != b[i].SupportsSteer ||
			a[i].SupportsThinking != b[i].SupportsThinking ||
			a[i].SupportsNativeResume != b[i].SupportsNativeResume ||
			a[i].SupportsSubagents != b[i].SupportsSubagents ||
			a[i].DialogAnswerMode != b[i].DialogAnswerMode ||
			a[i].DefaultModelID != b[i].DefaultModelID ||
			a[i].DefaultThinkingLevel != b[i].DefaultThinkingLevel ||
			a[i].DefaultServiceTier != b[i].DefaultServiceTier ||
			a[i].DefaultPermissionMode != b[i].DefaultPermissionMode ||
			!slices.Equal(a[i].PermissionModes, b[i].PermissionModes) ||
			!maps.Equal(a[i].PermissionModeKinds, b[i].PermissionModeKinds) ||
			len(a[i].Models) != len(b[i].Models) {
			return false
		}
		for j := range a[i].Models {
			am, bm := a[i].Models[j], b[i].Models[j]
			if am.ID != bm.ID ||
				am.DisplayName != bm.DisplayName ||
				am.Provider != bm.Provider ||
				am.IsDefault != bm.IsDefault ||
				am.DefaultServiceTier != bm.DefaultServiceTier ||
				!slices.Equal(am.ThinkingLevels, bm.ThinkingLevels) ||
				!slices.Equal(am.ServiceTiers, bm.ServiceTiers) {
				return false
			}
		}
	}
	return true
}
