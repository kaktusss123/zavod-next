package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/history"
)

type clientSubEntry struct {
	cancel     context.CancelFunc
	historyAck history.Ack
}

type clientSession struct {
	ctx          context.Context
	client       *Client
	conn         *websocket.Conn
	binaryFrames bool
	historyPages bool
	writeMu      sync.Mutex

	subMu       sync.Mutex
	stopped     bool
	shellSub    *clientSubEntry
	sessionSubs map[string]*clientSubEntry
}

func (s *clientSession) writeEnvelope(ctx context.Context, env Envelope) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return s.writeFrame(ctx, websocket.MessageText, raw)
}

func (s *clientSession) writeFrame(ctx context.Context, messageType websocket.MessageType, raw []byte) error {
	if len(raw) > defaultTunnelReadLimit {
		return domain.ErrPayloadTooLarge
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if ctx.Err() != nil {
		return ctx.Err()
	}
	// A subscription may be canceled while its write is in flight. Its context
	// fences new writes, while only the connection context can abort the socket.
	wCtx, cancel := context.WithTimeout(s.ctx, s.client.writeTimeout)
	defer cancel()
	return s.conn.Write(wCtx, messageType, raw)
}

func (s *clientSession) handleRPC(ctx context.Context, req Envelope, uploadData []byte) {
	result, err := s.dispatchRPC(ctx, req.Method, req.Payload, uploadData)
	resp := Envelope{
		Type: FrameRPCResponse,
		ID:   req.ID,
	}
	if err != nil {
		resp.Error = encodeRPCError(err)
	} else if result != nil {
		raw, mErr := marshalPayload(result)
		if mErr != nil {
			resp.Error = encodeRPCError(mErr)
		} else {
			resp.Payload = raw
		}
	}
	if err := s.writeEnvelope(ctx, resp); errors.Is(err, domain.ErrPayloadTooLarge) {
		resp.Payload = nil
		resp.Error = encodeRPCError(err)
		_ = s.writeEnvelope(ctx, resp)
	}
}

func (s *clientSession) dispatchRPC(ctx context.Context, method string, raw json.RawMessage, uploadData []byte) (any, error) {
	eng := s.client.engine
	switch method {
	case MethodNodeInfo:
		return eng.NodeInfo(ctx)

	case MethodShellSnapshot:
		sub, err := eng.SubscribeShell(ctx)
		if err != nil {
			return nil, err
		}
		snap := sub.Snapshot()
		sub.Close()
		return snap, nil

	case MethodCreateSession:
		var cmd domain.CreateSessionCmd
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.CreateSession(ctx, cmd)

	case MethodPatchSession:
		var cmd domain.PatchSessionCmd
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.PatchSession(ctx, cmd)

	case MethodDeleteSession:
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return nil, eng.DeleteSession(ctx, req.SessionID)

	case MethodSubmitInput:
		var cmd domain.SubmitInputCmd
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.SubmitInput(ctx, cmd)

	case MethodUpdateQueuedMessage:
		var req updateQueuedReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.UpdateQueuedMessage(ctx, req.SessionID, req.MsgID, req.Text)

	case MethodDeleteQueuedMessage:
		var req deleteQueuedReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return nil, eng.DeleteQueuedMessage(ctx, req.SessionID, req.MsgID)

	case MethodResumeQueue:
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return nil, eng.ResumeQueue(ctx, req.SessionID)

	case MethodStopSession:
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return nil, eng.StopSession(ctx, req.SessionID)

	case MethodRestartSession:
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return nil, eng.RestartSession(ctx, req.SessionID)

	case MethodRespondDialog:
		var cmd domain.RespondDialogCmd
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.RespondDialog(ctx, cmd)

	case MethodAttachProject:
		var req attachProjectReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.AttachProject(ctx, req.SessionID, req.RawPath)

	case MethodDetachProject:
		var req detachProjectReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return nil, eng.DetachProject(ctx, req.SessionID, req.ProjectName)

	case MethodInspectWorkspace:
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.InspectWorkspace(ctx, req.SessionID)

	case MethodLocalDiff:
		var req localDiffReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.LocalDiff(ctx, req.SessionID, req.Opts)

	case MethodReadFile:
		var req readFileReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.ReadFile(ctx, req.SessionID, req.ReqPath)

	case MethodSaveUpload:
		var req saveUploadReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		if uploadData != nil {
			req.Data = uploadData
		}
		return eng.SaveUpload(ctx, req.SessionID, req.Filename, req.MimeType, bytes.NewReader(req.Data))

	default:
		return nil, fmt.Errorf("%w: unknown peer method %q", domain.ErrBadRequest, method)
	}
}

func (s *clientSession) startShellSub(parentCtx context.Context, wg *sync.WaitGroup) {
	subCtx, cancel := context.WithCancel(parentCtx)
	entry := &clientSubEntry{cancel: cancel}
	s.subMu.Lock()
	if s.stopped || parentCtx.Err() != nil {
		s.subMu.Unlock()
		cancel()
		return
	}
	if s.shellSub != nil {
		s.shellSub.cancel()
	}
	s.shellSub = entry
	s.subMu.Unlock()
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.runShellSub(subCtx, entry)
	}()
}

