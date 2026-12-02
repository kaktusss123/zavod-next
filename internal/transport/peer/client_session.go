package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type clientSubEntry struct {
	cancel context.CancelFunc
}

type clientSession struct {
	ctx     context.Context
	client  *Client
	conn    *websocket.Conn
	writeMu sync.Mutex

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
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if ctx.Err() != nil {
		return ctx.Err()
	}
	// A subscription may be canceled while its write is in flight. Its context
	// fences new writes, while only the connection context can abort the socket.
	wCtx, cancel := context.WithTimeout(s.ctx, s.client.writeTimeout)
	defer cancel()
	return s.conn.Write(wCtx, websocket.MessageText, raw)
}

func (s *clientSession) handleRPC(ctx context.Context, req Envelope) {
	result, err := s.dispatchRPC(ctx, req.Method, req.Payload)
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
	_ = s.writeEnvelope(ctx, resp)
}

func (s *clientSession) dispatchRPC(ctx context.Context, method string, raw json.RawMessage) (any, error) {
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

	sub, err := s.client.engine.SubscribeSession(subCtx, req.SessionID, req.AfterEpoch, req.AfterSeq)
	if err != nil {
		if subCtx.Err() != nil {
			return
		}
		_ = s.writeEnvelope(subCtx, Envelope{
			Type:  FrameSessionError,
			ID:    env.ID,
			Error: encodeRPCError(err),
		})
		return
	}
	defer sub.Close()

	init := sub.Initial()
	switch {
	case init.Snapshot != nil:
		raw, err := marshalPayload(init.Snapshot)
		if err != nil {
			return
		}
		if err := s.writeEnvelope(subCtx, Envelope{
			Type:    FrameSessionSnapshot,
			ID:      env.ID,
			Payload: raw,
		}); err != nil {
			return
		}
	case init.ResyncReason != "":
		raw, err := marshalPayload(sessionResyncPayload{
			NodeID:    init.NodeID,
			NodeEpoch: init.NodeEpoch,
			Reason:    init.ResyncReason,
		})
		if err != nil {
			return
		}
		_ = s.writeEnvelope(subCtx, Envelope{
			Type:    FrameSessionResync,
			ID:      env.ID,
			Payload: raw,
		})
		return
	default:
		events := init.Events
		if events == nil {
			events = []domain.StreamEvent{}
		}
		raw, err := marshalPayload(sessionEventsPayload{
			NodeID:    init.NodeID,
			NodeEpoch: init.NodeEpoch,
			Events:    events,
		})
		if err != nil {
			return
		}
		if err := s.writeEnvelope(subCtx, Envelope{
			Type:    FrameSessionEvents,
			ID:      env.ID,
			Payload: raw,
		}); err != nil {
			return
		}
	}

	nodeID := init.NodeID
	nodeEpoch := init.NodeEpoch
	if init.Snapshot != nil {
		if nodeID == "" {
			nodeID = init.Snapshot.NodeID
		}
		if nodeEpoch == "" {
			nodeEpoch = init.Snapshot.NodeEpoch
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
				if subCtx.Err() != nil {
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
				return
			}
		}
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
