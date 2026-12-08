package engine

import (
	"context"
	"errors"
	"sort"
	"sync"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var errHistoryResync = errors.New("session history resync required")

var (
	_ domain.ShellSubscription    = (*shellSubscription)(nil)
	_ domain.SessionSubscription  = (*sessionSubscription)(nil)
	_ domain.SessionDeliveryGuard = (*sessionSubscription)(nil)
)

// EventBroker fans out post-commit StreamEvents and ShellDeltas to independent bounded subscribers.
type EventBroker struct {
	mu           sync.Mutex
	nextID       uint64
	shellBuf     int
	sessionBuf   int
	shellSubs    map[uint64]*shellSubscription
	sessionSubs  map[string]map[uint64]*sessionSubscription
	brokerClosed bool
}

// NewEventBroker creates an EventBroker with bounded per-subscriber buffers.
func NewEventBroker(shellBuf, sessionBuf int) *EventBroker {
	if shellBuf <= 0 {
		shellBuf = defaultShellSubBuffer
	}
	if sessionBuf <= 0 {
		sessionBuf = defaultSessionSubBuffer
	}
	return &EventBroker{
		shellBuf:    shellBuf,
		sessionBuf:  sessionBuf,
		shellSubs:   make(map[uint64]*shellSubscription),
		sessionSubs: make(map[string]map[uint64]*sessionSubscription),
	}
}

type shellSubscription struct {
	id             uint64
	broker         *EventBroker
	snap           domain.ShellSnapshot
	events         chan domain.ShellDelta
	ready          bool
	closed         bool
	resyncRequired bool
	lastSeq        int64
	pending        []domain.ShellDelta
}

func (s *shellSubscription) Snapshot() domain.ShellSnapshot {
	return s.snap
}

func (s *shellSubscription) Events() <-chan domain.ShellDelta {
	return s.events
}

func (s *shellSubscription) NeedsResync() bool {
	s.broker.mu.Lock()
	defer s.broker.mu.Unlock()
	return s.resyncRequired && !s.broker.brokerClosed
}

func (s *shellSubscription) Close() {
	s.broker.removeShellSub(s.id)
}

type sessionSubscription struct {
	id                uint64
	sessionID         string
	broker            *EventBroker
	initial           domain.SessionSyncInit
	events            chan domain.StreamEvent
	resync            chan domain.ResyncReason
	invalidated       chan struct{}
	invalidatedClosed bool
	ready             bool
	closed            bool
	invalidatedReason domain.ResyncReason
	lastSeq           int64
	pending           []domain.StreamEvent

	cancelHistory context.CancelCauseFunc
	err           error
}

func (s *sessionSubscription) Initial() domain.SessionSyncInit {
	return s.initial
}

func (s *sessionSubscription) Events() <-chan domain.StreamEvent {
	return s.events
}

func (s *sessionSubscription) Resync() <-chan domain.ResyncReason {
	return s.resync
}

func (s *sessionSubscription) Invalidated() <-chan struct{} {
	return s.invalidated
}

func (s *sessionSubscription) resyncReason() domain.ResyncReason {
	s.broker.mu.Lock()
	defer s.broker.mu.Unlock()
	return s.invalidatedReason
}

func (s *sessionSubscription) markInvalidatedLocked() {
	if s.invalidatedClosed || s.invalidated == nil {
		return
	}
	s.invalidatedClosed = true
	close(s.invalidated)
}

func (s *sessionSubscription) Err() error {
	s.broker.mu.Lock()
	defer s.broker.mu.Unlock()
	return s.err
}

func (s *sessionSubscription) Close() {
	s.broker.removeSessionSub(s.sessionID, s.id)
}

func (b *EventBroker) prepareShellSub() *shellSubscription {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.nextID++
	sub := &shellSubscription{
		id:     b.nextID,
		broker: b,
		events: make(chan domain.ShellDelta, b.shellBuf),
	}
	if b.brokerClosed {
		sub.closed = true
		close(sub.events)
		return sub
	}
	b.shellSubs[sub.id] = sub
	return sub
}

func (b *EventBroker) activateShellSub(sub *shellSubscription, snap domain.ShellSnapshot) {
	b.mu.Lock()
	defer b.mu.Unlock()

	sub.snap = snap
	sub.lastSeq = snap.Seq
	if sub.closed {
		sub.pending = nil
		return
	}
	sub.ready = true

	pending := sub.pending
	sub.pending = nil
	sort.SliceStable(pending, func(i, j int) bool {
		return pending[i].Seq < pending[j].Seq
	})
	for _, delta := range pending {
		if delta.Seq > 0 && delta.Seq <= sub.lastSeq {
			continue
		}
		select {
		case sub.events <- delta:
			if delta.Seq > sub.lastSeq {
				sub.lastSeq = delta.Seq
			}
		default:
			b.resyncShellSubLocked(sub)
			return
		}
	}
}

func (b *EventBroker) removeShellSub(id uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if sub, ok := b.shellSubs[id]; ok {
		b.closeShellSubLocked(sub)
	}
}

func (b *EventBroker) closeShellSubLocked(sub *shellSubscription) {
	if sub.closed {
		return
	}
	sub.closed = true
	sub.pending = nil
	delete(b.shellSubs, sub.id)
	close(sub.events)
}

func (b *EventBroker) resyncShellSubLocked(sub *shellSubscription) {
	if sub.closed {
		return
	}
	sub.resyncRequired = true
	b.closeShellSubLocked(sub)
}

func (b *EventBroker) prepareSessionSub(sessionID string, cancelHistory context.CancelCauseFunc) *sessionSubscription {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.nextID++
	sub := &sessionSubscription{
		id:          b.nextID,
		sessionID:   sessionID,
		broker:      b,
		events:      make(chan domain.StreamEvent, b.sessionBuf),
		resync:      make(chan domain.ResyncReason, 1),
		invalidated: make(chan struct{}),

		cancelHistory: cancelHistory,
	}
	if b.brokerClosed {
		sub.closed = true
		sub.markInvalidatedLocked()
		close(sub.events)
		close(sub.resync)
		return sub
	}
	subs := b.sessionSubs[sessionID]
	if subs == nil {
		subs = make(map[uint64]*sessionSubscription)
		b.sessionSubs[sessionID] = subs
	}
	subs[sub.id] = sub
	return sub
}

func (b *EventBroker) activateSessionSub(sub *sessionSubscription, lastSeq int64, init domain.SessionSyncInit) {
	b.mu.Lock()
	defer b.mu.Unlock()

	sub.cancelHistory = nil
	sub.initial = init
	sub.lastSeq = lastSeq
	if sub.closed {
		sub.pending = nil
		return
	}
	sub.ready = true

	if sub.invalidatedReason != "" {
		reason := sub.invalidatedReason
		sub.initial = domain.SessionSyncInit{
			NodeID:       init.NodeID,
			NodeEpoch:    init.NodeEpoch,
			ResyncReason: reason,
		}
		b.triggerResyncLocked(sub, reason)
		return
	}
	pending := sub.pending
	sub.pending = nil
	sort.SliceStable(pending, func(i, j int) bool {
		return pending[i].Seq < pending[j].Seq
	})
	for _, ev := range pending {
		if ev.Seq > 0 && ev.Seq <= sub.lastSeq {
			continue
		}
		select {
		case sub.events <- ev:
			if ev.Seq > sub.lastSeq {
				sub.lastSeq = ev.Seq
			}
		default:
			b.triggerResyncLocked(sub, domain.ResyncReasonBackpressure)
			return
		}
	}
}

func (b *EventBroker) newImmediateResyncSub(sessionID string, init domain.SessionSyncInit) *sessionSubscription {
	sub := &sessionSubscription{
		sessionID:         sessionID,
		broker:            b,
		initial:           init,
		events:            make(chan domain.StreamEvent),
		resync:            make(chan domain.ResyncReason, 1),
		invalidated:       make(chan struct{}),
		invalidatedClosed: true,
		closed:            true,
	}
	close(sub.invalidated)
	close(sub.events)
	close(sub.resync)
	return sub
}

func (b *EventBroker) removeSessionSub(sessionID string, id uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()

	subs := b.sessionSubs[sessionID]
	if subs == nil {
		return
	}
	if sub, ok := subs[id]; ok {
		b.closeSessionSubLocked(sub)
	}
}

func (b *EventBroker) closeSessionSubLocked(sub *sessionSubscription) {
	if sub.closed {
		return
	}
	sub.closed = true
	sub.pending = nil
	sub.cancelHistory = nil
	sub.markInvalidatedLocked()
	if subs := b.sessionSubs[sub.sessionID]; subs != nil {
		delete(subs, sub.id)
		if len(subs) == 0 {
			delete(b.sessionSubs, sub.sessionID)
		}
	}
	close(sub.events)
	close(sub.resync)
}

func (b *EventBroker) triggerResyncLocked(sub *sessionSubscription, reason domain.ResyncReason) {
	if sub.closed {
		return
	}
	select {
	case sub.resync <- reason:
	default:
	}
	b.closeSessionSubLocked(sub)
}

func (b *EventBroker) invalidateReadySubLocked(sub *sessionSubscription, reason domain.ResyncReason) {
	if sub.closed {
		return
	}
	select {
	case sub.resync <- reason:
	default:
	}
	sub.markInvalidatedLocked()
	drainSessionEvents(sub.events)
	b.closeSessionSubLocked(sub)
}

func drainSessionEvents(ch chan domain.StreamEvent) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// InvalidateSession forces all active and activating subscribers for sessionID
// to resync with the given reason without affecting other sessions or NodeEpoch.
func (b *EventBroker) InvalidateSession(sessionID string, reason domain.ResyncReason) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.brokerClosed {
		return
	}
	for _, sub := range b.sessionSubs[sessionID] {
		if sub.closed {
			continue
		}
		if !sub.ready {
			sub.invalidatedReason = reason
			sub.pending = nil
			sub.markInvalidatedLocked()
			if sub.cancelHistory != nil {
				sub.cancelHistory(errHistoryResync)
			}
			continue
		}
		b.invalidateReadySubLocked(sub, reason)
	}
}

