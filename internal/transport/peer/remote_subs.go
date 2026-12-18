package peer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// HubEventType classifies node lifecycle and shell fan-out events published by Hub to browser WS clients.
type HubEventType string

const (
	HubEventPeerOnline        HubEventType = "peer.online"
	HubEventPeerOffline       HubEventType = "peer.offline"
	HubEventShellSnapshot     HubEventType = "shell.snapshot"
	HubEventShellDelta        HubEventType = "shell.delta"
	HubEventNodeUpdate        HubEventType = "node.update"
	HubEventNodeProjectClones HubEventType = "node.project_clones"
	HubEventNodeCapabilities  HubEventType = "node.capabilities"
	HubEventSessionTitleState HubEventType = "session.title_state"
)

// HubEvent is broadcast in-memory to subscribed browser WebSocket clients.
type HubEvent struct {
	Type          HubEventType
	NodeID        string
	NodeEpoch     string
	ShellSnapshot *domain.ShellSnapshot
	ShellDelta    *domain.ShellDelta
	UpdateStatus  *domain.NodeUpdateStatus
	ProjectClones []domain.ProjectCloneJob
	Capabilities  []domain.Capabilities
	TitleState    *domain.SessionTitleState

	// Effective deletions from the confirmed tunnel's ordered shell stream.
	RemovedSessionIDs map[string]struct{}
}

// HubEventListener receives asynchronous peer lifecycle and shell events.
type HubEventListener func(HubEvent)

type sessionInitResult struct {
	init domain.SessionSyncInit
	err  error
}

var errHistoryResync = errors.New("session history resync required")

// remoteSessionSub implements domain.SessionSubscription backed by a peer WebSocket tunnel.
type remoteSessionSub struct {
	id          string
	nodeID      string
	pc          *peerConn
	initial     domain.SessionSyncInit
	initCh      chan sessionInitResult
	historyCh   chan json.RawMessage
	events      chan domain.StreamEvent
	resync      chan domain.ResyncReason
	invalidated chan struct{}

	cancelHistory context.CancelCauseFunc

	mu                sync.Mutex
	err               error
	initDone          bool
	initPartKind      FrameType
	initParts         []byte
	invalidatedClosed bool
	closed            bool
	closeOnce         sync.Once
}

var (
	_ domain.SessionSubscription  = (*remoteSessionSub)(nil)
	_ domain.SessionDeliveryGuard = (*remoteSessionSub)(nil)
)

func newRemoteSessionSub(id, nodeID string, pc *peerConn, bufSize int) *remoteSessionSub {
	if bufSize <= 0 {
		bufSize = 128
	}
	return &remoteSessionSub{
		id:          id,
		nodeID:      nodeID,
		pc:          pc,
		initCh:      make(chan sessionInitResult, 1),
		events:      make(chan domain.StreamEvent, bufSize),
		resync:      make(chan domain.ResyncReason, 1),
		invalidated: make(chan struct{}),
	}
}

func (s *remoteSessionSub) Initial() domain.SessionSyncInit {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.initial
}

func (s *remoteSessionSub) Events() <-chan domain.StreamEvent {
	return s.events
}

func (s *remoteSessionSub) Resync() <-chan domain.ResyncReason {
	return s.resync
}

func (s *remoteSessionSub) Invalidated() <-chan struct{} {
	return s.invalidated
}

func (s *remoteSessionSub) clearCancelHistory() {
	s.mu.Lock()
	s.cancelHistory = nil
	s.mu.Unlock()
}

func (s *remoteSessionSub) markInvalidatedLocked() {
	if s.invalidatedClosed || s.invalidated == nil {
		return
	}
	s.invalidatedClosed = true
	close(s.invalidated)
}

func (s *remoteSessionSub) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *remoteSessionSub) Close() {
	s.pc.removeSessionSub(s.id, true)
	s.closeLocal(domain.ErrNodeOffline)
}

func sessionInitTooLarge() error {
	return fmt.Errorf("%w: peer session history exceeds %d bytes", domain.ErrPayloadTooLarge, maxSessionInitBytes)
}