func (s *clientSession) runShellSub(subCtx context.Context, entry *clientSubEntry) {
	defer func() {
		entry.cancel()
		s.subMu.Lock()
		if s.shellSub == entry {
			s.shellSub = nil
		}
		s.subMu.Unlock()
	}()

	sub, err := s.client.engine.SubscribeShell(subCtx)
	if err != nil {
		return
	}
	defer sub.Close()

	snapPayload, err := marshalPayload(sub.Snapshot())
	if err != nil {
		return
	}
	if err := s.writeEnvelope(subCtx, Envelope{
		Type:    FrameShellSnapshot,
		Payload: snapPayload,
	}); err != nil {
		return
	}

	for {
		select {
		case <-subCtx.Done():
			return
		case delta, ok := <-sub.Events():
			if !ok {
				if subCtx.Err() == nil {
					// The broker may have dropped shell deltas for this subscription.
					// Reconnect so the hub gets a fresh snapshot and reissues its feeds.
					_ = s.conn.CloseNow()
				}
				return
			}
			raw, err := marshalPayload(delta)
			if err != nil {
				continue
			}
			if err := s.writeEnvelope(subCtx, Envelope{
				Type:    FrameShellDelta,
				Payload: raw,
			}); err != nil {
				return
			}
		}
	}
}

func (s *clientSession) stopShellSub() {
	s.subMu.Lock()
	if s.shellSub != nil {
		s.shellSub.cancel()
		s.shellSub = nil
	}
	s.subMu.Unlock()
}

func (s *clientSession) startSessionSub(parentCtx context.Context, env Envelope, wg *sync.WaitGroup) {
	subCtx, cancel := context.WithCancel(parentCtx)
	entry := &clientSubEntry{cancel: cancel}
	s.subMu.Lock()
	if s.stopped || parentCtx.Err() != nil {
		s.subMu.Unlock()
		cancel()
		return
	}
	if prev, ok := s.sessionSubs[env.ID]; ok {
		prev.cancel()
	}
	s.sessionSubs[env.ID] = entry
	s.subMu.Unlock()
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.runSessionSub(subCtx, entry, env)
	}()
}

func (s *clientSession) runSessionSub(subCtx context.Context, entry *clientSubEntry, env Envelope) {
	defer func() {
		entry.cancel()
		s.subMu.Lock()
		if s.sessionSubs[env.ID] == entry {
			delete(s.sessionSubs, env.ID)
		}
		s.subMu.Unlock()
	}()

	var req subSessionStartReq
	if err := json.Unmarshal(env.Payload, &req); err != nil {
		_ = s.writeEnvelope(subCtx, Envelope{
			Type:  FrameSessionError,
			ID:    env.ID,
			Error: encodeRPCError(fmt.Errorf("%w: %w", domain.ErrBadRequest, err)),
		})
		return
	}

	var sub domain.SessionSubscription
	var err error
	if req.HistoryPages && s.historyPages {
		source := s.client.engine.(domain.SessionHistorySource)
		sub, err = source.StreamSessionHistory(subCtx, req.SessionID, req.AfterEpoch, req.AfterSeq, func(pageCtx context.Context, page domain.SessionHistoryPage) error {
			return entry.historyAck.Wait(pageCtx, page.Index, max(30*time.Second, 3*s.client.writeTimeout), func() error {
				return s.writeHistoryPage(pageCtx, env.ID, page)
			})
		})
	} else {
		sub, err = s.client.engine.SubscribeSession(subCtx, req.SessionID, req.AfterEpoch, req.AfterSeq)
	}
	sendError := func(err error) {
		_ = s.writeEnvelope(subCtx, Envelope{
			Type:  FrameSessionError,
			ID:    env.ID,
			Error: encodeRPCError(err),
		})
	}
	if err != nil {
		sendError(err)
		return
	}
	defer sub.Close()
	defer func() {
		if terminalErr := sub.Err(); terminalErr != nil {
			sendError(terminalErr)
		} else if err != nil {
			sendError(err)
		}
	}()
	if sub.Err() != nil {
		return
	}

	init := sub.Initial()
	nodeID, nodeEpoch := init.NodeID, init.NodeEpoch
	if init.Snapshot != nil {
		if nodeID == "" {
			nodeID = init.Snapshot.NodeID
		}
		if nodeEpoch == "" {
			nodeEpoch = init.Snapshot.NodeEpoch
		}
	}
	if init.ResyncReason != "" {
		s.sendSessionResync(subCtx, env.ID, nodeID, nodeEpoch, init.ResyncReason)
		return
	}
	if !req.HistoryPages || !s.historyPages {
		if err = s.writeSessionInitial(subCtx, env.ID, init); err != nil {
			return
		}
	}

	for {
		select {
		case <-subCtx.Done():
			return
		case reason, ok := <-sub.Resync():
			if ok && reason != "" {
				s.sendSessionResync(subCtx, env.ID, nodeID, nodeEpoch, reason)
			}
			return
		case ev, ok := <-sub.Events():
			if !ok {
				if subCtx.Err() != nil || sub.Err() != nil {
					return
				}
				select {
				case reason, rok := <-sub.Resync():
					if rok && reason != "" {
						s.sendSessionResync(subCtx, env.ID, nodeID, nodeEpoch, reason)
						return
					}
				default:
				}
				_ = s.writeEnvelope(subCtx, Envelope{Type: FrameSessionClosed, ID: env.ID})
				return
			}
			raw, err := marshalPayload(sessionEventsPayload{
				NodeID:    nodeID,
				NodeEpoch: nodeEpoch,
				Events:    []domain.StreamEvent{ev},
			})
			if err != nil {
				continue
			}
			if err := s.writeEnvelope(subCtx, Envelope{
				Type:    FrameSessionEvents,
				ID:      env.ID,
				Payload: raw,
			}); err != nil {
				if errors.Is(err, domain.ErrPayloadTooLarge) {
					s.sendSessionResync(subCtx, env.ID, nodeID, nodeEpoch, domain.ResyncReasonBackpressure)
				}
				return
			}
		}
	}
}