// HasShellSubscribers reports whether any active or activating shell subscription
// is currently registered.
func (b *EventBroker) HasShellSubscribers() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.shellSubs) > 0
}

// PublishShell broadcasts a committed shell delta without ever blocking on slow subscribers.
func (b *EventBroker) PublishShell(delta domain.ShellDelta) {
	b.mu.Lock()
	defer b.mu.Unlock()

	for _, sub := range b.shellSubs {
		if sub.closed {
			continue
		}
		if !sub.ready {
			if len(sub.pending) >= b.shellBuf {
				b.resyncShellSubLocked(sub)
			} else {
				sub.pending = append(sub.pending, delta)
			}
			continue
		}
		if delta.Seq > 0 && delta.Seq <= sub.lastSeq {
			continue
		}
		select {
		case sub.events <- delta:
			if delta.Seq > sub.lastSeq {
				sub.lastSeq = delta.Seq
			}
		default:
			b.resyncShellSubLocked(sub)
		}
	}
}

// InvalidateShell forces all active and activating shell subscribers to resync
// when a committed shell update cannot be materialized or broadcast.
func (b *EventBroker) InvalidateShell() {
	b.mu.Lock()
	defer b.mu.Unlock()

	for _, sub := range b.shellSubs {
		b.resyncShellSubLocked(sub)
	}
}