// Initial data is assembled independently for each subscription. Its
// caller publishes the init only after the terminal part has arrived.
func (s *remoteSessionSub) appendInitialPart(header binaryHeader, data []byte) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, nil
	}
	if header.Total > maxSessionInitBytes {
		return nil, sessionInitTooLarge()
	}
	validKind := header.Type == FrameSessionSnapshot || header.Type == FrameSessionEvents
	if s.historyCh != nil {
		validKind = header.Type == FrameSessionHistory
	}
	if s.initDone || !validKind ||
		header.Offset != len(s.initParts) || len(data) == 0 || len(data) > sessionChunkBytes ||
		header.Total < header.Offset+len(data) {
		return nil, errors.New("invalid peer session init part")
	}
	if s.initParts == nil {
		if !s.pc.hub.reserveSessionInit(header.Total) {
			return nil, errors.New("peer session history receive budget exhausted")
		}
		s.initPartKind = header.Type
		s.initParts = make([]byte, 0, header.Total)
	} else if s.initPartKind != header.Type || cap(s.initParts) != header.Total {
		return nil, errors.New("invalid peer session init part")
	}

	s.initParts = append(s.initParts, data...)
	if len(s.initParts) < header.Total {
		return nil, nil
	}
	payload := s.initParts
	s.initParts = nil // The peer reader owns this reservation until decoding finishes.
	return payload, nil
}

func (h *Hub) reserveSessionInit(size int) bool {
	for {
		used := h.sessionInitBytes.Load()
		if used+int64(size) > maxHubSessionInitBytes {
			return false
		}
		if h.sessionInitBytes.CompareAndSwap(used, used+int64(size)) {
			return true
		}
	}
}

func (s *remoteSessionSub) releaseInitialPartsLocked() {
	if s.initParts != nil {
		s.pc.hub.sessionInitBytes.Add(-int64(cap(s.initParts)))
		s.initParts = nil
	}
}

// Keep only one credited page in the peer reader's mailbox. A stalled
// browser cannot block this reader or an unrelated RPC.
func (s *remoteSessionSub) deliverHistory(raw json.RawMessage) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return true
	}
	if s.historyCh == nil || s.initDone || len(s.historyCh) != 0 || !s.pc.hub.reserveSessionInit(len(raw)) {
		return false
	}
	s.historyCh <- raw
	return true
}

func (s *remoteSessionSub) deliverInit(init domain.SessionSyncInit, err error) bool {
	s.mu.Lock()
	if s.initDone || s.closed {
		s.mu.Unlock()
		return false
	}
	s.initDone = true
	s.releaseInitialPartsLocked()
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
			if s.cancelHistory != nil {
				s.cancelHistory(errHistoryResync)
				s.cancelHistory = nil
			}
			s.closeChannelsLocked()
			return
		}
	}
}

func (s *remoteSessionSub) deliverResyncFrame(nodeEpoch string, reason domain.ResyncReason) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if !s.initDone {
		s.initDone = true
		init := domain.SessionSyncInit{
			NodeID:       s.nodeID,
			NodeEpoch:    nodeEpoch,
			ResyncReason: reason,
		}
		s.initial = init
		select {
		case s.initCh <- sessionInitResult{init: init}:
		default:
		}
	} else {
		select {
		case s.resync <- reason:
		default:
		}
	}
	if reason == domain.ResyncReasonSeqGap {
		s.markInvalidatedLocked()
		drainStreamEvents(s.events)
	}
	if s.cancelHistory != nil {
		s.cancelHistory(errHistoryResync)
		s.cancelHistory = nil
	}
	s.closeChannelsLocked()
}

func drainStreamEvents(ch chan domain.StreamEvent) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func (s *remoteSessionSub) closeLocal(initErr error) {
	s.mu.Lock()
	if !s.closed {
		if errors.Is(initErr, domain.ErrNotFound) {
			s.err = initErr
		}
		if s.cancelHistory != nil {
			cancelErr := initErr
			if cancelErr == nil {
				cancelErr = domain.ErrNodeOffline
			}
			s.cancelHistory(cancelErr)
			s.cancelHistory = nil
		}
	}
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
	s.markInvalidatedLocked()
	s.releaseInitialPartsLocked()
	if s.historyCh != nil {
		select {
		case raw := <-s.historyCh:
			s.pc.hub.sessionInitBytes.Add(-int64(len(raw)))
		default:
		}
	}
	s.closeOnce.Do(func() {
		close(s.events)
		close(s.resync)
	})
}