func (s *clientSession) writeSessionInitial(ctx context.Context, id string, init domain.SessionSyncInit) error {
	kind := FrameSessionSnapshot
	var payload any = init.Snapshot
	if init.Snapshot == nil {
		kind = FrameSessionEvents
		events := init.Events
		if events == nil {
			events = []domain.StreamEvent{}
		}
		payload = sessionEventsPayload{NodeID: init.NodeID, NodeEpoch: init.NodeEpoch, Events: events}
	}
	raw, err := marshalPayload(payload)
	if err != nil {
		return err
	}
	if len(raw) > maxSessionInitBytes {
		return sessionInitTooLarge()
	}
	if !s.binaryFrames || len(raw) <= sessionChunkBytes {
		return s.writeEnvelope(ctx, Envelope{Type: kind, ID: id, Payload: raw})
	}

	// Each part takes the socket lock independently, so other subscriptions
	// and RPC responses can proceed before a large history finishes.
	return s.writeSessionParts(ctx, id, kind, raw)
}

func (s *clientSession) writeSessionParts(ctx context.Context, id string, kind FrameType, raw []byte) error {
	header := binaryHeader{Envelope: Envelope{Type: kind, ID: id}, Total: len(raw)}
	for header.Offset = 0; header.Offset < len(raw); header.Offset += sessionChunkBytes {
		end := min(header.Offset+sessionChunkBytes, len(raw))
		frame, err := encodeBinaryFrame(header, raw[header.Offset:end])
		if err != nil {
			return err
		}
		if err := s.writeFrame(ctx, websocket.MessageBinary, frame); err != nil {
			return err
		}
	}
	return nil
}

func (s *clientSession) writeHistoryPage(ctx context.Context, id string, page domain.SessionHistoryPage) error {
	raw, err := marshalPayload(page)
	if err != nil {
		return err
	}
	if len(raw) > maxSessionInitBytes {
		return fmt.Errorf("%w: a session history page exceeds %d bytes", domain.ErrPayloadTooLarge, maxSessionInitBytes)
	}
	if len(raw) > sessionChunkBytes {
		return s.writeSessionParts(ctx, id, FrameSessionHistory, raw)
	}
	return s.writeEnvelope(ctx, Envelope{Type: FrameSessionHistory, ID: id, Payload: raw})
}

func (s *clientSession) ackSessionHistory(env Envelope) {
	var index int64
	if json.Unmarshal(env.Payload, &index) != nil {
		return
	}
	s.subMu.Lock()
	entry := s.sessionSubs[env.ID]
	s.subMu.Unlock()
	if entry != nil {
		entry.historyAck.Receive(index)
	}
}

func (s *clientSession) sendSessionResync(ctx context.Context, subID, nodeID, nodeEpoch string, reason domain.ResyncReason) {
	raw, err := marshalPayload(sessionResyncPayload{
		NodeID:    nodeID,
		NodeEpoch: nodeEpoch,
		Reason:    reason,
	})
	if err == nil {
		_ = s.writeEnvelope(ctx, Envelope{
			Type:    FrameSessionResync,
			ID:      subID,
			Payload: raw,
		})
	}
}

func (s *clientSession) stopSessionSub(subID string) {
	s.subMu.Lock()
	if entry, ok := s.sessionSubs[subID]; ok {
		entry.cancel()
		delete(s.sessionSubs, subID)
	}
	s.subMu.Unlock()
}

func (s *clientSession) stopAllSubs() {
	s.subMu.Lock()
	s.stopped = true
	if s.shellSub != nil {
		s.shellSub.cancel()
		s.shellSub = nil
	}
	for id, entry := range s.sessionSubs {
		entry.cancel()
		delete(s.sessionSubs, id)
	}
	s.subMu.Unlock()
}