// PublishSessionEvent broadcasts a committed session StreamEvent without ever blocking on slow subscribers.
func (b *EventBroker) PublishSessionEvent(ev domain.StreamEvent) {
	if ev.SecretMarkRecorded {
		b.InvalidateSession(ev.SessionID, domain.ResyncReasonSeqGap)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	subs := b.sessionSubs[ev.SessionID]
	for _, sub := range subs {
		if sub.closed {
			continue
		}
		if !sub.ready {
			if sub.invalidatedReason != "" {
				continue
			}
			if len(sub.pending) >= b.sessionBuf {
				sub.invalidatedReason = domain.ResyncReasonBackpressure
				sub.pending = nil
				sub.markInvalidatedLocked()
				if sub.cancelHistory != nil {
					sub.cancelHistory(errHistoryResync)
				}
			} else {
				sub.pending = append(sub.pending, ev)
			}
			continue
		}
		if ev.Seq > 0 && ev.Seq <= sub.lastSeq {
			continue
		}
		select {
		case sub.events <- ev:
			if ev.Seq > sub.lastSeq {
				sub.lastSeq = ev.Seq
			}
		default:
			b.triggerResyncLocked(sub, domain.ResyncReasonBackpressure)
		}
	}
}

// CloseSessionSubscribers closes all active session subscriptions for a deleted session.
func (b *EventBroker) CloseSessionSubscribers(sessionID string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	subs := b.sessionSubs[sessionID]
	for _, sub := range subs {
		sub.err = domain.ErrNotFound
		if sub.cancelHistory != nil {
			sub.cancelHistory(sub.err)
		}
		b.closeSessionSubLocked(sub)
	}
}

// CloseAll closes all shell and session subscriptions during engine shutdown.
func (b *EventBroker) CloseAll() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.brokerClosed = true
	for _, sub := range b.shellSubs {
		b.closeShellSubLocked(sub)
	}
	for _, subs := range b.sessionSubs {
		for _, sub := range subs {
			if sub.cancelHistory != nil {
				sub.cancelHistory(context.Canceled)
			}
			b.closeSessionSubLocked(sub)
		}
	}
}
