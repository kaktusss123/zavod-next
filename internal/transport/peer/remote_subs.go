package peer

import (
	"sync"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// HubEventType classifies node lifecycle and shell fan-out events published by Hub to browser WS clients.
type HubEventType string

const (
	HubEventPeerOnline    HubEventType = "peer.online"
	HubEventPeerOffline   HubEventType = "peer.offline"
	HubEventShellSnapshot HubEventType = "shell.snapshot"
	HubEventShellDelta    HubEventType = "shell.delta"
)

// HubEvent is broadcast in-memory to subscribed browser WebSocket clients.
type HubEvent struct {
	Type          HubEventType
	NodeID        string
	NodeEpoch     string
	ShellSnapshot *domain.ShellSnapshot
	ShellDelta    *domain.ShellDelta
}

// HubEventListener receives asynchronous peer lifecycle and shell events.
type HubEventListener func(HubEvent)

type sessionInitResult struct {
	init domain.SessionSyncInit
	err  error
}

// remoteSessionSub implements domain.SessionSubscription backed by a peer WebSocket tunnel.
type remoteSessionSub struct {
	id      string
	nodeID  string
	pc      *peerConn
	initial domain.SessionSyncInit
	initCh  chan sessionInitResult
	events  chan domain.StreamEvent
	resync  chan domain.ResyncReason

	mu        sync.Mutex
	initDone  bool
	closed    bool
	closeOnce sync.Once
}

var _ domain.SessionSubscription = (*remoteSessionSub)(nil)

func newRemoteSessionSub(id, nodeID string, pc *peerConn, bufSize int) *remoteSessionSub {
	if bufSize <= 0 {
		bufSize = 128
	}
	return &remoteSessionSub{
		id:     id,
		nodeID: nodeID,
		pc:     pc,
		initCh: make(chan sessionInitResult, 1),
		events: make(chan domain.StreamEvent, bufSize),
		resync: make(chan domain.ResyncReason, 1),
	}
}

func (s *remoteSessionSub) Initial() domain.SessionSyncInit {
	return s.initial
}

func (s *remoteSessionSub) Events() <-chan domain.StreamEvent {
	return s.events
}

func (s *remoteSessionSub) Resync() <-chan domain.ResyncReason {
	return s.resync
}

func (s *remoteSessionSub) Close() {
	s.pc.removeSessionSub(s.id, true)
	s.closeLocal(domain.ErrNodeOffline)
}

func (s *remoteSessionSub) deliverInit(init domain.SessionSyncInit, err error) bool {
	s.mu.Lock()
	if s.initDone || s.closed {
		s.mu.Unlock()
		return false
	}
	s.initDone = true
	if err == nil {
		s.initial = init
	}
	s.mu.Unlock()

	select {
	case s.initCh <- sessionInitResult{init: init, err: err}:
	default:
	}
	return true
}

func (s *remoteSessionSub) deliverEvents(events []domain.StreamEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	for _, ev := range events {
		select {
		case s.events <- ev:
		default:
			select {
			case s.resync <- domain.ResyncReasonBackpressure:
			default:
			}
			s.closeChannelsLocked()
			return
		}
	}
}

func (s *remoteSessionSub) deliverResync(reason domain.ResyncReason) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.resync <- reason:
	default:
	}
	s.closeChannelsLocked()
}

func (s *remoteSessionSub) closeLocal(initErr error) {
	s.mu.Lock()
	if !s.initDone {
		s.initDone = true
		if initErr == nil {
			initErr = domain.ErrNodeOffline
		}
		select {
		case s.initCh <- sessionInitResult{err: initErr}:
		default:
		}
	}
	s.closeChannelsLocked()
	s.mu.Unlock()
}

func (s *remoteSessionSub) closeChannelsLocked() {
	if s.closed {
		return
	}
	s.closed = true
	s.closeOnce.Do(func() {
		close(s.events)
		close(s.resync)
	})
}
